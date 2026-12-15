// Command worker 是 GateHub 的异步消费者进程：计量落库、预扣回收、对账、通知。
// 多机形态下与 gateway 分开部署（plan 16.6）；lite 模式可内嵌到 gateway 进程。
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/gatehub/gatehub/internal/affiliate"
	"github.com/gatehub/gatehub/internal/cache"
	"github.com/gatehub/gatehub/internal/config"
	"github.com/gatehub/gatehub/internal/observability"
	"github.com/gatehub/gatehub/internal/quota"
	"github.com/gatehub/gatehub/internal/store/openstore"
	"github.com/gatehub/gatehub/internal/usage"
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
