// Command worker 是 GateHub 的异步消费者进程：计量落库、预扣回收、超时关单、
// 每小时对账、usage_logs 分区维护与通知。
// 多机形态下与 gateway 分开部署（plan 16.6）；lite 模式可内嵌到 gateway 进程。
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/gatehub/gatehub/internal/affiliate"
	"github.com/gatehub/gatehub/internal/cache"
	"github.com/gatehub/gatehub/internal/config"
	"github.com/gatehub/gatehub/internal/model"
	"github.com/gatehub/gatehub/internal/observability"
	"github.com/gatehub/gatehub/internal/quota"
	"github.com/gatehub/gatehub/internal/reconcile"
	"github.com/gatehub/gatehub/internal/store"
	"github.com/gatehub/gatehub/internal/store/openstore"
	"github.com/gatehub/gatehub/internal/usage"
)

const (
	// orderCloseBatch 单次关单扫描上限。
	orderCloseBatch = 200
	// defaultOrderTTL 未配置 payment.epay.order_ttl 时的默认关单时限（plan 9 节）。
	defaultOrderTTL = 15 * time.Minute

	// 定时任务周期与租约：租约 TTL 略小于周期，保证下一轮到期后任一实例都能重新获取。
	orderClosePeriod = time.Minute
	orderCloseTTL    = 50 * time.Second
	orderCloseKey    = "gh:cron:order_close"

	partitionPeriod     = 24 * time.Hour
	partitionTTL        = 23 * time.Hour
	partitionKey        = "gh:cron:usage_partitions"
	partitionKeepMonths = 3
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "worker: "+err.Error())
		os.Exit(1)
	}
}

func run() error {
	cfgPath := flag.String("config", "", "配置文件路径")
	flag.Parse()

	cfg, err := config.Load(*cfgPath)
	if err != nil {
		return err
	}
	log := observability.NewLogger(cfg)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	st, err := openstore.Open(ctx, cfg)
	if err != nil {
		return fmt.Errorf("打开存储失败: %w", err)
	}
	defer st.Close()

	var ch cache.Cache = cache.NewMemory()
	if cfg.Redis.Driver == "redis" {
		if rc, err := cache.NewRedis(ctx, cfg); err == nil {
			ch = rc
		} else {
			log.Warn("Redis 不可用，worker 使用内存缓存", "err", err)
		}
	}
	defer ch.Close()

	// 1. 计量 sink：批量落库（usage_logs + usage_hourly）
	sink := usage.NewSink(cfg, st, log)
	sinkCtx, cancelSink := context.WithCancel(ctx)
	defer cancelSink()
	sinkErr := make(chan error, 1)
	go func() { sinkErr <- sink.Run(sinkCtx) }()

	// 2. 预扣回收：释放超时未结算的 hold（防进程崩溃泄漏额度）
	qsvc, err := quota.New(cfg, st, ch, log)
	if err != nil {
		return fmt.Errorf("初始化额度服务失败: %w", err)
	}
	go func() {
		t := time.NewTicker(time.Minute)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				n, err := qsvc.ReapExpired(ctx, time.Now().UTC(), 500)
				if err != nil {
					log.Error("预扣回收失败", "err", err)
				} else if n > 0 {
					log.Info("预扣回收完成", "released", n)
				}
			}
		}
	}()

	// 3. 分销佣金结算：冷却期满的 pending → settled
	aff := affiliate.New(cfg, st, log)
	go func() {
		t := time.NewTicker(10 * time.Minute)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				n, err := aff.SettleDue(ctx, time.Now().UTC(), 500)
				if err != nil {
					log.Error("佣金结算失败", "err", err)
				} else if n > 0 {
					log.Info("佣金结算完成", "settled", n)
				}
			}
		}
	}()

	// 4. 超时关单：created/pending 且超过 payment.epay.order_ttl 未支付的订单置 closed，并写审计。
	go runCron(ctx, log, ch, "order_close", orderCloseKey, orderClosePeriod, orderCloseTTL,
		func(ctx context.Context) error {
			closed, err := closeExpiredOrders(ctx, cfg, st, log)
			if closed > 0 {
				log.Info("超时关单完成", "closed", closed, "order_ttl", orderTTL(cfg).String())
			}
			return err
		})

	// 5. 每小时对账：usage_logs 与 usage_hourly 按小时聚合比对（只告警不改账）。
	recon, err := reconcile.New(cfg, st, ch, log)
	if err != nil {
		return fmt.Errorf("初始化对账任务失败: %w", err)
	}
	go recon.RunLoop(ctx)

	// 6. usage_logs 分区维护：每天补足未来 2 个月分区，并删除 3 个月前的历史分区。
	// 分区是 MySQL 专有能力；内存存储（lite/本地开发）跳过。
	partitioner, ok := st.(interface {
		MaintainUsagePartitions(ctx context.Context, keepMonths int) (created []string, dropped []string, err error)
	})
	if !ok {
		log.Info("当前存储不支持 usage_logs 分区维护，跳过该任务", "store", cfg.Store.Driver)
	} else {
		go runCron(ctx, log, ch, "usage_partitions", partitionKey, partitionPeriod, partitionTTL,
			func(ctx context.Context) error {
				created, dropped, err := partitioner.MaintainUsagePartitions(ctx, partitionKeepMonths)
				if len(created) > 0 || len(dropped) > 0 {
					log.Info("usage_logs 分区维护完成",
						"created", created, "dropped", dropped, "keep_months", partitionKeepMonths)
				}
				return err
			})
	}

	log.Info("worker 启动", "instance_id", cfg.Runtime.InstanceID, "store", cfg.Store.Driver)
	<-ctx.Done()
	log.Info("worker 收到退出信号，排空计量缓冲")
	cancelSink()
	select {
	case err := <-sinkErr:
		if err != nil && !errors.Is(err, context.Canceled) {
			return err
		}
	case <-time.After(15 * time.Second):
		log.Warn("计量缓冲排空超时")
	}
	log.Info("worker 已退出")
	return nil
}

// runCron 以固定周期执行一个后台任务，直到 ctx 取消。
// 每轮先用 cache 租约抢占执行权，保证多副本 worker 只有一台真正执行。
// 启动时先补跑一轮：关单与分区维护都是幂等操作，避免重启后空等一个周期。
func runCron(ctx context.Context, log *slog.Logger, ch cache.Cache,
	name, key string, period, leaseTTL time.Duration, task func(context.Context) error) {
	if acquireCronLease(ctx, log, ch, key, leaseTTL) {
		if err := task(ctx); err != nil {
			log.Error("定时任务失败", "task", name, "err", err)
		}
	}

	t := time.NewTicker(period)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if !acquireCronLease(ctx, log, ch, key, leaseTTL) {
				continue
			}
			if err := task(ctx); err != nil {
				log.Error("定时任务失败", "task", name, "err", err)
			}
		}
	}
}

// acquireCronLease 用 cache.Incr 获取单实例租约：只有自增结果为 1 的实例执行本轮。
// cache 接口没有 SetNX，因此用「Incr + 固定 TTL」近似：已存在的键不会刷新 TTL
// （见 cache.Redis 的 incrScript），到期后计数归零，下一轮任一实例可重新抢到 1。
func acquireCronLease(ctx context.Context, log *slog.Logger, ch cache.Cache,
	key string, ttl time.Duration) bool {
	if ch == nil {
		return true // 单实例部署：没有共享缓存也能跑，只是失去多副本互斥
	}
	n, err := ch.Incr(ctx, key, 1, ttl)
	if err != nil {
		log.Warn("定时任务租约获取失败，跳过本轮", "key", key, "err", err)
		return false
	}
	if n != 1 {
		log.Debug("定时任务已由其他实例执行，跳过本轮", "key", key, "seq", n)
		return false
	}
	return true
}

// orderTTL 返回关单时限：payment.epay.order_ttl <= 0 时回退到 15m。
func orderTTL(cfg *config.Config) time.Duration {
	if cfg != nil && cfg.Payment.Epay.OrderTTL > 0 {
		return cfg.Payment.Epay.OrderTTL
	}
	return defaultOrderTTL
}

// closeExpiredOrders 扫描超时未支付订单并置为 closed，逐单写审计，返回关闭条数。
// 审计失败不阻断后续订单（订单状态已是 closed），但会作为错误返回供 worker 告警。
func closeExpiredOrders(ctx context.Context, cfg *config.Config, st store.Store, log *slog.Logger) (int, error) {
	ttl := orderTTL(cfg)
	now := time.Now().UTC()
	orders, err := st.Orders().ListPendingBefore(ctx, now.Add(-ttl), orderCloseBatch)
	if err != nil {
		return 0, fmt.Errorf("扫描超时订单失败: %w", err)
	}

	closed := 0
	var errs []error
	for i := range orders {
		o := &orders[i]
		// 防御性校验：ListPendingBefore 只返回 created/pending，这里再确认一次，
		// 避免未来 SQL 调整后误关已支付订单（资金安全优先）。
		if o.Status != model.OrderStatusCreated && o.Status != model.OrderStatusPending {
			continue
		}
		o.Status = model.OrderStatusClosed
		closedAt := now
		o.ClosedAt = &closedAt
		if err := st.Orders().Update(ctx, o); err != nil {
			log.Error("关闭超时订单失败", "order_no", o.OrderNo, "err", err)
			errs = append(errs, fmt.Errorf("关闭订单 %s 失败: %w", o.OrderNo, err))
			continue
		}
		closed++
		if err := appendOrderCloseAudit(ctx, st, log, o, ttl, now); err != nil {
			errs = append(errs, err)
		}
	}
	return closed, errors.Join(errs...)
}

// appendOrderCloseAudit 追加超时关单审计。
// 系统任务的 ActorID 留空（migrations/0001_init.up.sql：系统任务 actor_id 为 NULL），
// 通过 action=order.close 与 detail.reason=payment_timeout 区分来源。
func appendOrderCloseAudit(ctx context.Context, st store.Store, log *slog.Logger,
	o *model.Order, ttl time.Duration, now time.Time) error {
	detail, err := json.Marshal(map[string]any{
		"actor":        "system",
		"reason":       "payment_timeout",
		"order_ttl":    ttl.String(),
		"created_at":   o.CreatedAt.UTC().Format(time.RFC3339),
		"amount_micro": o.AmountMicro,
		"credit_micro": o.CreditMicro,
		"user_id":      o.UserID,
	})
	if err != nil {
		return fmt.Errorf("编码订单 %s 关单审计明细失败: %w", o.OrderNo, err)
	}
	a := &model.AuditLog{
		Action:    "order.close",
		Target:    o.OrderNo,
		Detail:    string(detail),
		CreatedAt: now,
	}
	if err := st.Audits().Append(ctx, a); err != nil {
		log.Error("超时关单审计写入失败", "order_no", o.OrderNo, "err", err)
		return fmt.Errorf("写入订单 %s 关单审计失败: %w", o.OrderNo, err)
	}
	return nil
}
