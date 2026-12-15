package reconcile

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/gatehub/gatehub/internal/config"
	"github.com/gatehub/gatehub/internal/model"
	"github.com/gatehub/gatehub/internal/store"
)

// fixedNow 固定基准时刻（UTC 12:34:56，用于验证「按整点截断再回退 1 小时」）。
var fixedNow = time.Date(2026, 12, 15, 12, 34, 56, 0, time.UTC)

// expectedHour 是本轮应核对的上一完整小时。
var expectedHour = time.Date(2026, 12, 15, 11, 0, 0, 0, time.UTC)

// ---------------------------------------------------------------------------
// 最小 fake store：只实现对账用到的 Users / Holds / Orders / Usage / Audits，
// 其余一律 panic，以保证「新增依赖」会立刻在测试里暴露。
// ---------------------------------------------------------------------------

// fakeStore 同时实现 store.Store 与可选能力 HourlyTotals；
// 故意不实现 CountNegativeBalanceUsers，用于覆盖 Users().List 的兜底计数路径。
type fakeStore struct {
	users  *fakeUserRepo
	holds  *fakeHoldRepo
	orders *fakeOrderRepo
	usage  *fakeUsageRepo
	audits *fakeAuditRepo
}

func (f *fakeStore) Users() store.UserRepo   { return f.users }
func (f *fakeStore) Holds() store.HoldRepo   { return f.holds }
func (f *fakeStore) Orders() store.OrderRepo { return f.orders }
func (f *fakeStore) Usage() store.UsageRepo  { return f.usage }
func (f *fakeStore) Audits() store.AuditRepo { return f.audits }

func (f *fakeStore) Tokens() store.TokenRepo     { panic("fakeStore: Tokens 未使用") }
func (f *fakeStore) Channels() store.ChannelRepo { panic("fakeStore: Channels 未使用") }
func (f *fakeStore) Models() store.ModelRepo     { panic("fakeStore: Models 未使用") }
func (f *fakeStore) Pricing() store.PricingRepo  { panic("fakeStore: Pricing 未使用") }
func (f *fakeStore) Redemptions() store.RedemptionRepo {
	panic("fakeStore: Redemptions 未使用")
}
func (f *fakeStore) Commissions() store.CommissionRepo { panic("fakeStore: Commissions 未使用") }
func (f *fakeStore) Withdrawals() store.WithdrawalRepo { panic("fakeStore: Withdrawals 未使用") }
func (f *fakeStore) Invoices() store.InvoiceRepo       { panic("fakeStore: Invoices 未使用") }
func (f *fakeStore) Settings() store.SettingRepo       { panic("fakeStore: Settings 未使用") }

func (f *fakeStore) Ping(ctx context.Context) error                 { return nil }
func (f *fakeStore) SchemaVersion(ctx context.Context) (int, error) { return 1, nil }
func (f *fakeStore) Close() error                                   { return nil }

// HourlyTotals 模拟 mysql/mem 的可选能力：返回预置的小时聚合，并记录查询窗口。
func (f *fakeStore) HourlyTotals(ctx context.Context, from, to time.Time) (model.UsageSummary, error) {
	f.usage.hourlyFrom = from
	f.usage.hourlyTo = to
	return f.usage.hourlySummary, nil
}

// fakeUserRepo 内存用户仓储，只实现 List（负余额计数兜底路径使用）。
type fakeUserRepo struct {
	users []*model.User
}

func (r *fakeUserRepo) List(ctx context.Context, q store.UserQuery) ([]model.User, int64, error) {
	total := int64(len(r.users))
	start := q.Offset
	if start > len(r.users) {
		start = len(r.users)
	}
	end := start + q.Limit
	if q.Limit <= 0 || end > len(r.users) {
		end = len(r.users)
	}
	out := make([]model.User, 0, end-start)
	for _, u := range r.users[start:end] {
		out = append(out, *u)
	}
	return out, total, nil
}

func (r *fakeUserRepo) Create(ctx context.Context, u *model.User) error {
	panic("fake users: Create 未使用")
}
func (r *fakeUserRepo) GetByID(ctx context.Context, id uint64) (*model.User, error) {
	panic("fake users: GetByID 未使用")
}
func (r *fakeUserRepo) GetByUUID(ctx context.Context, uuid string) (*model.User, error) {
	panic("fake users: GetByUUID 未使用")
}
func (r *fakeUserRepo) GetByUsername(ctx context.Context, username string) (*model.User, error) {
	panic("fake users: GetByUsername 未使用")
}
func (r *fakeUserRepo) GetByEmail(ctx context.Context, email string) (*model.User, error) {
	panic("fake users: GetByEmail 未使用")
}
func (r *fakeUserRepo) GetByInviteCode(ctx context.Context, code string) (*model.User, error) {
	panic("fake users: GetByInviteCode 未使用")
}
func (r *fakeUserRepo) Update(ctx context.Context, u *model.User) error {
	panic("fake users: Update 未使用")
}
func (r *fakeUserRepo) AddQuota(ctx context.Context, userID uint64, deltaMicro int64) (int64, error) {
	panic("fake users: AddQuota 未使用")
}
func (r *fakeUserRepo) AddConsumed(ctx context.Context, userID uint64, deltaMicro int64) error {
	panic("fake users: AddConsumed 未使用")
}
func (r *fakeUserRepo) CountByInviter(ctx context.Context, inviterID uint64) (int64, error) {
	panic("fake users: CountByInviter 未使用")
}
func (r *fakeUserRepo) SoftDelete(ctx context.Context, userID uint64, at time.Time) error {
	panic("fake users: SoftDelete 未使用")
}

// fakeHoldRepo 预扣仓储，只实现 ListExpired。
type fakeHoldRepo struct {
	expired []model.QuotaHold
	lastNow time.Time
}

func (r *fakeHoldRepo) ListExpired(ctx context.Context, now time.Time, limit int) ([]model.QuotaHold, error) {
	r.lastNow = now
	if limit > 0 && len(r.expired) > limit {
		return r.expired[:limit], nil
	}
	return r.expired, nil
}

func (r *fakeHoldRepo) Create(ctx context.Context, h *model.QuotaHold) error {
	panic("fake holds: Create 未使用")
}
func (r *fakeHoldRepo) GetByHoldID(ctx context.Context, holdID string) (*model.QuotaHold, error) {
	panic("fake holds: GetByHoldID 未使用")
}
func (r *fakeHoldRepo) UpdateState(ctx context.Context, holdID, state string, at time.Time) error {
	panic("fake holds: UpdateState 未使用")
}
func (r *fakeHoldRepo) SumHeld(ctx context.Context) (int64, error) {
	panic("fake holds: SumHeld 未使用")
}

// fakeOrderRepo 订单仓储，只实现 List（计数使用返回的 total）。
type fakeOrderRepo struct {
	orders []model.Order
}

func (r *fakeOrderRepo) List(ctx context.Context, userID *uint64, status string, limit, offset int) ([]model.Order, int64, error) {
	matched := make([]model.Order, 0, len(r.orders))
	for _, o := range r.orders {
		if userID != nil && o.UserID != *userID {
			continue
		}
		if status != "" && o.Status != status {
			continue
		}
		matched = append(matched, o)
	}
	total := int64(len(matched))
	start := offset
	if start > len(matched) {
		start = len(matched)
	}
	end := start + limit
	if limit <= 0 || end > len(matched) {
		end = len(matched)
	}
	out := make([]model.Order, end-start)
	copy(out, matched[start:end])
	return out, total, nil
}

func (r *fakeOrderRepo) Create(ctx context.Context, o *model.Order) error {
	panic("fake orders: Create 未使用")
}
func (r *fakeOrderRepo) GetByOrderNo(ctx context.Context, orderNo string) (*model.Order, error) {
	panic("fake orders: GetByOrderNo 未使用")
}
func (r *fakeOrderRepo) GetByProviderTradeNo(ctx context.Context, provider, tradeNo string) (*model.Order, error) {
	panic("fake orders: GetByProviderTradeNo 未使用")
}
func (r *fakeOrderRepo) Update(ctx context.Context, o *model.Order) error {
	panic("fake orders: Update 未使用")
}
func (r *fakeOrderRepo) ListPendingBefore(ctx context.Context, before time.Time, limit int) ([]model.Order, error) {
	panic("fake orders: ListPendingBefore 未使用")
}

// fakeUsageRepo 用量仓储：Summary 返回明细侧预置值，HourlyTotals 由 fakeStore 代理。
type fakeUsageRepo struct {
	logSummary    model.UsageSummary
	hourlySummary model.UsageSummary
	summaryFrom   time.Time
	summaryTo     time.Time
	hourlyFrom    time.Time
	hourlyTo      time.Time
}

func (r *fakeUsageRepo) Summary(ctx context.Context, q model.UsageQuery) (model.UsageSummary, error) {
	if q.From != nil {
		r.summaryFrom = *q.From
	}
	if q.To != nil {
		r.summaryTo = *q.To
	}
	return r.logSummary, nil
}

func (r *fakeUsageRepo) BatchInsert(ctx context.Context, logs []model.UsageLog) error {
	panic("fake usage: BatchInsert 未使用")
}
func (r *fakeUsageRepo) Query(ctx context.Context, q model.UsageQuery) ([]model.UsageLog, int64, error) {
	panic("fake usage: Query 未使用")
}
func (r *fakeUsageRepo) HourlyUpsert(ctx context.Context, logs []model.UsageLog) error {
	panic("fake usage: HourlyUpsert 未使用")
}
func (r *fakeUsageRepo) HourlyRange(ctx context.Context, userID uint64, from, to time.Time) ([]model.UsageSummary, error) {
	panic("fake usage: HourlyRange 未使用")
}
func (r *fakeUsageRepo) Count(ctx context.Context) (int64, error) {
	panic("fake usage: Count 未使用")
}

// fakeAuditRepo 审计仓储，只实现 Append。
type fakeAuditRepo struct {
	items []model.AuditLog
}

func (r *fakeAuditRepo) Append(ctx context.Context, a *model.AuditLog) error {
	a.ID = uint64(len(r.items) + 1)
	r.items = append(r.items, *a)
	return nil
}

func (r *fakeAuditRepo) List(ctx context.Context, limit, offset int) ([]model.AuditLog, int64, error) {
	panic("fake audits: List 未使用")
}

// ---------------------------------------------------------------------------
// 测试辅助
// ---------------------------------------------------------------------------

// newTestReconciler 构造带固定时钟与静默 logger 的对账器。
func newTestReconciler(t *testing.T) (*Reconciler, *fakeStore) {
	t.Helper()
	st := &fakeStore{
		users:  &fakeUserRepo{},
		holds:  &fakeHoldRepo{},
		orders: &fakeOrderRepo{},
		usage:  &fakeUsageRepo{},
		audits: &fakeAuditRepo{},
	}
	r, err := New(config.Default(), st, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	r.now = func() time.Time { return fixedNow }
	return r, st
}

// ---------------------------------------------------------------------------
// 用例
// ---------------------------------------------------------------------------

// TestRunOnceConsistent 明细与聚合一致时 Diff=0，且窗口是上一个完整小时。
func TestRunOnceConsistent(t *testing.T) {
	r, st := newTestReconciler(t)
	st.usage.logSummary = model.UsageSummary{Requests: 10, CostMicro: 12_345_678}
	st.usage.hourlySummary = model.UsageSummary{Requests: 10, CostMicro: 12_345_678}

	rep, err := r.RunOnce(context.Background(), fixedNow)
	if err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
	if rep.DiffMicro != 0 {
		t.Fatalf("一致时 DiffMicro = %d，want 0", rep.DiffMicro)
	}
	if rep.UsageLogCostMicro != 12_345_678 || rep.UsageHourlyCostMicro != 12_345_678 {
		t.Fatalf("两侧金额读取错误: %+v", rep)
	}
	if !rep.HourStart.Equal(expectedHour) {
		t.Fatalf("HourStart = %v，want %v", rep.HourStart, expectedHour)
	}
	if !rep.HourEnd.Equal(expectedHour.Add(time.Hour)) {
		t.Fatalf("HourEnd = %v，want %v", rep.HourEnd, expectedHour.Add(time.Hour))
	}
	// 两侧必须使用同一个窗口，否则「一致」没有意义。
	if !st.usage.summaryFrom.Equal(expectedHour) || !st.usage.summaryTo.Equal(expectedHour.Add(time.Hour)) {
		t.Fatalf("usage_logs 查询窗口 = [%v, %v)", st.usage.summaryFrom, st.usage.summaryTo)
	}
	if !st.usage.hourlyFrom.Equal(expectedHour) || !st.usage.hourlyTo.Equal(expectedHour.Add(time.Hour)) {
		t.Fatalf("usage_hourly 查询窗口 = [%v, %v)", st.usage.hourlyFrom, st.usage.hourlyTo)
	}
	if len(st.audits.items) != 0 {
		t.Fatalf("一致时不应写审计，got %+v", st.audits.items)
	}
}

// TestRunOnceInconsistent 不一致时 Diff 非零；超过阈值才写审计。
func TestRunOnceInconsistent(t *testing.T) {
	t.Run("差异未超阈值只报告不审计", func(t *testing.T) {
		r, st := newTestReconciler(t)
		st.usage.logSummary = model.UsageSummary{CostMicro: 10_000_000}
		st.usage.hourlySummary = model.UsageSummary{CostMicro: 10_500_000}

		rep, err := r.RunOnce(context.Background(), fixedNow)
		if err != nil {
			t.Fatalf("RunOnce: %v", err)
		}
		if rep.DiffMicro == 0 {
			t.Fatalf("不一致时 DiffMicro 不应为 0: %+v", rep)
		}
		if rep.DiffMicro != -500_000 {
			t.Fatalf("DiffMicro = %d，want -500000", rep.DiffMicro)
		}
		if len(st.audits.items) != 0 {
			t.Fatalf("未超阈值不应写审计，got %+v", st.audits.items)
		}
	})

	t.Run("差异超阈值写审计", func(t *testing.T) {
		r, st := newTestReconciler(t)
		st.usage.logSummary = model.UsageSummary{CostMicro: 10_000_000}
		st.usage.hourlySummary = model.UsageSummary{CostMicro: 12_000_000}

		rep, err := r.RunOnce(context.Background(), fixedNow)
		if err != nil {
			t.Fatalf("RunOnce: %v", err)
		}
		if rep.DiffMicro != -2_000_000 {
			t.Fatalf("DiffMicro = %d，want -2000000", rep.DiffMicro)
		}
		if len(st.audits.items) != 1 {
			t.Fatalf("超阈值应写 1 条审计，got %d: %+v", len(st.audits.items), st.audits.items)
		}
		a := st.audits.items[0]
		if a.Action != auditActionUsageDiff {
			t.Fatalf("审计 action = %q，want %q", a.Action, auditActionUsageDiff)
		}
		if a.ActorID != nil {
			t.Fatalf("系统任务审计的 actor_id 必须为空，got %v", *a.ActorID)
		}
		var detail map[string]any
		if err := json.Unmarshal([]byte(a.Detail), &detail); err != nil {
			t.Fatalf("审计 detail 不是合法 JSON: %v（%s）", err, a.Detail)
		}
		if detail["diff_micro"] != float64(-2_000_000) {
			t.Fatalf("审计 detail 的 diff_micro = %v", detail["diff_micro"])
		}
	})
}

// TestRunOnceCounters 覆盖负余额用户、超时预扣、未支付订单的计数口径。
func TestRunOnceCounters(t *testing.T) {
	r, st := newTestReconciler(t)
	st.usage.logSummary = model.UsageSummary{CostMicro: 7_000_000}
	st.usage.hourlySummary = model.UsageSummary{CostMicro: 7_000_000}

	st.users.users = []*model.User{
		{ID: 1, QuotaAvailable: -1},
		{ID: 2, QuotaAvailable: 0},
		{ID: 3, QuotaAvailable: -5_000_000},
	}
	st.holds.expired = []model.QuotaHold{
		{HoldID: "h1"},
		{HoldID: "h2"},
	}
	st.orders.orders = []model.Order{
		{ID: 1, Status: model.OrderStatusCreated},
		{ID: 2, Status: model.OrderStatusCreated},
		{ID: 3, Status: model.OrderStatusPending},
		{ID: 4, Status: model.OrderStatusPaid},
		{ID: 5, Status: model.OrderStatusClosed},
	}

	rep, err := r.RunOnce(context.Background(), fixedNow)
	if err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
	if rep.UsersNegativeBalance != 2 {
		t.Fatalf("UsersNegativeBalance = %d，want 2", rep.UsersNegativeBalance)
	}
	if rep.StuckHolds != 2 {
		t.Fatalf("StuckHolds = %d，want 2", rep.StuckHolds)
	}
	if rep.PendingOrders != 3 {
		t.Fatalf("PendingOrders = %d，want 3（created 2 + pending 1）", rep.PendingOrders)
	}
	if !st.holds.lastNow.Equal(fixedNow) {
		t.Fatalf("ListExpired 的 now = %v，want %v", st.holds.lastNow, fixedNow)
	}
}

// TestNewRejectsNilStore 构造时必须拒绝空 store。
func TestNewRejectsNilStore(t *testing.T) {
	if _, err := New(config.Default(), nil, nil, nil); err == nil {
		t.Fatal("store 为 nil 时 New 应报错")
	}
}
