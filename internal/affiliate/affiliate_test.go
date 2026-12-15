package affiliate

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/gatehub/gatehub/internal/config"
	"github.com/gatehub/gatehub/internal/model"
	"github.com/gatehub/gatehub/internal/store"
)

// fixedNow 测试统一时钟（UTC，避免本地时区影响冷却期计算）。
var fixedNow = time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)

// ---------------------------------------------------------------------------
// 最小 fake store：只实现被测代码用到的 Users / Commissions，其余一律 panic，
// 以保证「新增依赖」时会立刻在测试里暴露。
// ---------------------------------------------------------------------------

type fakeStore struct {
	users       *fakeUserRepo
	commissions *fakeCommissionRepo
}

func newFakeStore() *fakeStore {
	return &fakeStore{
		users:       &fakeUserRepo{users: make(map[uint64]*model.User)},
		commissions: &fakeCommissionRepo{},
	}
}

func (f *fakeStore) Users() store.UserRepo             { return f.users }
func (f *fakeStore) Commissions() store.CommissionRepo { return f.commissions }

func (f *fakeStore) Tokens() store.TokenRepo     { panic("fakeStore: Tokens 未使用") }
func (f *fakeStore) Channels() store.ChannelRepo { panic("fakeStore: Channels 未使用") }
func (f *fakeStore) Models() store.ModelRepo     { panic("fakeStore: Models 未使用") }
func (f *fakeStore) Pricing() store.PricingRepo  { panic("fakeStore: Pricing 未使用") }
func (f *fakeStore) Usage() store.UsageRepo      { panic("fakeStore: Usage 未使用") }
func (f *fakeStore) Holds() store.HoldRepo       { panic("fakeStore: Holds 未使用") }
func (f *fakeStore) Orders() store.OrderRepo     { panic("fakeStore: Orders 未使用") }
func (f *fakeStore) Redemptions() store.RedemptionRepo {
	panic("fakeStore: Redemptions 未使用")
}
func (f *fakeStore) Withdrawals() store.WithdrawalRepo { panic("fakeStore: Withdrawals 未使用") }
func (f *fakeStore) Invoices() store.InvoiceRepo       { panic("fakeStore: Invoices 未使用") }
func (f *fakeStore) Settings() store.SettingRepo       { panic("fakeStore: Settings 未使用") }
func (f *fakeStore) Audits() store.AuditRepo           { panic("fakeStore: Audits 未使用") }

func (f *fakeStore) Ping(ctx context.Context) error                 { return nil }
func (f *fakeStore) SchemaVersion(ctx context.Context) (int, error) { return 1, nil }
func (f *fakeStore) Close() error                                   { return nil }

// fakeUserRepo 只读用户仓储。
type fakeUserRepo struct {
	users map[uint64]*model.User
}

func (r *fakeUserRepo) GetByID(ctx context.Context, id uint64) (*model.User, error) {
	u, ok := r.users[id]
	if !ok {
		return nil, model.ErrNoRows
	}
	cp := *u
	return &cp, nil
}

func (r *fakeUserRepo) Create(ctx context.Context, u *model.User) error {
	panic("fake users: Create 未使用")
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
func (r *fakeUserRepo) List(ctx context.Context, q store.UserQuery) ([]model.User, int64, error) {
	panic("fake users: List 未使用")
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

// fakeCommissionRepo 内存佣金仓储，按 (order_id,user_id,level) 模拟唯一键。
type fakeCommissionRepo struct {
	items  []model.Commission
	nextID uint64
}

func (r *fakeCommissionRepo) Create(ctx context.Context, c *model.Commission) error {
	for _, it := range r.items {
		if it.OrderID == c.OrderID && it.UserID == c.UserID && it.Level == c.Level {
			return model.ErrDuplicate
		}
	}
	r.nextID++
	c.ID = r.nextID
	if c.State == "" {
		c.State = model.CommissionPending
	}
	if c.CreatedAt.IsZero() {
		c.CreatedAt = time.Now().UTC()
	}
	r.items = append(r.items, *c)
	return nil
}

func (r *fakeCommissionRepo) ListByState(ctx context.Context, state string, limit, offset int) ([]model.Commission, int64, error) {
	filtered := make([]model.Commission, 0, len(r.items))
	for _, it := range r.items {
		if it.State == state {
			filtered = append(filtered, it)
		}
	}
	total := int64(len(filtered))
	if offset >= len(filtered) {
		return nil, total, nil
	}
	if limit <= 0 {
		limit = len(filtered)
	}
	end := offset + limit
	if end > len(filtered) {
		end = len(filtered)
	}
	out := make([]model.Commission, end-offset)
	copy(out, filtered[offset:end])
	return out, total, nil
}

func (r *fakeCommissionRepo) UpdateState(ctx context.Context, id uint64, state string, at time.Time) error {
	for i := range r.items {
		if r.items[i].ID == id {
			r.items[i].State = state
			t := at
			r.items[i].SettledAt = &t
			return nil
		}
	}
	return model.ErrNoRows
}

func (r *fakeCommissionRepo) ListByUser(ctx context.Context, userID uint64, limit, offset int) ([]model.Commission, int64, error) {
	panic("fake commissions: ListByUser 未使用")
}
func (r *fakeCommissionRepo) SumByUser(ctx context.Context, userID uint64) (int64, int64, error) {
	panic("fake commissions: SumByUser 未使用")
}

// ---------------------------------------------------------------------------
// 测试辅助
// ---------------------------------------------------------------------------

// ptr 返回指针（泛型辅助，避免每处声明临时变量）。
func ptr[T any](v T) *T { return &v }

// newUser 造测试用户。
func newUser(id uint64, inviter *uint64, ip string) *model.User {
	return &model.User{
		ID:          id,
		UUID:        "u-" + itoa(id),
		Username:    "user" + itoa(id),
		Role:        model.RoleUser,
		Group:       "default",
		Status:      model.UserStatusActive,
		InviteCode:  "INV" + itoa(id),
		InviterID:   inviter,
		LastLoginIP: ip,
		CreatedAt:   fixedNow.Add(-30 * 24 * time.Hour),
	}
}

// itoa 极简整数转字符串（测试展示用，避免额外 import 依赖）。
func itoa(v uint64) string {
	if v == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	return string(buf[i:])
}

// newTestService 构造带固定时钟与静默 logger 的服务。
func newTestService(t *testing.T, cfg *config.Config, users ...*model.User) (*Service, *fakeStore) {
	t.Helper()
	if cfg == nil {
		cfg = config.Default()
	}
	st := newFakeStore()
	for _, u := range users {
		st.users.users[u.ID] = u
	}
	svc := New(cfg, st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	svc.now = func() time.Time { return fixedNow }
	return svc, st
}

// paidOrder 造已支付订单。
func paidOrder(id, userID uint64, amountMicro int64) *model.Order {
	return &model.Order{
		ID:          id,
		OrderNo:     "GH2026121500" + itoa(id),
		UserID:      userID,
		Kind:        model.OrderKindRecharge,
		AmountMicro: amountMicro,
		CreditMicro: amountMicro,
		Status:      model.OrderStatusPaid,
		Provider:    model.PayProviderEpay,
		CreatedAt:   fixedNow.Add(-time.Hour),
	}
}

// addCommission 直接注入历史佣金（用于结算测试）。
func addCommission(r *fakeCommissionRepo, id uint64, userID uint64, state string, amountMicro int64, createdAt time.Time) *model.Commission {
	c := &model.Commission{
		ID:          id,
		UserID:      userID,
		FromUserID:  userID + 100,
		OrderID:     id,
		Level:       1,
		AmountMicro: amountMicro,
		State:       state,
		CreatedAt:   createdAt,
	}
	r.items = append(r.items, *c)
	return c
}

// ---------------------------------------------------------------------------
// OnOrderPaid：金额、层级、拦截与幂等
// ---------------------------------------------------------------------------

// TestOnOrderPaidTwoLevels 一级 8% / 二级 2%，基数取实付 amount_micro，向下取整。
func TestOnOrderPaidTwoLevels(t *testing.T) {
	buyer := newUser(1, ptr(uint64(2)), "10.0.0.1")
	l1 := newUser(2, ptr(uint64(3)), "10.0.0.2")
	l2 := newUser(3, nil, "10.0.0.3")
	svc, st := newTestService(t, nil, buyer, l1, l2)

	if err := svc.OnOrderPaid(context.Background(), paidOrder(100, 1, 100_000_000)); err != nil {
		t.Fatalf("OnOrderPaid: %v", err)
	}
	if len(st.commissions.items) != 2 {
		t.Fatalf("want 2 条佣金, got %d: %+v", len(st.commissions.items), st.commissions.items)
	}

	byLevel := map[int]model.Commission{}
	for _, c := range st.commissions.items {
		byLevel[c.Level] = c
	}

	lv1, ok := byLevel[1]
	if !ok {
		t.Fatal("缺少一级佣金")
	}
	if lv1.UserID != 2 || lv1.FromUserID != 1 || lv1.OrderID != 100 {
		t.Fatalf("一级佣金归属错误: %+v", lv1)
	}
	if lv1.AmountMicro != 8_000_000 {
		t.Fatalf("一级佣金 = %d, want 8000000（8%%）", lv1.AmountMicro)
	}
	if lv1.State != model.CommissionPending {
		t.Fatalf("一级佣金状态 = %q, want pending", lv1.State)
	}
	if !lv1.CreatedAt.Equal(fixedNow) {
		t.Fatalf("佣金的 created_at 应取服务时钟: %v", lv1.CreatedAt)
	}

	lv2, ok := byLevel[2]
	if !ok {
		t.Fatal("缺少二级佣金")
	}
	if lv2.UserID != 3 {
		t.Fatalf("二级佣金应给上级的上级(3), got %d", lv2.UserID)
	}
	if lv2.AmountMicro != 2_000_000 {
		t.Fatalf("二级佣金 = %d, want 2000000（2%%）", lv2.AmountMicro)
	}
	if lv2.FromUserID != 1 || lv2.OrderID != 100 {
		t.Fatalf("二级佣金归属错误: %+v", lv2)
	}
}

// TestOnOrderPaidRounding 佣金向下取整（int64 整除），不得向上多给。
func TestOnOrderPaidRounding(t *testing.T) {
	buyer := newUser(1, ptr(uint64(2)), "")
	l1 := newUser(2, ptr(uint64(3)), "")
	l2 := newUser(3, nil, "")
	svc, st := newTestService(t, nil, buyer, l1, l2)

	// 12_345_678 × 8% = 987654.24 → 987654；× 2% = 246913.56 → 246913。
	if err := svc.OnOrderPaid(context.Background(), paidOrder(101, 1, 12_345_678)); err != nil {
		t.Fatalf("OnOrderPaid: %v", err)
	}
	if len(st.commissions.items) != 2 {
		t.Fatalf("want 2 条, got %d", len(st.commissions.items))
	}
	for _, c := range st.commissions.items {
		switch c.Level {
		case 1:
			if c.AmountMicro != 987_654 {
				t.Fatalf("一级佣金 = %d, want 987654", c.AmountMicro)
			}
		case 2:
			if c.AmountMicro != 246_913 {
				t.Fatalf("二级佣金 = %d, want 246913", c.AmountMicro)
			}
		}
	}
}

// TestOnOrderPaidSkips 覆盖无上级、自返佣、同 IP、订单未支付等跳过路径。
func TestOnOrderPaidSkips(t *testing.T) {
	t.Run("无上级", func(t *testing.T) {
		svc, st := newTestService(t, nil, newUser(1, nil, ""))
		if err := svc.OnOrderPaid(context.Background(), paidOrder(1, 1, 10_000_000)); err != nil {
			t.Fatalf("OnOrderPaid: %v", err)
		}
		if len(st.commissions.items) != 0 {
			t.Fatalf("无上级不应生成佣金: %+v", st.commissions.items)
		}
	})

	t.Run("自返佣", func(t *testing.T) {
		self := newUser(1, ptr(uint64(1)), "")
		svc, st := newTestService(t, nil, self)
		if err := svc.OnOrderPaid(context.Background(), paidOrder(2, 1, 10_000_000)); err != nil {
			t.Fatalf("OnOrderPaid: %v", err)
		}
		if len(st.commissions.items) != 0 {
			t.Fatalf("自返佣必须跳过: %+v", st.commissions.items)
		}
	})

	t.Run("同 IP 上下级", func(t *testing.T) {
		buyer := newUser(1, ptr(uint64(2)), "192.168.1.9")
		inviter := newUser(2, nil, "192.168.1.9")
		svc, st := newTestService(t, nil, buyer, inviter)
		if err := svc.OnOrderPaid(context.Background(), paidOrder(3, 1, 10_000_000)); err != nil {
			t.Fatalf("OnOrderPaid: %v", err)
		}
		if len(st.commissions.items) != 0 {
			t.Fatalf("同 IP 上下级必须整单跳过: %+v", st.commissions.items)
		}
	})

	t.Run("订单未支付", func(t *testing.T) {
		buyer := newUser(1, ptr(uint64(2)), "")
		inviter := newUser(2, nil, "")
		svc, st := newTestService(t, nil, buyer, inviter)
		o := paidOrder(4, 1, 10_000_000)
		o.Status = model.OrderStatusPending
		if err := svc.OnOrderPaid(context.Background(), o); err != nil {
			t.Fatalf("OnOrderPaid: %v", err)
		}
		if len(st.commissions.items) != 0 {
			t.Fatalf("未支付订单不应产生佣金: %+v", st.commissions.items)
		}
	})

	t.Run("上级已不存在", func(t *testing.T) {
		buyer := newUser(1, ptr(uint64(99)), "")
		svc, st := newTestService(t, nil, buyer)
		if err := svc.OnOrderPaid(context.Background(), paidOrder(5, 1, 10_000_000)); err != nil {
			t.Fatalf("上级不存在应静默跳过，got error: %v", err)
		}
		if len(st.commissions.items) != 0 {
			t.Fatalf("不应生成佣金: %+v", st.commissions.items)
		}
	})

	t.Run("实付为 0", func(t *testing.T) {
		buyer := newUser(1, ptr(uint64(2)), "")
		inviter := newUser(2, nil, "")
		svc, st := newTestService(t, nil, buyer, inviter)
		if err := svc.OnOrderPaid(context.Background(), paidOrder(6, 1, 0)); err != nil {
			t.Fatalf("OnOrderPaid: %v", err)
		}
		if len(st.commissions.items) != 0 {
			t.Fatalf("实付 0 不应返佣: %+v", st.commissions.items)
		}
	})
}

// TestOnOrderPaidLevel2SameIP 只有二级上级与下单人同 IP 时，一级照发、二级跳过。
func TestOnOrderPaidLevel2SameIP(t *testing.T) {
	buyer := newUser(1, ptr(uint64(2)), "10.1.1.1")
	l1 := newUser(2, ptr(uint64(3)), "10.1.1.2")
	l2 := newUser(3, nil, "10.1.1.1")
	svc, st := newTestService(t, nil, buyer, l1, l2)

	if err := svc.OnOrderPaid(context.Background(), paidOrder(7, 1, 50_000_000)); err != nil {
		t.Fatalf("OnOrderPaid: %v", err)
	}
	if len(st.commissions.items) != 1 {
		t.Fatalf("want 只有一级佣金, got %+v", st.commissions.items)
	}
	if st.commissions.items[0].Level != 1 || st.commissions.items[0].AmountMicro != 4_000_000 {
		t.Fatalf("一级佣金异常: %+v", st.commissions.items[0])
	}
}

// TestOnOrderPaidIdempotent 重复回调（含并发安全的唯一键）只留一份佣金。
func TestOnOrderPaidIdempotent(t *testing.T) {
	buyer := newUser(1, ptr(uint64(2)), "")
	l1 := newUser(2, ptr(uint64(3)), "")
	l2 := newUser(3, nil, "")
	svc, st := newTestService(t, nil, buyer, l1, l2)
	o := paidOrder(200, 1, 20_000_000)

	for i := 0; i < 3; i++ {
		if err := svc.OnOrderPaid(context.Background(), o); err != nil {
			t.Fatalf("第 %d 次 OnOrderPaid: %v", i+1, err)
		}
	}
	if len(st.commissions.items) != 2 {
		t.Fatalf("重复回调应幂等，got %d 条: %+v", len(st.commissions.items), st.commissions.items)
	}
	// 且二级佣金不能因幂等被放大。
	total := int64(0)
	for _, c := range st.commissions.items {
		total += c.AmountMicro
	}
	if total != 2_000_000 {
		t.Fatalf("佣金总额 = %d, want 2000000（8%%+2%%）", total)
	}
}

// ---------------------------------------------------------------------------
// SettleDue：冷却期边界、批量上限、状态过滤
// ---------------------------------------------------------------------------

// TestSettleDueCooling 只结算 created_at 早于 now-7d 的 pending 佣金。
func TestSettleDueCooling(t *testing.T) {
	svc, st := newTestService(t, nil)
	r := st.commissions
	c1 := addCommission(r, 1, 11, model.CommissionPending, 1_000_000, fixedNow.AddDate(0, 0, -8))
	c2 := addCommission(r, 2, 12, model.CommissionPending, 1_000_000, fixedNow.AddDate(0, 0, -7)) // 正好 7 天，未满
	c3 := addCommission(r, 3, 13, model.CommissionPending, 1_000_000, fixedNow.Add(-time.Hour))
	c4 := addCommission(r, 4, 14, model.CommissionSettled, 1_000_000, fixedNow.AddDate(0, 0, -30))

	n, err := svc.SettleDue(context.Background(), fixedNow, 10)
	if err != nil {
		t.Fatalf("SettleDue: %v", err)
	}
	if n != 1 {
		t.Fatalf("结算条数 = %d, want 1", n)
	}
	if r.items[c1.ID-1].State != model.CommissionSettled {
		t.Fatalf("8 天前佣金应结算: %+v", r.items[c1.ID-1])
	}
	if r.items[c1.ID-1].SettledAt == nil || !r.items[c1.ID-1].SettledAt.Equal(fixedNow) {
		t.Fatalf("settled_at 应为结算时刻: %+v", r.items[c1.ID-1].SettledAt)
	}
	if r.items[c2.ID-1].State != model.CommissionPending {
		t.Fatalf("正好 7 天的佣金不应结算（严格早于 cutoff）: %+v", r.items[c2.ID-1])
	}
	if r.items[c3.ID-1].State != model.CommissionPending {
		t.Fatalf("1 小时前的佣金不应结算: %+v", r.items[c3.ID-1])
	}
	if r.items[c4.ID-1].State != model.CommissionSettled {
		t.Fatalf("已结算佣金状态不应变化: %+v", r.items[c4.ID-1])
	}
}

// TestSettleDueLimit 单次结算不超过 limit 条。
func TestSettleDueLimit(t *testing.T) {
	svc, st := newTestService(t, nil)
	for i := uint64(1); i <= 5; i++ {
		addCommission(st.commissions, i, 100+i, model.CommissionPending, 500_000, fixedNow.AddDate(0, 0, -9))
	}

	n, err := svc.SettleDue(context.Background(), fixedNow, 2)
	if err != nil {
		t.Fatalf("SettleDue: %v", err)
	}
	if n != 2 {
		t.Fatalf("结算条数 = %d, want 2（受 limit 限制）", n)
	}
	settled := 0
	for _, c := range st.commissions.items {
		if c.State == model.CommissionSettled {
			settled++
		}
	}
	if settled != 2 {
		t.Fatalf("实际 settled 条数 = %d, want 2", settled)
	}

	// 第二轮继续结算剩余 3 条。
	n, err = svc.SettleDue(context.Background(), fixedNow, 10)
	if err != nil {
		t.Fatalf("SettleDue #2: %v", err)
	}
	if n != 3 {
		t.Fatalf("第二轮结算 = %d, want 3", n)
	}
}

// TestSettleDueNoCooling 冷却期为 0 时，所有 pending 立即到期。
func TestSettleDueNoCooling(t *testing.T) {
	cfg := config.Default()
	cfg.Affiliate.SettleCoolingDays = 0
	cfg.Affiliate.Level1RatioBps = 800
	cfg.Affiliate.Level2RatioBps = 200

	svc, st := newTestService(t, cfg)
	addCommission(st.commissions, 1, 11, model.CommissionPending, 700_000, fixedNow.Add(-time.Minute))
	addCommission(st.commissions, 2, 12, model.CommissionPending, 700_000, fixedNow.Add(-2*time.Minute))

	n, err := svc.SettleDue(context.Background(), fixedNow, 10)
	if err != nil {
		t.Fatalf("SettleDue: %v", err)
	}
	if n != 2 {
		t.Fatalf("无冷却时应全部结算, got %d", n)
	}
}

// TestSettleDueEmpty 无待结算数据时返回 0 且不报错。
func TestSettleDueEmpty(t *testing.T) {
	svc, _ := newTestService(t, nil)
	n, err := svc.SettleDue(context.Background(), fixedNow, 0)
	if err != nil {
		t.Fatalf("SettleDue: %v", err)
	}
	if n != 0 {
		t.Fatalf("空表结算条数 = %d, want 0", n)
	}
}
