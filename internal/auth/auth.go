// Package auth 定义鉴权与会话契约，并实现令牌/用户/登录相关服务（实现见 service.go）。
package auth

import (
	"context"
	"time"

	"github.com/gatehub/gatehub/internal/model"
)

// Principal 一次请求的鉴权上下文。数据面挂 Token，控制面挂 User。
type Principal struct {
	User  *model.User
	Token *model.Token
	Group model.UserGroup
	Ratio float64
	// Scopes 为空表示全部权限；控制面用于 RBAC。
	Scopes []string
	// StepUp 表示当前会话持有未过期的 step-up 票据（敏感操作放行）。
	StepUp bool
	// Degraded 标记本次鉴权使用了降级路径（Redis 不可用）。
	Degraded bool
}

// Tokens 登录/刷新返回的会话令牌。
type Tokens struct {
	AccessToken  string      `json:"access_token"`
	RefreshToken string      `json:"refresh_token"`
	TokenType    string      `json:"token_type"`
	ExpiresAt    time.Time   `json:"expires_at"`
	User         *model.User `json:"user"`
}

// RegisterInput 注册入参。
type RegisterInput struct {
	Username   string
	Email      string
	Password   string
	InviteCode string
	ClientIP   string
}

// LoginInput 登录入参。
type LoginInput struct {
	Account  string // 用户名或邮箱
	Password string
	ClientIP string
}

// TokenCreateInput 创建 API Key 的入参。
type TokenCreateInput struct {
	UserID        uint64
	Name          string
	Group         *string
	QuotaLimit    int64
	RateLimitQPS  int
	ExpiresAt     *time.Time
	AllowedModels []string
	AllowedIPs    []string
}

// TokenCreateResult 创建结果（明文只返回一次）。
type TokenCreateResult struct {
	Token *model.Token
	Plain string
}

// Service 鉴权服务。
type Service interface {
	// AuthenticateAPIKey 数据面鉴权：Bearer/x-api-key/?key= 均归一为 rawKey。
	AuthenticateAPIKey(ctx context.Context, rawKey, clientIP string) (*Principal, error)
	// Register 注册并按邀请码绑定上下级。
	Register(ctx context.Context, in RegisterInput) (Tokens, error)
	// Login 登录（用户名或邮箱）。
	Login(ctx context.Context, in LoginInput) (Tokens, error)
	// Refresh 刷新会话（轮换刷新令牌，检测重放）。
	Refresh(ctx context.Context, refreshToken string) (Tokens, error)
	// Logout 注销（刷新令牌入黑名单）。
	Logout(ctx context.Context, refreshToken string) error
	// ParseSession 解析控制面访问令牌。
	ParseSession(ctx context.Context, accessToken string) (*Principal, error)
	// ChangePassword 修改密码。
	ChangePassword(ctx context.Context, userID uint64, oldPw, newPw string) error
	// CreateToken 创建 API Key。
	CreateToken(ctx context.Context, in TokenCreateInput) (*TokenCreateResult, error)
	// RotateToken 轮换 API Key，返回新明文（旧 key 立即失效）。
	RotateToken(ctx context.Context, userID uint64, tokenUUID string) (string, error)
	// LoadUserGroup 读取分组倍率与限额（带缓存）。
	LoadUserGroup(ctx context.Context, name string) (model.UserGroup, error)
	// IssueStepUp 敏感操作二次验证，返回 step-up 票据。
	IssueStepUp(ctx context.Context, accessToken, totpCode string) (string, error)
	// VerifyStepUp 校验 step-up 票据。
	VerifyStepUp(ctx context.Context, ticket string) error
}
