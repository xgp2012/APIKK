// Package model 定义 GateHub 的领域实体。所有实体字段与 migrations/0001_init.sql 一一对应。
// 约定：
//   - 金额一律为 int64「微元」（1 CNY = 1,000,000 微元），禁止浮点。
//   - 对外暴露的标识使用 UUID / 业务编号（order_no、token id 的 uuid），绝不暴露自增主键。
//   - 时间统一 UTC。
package model

import "time"

// Role 用户角色。root > admin > user。
type Role string

const (
	RoleUser  Role = "user"
	RoleAdmin Role = "admin"
	RoleRoot  Role = "root"
)

// Valid 判断角色是否合法。
func (r Role) Valid() bool {
	switch r {
	case RoleUser, RoleAdmin, RoleRoot:
		return true
	}
	return false
}

// AtLeast 判断 r 的权限是否达到 want。
func (r Role) AtLeast(want Role) bool {
	rank := map[Role]int{RoleUser: 1, RoleAdmin: 2, RoleRoot: 3}
	return rank[r] >= rank[want]
}

// 用户状态。
const (
	UserStatusActive  int8 = 1 // 正常
	UserStatusBanned  int8 = 2 // 封禁
	UserStatusOverdue int8 = 3 // 欠费停用
	UserStatusDeleted int8 = 9 // 已注销（软删）
)

// User 用户实体。
type User struct {
	ID             uint64     `json:"-"`
	UUID           string     `json:"id"`
	Username       string     `json:"username"`
	Email          *string    `json:"email"`
	PasswordHash   *string    `json:"-"`
	Role           Role       `json:"role"`
	Group          string     `json:"group"`
	Status         int8       `json:"status"`
	QuotaAvailable int64      `json:"quota_available"` // 微元
	QuotaConsumed  int64      `json:"quota_consumed"`  // 微元
	InviteCode     string     `json:"invite_code"`
	InviterID      *uint64    `json:"-"`
	AffRatioBps    int32      `json:"aff_ratio"` // 该用户自购返佣比例，基点（800 = 8%）
	AffCodeUsed    bool       `json:"aff_code_used"`
	LastLoginAt    *time.Time `json:"last_login_at"`
	LastLoginIP    string     `json:"last_login_ip"`
	CreatedAt      time.Time  `json:"created_at"`
	UpdatedAt      time.Time  `json:"updated_at"`
	DeletedAt      *time.Time `json:"-"`
}

// Active 用户是否可正常使用服务。
func (u *User) Active() bool { return u.Status == UserStatusActive && u.DeletedAt == nil }

// HasQuota 余额是否足够（微元）。
func (u *User) HasQuota(micro int64) bool { return u.QuotaAvailable >= micro }

// UserGroup 分组，决定计费倍率与限额。
type UserGroup struct {
	Name        string  `json:"name"`
	DisplayName string  `json:"display_name"`
	Ratio       float64 `json:"ratio"`
	RPMLimit    int     `json:"rpm_limit"`
	TPMLimit    int     `json:"tpm_limit"`
	Concurrency int     `json:"concurrency"`
	IsDefault   bool    `json:"is_default"`
	Description string  `json:"description"`
}
