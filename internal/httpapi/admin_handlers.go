package httpapi

// 管理端（/api/v1/admin/*）：用户、渠道、模型/定价、订单、卡密、提现、发票、日志、统计、设置。
//
// 安全约束（plan 14.7 / ADR-004）：
//   - 路由已由 sessionAuth + requireRole(admin) 保护；
//   - 改设置 / 删用户 / 退款额外要求 root 或 step-up（中间件）；
//   - 所有敏感写操作「审计先行」，审计写失败即拒绝（mustAudit 返回 false 必须立即 return）；
//   - 渠道密钥只在服务端解密使用，响应中永远不回显明文（只给 sk-****abcd 形态）。

import (
	"context"
	"errors"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/gatehub/gatehub/internal/catalog"
	"github.com/gatehub/gatehub/internal/model"
	"github.com/gatehub/gatehub/internal/security"
	"github.com/gatehub/gatehub/internal/store"
	"github.com/gatehub/gatehub/internal/upstream"
)

// ---------------------------------------------------------------- 用户

// adminUserPatch 管理端修改用户入参。
type adminUserPatch struct {
	Status         *int8       `json:"status"`
	Group          *string     `json:"group"`
	Role           *string     `json:"role"`
	QuotaDeltaYuan *yuanAmount `json:"quota_delta_yuan"` // 正数加额度，负数扣额度（单位：元）
	QuotaDelta     *yuanAmount `json:"quota_delta"`      // 兼容字段，单位：元
	Remark         string      `json:"remark"`
}

// handleAdminListUsers GET /api/v1/admin/users
func (s *Server) handleAdminListUsers(w http.ResponseWriter, r *http.Request) {
	if !s.storeReady(w) {
		return
	}
	page, err := parsePage(r)
	if err != nil {
		writeError(w, err)
		return
	}
	q := modelUserQuery(r, page)
	list, total, err := s.Store.Users().List(r.Context(), q)
	if err != nil {
		writeError(w, model.Internal(err))
		return
	}
	writeList(w, list, total)
}

// modelUserQuery 组装用户列表筛选。
func modelUserQuery(r *http.Request, page pageParams) store.UserQuery {
	q := store.UserQuery{
		Keyword: queryString(r, "keyword"),
		Role:    strings.ToLower(queryString(r, "role")),
		Group:   strings.ToLower(queryString(r, "group")),
		Limit:   page.Limit,
		Offset:  page.Offset,
	}
	if raw := queryString(r, "status"); raw != "" {
		if v, err := parseUintSafe(raw); err == nil {
			st := int8(v)
			q.Status = &st
		}
	}
	return q
}

// handleAdminGetUser GET /api/v1/admin/users/{id}（id 为用户 UUID）
func (s *Server) handleAdminGetUser(w http.ResponseWriter, r *http.Request) {
	if !s.storeReady(w) {
		return
	}
	user, err := s.Store.Users().GetByUUID(r.Context(), strings.TrimSpace(urlParam(r, "id")))
	if err != nil {
		if isNotFound(err) {
			writeError(w, model.NotFound("用户不存在"))
			return
		}
		writeError(w, model.Internal(err))
		return
	}
	tokens, _ := s.Store.Tokens().ListByUser(r.Context(), user.ID)
	orders, orderTotal, _ := s.Store.Orders().List(r.Context(), &user.ID, "", 10, 0)
	writeJSON(w, http.StatusOK, map[string]any{
		"user":          user,
		"tokens":        tokens,
		"recent_orders": orders,
		"orders_total":  orderTotal,
	})
}

// handleAdminPatchUser PATCH /api/v1/admin/users/{id}
func (s *Server) handleAdminPatchUser(w http.ResponseWriter, r *http.Request) {
	if !s.storeReady(w) {
		return
	}
	actor, ok := MustPrincipal(r.Context())
	if !ok || actor.User == nil {
		writeError(w, model.Unauthorized("缺少有效会话"))
		return
	}
	user, err := s.Store.Users().GetByUUID(r.Context(), strings.TrimSpace(urlParam(r, "id")))
	if err != nil {
		if isNotFound(err) {
			writeError(w, model.NotFound("用户不存在"))
			return
		}
		writeError(w, model.Internal(err))
		return
	}
	var req adminUserPatch
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, err)
		return
	}
	if req.Status == nil && req.Group == nil && req.Role == nil && req.QuotaDeltaYuan == nil && req.QuotaDelta == nil {
		writeError(w, model.BadRequest("没有需要修改的字段"))
		return
	}

	detail := map[string]any{"user": user.UUID}
	var quotaDelta int64

	if req.Status != nil {
		switch *req.Status {
		case model.UserStatusActive, model.UserStatusBanned, model.UserStatusOverdue:
			detail["status_from"] = user.Status
			detail["status_to"] = *req.Status
			user.Status = *req.Status
		default:
			writeError(w, model.BadRequest("status 取值非法，需为 1|2|3").WithParam("status"))
			return
		}
	}
	if req.Group != nil {
		g := strings.TrimSpace(*req.Group)
		if g == "" {
			writeError(w, model.BadRequest("group 不能为空").WithParam("group"))
			return
		}
		detail["group_from"] = user.Group
		detail["group_to"] = g
		user.Group = g
	}
	if req.Role != nil {
		role := model.Role(strings.ToLower(strings.TrimSpace(*req.Role)))
		if !role.Valid() {
			writeError(w, model.BadRequest("role 仅支持 user|admin|root").WithParam("role"))
			return
		}
		// 提权/降权仅 root 可做（admin 不得自我提权，plan 10 节权限模型）。
		if actor.User.Role != model.RoleRoot {
			writeError(w, model.Forbidden("仅 root 可变更用户角色"))
			return
		}
		if user.UUID == actor.User.UUID && role != model.RoleRoot {
			writeError(w, model.BadRequest("不能降级自己的 root 角色"))
			return
		}
		detail["role_from"] = user.Role
		detail["role_to"] = role
		user.Role = role
	}
	if req.QuotaDeltaYuan != nil || req.QuotaDelta != nil {
		raw := ""
		if req.QuotaDeltaYuan != nil {
			raw = string(*req.QuotaDeltaYuan)
		} else {
			raw = string(*req.QuotaDelta)
		}
		// 支持负数（扣减）：parseYuanMicro 拒绝负数，这里单独处理符号。
		neg := strings.HasPrefix(strings.TrimSpace(raw), "-")
		abs := strings.TrimPrefix(strings.TrimSpace(raw), "-")
		delta, err := parseYuanMicro(abs, s.microPerYuan())
		if err != nil {
			writeError(w, model.BadRequest("额度变更金额非法: "+err.Error()).WithParam("quota_delta_yuan"))
			return
		}
		if neg {
			delta = -delta
		}
		if delta == 0 {
			writeError(w, model.BadRequest("额度变更不能为 0").WithParam("quota_delta_yuan"))
			return
		}
		quotaDelta = delta
		detail["quota_delta_micro"] = delta
	}
	if req.Remark != "" {
		detail["remark"] = req.Remark
	}

	// 审计先行（fail-closed）：任何封禁/分组/角色/额度变更都必须可追溯。
	if !s.mustAudit(w, r, "admin.user_update", "user:"+user.UUID, detail) {
		return
	}
	if err := s.Store.Users().Update(r.Context(), user); err != nil {
		writeError(w, model.Internal(err))
		return
	}
	var balance int64
	if quotaDelta != 0 {
		b, err := s.Store.Users().AddQuota(r.Context(), user.ID, quotaDelta)
		if err != nil {
			writeError(w, model.Internal(err))
			return
		}
		balance = b
	} else {
		balance = user.QuotaAvailable
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"user":          user,
		"balance_micro": balance,
	})
}

// handleAdminDeleteUser DELETE /api/v1/admin/users/{id}（中间件已要求 root 或 step-up）
// 语义：匿名化注销（保留订单财务记录、吊销令牌），不是物理删除。
func (s *Server) handleAdminDeleteUser(w http.ResponseWriter, r *http.Request) {
	if !s.storeReady(w) {
		return
	}
	actor, ok := MustPrincipal(r.Context())
	if !ok || actor.User == nil {
		writeError(w, model.Unauthorized("缺少有效会话"))
		return
	}
	user, err := s.Store.Users().GetByUUID(r.Context(), strings.TrimSpace(urlParam(r, "id")))
	if err != nil {
		if isNotFound(err) {
			writeError(w, model.NotFound("用户不存在"))
			return
		}
		writeError(w, model.Internal(err))
		return
	}
	if user.UUID == actor.User.UUID {
		writeError(w, model.BadRequest("不能删除自己的账号"))
		return
	}
	if user.Role == model.RoleRoot && actor.User.Role != model.RoleRoot {
		writeError(w, model.Forbidden("无权删除 root 账号"))
		return
	}
	if !s.mustAudit(w, r, "admin.user_delete", "user:"+user.UUID, map[string]any{
		"username": user.Username,
		"email":    maskEmailPtr(user.Email),
		"reason":   queryString(r, "reason"),
	}) {
		return
	}
	if err := s.Store.Users().SoftDelete(r.Context(), user.ID, time.Now().UTC()); err != nil {
		writeError(w, model.Internal(err))
		return
	}
	// 吊销该用户所有令牌（软删允许失败重试，因此只记日志）。
	if tokens, err := s.Store.Tokens().ListByUser(r.Context(), user.ID); err == nil {
		now := time.Now().UTC()
		for i := range tokens {
			if tokens[i].DeletedAt != nil {
				continue
			}
			_ = s.Store.Tokens().SoftDelete(r.Context(), tokens[i].ID, now)
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---------------------------------------------------------------- 渠道

// channelRequest 渠道创建/修改入参。
type channelRequest struct {
	Name      string   `json:"name"`
	Type      string   `json:"type"`
	BaseURL   string   `json:"base_url"`
	APIKey    string   `json:"api_key"` // 明文仅在写入时出现，落库前 AES-GCM 加密
	Groups    []string `json:"groups"`
	Priority  *int     `json:"priority"`
	Weight    *int     `json:"weight"`
	Status    *int8    `json:"status"`
	MaxConns  *int     `json:"max_conns"`
	TimeoutMS *int     `json:"timeout_ms"`
	ProxyURL  *string  `json:"proxy_url"`
	Models    []string `json:"models"` // 绑定的模型名（写 channel_abilities）
}

// handleAdminListChannels GET /api/v1/admin/channels
func (s *Server) handleAdminListChannels(w http.ResponseWriter, r *http.Request) {
	if !s.storeReady(w) {
		return
	}
	includeDisabled := queryString(r, "include_disabled") != "0"
	list, err := s.Store.Channels().List(r.Context(), includeDisabled)
	if err != nil {
		writeError(w, model.Internal(err))
		return
	}
	writeList(w, list, int64(len(list)))
}

// handleAdminGetChannel GET /api/v1/admin/channels/{id}
func (s *Server) handleAdminGetChannel(w http.ResponseWriter, r *http.Request) {
	if !s.storeReady(w) {
		return
	}
	ch, err := s.loadChannel(r)
	if err != nil {
		writeError(w, err)
		return
	}
	abilities, _ := s.Store.Channels().ListAbilities(r.Context(), ch.ID)
	writeJSON(w, http.StatusOK, map[string]any{
		"channel": ch,
		// 密钥永远不回显明文，只给掩码形态（plan 14.3：root 也看不到明文）。
		"api_key_masked": maskKeyCipher(ch.APIKeyEnc),
		"abilities":      abilities,
	})
}

// handleAdminCreateChannel POST /api/v1/admin/channels
func (s *Server) handleAdminCreateChannel(w http.ResponseWriter, r *http.Request) {
	if !s.storeReady(w) {
		return
	}
	var req channelRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, err)
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		writeError(w, model.BadRequest("渠道名称不能为空").WithParam("name"))
		return
	}
	kind := strings.ToLower(strings.TrimSpace(req.Type))
	if _, ok := upstream.Get(kind); !ok {
		writeError(w, model.BadRequest("不支持的渠道类型: "+kind).WithParam("type"))
		return
	}
	baseURL := strings.TrimSpace(req.BaseURL)
	if err := s.validateUpstreamBaseURL(baseURL); err != nil {
		writeError(w, err)
		return
	}
	key := strings.TrimSpace(req.APIKey)
	if key == "" {
		writeError(w, model.BadRequest("渠道密钥不能为空").WithParam("api_key"))
		return
	}
	cipher, err := s.masterCipher()
	if err != nil {
		writeError(w, err)
		return
	}
	enc, err := cipher.Encrypt([]byte(key))
	if err != nil {
		writeError(w, model.Internal(err))
		return
	}
	ch := &model.Channel{
		Name:       name,
		Type:       kind,
		BaseURL:    baseURL,
		APIKeyEnc:  enc,
		KeyVersion: 1,
		GroupNames: normalizeStringList(req.Groups),
		Priority:   intOr(req.Priority, 0),
		Weight:     intOr(req.Weight, 1),
		Status:     model.ChannelStatusEnabled,
		MaxConns:   intOr(req.MaxConns, 64),
		TimeoutMS:  intOr(req.TimeoutMS, 120000),
		ProxyURL:   req.ProxyURL,
	}
	if req.Status != nil {
		ch.Status = *req.Status
	}
	if !s.mustAudit(w, r, "admin.channel_create", "channel:"+name, map[string]any{
		"type":     kind,
		"base_url": baseURL,
		"groups":   ch.GroupNames,
	}) {
		return
	}
	if err := s.Store.Channels().Create(r.Context(), ch); err != nil {
		writeError(w, model.Internal(err))
		return
	}
	if len(req.Models) > 0 {
		if err := s.Store.Channels().SetAbilities(r.Context(), ch.ID, normalizeStringList(req.Models)); err != nil {
			writeError(w, model.Internal(err))
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"channel":        ch,
		"api_key_masked": maskKeyPlain(key),
	})
}

// handleAdminPatchChannel PATCH /api/v1/admin/channels/{id}
func (s *Server) handleAdminPatchChannel(w http.ResponseWriter, r *http.Request) {
	if !s.storeReady(w) {
		return
	}
	ch, err := s.loadChannel(r)
	if err != nil {
		writeError(w, err)
		return
	}
	var req channelRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, err)
		return
	}
	detail := map[string]any{"channel_id": ch.ID}
	if v := strings.TrimSpace(req.Name); v != "" && v != ch.Name {
		detail["name_to"] = v
		ch.Name = v
	}
	if v := strings.TrimSpace(req.Type); v != "" {
		kind := strings.ToLower(v)
		if _, ok := upstream.Get(kind); !ok {
			writeError(w, model.BadRequest("不支持的渠道类型: "+kind).WithParam("type"))
			return
		}
		ch.Type = kind
		detail["type_to"] = kind
	}
	if v := strings.TrimSpace(req.BaseURL); v != "" {
		if err := s.validateUpstreamBaseURL(v); err != nil {
			writeError(w, err)
			return
		}
		ch.BaseURL = v
		detail["base_url_to"] = v
	}
	if v := strings.TrimSpace(req.APIKey); v != "" {
		cipher, err := s.masterCipher()
		if err != nil {
			writeError(w, err)
			return
		}
		enc, err := cipher.Encrypt([]byte(v))
		if err != nil {
			writeError(w, model.Internal(err))
			return
		}
		ch.APIKeyEnc = enc
		ch.KeyVersion++
		detail["api_key_rotated"] = true
	}
	if req.Groups != nil {
		ch.GroupNames = normalizeStringList(req.Groups)
		detail["groups"] = ch.GroupNames
	}
	if req.Priority != nil {
		ch.Priority = *req.Priority
	}
	if req.Weight != nil {
		if *req.Weight <= 0 {
			writeError(w, model.BadRequest("weight 必须 > 0").WithParam("weight"))
			return
		}
		ch.Weight = *req.Weight
	}
	if req.Status != nil {
		ch.Status = *req.Status
		detail["status_to"] = *req.Status
	}
	if req.MaxConns != nil {
		ch.MaxConns = clampInt(*req.MaxConns, 1, 4096)
	}
	if req.TimeoutMS != nil {
		ch.TimeoutMS = clampInt(*req.TimeoutMS, 1000, 600000)
	}
	if req.ProxyURL != nil {
		ch.ProxyURL = req.ProxyURL
	}
	if !s.mustAudit(w, r, "admin.channel_update", "channel:"+ch.Name, detail) {
		return
	}
	if err := s.Store.Channels().Update(r.Context(), ch); err != nil {
		writeError(w, model.Internal(err))
		return
	}
	if req.Models != nil {
		if err := s.Store.Channels().SetAbilities(r.Context(), ch.ID, normalizeStringList(req.Models)); err != nil {
			writeError(w, model.Internal(err))
			return
		}
	}
	writeJSON(w, http.StatusOK, ch)
}

// handleAdminDeleteChannel DELETE /api/v1/admin/channels/{id}（软删）
func (s *Server) handleAdminDeleteChannel(w http.ResponseWriter, r *http.Request) {
	if !s.storeReady(w) {
		return
	}
	ch, err := s.loadChannel(r)
	if err != nil {
		writeError(w, err)
		return
	}
	if !s.mustAudit(w, r, "admin.channel_delete", "channel:"+ch.Name, map[string]any{
		"channel_id": ch.ID,
		"type":       ch.Type,
	}) {
		return
	}
	if err := s.Store.Channels().SoftDelete(r.Context(), ch.ID, time.Now().UTC()); err != nil {
		writeError(w, model.Internal(err))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleAdminTestChannel POST /api/v1/admin/channels/{id}/test
// 用 upstream.Get(type).Test 做一次连通性探测；密钥仅在此处解密使用，不落日志。
func (s *Server) handleAdminTestChannel(w http.ResponseWriter, r *http.Request) {
	if !s.storeReady(w) {
		return
	}
	ch, err := s.loadChannel(r)
	if err != nil {
		writeError(w, err)
		return
	}
	adapter, ok := upstream.Get(ch.Type)
	if !ok {
		writeError(w, model.BadRequest("不支持的渠道类型: "+ch.Type))
		return
	}
	cipher, err := s.masterCipher()
	if err != nil {
		writeError(w, err)
		return
	}
	plain, err := cipher.Decrypt(ch.APIKeyEnc)
	if err != nil {
		writeError(w, model.NewError(http.StatusInternalServerError, model.ErrInternal,
			"渠道密钥解密失败（master.key 可能已轮换）").WithCause(err))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	start := time.Now()
	testErr := adapter.Test(ctx, ch.BaseURL, string(plain))
	latency := time.Since(start).Milliseconds()
	now := time.Now().UTC()
	ch.LastTestedAt = &now
	var statusMsg string
	if testErr != nil {
		statusMsg = testErr.Error()
		ch.LastError = &statusMsg
		if uerr := s.Store.Channels().SetStatus(ctx, ch.ID, model.ChannelStatusCircuited, statusMsg); uerr != nil && s.Log != nil {
			s.Log.Warn("更新渠道测试状态失败", "channel_id", ch.ID, "err", uerr.Error())
		}
	} else {
		ch.LastError = nil
		if uerr := s.Store.Channels().SetStatus(ctx, ch.ID, ch.Status, ""); uerr != nil && s.Log != nil {
			s.Log.Warn("更新渠道测试状态失败", "channel_id", ch.ID, "err", uerr.Error())
		}
	}
	if uerr := s.Store.Channels().Update(ctx, ch); uerr != nil && s.Log != nil {
		s.Log.Warn("更新渠道测试时间失败", "channel_id", ch.ID, "err", uerr.Error())
	}
	s.auditSoft(ctx, r, "admin.channel_test", "channel:"+ch.Name, map[string]any{
		"ok":         testErr == nil,
		"latency_ms": latency,
	})
	resp := map[string]any{
		"ok":         testErr == nil,
		"latency_ms": latency,
		"tested_at":  now,
	}
	if testErr != nil {
		resp["error"] = testErr.Error()
	}
	writeJSON(w, http.StatusOK, resp)
}

// loadChannel 读取渠道（不存在 404）。id 同时支持自增 ID 与名称。
func (s *Server) loadChannel(r *http.Request) (*model.Channel, error) {
	raw := strings.TrimSpace(urlParam(r, "id"))
	if raw == "" {
		return nil, model.BadRequest("渠道 ID 不能为空")
	}
	id, err := parseUintSafe(raw)
	if err != nil {
		// 允许用名称定位（便于运维），但仅精确匹配。
		list, lerr := s.Store.Channels().List(r.Context(), true)
		if lerr != nil {
			return nil, model.Internal(lerr)
		}
		for i := range list {
			if list[i].Name == raw {
				return &list[i], nil
			}
		}
		return nil, model.NotFound("渠道不存在")
	}
	ch, err := s.Store.Channels().GetByID(r.Context(), id)
	if err != nil {
		if isNotFound(err) {
			return nil, model.NotFound("渠道不存在")
		}
		return nil, model.Internal(err)
	}
	return ch, nil
}

// masterCipher 构造 AES-GCM 信封加密器。
// 主密钥缺失时返回 503 并明确说明原因（ADR-004：fail-closed，绝不生成临时密钥加密渠道密钥，
// 那会导致重启后无法解密）。
func (s *Server) masterCipher() (*security.Cipher, error) {
	if s.Cfg == nil {
		return nil, model.NewError(http.StatusServiceUnavailable, model.ErrServiceUnavailable, "配置未装配")
	}
	file := strings.TrimSpace(s.Cfg.Crypto.MasterKeyFile)
	envVal := ""
	if name := strings.TrimSpace(s.Cfg.Crypto.MasterKeyEnv); name != "" {
		envVal = strings.TrimSpace(os.Getenv(name))
	}
	key, ephemeral, err := security.LoadKeyOrEnv(file, envVal)
	if err != nil {
		return nil, model.NewError(http.StatusServiceUnavailable, model.ErrServiceUnavailable,
			"主密钥不可用: "+err.Error()).WithCause(err)
	}
	if ephemeral {
		return nil, model.NewError(http.StatusServiceUnavailable, model.ErrServiceUnavailable,
			"缺少主密钥（crypto.master_key_file 或 crypto.master_key_env），拒绝渠道密钥操作")
	}
	c, err := security.NewCipher(key)
	if err != nil {
		return nil, model.NewError(http.StatusServiceUnavailable, model.ErrServiceUnavailable,
			"主密钥非法: "+err.Error()).WithCause(err)
	}
	return c, nil
}

// validateUpstreamBaseURL SSRF 防线（plan 14.4）：默认只允许 https，禁止环回/私网/元数据地址。
// 当 server.allow_private_upstream=true（仅本地联调/纯内网部署）时放行环回与私网，但仍禁止
// 云元数据地址（169.254.169.254 / metadata.google.internal），避免被用作凭据窃取跳板。
func (s *Server) validateUpstreamBaseURL(raw string) error {
	if raw == "" {
		return model.BadRequest("base_url 不能为空").WithParam("base_url")
	}
	allowPrivate := s.Cfg != nil && s.Cfg.Server.AllowPrivateUpstream
	lower := strings.ToLower(raw)
	if !strings.HasPrefix(lower, "https://") && !(allowPrivate && strings.HasPrefix(lower, "http://")) {
		return model.BadRequest("base_url 必须以 https:// 开头（本地联调可设 server.allow_private_upstream=true）").WithParam("base_url")
	}
	scheme := "https://"
	if strings.HasPrefix(lower, "http://") {
		scheme = "http://"
	}
	host := lower[len(scheme):]
	if i := strings.IndexAny(host, "/?#"); i >= 0 {
		host = host[:i]
	}
	if h, _, err := splitHostPortSafe(host); err == nil {
		host = h
	}
	// 元数据地址无论如何都拒绝。
	if host == "169.254.169.254" || host == "metadata.google.internal" || host == "100.100.100.200" {
		return model.BadRequest("base_url 不允许指向云元数据地址").WithParam("base_url")
	}
	if allowPrivate {
		return nil
	}
	switch host {
	case "", "localhost", "127.0.0.1", "0.0.0.0", "::1":
		return model.BadRequest("base_url 不允许指向本机/元数据地址").WithParam("base_url")
	}
	if strings.HasPrefix(host, "10.") || strings.HasPrefix(host, "192.168.") ||
		strings.HasPrefix(host, "172.16.") || strings.HasPrefix(host, "172.17.") ||
		strings.HasPrefix(host, "172.18.") || strings.HasPrefix(host, "172.19.") ||
		strings.HasPrefix(host, "172.2") || strings.HasPrefix(host, "172.30.") ||
		strings.HasPrefix(host, "172.31.") || strings.HasPrefix(host, "169.254.") {
		return model.BadRequest("base_url 不允许指向内网地址（如为纯内网部署请设 server.allow_private_upstream=true）").WithParam("base_url")
	}
	return nil
}

// splitHostPortSafe 拆分 host:port（无端口时 err 非 nil，host 仍可读）。
func splitHostPortSafe(s string) (host, port string, err error) {
	i := strings.LastIndexByte(s, ':')
	if i < 0 {
		return s, "", http.ErrNoLocation
	}
	// IPv6 形如 [::1]:443
	if strings.HasPrefix(s, "[") {
		j := strings.IndexByte(s, ']')
		if j > 0 {
			return s[1:j], strings.TrimPrefix(s[j+1:], ":"), nil
		}
	}
	return s[:i], s[i+1:], nil
}

// maskKeyPlain 明文密钥掩码（sk-abc…4f2 形态）。
func maskKeyPlain(key string) string {
	key = strings.TrimSpace(key)
	if len(key) <= 8 {
		return "****"
	}
	return key[:4] + "****" + key[len(key)-4:]
}

// maskKeyCipher 密文掩码（不解密，仅表示已配置）。
func maskKeyCipher(enc []byte) string {
	if len(enc) == 0 {
		return ""
	}
	return "sk-****（已加密，AES-256-GCM）"
}

// maskEmailPtr 可选邮箱掩码。
func maskEmailPtr(p *string) string {
	if p == nil || *p == "" {
		return ""
	}
	return maskEmail(*p)
}

// intOr 指针取默认值。
func intOr(p *int, def int) int {
	if p == nil {
		return def
	}
	return *p
}

// ---------------------------------------------------------------- 模型 / 定价

// modelUpsertRequest 模型目录写入入参。
type modelUpsertRequest struct {
	Slug        string   `json:"slug"`
	DisplayName string   `json:"display_name"`
	Provider    string   `json:"provider"`
	Modality    string   `json:"modality"`
	ContextLen  *int     `json:"context_len"`
	MaxOutput   *int     `json:"max_output"`
	Description *string  `json:"description"`
	Features    []string `json:"features"`
	IsPublic    *bool    `json:"is_public"`
	SEOTitle    *string  `json:"seo_title"`
	SEODesc     *string  `json:"seo_desc"`
	SortOrder   *int     `json:"sort_order"`
}

// handleAdminListModels GET /api/v1/admin/models（含未公开条目）
func (s *Server) handleAdminListModels(w http.ResponseWriter, r *http.Request) {
	if !s.storeReady(w) {
		return
	}
	list, err := s.Store.Models().List(r.Context(), false)
	if err != nil {
		writeError(w, model.Internal(err))
		return
	}
	writeList(w, list, int64(len(list)))
}

// handleAdminCreateModel POST /api/v1/admin/models
func (s *Server) handleAdminCreateModel(w http.ResponseWriter, r *http.Request) {
	if !s.storeReady(w) {
		return
	}
	var req modelUpsertRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, err)
		return
	}
	slug := strings.TrimSpace(req.Slug)
	if slug == "" {
		writeError(w, model.BadRequest("模型 slug 不能为空").WithParam("slug"))
		return
	}
	info := s.modelInfoFromRequest(slug, &req)
	if !s.mustAudit(w, r, "admin.model_create", "model:"+slug, map[string]any{
		"display_name": info.DisplayName,
		"provider":     info.Provider,
		"is_public":    info.IsPublic,
	}) {
		return
	}
	if err := s.Store.Models().Upsert(r.Context(), info); err != nil {
		writeError(w, model.Internal(err))
		return
	}
	s.bumpCatalog()
	writeJSON(w, http.StatusOK, info)
}

// handleAdminPatchModel PATCH /api/v1/admin/models/{slug}
func (s *Server) handleAdminPatchModel(w http.ResponseWriter, r *http.Request) {
	if !s.storeReady(w) {
		return
	}
	slug := strings.TrimSpace(urlParam(r, "slug"))
	existing, err := s.Store.Models().GetBySlug(r.Context(), slug)
	if err != nil {
		if isNotFound(err) {
			writeError(w, model.NotFound("模型不存在"))
			return
		}
		writeError(w, model.Internal(err))
		return
	}
	var req modelUpsertRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, err)
		return
	}
	info := s.modelInfoFromRequest(slug, &req)
	// 未提交的字段保留原值。
	info.ContextLen = firstNonNullInt(req.ContextLen, existing.ContextLen)
	info.MaxOutput = firstNonNullInt(req.MaxOutput, existing.MaxOutput)
	info.Description = firstNonNullStr(req.Description, existing.Description)
	info.SEOTitle = firstNonNullStr(req.SEOTitle, existing.SEOTitle)
	info.SEODesc = firstNonNullStr(req.SEODesc, existing.SEODesc)
	if req.Features == nil {
		info.Features = existing.Features
	}
	if !s.mustAudit(w, r, "admin.model_update", "model:"+slug, map[string]any{
		"is_public": info.IsPublic,
	}) {
		return
	}
	if err := s.Store.Models().Upsert(r.Context(), info); err != nil {
		writeError(w, model.Internal(err))
		return
	}
	s.bumpCatalog()
	writeJSON(w, http.StatusOK, info)
}

// handleAdminDeleteModel DELETE /api/v1/admin/models/{slug}
func (s *Server) handleAdminDeleteModel(w http.ResponseWriter, r *http.Request) {
	if !s.storeReady(w) {
		return
	}
	slug := strings.TrimSpace(urlParam(r, "slug"))
	if slug == "" {
		writeError(w, model.BadRequest("模型 slug 不能为空"))
		return
	}
	if !s.mustAudit(w, r, "admin.model_delete", "model:"+slug, nil) {
		return
	}
	if err := s.Store.Models().Delete(r.Context(), slug); err != nil {
		writeError(w, model.Internal(err))
		return
	}
	s.bumpCatalog()
	w.WriteHeader(http.StatusNoContent)
}

// modelInfoFromRequest 组装模型实体（默认值兜底）。
func (s *Server) modelInfoFromRequest(slug string, req *modelUpsertRequest) *model.ModelInfo {
	info := &model.ModelInfo{
		Slug:        slug,
		DisplayName: strings.TrimSpace(req.DisplayName),
		Provider:    strings.ToLower(strings.TrimSpace(req.Provider)),
		Modality:    strings.ToLower(strings.TrimSpace(req.Modality)),
		ContextLen:  req.ContextLen,
		MaxOutput:   req.MaxOutput,
		Description: req.Description,
		Features:    normalizeStringList(req.Features),
		IsPublic:    true,
		SEOTitle:    req.SEOTitle,
		SEODesc:     req.SEODesc,
		SortOrder:   intOr(req.SortOrder, 100),
	}
	if info.DisplayName == "" {
		info.DisplayName = slug
	}
	if info.Provider == "" {
		info.Provider = "openai"
	}
	if info.Modality == "" {
		info.Modality = "text"
	}
	if req.IsPublic != nil {
		info.IsPublic = *req.IsPublic
	}
	return info
}

// pricingRequest 定价写入入参。
type pricingRequest struct {
	ModelSlug       string       `json:"model_slug"`
	Group           string       `json:"group"`
	Mode            string       `json:"mode"`
	PriceInput      int64        `json:"price_input"`
	PriceOutput     int64        `json:"price_output"`
	PriceCacheRead  int64        `json:"price_cache_read"`
	PriceCacheWrite int64        `json:"price_cache_write"`
	PriceReasoning  int64        `json:"price_reasoning"`
	PricePerCall    int64        `json:"price_per_call"`
	Tiers           []model.Tier `json:"tiers"`
	EffectiveFrom   *string      `json:"effective_from"`
}

// handleAdminListPricing GET /api/v1/admin/pricing?model_slug=&group=
func (s *Server) handleAdminListPricing(w http.ResponseWriter, r *http.Request) {
	if !s.storeReady(w) {
		return
	}
	slug := queryString(r, "model_slug")
	if slug != "" {
		list, err := s.Store.Pricing().ListByModel(r.Context(), slug)
		if err != nil {
			writeError(w, model.Internal(err))
			return
		}
		writeList(w, list, int64(len(list)))
		return
	}
	list, err := s.Store.Pricing().ListAll(r.Context())
	if err != nil {
		writeError(w, model.Internal(err))
		return
	}
	writeList(w, list, int64(len(list)))
}

// handleAdminUpsertPricing POST|PATCH /api/v1/admin/pricing
// 语义：按 (model_slug, group) 插入一条新的生效价（历史条目保留，用于价格变更追溯）。
func (s *Server) handleAdminUpsertPricing(w http.ResponseWriter, r *http.Request) {
	if !s.storeReady(w) {
		return
	}
	var req pricingRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, err)
		return
	}
	slug := strings.TrimSpace(req.ModelSlug)
	if slug == "" {
		writeError(w, model.BadRequest("model_slug 不能为空").WithParam("model_slug"))
		return
	}
	group := strings.TrimSpace(req.Group)
	if group == "" {
		group = "default"
	}
	if _, err := s.Store.Models().GetBySlug(r.Context(), slug); err != nil {
		if isNotFound(err) {
			writeError(w, model.BadRequest("模型不存在: "+slug).WithParam("model_slug"))
			return
		}
		writeError(w, model.Internal(err))
		return
	}
	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	switch mode {
	case "":
		mode = model.PricingModePerToken
	case model.PricingModePerToken, model.PricingModePerCall, model.PricingModePerSecond, model.PricingModeTiered:
	default:
		writeError(w, model.BadRequest("mode 取值非法").WithParam("mode"))
		return
	}
	for _, v := range []int64{req.PriceInput, req.PriceOutput, req.PriceCacheRead, req.PriceCacheWrite, req.PriceReasoning, req.PricePerCall} {
		if v < 0 {
			writeError(w, model.BadRequest("价格不能为负").WithParam("price"))
			return
		}
	}
	effective := time.Now().UTC()
	if req.EffectiveFrom != nil && strings.TrimSpace(*req.EffectiveFrom) != "" {
		t, err := time.Parse(time.RFC3339, strings.TrimSpace(*req.EffectiveFrom))
		if err != nil {
			writeError(w, model.BadRequest("effective_from 需为 RFC3339").WithParam("effective_from"))
			return
		}
		effective = t.UTC()
	}
	pricing := &model.ModelPricing{
		ModelSlug:       slug,
		Group:           group,
		Mode:            mode,
		PriceInput:      req.PriceInput,
		PriceOutput:     req.PriceOutput,
		PriceCacheRead:  req.PriceCacheRead,
		PriceCacheWrite: req.PriceCacheWrite,
		PriceReasoning:  req.PriceReasoning,
		PricePerCall:    req.PricePerCall,
		Tiers:           req.Tiers,
		EffectiveFrom:   effective,
	}
	// 改价是资金相关动作：审计先行（fail-closed）。
	if !s.mustAudit(w, r, "admin.pricing_update", "pricing:"+slug+"/"+group, map[string]any{
		"mode":         mode,
		"price_input":  req.PriceInput,
		"price_output": req.PriceOutput,
		"effective":    effective,
	}) {
		return
	}
	if err := s.Store.Pricing().Upsert(r.Context(), pricing); err != nil {
		writeError(w, model.Internal(err))
		return
	}
	s.bumpCatalog()
	writeJSON(w, http.StatusOK, pricing)
}

// handleAdminDeletePricing DELETE /api/v1/admin/pricing/{id}
func (s *Server) handleAdminDeletePricing(w http.ResponseWriter, r *http.Request) {
	if !s.storeReady(w) {
		return
	}
	id, err := parseUintSafe(strings.TrimSpace(urlParam(r, "id")))
	if err != nil {
		writeError(w, model.BadRequest("定价 ID 非法").WithParam("id"))
		return
	}
	if !s.mustAudit(w, r, "admin.pricing_delete", "pricing:"+urlParam(r, "id"), nil) {
		return
	}
	if err := s.Store.Pricing().Delete(r.Context(), id); err != nil {
		writeError(w, model.Internal(err))
		return
	}
	s.bumpCatalog()
	w.WriteHeader(http.StatusNoContent)
}

// bumpCatalog 改价/上架后让目录缓存失效（Server.Catalog 是接口，这里做类型断言）。
// 断言失败（例如测试注入的 fake Catalog）时静默忽略：缓存最多滞后一个 TTL。
func (s *Server) bumpCatalog() {
	if svc, ok := s.Catalog.(*catalog.Service); ok {
		svc.Bump()
	}
}

// ---------------------------------------------------------------- 订单

// handleAdminListOrders GET /api/v1/admin/orders?user_id=&status=&page=
func (s *Server) handleAdminListOrders(w http.ResponseWriter, r *http.Request) {
	if !s.storeReady(w) {
		return
	}
	page, err := parsePage(r)
	if err != nil {
		writeError(w, err)
		return
	}
	var userID *uint64
	if raw := queryString(r, "user_id"); raw != "" {
		if v, perr := parseUintSafe(raw); perr == nil {
			userID = &v
		} else if u, uerr := s.Store.Users().GetByUUID(r.Context(), raw); uerr == nil {
			userID = &u.ID
		} else {
			writeError(w, model.BadRequest("user_id 非法").WithParam("user_id"))
			return
		}
	}
	status := strings.ToLower(queryString(r, "status"))
	if status != "" && !validOrderStatus(status) {
		writeError(w, model.BadRequest("status 取值非法").WithParam("status"))
		return
	}
	list, total, err := s.Store.Orders().List(r.Context(), userID, status, page.Limit, page.Offset)
	if err != nil {
		writeError(w, model.Internal(err))
		return
	}
	writeList(w, list, total)
}

// adminCreditRequest 手动补单入参。
type adminCreditRequest struct {
	CreditYuan *yuanAmount `json:"credit_yuan"`
	Credit     *yuanAmount `json:"credit"`
	Remark     string      `json:"remark"`
}

// handleAdminCreditOrder POST /api/v1/admin/orders/{no}/credit
// 手动补单：把订单置 paid 并加额度（用于对公转账/人工核账场景，plan 9.5）。
func (s *Server) handleAdminCreditOrder(w http.ResponseWriter, r *http.Request) {
	if !s.storeReady(w) {
		return
	}
	orderNo := strings.TrimSpace(urlParam(r, "no"))
	order, err := s.Store.Orders().GetByOrderNo(r.Context(), orderNo)
	if err != nil {
		if isNotFound(err) {
			writeError(w, model.NotFound("订单不存在"))
			return
		}
		writeError(w, model.Internal(err))
		return
	}
	var req adminCreditRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, err)
		return
	}
	credit := order.CreditMicro
	if req.CreditYuan != nil || req.Credit != nil {
		raw := ""
		if req.CreditYuan != nil {
			raw = string(*req.CreditYuan)
		} else {
			raw = string(*req.Credit)
		}
		v, perr := parseYuanMicro(raw, s.microPerYuan())
		if perr != nil {
			writeError(w, model.BadRequest("额度金额非法: "+perr.Error()).WithParam("credit_yuan"))
			return
		}
		credit = v
	}
	if credit <= 0 {
		writeError(w, model.BadRequest("入账额度必须大于 0"))
		return
	}
	if order.Status == model.OrderStatusPaid {
		writeError(w, model.Conflict("订单已入账，不能重复补单"))
		return
	}
	if order.Status == model.OrderStatusRefunded {
		writeError(w, model.Conflict("订单已退款，不能补单"))
		return
	}
	now := time.Now().UTC()
	if !s.mustAudit(w, r, "admin.order_credit", "order:"+order.OrderNo, map[string]any{
		"credit_micro": credit,
		"previous":     order.Status,
		"remark":       req.Remark,
	}) {
		return
	}
	prevStatus := order.Status
	order.Status = model.OrderStatusPaid
	order.PaidAt = &now
	order.CreditMicro = credit
	if order.Provider == model.PayProviderEpay {
		// 手工补单来源更可信地记为 manual，便于对账时区分自动回调。
		order.Provider = model.PayProviderManual
	}
	if err := s.Store.Orders().Update(r.Context(), order); err != nil {
		writeError(w, model.Internal(err))
		return
	}
	balance, err := s.Store.Users().AddQuota(r.Context(), order.UserID, credit)
	if err != nil {
		order.Status = prevStatus
		if rerr := s.Store.Orders().Update(r.Context(), order); rerr != nil && s.Log != nil {
			s.Log.Error("补单状态回滚失败，需人工对账", "order_no", order.OrderNo, "err", rerr.Error())
		}
		writeError(w, model.Internal(err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"order":         order,
		"balance_micro": balance,
	})
}

// handleAdminRefundOrder POST /api/v1/admin/orders/{no}/refund（中间件已要求 root 或 step-up）
func (s *Server) handleAdminRefundOrder(w http.ResponseWriter, r *http.Request) {
	if !s.storeReady(w) {
		return
	}
	orderNo := strings.TrimSpace(urlParam(r, "no"))
	order, err := s.Store.Orders().GetByOrderNo(r.Context(), orderNo)
	if err != nil {
		if isNotFound(err) {
			writeError(w, model.NotFound("订单不存在"))
			return
		}
		writeError(w, model.Internal(err))
		return
	}
	if order.Status != model.OrderStatusPaid {
		writeError(w, model.Conflict("仅已支付订单可退款，当前状态: "+order.Status))
		return
	}
	var req adminCreditRequest
	_ = decodeJSON(w, r, &req) // 退款说明可选
	now := time.Now().UTC()
	if !s.mustAudit(w, r, "admin.order_refund", "order:"+order.OrderNo, map[string]any{
		"credit_micro": order.CreditMicro,
		"amount_micro": order.AmountMicro,
		"reason":       req.Remark,
	}) {
		return
	}
	// 扣回额度：允许余额为负（用户可能已消费），负余额由后续充值与对账处理。
	balance, err := s.Store.Users().AddQuota(r.Context(), order.UserID, -order.CreditMicro)
	if err != nil {
		writeError(w, model.Internal(err))
		return
	}
	order.Status = model.OrderStatusRefunded
	order.Remark = &req.Remark
	order.UpdatedAt = now
	if err := s.Store.Orders().Update(r.Context(), order); err != nil {
		// 回补额度，保持「状态与余额一致」。
		if _, rerr := s.Store.Users().AddQuota(r.Context(), order.UserID, order.CreditMicro); rerr != nil && s.Log != nil {
			s.Log.Error("退款失败后额度回补失败，需人工对账", "order_no", order.OrderNo, "err", rerr.Error())
		}
		writeError(w, model.Internal(err))
		return
	}
	// 佣金冲正：分销侧应把本单佣金置 reversed（若 affiliate 可用）。
	if aff, aerr := s.affiliateService(); aerr == nil && aff != nil {
		if cerr := aff.OnOrderPaid(r.Context(), order); cerr != nil && s.Log != nil {
			s.Log.Warn("退款后佣金冲正调用失败（需 worker 兜底）", "order_no", order.OrderNo, "err", cerr.Error())
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"order":         order,
		"balance_micro": balance,
	})
}

// ---------------------------------------------------------------- 卡密

// redemptionBatchRequest 卡密批量生成入参。
type redemptionBatchRequest struct {
	Count      int        `json:"count"`
	CreditYuan yuanAmount `json:"credit_yuan"`
	Credit     yuanAmount `json:"credit"`
	BatchNo    string     `json:"batch_no"`
	ExpiresAt  *string    `json:"expires_at"`
}

// handleAdminListRedemptions GET /api/v1/admin/redemptions?batch_no=&status=
func (s *Server) handleAdminListRedemptions(w http.ResponseWriter, r *http.Request) {
	if !s.storeReady(w) {
		return
	}
	page, err := parsePage(r)
	if err != nil {
		writeError(w, err)
		return
	}
	list, total, err := s.Store.Redemptions().List(r.Context(), queryString(r, "batch_no"), strings.ToLower(queryString(r, "status")), page.Limit, page.Offset)
	if err != nil {
		writeError(w, model.Internal(err))
		return
	}
	writeList(w, list, total)
}

// handleAdminBatchRedemptions POST /api/v1/admin/redemptions/batch
// 生成 GH-XXXX-XXXX-XXXX 卡密：库中只存哈希，明文列表仅在本次响应中返回一次（plan 9.2）。
func (s *Server) handleAdminBatchRedemptions(w http.ResponseWriter, r *http.Request) {
	if !s.storeReady(w) {
		return
	}
	var req redemptionBatchRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, err)
		return
	}
	if req.Count <= 0 || req.Count > 5000 {
		writeError(w, model.BadRequest("count 需在 1–5000 之间").WithParam("count"))
		return
	}
	rawCredit := string(req.CreditYuan)
	if strings.TrimSpace(rawCredit) == "" {
		rawCredit = string(req.Credit)
	}
	credit, err := parseYuanMicro(rawCredit, s.microPerYuan())
	if err != nil || credit <= 0 {
		writeError(w, model.BadRequest("credit_yuan 非法").WithParam("credit_yuan"))
		return
	}
	batchNo := strings.TrimSpace(req.BatchNo)
	if batchNo == "" {
		suffix, gerr := randomAlnum(8)
		if gerr != nil {
			writeError(w, model.Internal(gerr))
			return
		}
		batchNo = "B" + time.Now().UTC().Format("20060102") + suffix
	}
	var expires *time.Time
	if req.ExpiresAt != nil && strings.TrimSpace(*req.ExpiresAt) != "" {
		t, perr := time.Parse(time.RFC3339, strings.TrimSpace(*req.ExpiresAt))
		if perr != nil {
			writeError(w, model.BadRequest("expires_at 需为 RFC3339").WithParam("expires_at"))
			return
		}
		u := t.UTC()
		expires = &u
	}
	pepper := s.keyPepper()
	now := time.Now().UTC()
	items := make([]model.Redemption, 0, req.Count)
	plainCodes := make([]string, 0, req.Count)
	seen := make(map[string]struct{}, req.Count)
	for i := 0; i < req.Count; i++ {
		var plain, prefix string
		for attempt := 0; attempt < 5; attempt++ {
			plain, prefix, err = genRedemptionCode()
			if err != nil {
				writeError(w, model.Internal(err))
				return
			}
			if _, dup := seen[plain]; !dup {
				break
			}
		}
		if _, dup := seen[plain]; dup {
			writeError(w, model.Internal(errors.New("卡密生成冲突，请重试")))
			return
		}
		seen[plain] = struct{}{}
		plainCodes = append(plainCodes, plain)
		items = append(items, model.Redemption{
			CodeHash:    hashRedemptionCode(pepper, plain),
			CodePrefix:  prefix,
			BatchNo:     batchNo,
			CreditMicro: credit,
			Status:      model.RedemptionUnused,
			ExpiresAt:   expires,
			CreatedAt:   now,
		})
	}
	if !s.mustAudit(w, r, "admin.redemption_batch", "batch:"+batchNo, map[string]any{
		"count":        req.Count,
		"credit_micro": credit,
		"expires_at":   expires,
	}) {
		return
	}
	if err := s.Store.Redemptions().CreateBatch(r.Context(), items); err != nil {
		writeError(w, model.Internal(err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"batch_no":     batchNo,
		"count":        len(items),
		"credit_micro": credit,
		"credit_yuan":  microToYuan(credit),
		"codes":        plainCodes,
		"codes_notice": "明文卡密仅在本响应中出现一次，请立即导出保存；库中只保存哈希",
	})
}

// handleAdminDisableRedemption POST /api/v1/admin/redemptions/{id}/disable
func (s *Server) handleAdminDisableRedemption(w http.ResponseWriter, r *http.Request) {
	if !s.storeReady(w) {
		return
	}
	id, err := parseUintSafe(strings.TrimSpace(urlParam(r, "id")))
	if err != nil {
		writeError(w, model.BadRequest("卡密 ID 非法").WithParam("id"))
		return
	}
	rec, err := s.findRedemptionByID(r.Context(), id)
	if err != nil {
		writeError(w, err)
		return
	}
	if rec.Status != model.RedemptionUnused {
		writeError(w, model.Conflict("仅未使用的卡密可禁用，当前状态: "+rec.Status))
		return
	}
	if !s.mustAudit(w, r, "admin.redemption_disable", "redemption:"+rec.CodePrefix, map[string]any{
		"batch_no": rec.BatchNo,
		"id":       rec.ID,
	}) {
		return
	}
	rec.Status = model.RedemptionDisabled
	if err := s.Store.Redemptions().Update(r.Context(), rec); err != nil {
		writeError(w, model.Internal(err))
		return
	}
	writeJSON(w, http.StatusOK, rec)
}

// redemptionBatchSummary 批次聚合行（GET /admin/redemptions/batch）。
type redemptionBatchSummary struct {
	BatchNo     string     `json:"batch_no"`
	Total       int        `json:"total"`
	Unused      int        `json:"unused"`
	Used        int        `json:"used"`
	Disabled    int        `json:"disabled"`
	CreditMicro int64      `json:"credit_micro"`
	CreditYuan  string     `json:"credit_yuan"`
	ExpiresAt   *time.Time `json:"expires_at,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
}

// handleAdminListRedemptionBatches GET /api/v1/admin/redemptions/batch
// 按批次聚合（卡密明细用 GET /admin/redemptions?batch_no=xxx）。
// RedemptionRepo 未提供聚合查询，这里扫描最近 2000 条在内存聚合。
func (s *Server) handleAdminListRedemptionBatches(w http.ResponseWriter, r *http.Request) {
	if !s.storeReady(w) {
		return
	}
	const scanSize, maxScan = 500, 2000
	rows := make(map[string]*redemptionBatchSummary, 16)
	order := make([]string, 0, 16)
	truncated := false
	for offset := 0; offset < maxScan; offset += scanSize {
		list, _, err := s.Store.Redemptions().List(r.Context(), "", "", scanSize, offset)
		if err != nil {
			writeError(w, model.Internal(err))
			return
		}
		for _, rec := range list {
			row, ok := rows[rec.BatchNo]
			if !ok {
				row = &redemptionBatchSummary{
					BatchNo:     rec.BatchNo,
					CreditMicro: rec.CreditMicro,
					CreditYuan:  microToYuan(rec.CreditMicro),
					ExpiresAt:   rec.ExpiresAt,
					CreatedAt:   rec.CreatedAt,
				}
				rows[rec.BatchNo] = row
				order = append(order, rec.BatchNo)
			}
			row.Total++
			switch rec.Status {
			case model.RedemptionUnused:
				row.Unused++
			case model.RedemptionUsed:
				row.Used++
			default:
				row.Disabled++
			}
		}
		if len(list) < scanSize {
			break
		}
		if offset+scanSize >= maxScan {
			truncated = true
		}
	}
	out := make([]redemptionBatchSummary, 0, len(order))
	for _, no := range order {
		out = append(out, *rows[no])
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	writeJSON(w, http.StatusOK, map[string]any{
		"data":      out,
		"total":     len(out),
		"truncated": truncated,
	})
}

// handleAdminGetInvoice GET /api/v1/admin/invoices/{id}
func (s *Server) handleAdminGetInvoice(w http.ResponseWriter, r *http.Request) {
	if !s.storeReady(w) {
		return
	}
	id, err := parseUintSafe(strings.TrimSpace(urlParam(r, "id")))
	if err != nil {
		writeError(w, model.BadRequest("发票 ID 非法").WithParam("id"))
		return
	}
	inv, err := s.findInvoiceByID(r.Context(), id)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, inv)
}

// findRedemptionByID 分页扫描定位卡密（RedemptionRepo 契约未提供 GetByID）。
func (s *Server) findRedemptionByID(ctx context.Context, id uint64) (*model.Redemption, error) {
	const pageSize = 200
	for offset := 0; offset < pageSize*50; offset += pageSize {
		list, _, err := s.Store.Redemptions().List(ctx, "", "", pageSize, offset)
		if err != nil {
			return nil, model.Internal(err)
		}
		for i := range list {
			if list[i].ID == id {
				return &list[i], nil
			}
		}
		if len(list) < pageSize {
			break
		}
	}
	return nil, model.NotFound("卡密不存在")
}

// ---------------------------------------------------------------- 提现

// handleAdminListWithdrawals GET /api/v1/admin/withdrawals
func (s *Server) handleAdminListWithdrawals(w http.ResponseWriter, r *http.Request) {
	if !s.storeReady(w) {
		return
	}
	page, err := parsePage(r)
	if err != nil {
		writeError(w, err)
		return
	}
	list, total, err := s.Store.Withdrawals().List(r.Context(), nil, strings.ToLower(queryString(r, "status")), page.Limit, page.Offset)
	if err != nil {
		writeError(w, model.Internal(err))
		return
	}
	writeList(w, list, total)
}

// handleAdminReviewWithdrawal POST /api/v1/admin/withdrawals/{id}/approve|reject
func (s *Server) handleAdminReviewWithdrawal(approve bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.storeReady(w) {
			return
		}
		actor, ok := MustPrincipal(r.Context())
		if !ok || actor.User == nil {
			writeError(w, model.Unauthorized("缺少有效会话"))
			return
		}
		id, err := parseUintSafe(strings.TrimSpace(urlParam(r, "id")))
		if err != nil {
			writeError(w, model.BadRequest("提现 ID 非法").WithParam("id"))
			return
		}
		rec, err := s.findWithdrawalByID(r.Context(), id)
		if err != nil {
			writeError(w, err)
			return
		}
		target := model.WithdrawalApproved
		action := "admin.withdrawal_approve"
		if !approve {
			target = model.WithdrawalRejected
			action = "admin.withdrawal_reject"
		}
		if rec.Status != model.WithdrawalApplied && rec.Status != model.WithdrawalApproved {
			writeError(w, model.Conflict("当前状态不可审批: "+rec.Status))
			return
		}
		if !s.mustAudit(w, r, action, "withdrawal:"+strconvFormatUint(id), map[string]any{
			"user_id":      rec.UserID,
			"amount_micro": rec.AmountMicro,
			"from":         rec.Status,
			"to":           target,
		}) {
			return
		}
		now := time.Now().UTC()
		reviewer := actor.User.ID
		rec.Status = target
		rec.ReviewerID = &reviewer
		rec.ReviewedAt = &now
		if err := s.Store.Withdrawals().Update(r.Context(), rec); err != nil {
			writeError(w, model.Internal(err))
			return
		}
		writeJSON(w, http.StatusOK, rec)
	}
}

// findWithdrawalByID 分页扫描定位提现（WithdrawalRepo 未提供 GetByID）。
func (s *Server) findWithdrawalByID(ctx context.Context, id uint64) (*model.Withdrawal, error) {
	const pageSize = 200
	for offset := 0; offset < pageSize*50; offset += pageSize {
		list, _, err := s.Store.Withdrawals().List(ctx, nil, "", pageSize, offset)
		if err != nil {
			return nil, model.Internal(err)
		}
		for i := range list {
			if list[i].ID == id {
				return &list[i], nil
			}
		}
		if len(list) < pageSize {
			break
		}
	}
	return nil, model.NotFound("提现记录不存在")
}

// ---------------------------------------------------------------- 发票

// handleAdminListInvoices GET /api/v1/admin/invoices
func (s *Server) handleAdminListInvoices(w http.ResponseWriter, r *http.Request) {
	if !s.storeReady(w) {
		return
	}
	page, err := parsePage(r)
	if err != nil {
		writeError(w, err)
		return
	}
	list, total, err := s.Store.Invoices().List(r.Context(), nil, strings.ToLower(queryString(r, "status")), page.Limit, page.Offset)
	if err != nil {
		writeError(w, model.Internal(err))
		return
	}
	writeList(w, list, total)
}

// invoiceIssueRequest 发票开具入参。
type invoiceIssueRequest struct {
	FileURL string `json:"file_url"`
	Status  string `json:"status"` // issuing|issued|rejected
}

// handleAdminIssueInvoice POST /api/v1/admin/invoices/{id}/issue
func (s *Server) handleAdminIssueInvoice(w http.ResponseWriter, r *http.Request) {
	if !s.storeReady(w) {
		return
	}
	id, err := parseUintSafe(strings.TrimSpace(urlParam(r, "id")))
	if err != nil {
		writeError(w, model.BadRequest("发票 ID 非法").WithParam("id"))
		return
	}
	inv, err := s.findInvoiceByID(r.Context(), id)
	if err != nil {
		writeError(w, err)
		return
	}
	var req invoiceIssueRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, err)
		return
	}
	target := strings.ToLower(strings.TrimSpace(req.Status))
	switch target {
	case "":
		if strings.TrimSpace(req.FileURL) == "" {
			writeError(w, model.BadRequest("开具发票需提供 file_url").WithParam("file_url"))
			return
		}
		target = model.InvoiceIssued
	case model.InvoiceIssuing, model.InvoiceIssued, model.InvoiceRejected:
	default:
		writeError(w, model.BadRequest("status 仅支持 issuing|issued|rejected").WithParam("status"))
		return
	}
	if !s.mustAudit(w, r, "admin.invoice_issue", "invoice:"+strconvFormatUint(id), map[string]any{
		"user_id":      inv.UserID,
		"amount_micro": inv.AmountMicro,
		"status":       target,
		"file_url":     req.FileURL,
	}) {
		return
	}
	inv.Status = target
	if v := strings.TrimSpace(req.FileURL); v != "" {
		inv.FileURL = &v
	}
	if err := s.Store.Invoices().Update(r.Context(), inv); err != nil {
		writeError(w, model.Internal(err))
		return
	}
	writeJSON(w, http.StatusOK, inv)
}

// findInvoiceByID 分页扫描定位发票（InvoiceRepo 未提供 GetByID）。
func (s *Server) findInvoiceByID(ctx context.Context, id uint64) (*model.Invoice, error) {
	const pageSize = 200
	for offset := 0; offset < pageSize*50; offset += pageSize {
		list, _, err := s.Store.Invoices().List(ctx, nil, "", pageSize, offset)
		if err != nil {
			return nil, model.Internal(err)
		}
		for i := range list {
			if list[i].ID == id {
				return &list[i], nil
			}
		}
		if len(list) < pageSize {
			break
		}
	}
	return nil, model.NotFound("发票记录不存在")
}

// ---------------------------------------------------------------- 日志 / 统计 / 设置

// handleAdminLogs GET /api/v1/admin/logs?type=usage|audit&request_id=&user_id=&model=&page=
func (s *Server) handleAdminLogs(w http.ResponseWriter, r *http.Request) {
	if !s.storeReady(w) {
		return
	}
	page, err := parsePage(r)
	if err != nil {
		writeError(w, err)
		return
	}
	if strings.ToLower(queryString(r, "type")) == "audit" {
		list, total, err := s.Store.Audits().List(r.Context(), page.Limit, page.Offset)
		if err != nil {
			writeError(w, model.Internal(err))
			return
		}
		writeList(w, list, total)
		return
	}
	from, to, err := parseTimeRange(r)
	if err != nil {
		writeError(w, err)
		return
	}
	q := model.UsageQuery{From: from, To: to, Limit: page.Limit, Offset: page.Offset}
	if raw := queryString(r, "user_id"); raw != "" {
		if v, perr := parseUintSafe(raw); perr == nil {
			q.UserID = &v
		} else if u, uerr := s.Store.Users().GetByUUID(r.Context(), raw); uerr == nil {
			q.UserID = &u.ID
		} else {
			writeError(w, model.BadRequest("user_id 非法").WithParam("user_id"))
			return
		}
	}
	if raw := queryString(r, "token_id"); raw != "" {
		if v, perr := parseUintSafe(raw); perr == nil {
			q.TokenID = &v
		}
	}
	if raw := queryString(r, "model"); raw != "" {
		slug := raw
		q.ModelSlug = &slug
	}
	if raw := queryString(r, "request_id"); raw != "" {
		// 单条按 request_id 检索：用 ModelSlug 之外的精确过滤不存在的字段，因此走全量扫描后本地匹配。
		list, _, err := s.Store.Usage().Query(r.Context(), q)
		if err != nil {
			writeError(w, model.Internal(err))
			return
		}
		out := make([]model.UsageLog, 0, 1)
		for _, item := range list {
			if item.RequestID == raw {
				out = append(out, item)
			}
		}
		writeList(w, out, int64(len(out)))
		return
	}
	list, total, err := s.Store.Usage().Query(r.Context(), q)
	if err != nil {
		writeError(w, model.Internal(err))
		return
	}
	writeList(w, list, total)
}

// handleAdminStats GET /api/v1/admin/stats
func (s *Server) handleAdminStats(w http.ResponseWriter, r *http.Request) {
	if !s.storeReady(w) {
		return
	}
	ctx := r.Context()
	now := time.Now()
	dayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location()).UTC()
	today, err := s.Store.Usage().Summary(ctx, model.UsageQuery{From: &dayStart})
	if err != nil {
		writeError(w, model.Internal(err))
		return
	}
	_, usersTotal, _ := s.Store.Users().List(ctx, store.UserQuery{Limit: 1})
	_, ordersTotal, _ := s.Store.Orders().List(ctx, nil, "", 1, 0)
	_, paidTotal, _ := s.Store.Orders().List(ctx, nil, model.OrderStatusPaid, 1, 0)
	channels, _ := s.Store.Channels().List(ctx, false)
	_, withdrawalsPending, _ := s.Store.Withdrawals().List(ctx, nil, model.WithdrawalApplied, 1, 0)
	_, invoicesPending, _ := s.Store.Invoices().List(ctx, nil, model.InvoiceApplied, 1, 0)
	usageCount, _ := s.Store.Usage().Count(ctx)
	schemaVer, _ := s.Store.SchemaVersion(ctx)

	// 今日收入：已支付订单的到账额度合计（按 paid_at 无法直接聚合，用订单列表近似最近 200 条）。
	recentPaid, _, _ := s.Store.Orders().List(ctx, nil, model.OrderStatusPaid, 200, 0)
	var revenue int64
	for _, o := range recentPaid {
		if o.PaidAt != nil && !o.PaidAt.Before(dayStart) {
			revenue += o.AmountMicro
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"today_usage":         today,
		"today_revenue_micro": revenue,
		"today_revenue_yuan":  microToYuan(revenue),
		"users_total":         usersTotal,
		"orders_total":        ordersTotal,
		"orders_paid":         paidTotal,
		"channels":            len(channels),
		"withdrawals_pending": withdrawalsPending,
		"invoices_pending":    invoicesPending,
		"usage_logs":          usageCount,
		"schema_version":      schemaVer,
		"instance_id":         s.instanceID(),
		"server_time_utc":     now.UTC(),
	})
}

// handleAdminGetSettings GET /api/v1/admin/settings
func (s *Server) handleAdminGetSettings(w http.ResponseWriter, r *http.Request) {
	if !s.storeReady(w) {
		return
	}
	all, err := s.Store.Settings().All(r.Context())
	if err != nil {
		writeError(w, model.Internal(err))
		return
	}
	masked := make(map[string]string, len(all))
	for k, v := range all {
		if isSensitiveSetting(k) {
			masked[k] = "******"
			continue
		}
		masked[k] = v
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"settings": masked,
		"note":     "含 key/secret/password/token 等字样的键已脱敏，写入请使用 PATCH",
	})
}

// settingsPatchRequest 设置写入入参：{"settings": {"site:name": "GateHub"}}
type settingsPatchRequest struct {
	Settings map[string]string `json:"settings"`
	Key      string            `json:"key"`
	Value    string            `json:"value"`
}

// handleAdminPatchSettings PATCH /api/v1/admin/settings（root 或 step-up）
func (s *Server) handleAdminPatchSettings(w http.ResponseWriter, r *http.Request) {
	if !s.storeReady(w) {
		return
	}
	var req settingsPatchRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, err)
		return
	}
	updates := req.Settings
	if len(updates) == 0 && strings.TrimSpace(req.Key) != "" {
		updates = map[string]string{strings.TrimSpace(req.Key): req.Value}
	}
	if len(updates) == 0 {
		writeError(w, model.BadRequest("settings 不能为空"))
		return
	}
	if len(updates) > 100 {
		writeError(w, model.BadRequest("单次最多修改 100 个设置项"))
		return
	}
	keys := make([]string, 0, len(updates))
	for k := range updates {
		k = strings.TrimSpace(k)
		if k == "" {
			writeError(w, model.BadRequest("设置键不能为空"))
			return
		}
		if len(k) > 191 {
			writeError(w, model.BadRequest("设置键过长: "+k))
			return
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	// 品牌类键做结构校验：图片地址只允许 http(s) 或站内路径、标题模板必须带占位符、
	// 社交链接必须是合法 JSON 数组。校验放在审计之前——写坏的品牌值会直接影响线上页面。
	if err := validateBrandingSettings(updates); err != nil {
		writeError(w, err)
		return
	}
	// 审计先行：改设置属高危（可改支付/返佣比例），失败即拒绝。
	detail := map[string]any{"keys": keys}
	for _, k := range keys {
		if isSensitiveSetting(k) {
			detail[k] = "******"
		} else {
			detail[k] = updates[k]
		}
	}
	if !s.mustAudit(w, r, "admin.settings_update", "settings", detail) {
		return
	}
	for _, k := range keys {
		v := strings.TrimSpace(updates[k])
		// settings.v 是 JSON 列：非 JSON 文本按 JSON 字符串存储（兼容后台填纯文本公告）。
		if !jsonValid(v) && v != "" {
			b, merr := jsonMarshalString(v)
			if merr != nil {
				writeError(w, model.Internal(merr))
				return
			}
			v = b
		}
		if v == "" {
			v = `""`
		}
		if err := s.Store.Settings().Set(r.Context(), k, v); err != nil {
			writeError(w, model.Internal(err))
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"updated": len(keys), "keys": keys})
}

// isSensitiveSetting 判断设置键是否含敏感内容（展示脱敏）。
func isSensitiveSetting(key string) bool {
	k := strings.ToLower(key)
	for _, token := range []string{"key", "secret", "password", "passwd", "token", "dsn", "private"} {
		if strings.Contains(k, token) {
			return true
		}
	}
	return false
}

// instanceID 返回实例 ID（配置为空时 fallback）。
func (s *Server) instanceID() string {
	if s.Cfg != nil && strings.TrimSpace(s.Cfg.Runtime.InstanceID) != "" {
		return s.Cfg.Runtime.InstanceID
	}
	return "unknown"
}

// firstNonNullInt 取第一个非 nil 的值。
func firstNonNullInt(a, b *int) *int {
	if a != nil {
		return a
	}
	return b
}

// firstNonNullStr 取第一个非 nil 的值。
func firstNonNullStr(a, b *string) *string {
	if a != nil {
		return a
	}
	return b
}
