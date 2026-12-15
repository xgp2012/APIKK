package auth

// 本文件是 auth 包单测专用的最小内存 store.Store 假实现。
// 目的：internal/store/mem 由另一位开发者并行编写、可能尚不存在，auth 的测试不能依赖它。
// 约定：
//   - 只实现测试实际用到的方法（Users/Tokens/Settings）；
//   - 其余仓储以 panic("unused") 占位，保证接口完整性且任何误用立即暴露；
//   - 所有读操作返回副本，模拟真实仓储「不做隐式回写」的语义。

import (
	"context"
	"sync"
	"time"

	"github.com/gatehub/gatehub/internal/model"
	"github.com/gatehub/gatehub/internal/store"
)

// fakeDB 单测数据集（仅在测试进程内存在）。
type fakeDB struct {
	mu       sync.Mutex
	seq      uint64
	users    map[uint64]*model.User
	tokens   map[uint64]*model.Token
	settings map[string]string
	now      func() time.Time
}

func newFakeDB() *fakeDB {
	return &fakeDB{
		users:    make(map[uint64]*model.User),
		tokens:   make(map[uint64]*model.Token),
		settings: make(map[string]string),
		now:      time.Now,
	}
}

// nextID 分配自增主键（调用方必须已持有 db.mu）。
func (db *fakeDB) nextID() uint64 {
	db.seq++
	return db.seq
}

// fakeStore 实现 store.Store。
type fakeStore struct {
	db *fakeDB
}

func (f *fakeStore) Users() store.UserRepo       { return &fakeUsers{db: f.db} }
func (f *fakeStore) Tokens() store.TokenRepo     { return &fakeTokens{db: f.db} }
func (f *fakeStore) Settings() store.SettingRepo { return &fakeSettings{db: f.db} }

func (f *fakeStore) Channels() store.ChannelRepo       { return stubChannelRepo{} }
func (f *fakeStore) Models() store.ModelRepo           { return stubModelRepo{} }
func (f *fakeStore) Pricing() store.PricingRepo        { return stubPricingRepo{} }
func (f *fakeStore) Usage() store.UsageRepo            { return stubUsageRepo{} }
func (f *fakeStore) Holds() store.HoldRepo             { return stubHoldRepo{} }
func (f *fakeStore) Orders() store.OrderRepo           { return stubOrderRepo{} }
func (f *fakeStore) Redemptions() store.RedemptionRepo { return stubRedemptionRepo{} }
func (f *fakeStore) Commissions() store.CommissionRepo { return stubCommissionRepo{} }
func (f *fakeStore) Withdrawals() store.WithdrawalRepo { return stubWithdrawalRepo{} }
func (f *fakeStore) Invoices() store.InvoiceRepo       { return stubInvoiceRepo{} }
func (f *fakeStore) Audits() store.AuditRepo           { return stubAuditRepo{} }

func (f *fakeStore) Ping(context.Context) error                 { return nil }
func (f *fakeStore) SchemaVersion(context.Context) (int, error) { return 1, nil }
func (f *fakeStore) Close() error                               { return nil }

var _ store.Store = (*fakeStore)(nil)

// ---------------------------------------------------------------- users

type fakeUsers struct{ db *fakeDB }

func copyUser(u *model.User) *model.User {
	if u == nil {
		return nil
	}
	cp := *u
	if u.Email != nil {
		e := *u.Email
		cp.Email = &e
	}
	if u.PasswordHash != nil {
		p := *u.PasswordHash
		cp.PasswordHash = &p
	}
	if u.LastLoginAt != nil {
		t := *u.LastLoginAt
		cp.LastLoginAt = &t
	}
	return &cp
}

func (r *fakeUsers) Create(_ context.Context, u *model.User) error {
	if u == nil {
		return model.ErrNoRows
	}
	r.db.mu.Lock()
	defer r.db.mu.Unlock()
	for _, ex := range r.db.users {
		if ex.Username == u.Username {
			return model.ErrDuplicate
		}
		if u.Email != nil && ex.Email != nil && *ex.Email == *u.Email {
			return model.ErrDuplicate
		}
		if u.InviteCode != "" && ex.InviteCode == u.InviteCode {
			return model.ErrDuplicate
		}
	}
	u.ID = r.db.nextID()
	if u.UUID == "" {
		uuid, err := newUUIDv4()
		if err != nil {
			return err
		}
		u.UUID = uuid
	}
	if u.CreatedAt.IsZero() {
		u.CreatedAt = r.db.now()
	}
	r.db.users[u.ID] = copyUser(u)
	return nil
}

func (r *fakeUsers) GetByID(_ context.Context, id uint64) (*model.User, error) {
	r.db.mu.Lock()
	defer r.db.mu.Unlock()
	u, ok := r.db.users[id]
	if !ok {
		return nil, model.ErrNoRows
	}
	return copyUser(u), nil
}

func (r *fakeUsers) GetByUUID(_ context.Context, uuid string) (*model.User, error) {
	r.db.mu.Lock()
	defer r.db.mu.Unlock()
	for _, u := range r.db.users {
		if u.UUID == uuid {
			return copyUser(u), nil
		}
	}
	return nil, model.ErrNoRows
}

func (r *fakeUsers) GetByUsername(_ context.Context, username string) (*model.User, error) {
	r.db.mu.Lock()
	defer r.db.mu.Unlock()
	for _, u := range r.db.users {
		if u.Username == username {
			return copyUser(u), nil
		}
	}
	return nil, model.ErrNoRows
}

func (r *fakeUsers) GetByEmail(_ context.Context, email string) (*model.User, error) {
	r.db.mu.Lock()
	defer r.db.mu.Unlock()
	for _, u := range r.db.users {
		if u.Email != nil && *u.Email == email {
			return copyUser(u), nil
		}
	}
	return nil, model.ErrNoRows
}

func (r *fakeUsers) GetByInviteCode(_ context.Context, code string) (*model.User, error) {
	r.db.mu.Lock()
	defer r.db.mu.Unlock()
	for _, u := range r.db.users {
		if u.InviteCode == code {
			return copyUser(u), nil
		}
	}
	return nil, model.ErrNoRows
}

func (r *fakeUsers) Update(_ context.Context, u *model.User) error {
	if u == nil {
		return model.ErrNoRows
	}
	r.db.mu.Lock()
	defer r.db.mu.Unlock()
	if _, ok := r.db.users[u.ID]; !ok {
		return model.ErrNoRows
	}
	r.db.users[u.ID] = copyUser(u)
	return nil
}

func (r *fakeUsers) List(context.Context, store.UserQuery) ([]model.User, int64, error) {
	panic("unused: UserRepo.List")
}

func (r *fakeUsers) AddQuota(context.Context, uint64, int64) (int64, error) {
	panic("unused: UserRepo.AddQuota")
}

func (r *fakeUsers) AddConsumed(context.Context, uint64, int64) error {
	panic("unused: UserRepo.AddConsumed")
}

func (r *fakeUsers) CountByInviter(context.Context, uint64) (int64, error) {
	panic("unused: UserRepo.CountByInviter")
}

func (r *fakeUsers) SoftDelete(context.Context, uint64, time.Time) error {
	panic("unused: UserRepo.SoftDelete")
}

var _ store.UserRepo = (*fakeUsers)(nil)

// ---------------------------------------------------------------- tokens

type fakeTokens struct{ db *fakeDB }

func copyToken(t *model.Token) *model.Token {
	if t == nil {
		return nil
	}
	cp := *t
	if t.Group != nil {
		g := *t.Group
		cp.Group = &g
	}
	if t.ExpiresAt != nil {
		e := *t.ExpiresAt
		cp.ExpiresAt = &e
	}
	if t.AccessedAt != nil {
		a := *t.AccessedAt
		cp.AccessedAt = &a
	}
	return &cp
}

func (r *fakeTokens) Create(_ context.Context, t *model.Token) error {
	if t == nil {
		return model.ErrNoRows
	}
	r.db.mu.Lock()
	defer r.db.mu.Unlock()
	for _, ex := range r.db.tokens {
		if ex.KeyHash == t.KeyHash {
			return model.ErrDuplicate
		}
	}
	t.ID = r.db.nextID()
	if t.UUID == "" {
		uuid, err := newUUIDv4()
		if err != nil {
			return err
		}
		t.UUID = uuid
	}
	if t.CreatedAt.IsZero() {
		t.CreatedAt = r.db.now()
	}
	r.db.tokens[t.ID] = copyToken(t)
	return nil
}

func (r *fakeTokens) GetByID(_ context.Context, id uint64) (*model.Token, error) {
	r.db.mu.Lock()
	defer r.db.mu.Unlock()
	t, ok := r.db.tokens[id]
	if !ok {
		return nil, model.ErrNoRows
	}
	return copyToken(t), nil
}

func (r *fakeTokens) GetByUUID(_ context.Context, uuid string) (*model.Token, error) {
	r.db.mu.Lock()
	defer r.db.mu.Unlock()
	for _, t := range r.db.tokens {
		if t.UUID == uuid {
			return copyToken(t), nil
		}
	}
	return nil, model.ErrNoRows
}

func (r *fakeTokens) GetByKeyHash(_ context.Context, hash string) (*model.Token, error) {
	r.db.mu.Lock()
	defer r.db.mu.Unlock()
	for _, t := range r.db.tokens {
		if t.KeyHash == hash {
			return copyToken(t), nil
		}
	}
	return nil, model.ErrNoRows
}

func (r *fakeTokens) Update(_ context.Context, t *model.Token) error {
	if t == nil {
		return model.ErrNoRows
	}
	r.db.mu.Lock()
	defer r.db.mu.Unlock()
	if _, ok := r.db.tokens[t.ID]; !ok {
		return model.ErrNoRows
	}
	r.db.tokens[t.ID] = copyToken(t)
	return nil
}

func (r *fakeTokens) TouchAccessed(_ context.Context, id uint64, at time.Time) error {
	r.db.mu.Lock()
	defer r.db.mu.Unlock()
	if t, ok := r.db.tokens[id]; ok {
		ts := at
		t.AccessedAt = &ts
	}
	return nil
}

func (r *fakeTokens) ListByUser(context.Context, uint64) ([]model.Token, error) {
	panic("unused: TokenRepo.ListByUser")
}

func (r *fakeTokens) ListAll(context.Context, int, int) ([]model.Token, error) {
	panic("unused: TokenRepo.ListAll")
}

func (r *fakeTokens) AddUsed(context.Context, uint64, int64) error {
	panic("unused: TokenRepo.AddUsed")
}

func (r *fakeTokens) SoftDelete(context.Context, uint64, time.Time) error {
	panic("unused: TokenRepo.SoftDelete")
}

var _ store.TokenRepo = (*fakeTokens)(nil)

// ---------------------------------------------------------------- settings

type fakeSettings struct{ db *fakeDB }

func (r *fakeSettings) Get(_ context.Context, key string) (string, error) {
	r.db.mu.Lock()
	defer r.db.mu.Unlock()
	v, ok := r.db.settings[key]
	if !ok {
		return "", model.ErrNoRows
	}
	return v, nil
}

func (r *fakeSettings) Set(_ context.Context, key, value string) error {
	r.db.mu.Lock()
	defer r.db.mu.Unlock()
	r.db.settings[key] = value
	return nil
}

func (r *fakeSettings) All(_ context.Context) (map[string]string, error) {
	r.db.mu.Lock()
	defer r.db.mu.Unlock()
	out := make(map[string]string, len(r.db.settings))
	for k, v := range r.db.settings {
		out[k] = v
	}
	return out, nil
}

var _ store.SettingRepo = (*fakeSettings)(nil)

// ---------------------------------------------------------------- 未使用的仓储占位
// 说明：未参与测试的方法一律 panic，任何误用都会立刻暴露，而不是静默返回零值。

type stubChannelRepo struct{}

func (stubChannelRepo) Create(context.Context, *model.Channel) error {
	panic("unused store method: ChannelRepo.Create")
}
func (stubChannelRepo) GetByID(context.Context, uint64) (*model.Channel, error) {
	panic("unused store method: ChannelRepo.GetByID")
}
func (stubChannelRepo) List(context.Context, bool) ([]model.Channel, error) {
	panic("unused store method: ChannelRepo.List")
}
func (stubChannelRepo) ListByModel(context.Context, string, string) ([]model.Channel, error) {
	panic("unused store method: ChannelRepo.ListByModel")
}
func (stubChannelRepo) Update(context.Context, *model.Channel) error {
	panic("unused store method: ChannelRepo.Update")
}
func (stubChannelRepo) SoftDelete(context.Context, uint64, time.Time) error {
	panic("unused store method: ChannelRepo.SoftDelete")
}
func (stubChannelRepo) SetAbilities(context.Context, uint64, []string) error {
	panic("unused store method: ChannelRepo.SetAbilities")
}
func (stubChannelRepo) ListAbilities(context.Context, uint64) ([]model.ChannelAbility, error) {
	panic("unused store method: ChannelRepo.ListAbilities")
}
func (stubChannelRepo) SetStatus(context.Context, uint64, int8, string) error {
	panic("unused store method: ChannelRepo.SetStatus")
}

type stubModelRepo struct{}

func (stubModelRepo) Upsert(context.Context, *model.ModelInfo) error {
	panic("unused store method: ModelRepo.Upsert")
}
func (stubModelRepo) GetBySlug(context.Context, string) (*model.ModelInfo, error) {
	panic("unused store method: ModelRepo.GetBySlug")
}
func (stubModelRepo) List(context.Context, bool) ([]model.ModelInfo, error) {
	panic("unused store method: ModelRepo.List")
}
func (stubModelRepo) Delete(context.Context, string) error {
	panic("unused store method: ModelRepo.Delete")
}

type stubPricingRepo struct{}

func (stubPricingRepo) Upsert(context.Context, *model.ModelPricing) error {
	panic("unused store method: PricingRepo.Upsert")
}
func (stubPricingRepo) Get(context.Context, string, string, time.Time) (*model.ModelPricing, error) {
	panic("unused store method: PricingRepo.Get")
}
func (stubPricingRepo) ListByModel(context.Context, string) ([]model.ModelPricing, error) {
	panic("unused store method: PricingRepo.ListByModel")
}
func (stubPricingRepo) ListAll(context.Context) ([]model.ModelPricing, error) {
	panic("unused store method: PricingRepo.ListAll")
}
func (stubPricingRepo) Delete(context.Context, uint64) error {
	panic("unused store method: PricingRepo.Delete")
}

type stubUsageRepo struct{}

func (stubUsageRepo) BatchInsert(context.Context, []model.UsageLog) error {
	panic("unused store method: UsageRepo.BatchInsert")
}
func (stubUsageRepo) Query(context.Context, model.UsageQuery) ([]model.UsageLog, int64, error) {
	panic("unused store method: UsageRepo.Query")
}
func (stubUsageRepo) Summary(context.Context, model.UsageQuery) (model.UsageSummary, error) {
	panic("unused store method: UsageRepo.Summary")
}
func (stubUsageRepo) HourlyUpsert(context.Context, []model.UsageLog) error {
	panic("unused store method: UsageRepo.HourlyUpsert")
}
func (stubUsageRepo) HourlyRange(context.Context, uint64, time.Time, time.Time) ([]model.UsageSummary, error) {
	panic("unused store method: UsageRepo.HourlyRange")
}
func (stubUsageRepo) Count(context.Context) (int64, error) {
	panic("unused store method: UsageRepo.Count")
}

type stubHoldRepo struct{}

func (stubHoldRepo) Create(context.Context, *model.QuotaHold) error {
	panic("unused store method: HoldRepo.Create")
}
func (stubHoldRepo) GetByHoldID(context.Context, string) (*model.QuotaHold, error) {
	panic("unused store method: HoldRepo.GetByHoldID")
}
func (stubHoldRepo) UpdateState(context.Context, string, string, time.Time) error {
	panic("unused store method: HoldRepo.UpdateState")
}
func (stubHoldRepo) ListExpired(context.Context, time.Time, int) ([]model.QuotaHold, error) {
	panic("unused store method: HoldRepo.ListExpired")
}
func (stubHoldRepo) SumHeld(context.Context) (int64, error) {
	panic("unused store method: HoldRepo.SumHeld")
}

type stubOrderRepo struct{}

func (stubOrderRepo) Create(context.Context, *model.Order) error {
	panic("unused store method: OrderRepo.Create")
}
func (stubOrderRepo) GetByOrderNo(context.Context, string) (*model.Order, error) {
	panic("unused store method: OrderRepo.GetByOrderNo")
}
func (stubOrderRepo) GetByProviderTradeNo(context.Context, string, string) (*model.Order, error) {
	panic("unused store method: OrderRepo.GetByProviderTradeNo")
}
func (stubOrderRepo) Update(context.Context, *model.Order) error {
	panic("unused store method: OrderRepo.Update")
}
func (stubOrderRepo) List(context.Context, *uint64, string, int, int) ([]model.Order, int64, error) {
	panic("unused store method: OrderRepo.List")
}
func (stubOrderRepo) ListPendingBefore(context.Context, time.Time, int) ([]model.Order, error) {
	panic("unused store method: OrderRepo.ListPendingBefore")
}

type stubRedemptionRepo struct{}

func (stubRedemptionRepo) CreateBatch(context.Context, []model.Redemption) error {
	panic("unused store method: RedemptionRepo.CreateBatch")
}
func (stubRedemptionRepo) GetByCodeHash(context.Context, string) (*model.Redemption, error) {
	panic("unused store method: RedemptionRepo.GetByCodeHash")
}
func (stubRedemptionRepo) Update(context.Context, *model.Redemption) error {
	panic("unused store method: RedemptionRepo.Update")
}
func (stubRedemptionRepo) List(context.Context, string, string, int, int) ([]model.Redemption, int64, error) {
	panic("unused store method: RedemptionRepo.List")
}
func (stubRedemptionRepo) ListExpired(context.Context, time.Time, int) ([]model.Redemption, error) {
	panic("unused store method: RedemptionRepo.ListExpired")
}

type stubCommissionRepo struct{}

func (stubCommissionRepo) Create(context.Context, *model.Commission) error {
	panic("unused store method: CommissionRepo.Create")
}
func (stubCommissionRepo) ListByUser(context.Context, uint64, int, int) ([]model.Commission, int64, error) {
	panic("unused store method: CommissionRepo.ListByUser")
}
func (stubCommissionRepo) ListByState(context.Context, string, int, int) ([]model.Commission, int64, error) {
	panic("unused store method: CommissionRepo.ListByState")
}
func (stubCommissionRepo) UpdateState(context.Context, uint64, string, time.Time) error {
	panic("unused store method: CommissionRepo.UpdateState")
}
func (stubCommissionRepo) SumByUser(context.Context, uint64) (int64, int64, error) {
	panic("unused store method: CommissionRepo.SumByUser")
}

type stubWithdrawalRepo struct{}

func (stubWithdrawalRepo) Create(context.Context, *model.Withdrawal) error {
	panic("unused store method: WithdrawalRepo.Create")
}
func (stubWithdrawalRepo) List(context.Context, *uint64, string, int, int) ([]model.Withdrawal, int64, error) {
	panic("unused store method: WithdrawalRepo.List")
}
func (stubWithdrawalRepo) Update(context.Context, *model.Withdrawal) error {
	panic("unused store method: WithdrawalRepo.Update")
}

type stubInvoiceRepo struct{}

func (stubInvoiceRepo) Create(context.Context, *model.Invoice) error {
	panic("unused store method: InvoiceRepo.Create")
}
func (stubInvoiceRepo) List(context.Context, *uint64, string, int, int) ([]model.Invoice, int64, error) {
	panic("unused store method: InvoiceRepo.List")
}
func (stubInvoiceRepo) Update(context.Context, *model.Invoice) error {
	panic("unused store method: InvoiceRepo.Update")
}

type stubAuditRepo struct{}

func (stubAuditRepo) Append(context.Context, *model.AuditLog) error {
	panic("unused store method: AuditRepo.Append")
}
func (stubAuditRepo) List(context.Context, int, int) ([]model.AuditLog, int64, error) {
	panic("unused store method: AuditRepo.List")
}
