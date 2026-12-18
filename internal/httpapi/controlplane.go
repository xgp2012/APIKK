package httpapi

// 控制面路由装配（/api/v1/*）。
// 该 handler 由 server.go 的 controlPlaneHandler() 懒加载一次；
// 外层已挂了 recoverer / requestID / 指标 / 访问日志与 60s 超时，这里只挂控制面自有中间件：
//   CORS（仅 /api/*）→ 写操作 Content-Type 约束 → 分组鉴权（公开 / 登录 / 管理）。
//
// 路由与 docs/CONTRACTS.md 第 4 节一一对应；分组仅影响鉴权门槛，不影响路径。

import (
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/gatehub/gatehub/internal/model"
)

// mountControlPlane 组装控制面路由。
func (s *Server) mountControlPlane() http.Handler {
	r := chi.NewRouter()

	// CORS 只作用于控制面（数据面 /v1/* 的 CORS 由 S6 负责，默认仅 GET）。
	r.Use(corsMiddleware(s.Cfg))
	// 写操作强制 application/json（易支付回调例外，中间件内部已豁免）。
	r.Use(requireJSONBody)

	r.Route(controlPlanePrefix, func(r chi.Router) {
		// ---- 探针（公开，运维与前端联通性检查）----
		r.Get("/health", s.handleCPHealth)
		r.Get("/version", s.handleCPVersion)

		// ---- 站点事实（公开只读：营销页每个数字都来自这里，前端不做兜底）----
		r.Get("/site", s.handleSiteSummary)
		// 站点自定义素材（Logo/Favicon/OG）：公开只读，URL 自带内容哈希，可长缓存
		r.Get("/site/assets/{kind}", s.handleSiteAssetGet)
		r.Head("/site/assets/{kind}", s.handleSiteAssetGet)

		// ---- 公开组：注册 / 登录 / 刷新 / 登出 / 支付回调 ----
		r.Post("/auth/register", s.handleRegister)
		r.Post("/auth/login", s.handleLogin)
		r.Post("/auth/refresh", s.handleRefresh)
		r.Post("/auth/logout", s.handleLogout)
		r.Post("/pay/epay/notify", s.handleEpayNotify)

		// ---- 登录组 ----
		r.Group(func(r chi.Router) {
			r.Use(s.sessionAuth)

			// step-up 票据签发（敏感操作前置）
			r.Post("/auth/step-up", s.handleStepUp)

			// 用户
			r.Get("/user/me", s.handleGetMe)
			r.Patch("/user/me", s.handlePatchMe)
			r.Post("/user/password", s.handleChangePassword)
			r.Get("/user/dashboard", s.handleDashboard)
			// 两步验证（TOTP）自助绑定：对象级鉴权即当前登录用户本人。
			r.Post("/user/totp/setup", s.handleTOTPSetup)
			r.Post("/user/totp/enable", s.handleTOTPEnable)
			r.Post("/user/totp/disable", s.handleTOTPDisable)
			r.Get("/user/totp", s.handleTOTPStatus)

			// 令牌
			r.Get("/tokens", s.handleListTokens)
			r.Post("/tokens", s.handleCreateToken)
			r.Patch("/tokens/{id}", s.handlePatchToken)
			r.Delete("/tokens/{id}", s.handleDeleteToken)
			r.Post("/tokens/{id}/rotate", s.handleRotateToken)

			// 计量与目录
			r.Get("/usage/logs", s.handleUsageLogs)
			r.Get("/usage/summary", s.handleUsageSummary)
			// 用量导出（CSV）：流式、最多 10 万行、公式注入防护。
			r.Get("/usage/export", s.handleUsageExport)
			r.Get("/pricing", s.handlePricing)
			r.Get("/models", s.handleModels)

			// 充值订单与卡密
			r.Get("/orders", s.handleListOrders)
			r.Post("/orders", s.handleCreateOrder)
			r.Get("/orders/{no}", s.handleGetOrder)
			r.Post("/orders/{no}/cancel", s.handleCancelOrder)
			r.Post("/redemptions/redeem", s.handleRedeem)

			// 分销
			r.Get("/affiliate/summary", s.handleAffiliateSummary)
			r.Get("/affiliate/commissions", s.handleAffiliateCommissions)
			r.Get("/withdrawals", s.handleListWithdrawals)
			// 提现属资金出账：强制 step-up（plan D-15）。
			r.With(s.requireStepUp).Post("/withdrawals", s.handleCreateWithdrawal)

			// 发票
			r.Get("/invoices", s.handleListInvoices)
			r.Post("/invoices", s.handleCreateInvoice)

			// 通知
			r.Get("/notifications", s.handleListNotifications)
			r.Post("/notifications/read", s.handleReadNotifications)
		})

		// ---- 管理组（角色 >= admin）----
		r.Group(func(r chi.Router) {
			r.Use(s.sessionAuth)
			r.Use(s.requireRole(model.RoleAdmin))
			// 可选强制 2FA：auth.require_admin_totp=true 时，未绑定 TOTP 的管理员
			// 只能先调 /user/totp/*（不在本组）完成绑定，否则管理面一律 403。
			r.Use(s.requireAdminTOTP)

			// 用户
			// 审计日志（只读；支持 action/actor_id 过滤）
			r.Get("/admin/audit-logs", s.handleAdminListAuditLogs)
			// 跨用户用量导出
			r.Get("/admin/usage/export", s.handleAdminUsageExport)

			r.Get("/admin/users", s.handleAdminListUsers)
			r.Get("/admin/users/{id}", s.handleAdminGetUser)
			r.Patch("/admin/users/{id}", s.handleAdminPatchUser)
			// 删号：root 或 step-up（ADR-009 六类敏感操作之一）。
			r.With(s.requireStepUp).Delete("/admin/users/{id}", s.handleAdminDeleteUser)

			// 渠道
			r.Get("/admin/channels", s.handleAdminListChannels)
			r.Post("/admin/channels", s.handleAdminCreateChannel)
			r.Get("/admin/channels/{id}", s.handleAdminGetChannel)
			r.Patch("/admin/channels/{id}", s.handleAdminPatchChannel)
			r.Delete("/admin/channels/{id}", s.handleAdminDeleteChannel)
			r.Post("/admin/channels/{id}/test", s.handleAdminTestChannel)

			// 模型目录
			r.Get("/admin/models", s.handleAdminListModels)
			r.Post("/admin/models", s.handleAdminCreateModel)
			r.Patch("/admin/models/{slug}", s.handleAdminPatchModel)
			r.Delete("/admin/models/{slug}", s.handleAdminDeleteModel)

			// 定价（改价后 Bump 目录缓存）
			r.Get("/admin/pricing", s.handleAdminListPricing)
			r.Post("/admin/pricing", s.handleAdminUpsertPricing)
			r.Patch("/admin/pricing", s.handleAdminUpsertPricing)
			r.Delete("/admin/pricing/{id}", s.handleAdminDeletePricing)

			// 渠道模型显式价（渠道 × 模型 × 分组，命中后不乘倍率）
			r.Get("/admin/channel-prices", s.handleAdminListChannelPrices)
			r.Post("/admin/channel-prices", s.handleAdminUpsertChannelPrice)
			r.Patch("/admin/channel-prices", s.handleAdminUpsertChannelPrice)
			r.Delete("/admin/channel-prices/{id}", s.handleAdminDeleteChannelPrice)
			r.Get("/admin/channels/{id}/prices", s.handleAdminListChannelPricesOfChannel)

			// 订单（补单 / 退款；退款额外 step-up）
			r.Get("/admin/orders", s.handleAdminListOrders)
			r.Post("/admin/orders/{no}/credit", s.handleAdminCreditOrder)
			r.With(s.requireStepUp).Post("/admin/orders/{no}/refund", s.handleAdminRefundOrder)

			// 卡密（batch 的 GET 为批次聚合视图，POST 为批量生成）
			r.Get("/admin/redemptions", s.handleAdminListRedemptions)
			r.Get("/admin/redemptions/batch", s.handleAdminListRedemptionBatches)
			r.Post("/admin/redemptions/batch", s.handleAdminBatchRedemptions)
			r.Post("/admin/redemptions/{id}/disable", s.handleAdminDisableRedemption)

			// 提现审批
			r.Get("/admin/withdrawals", s.handleAdminListWithdrawals)
			r.Post("/admin/withdrawals/{id}/approve", s.handleAdminReviewWithdrawal(true))
			r.Post("/admin/withdrawals/{id}/reject", s.handleAdminReviewWithdrawal(false))

			// 发票
			r.Get("/admin/invoices", s.handleAdminListInvoices)
			r.Post("/admin/invoices/{id}/issue", s.handleAdminIssueInvoice)

			// 日志 / 统计 / 设置（改设置额外 root 或 step-up）
			r.Get("/admin/logs", s.handleAdminLogs)
			r.Get("/admin/stats", s.handleAdminStats)
			r.Get("/admin/settings", s.handleAdminGetSettings)
			r.With(s.requireStepUp).Patch("/admin/settings", s.handleAdminPatchSettings)
			// 站点自定义素材：上传/删除（body 是原始图片字节，非 JSON；见 middleware 豁免）
			r.Get("/admin/site/assets", s.handleAdminListSiteAssets)
			r.Post("/admin/site/assets/{kind}", s.handleAdminUploadSiteAsset)
			r.Delete("/admin/site/assets/{kind}", s.handleAdminDeleteSiteAsset)
		})
	})

	r.NotFound(func(w http.ResponseWriter, req *http.Request) {
		writeError(w, model.NotFound("控制面路由不存在: "+req.Method+" "+req.URL.Path))
	})
	r.MethodNotAllowed(func(w http.ResponseWriter, req *http.Request) {
		writeError(w, model.NewError(http.StatusMethodNotAllowed, model.ErrInvalidRequest,
			"方法不允许: "+req.Method+" "+req.URL.Path))
	})
	return r
}

// handleCPHealth GET /api/v1/health（控制面探针，不依赖鉴权）。
func (s *Server) handleCPHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"status":      "ok",
		"service":     "control-plane",
		"instance_id": s.instanceID(),
		"time":        time.Now().UTC(),
	})
}

// handleCPVersion GET /api/v1/version
func (s *Server) handleCPVersion(w http.ResponseWriter, r *http.Request) {
	body := map[string]any{
		"control_plane": "v1",
		"instance_id":   s.instanceID(),
	}
	if s.Cfg != nil {
		body["config_version"] = s.Cfg.Runtime.ConfigVersion
		body["runtime_mode"] = s.Cfg.Runtime.Mode
		body["cors_allow_origins"] = s.Cfg.Server.CORSAllowOrigins
	}
	body["config_hash"] = s.ConfigHash
	writeJSON(w, http.StatusOK, body)
}
