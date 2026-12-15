package httpapi

// 本文件实现公开认证端点：注册、登录、刷新、登出，以及 step-up 票据签发。
// 语义（plan 8.2 / 14.2 / CONTRACTS 第 4 节）：
//   - 注册/登录均做限速（IP + 账户），失败一律不区分「用户不存在/密码错」；
//   - 访问令牌走响应体（Authorization: Bearer），刷新令牌同时下发 HttpOnly Cookie 便于控制台续期；
//   - 刷新令牌使用即轮换，重放检测由 auth.Service 负责（这里只透传错误）。

import (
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
	w.WriteHeader(http.StatusNoContent)
}

// handleStepUp POST /api/v1/auth/step-up（登录态）
// 返回一次性票据（默认 5 分钟），敏感操作在 X-Step-Up-Ticket 头中携带。
// v1 未接入 TOTP：auth.Service 对 6 位数字码返回 501，对空码走「仅校验当前会话」的骨架路径。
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
