// Package mem 是 store 契约的内存实现：进程内 map + 一把 sync.RWMutex，零外部依赖。
//
// 用途与边界：
//  1. 本地开发、单元测试、CI（无 MySQL）可直接跑通全部控制面与数据面逻辑；
//     生产环境由 internal/store/mysql 承担（由 openstore 按 store.driver 装配）。
//  2. 语义必须与 MySQL 实现保持一致，调用方不得感知差异：
//     唯一约束冲突 → model.ErrDuplicate；查不到 → model.ErrNoRows；
//     所有写入时间归一为 UTC；金额一律 int64 微元。
//  3. 返回实体一律是**深拷贝**：调用方修改返回值不会污染库内状态
//     （MySQL 每次 Scan 出新对象，内存实现必须模拟同样的隔离性）。
//  4. 所有 ID 自增、单调递增，与 BIGINT UNSIGNED AUTO_INCREMENT 行为一致。
//  5. 内存实现没有 I/O，因此方法内的 ctx 只用于 Open 阶段的种子写入检查；
//     不额外制造取消点，避免调用方误以为能中断锁内操作。
package mem

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/gatehub/gatehub/internal/config"
	"github.com/gatehub/gatehub/internal/cpricing"
	"github.com/gatehub/gatehub/internal/model"
	"github.com/gatehub/gatehub/internal/siteassets"
	"github.com/gatehub/gatehub/internal/store"
)

// 分页与模式常量。
const (
	// defaultPageLimit 未指定 limit 时的默认条数（与 mysql 实现 page() 一致）。
	defaultPageLimit = 20
	// maxPageLimit 单次查询最大条数，防止后台一次拉全表。
	maxPageLimit = 200
	// schemaVersion 内存实现等价于「迁移全部已应用」。
	schemaVersion = 1
)

// hourlyKey 是 usage_hourly 的唯一键：(bucket_hour, user_id, model_slug)。
type hourlyKey struct {
	bucket time.Time
	userID uint64
	model  string
}

// Store 是 store.Store 的内存实现。
//
// 并发模型：一把 RWMutex 保护全部表。这与 MySQL 的行锁/事务不同，但内存实现只服务
// 单进程开发与测试，简单一致的锁语义比细粒度锁更重要；所有「原子」方法都保证在
// 单次加锁内完成读改写，因此并发下的不变量（例如 AddQuota）仍然成立。
type Store struct {
	mu  sync.RWMutex
	cfg *config.Config
	// now 是可注入的时钟（测试用），生产默认 time.Now。
	now func() time.Time

	// 各表自增序列（模拟 AUTO_INCREMENT）。
	seqUser, seqToken, seqChannel, seqAbility, seqModel, seqPricing uint64
	seqChannelPrice                                                 uint64
	seqUsage, seqHold, seqOrder, seqRedemption                      uint64
	seqCommission, seqWithdrawal, seqInvoice, seqAudit              uint64

	// users 与其唯一索引（username/email/invite_code/uuid）。
	users        map[uint64]*model.User
	userByName   map[string]uint64
	userByEmail  map[string]uint64
	userByInvite map[string]uint64
	userByUUID   map[string]uint64

	// tokens 与其唯一索引（key_hash/uuid）。
	tokens      map[uint64]*model.Token
	tokenByHash map[string]uint64
	tokenByUUID map[string]uint64

	// channels 与渠道能力绑定（uk_ability: channel_id + model_name）。
	channels  map[uint64]*model.Channel
	abilities map[uint64][]model.ChannelAbility

	// models 以 slug 为主键（uk_models_slug）；pricing 以自增 ID 为主键，
	// 唯一键为 (model_slug, group, effective_from)。
	models  map[string]*model.ModelInfo
	pricing map[uint64]*model.ModelPricing

	// channelPrices 渠道模型显式价（渠道 × 模型 × 分组）；
	// 唯一键 (channel_id, model_slug, group, effective_from)。
	channelPrices map[uint64]*cpricing.Price

	// siteAssets 站点自定义素材（logo/favicon/og）；主键 = 槽位，每个槽位一张。
	siteAssets map[siteassets.Kind]*siteassets.Asset

	// usage_logs 追加式存储；hourly 为小时聚合表。
	usage  []*model.UsageLog
	hourly map[hourlyKey]*model.UsageSummary

	// holds 以 hold_id 为主键。
	holds map[string]*model.QuotaHold

	// orders 以 order_no 为主键；orderByTrade 对应 uk_orders_provider_trade。
	orders       map[string]*model.Order
	orderByTrade map[string]string

	// redemptions 以 ID 为主键，code_hash 唯一。
	redemptions  map[uint64]*model.Redemption
	redeemByHash map[string]uint64

	// commissions 唯一键 (order_id, user_id, level)。
	commissions map[uint64]*model.Commission
	commByKey   map[string]uint64

	withdrawals map[uint64]*model.Withdrawal
	invoices    map[uint64]*model.Invoice

	settings map[string]string
	audits   []*model.AuditLog

	// 各 Repo 句柄（构造后不变）。
	usersRepo        *userRepo
	tokensRepo       *tokenRepo
	channelsRepo     *channelRepo
	modelsRepo       *modelRepo
	pricingRepo      *pricingRepo
	channelPriceRepo *channelPriceRepo
	siteAssetRepo    *siteAssetRepo
	usageRepo        *usageRepo
	holdsRepo        *holdRepo
	ordersRepo       *orderRepo
	redemptionsRepo  *redemptionRepo
	commissionsRepo  *commissionRepo
	withdrawalsRepo  *withdrawalRepo
	invoicesRepo     *invoiceRepo
	settingsRepo     *settingRepo
	auditsRepo       *auditRepo
}

// 编译期断言：*Store 必须满足冻结的 store.Store 契约。
var _ store.Store = (*Store)(nil)

// Open 打开内存存储并预置基础数据（分组、模型目录、定价、root 管理员）。
// 预置是幂等的：重复 Open 不会覆盖后台已经改过的值？
// 注意：每次 Open 都是全新进程内状态，因此「幂等」只针对同一次 Open 内的重复种子。
func Open(ctx context.Context, cfg *config.Config) (*Store, error) {
	if cfg == nil {
		return nil, errors.New("store/mem: 配置不能为空")
	}
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("store/mem: 初始化被取消: %w", err)
	}
	s := newStore(cfg)
	if err := seed(ctx, s); err != nil {
		return nil, err
	}
	return s, nil
}

// newStore 构造空存储并绑定各 Repo。
func newStore(cfg *config.Config) *Store {
	s := &Store{
		cfg: cfg,
		now: time.Now,

		users:        make(map[uint64]*model.User),
		userByName:   make(map[string]uint64),
		userByEmail:  make(map[string]uint64),
		userByInvite: make(map[string]uint64),
		userByUUID:   make(map[string]uint64),

		tokens:      make(map[uint64]*model.Token),
		tokenByHash: make(map[string]uint64),
		tokenByUUID: make(map[string]uint64),

		channels:  make(map[uint64]*model.Channel),
		abilities: make(map[uint64][]model.ChannelAbility),

		models:  make(map[string]*model.ModelInfo),
		pricing: make(map[uint64]*model.ModelPricing),

		channelPrices: make(map[uint64]*cpricing.Price),
		siteAssets:    make(map[siteassets.Kind]*siteassets.Asset),

		usage:  make([]*model.UsageLog, 0, 64),
		hourly: make(map[hourlyKey]*model.UsageSummary),

		holds: make(map[string]*model.QuotaHold),

		orders:       make(map[string]*model.Order),
		orderByTrade: make(map[string]string),

		redemptions:  make(map[uint64]*model.Redemption),
		redeemByHash: make(map[string]uint64),

		commissions: make(map[uint64]*model.Commission),
		commByKey:   make(map[string]uint64),

		withdrawals: make(map[uint64]*model.Withdrawal),
		invoices:    make(map[uint64]*model.Invoice),

		settings: make(map[string]string),
		audits:   make([]*model.AuditLog, 0, 16),
	}
	s.usersRepo = &userRepo{s: s}
	s.tokensRepo = &tokenRepo{s: s}
	s.channelsRepo = &channelRepo{s: s}
	s.modelsRepo = &modelRepo{s: s}
	s.pricingRepo = &pricingRepo{s: s}
	s.channelPriceRepo = &channelPriceRepo{s: s}
	s.siteAssetRepo = &siteAssetRepo{s: s}
	s.usageRepo = &usageRepo{s: s}
	s.holdsRepo = &holdRepo{s: s}
	s.ordersRepo = &orderRepo{s: s}
	s.redemptionsRepo = &redemptionRepo{s: s}
	s.commissionsRepo = &commissionRepo{s: s}
	s.withdrawalsRepo = &withdrawalRepo{s: s}
	s.invoicesRepo = &invoiceRepo{s: s}
	s.settingsRepo = &settingRepo{s: s}
	s.auditsRepo = &auditRepo{s: s}
	return s
}

// Users 返回用户仓储。
func (s *Store) Users() store.UserRepo { return s.usersRepo }

// Tokens 返回令牌仓储。
func (s *Store) Tokens() store.TokenRepo { return s.tokensRepo }

// Channels 返回渠道仓储。
func (s *Store) Channels() store.ChannelRepo { return s.channelsRepo }

// Models 返回模型目录仓储。
func (s *Store) Models() store.ModelRepo { return s.modelsRepo }

// Pricing 返回定价仓储。
func (s *Store) Pricing() store.PricingRepo { return s.pricingRepo }

// Usage 返回用量仓储。
func (s *Store) Usage() store.UsageRepo { return s.usageRepo }

// Holds 返回预扣仓储。
func (s *Store) Holds() store.HoldRepo { return s.holdsRepo }

// Orders 返回订单仓储。
func (s *Store) Orders() store.OrderRepo { return s.ordersRepo }

// Redemptions 返回卡密仓储。
func (s *Store) Redemptions() store.RedemptionRepo { return s.redemptionsRepo }

// Commissions 返回佣金仓储。
func (s *Store) Commissions() store.CommissionRepo { return s.commissionsRepo }

// Withdrawals 返回提现仓储。
func (s *Store) Withdrawals() store.WithdrawalRepo { return s.withdrawalsRepo }

// Invoices 返回发票仓储。
func (s *Store) Invoices() store.InvoiceRepo { return s.invoicesRepo }

// Settings 返回配置仓储。
func (s *Store) Settings() store.SettingRepo { return s.settingsRepo }

// Audits 返回审计仓储。
func (s *Store) Audits() store.AuditRepo { return s.auditsRepo }

// Config 返回构造时使用的配置（只读用途，例如 /readyz 打印驱动与数据源）。
func (s *Store) Config() *config.Config { return s.cfg }

// Ping 健康检查：内存实现永远可用（除非 ctx 已取消）。
func (s *Store) Ping(ctx context.Context) error { return ctx.Err() }

// SchemaVersion 返回 1（内存实现视同全部迁移已应用）。
// 与 mysql 实现一致：调用方不能依赖具体数值，只用于判断「未初始化（0）」。
func (s *Store) SchemaVersion(ctx context.Context) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	return schemaVersion, nil
}

// Close 释放资源。内存实现无外部连接，重复调用安全。
func (s *Store) Close() error { return nil }

// ------------------------------------------------------------------ 时间与取值

// clock 当前时间（UTC）。
func (s *Store) clock() time.Time { return s.now().UTC() }

// stamp 归一写入时间：零值回退当前时间（对应 DATETIME DEFAULT CURRENT_TIMESTAMP）。
func (s *Store) stamp(t time.Time) time.Time {
	if t.IsZero() {
		return s.clock()
	}
	return t.UTC()
}

// stampPtr 归一可空时间：nil 或零值写 NULL。
func (s *Store) stampPtr(t *time.Time) *time.Time {
	if t == nil || t.IsZero() {
		return nil
	}
	v := t.UTC()
	return &v
}

// page 归一化分页参数，与 mysql 实现的 page(limit, offset, def, max) 语义一致：
// limit<=0 取 def、超过 max 截断、offset 不小于 0。
func page(limit, offset, def, max int) (int, int) {
	if limit <= 0 {
		limit = def
	}
	if limit > max {
		limit = max
	}
	if offset < 0 {
		offset = 0
	}
	return limit, offset
}

// normPage 后台列表的常用分页（默认 20，上限 200，与 mysql 实现一致）。
func normPage(limit, offset int) (int, int) {
	return page(limit, offset, defaultPageLimit, maxPageLimit)
}

// paginate 对已排序切片取分页窗口。
func paginate[T any](items []T, limit, offset int) []T {
	if offset >= len(items) {
		return []T{}
	}
	end := offset + limit
	if end > len(items) {
		end = len(items)
	}
	out := make([]T, end-offset)
	copy(out, items[offset:end])
	return out
}

// containsFold 不区分大小写的包含判断（模拟 utf8mb4_0900_ai_ci 的 LIKE 行为）。
func containsFold(haystack, needle string) bool {
	if needle == "" {
		return true
	}
	h := []rune(lowerASCII(haystack))
	n := []rune(lowerASCII(needle))
	if len(n) > len(h) {
		return false
	}
	for i := 0; i+len(n) <= len(h); i++ {
		match := true
		for j := range n {
			if h[i+j] != n[j] {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}

// lowerASCII 仅折叠 ASCII 大小写（邮箱/用户名/模型 slug 都是 ASCII 语义）。
func lowerASCII(s string) string {
	b := []byte(s)
	for i := 0; i < len(b); i++ {
		if b[i] >= 'A' && b[i] <= 'Z' {
			b[i] += 'a' - 'A'
		}
	}
	return string(b)
}

// sortByIDDesc 按主键倒序（MySQL 侧所有后台列表统一 `ORDER BY id DESC`，主键单调，
// 等价于「最新写入在前」且天然稳定）。
func sortByIDDesc[T any](items []T, id func(T) uint64) {
	slices.SortStableFunc(items, func(a, b T) int {
		ia, ib := id(a), id(b)
		switch {
		case ia > ib:
			return -1
		case ia < ib:
			return 1
		}
		return 0
	})
}

// ------------------------------------------------------------------ 深拷贝

// cloneUser 深拷贝用户（指针与切片字段必须独立，避免调用方回写污染库内状态）。
func cloneUser(u *model.User) *model.User {
	if u == nil {
		return nil
	}
	c := *u
	c.Email = cloneStringPtr(u.Email)
	c.PasswordHash = cloneStringPtr(u.PasswordHash)
	c.InviterID = cloneUint64Ptr(u.InviterID)
	c.LastLoginAt = cloneTimePtr(u.LastLoginAt)
	c.DeletedAt = cloneTimePtr(u.DeletedAt)
	return &c
}

// cloneToken 深拷贝令牌。
func cloneToken(t *model.Token) *model.Token {
	if t == nil {
		return nil
	}
	c := *t
	c.Group = cloneStringPtr(t.Group)
	c.ExpiresAt = cloneTimePtr(t.ExpiresAt)
	c.AccessedAt = cloneTimePtr(t.AccessedAt)
	c.DeletedAt = cloneTimePtr(t.DeletedAt)
	c.AllowedModels = cloneStrings(t.AllowedModels)
	c.AllowedIPs = cloneStrings(t.AllowedIPs)
	return &c
}

// cloneChannel 深拷贝渠道。
func cloneChannel(ch *model.Channel) *model.Channel {
	if ch == nil {
		return nil
	}
	c := *ch
	c.APIKeyEnc = cloneBytes(ch.APIKeyEnc)
	c.ModelsRaw = cloneStringPtr(ch.ModelsRaw)
	c.GroupNames = cloneStrings(ch.GroupNames)
	c.ProxyURL = cloneStringPtr(ch.ProxyURL)
	c.BalanceCents = cloneInt64Ptr(ch.BalanceCents)
	c.LastTestedAt = cloneTimePtr(ch.LastTestedAt)
	c.LastError = cloneStringPtr(ch.LastError)
	c.DeletedAt = cloneTimePtr(ch.DeletedAt)
	return &c
}

// cloneModel 深拷贝模型目录条目。
func cloneModel(m *model.ModelInfo) *model.ModelInfo {
	if m == nil {
		return nil
	}
	c := *m
	c.ContextLen = cloneIntPtr(m.ContextLen)
	c.MaxOutput = cloneIntPtr(m.MaxOutput)
	c.Description = cloneStringPtr(m.Description)
	c.SEOTitle = cloneStringPtr(m.SEOTitle)
	c.SEODesc = cloneStringPtr(m.SEODesc)
	c.Features = cloneStrings(m.Features)
	return &c
}

// clonePricing 深拷贝定价（含阶梯数组）。
func clonePricing(p *model.ModelPricing) *model.ModelPricing {
	if p == nil {
		return nil
	}
	c := *p
	c.Tiers = cloneTiers(p.Tiers)
	return &c
}

// cloneUsageLog 深拷贝用量明细。
func cloneUsageLog(l *model.UsageLog) *model.UsageLog {
	if l == nil {
		return nil
	}
	c := *l
	c.ChannelID = cloneUint64Ptr(l.ChannelID)
	return &c
}

// cloneHold 拷贝预扣记录（无指针字段）。
func cloneHold(h *model.QuotaHold) *model.QuotaHold {
	if h == nil {
		return nil
	}
	c := *h
	return &c
}

// cloneOrder 深拷贝订单。
func cloneOrder(o *model.Order) *model.Order {
	if o == nil {
		return nil
	}
	c := *o
	c.ProviderTradeNo = cloneStringPtr(o.ProviderTradeNo)
	c.PaidAt = cloneTimePtr(o.PaidAt)
	c.ClosedAt = cloneTimePtr(o.ClosedAt)
	c.Remark = cloneStringPtr(o.Remark)
	c.RawNotify = cloneStringPtr(o.RawNotify)
	return &c
}

// cloneRedemption 深拷贝卡密。
func cloneRedemption(r *model.Redemption) *model.Redemption {
	if r == nil {
		return nil
	}
	c := *r
	c.UsedBy = cloneUint64Ptr(r.UsedBy)
	c.UsedAt = cloneTimePtr(r.UsedAt)
	c.ExpiresAt = cloneTimePtr(r.ExpiresAt)
	c.CreatedBy = cloneUint64Ptr(r.CreatedBy)
	return &c
}

// cloneCommission 深拷贝佣金。
func cloneCommission(c *model.Commission) *model.Commission {
	if c == nil {
		return nil
	}
	out := *c
	out.SettledAt = cloneTimePtr(c.SettledAt)
	return &out
}

// cloneWithdrawal 深拷贝提现。
func cloneWithdrawal(w *model.Withdrawal) *model.Withdrawal {
	if w == nil {
		return nil
	}
	c := *w
	c.ReviewerID = cloneUint64Ptr(w.ReviewerID)
	c.ReviewedAt = cloneTimePtr(w.ReviewedAt)
	return &c
}

// cloneInvoice 深拷贝发票。
func cloneInvoice(inv *model.Invoice) *model.Invoice {
	if inv == nil {
		return nil
	}
	c := *inv
	c.OrderIDs = cloneStrings(inv.OrderIDs)
	c.TaxNo = cloneStringPtr(inv.TaxNo)
	c.FileURL = cloneStringPtr(inv.FileURL)
	return &c
}

// cloneAudit 深拷贝审计日志。
func cloneAudit(a *model.AuditLog) *model.AuditLog {
	if a == nil {
		return nil
	}
	c := *a
	c.ActorID = cloneUint64Ptr(a.ActorID)
	return &c
}

// cloneAbility 拷贝渠道能力（值类型，无指针）。
func cloneAbility(a model.ChannelAbility) model.ChannelAbility { return a }

func cloneStringPtr(p *string) *string {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func cloneUint64Ptr(p *uint64) *uint64 {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func cloneInt64Ptr(p *int64) *int64 {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func cloneIntPtr(p *int) *int {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func cloneTimePtr(p *time.Time) *time.Time {
	if p == nil {
		return nil
	}
	v := p.UTC()
	return &v
}

func cloneBytes(b []byte) []byte {
	if b == nil {
		return nil
	}
	out := make([]byte, len(b))
	copy(out, b)
	return out
}

func cloneStrings(in []string) []string {
	if in == nil {
		return nil
	}
	out := make([]string, len(in))
	copy(out, in)
	return out
}

func cloneTiers(in []model.Tier) []model.Tier {
	if in == nil {
		return nil
	}
	out := make([]model.Tier, len(in))
	copy(out, in)
	return out
}

// 取值助手（种子数据与测试常用）。
func strPtr(v string) *string    { return &v }
func intPtr(v int) *int          { return &v }
func int64Ptr(v int64) *int64    { return &v }
func uint64Ptr(v uint64) *uint64 { return &v }
