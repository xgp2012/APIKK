package model

import "time"

// 令牌状态。
const (
	TokenStatusActive   int8 = 1
	TokenStatusDisabled int8 = 2
	TokenStatusExpired  int8 = 3
	TokenStatusExhaust  int8 = 4 // 额度耗尽
)

// Token API Key。库中仅存 sha256(pepper‖key) 与前缀。
type Token struct {
	ID            uint64     `json:"-"`
	UUID          string     `json:"id"`
	UserID        uint64     `json:"-"`
	Name          string     `json:"name"`
	KeyPrefix     string     `json:"key_prefix"`
	KeyHash       string     `json:"-"`
	Group         *string    `json:"group"`
	Status        int8       `json:"status"`
	QuotaLimit    int64      `json:"quota_limit"` // -1 无限
	QuotaUsed     int64      `json:"quota_used"`
	RateLimitQPS  int        `json:"rate_limit_qps"`
	ExpiresAt     *time.Time `json:"expires_at"`
	AllowedModels []string   `json:"allowed_models"`
	AllowedIPs    []string   `json:"allowed_ips"`
	CreatedAt     time.Time  `json:"created_at"`
	AccessedAt    *time.Time `json:"accessed_at"`
	DeletedAt     *time.Time `json:"-"`
}

// Usable 令牌在此刻是否可用（不含额度判断）。
func (t *Token) Usable(now time.Time) bool {
	if t.DeletedAt != nil || t.Status != TokenStatusActive {
		return false
	}
	if t.ExpiresAt != nil && t.ExpiresAt.Before(now) {
		return false
	}
	return true
}

// Unlimited 是否额度无限。
func (t *Token) Unlimited() bool { return t.QuotaLimit < 0 }

// ModelAllowed 模型是否在令牌白名单内（空 = 全部允许）。
func (t *Token) ModelAllowed(name string) bool {
	if len(t.AllowedModels) == 0 {
		return true
	}
	for _, m := range t.AllowedModels {
		if m == name || m == "*" {
			return true
		}
	}
	return false
}
