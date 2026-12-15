package httpapi

// 本文件实现公开认证端点：注册、登录、刷新、登出、step-up 票据签发，
// 以及当前登录用户自助的 TOTP（RFC 6238 两步验证）绑定管理。
// 语义（plan 8.2 / 14.2 / CONTRACTS 第 4 节）：
//   - 注册/登录均做限速（IP + 账户），失败一律不区分「用户不存在/密码错」；
//   - 访问令牌走响应体（Authorization: Bearer），刷新令牌同时下发 HttpOnly Cookie 便于控制台续期；
//   - 刷新令牌使用即轮换，重放检测由 auth.Service 负责（这里只透传错误）；
//   - 登出/改密后把当前 access token 的 jti 写入黑名单，使其立即失效（不等待自然过期）。

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/gatehub/gatehub/internal/auth"
	"github.com/gatehub/gatehub/internal/model"
)

// registerRequest 注册入参（严格字段：只接受下列键）。
type registerRequest struct {
	Username   string `json:"username"`
	Email      string `json:"email"`
	Password   string `json:"password"`
	InviteCode string `json:"invite_code"`
	// AffCode/aff 是前端邀请链接常见写法，与 invite_code 等价。
	AffCode string `json:"aff_code"`
	Aff     string `json:"aff"`
}

// loginRequest 登录入参：account 可为用户名或邮箱。
type loginRequest struct {
	Account  string `json:"account"`
	Username string `json:"username"`
	Email    string `json:"email"`
	Password string `json:"password"`
}

// refreshRequest 刷新/登出入参。
type refreshRequest struct {
	RefreshToken string `json:"refresh_token"`
}

// stepUpRequest step-up 入参。
type stepUpRequest struct {
	TOTPCode string `json:"totp_code"`
}

// totpEnableRequest 启用 TOTP 入参。
// secret 来自 POST /user/totp/setup 的一次性下发，code 为验证器当前显示的 6 位动态码。
type totpEnableRequest struct {
	Secret string `json:"secret"`
	Code   string `json:"code"`
}

// totpDisableRequest 关闭 TOTP 入参：需要当前动态码二次确认。
type totpDisableRequest struct {
	Code string `json:"code"`
}

// totpService auth.Service 之外的 TOTP 扩展能力。
// auth.Service 已冻结（auth.go 不可改），因此扩展方法只能通过类型断言取用。
type totpService interface {
	EnableTOTP(ctx context.Context, userID uint64, secret string) error
	DisableTOTP(ctx context.Context, userID uint64) error
	TOTPStatus(ctx context.Context, userID uint64) (enabled bool, secret string, err error)
}

// sessionRevoker 访问令牌 jti 吊销能力（同样不在冻结接口内）。
type sessionRevoker interface {
	RevokeSession(ctx context.Context, accessToken string) error
}

// handleRegister POST /api/v1/auth/register
func (s *Server) handleRegister(w http.ResponseWriter, r *http.Request) {
	if !s.authReady(w) || !s.storeReady(w) {
		return
	}
	if !s.registrationOpen(r) {
		writeError(w, model.Forbidden("站点已关闭注册"))
		return
	}
	ip := ClientIP(r)
	if err := s.registerGuard(r.Context(), ip); err != nil {
		writeError(w, err)
		return
	}

	var req registerRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, err)
		return
	}
	invite := strings.TrimSpace(req.InviteCode)
	if invite == "" {
		invite = strings.TrimSpace(req.AffCode)
	}
	if invite == "" {
		invite = strings.TrimSpace(req.Aff)
	}

	tokens, err := s.Auth.Register(r.Context(), auth.RegisterInput{
		Username:   strings.TrimSpace(req.Username),
		Email:      strings.TrimSpace(req.Email),
		Password:   req.Password,
		InviteCode: invite,
		ClientIP:   ip,
	})
	if err != nil {
		writeError(w, err)
		return
	}
	s.setRefreshCookie(w, tokens.RefreshToken)
	// 注册成功不写审计（非管理动作），但留一条结构化日志便于风控回捞。
	if s.Log != nil {
		s.Log.Info("control:register", "user_id", userIDOf(tokens), "client_ip", ip)
	}
	writeJSON(w, http.StatusOK, tokens)
}

// registrationOpen 读取 settings 的注册开关（默认开）。
func (s *Server) registrationOpen(r *http.Request) bool {
	if s.Store == nil {
		return true
	}
	raw, err := s.Store.Settings().Get(r.Context(), "register:enabled")
	if err != nil {
		return true // 读不到按默认开放，避免 store 抖动导致无法注册
	}
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "false", "0", "off", "no":
		return false
	}
	return true
}

// handleLogin POST /api/v1/auth/login
func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	if !s.authReady(w) {
		return
	}
	var req loginRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, err)
		return
	}
	account := strings.TrimSpace(req.Account)
	if account == "" {
		account = strings.TrimSpace(req.Username)
	}
	if account == "" {
		account = strings.TrimSpace(req.Email)
	}
	if account == "" || req.Password == "" {
		writeError(w, model.BadRequest("用户名/邮箱与密码不能为空"))
		return
	}
	ip := ClientIP(r)
	if err := s.loginGuard(r.Context(), account, ip); err != nil {
		writeError(w, err)
		return
	}

	tokens, err := s.Auth.Login(r.Context(), auth.LoginInput{
		Account:  account,
		Password: req.Password,
		ClientIP: ip,
	})
	if err != nil {
		writeError(w, err)
		return
	}
	s.setRefreshCookie(w, tokens.RefreshToken)
	writeJSON(w, http.StatusOK, tokens)
}

// handleRefresh POST /api/v1/auth/refresh
func (s *Server) handleRefresh(w http.ResponseWriter, r *http.Request) {
	if !s.authReady(w) {
		return
	}
	raw := s.readRefreshToken(w, r)
	if raw == "" {
		writeError(w, model.Unauthorized("缺少刷新令牌"))
		return
	}
	tokens, err := s.Auth.Refresh(r.Context(), raw)
	if err != nil {
		s.clearRefreshCookie(w)
		writeError(w, err)
		return
	}
	s.setRefreshCookie(w, tokens.RefreshToken)
	writeJSON(w, http.StatusOK, tokens)
}

// handleLogout POST /api/v1/auth/logout
// 幂等：即使令牌已失效也返回 204（前端清理本地状态即可）。
func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if !s.authReady(w) {
		return
	}
	raw := s.readRefreshToken(w, r)
	if raw != "" {
		if err := s.Auth.Logout(r.Context(), raw); err != nil {
			// 幂等语义：令牌本来就不存在/已失效不算错误；其它错误（store 故障等）如实返回。
			if model.AsError(err).HTTPStatus != http.StatusUnauthorized && !isNotFound(err) {
				writeError(w, err)
				return
			}
		}
	}
	s.clearRefreshCookie(w)
	// 刷新令牌已清理，再尽力吊销当前访问令牌：即使调用方只带 access token 登出，
	// 也不会在剩余有效期内被继续使用（失败仅 Warn，不阻断登出的幂等语义）。
	s.revokeCurrentSession(r.Context(), r)
	w.WriteHeader(http.StatusNoContent)
}

// revokeCurrentSession 把当前请求的访问令牌 jti 写入黑名单（登出/改密）。
// auth.Service 是冻结接口，不能直接新增方法，故用类型断言取 RevokeSession；
// 缓存/解析失败只记 Warn，主流程（登出、改密已完成）不受影响。
func (s *Server) revokeCurrentSession(ctx context.Context, r *http.Request) {
	if s.Auth == nil {
		return
	}
	rv, ok := s.Auth.(sessionRevoker)
	if !ok {
		return
	}
	token := sessionToken(r)
	if token == "" {
		return
	}
	if err := rv.RevokeSession(ctx, token); err != nil && s.Log != nil {
		s.Log.Warn("吊销访问令牌失败（不阻断主流程）",
			slog.String("path", r.URL.Path),
			slog.String("err", err.Error()))
	}
}

// handleStepUp POST /api/v1/auth/step-up（登录态）
// 返回一次性票据（默认 5 分钟），敏感操作在 X-Step-Up-Ticket 头中携带。
// 已绑定 TOTP 的账号必须携带 6 位动态码（±1 时间窗、同码 90s 内不可重放）；
// 未绑定的账号空码仍按「仅校验当前会话」的兼容路径签发。
func (s *Server) handleStepUp(w http.ResponseWriter, r *http.Request) {
	if !s.authReady(w) || !s.storeReady(w) {
		return
	}
	p, ok := MustPrincipal(r.Context())
	if !ok || p.User == nil {
		writeError(w, model.Unauthorized("缺少有效会话"))
		return
	}
	var req stepUpRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, err)
		return
	}
	ticket, err := s.Auth.IssueStepUp(r.Context(), sessionToken(r), strings.TrimSpace(req.TOTPCode))
	if err != nil {
		writeError(w, err)
		return
	}
	ttl := 5 * time.Minute
	if s.Cfg != nil && s.Cfg.Auth.StepUpTTL > 0 {
		ttl = s.Cfg.Auth.StepUpTTL
	}
	// 签发 step-up 票据属于敏感动作，软审计（失败不阻断，避免用户被卡死）。
	s.auditSoft(r.Context(), r, "auth.step_up_issued", "user:"+p.User.UUID, map[string]any{
		"expires_in": int(ttl.Seconds()),
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"ticket":     ticket,
		"expires_in": int(ttl.Seconds()),
		"header":     "X-Step-Up-Ticket",
	})
}

// ---------------------------------------------------------------- TOTP 自助绑定

// totpUnavailable TOTP 扩展能力未装配（例如注入了精简的 auth.Service 实现）。
func totpUnavailable() error {
	return model.NewError(http.StatusServiceUnavailable, model.ErrServiceUnavailable, "TOTP 服务未装配")
}

// handleTOTPSetup POST /api/v1/user/totp/setup
// 生成一次性 TOTP 密钥并返回 otpauth:// provisioning URI（二维码明文）。
// 本步骤不落库：密钥只随本次响应下发，用户把密钥/二维码录入验证器后，
// 需带下一动态码调用 /user/totp/enable 才算完成绑定（避免「生成了但从未验证」的悬空状态）。
func (s *Server) handleTOTPSetup(w http.ResponseWriter, r *http.Request) {
	if !s.authReady(w) || !s.storeReady(w) {
		return
	}
	p, ok := MustPrincipal(r.Context())
	if !ok || p.User == nil {
		writeError(w, model.Unauthorized("缺少有效会话"))
		return
	}
	if _, ok := s.Auth.(totpService); !ok {
		writeError(w, totpUnavailable())
		return
	}

	secret, err := auth.GenerateTOTPSecret()
	if err != nil {
		writeError(w, model.Internal(err))
		return
	}
	issuer := "GateHub"
	if s.Cfg != nil {
		if d := strings.TrimSpace(s.Cfg.Site.Domain); d != "" {
			issuer = d
		}
	}
	account := strings.TrimSpace(p.User.Username)
	if account == "" {
		account = p.User.UUID
	}
	provisioning := auth.TOTPProvisioningURL(issuer, account, secret)

	// 密钥不写日志、不写审计明细；只通过本次响应下发。
	writeJSON(w, http.StatusOK, map[string]any{
		"secret":           secret,
		"provisioning_url": provisioning,
		"qr_text":          provisioning, // 前端二维码组件可直接渲染该文本
		"issuer":           issuer,
		"account":          account,
		"algorithm":        "SHA1",
		"digits":           6,
		"period":           30,
	})
}

// handleTOTPEnable POST /api/v1/user/totp/enable
// 入参 {"secret","code"}：先按 RFC6238（±1 窗）校验动态码，通过后才持久化并启用。
func (s *Server) handleTOTPEnable(w http.ResponseWriter, r *http.Request) {
	if !s.authReady(w) || !s.storeReady(w) {
		return
	}
	p, ok := MustPrincipal(r.Context())
	if !ok || p.User == nil {
		writeError(w, model.Unauthorized("缺少有效会话"))
		return
	}
	svc, ok := s.Auth.(totpService)
	if !ok {
		writeError(w, totpUnavailable())
		return
	}

	var req totpEnableRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, err)
		return
	}
	secret := strings.TrimSpace(req.Secret)
	code := strings.TrimSpace(req.Code)
	if secret == "" {
		writeError(w, model.BadRequest("缺少 TOTP 密钥，请先调用 /api/v1/user/totp/setup").WithParam("secret"))
		return
	}
	if len(code) != 6 || !allDigits(code) {
		writeError(w, model.BadRequest("TOTP 验证码必须为 6 位数字").WithParam("code"))
		return
	}
	now := time.Now()
	// 先验证密钥格式（非法 base32 与「码错误」分开报，便于前端引导）。
	if _, err := auth.TOTPCode(secret, now); err != nil {
		writeError(w, model.BadRequest("TOTP 密钥格式非法（需 base32 编码）").WithParam("secret"))
		return
	}
	if !auth.VerifyTOTP(secret, code, now) {
		writeError(w, model.BadRequest("动态码校验失败，请确认验证器时间与密钥是否一致").WithParam("code"))
		return
	}
	if err := svc.EnableTOTP(r.Context(), p.User.ID, secret); err != nil {
		writeError(w, err)
		return
	}
	s.auditSoft(r.Context(), r, "user.totp_enable", "user:"+p.User.UUID, map[string]any{
		"method": "totp",
	})
	writeJSON(w, http.StatusOK, map[string]any{"enabled": true})
}

// handleTOTPDisable POST /api/v1/user/totp/disable
// 入参 {"code"}：关闭两步验证属于账号安全动作，必须验证当前动态码。
func (s *Server) handleTOTPDisable(w http.ResponseWriter, r *http.Request) {
	if !s.authReady(w) || !s.storeReady(w) {
		return
	}
	p, ok := MustPrincipal(r.Context())
	if !ok || p.User == nil {
		writeError(w, model.Unauthorized("缺少有效会话"))
		return
	}
	svc, ok := s.Auth.(totpService)
	if !ok {
		writeError(w, totpUnavailable())
		return
	}

	var req totpDisableRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, err)
		return
	}
	code := strings.TrimSpace(req.Code)
	enabled, secret, err := svc.TOTPStatus(r.Context(), p.User.ID)
	if err != nil {
		writeError(w, err)
		return
	}
	if !enabled {
		writeError(w, model.BadRequest("尚未启用 TOTP，无需关闭"))
		return
	}
	if len(code) != 6 || !allDigits(code) {
		writeError(w, model.BadRequest("关闭 TOTP 需要验证器当前的 6 位动态码").WithParam("code"))
		return
	}
	if !auth.VerifyTOTP(secret, code, time.Now()) {
		writeError(w, model.BadRequest("动态码错误，关闭 TOTP 需要当前有效的动态码").WithParam("code"))
		return
	}
	if err := svc.DisableTOTP(r.Context(), p.User.ID); err != nil {
		writeError(w, err)
		return
	}
	s.auditSoft(r.Context(), r, "user.totp_disable", "user:"+p.User.UUID, map[string]any{
		"method": "totp",
	})
	writeJSON(w, http.StatusOK, map[string]any{"enabled": false})
}

// handleTOTPStatus GET /api/v1/user/totp
// 只回显是否启用，绝不回显密钥（secret 仅服务端内部使用）。
func (s *Server) handleTOTPStatus(w http.ResponseWriter, r *http.Request) {
	if !s.authReady(w) || !s.storeReady(w) {
		return
	}
	p, ok := MustPrincipal(r.Context())
	if !ok || p.User == nil {
		writeError(w, model.Unauthorized("缺少有效会话"))
		return
	}
	svc, ok := s.Auth.(totpService)
	if !ok {
		writeError(w, totpUnavailable())
		return
	}
	enabled, _, err := svc.TOTPStatus(r.Context(), p.User.ID)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"enabled": enabled})
}

// readRefreshToken 取刷新令牌：请求体优先，回退 HttpOnly Cookie。
func (s *Server) readRefreshToken(w http.ResponseWriter, r *http.Request) string {
	if r.ContentLength != 0 || r.Header.Get("Content-Length") != "" {
		var req refreshRequest
		if err := decodeJSON(w, r, &req); err == nil && strings.TrimSpace(req.RefreshToken) != "" {
			return strings.TrimSpace(req.RefreshToken)
		}
	}
	if c, err := r.Cookie(sessionRefreshCookie); err == nil && strings.TrimSpace(c.Value) != "" {
		return strings.TrimSpace(c.Value)
	}
	return ""
}

// setRefreshCookie 下发刷新令牌 Cookie（HttpOnly + SameSite=Lax，plan 14.2）。
func (s *Server) setRefreshCookie(w http.ResponseWriter, token string) {
	if strings.TrimSpace(token) == "" {
		return
	}
	ttl := 7 * 24 * time.Hour
	if s.Cfg != nil && s.Cfg.Auth.RefreshTTL > 0 {
		ttl = s.Cfg.Auth.RefreshTTL
	}
	http.SetCookie(w, &http.Cookie{
		Name:     sessionRefreshCookie,
		Value:    token,
		Path:     "/api/v1/auth",
		HttpOnly: true,
		Secure:   s.cookieSecure(),
		SameSite: http.SameSiteLaxMode,
		MaxAge:   int(ttl.Seconds()),
	})
}

// clearRefreshCookie 清理刷新令牌 Cookie。
func (s *Server) clearRefreshCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionRefreshCookie,
		Value:    "",
		Path:     "/api/v1/auth",
		HttpOnly: true,
		Secure:   s.cookieSecure(),
		SameSite: http.SameSiteLaxMode,
		MaxAge:   -1,
	})
}

// cookieSecure 本地开发（localhost/127.0.0.1）允许非 Secure Cookie，避免 http 下无法续期。
func (s *Server) cookieSecure() bool {
	if s.Cfg == nil {
		return true
	}
	host := strings.ToLower(strings.TrimSpace(s.Cfg.Site.Domain))
	if host == "" || strings.HasPrefix(host, "localhost") || strings.HasPrefix(host, "127.0.0.1") {
		return false
	}
	return !strings.HasPrefix(host, "http://")
}

// userIDOf 取 Tokens 中的用户 UUID（仅用于日志）。
func userIDOf(t auth.Tokens) string {
	if t.User == nil {
		return ""
	}
	return t.User.UUID
}
