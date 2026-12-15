// Package reconcile 实现 worker 的每小时对账（plan 6.3 / 16.6「一致性校验（每小时）」）。
//
// 对账口径：
//  1. 窗口固定为「上一个完整小时」[hourStart, hourEnd)：以基准时刻截断到整点，再回退 1 小时。
//  2. 明细侧取 usage_logs.created_at 落在窗口内的 cost_micro 之和；
//     聚合侧取 usage_hourly.bucket_hour 落在窗口内的 cost_micro 之和；二者应严格相等。
//  3. 只告警、不改账：差异绝对值超过阈值时记 Error 日志并追加审计（ADR-004），
//     由人工核对后处理。明细与聚合是两条独立写入路径，自动改账会在竞态下放大错误。
//  4. 同时输出负余额用户数、超时未结算预扣数与未支付订单数，作为运营巡查信号。
//
// 多实例：RunLoop 用 cache.Incr 实现单实例租约（cache 接口没有 SetNX），
// 租约 TTL 略小于对账周期，保证下一轮到期后任一实例都能重新获取。
package reconcile

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/gatehub/gatehub/internal/cache"
	"github.com/gatehub/gatehub/internal/config"
	"github.com/gatehub/gatehub/internal/model"
	"github.com/gatehub/gatehub/internal/store"
)

const (
	// RunPeriod 对账周期：plan 16.6 要求每小时一次。
	RunPeriod = time.Hour

	// leaseKey 单实例租约键；TTL 略小于周期，下一轮到期后任一实例可重新获取。
	leaseKey = "gh:cron:reconcile"
	leaseTTL = RunPeriod - 5*time.Minute

	// defaultDiffThresholdMicro 默认差异告警阈值：1 元（1 CNY = 1_000_000 微元）。
	// 实际阈值取 config.Billing.MicroPerYuan，避免在别的货币尺度下写死微元数。
	defaultDiffThresholdMicro int64 = 1_000_000

	// stuckHoldScanLimit 单次扫描超时预扣的上限（ListExpired 的最大页大小）。
	// 超过上限时 Report.StuckHolds 是下限值，只用于巡查趋势，不参与资金判定。
	stuckHoldScanLimit = 1000

	// userScanLimit 存储未提供 CountNegativeBalanceUsers 能力时的兜底分页大小。
	userScanLimit = 200

	// auditActionUsageDiff 对账差异的审计动作标识。
	auditActionUsageDiff = "reconcile.usage_diff"
)

// hourlyTotalsReader 是 store 的可选能力：全站（跨用户）小时聚合读取。
//
// 冻结的 store.UsageRepo 只有按用户查询的 HourlyRange，无法直接做全站小时对比；
// mysql / mem 的 *Store 额外实现本方法，reconcile 用类型断言探测。
// 未实现时 RunOnce 会明确报错，而不是静默假绿。
type hourlyTotalsReader interface {
	HourlyTotals(ctx context.Context, from, to time.Time) (model.UsageSummary, error)
}

// negativeBalanceCounter 是 store 的可选能力：直接统计余额为负的用户数。
//
// 未实现时回退到 Users().List 分页扫描（结果正确但慢），
// 保证对账在任何 store.Store 实现上都能给出结果。
type negativeBalanceCounter interface {
	CountNegativeBalanceUsers(ctx context.Context) (int64, error)
}

// Report 是单轮对账结果。
type Report struct {
	// HourStart / HourEnd 是本轮对账的完整小时窗口 [start, end)。
	HourStart time.Time
	HourEnd   time.Time

	// UsageLogCostMicro 明细侧金额（usage_logs，按 created_at 过滤）。
	UsageLogCostMicro int64
	// UsageHourlyCostMicro 聚合侧金额（usage_hourly，按 bucket_hour 过滤）。
	UsageHourlyCostMicro int64
	// DiffMicro = 明细 - 聚合；正值表示聚合少记，负值表示聚合多记。
	DiffMicro int64
	// DiffThresholdMicro 本轮使用的告警阈值（微元）。
	DiffThresholdMicro int64

	// UsersNegativeBalance 余额为负且未注销的用户数。
	UsersNegativeBalance int64
	// StuckHolds 超时仍未结算的预扣数（最多扫描 stuckHoldScanLimit 条）。
	StuckHolds int
	// PendingOrders 未支付订单数（status=created + pending）。
	PendingOrders int64
}

// Reconciler 对账器。构造完成后再无内部可变状态，可安全被单个 goroutine 循环调用。
type Reconciler struct {
	cfg *config.Config
	st  store.Store
	ch  cache.Cache
	log *slog.Logger

	// hourly / negUsers 是构造时探测到的可选能力，nil 表示走兜底路径。
	hourly   hourlyTotalsReader
	negUsers negativeBalanceCounter
	// thresholdMicro 差异告警阈值（微元）。
	thresholdMicro int64
	// now 注入时钟，便于单测固定窗口与扫描时刻；生产为 time.Now().UTC。
	now func() time.Time
}

// New 构造对账器。cfg 为 nil 时使用内置默认配置；log 为 nil 时用 slog.Default()；
// ch 可为 nil（此时单实例租约失效，仅适用于单实例部署，会告警）。
func New(cfg *config.Config, st store.Store, ch cache.Cache, log *slog.Logger) (*Reconciler, error) {
	if st == nil {
		return nil, fmt.Errorf("reconcile: store 不能为空")
	}
	if cfg == nil {
		cfg = config.Default()
	}
	if log == nil {
		log = slog.Default()
	}
	r := &Reconciler{
		cfg:            cfg,
		st:             st,
		ch:             ch,
		log:            log,
		thresholdMicro: defaultDiffThresholdMicro,
		now:            func() time.Time { return time.Now().UTC() },
	}
	// 阈值取「1 元」：金额基准来自计费配置，避免依赖硬编码的微元数。
	if cfg.Billing.MicroPerYuan > 0 {
		r.thresholdMicro = cfg.Billing.MicroPerYuan
	}
	if v, ok := st.(hourlyTotalsReader); ok {
		r.hourly = v
	}
	if v, ok := st.(negativeBalanceCounter); ok {
		r.negUsers = v
	}
	if ch == nil {
		log.Warn("对账未配置缓存，单实例租约失效（仅单实例部署可接受）")
	}
	return r, nil
}

// RunOnce 对账「上一个完整小时」，并统计负余额用户、超时预扣与未支付订单。
//
// day 是基准时刻：窗口 = [Truncate(day)-1h, Truncate(day))。
// 因此 RunLoop 每小时调用 RunOnce(now) 时，处理的总是刚结束的完整小时。
// 返回值：Report 为已完成的检查结果；error 为各子项错误的合并（errors.Join），
// 部分失败时仍返回其余可用的结果。
func (r *Reconciler) RunOnce(ctx context.Context, day time.Time) (Report, error) {
	if r.st == nil {
		return Report{}, fmt.Errorf("reconcile: store 未初始化")
	}
	// Truncate 走绝对时间轴，转 UTC 后再截断可避免本地时区偏移影响小时边界。
	end := day.UTC().Truncate(time.Hour)
	start := end.Add(-time.Hour)
	from, to := start, end

	rep := Report{
		HourStart:          start,
		HourEnd:            end,
		DiffThresholdMicro: r.thresholdMicro,
	}
	var errs []error
	logOK, hourlyOK := false, false

	// 1. 明细侧：usage_logs 按小时聚合。
	logSum, err := r.st.Usage().Summary(ctx, model.UsageQuery{From: &from, To: &to})
	if err != nil {
		errs = append(errs, fmt.Errorf("汇总 usage_logs 失败: %w", err))
	} else {
		rep.UsageLogCostMicro = logSum.CostMicro
		logOK = true
	}

	// 2. 聚合侧：usage_hourly 按 bucket_hour 聚合（可选能力，避免改动冻结接口）。
	if r.hourly == nil {
		errs = append(errs, errors.New("当前存储未实现 HourlyTotals，无法校验 usage_hourly"))
	} else {
		hourlySum, herr := r.hourly.HourlyTotals(ctx, start, end)
		if herr != nil {
			errs = append(errs, fmt.Errorf("汇总 usage_hourly 失败: %w", herr))
		} else {
			rep.UsageHourlyCostMicro = hourlySum.CostMicro
			hourlyOK = true
		}
	}
	if logOK && hourlyOK {
		rep.DiffMicro = rep.UsageLogCostMicro - rep.UsageHourlyCostMicro
	}

	// 3. 巡查指标：负余额用户、超时预扣、未支付订单。
	if n, nerr := r.countNegativeUsers(ctx); nerr != nil {
		errs = append(errs, fmt.Errorf("统计负余额用户失败: %w", nerr))
	} else {
		rep.UsersNegativeBalance = n
	}
	holds, herr := r.st.Holds().ListExpired(ctx, r.now(), stuckHoldScanLimit)
	if herr != nil {
		errs = append(errs, fmt.Errorf("扫描超时预扣失败: %w", herr))
	} else {
		rep.StuckHolds = len(holds)
	}
	if pending, perr := r.countPendingOrders(ctx); perr != nil {
		errs = append(errs, fmt.Errorf("统计未支付订单失败: %w", perr))
	} else {
		rep.PendingOrders = pending
	}

	// 4. 差异超阈值：Error 日志 + 审计，不自动改账（资金安全优先）。
	if logOK && hourlyOK && absMicro(rep.DiffMicro) > r.thresholdMicro {
		r.log.Error("usage_hourly 与 usage_logs 小时聚合不一致（不自动改账，需人工核对）",
			"hour_start", rep.HourStart,
			"usage_log_cost_micro", rep.UsageLogCostMicro,
			"usage_hourly_cost_micro", rep.UsageHourlyCostMicro,
			"diff_micro", rep.DiffMicro,
			"threshold_micro", rep.DiffThresholdMicro,
		)
		if aerr := r.auditUsageDiff(ctx, rep); aerr != nil {
			errs = append(errs, aerr)
		}
	}
	return rep, errors.Join(errs...)
}

// RunLoop 每 RunPeriod 执行一次 RunOnce，直到 ctx 取消。
// 每轮先用租约键抢占执行权，保证多副本 worker 只有一台真正对账。
func (r *Reconciler) RunLoop(ctx context.Context) {
	if r.st == nil {
		r.log.Error("对账循环未启动：store 未初始化")
		return
	}
	t := time.NewTicker(RunPeriod)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if !r.acquireLease(ctx) {
				continue
			}
			rep, err := r.RunOnce(ctx, r.now())
			if err != nil {
				r.log.Error("每小时对账失败", "err", err)
				continue
			}
			r.log.Info("每小时对账完成",
				"hour", rep.HourStart,
				"usage_log_cost_micro", rep.UsageLogCostMicro,
				"usage_hourly_cost_micro", rep.UsageHourlyCostMicro,
				"diff_micro", rep.DiffMicro,
				"threshold_micro", rep.DiffThresholdMicro,
				"users_negative_balance", rep.UsersNegativeBalance,
				"stuck_holds", rep.StuckHolds,
				"pending_orders", rep.PendingOrders,
			)
			if rep.UsersNegativeBalance > 0 {
				r.log.Warn("存在负余额用户，需人工核对是否冻结账户",
					"count", rep.UsersNegativeBalance)
			}
		}
	}
}

// acquireLease 用 cache.Incr 抢占单实例租约：只有自增结果为 1 的实例执行本轮。
// cache 接口没有 SetNX，因此用「Incr + 固定 TTL」近似：已存在的键不会被刷新 TTL，
// 到期后计数归零，下一轮任一实例可重新抢到 1。
func (r *Reconciler) acquireLease(ctx context.Context) bool {
	if r.ch == nil {
		return true // 单实例部署：没有共享缓存也能跑，只是失去多副本互斥
	}
	n, err := r.ch.Incr(ctx, leaseKey, 1, leaseTTL)
	if err != nil {
		r.log.Warn("对账租约获取失败，跳过本轮", "key", leaseKey, "err", err)
		return false
	}
	if n != 1 {
		r.log.Debug("对账已由其他实例执行，跳过本轮", "key", leaseKey, "seq", n)
		return false
	}
	return true
}

// countNegativeUsers 统计余额为负的用户数：优先用 store 的专用查询，否则分页扫描兜底。
func (r *Reconciler) countNegativeUsers(ctx context.Context) (int64, error) {
	if r.negUsers != nil {
		return r.negUsers.CountNegativeBalanceUsers(ctx)
	}
	var count int64
	for offset := 0; ; {
		users, total, err := r.st.Users().List(ctx, store.UserQuery{Limit: userScanLimit, Offset: offset})
		if err != nil {
			return count, fmt.Errorf("分页扫描用户失败（offset=%d）: %w", offset, err)
		}
		for i := range users {
			if users[i].QuotaAvailable < 0 {
				count++
			}
		}
		offset += len(users)
		if len(users) < userScanLimit || int64(offset) >= total {
			break
		}
	}
	return count, nil
}

// countPendingOrders 统计未支付订单（created + pending）。
// List 的第二个返回值是过滤后的总行数，因此 limit=1 即可拿到计数而不拉全量数据。
func (r *Reconciler) countPendingOrders(ctx context.Context) (int64, error) {
	var total int64
	for _, status := range []string{model.OrderStatusCreated, model.OrderStatusPending} {
		_, n, err := r.st.Orders().List(ctx, nil, status, 1, 0)
		if err != nil {
			return total, fmt.Errorf("统计 %s 订单失败: %w", status, err)
		}
		total += n
	}
	return total, nil
}

// auditUsageDiff 追加一条对账差异审计。ActorID 留空表示系统任务
// （migrations/0001_init.up.sql 的约定：系统任务 actor_id 为 NULL）。
func (r *Reconciler) auditUsageDiff(ctx context.Context, rep Report) error {
	detail, err := json.Marshal(map[string]any{
		"actor":                   "system",
		"hour_start":              rep.HourStart.Format(time.RFC3339),
		"hour_end":                rep.HourEnd.Format(time.RFC3339),
		"usage_log_cost_micro":    rep.UsageLogCostMicro,
		"usage_hourly_cost_micro": rep.UsageHourlyCostMicro,
		"diff_micro":              rep.DiffMicro,
		"threshold_micro":         rep.DiffThresholdMicro,
		"users_negative_balance":  rep.UsersNegativeBalance,
		"stuck_holds":             rep.StuckHolds,
		"pending_orders":          rep.PendingOrders,
	})
	if err != nil {
		return fmt.Errorf("编码对账审计明细失败: %w", err)
	}
	a := &model.AuditLog{
		Action:    auditActionUsageDiff,
		Target:    "usage_hourly:" + rep.HourStart.Format("2006010215"),
		Detail:    string(detail),
		CreatedAt: r.now(),
	}
	if err := r.st.Audits().Append(ctx, a); err != nil {
		r.log.Error("对账差异审计写入失败", "target", a.Target, "err", err)
		return fmt.Errorf("写入对账差异审计失败: %w", err)
	}
	return nil
}

// absMicro 取绝对值（INT64_MIN 时回退到自身，避免溢出成负数）。
func absMicro(v int64) int64 {
	if v == -1<<63 {
		return v
	}
	if v < 0 {
		return -v
	}
	return v
}
