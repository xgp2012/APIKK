// Package store 定义 GateHub 的持久化契约。
// 实现必须满足两条硬约束：
//  1. 所有方法参数化查询，禁止拼接 SQL。
//  2. 额度相关写入只能通过 AddQuota / HoldAPI 等原子方法，禁止 Read-Modify-Write。
//
// 本项目提供两种实现：mysql（生产）与 mem（本地开发/单测，零外部依赖）。
package store

import (
	"context"
	"time"

	"github.com/gatehub/gatehub/internal/model"
)

// Store 是全部仓储的聚合入口。
type Store interface {
	Users() UserRepo
	Tokens() TokenRepo
	Channels() ChannelRepo
	Models() ModelRepo
	Pricing() PricingRepo
	Usage() UsageRepo
	Holds() HoldRepo
	Orders() OrderRepo
	Redemptions() RedemptionRepo
	Commissions() CommissionRepo
	Withdrawals() WithdrawalRepo
	Invoices() InvoiceRepo
	Settings() SettingRepo
	Audits() AuditRepo

	// Ping 健康检查（MySQL 为 db.PingContext）。
	Ping(ctx context.Context) error
	// SchemaVersion 返回迁移版本，未迁移返回 0。
	SchemaVersion(ctx context.Context) (int, error)
	// Close 释放连接。
	Close() error
}

// UserQuery 用户列表筛选。
type UserQuery struct {
	Keyword string
	Role    string
	Group   string
	Status  *int8
	Limit   int
	Offset  int
}

// UserRepo 用户仓储。
type UserRepo interface {
	Create(ctx context.Context, u *model.User) error
	GetByID(ctx context.Context, id uint64) (*model.User, error)
	GetByUUID(ctx context.Context, uuid string) (*model.User, error)
	GetByUsername(ctx context.Context, username string) (*model.User, error)
	GetByEmail(ctx context.Context, email string) (*model.User, error)
	GetByInviteCode(ctx context.Context, code string) (*model.User, error)
	Update(ctx context.Context, u *model.User) error
	List(ctx context.Context, q UserQuery) ([]model.User, int64, error)
	// AddQuota 原子增减可用额度（微元），返回变动后余额。delta 可为负。
	AddQuota(ctx context.Context, userID uint64, deltaMicro int64) (int64, error)
	// AddConsumed 原子累加已消费额度。
	AddConsumed(ctx context.Context, userID uint64, deltaMicro int64) error
	// CountByInviter 统计直接下级数量。
	CountByInviter(ctx context.Context, inviterID uint64) (int64, error)
	// SoftDelete 匿名化注销。
	SoftDelete(ctx context.Context, userID uint64, at time.Time) error
}

// TokenRepo 令牌仓储。
type TokenRepo interface {
	Create(ctx context.Context, t *model.Token) error
	GetByID(ctx context.Context, id uint64) (*model.Token, error)
	GetByUUID(ctx context.Context, uuid string) (*model.Token, error)
	GetByKeyHash(ctx context.Context, hash string) (*model.Token, error)
	ListByUser(ctx context.Context, userID uint64) ([]model.Token, error)
	ListAll(ctx context.Context, limit, offset int) ([]model.Token, error)
	Update(ctx context.Context, t *model.Token) error
	// AddUsed 原子累加令牌已用额度，超限返回 model.ErrConflict。
	AddUsed(ctx context.Context, tokenID uint64, deltaMicro int64) error
	TouchAccessed(ctx context.Context, tokenID uint64, at time.Time) error
	SoftDelete(ctx context.Context, tokenID uint64, at time.Time) error
}

// ChannelRepo 渠道仓储。
type ChannelRepo interface {
	Create(ctx context.Context, c *model.Channel) error
	GetByID(ctx context.Context, id uint64) (*model.Channel, error)
	List(ctx context.Context, includeDisabled bool) ([]model.Channel, error)
	ListByModel(ctx context.Context, modelSlug, group string) ([]model.Channel, error)
	Update(ctx context.Context, c *model.Channel) error
	SoftDelete(ctx context.Context, id uint64, at time.Time) error
	SetAbilities(ctx context.Context, channelID uint64, models []string) error
	ListAbilities(ctx context.Context, channelID uint64) ([]model.ChannelAbility, error)
	SetStatus(ctx context.Context, id uint64, status int8, lastError string) error
}

// ModelRepo 模型目录。
type ModelRepo interface {
	Upsert(ctx context.Context, m *model.ModelInfo) error
	GetBySlug(ctx context.Context, slug string) (*model.ModelInfo, error)
	List(ctx context.Context, publicOnly bool) ([]model.ModelInfo, error)
	Delete(ctx context.Context, slug string) error
}

// PricingRepo 定价。
type PricingRepo interface {
	Upsert(ctx context.Context, p *model.ModelPricing) error
	// Get 取当前生效的最新一条（effective_from <= now）。
	Get(ctx context.Context, modelSlug, group string, now time.Time) (*model.ModelPricing, error)
	ListByModel(ctx context.Context, modelSlug string) ([]model.ModelPricing, error)
	ListAll(ctx context.Context) ([]model.ModelPricing, error)
	Delete(ctx context.Context, id uint64) error
}

// UsageRepo 用量明细。
type UsageRepo interface {
	BatchInsert(ctx context.Context, logs []model.UsageLog) error
	Query(ctx context.Context, q model.UsageQuery) ([]model.UsageLog, int64, error)
	Summary(ctx context.Context, q model.UsageQuery) (model.UsageSummary, error)
	HourlyUpsert(ctx context.Context, logs []model.UsageLog) error
	HourlyRange(ctx context.Context, userID uint64, from, to time.Time) ([]model.UsageSummary, error)
	Count(ctx context.Context) (int64, error)
}

// HoldRepo 预扣。
type HoldRepo interface {
	Create(ctx context.Context, h *model.QuotaHold) error
	GetByHoldID(ctx context.Context, holdID string) (*model.QuotaHold, error)
	UpdateState(ctx context.Context, holdID, state string, at time.Time) error
	ListExpired(ctx context.Context, now time.Time, limit int) ([]model.QuotaHold, error)
	SumHeld(ctx context.Context) (int64, error)
}

// OrderRepo 订单。
type OrderRepo interface {
	Create(ctx context.Context, o *model.Order) error
	GetByOrderNo(ctx context.Context, orderNo string) (*model.Order, error)
	GetByProviderTradeNo(ctx context.Context, provider, tradeNo string) (*model.Order, error)
	Update(ctx context.Context, o *model.Order) error
	List(ctx context.Context, userID *uint64, status string, limit, offset int) ([]model.Order, int64, error)
	ListPendingBefore(ctx context.Context, before time.Time, limit int) ([]model.Order, error)
}

// RedemptionRepo 卡密。
type RedemptionRepo interface {
	CreateBatch(ctx context.Context, items []model.Redemption) error
	GetByCodeHash(ctx context.Context, hash string) (*model.Redemption, error)
	Update(ctx context.Context, r *model.Redemption) error
	List(ctx context.Context, batchNo string, status string, limit, offset int) ([]model.Redemption, int64, error)
	ListExpired(ctx context.Context, now time.Time, limit int) ([]model.Redemption, error)
}

// CommissionRepo 佣金。
type CommissionRepo interface {
	Create(ctx context.Context, c *model.Commission) error
	ListByUser(ctx context.Context, userID uint64, limit, offset int) ([]model.Commission, int64, error)
	ListByState(ctx context.Context, state string, limit, offset int) ([]model.Commission, int64, error)
	UpdateState(ctx context.Context, id uint64, state string, at time.Time) error
	SumByUser(ctx context.Context, userID uint64) (settled int64, pending int64, err error)
}

// WithdrawalRepo 提现。
type WithdrawalRepo interface {
	Create(ctx context.Context, w *model.Withdrawal) error
	List(ctx context.Context, userID *uint64, status string, limit, offset int) ([]model.Withdrawal, int64, error)
	Update(ctx context.Context, w *model.Withdrawal) error
}

// InvoiceRepo 发票。
type InvoiceRepo interface {
	Create(ctx context.Context, inv *model.Invoice) error
	List(ctx context.Context, userID *uint64, status string, limit, offset int) ([]model.Invoice, int64, error)
	Update(ctx context.Context, inv *model.Invoice) error
}

// SettingRepo 键值配置。
type SettingRepo interface {
	Get(ctx context.Context, key string) (string, error)
	Set(ctx context.Context, key, value string) error
	All(ctx context.Context) (map[string]string, error)
}

// AuditRepo 审计日志（只追加，无 UPDATE/DELETE）。
type AuditRepo interface {
	Append(ctx context.Context, a *model.AuditLog) error
	List(ctx context.Context, limit, offset int) ([]model.AuditLog, int64, error)
}
