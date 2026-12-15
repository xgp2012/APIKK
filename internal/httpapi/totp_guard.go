package httpapi

// 管理员强制两步验证（可选）。
//
// 背景（plan 14.2 / ADR-009）：管理面能改价、退款、发卡、改配额，是最高权限入口。
// 生产建议开启 auth.require_2fa_admin，使「拿到管理员会话」不足以完成任何管理操作，
// 必须再持有 TOTP 设备。
//
// 规则：
//   - 仅在配置 true 时生效；默认 false，避免全新安装被锁在门外（create-admin 还来不及绑定）。
//   - 只拦管理组路由；/user/totp/* 与 /auth/* 不在该组内，因此管理员始终能先完成绑定。
//   - 状态查询失败（store 故障）按「未绑定」处理并拒绝，属 fail-closed。

import (
	"context"
	"net/http"

	"github.com/gatehub/gatehub/internal/model"
)

// totpStatusProvider 是 auth.ServiceImpl 的可选能力（接口已冻结，故用类型断言探测）。
type totpStatusProvider interface {
	TOTPStatus(ctx context.Context, userID uint64) (enabled bool, secret string, err error)
}

// requireAdminTOTP 管理组中间件：开启强制 2FA 时拦下未绑定 TOTP 的管理员。
func (s *Server) requireAdminTOTP(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.Cfg == nil || !s.Cfg.Auth.Require2FAAdmin || s.Auth == nil {
			next.ServeHTTP(w, r)
			return
		}
		p, ok := MustPrincipal(r.Context())
		if !ok || p.User == nil {
			writeError(w, model.Unauthorized("缺少有效会话"))
			return
		}
		prov, ok := s.Auth.(totpStatusProvider)
		if !ok {
			// 未装配 TOTP 能力时不能假定已绑定：直接拒绝更安全，避免「以为强制了其实没强制」。
			writeError(w, model.NewError(http.StatusServiceUnavailable, model.ErrInternal,
				"管理面要求两步验证，但当前鉴权服务不支持 TOTP"))
			return
		}
		enabled, _, err := prov.TOTPStatus(r.Context(), p.User.ID)
		if err != nil {
			writeError(w, model.Forbidden("无法确认两步验证状态，请稍后重试").WithParam("totp"))
			return
		}
		if !enabled {
			writeError(w, model.Forbidden("管理操作要求先绑定两步验证（TOTP）：先调用 POST /api/v1/user/totp/setup 与 /enable").WithParam("totp"))
			return
		}
		next.ServeHTTP(w, r)
	})
}
