package model

import "time"

// UsageEvent 计量事件（来自数据面，经 Redis Stream 异步落库）。
type UsageEvent struct {
	RequestID         string    `json:"request_id"`
	UserID            uint64    `json:"user_id"`
	TokenID           uint64    `json:"token_id"`
	ChannelID         uint64    `json:"channel_id"`
	ModelSlug         string    `json:"model_slug"`
	Group             string    `json:"group"`
	IsStream          bool      `json:"is_stream"`
	PromptTokens      int       `json:"prompt_tokens"`
	CompletionTokens  int       `json:"completion_tokens"`
	CacheReadTokens   int       `json:"cache_read_tokens"`
	TotalTokens       int       `json:"total_tokens"`
	CostMicro         int64     `json:"cost_micro"`
	UpstreamCostMicro int64     `json:"upstream_cost_micro"`
	RatioApplied      float64   `json:"ratio_applied"`
	UsageEstimated    bool      `json:"usage_estimated"`
	StatusCode        int       `json:"status_code"`
	ErrorCode         string    `json:"error_code"`
	LatencyMS         int       `json:"latency_ms"`
	TTFTMS            int       `json:"ttft_ms"`
	UpstreamMS        int       `json:"upstream_ms"`
	ClientIP          string    `json:"client_ip"`
	CreatedAt         time.Time `json:"created_at"`
}

// UsageLog 用量明细（分区表行）。
type UsageLog struct {
	ID                uint64    `json:"-"`
	RequestID         string    `json:"request_id"`
	UserID            uint64    `json:"user_id"`
	TokenID           uint64    `json:"token_id"`
	ChannelID         *uint64   `json:"channel_id"`
	ModelSlug         string    `json:"model_slug"`
	Group             string    `json:"group"`
	IsStream          bool      `json:"is_stream"`
	PromptTokens      int       `json:"prompt_tokens"`
	CompletionTokens  int       `json:"completion_tokens"`
	CacheReadTokens   int       `json:"cache_read_tokens"`
	TotalTokens       int       `json:"total_tokens"`
	CostMicro         int64     `json:"cost_micro"`
	UpstreamCostMicro int64     `json:"upstream_cost_micro"`
	RatioApplied      float64   `json:"ratio_applied"`
	UsageEstimated    bool      `json:"usage_estimated"`
	StatusCode        int       `json:"status_code"`
	ErrorCode         string    `json:"error_code"`
	LatencyMS         int       `json:"latency_ms"`
	TTFTMS            int       `json:"ttft_ms"`
	UpstreamMS        int       `json:"upstream_ms"`
	ClientIP          string    `json:"client_ip"`
	CreatedAt         time.Time `json:"created_at"`
}

// UsageSummary 聚合查询结果。
type UsageSummary struct {
	Requests         int64 `json:"requests"`
	PromptTokens     int64 `json:"prompt_tokens"`
	CompletionTokens int64 `json:"completion_tokens"`
	TotalTokens      int64 `json:"total_tokens"`
	CostMicro        int64 `json:"cost_micro"`
	Errors           int64 `json:"errors"`
}

// UsageQuery 明细查询条件。
type UsageQuery struct {
	UserID    *uint64
	TokenID   *uint64
	ModelSlug *string
	From      *time.Time
	To        *time.Time
	OnlyError bool
	Limit     int
	Offset    int
}

// 预扣状态。
const (
	HoldStateHeld     = "held"
	HoldStateSettled  = "settled"
	HoldStateReleased = "released"
)

// QuotaHold 预扣记录。
type QuotaHold struct {
	ID          uint64    `json:"-"`
	HoldID      string    `json:"hold_id"`
	UserID      uint64    `json:"user_id"`
	TokenID     uint64    `json:"token_id"`
	AmountMicro int64     `json:"amount_micro"`
	State       string    `json:"state"`
	ExpiresAt   time.Time `json:"expires_at"`
	CreatedAt   time.Time `json:"created_at"`
}

// QuotaChange 额度变动流水（供对账使用）。
type QuotaChange struct {
	ID           uint64    `json:"-"`
	UserID       uint64    `json:"user_id"`
	Kind         string    `json:"kind"` // recharge/consume/refund/grant/redeem/adjust
	AmountMicro  int64     `json:"amount_micro"`
	BalanceAfter int64     `json:"balance_after"`
	RefType      string    `json:"ref_type"`
	RefID        string    `json:"ref_id"`
	Remark       string    `json:"remark"`
	CreatedAt    time.Time `json:"created_at"`
}
