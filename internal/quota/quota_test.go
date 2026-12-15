package quota

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/gatehub/gatehub/internal/cache"
	"github.com/gatehub/gatehub/internal/config"
	"github.com/gatehub/gatehub/internal/model"
	"github.com/gatehub/gatehub/internal/store"
)

// ---------------------------------------------------------------- 最小 fake store
//
// 说明：不依赖 internal/store/mem（由 S1 并行实现），本测试自带最小实现，
// 只实现 quota 用到的 Users/Holds/Tokens，其余仓储用 stub 满足 store.Store 接口。

var errNotImpl = errors.New("fake: 未实现")

type fakeStore struct {
	mu      sync.Mutex
	users   map[uint64]*model.User
	tokens  map[uint64]*model.Token
	holds   map[string]*model.QuotaHold
	holdSeq int

	// failAddQuota 非空时 AddQuota 直接返回该错误（用于验证回滚）。
	failAddQuota error
	// failCreate 非空时 Holds().Create 直接返回该错误。
	failCreate error
}

func newFakeStore() *fakeStore {
	return &fakeStore{
		users:  make(map[uint64]*model.User),
		tokens: make(map[uint64]*model.Token),
		holds:  make(map[string]*model.QuotaHold),
	}
}

func (f *fakeStore) Users() store.UserRepo       { return fakeUsers{f} }
func (f *fakeStore) Tokens() store.TokenRepo     { return fakeTokens{f} }
func (f *fakeStore) Channels() store.ChannelRepo { return stubChannels{} }
func (f *fakeStore) Models() store.ModelRepo     { return stubModels{} }
func (f *fakeStore) Pricing() store.PricingRepo  { return stubPricing{} }
func (f *fakeStore) Usage() store.UsageRepo      { return stubUsage{} }
func (f *fakeStore) Holds() store.HoldRepo       { return fakeHolds{f} }
func (f *fakeStore) Orders() store.OrderRepo     { return stubOrders{} }
func (f *fakeStore) Redemptions() store.RedemptionRepo {
	return stubRedemptions{}
}
func (f *fakeStore) Commissions() store.CommissionRepo { return stubCommissions{} }
func (f *fakeStore) Withdrawals() store.WithdrawalRepo { return stubWithdrawals{} }
func (f *fakeStore) Invoices() store.InvoiceRepo       { return stubInvoices{} }
func (f *fakeStore) Settings() store.SettingRepo       { return stubSettings{} }
func (f *fakeStore) Audits() store.AuditRepo           { return stubAudits{} }
func (f *fakeStore) Ping(context.Context) error        { return nil }
func (f *fakeStore) SchemaVersion(context.Context) (int, error) {
	return 1, nil
}
func (f *fakeStore) Close() error { return nil }

// user 便捷创建。
func (f *fakeStore) user(id uint64, balance int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.users[id] = &model.User{
		ID:             id,
		UUID:           "u-1",
		Username:       "tester",
		Role:           model.RoleUser,
		Group:          "default",
		Status:         model.UserStatusActive,
		QuotaAvailable: balance,
	}
}

func (f *fakeStore) token(id, userID uint64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tokens[id] = &model.Token{ID: id, UserID: userID, Status: model.TokenStatusActive, QuotaLimit: -1}
}

func (f *fakeStore) balance(id uint64) int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.users[id].QuotaAvailable
}

func (f *fakeStore) tokenUsed(id uint64) int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.tokens[id].QuotaUsed
}

func (f *fakeStore) holdState(id string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if h, ok := f.holds[id]; ok {
		return h.State
	}
	return ""
}

func (f *fakeStore) holdCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.holds)
}

// fakeUsers 实现 store.UserRepo。
type fakeUsers struct{ f *fakeStore }

func (r fakeUsers) Create(context.Context, *model.User) error { return errNotImpl }
func (r fakeUsers) GetByID(_ context.Context, id uint64) (*model.User, error) {
	r.f.mu.Lock()
	defer r.f.mu.Unlock()
	u, ok := r.f.users[id]
	if !ok {
		return nil, model.ErrNoRows
	}
	cp := *u
	return &cp, nil
}
func (r fakeUsers) GetByUUID(context.Context, string) (*model.User, error) { return nil, errNotImpl }
func (r fakeUsers) GetByUsername(context.Context, string) (*model.User, error) {
	return nil, errNotImpl
}
func (r fakeUsers) GetByEmail(context.Context, string) (*model.User, error) { return nil, errNotImpl }
func (r fakeUsers) GetByInviteCode(context.Context, string) (*model.User, error) {
	return nil, errNotImpl
}
func (r fakeUsers) Update(context.Context, *model.User) error { return errNotImpl }
func (r fakeUsers) List(context.Context, store.UserQuery) ([]model.User, int64, error) {
	return nil, 0, errNotImpl
}
func (r fakeUsers) AddQuota(_ context.Context, userID uint64, delta int64) (int64, error) {
	r.f.mu.Lock()
	defer r.f.mu.Unlock()
	if r.f.failAddQuota != nil {
		return 0, r.f.failAddQuota
	}
	u, ok := r.f.users[userID]
	if !ok {
		return 0, model.ErrNoRows
	}
	u.QuotaAvailable += delta
	if delta < 0 {
		u.QuotaConsumed += -delta
	}
	return u.QuotaAvailable, nil
}
func (r fakeUsers) AddConsumed(context.Context, uint64, int64) error { return nil }
func (r fakeUsers) CountByInviter(context.Context, uint64) (int64, error) {
	return 0, nil
}
func (r fakeUsers) SoftDelete(context.Context, uint64, time.Time) error { return errNotImpl }

// fakeTokens 实现 store.TokenRepo。
type fakeTokens struct{ f *fakeStore }

func (r fakeTokens) Create(context.Context, *model.Token) error { return errNotImpl }
func (r fakeTokens) GetByID(_ context.Context, id uint64) (*model.Token, error) {
	r.f.mu.Lock()
	defer r.f.mu.Unlock()
	t, ok := r.f.tokens[id]
	if !ok {
		return nil, model.ErrNoRows
	}
	cp := *t
	return &cp, nil
}
func (r fakeTokens) GetByUUID(context.Context, string) (*model.Token, error) { return nil, errNotImpl }
func (r fakeTokens) GetByKeyHash(context.Context, string) (*model.Token, error) {
	return nil, errNotImpl
}
func (r fakeTokens) ListByUser(context.Context, uint64) ([]model.Token, error) {
	return nil, errNotImpl
}
func (r fakeTokens) ListAll(context.Context, int, int) ([]model.Token, error) { return nil, errNotImpl }
func (r fakeTokens) Update(context.Context, *model.Token) error               { return errNotImpl }
func (r fakeTokens) AddUsed(_ context.Context, tokenID uint64, delta int64) error {
	r.f.mu.Lock()
	defer r.f.mu.Unlock()
	t, ok := r.f.tokens[tokenID]
	if !ok {
		return model.ErrNoRows
	}
	t.QuotaUsed += delta
	return nil
}
func (r fakeTokens) TouchAccessed(context.Context, uint64, time.Time) error { return nil }
func (r fakeTokens) SoftDelete(context.Context, uint64, time.Time) error    { return errNotImpl }

// fakeHolds 实现 store.HoldRepo。
type fakeHolds struct{ f *fakeStore }

func (r fakeHolds) Create(_ context.Context, h *model.QuotaHold) error {
	r.f.mu.Lock()
	defer r.f.mu.Unlock()
	if r.f.failCreate != nil {
		return r.f.failCreate
	}
	if _, dup := r.f.holds[h.HoldID]; dup {
		return model.ErrDuplicate
	}
	cp := *h
	r.f.holds[h.HoldID] = &cp
	return nil
}
func (r fakeHolds) GetByHoldID(_ context.Context, holdID string) (*model.QuotaHold, error) {
	r.f.mu.Lock()
	defer r.f.mu.Unlock()
	h, ok := r.f.holds[holdID]
	if !ok {
		return nil, model.ErrNoRows
	}
	cp := *h
	return &cp, nil
}
func (r fakeHolds) UpdateState(_ context.Context, holdID, state string, _ time.Time) error {
	r.f.mu.Lock()
	defer r.f.mu.Unlock()
	h, ok := r.f.holds[holdID]
	if !ok {
		return model.ErrNoRows
	}
	h.State = state
	return nil
}
func (r fakeHolds) ListExpired(_ context.Context, now time.Time, limit int) ([]model.QuotaHold, error) {
	r.f.mu.Lock()
	defer r.f.mu.Unlock()
	var out []model.QuotaHold
	for _, h := range r.f.holds {
		if h.State == model.HoldStateHeld && !h.ExpiresAt.After(now) {
			out = append(out, *h)
			if len(out) >= limit {
				break
			}
		}
	}
	return out, nil
}
func (r fakeHolds) SumHeld(context.Context) (int64, error) {
	r.f.mu.Lock()
	defer r.f.mu.Unlock()
	var sum int64
	for _, h := range r.f.holds {
		if h.State == model.HoldStateHeld {
			sum += h.AmountMicro
		}
	}
	return sum, nil
}

// 其余仓储 stub（quota 不涉及，但必须满足 store.Store 接口）。
type stubChannels struct{}

func (stubChannels) Create(context.Context, *model.Channel) error { return errNotImpl }
func (stubChannels) GetByID(context.Context, uint64) (*model.Channel, error) {
	return nil, errNotImpl
}
func (stubChannels) List(context.Context, bool) ([]model.Channel, error) { return nil, errNotImpl }
func (stubChannels) ListByModel(context.Context, string, string) ([]model.Channel, error) {
	return nil, errNotImpl
}
func (stubChannels) Update(context.Context, *model.Channel) error { return errNotImpl }
func (stubChannels) SoftDelete(context.Context, uint64, time.Time) error {
	return errNotImpl
}
func (stubChannels) SetAbilities(context.Context, uint64, []string) error { return errNotImpl }
func (stubChannels) ListAbilities(context.Context, uint64) ([]model.ChannelAbility, error) {
	return nil, errNotImpl
}
func (stubChannels) SetStatus(context.Context, uint64, int8, string) error { return errNotImpl }

type stubModels struct{}

func (stubModels) Upsert(context.Context, *model.ModelInfo) error { return errNotImpl }
func (stubModels) GetBySlug(context.Context, string) (*model.ModelInfo, error) {
	return nil, errNotImpl
}
func (stubModels) List(context.Context, bool) ([]model.ModelInfo, error) { return nil, errNotImpl }
func (stubModels) Delete(context.Context, string) error                  { return errNotImpl }

type stubPricing struct{}

func (stubPricing) Upsert(context.Context, *model.ModelPricing) error { return errNotImpl }
func (stubPricing) Get(context.Context, string, string, time.Time) (*model.ModelPricing, error) {
	return nil, errNotImpl
}
func (stubPricing) ListByModel(context.Context, string) ([]model.ModelPricing, error) {
	return nil, errNotImpl
}
func (stubPricing) ListAll(context.Context) ([]model.ModelPricing, error) { return nil, errNotImpl }
func (stubPricing) Delete(context.Context, uint64) error                  { return errNotImpl }

type stubUsage struct{}

func (stubUsage) BatchInsert(context.Context, []model.UsageLog) error { return nil }
func (stubUsage) Query(context.Context, model.UsageQuery) ([]model.UsageLog, int64, error) {
	return nil, 0, nil
}
func (stubUsage) Summary(context.Context, model.UsageQuery) (model.UsageSummary, error) {
	return model.UsageSummary{}, nil
}
func (stubUsage) HourlyUpsert(context.Context, []model.UsageLog) error { return nil }
func (stubUsage) HourlyRange(context.Context, uint64, time.Time, time.Time) ([]model.UsageSummary, error) {
	return nil, nil
}
func (stubUsage) Count(context.Context) (int64, error) { return 0, nil }

type stubOrders struct{}

func (stubOrders) Create(context.Context, *model.Order) error { return errNotImpl }
func (stubOrders) GetByOrderNo(context.Context, string) (*model.Order, error) {
	return nil, errNotImpl
}
func (stubOrders) GetByProviderTradeNo(context.Context, string, string) (*model.Order, error) {
	return nil, errNotImpl
}
func (stubOrders) Update(context.Context, *model.Order) error { return errNotImpl }
func (stubOrders) List(context.Context, *uint64, string, int, int) ([]model.Order, int64, error) {
	return nil, 0, errNotImpl
}
func (stubOrders) ListPendingBefore(context.Context, time.Time, int) ([]model.Order, error) {
	return nil, errNotImpl
}

type stubRedemptions struct{}

func (stubRedemptions) CreateBatch(context.Context, []model.Redemption) error { return errNotImpl }
func (stubRedemptions) GetByCodeHash(context.Context, string) (*model.Redemption, error) {
	return nil, errNotImpl
}
func (stubRedemptions) Update(context.Context, *model.Redemption) error { return errNotImpl }
func (stubRedemptions) List(context.Context, string, string, int, int) ([]model.Redemption, int64, error) {
	return nil, 0, errNotImpl
}
func (stubRedemptions) ListExpired(context.Context, time.Time, int) ([]model.Redemption, error) {
	return nil, errNotImpl
}

type stubCommissions struct{}

func (stubCommissions) Create(context.Context, *model.Commission) error { return errNotImpl }
func (stubCommissions) ListByUser(context.Context, uint64, int, int) ([]model.Commission, int64, error) {
	return nil, 0, errNotImpl
}
func (stubCommissions) ListByState(context.Context, string, int, int) ([]model.Commission, int64, error) {
	return nil, 0, errNotImpl
}
func (stubCommissions) UpdateState(context.Context, uint64, string, time.Time) error {
	return errNotImpl
}
func (stubCommissions) SumByUser(context.Context, uint64) (int64, int64, error) {
	return 0, 0, errNotImpl
}

type stubWithdrawals struct{}

func (stubWithdrawals) Create(context.Context, *model.Withdrawal) error { return errNotImpl }
func (stubWithdrawals) List(context.Context, *uint64, string, int, int) ([]model.Withdrawal, int64, error) {
	return nil, 0, errNotImpl
}
func (stubWithdrawals) Update(context.Context, *model.Withdrawal) error { return errNotImpl }

type stubInvoices struct{}

func (stubInvoices) Create(context.Context, *model.Invoice) error { return errNotImpl }
func (stubInvoices) List(context.Context, *uint64, string, int, int) ([]model.Invoice, int64, error) {
	return nil, 0, errNotImpl
}
func (stubInvoices) Update(context.Context, *model.Invoice) error { return errNotImpl }

type stubSettings struct{}

func (stubSettings) Get(context.Context, string) (string, error)    { return "", model.ErrNoRows }
func (stubSettings) Set(context.Context, string, string) error      { return nil }
func (stubSettings) All(context.Context) (map[string]string, error) { return nil, nil }

type stubAudits struct{}

func (stubAudits) Append(context.Context, *model.AuditLog) error { return nil }
func (stubAudits) List(context.Context, int, int) ([]model.AuditLog, int64, error) {
	return nil, 0, nil
}

// ---------------------------------------------------------------- 测试辅助

func testConfig() *config.Config {
	cfg := config.Default()
	cfg.Billing.SafetyMargin = 0.03
	cfg.Usage.HoldTTL = 5 * time.Minute
	return cfg
}

func newTestService(t *testing.T) (*ServiceImpl, *fakeStore) {
	t.Helper()
	st := newFakeStore()
	st.user(1, 1_000_000)
	st.token(10, 1)
	svc, err := New(testConfig(), st, cache.NewMemory(), slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return svc, st
}

// ---------------------------------------------------------------- 用例

func TestReserveSettle(t *testing.T) {
	svc, st := newTestService(t)
	ctx := context.Background()

	res, err := svc.Reserve(ctx, ReserveInput{UserID: 1, TokenID: 10, AmountMicro: 300_000})
	if err != nil {
		t.Fatalf("Reserve: %v", err)
	}
	if len(res.HoldID) != 26 {
		t.Fatalf("hold_id 应为 26 位，得到 %q", res.HoldID)
	}
	if got := st.balance(1); got != 700_000 {
		t.Fatalf("预扣后余额应为 700000，得到 %d", got)
	}
	if got := st.holdState(res.HoldID); got != model.HoldStateHeld {
		t.Fatalf("预扣状态应为 held，得到 %q", got)
	}
	if !res.ExpiresAt.After(time.Now()) {
		t.Fatalf("过期时间应在未来")
	}
	// 缓存副本应可读。
	if h, ok := svc.HoldFromCache(ctx, res.HoldID); !ok || h.AmountMicro != 300_000 {
		t.Fatalf("缓存中的预扣副本不正确: ok=%v hold=%+v", ok, h)
	}

	actual, err := svc.Settle(ctx, res, 120_000)
	if err != nil {
		t.Fatalf("Settle: %v", err)
	}
	if actual != 120_000 {
		t.Fatalf("实际扣款应为 120000，得到 %d", actual)
	}
	if got := st.balance(1); got != 880_000 {
		t.Fatalf("结算后余额应为 880000，得到 %d", got)
	}
	if got := st.tokenUsed(10); got != 120_000 {
		t.Fatalf("令牌已用应为 120000，得到 %d", got)
	}
	if got := st.holdState(res.HoldID); got != model.HoldStateSettled {
		t.Fatalf("预扣状态应为 settled，得到 %q", got)
	}
	if _, ok := svc.HoldFromCache(ctx, res.HoldID); ok {
		t.Fatalf("结算后缓存副本应被删除")
	}
}

func TestSettleOverspend(t *testing.T) {
	svc, st := newTestService(t)
	ctx := context.Background()

	res, err := svc.Reserve(ctx, ReserveInput{UserID: 1, TokenID: 10, AmountMicro: 100_000})
	if err != nil {
		t.Fatalf("Reserve: %v", err)
	}
	// 实际超过预扣：差额补扣。
	if _, err := svc.Settle(ctx, res, 150_000); err != nil {
		t.Fatalf("Settle: %v", err)
	}
	if got := st.balance(1); got != 1_000_000-150_000 {
		t.Fatalf("超支结算后余额应为 850000，得到 %d", got)
	}
}

func TestSettleIdempotent(t *testing.T) {
	svc, st := newTestService(t)
	ctx := context.Background()

	res, err := svc.Reserve(ctx, ReserveInput{UserID: 1, TokenID: 10, AmountMicro: 200_000})
	if err != nil {
		t.Fatalf("Reserve: %v", err)
	}
	if _, err := svc.Settle(ctx, res, 50_000); err != nil {
		t.Fatalf("首次 Settle: %v", err)
	}
	balance := st.balance(1)
	again, err := svc.Settle(ctx, res, 50_000)
	if err != nil {
		t.Fatalf("重复 Settle 不应报错: %v", err)
	}
	if again != 0 {
		t.Fatalf("重复 Settle 应返回 0，得到 %d", again)
	}
	if got := st.balance(1); got != balance {
		t.Fatalf("重复 Settle 不应改变余额: %d → %d", balance, got)
	}
}

func TestRelease(t *testing.T) {
	svc, st := newTestService(t)
	ctx := context.Background()

	res, err := svc.Reserve(ctx, ReserveInput{UserID: 1, TokenID: 10, AmountMicro: 250_000})
	if err != nil {
		t.Fatalf("Reserve: %v", err)
	}
	if err := svc.Release(ctx, res); err != nil {
		t.Fatalf("Release: %v", err)
	}
	if got := st.balance(1); got != 1_000_000 {
		t.Fatalf("释放后余额应回到 1000000，得到 %d", got)
	}
	if got := st.holdState(res.HoldID); got != model.HoldStateReleased {
		t.Fatalf("预扣状态应为 released，得到 %q", got)
	}
	// 重复释放：幂等，不重复退款。
	if err := svc.Release(ctx, res); err != nil {
		t.Fatalf("重复 Release 不应报错: %v", err)
	}
	if got := st.balance(1); got != 1_000_000 {
		t.Fatalf("重复 Release 不应重复退款，余额 %d", got)
	}
}

func TestReserveInsufficient(t *testing.T) {
	svc, st := newTestService(t)
	ctx := context.Background()

	_, err := svc.Reserve(ctx, ReserveInput{UserID: 1, TokenID: 10, AmountMicro: 2_000_000})
	if err == nil {
		t.Fatalf("余额不足应返回错误")
	}
	ge := model.AsError(err)
	if ge.HTTPStatus != 402 || ge.Code != model.ErrQuotaExhausted {
		t.Fatalf("期望 402 quota_exhausted，得到 %d %s", ge.HTTPStatus, ge.Code)
	}
	if got := st.balance(1); got != 1_000_000 {
		t.Fatalf("余额不足时不应扣款，余额 %d", got)
	}
	if st.holdCount() != 0 {
		t.Fatalf("余额不足时不应落预扣记录")
	}
}

func TestReserveRollbackWhenAddQuotaFails(t *testing.T) {
	svc, st := newTestService(t)
	ctx := context.Background()
	st.failAddQuota = errors.New("db down")

	_, err := svc.Reserve(ctx, ReserveInput{UserID: 1, TokenID: 10, AmountMicro: 100_000})
	if err == nil {
		t.Fatalf("扣额度失败时 Reserve 应返回错误")
	}
	// 关键：hold 被回滚为 released，ReapExpired 不会二次退款。
	st.mu.Lock()
	n := len(st.holds)
	st.mu.Unlock()
	if n != 1 {
		t.Fatalf("期望落 1 条预扣记录，得到 %d", n)
	}
	for id := range st.holds {
		if got := st.holdState(id); got != model.HoldStateReleased {
			t.Fatalf("扣额度失败后预扣应回滚为 released，得到 %q", got)
		}
	}
}

func TestReserveHoldCreateFails(t *testing.T) {
	svc, st := newTestService(t)
	ctx := context.Background()
	st.failCreate = errors.New("write conflict")

	if _, err := svc.Reserve(ctx, ReserveInput{UserID: 1, TokenID: 10, AmountMicro: 100_000}); err == nil {
		t.Fatalf("落预扣失败应返回错误")
	}
	if got := st.balance(1); got != 1_000_000 {
		t.Fatalf("落预扣失败时不应扣款，余额 %d", got)
	}
}

func TestReapExpired(t *testing.T) {
	svc, st := newTestService(t)
	ctx := context.Background()

	frozen := time.Now().UTC().Add(-time.Hour)
	svc.now = func() time.Time { return frozen }
	res, err := svc.Reserve(ctx, ReserveInput{UserID: 1, TokenID: 10, AmountMicro: 400_000, TTL: time.Minute})
	if err != nil {
		t.Fatalf("Reserve: %v", err)
	}
	if got := st.balance(1); got != 600_000 {
		t.Fatalf("预扣后余额应为 600000，得到 %d", got)
	}

	svc.now = time.Now
	n, err := svc.ReapExpired(ctx, time.Now().UTC(), 10)
	if err != nil {
		t.Fatalf("ReapExpired: %v", err)
	}
	if n != 1 {
		t.Fatalf("应回收 1 条，得到 %d", n)
	}
	if got := st.balance(1); got != 1_000_000 {
		t.Fatalf("回收后余额应回到 1000000，得到 %d", got)
	}
	if got := st.holdState(res.HoldID); got != model.HoldStateReleased {
		t.Fatalf("回收后状态应为 released，得到 %q", got)
	}
}

func TestBalance(t *testing.T) {
	svc, _ := newTestService(t)
	got, err := svc.Balance(context.Background(), 1)
	if err != nil {
		t.Fatalf("Balance: %v", err)
	}
	if got != 1_000_000 {
		t.Fatalf("余额应为 1000000，得到 %d", got)
	}
	if _, err := svc.Balance(context.Background(), 999); err == nil {
		t.Fatalf("不存在的用户应报错")
	}
}

func TestHoldIDShape(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	id1, err := newHoldID(now)
	if err != nil {
		t.Fatalf("newHoldID: %v", err)
	}
	if len(id1) != 26 {
		t.Fatalf("hold_id 长度应为 26，得到 %d (%q)", len(id1), id1)
	}
	ts, ok := ParseHoldIDTS(id1)
	if !ok {
		t.Fatalf("解析 hold_id 时间戳失败")
	}
	if d := ts.Sub(now.Truncate(time.Millisecond)); d > 2*time.Millisecond || d < -2*time.Millisecond {
		t.Fatalf("hold_id 时间戳偏差过大: %v", d)
	}
	seen := map[string]bool{id1: true}
	for i := 0; i < 500; i++ {
		id, err := newHoldID(now)
		if err != nil {
			t.Fatalf("newHoldID: %v", err)
		}
		if seen[id] {
			t.Fatalf("hold_id 出现重复: %s", id)
		}
		seen[id] = true
	}
}
