package httpapi

// 本文件提供控制面（/api/v1/*）专用中间件：
//  1. corsMiddleware —— 仅对 /api/* 生效：读请求按白名单回显，写请求 Origin 必须匹配；
//  2. sessionAuth —— 会话鉴权（Authorization: Bearer 访问令牌 → auth.ParseSession → Principal）；
//  3. requireRole / requireStepUp —— RBAC 与敏感操作二次验证（X-Step-Up-Ticket）；
//  4. requireJSONBody —— 写操作强制 application/json（易支付回调除外，它要求 form-urlencoded）；
//  5. loginGuard —— 登录/注册的 IP 与账户双维度限速（与 auth.Service 内部失败计数叠加）。

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/gatehub/gatehub/internal/auth"
	"github.com/gatehub/gatehub/internal/config"
	"github.com/gatehub/gatehub/internal/model"
	"github.com/gatehub/gatehub/internal/observability"
)

// 会话刷新令牌 Cookie 名（HttpOnly；plan 14.2）。
const sessionRefreshCookie = "gh_rt"

// 控制面路径前缀（内层 router 收到的是完整路径，外层 server.go 用 Handle 通配转发）。
const controlPlanePrefix = "/api/v1"

// epayNotifyPath 易支付回调路径：全站唯一的非 JSON 写入口（form-urlencoded）。
const epayNotifyPath = "/api/v1/pay/epay/notify"

// sessionToken 只从 Authorization: Bearer 读取访问令牌。
// 注意：不能复用 bearerToken()——它为了数据面兼容还会读 ?key= 与 x-api-key，
// 控制面接受 query 令牌会把会话写进访问日志/Referer，属于凭据泄露面。
func sessionToken(r *http.Request) string {
	h := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(h) > 7 && strings.EqualFold(h[:7], "bearer ") {
		return strings.TrimSpace(h[7:])
	}
	return ""
}

// sessionAuth 会话鉴权中间件。
// 失败语义：无令牌/令牌非法/过期 401（由 auth.ParseSession 给出具体错误码），服务未装配 503。
func (s *Server) sessionAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.Auth == nil {
			writeError(w, model.NewError(http.StatusServiceUnavailable, model.ErrServiceUnavailable, "鉴权服务未装配"))
			return
		}
		token := sessionToken(r)
		if token == "" {
			writeError(w, model.Unauthorized("缺少访问令牌（Authorization: Bearer <access_token>）"))
			return
		}
		p, err := s.Auth.ParseSession(r.Context(), token)
		if err != nil {
			writeError(w, err)
			return
		}
		if p == nil || p.User == nil {
			writeError(w, model.Unauthorized("会话无效"))
			return
		}
		// 双写上下文：httpapi 侧供 handler 取 Principal；auth 侧供 VerifyStepUp 核对票据归属。
		ctx := contextWithPrincipal(r.Context(), p)
		ctx = auth.WithPrincipal(ctx, p)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// requireRole 角色门槛（RBAC）。principal 缺失 401，角色不足 403。
func (s *Server) requireRole(role model.Role) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p, ok := MustPrincipal(r.Context())
			if !ok || p.User == nil {
				writeError(w, model.Unauthorized("缺少有效会话"))
				return
			}
			if !p.User.Role.AtLeast(role) {
				// 不暴露目标资源的存在性与所需角色细节，只给统一 403。
				writeError(w, model.Forbidden("权限不足"))
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// requireStepUp 敏感操作二次验证（plan 14.2 / D-15、ADR-009）。
// 放行条件：root 角色直接放行（仍会由 handler 写审计）；其它角色必须携带有效 X-Step-Up-Ticket。
// 票据 5 分钟内有效，且与当前用户绑定（auth.VerifyStepUp 用 ctx 中的 Principal 核对归属）。
func (s *Server) requireStepUp(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, ok := MustPrincipal(r.Context())
		if !ok || p.User == nil {
			writeError(w, model.Unauthorized("缺少有效会话"))
			return
		}
		if p.User.Role == model.RoleRoot {
			p.StepUp = true
			next.ServeHTTP(w, r)
			return
		}
		ticket := strings.TrimSpace(r.Header.Get("X-Step-Up-Ticket"))
		if ticket == "" {
			writeError(w, model.Forbidden(
				"敏感操作需要二次验证：请调用 POST /api/v1/auth/step-up 获取票据，并在 X-Step-Up-Ticket 头中携带"))
			return
		}
		if s.Auth == nil {
			writeError(w, model.NewError(http.StatusServiceUnavailable, model.ErrServiceUnavailable, "鉴权服务未装配"))
			return
		}
		if err := s.Auth.VerifyStepUp(r.Context(), ticket); err != nil {
			writeError(w, err)
			return
		}
		p.StepUp = true
		next.ServeHTTP(w, r)
	})
}

// isWriteMethod 判断是否为写操作。
func isWriteMethod(method string) bool {
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	}
	return false
}

// isJSONContentType 判断 Content-Type 是否为 JSON（允许 charset 参数）。
func isJSONContentType(ct string) bool {
	ct = strings.ToLower(strings.TrimSpace(ct))
	if i := strings.IndexByte(ct, ';'); i >= 0 {
		ct = strings.TrimSpace(ct[:i])
	}
	return ct == "application/json" || strings.HasSuffix(ct, "+json")
}

// siteAssetUploadPrefix 站点素材上传路径：以原始图片字节为 body（image/png 等），
// 是全站除易支付回调之外唯一的「非 JSON 写入口」。鉴权与 CORS 仍然照常生效。
const siteAssetUploadPrefix = "/api/v1/admin/site/assets/"

// requireJSONBody 写操作强制 JSON 请求体（易支付回调、站点素材上传除外）。
// 无请求体的 POST/PUT/PATCH（如 /tokens/{id}/rotate）放行：它们没有可解析的 body，
// 跨站伪造由 CORS/Origin 校验与 Bearer 鉴权拦截（浏览器表单无法发出「无 body 的跨站 POST」）。
// DELETE 不强制：chi 的 DELETE 路由通常无请求体（若有请求体，decodeJSON 仍按 JSON 解析）。
func requireJSONBody(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPost, http.MethodPut, http.MethodPatch:
			if strings.EqualFold(r.URL.Path, epayNotifyPath) {
				break // 易支付回调是 form-urlencoded 纯文本协议
			}
			if strings.HasPrefix(r.URL.Path, siteAssetUploadPrefix) {
				break // 站点素材上传的 body 就是图片字节
			}
			if r.ContentLength == 0 && strings.TrimSpace(r.Header.Get("Content-Type")) == "" {
				break // 无 body 的写操作
			}
			if !isJSONContentType(r.Header.Get("Content-Type")) {
				writeError(w, model.NewError(http.StatusUnsupportedMediaType, model.ErrInvalidRequest,
					"写操作要求 Content-Type: application/json"))
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// corsPolicy 控制面 CORS 策略。
type corsPolicy struct {
	allowAll bool
	origins  []string
}

// newCORSPolicy 由配置构造策略。cfg.Server.CORSAllowOrigins 支持：
//   - "*"：全部放行（本地开发默认值，生产必须收敛为白名单）；
//   - 精确 origin：https://console.example.com；
//   - 通配子域：https://*.example.com
func newCORSPolicy(cfg *config.Config) corsPolicy {
	p := corsPolicy{}
	if cfg == nil {
		return p
	}
	for _, o := range cfg.Server.CORSAllowOrigins {
		o = strings.TrimSpace(strings.ToLower(o))
		if o == "" {
			continue
		}
		if o == "*" {
			p.allowAll = true
			continue
		}
		p.origins = append(p.origins, strings.TrimRight(o, "/"))
	}
	return p
}

// allowed 判断 origin 是否允许。
func (p corsPolicy) allowed(origin string) bool {
	origin = strings.ToLower(strings.TrimRight(strings.TrimSpace(origin), "/"))
	if origin == "" {
		return false
	}
	if p.allowAll {
		return true
	}
	for _, want := range p.origins {
		if want == origin {
			return true
		}
		if strings.HasPrefix(want, "https://*.") || strings.HasPrefix(want, "http://*.") {
			// 通配子域：只匹配「协议 + 单段或多段子域 + 同后缀」，不做后缀字符串包含判断。
			idx := strings.Index(want, "*.")
			if idx < 0 {
				continue
			}
			prefix, suffix := want[:idx], want[idx+1:] // suffix 形如 ".example.com"
			if strings.HasPrefix(origin, prefix) && strings.HasSuffix(origin, suffix) &&
				len(origin) > len(prefix)+len(suffix) {
				return true
			}
		}
	}
	return false
}

// corsMiddleware 控制面 CORS 中间件（只在 /api/v1 挂载）。
// 语义：
//   - 读请求：Origin 匹配则回显允许头；不匹配则不设置头（浏览器侧自然阻断），不报错；
//   - 写请求：Origin 不匹配直接 403（防止跨站写入，配合 SameSite=Lax cookie 构成双保险）；
//   - OPTIONS 预检：204 + Access-Control-Max-Age（10 分钟），不进入业务路由。
func corsMiddleware(cfg *config.Config) func(http.Handler) http.Handler {
	policy := newCORSPolicy(cfg)
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			origin := strings.TrimSpace(r.Header.Get("Origin"))
			preflight := r.Method == http.MethodOptions

			if origin != "" {
				if !policy.allowed(origin) {
					if preflight || isWriteMethod(r.Method) {
						writeError(w, model.Forbidden("Origin 不在允许列表中"))
						return
					}
					// 读请求：不回显 CORS 头，继续走业务（同源/非浏览器调用不受影响）。
					next.ServeHTTP(w, r)
					return
				}
				w.Header().Set("Access-Control-Allow-Origin", origin)
				w.Header().Add("Vary", "Origin")
				w.Header().Set("Access-Control-Allow-Credentials", "true")
			}

			if preflight {
				// 预检不需要 Cookie 与业务鉴权，直接 204；Max-Age 降低预检频率。
				w.Header().Set("Access-Control-Allow-Methods", "GET,POST,PATCH,PUT,DELETE,OPTIONS")
				w.Header().Set("Access-Control-Allow-Headers",
					"Authorization,Content-Type,X-Request-Id,X-Step-Up-Ticket,Idempotency-Key")
				w.Header().Set("Access-Control-Expose-Headers", "X-Request-Id,X-GateHub-Error-Code")
				w.Header().Set("Access-Control-Max-Age", "600")
				w.WriteHeader(http.StatusNoContent)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// 登录/注册限速参数（handler 层兜底；auth.Service 内部另有失败计数）。
const (
	loginIPLimit    = 20
	loginAcctLimit  = 5
	loginWindow     = 15 * time.Minute
	registerIPLimit = 5
	registerWindow  = 24 * time.Hour
)

// allowRate 统一调用 Limiter，Limiter 未装配或返回错误时按「放行 + 记账」处理（fail-open），
// 因为限流器故障不应导致全站登录不可用；真正的凭据校验仍由 auth.Service 完成。
func (s *Server) allowRate(ctx context.Context, key string, limit int, window time.Duration) bool {
	if s.Limiter == nil {
		return true
	}
	d, err := s.Limiter.Allow(ctx, key, limit, window)
	if err != nil {
		if s.Log != nil {
			s.Log.Warn("限流器异常，按放行处理", "key", key, "err", err.Error())
		}
		observability.Degraded.WithLabelValues("ratelimit").Set(1)
		return true
	}
	return d.Allowed
}

// loginGuard 登录限速：IP 20 次/15min + 账户 5 次/15min（plan 14.2）。
// 账户键统一小写去空格，避免大小写变体绕过。
func (s *Server) loginGuard(ctx context.Context, account, clientIP string) error {
	if ip := strings.TrimSpace(clientIP); ip != "" {
		if !s.allowRate(ctx, "login:ip:"+ip, loginIPLimit, loginWindow) {
			observability.RateLimited.WithLabelValues("login_ip").Inc()
			return model.TooManyRequests(model.ErrRateLimited, "该 IP 登录尝试过于频繁，请稍后再试")
		}
	}
	acct := strings.ToLower(strings.TrimSpace(account))
	if acct != "" {
		if !s.allowRate(ctx, "login:acct:"+acct, loginAcctLimit, loginWindow) {
			observability.RateLimited.WithLabelValues("login_account").Inc()
			return model.TooManyRequests(model.ErrRateLimited, "登录尝试过于频繁，请 15 分钟后再试")
		}
	}
	return nil
}

// registerGuard 注册限速：同 IP 24h ≤ 5（plan D-04 / 14.6）。
func (s *Server) registerGuard(ctx context.Context, clientIP string) error {
	ip := strings.TrimSpace(clientIP)
	if ip == "" {
		return nil
	}
	if !s.allowRate(ctx, "register:ip:"+ip, registerIPLimit, registerWindow) {
		observability.RateLimited.WithLabelValues("register_ip").Inc()
		return model.TooManyRequests(model.ErrRateLimited, "该 IP 注册次数过多，请明日再试")
	}
	return nil
}
