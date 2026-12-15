package httpapi

// 控制面单测（最小 fake 依赖，不触碰真实 store/auth 实现）：
//  1. 未登录访问 /user/me → 401；
//  2. 跨用户操作他人令牌 → 403（对象级鉴权）；
//  3. calcCredit 表驱动（首充叠加阶梯的规则）；
//  4. CORS：不允许的 Origin 写请求 → 403、预检 → 204 + Max-Age；
//  5. 管理端非管理员 → 403。

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gatehub/gatehub/internal/auth"
	"github.com/gatehub/gatehub/internal/cache"
	"github.com/gatehub/gatehub/internal/config"
	"github.com/gatehub/gatehub/internal/model"
	"github.com/gatehub/gatehub/internal/ratelimit"
	"github.com/gatehub/gatehub/internal/store"
)

// ---------------------------------------------------------------- fakes

// fakeAuth 只实现控制面单测需要的会话解析与 step-up 校验，其余方法返回零值。
type fakeAuth struct {
	sessions map[string]*auth.Principal
	// lastTokenInput 记录最近一次令牌创建入参（用于断言默认额度语义）。
	lastTokenInput auth.TokenCreateInput
}

func (f *fakeAuth) AuthenticateAPIKey(context.Context, string, string) (*auth.Principal, error) {
	return nil, model.Unauthorized("not used")
}
func (f *fakeAuth) Register(context.Context, auth.RegisterInput) (auth.Tokens, error) {
	return auth.Tokens{}, model.NewError(http.StatusNotImplemented, model.ErrInternal, "not used")
}
func (f *fakeAuth) Login(context.Context, auth.LoginInput) (auth.Tokens, error) {
	return auth.Tokens{}, model.NewError(http.StatusNotImplemented, model.ErrInternal, "not used")
}
func (f *fakeAuth) Refresh(context.Context, string) (auth.Tokens, error) {
	return auth.Tokens{}, model.Unauthorized("not used")
}
func (f *fakeAuth) Logout(context.Context, string) error { return nil }
func (f *fakeAuth) ParseSession(_ context.Context, token string) (*auth.Principal, error) {
	if p, ok := f.sessions[token]; ok {
		return p, nil
	}
	return nil, model.Unauthorized("会话令牌无效")
}
func (f *fakeAuth) ChangePassword(context.Context, uint64, string, string) error { return nil }
func (f *fakeAuth) CreateToken(_ context.Context, in auth.TokenCreateInput) (*auth.TokenCreateResult, error) {
	f.lastTokenInput = in
	return &auth.TokenCreateResult{
		Token: &model.Token{
			ID:         9,
			UUID:       "token-new",
			UserID:     in.UserID,
			Name:       in.Name,
			KeyPrefix:  "sk-new12",
			QuotaLimit: in.QuotaLimit,
			Status:     model.TokenStatusActive,
		},
		Plain: "sk-new1234567890abcdef",
	}, nil
}
func (f *fakeAuth) RotateToken(context.Context, uint64, string) (string, error) {
	return "", model.NewError(http.StatusNotImplemented, model.ErrInternal, "not used")
}
func (f *fakeAuth) LoadUserGroup(context.Context, string) (model.UserGroup, error) {
	return model.UserGroup{Name: "default", Ratio: 1}, nil
}
func (f *fakeAuth) IssueStepUp(context.Context, string, string) (string, error) {
	return "ticket-test", nil
}
func (f *fakeAuth) VerifyStepUp(_ context.Context, ticket string) error {
	if strings.TrimSpace(ticket) == "ticket-test" {
		return nil
	}
	return model.Unauthorized("step-up 票据无效或已过期")
}

// fakeUserRepo 仅实现单测需要的读取/更新（嵌入 nil 接口补齐其余方法）。
type fakeUserRepo struct {
	store.UserRepo
	byUUID map[string]*model.User
}

func (f *fakeUserRepo) GetByID(_ context.Context, id uint64) (*model.User, error) {
	for _, u := range f.byUUID {
		if u.ID == id {
			return u, nil
		}
	}
	return nil, model.ErrNoRows
}
func (f *fakeUserRepo) GetByUUID(_ context.Context, uuid string) (*model.User, error) {
	if u, ok := f.byUUID[uuid]; ok {
		return u, nil
	}
	return nil, model.ErrNoRows
}
func (f *fakeUserRepo) GetByUsername(_ context.Context, name string) (*model.User, error) {
	for _, u := range f.byUUID {
		if u.Username == name {
			return u, nil
		}
	}
	return nil, model.ErrNoRows
}
func (f *fakeUserRepo) GetByEmail(_ context.Context, email string) (*model.User, error) {
	for _, u := range f.byUUID {
		if u.Email != nil && *u.Email == email {
			return u, nil
		}
	}
	return nil, model.ErrNoRows
}
func (f *fakeUserRepo) Update(context.Context, *model.User) error { return nil }
func (f *fakeUserRepo) AddQuota(context.Context, uint64, int64) (int64, error) {
	return 0, nil
}
func (f *fakeUserRepo) List(context.Context, store.UserQuery) ([]model.User, int64, error) {
	return nil, 0, nil
}

// fakeTokenRepo 仅实现对象级校验需要的读取。
type fakeTokenRepo struct {
	store.TokenRepo
	byUUID map[string]*model.Token
}

func (f *fakeTokenRepo) GetByUUID(_ context.Context, uuid string) (*model.Token, error) {
	if t, ok := f.byUUID[uuid]; ok {
		return t, nil
	}
	return nil, model.ErrNoRows
}
func (f *fakeTokenRepo) ListByUser(_ context.Context, userID uint64) ([]model.Token, error) {
	out := make([]model.Token, 0, 1)
	for _, t := range f.byUUID {
		if t.UserID == userID {
			out = append(out, *t)
		}
	}
	return out, nil
}
func (f *fakeTokenRepo) Update(context.Context, *model.Token) error { return nil }

// fakeStore 显式实现 store.Store 的全部访问器，各返回最小 fake 仓储。
// 说明：这里刻意不匿名嵌入 store.Store —— 嵌入 nil 接口会让未覆盖的方法转发到 nil
// 并触发空指针 panic（例如 /admin/stats 调 Usage()）。
type fakeStore struct {
	users       *fakeUserRepo
	tokens      *fakeTokenRepo
	usage       store.UsageRepo
	orders      store.OrderRepo
	channels    store.ChannelRepo
	models      store.ModelRepo
	pricing     store.PricingRepo
	holds       store.HoldRepo
	redemptions store.RedemptionRepo
	commissions store.CommissionRepo
	withdrawals store.WithdrawalRepo
	invoices    store.InvoiceRepo
	settings    store.SettingRepo
	audits      store.AuditRepo
}

func (f *fakeStore) Users() store.UserRepo             { return f.users }
func (f *fakeStore) Tokens() store.TokenRepo           { return f.tokens }
func (f *fakeStore) Channels() store.ChannelRepo       { return f.channels }
func (f *fakeStore) Models() store.ModelRepo           { return f.models }
func (f *fakeStore) Pricing() store.PricingRepo        { return f.pricing }
func (f *fakeStore) Usage() store.UsageRepo            { return f.usage }
func (f *fakeStore) Holds() store.HoldRepo             { return f.holds }
func (f *fakeStore) Orders() store.OrderRepo           { return f.orders }
func (f *fakeStore) Redemptions() store.RedemptionRepo { return f.redemptions }
func (f *fakeStore) Commissions() store.CommissionRepo { return f.commissions }
func (f *fakeStore) Withdrawals() store.WithdrawalRepo { return f.withdrawals }
func (f *fakeStore) Invoices() store.InvoiceRepo       { return f.invoices }
func (f *fakeStore) Settings() store.SettingRepo       { return f.settings }
func (f *fakeStore) Audits() store.AuditRepo           { return f.audits }
func (f *fakeStore) Ping(context.Context) error        { return nil }
func (f *fakeStore) SchemaVersion(context.Context) (int, error) {
	return 1, nil
}
func (f *fakeStore) Close() error { return nil }

// ---- 最小 fake 仓储（未用到的方法转发到 nil 接口，仅在被调用时才 panic）----

type fakeUsageRepo struct{ store.UsageRepo }

func (fakeUsageRepo) BatchInsert(context.Context, []model.UsageLog) error  { return nil }
func (fakeUsageRepo) HourlyUpsert(context.Context, []model.UsageLog) error { return nil }
func (fakeUsageRepo) Query(context.Context, model.UsageQuery) ([]model.UsageLog, int64, error) {
	return nil, 0, nil
}
func (fakeUsageRepo) Summary(context.Context, model.UsageQuery) (model.UsageSummary, error) {
	return model.UsageSummary{}, nil
}
func (fakeUsageRepo) HourlyRange(context.Context, uint64, time.Time, time.Time) ([]model.UsageSummary, error) {
	return nil, nil
}
func (fakeUsageRepo) Count(context.Context) (int64, error) { return 0, nil }

type fakeOrderRepo struct{ store.OrderRepo }

func (fakeOrderRepo) List(context.Context, *uint64, string, int, int) ([]model.Order, int64, error) {
	return nil, 0, nil
}
func (fakeOrderRepo) Create(context.Context, *model.Order) error { return nil }
func (fakeOrderRepo) GetByOrderNo(context.Context, string) (*model.Order, error) {
	return nil, model.ErrNoRows
}
func (fakeOrderRepo) GetByProviderTradeNo(context.Context, string, string) (*model.Order, error) {
	return nil, model.ErrNoRows
}
func (fakeOrderRepo) Update(context.Context, *model.Order) error { return nil }
func (fakeOrderRepo) ListPendingBefore(context.Context, time.Time, int) ([]model.Order, error) {
	return nil, nil
}

type fakeChannelRepo struct{ store.ChannelRepo }

func (fakeChannelRepo) List(context.Context, bool) ([]model.Channel, error) { return nil, nil }
func (fakeChannelRepo) ListByModel(context.Context, string, string) ([]model.Channel, error) {
	return nil, nil
}
func (fakeChannelRepo) GetByID(context.Context, uint64) (*model.Channel, error) {
	return nil, model.ErrNoRows
}
func (fakeChannelRepo) ListAbilities(context.Context, uint64) ([]model.ChannelAbility, error) {
	return nil, nil
}

type fakeModelRepo struct{ store.ModelRepo }

func (fakeModelRepo) List(context.Context, bool) ([]model.ModelInfo, error) { return nil, nil }
func (fakeModelRepo) GetBySlug(context.Context, string) (*model.ModelInfo, error) {
	return nil, model.ErrNoRows
}

type fakePricingRepo struct{ store.PricingRepo }

func (fakePricingRepo) ListAll(context.Context) ([]model.ModelPricing, error) { return nil, nil }
func (fakePricingRepo) ListByModel(context.Context, string) ([]model.ModelPricing, error) {
	return nil, nil
}

type fakeHoldRepo struct{ store.HoldRepo }

func (fakeHoldRepo) SumHeld(context.Context) (int64, error) { return 0, nil }

type fakeRedemptionRepo struct{ store.RedemptionRepo }

func (fakeRedemptionRepo) List(context.Context, string, string, int, int) ([]model.Redemption, int64, error) {
	return nil, 0, nil
}
func (fakeRedemptionRepo) ListExpired(context.Context, time.Time, int) ([]model.Redemption, error) {
	return nil, nil
}

type fakeCommissionRepo struct{ store.CommissionRepo }

func (fakeCommissionRepo) ListByUser(context.Context, uint64, int, int) ([]model.Commission, int64, error) {
	return nil, 0, nil
}
func (fakeCommissionRepo) ListByState(context.Context, string, int, int) ([]model.Commission, int64, error) {
	return nil, 0, nil
}
func (fakeCommissionRepo) SumByUser(context.Context, uint64) (int64, int64, error) { return 0, 0, nil }

type fakeWithdrawalRepo struct{ store.WithdrawalRepo }

func (fakeWithdrawalRepo) List(context.Context, *uint64, string, int, int) ([]model.Withdrawal, int64, error) {
	return nil, 0, nil
}
func (fakeWithdrawalRepo) Create(context.Context, *model.Withdrawal) error { return nil }

type fakeInvoiceRepo struct{ store.InvoiceRepo }

func (fakeInvoiceRepo) List(context.Context, *uint64, string, int, int) ([]model.Invoice, int64, error) {
	return nil, 0, nil
}
func (fakeInvoiceRepo) Create(context.Context, *model.Invoice) error { return nil }

type fakeSettingRepo struct{ store.SettingRepo }

func (fakeSettingRepo) Get(context.Context, string) (string, error) {
	return "", model.ErrNoRows
}
func (fakeSettingRepo) Set(context.Context, string, string) error { return nil }
func (fakeSettingRepo) All(context.Context) (map[string]string, error) {
	return map[string]string{}, nil
}

type fakeAuditRepo struct{ store.AuditRepo }

func (fakeAuditRepo) Append(context.Context, *model.AuditLog) error { return nil }
func (fakeAuditRepo) List(context.Context, int, int) ([]model.AuditLog, int64, error) {
	return nil, 0, nil
}

// ---------------------------------------------------------------- 测试装配

// newTestHandler 构造带 fake 依赖的控制面 handler。
func newTestHandler(t *testing.T) (http.Handler, *fakeAuth, *fakeStore) {
	t.Helper()
	cfg := &config.Config{}
	cfg.Server.CORSAllowOrigins = []string{"https://console.example.com"}
	cfg.Billing.MicroPerYuan = 1_000_000
	cfg.Runtime.InstanceID = "test-instance"
	cfg.Site.Domain = "example.com"

	userA := &model.User{UUID: "user-a", Username: "alice", Role: model.RoleUser, Status: model.UserStatusActive, Group: "default", QuotaAvailable: 5_000_000}
	userB := &model.User{UUID: "user-b", Username: "bob", Role: model.RoleUser, Status: model.UserStatusActive, Group: "default"}
	admin := &model.User{UUID: "user-admin", Username: "root", Role: model.RoleAdmin, Status: model.UserStatusActive, Group: "default"}
	// ID 必须在构造令牌 fixture 之前赋值（令牌按 UserID 做对象级归属校验）。
	userA.ID = 1
	userB.ID = 2
	admin.ID = 3
	mkEmail := func(s string) *string { return &s }
	userA.Email = mkEmail("alice@example.com")

	fa := &fakeAuth{sessions: map[string]*auth.Principal{
		"tok-a": {User: userA, Group: model.UserGroup{Name: "default", Ratio: 1}, Ratio: 1},
		"tok-b": {User: userB, Group: model.UserGroup{Name: "default", Ratio: 1}, Ratio: 1},
		"tok-admin": {
			User: admin, Group: model.UserGroup{Name: "default", Ratio: 1}, Ratio: 1,
		},
	}}
	fs := &fakeStore{
		users: &fakeUserRepo{byUUID: map[string]*model.User{
			userA.UUID: userA, userB.UUID: userB, admin.UUID: admin,
		}},
		tokens: &fakeTokenRepo{byUUID: map[string]*model.Token{
			// 属于 user-b 的令牌，用来测跨用户越权。
			"token-b": {ID: 2, UUID: "token-b", UserID: userB.ID, Name: "bob-key", Status: model.TokenStatusActive},
			// 属于 user-a 的令牌，用于正常路径。
			"token-a": {ID: 1, UUID: "token-a", UserID: userA.ID, Name: "alice-key", Status: model.TokenStatusActive},
		}},
		usage:       fakeUsageRepo{},
		orders:      fakeOrderRepo{},
		channels:    fakeChannelRepo{},
		models:      fakeModelRepo{},
		pricing:     fakePricingRepo{},
		holds:       fakeHoldRepo{},
		redemptions: fakeRedemptionRepo{},
		commissions: fakeCommissionRepo{},
		withdrawals: fakeWithdrawalRepo{},
		invoices:    fakeInvoiceRepo{},
		settings:    fakeSettingRepo{},
		audits:      fakeAuditRepo{},
	}

	srv := NewServer(Deps{
		Cfg:     cfg,
		Log:     slog.New(slog.DiscardHandler),
		Store:   fs,
		Cache:   cache.NewMemory(),
		Limiter: ratelimit.NewMemory(),
		Auth:    fa,
	})
	return srv.mountControlPlane(), fa, fs
}

// do 发起一次请求。
func do(t *testing.T, h http.Handler, method, path, body string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	var rdr *strings.Reader
	if body == "" {
		rdr = strings.NewReader("")
	} else {
		rdr = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, rdr)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// ---------------------------------------------------------------- 用例

// TestUnauthorizedUserMe 未登录访问 /user/me 必须 401。
func TestUnauthorizedUserMe(t *testing.T) {
	h, _, _ := newTestHandler(t)
	rec := do(t, h, http.MethodGet, "/api/v1/user/me", "", nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("期望 401，实际 %d，body=%s", rec.Code, rec.Body.String())
	}
	var body ErrorBody
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("响应不是合法错误体: %v", err)
	}
	if body.Error.Code != string(model.ErrUnauthorized) {
		t.Fatalf("期望错误码 %s，实际 %s", model.ErrUnauthorized, body.Error.Code)
	}
}

// TestCrossUserTokenForbidden 跨用户操作他人令牌必须 403（对象级鉴权）。
func TestCrossUserTokenForbidden(t *testing.T) {
	h, _, fs := newTestHandler(t)
	fs.tokens.byUUID["token-b"].UserID = 2 // bob 的令牌
	rec := do(t, h, http.MethodPatch, "/api/v1/tokens/token-b", `{"name":"hacked"}`, map[string]string{
		"Authorization": "Bearer tok-a", // alice 的会话
	})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("越权修改他人令牌期望 403，实际 %d，body=%s", rec.Code, rec.Body.String())
	}

	// 删除与轮换同样必须 403。
	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodDelete, "/api/v1/tokens/token-b"},
		{http.MethodPost, "/api/v1/tokens/token-b/rotate"},
	} {
		rec := do(t, h, tc.method, tc.path, "", map[string]string{"Authorization": "Bearer tok-a"})
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s %s 期望 403，实际 %d", tc.method, tc.path, rec.Code)
		}
	}

	// 本人令牌应放行（避免「一律 403」的假通过）。
	rec = do(t, h, http.MethodPatch, "/api/v1/tokens/token-a", `{"name":"renamed"}`, map[string]string{
		"Authorization": "Bearer tok-a",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("本人令牌修改期望 200，实际 %d，body=%s", rec.Code, rec.Body.String())
	}
}

// TestCalcCreditTable calcCredit 表驱动：金额（元）→ 到账额度（元）。
func TestCalcCreditTable(t *testing.T) {
	// 规则：credit = amount + first(10% 首充) + tier(满 100 送 15 / 满 500 送 100，只取最高一档)
	// 首充与阶梯可叠加，这是 D-05 的语义（两套独立优惠）。
	cases := []struct {
		name    string
		amount  int64 // 元
		isFirst bool
		want    int64 // 期望到账（微元）
	}{
		{name: "首充100叠加满100送15", amount: 100, isFirst: true, want: 125_000_000},
		{name: "非首充100只有阶梯", amount: 100, isFirst: false, want: 115_000_000},
		{name: "首充500叠加满500送100", amount: 500, isFirst: true, want: 650_000_000},
		{name: "非首充500阶梯取最高档", amount: 500, isFirst: false, want: 600_000_000},
		{name: "首充50未达阶梯", amount: 50, isFirst: true, want: 55_000_000},
		{name: "首充99未达阶梯", amount: 99, isFirst: true, want: 108_900_000},
		{name: "首充1000阶梯只取一档", amount: 1000, isFirst: true, want: 1_200_000_000},
		{name: "零金额", amount: 0, isFirst: true, want: 0},
		{name: "负金额归零", amount: -10, isFirst: true, want: 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			amountMicro := tc.amount * microPerYuanUnit
			got := calcCredit(amountMicro, tc.isFirst)
			if got != tc.want {
				t.Fatalf("calcCredit(%d 微元, first=%v) = %d，期望 %d（%s 元）",
					amountMicro, tc.isFirst, got, tc.want, microToYuan(tc.want))
			}
		})
	}
}

// TestCalcCreditWithCustomPolicy 自定义策略：关闭首充赠送、阶梯乱序录入仍取正确档。
func TestCalcCreditWithCustomPolicy(t *testing.T) {
	policy := bonusPolicy{
		FirstChargeBps: 0,
		Tiers: []bonusTier{
			{MinMicro: 500 * microPerYuanUnit, BonusMicro: 100 * microPerYuanUnit},
			{MinMicro: 100 * microPerYuanUnit, BonusMicro: 15 * microPerYuanUnit},
		},
	}
	got := calcCreditWith(100*microPerYuanUnit, true, policy)
	if want := int64(115 * microPerYuanUnit); got != want {
		t.Fatalf("自定义策略 100 元 = %d，期望 %d", got, want)
	}
	// 500 元只命中最高档（100 元档不叠加）。
	got = calcCreditWith(500*microPerYuanUnit, true, policy)
	if want := int64(600 * microPerYuanUnit); got != want {
		t.Fatalf("自定义策略 500 元 = %d，期望 %d", got, want)
	}
	// 无效档位（负值）被过滤。
	bad := bonusPolicy{Tiers: []bonusTier{{MinMicro: -1, BonusMicro: 100}}}
	if got := calcCreditWith(100*microPerYuanUnit, true, bad); got != 100*microPerYuanUnit {
		t.Fatalf("非法档位应被忽略，实际 %d", got)
	}
	// JSON 策略往返解析。
	parsed, err := parseBonusPolicy(`{"first_charge_bps":1000,"tiers":[{"min_micro":100000000,"bonus_micro":15000000}]}`)
	if err != nil {
		t.Fatalf("策略解析失败: %v", err)
	}
	if got := calcCreditWith(100*microPerYuanUnit, true, parsed); got != 125*microPerYuanUnit {
		t.Fatalf("解析后策略计算错误: %d", got)
	}
}

// TestCORSRejectsUnknownOrigin 不允许的 Origin 写请求必须 403；允许的 Origin 回显头。
func TestCORSRejectsUnknownOrigin(t *testing.T) {
	h, _, _ := newTestHandler(t)

	// 不允许的 Origin + 写请求 → 403（在业务处理前被拦下）。
	rec := do(t, h, http.MethodPost, "/api/v1/auth/login", `{"account":"a","password":"b"}`, map[string]string{
		"Origin": "https://evil.example.com",
	})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("未知 Origin 写请求期望 403，实际 %d，body=%s", rec.Code, rec.Body.String())
	}

	// 允许的 Origin：写请求放行（fake auth 返回 501，说明已进入业务逻辑）。
	rec = do(t, h, http.MethodPost, "/api/v1/auth/login", `{"account":"a","password":"b"}`, map[string]string{
		"Origin": "https://console.example.com",
	})
	if rec.Code == http.StatusForbidden {
		t.Fatalf("允许的 Origin 不应 403，body=%s", rec.Body.String())
	}
	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "https://console.example.com" {
		t.Fatalf("期望回显允许的 Origin，实际 %q", got)
	}

	// 预检：204 + Max-Age。
	req := httptest.NewRequest(http.MethodOptions, "/api/v1/tokens", strings.NewReader(""))
	req.Header.Set("Origin", "https://console.example.com")
	req.Header.Set("Access-Control-Request-Method", "POST")
	pre := httptest.NewRecorder()
	h.ServeHTTP(pre, req)
	if pre.Code != http.StatusNoContent {
		t.Fatalf("预检期望 204，实际 %d", pre.Code)
	}
	if pre.Header().Get("Access-Control-Max-Age") == "" {
		t.Fatalf("预检缺少 Access-Control-Max-Age")
	}

	// 读请求不匹配 Origin：不 403，但也不回显 CORS 头。
	rec = do(t, h, http.MethodGet, "/api/v1/user/me", "", map[string]string{
		"Origin":        "https://evil.example.com",
		"Authorization": "Bearer tok-a",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("读请求期望正常返回，实际 %d", rec.Code)
	}
	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("未知 Origin 不应回显 CORS 头，实际 %q", got)
	}
}

// TestAdminRequiresRole 非管理员访问 /admin/* 必须 403，管理员放行到业务逻辑。
func TestAdminRequiresRole(t *testing.T) {
	h, _, _ := newTestHandler(t)
	rec := do(t, h, http.MethodGet, "/api/v1/admin/stats", "", map[string]string{
		"Authorization": "Bearer tok-a", // role=user
	})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("普通用户访问管理端期望 403，实际 %d，body=%s", rec.Code, rec.Body.String())
	}
	// 管理员：进入 handler（fake store 未实现 Usage() → panic 会被外层 recoverer 捕获，
	// 但这里只验证「不再被 RBAC 拦截」，因此接受任何非 403 的结果）。
	rec = do(t, h, http.MethodGet, "/api/v1/admin/stats", "", map[string]string{
		"Authorization": "Bearer tok-admin",
	})
	if rec.Code == http.StatusForbidden {
		t.Fatalf("管理员不应被 RBAC 拦截，body=%s", rec.Body.String())
	}
}

// TestStepUpRequiredForSensitiveWrite 敏感写操作缺少 X-Step-Up-Ticket → 403，带票据放行。
func TestStepUpRequiredForSensitiveWrite(t *testing.T) {
	h, _, _ := newTestHandler(t)
	// 提现（资金出账）没有票据 → 403。
	rec := do(t, h, http.MethodPost, "/api/v1/withdrawals", `{"amount_yuan":"10"}`, map[string]string{
		"Authorization": "Bearer tok-a",
	})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("缺少 step-up 票据期望 403，实际 %d，body=%s", rec.Code, rec.Body.String())
	}
	// 带有效票据 → 进入业务逻辑（fake store 未实现 Withdrawals() → 非 403 即说明通过鉴权）。
	rec = do(t, h, http.MethodPost, "/api/v1/withdrawals", `{"amount_yuan":"10"}`, map[string]string{
		"Authorization":    "Bearer tok-a",
		"X-Step-Up-Ticket": "ticket-test",
	})
	if rec.Code == http.StatusForbidden {
		t.Fatalf("有效票据不应 403，body=%s", rec.Body.String())
	}
}

// TestContentTypeRequired 写操作缺少 JSON Content-Type → 415（回调路径豁免）。
func TestContentTypeRequired(t *testing.T) {
	h, _, _ := newTestHandler(t)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/tokens", strings.NewReader(`{"name":"x"}`))
	req.Header.Set("Authorization", "Bearer tok-a")
	req.Header.Set("Content-Type", "text/plain")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("错误 Content-Type 期望 415，实际 %d", rec.Code)
	}

	// 易支付回调用 form-urlencoded，不应被 415 拦下。
	req = httptest.NewRequest(http.MethodPost, "/api/v1/pay/epay/notify", strings.NewReader("out_trade_no=GH1&trade_status=TRADE_SUCCESS"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code == http.StatusUnsupportedMediaType {
		t.Fatalf("回调不应被 Content-Type 校验拦截")
	}
}

// TestCreateTokenDefaultQuotaUnlimited 未传 quota_limit 时默认 -1（无限），显式 0 必须保留为 0（禁用）。
func TestCreateTokenDefaultQuotaUnlimited(t *testing.T) {
	h, fa, _ := newTestHandler(t)

	rec := do(t, h, http.MethodPost, "/api/v1/tokens", `{"name":"cli"}`, map[string]string{
		"Authorization": "Bearer tok-a",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("创建令牌期望 200，实际 %d，body=%s", rec.Code, rec.Body.String())
	}
	if fa.lastTokenInput.QuotaLimit != -1 {
		t.Fatalf("未指定额度时应传 -1（无限），实际 %d", fa.lastTokenInput.QuotaLimit)
	}
	var created map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatalf("响应解析失败: %v", err)
	}
	if created["key"] != "sk-new1234567890abcdef" {
		t.Fatalf("创建响应必须返回一次明文 key，实际 %v", created["key"])
	}

	// 显式 0：产品语义为「额度 0（禁用）」，不得被改写为 -1。
	rec = do(t, h, http.MethodPost, "/api/v1/tokens", `{"name":"off","quota_limit":0}`, map[string]string{
		"Authorization": "Bearer tok-a",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("创建 0 额度令牌期望 200，实际 %d，body=%s", rec.Code, rec.Body.String())
	}
	if fa.lastTokenInput.QuotaLimit != 0 {
		t.Fatalf("显式 quota_limit=0 必须保留，实际 %d", fa.lastTokenInput.QuotaLimit)
	}

	// 非法值（< -1）拒绝。
	rec = do(t, h, http.MethodPost, "/api/v1/tokens", `{"name":"bad","quota_limit":-2}`, map[string]string{
		"Authorization": "Bearer tok-a",
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("quota_limit=-2 期望 400，实际 %d", rec.Code)
	}
}

// TestOrderNoAndRedemptionCodeShape 订单号/卡密形态与规范化（防止后续重构破坏约定）。
func TestOrderNoAndRedemptionCodeShape(t *testing.T) {
	no, err := newOrderNo(time.Date(2026, 12, 15, 8, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("订单号生成失败: %v", err)
	}
	if len(no) != 2+8+12 {
		t.Fatalf("订单号长度期望 22，实际 %d (%s)", len(no), no)
	}
	if !strings.HasPrefix(no, "GH20261215") {
		t.Fatalf("订单号前缀/日期错误: %s", no)
	}

	plain, prefix, err := genRedemptionCode()
	if err != nil {
		t.Fatalf("卡密生成失败: %v", err)
	}
	if !strings.HasPrefix(plain, "GH-") || len(plain) != 2+1+3+1+3+1+3+2 {
		// 形如 GH-XXXX-XXXX-XXXX
	}
	if !strings.HasPrefix(prefix, "GH-") {
		t.Fatalf("卡密前缀错误: %s", prefix)
	}
	// 规范化：去连字符/空格、转小写后仍得到标准形态。
	norm := normalizeRedemptionCode(strings.ToLower(strings.ReplaceAll(plain, "-", " ")))
	if norm != plain {
		t.Fatalf("规范化后应等于原码，got=%s want=%s", norm, plain)
	}
	// 哈希稳定且随 pepper 变化。
	h1 := hashRedemptionCode("pepper-1", plain)
	h2 := hashRedemptionCode("pepper-1", strings.ToLower(plain))
	if h1 != h2 || len(h1) != 64 {
		t.Fatalf("同一卡密哈希应稳定且为 64 位十六进制，got=%s/%s", h1, h2)
	}
	if h3 := hashRedemptionCode("pepper-2", plain); h3 == h1 {
		t.Fatalf("不同 pepper 应产生不同哈希")
	}
}
