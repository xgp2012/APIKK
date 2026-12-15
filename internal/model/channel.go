package model

import "time"

// 渠道类型。
const (
	ChannelTypeOpenAI           = "openai"
	ChannelTypeAnthropic        = "anthropic"
	ChannelTypeGemini           = "gemini"
	ChannelTypeAzure            = "azure"
	ChannelTypeCustom           = "custom"
	ChannelTypeOpenAICompatible = "openai_compatible"
)

// 渠道状态。
const (
	ChannelStatusEnabled   int8 = 1
	ChannelStatusDisabled  int8 = 2 // 手动禁用
	ChannelStatusCircuited int8 = 3 // 自动熔断
)

// Channel 上游渠道。
type Channel struct {
	ID           uint64     `json:"-"`
	Name         string     `json:"name"`
	Type         string     `json:"type"`
	BaseURL      string     `json:"base_url"`
	APIKeyEnc    []byte     `json:"-"` // AES-256-GCM 密文（含 nonce）
	KeyVersion   int16      `json:"key_version"`
	ModelsRaw    *string    `json:"-"`
	GroupNames   []string   `json:"groups"`
	Priority     int        `json:"priority"`
	Weight       int        `json:"weight"`
	Status       int8       `json:"status"`
	MaxConns     int        `json:"max_conns"`
	TimeoutMS    int        `json:"timeout_ms"`
	ProxyURL     *string    `json:"proxy_url"`
	BalanceCents *int64     `json:"balance_cents"`
	LastTestedAt *time.Time `json:"last_tested_at"`
	LastError    *string    `json:"last_error"`
	CreatedAt    time.Time  `json:"created_at"`
	DeletedAt    *time.Time `json:"-"`
}

// ModelInfo 模型目录条目（SE0 定价页数据源）。
type ModelInfo struct {
	ID          uint64    `json:"-"`
	Slug        string    `json:"slug"`
	DisplayName string    `json:"display_name"`
	Provider    string    `json:"provider"`
	Modality    string    `json:"modality"`
	ContextLen  *int      `json:"context_len"`
	MaxOutput   *int      `json:"max_output"`
	Description *string   `json:"description"`
	Features    []string  `json:"features"`
	IsPublic    bool      `json:"is_public"`
	SEOTitle    *string   `json:"seo_title"`
	SEODesc     *string   `json:"seo_desc"`
	SortOrder   int       `json:"sort_order"`
	CreatedAt   time.Time `json:"created_at"`
}

// 计价模式。
const (
	PricingModePerToken  = "per_token"
	PricingModePerCall   = "per_call"
	PricingModePerSecond = "per_second"
	PricingModeTiered    = "tiered"
)

// Tier 阶梯档位。
type Tier struct {
	FromTokens  int   `json:"from_tokens"`
	PriceInput  int64 `json:"price_input"`
	PriceOutput int64 `json:"price_output"`
}

// ModelPricing 模型定价（分组 × 模型 × 生效时间）。
type ModelPricing struct {
	ID              uint64    `json:"-"`
	ModelSlug       string    `json:"model_slug"`
	Group           string    `json:"group"`
	Mode            string    `json:"mode"`
	PriceInput      int64     `json:"price_input"` // 微元 / 1K tokens
	PriceOutput     int64     `json:"price_output"`
	PriceCacheRead  int64     `json:"price_cache_read"`
	PriceCacheWrite int64     `json:"price_cache_write"`
	PriceReasoning  int64     `json:"price_reasoning"`
	PricePerCall    int64     `json:"price_per_call"`
	Tiers           []Tier    `json:"tiers"`
	EffectiveFrom   time.Time `json:"effective_from"`
}

// ChannelAbility 渠道-模型能力绑定。
type ChannelAbility struct {
	ID        uint64 `json:"-"`
	ChannelID uint64 `json:"channel_id"`
	ModelName string `json:"model_name"`
	Enabled   bool   `json:"enabled"`
}
