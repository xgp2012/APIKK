package httpapi

// 用户自服务端点：GET/PATCH /user/me、POST /user/password、GET /user/dashboard。
// 所有查询都强制以 principal.User.ID 为条件（对象级鉴权，plan 14.4 越权防护）。

import (
	"net/http"
	"net/mail"
	"strings"
	"time"

	"github.com/gatehub/gatehub/internal/model"
)

// patchMeRequest 仅允许修改 username / email（严格字段）。
// 邮箱变更在 v1 直接生效并写审计；邮箱验证流程（15 分钟一次性链接）由 auth 服务后续接入，
// 因此这里额外记一条 audit，便于风控追溯异常改绑。
type patchMeRequest struct {
	Username *string `json:"username"`
	Email    *string `json:"email"`
}

// passwordRequest 修改密码入参。
type passwordRequest struct {
	OldPassword string `json:"old_password"`
	NewPassword string `json:"new_password"`
}

// handleGetMe GET /api/v1/user/me
func (s *Server) handleGetMe(w http.ResponseWriter, r *http.Request) {
	if !s.storeReady(w) {
		return
	}
	p, ok := MustPrincipal(r.Context())
	if !ok || p.User == nil {
		writeError(w, model.Unauthorized("缺少有效会话"))
		return
	}
	// 从库中取最新值（额度/角色/状态可能已被后台改动），而不是回显令牌里的快照。
	user, err := s.Store.Users().GetByID(r.Context(), p.User.ID)
	if err != nil {
		if isNotFound(err) {
			writeError(w, model.NotFound("用户不存在"))
			return
		}
		writeError(w, model.Internal(err))
		return
	}
	group := p.Group
	if s.Auth != nil {
		if g, gerr := s.Auth.LoadUserGroup(r.Context(), user.Group); gerr == nil {
			group = g
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"user":  user,
		"group": group,
		"net": map[string]any{
			"micro_per_yuan": s.microPerYuan(),
			"currency":       s.currency(),
		},
	})
}

// handlePatchMe PATCH /api/v1/user/me
func (s *Server) handlePatchMe(w http.ResponseWriter, r *http.Request) {
	if !s.storeReady(w) {
		return
	}
	p, ok := MustPrincipal(r.Context())
	if !ok || p.User == nil {
		writeError(w, model.Unauthorized("缺少有效会话"))
		return
	}
	var req patchMeRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, err)
		return
	}
	if req.Username == nil && req.Email == nil {
		writeError(w, model.BadRequest("没有需要修改的字段（仅支持 username / email）"))
		return
	}

	user, err := s.Store.Users().GetByID(r.Context(), p.User.ID)
	if err != nil {
		writeError(w, model.Internal(err))
		return
	}

	detail := map[string]any{}
	if req.Username != nil {
		name := strings.TrimSpace(*req.Username)
		if name == "" {
			writeError(w, model.BadRequest("用户名不能为空").WithParam("username"))
			return
		}
		if name != user.Username {
			if err := validateUsernameShape(name); err != nil {
				writeError(w, err)
				return
			}
			if other, gerr := s.Store.Users().GetByUsername(r.Context(), name); gerr == nil && other != nil && other.ID != user.ID {
				writeError(w, model.Conflict("用户名已被占用"))
				return
			} else if gerr != nil && !isNotFound(gerr) {
				writeError(w, model.Internal(gerr))
				return
			}
			detail["username_from"] = user.Username
			detail["username_to"] = name
			user.Username = name
		}
	}
	if req.Email != nil {
		email := strings.ToLower(strings.TrimSpace(*req.Email))
		if email == "" {
			// 允许清空邮箱（未绑定状态）。
			user.Email = nil
			detail["email_cleared"] = true
		} else {
			if err := validateEmailShape(email); err != nil {
				writeError(w, err)
				return
			}
			if other, gerr := s.Store.Users().GetByEmail(r.Context(), email); gerr == nil && other != nil && other.ID != user.ID {
				writeError(w, model.Conflict("邮箱已被注册"))
				return
			} else if gerr != nil && !isNotFound(gerr) {
				writeError(w, model.Internal(gerr))
				return
			}
			detail["email_to"] = maskEmail(email)
			user.Email = &email
		}
	}
	if len(detail) == 0 {
		writeJSON(w, http.StatusOK, user) // 无实际变更，直接返回当前态（幂等）
		return
	}
	// 改邮箱/用户名属于账号安全相关动作：审计失败即拒绝（fail-closed）。
	if !s.mustAudit(w, r, "user.profile_update", "user:"+user.UUID, detail) {
		return
	}
	if err := s.Store.Users().Update(r.Context(), user); err != nil {
		writeError(w, model.Internal(err))
		return
	}
	writeJSON(w, http.StatusOK, user)
}

// handleChangePassword POST /api/v1/user/password
func (s *Server) handleChangePassword(w http.ResponseWriter, r *http.Request) {
	if !s.authReady(w) || !s.storeReady(w) {
		return
	}
	p, ok := MustPrincipal(r.Context())
	if !ok || p.User == nil {
		writeError(w, model.Unauthorized("缺少有效会话"))
		return
	}
	var req passwordRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, err)
		return
	}
	if req.OldPassword == "" || req.NewPassword == "" {
		writeError(w, model.BadRequest("旧密码与新密码不能为空"))
		return
	}
	// 改密前先落审计：ADR-009 要求「改密」属敏感操作。
	// 审计失败即拒绝（此时尚未改密，用户可重试），保证任何密码变更都有留痕。
	if !s.mustAudit(w, r, "user.password_change", "user:"+p.User.UUID, map[string]any{
		"client_ip": ClientIP(r),
	}) {
		return
	}
	if err := s.Auth.ChangePassword(r.Context(), p.User.ID, req.OldPassword, req.NewPassword); err != nil {
		writeError(w, err)
		return
	}
	// 改密成功：刷新令牌已由 auth 服务全量吊销，这里再把当前 access token 的 jti
	// 写入黑名单，使本会话立即失效（失败仅 Warn，不改变「改密已生效」的事实）。
	s.revokeCurrentSession(r.Context(), r)
	w.WriteHeader(http.StatusNoContent)
}

// handleDashboard GET /api/v1/user/dashboard
// 拼装：今日用量汇总 + 账户余额 + 最近 5 条订单 + 最近 7 天按小时趋势。
func (s *Server) handleDashboard(w http.ResponseWriter, r *http.Request) {
	if !s.storeReady(w) {
		return
	}
	p, ok := MustPrincipal(r.Context())
	if !ok || p.User == nil {
		writeError(w, model.Unauthorized("缺少有效会话"))
		return
	}
	ctx := r.Context()

	user, err := s.Store.Users().GetByID(ctx, p.User.ID)
	if err != nil {
		writeError(w, model.Internal(err))
		return
	}

	// 今日：按本地时区自然日（运营视角），精确到日界。
	now := time.Now()
	dayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location()).UTC()
	todayQuery := model.UsageQuery{UserID: &p.User.ID, From: &dayStart}
	today, err := s.Store.Usage().Summary(ctx, todayQuery)
	if err != nil {
		writeError(w, model.Internal(err))
		return
	}

	// 最近 7 天趋势（usage_hourly 聚合表，缺失数据则为空切片）。
	weekFrom := dayStart.AddDate(0, 0, -6)
	hourly, herr := s.Store.Usage().HourlyRange(ctx, p.User.ID, weekFrom, now.UTC())
	if herr != nil {
		hourly = nil // 趋势不是关键路径，失败不影响仪表盘
	}

	orders, totalOrders, oerr := s.Store.Orders().List(ctx, &p.User.ID, "", 5, 0)
	if oerr != nil {
		writeError(w, model.Internal(oerr))
		return
	}

	group := p.Group
	if s.Auth != nil {
		if g, gerr := s.Auth.LoadUserGroup(ctx, user.Group); gerr == nil {
			group = g
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"user":            user,
		"group":           group,
		"balance_micro":   user.QuotaAvailable,
		"consumed_micro":  user.QuotaConsumed,
		"balance_yuan":    microToYuan(user.QuotaAvailable),
		"today":           today,
		"today_from":      dayStart,
		"hourly":          hourly,
		"recent_orders":   orders,
		"orders_total":    totalOrders,
		"micro_per_yuan":  s.microPerYuan(),
		"server_time_utc": now.UTC(),
	})
}

// currency 返回计费货币（默认 CNY）。
func (s *Server) currency() string {
	if s.Cfg != nil && strings.TrimSpace(s.Cfg.Billing.Currency) != "" {
		return strings.ToUpper(strings.TrimSpace(s.Cfg.Billing.Currency))
	}
	return "CNY"
}

// validateUsernameShape 用户名规则与 auth 服务保持一致：3–64 字符，字母数字开头，
// 允许字母数字下划线连字符（这里不引入正则包以外的依赖，逐字符判断即可）。
func validateUsernameShape(name string) error {
	if len(name) < 3 || len(name) > 64 {
		return model.BadRequest("用户名长度需为 3–64 个字符").WithParam("username")
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		ok := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-'
		if !ok {
			return model.BadRequest("用户名只能包含字母、数字、下划线与连字符").WithParam("username")
		}
	}
	first := name[0]
	if !(first >= 'a' && first <= 'z' || first >= 'A' && first <= 'Z' || first >= '0' && first <= '9') {
		return model.BadRequest("用户名必须以字母或数字开头").WithParam("username")
	}
	return nil
}

// validateEmailShape 邮箱格式校验（RFC 5322 简化解析，长度 ≤ 191 匹配 DDL）。
func validateEmailShape(email string) error {
	if len(email) > 191 {
		return model.BadRequest("邮箱过长").WithParam("email")
	}
	addr, err := mail.ParseAddress(email)
	if err != nil || addr.Address != email || !strings.Contains(email, "@") {
		return model.BadRequest("邮箱格式非法").WithParam("email")
	}
	return nil
}

// maskEmail 邮箱掩码（审计明细里不落完整邮箱，plan 14.3）。
func maskEmail(email string) string {
	at := strings.IndexByte(email, '@')
	if at <= 1 {
		return "***"
	}
	return email[:1] + "***" + email[at:]
}
