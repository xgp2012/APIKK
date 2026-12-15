package model

import "time"

// 订单相关常量。
const (
	OrderKindRecharge     = "recharge"
	OrderKindSubscription = "subscription"
	OrderKindInvoiceFee   = "invoice_fee"

	OrderStatusCreated  = "created"
	OrderStatusPending  = "pending"
	OrderStatusPaid     = "paid"
	OrderStatusClosed   = "closed"
	OrderStatusRefunded = "refunded"
	OrderStatusFailed   = "failed"

	PayProviderEpay       = "epay"
	PayProviderRedemption = "redemption"
	PayProviderManual     = "manual"
	PayProviderBank       = "bank"
)

// Order 充值订单。
type Order struct {
	ID              uint64     `json:"id"`
	OrderNo         string     `json:"order_no"`
	UserID          uint64     `json:"user_id"`
	Kind            string     `json:"kind"`
	AmountMicro     int64      `json:"amount_micro"`
	CreditMicro     int64      `json:"credit_micro"`
	PayMethod       string     `json:"pay_method"`
	Provider        string     `json:"provider"`
	ProviderTradeNo *string    `json:"provider_trade_no"`
	Status          string     `json:"status"`
	ClientIP        string     `json:"client_ip"`
	PaidAt          *time.Time `json:"paid_at"`
	ClosedAt        *time.Time `json:"closed_at"`
	Remark          *string    `json:"remark"`
	RawNotify       *string    `json:"-"`
	CreatedAt       time.Time  `json:"created_at"`
	UpdatedAt       time.Time  `json:"updated_at"`
}

// 卡密状态。
const (
	RedemptionUnused   = "unused"
	RedemptionUsed     = "used"
	RedemptionDisabled = "disabled"
	RedemptionExpired  = "expired"
)

// Redemption 卡密（仅存 hash）。
type Redemption struct {
	ID          uint64     `json:"id"`
	CodeHash    string     `json:"-"`
	CodePrefix  string     `json:"code_prefix"`
	BatchNo     string     `json:"batch_no"`
	CreditMicro int64      `json:"credit_micro"`
	Status      string     `json:"status"`
	UsedBy      *uint64    `json:"-"`
	UsedAt      *time.Time `json:"used_at"`
	ExpiresAt   *time.Time `json:"expires_at"`
	CreatedBy   *uint64    `json:"-"`
	CreatedAt   time.Time  `json:"created_at"`
}

// 佣金状态。
const (
	CommissionPending  = "pending"
	CommissionSettled  = "settled"
	CommissionReversed = "reversed"
)

// Commission 佣金（两级分销）。
type Commission struct {
	ID          uint64     `json:"id"`
	UserID      uint64     `json:"user_id"`
	FromUserID  uint64     `json:"from_user_id"`
	OrderID     uint64     `json:"-"`
	Level       int        `json:"level"`
	AmountMicro int64      `json:"amount_micro"`
	State       string     `json:"state"`
	SettledAt   *time.Time `json:"settled_at"`
	CreatedAt   time.Time  `json:"created_at"`
}

// 提现状态。
const (
	WithdrawalApplied  = "applied"
	WithdrawalApproved = "approved"
	WithdrawalRejected = "rejected"
	WithdrawalPaid     = "paid"
)

// Withdrawal 提现申请。
type Withdrawal struct {
	ID          uint64     `json:"id"`
	UserID      uint64     `json:"user_id"`
	AmountMicro int64      `json:"amount_micro"`
	Method      string     `json:"method"`
	AccountInfo string     `json:"account_info"`
	Status      string     `json:"status"`
	ReviewerID  *uint64    `json:"-"`
	ReviewedAt  *time.Time `json:"reviewed_at"`
	CreatedAt   time.Time  `json:"created_at"`
}

// 发票状态。
const (
	InvoiceApplied  = "applied"
	InvoiceIssuing  = "issuing"
	InvoiceIssued   = "issued"
	InvoiceRejected = "rejected"
)

// Invoice 发票申请。
type Invoice struct {
	ID          uint64    `json:"id"`
	UserID      uint64    `json:"user_id"`
	OrderIDs    []string  `json:"order_ids"`
	TitleType   string    `json:"title_type"`
	Title       string    `json:"title"`
	TaxNo       *string   `json:"tax_no"`
	AmountMicro int64     `json:"amount_micro"`
	Email       string    `json:"email"`
	Status      string    `json:"status"`
	FileURL     *string   `json:"file_url"`
	CreatedAt   time.Time `json:"created_at"`
}

// AuditLog 审计日志（只追加）。
type AuditLog struct {
	ID        uint64    `json:"id"`
	ActorID   *uint64   `json:"actor_id"`
	Action    string    `json:"action"`
	Target    string    `json:"target"`
	IP        string    `json:"ip"`
	Detail    string    `json:"detail"`
	CreatedAt time.Time `json:"created_at"`
}

// Notification 站内信/通知。
type Notification struct {
	ID        uint64     `json:"-"`
	UserID    *uint64    `json:"-"`
	Channel   string     `json:"channel"`
	Title     string     `json:"title"`
	Body      string     `json:"body"`
	ReadAt    *time.Time `json:"read_at"`
	CreatedAt time.Time  `json:"created_at"`
}
