package httpapi

// 令牌（API Key）管理：GET/POST /tokens、PATCH/DELETE /tokens/{id}、POST /tokens/{id}/rotate。
// 安全要点（plan 14.2）：
//   - 明文 key 只在创建/轮换响应中出现一次，并附 key_notice 提示；
//   - 库中仅存 sha256(pepper‖key) 与前缀（由 auth.Service 负责）；
//   - 所有写操作先做对象级归属校验（非本人令牌 403），删除为软删。

import (
	"net/http"
	"strings"
	"time"

	"github.com/gatehub/gatehub/internal/auth"
	"github.com/gatehub/gatehub/internal/model"
)

// createTokenRequest 创建令牌入参。
type createTokenRequest struct {
	Name          string   `json:"name"`
	Group         *string  `json:"group"`
	QuotaLimit    *int64   `json:"quota_limit"` // 缺省 0；-1 表示无限
	RateLimitQPS  *int     `json:"rate_limit_qps"`
	ExpiresAt     *string  `json:"expires_at"`
	AllowedModels []string `json:"allowed_models"`
	AllowedIPs    []string `json:"allowed_ips"`
}

// patchTokenRequest 修改令牌入参（严格字段：只允许下列 7 项）。
type patchTokenRequest struct {
	Name          *string   `json:"name"`
	Status        *int8     `json:"status"`
	QuotaLimit    *int64    `json:"quota_limit"`
	RateLimitQPS  *int      `json:"rate_limit_qps"`
	AllowedModels *[]string `json:"allowed_models"`
	AllowedIPs    *[]string `json:"allowed_ips"`
	ExpiresAt     *string   `json:"expires_at"`
}

// handleListTokens GET /api/v1/tokens
func (s *Server) handleListTokens(w http.ResponseWriter, r *http.Request) {
	if !s.storeReady(w) {
		return
	}
	p, ok := MustPrincipal(r.Context())
	if !ok || p.User == nil {
		writeError(w, model.Unauthorized("缺少有效会话"))
		return
	}
	tokens, err := s.Store.Tokens().ListByUser(r.Context(), p.User.ID)
	if err != nil {
		writeError(w, model.Internal(err))
		return
	}
	// 过滤软删，避免已删除令牌出现在控制台。
	out := make([]model.Token, 0, len(tokens))
	for _, t := range tokens {
		if t.DeletedAt != nil {
			continue
		}
		out = append(out, t)
	}
	writeList(w, out, int64(len(out)))
}

// handleCreateToken POST /api/v1/tokens
func (s *Server) handleCreateToken(w http.ResponseWriter, r *http.Request) {
	if !s.authReady(w) || !s.storeReady(w) {
		return
	}
	p, ok := MustPrincipal(r.Context())
	if !ok || p.User == nil {
		writeError(w, model.Unauthorized("缺少有效会话"))
		return
	}
	var req createTokenRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, err)
		return
	}
	if strings.TrimSpace(req.Name) == "" {
		writeError(w, model.BadRequest("令牌名称不能为空").WithParam("name"))
		return
	}
	expires, err := parseOptionalTime(req.ExpiresAt)
	if err != nil {
		writeError(w, err)
		return
	}

	in := auth.TokenCreateInput{
		UserID:        p.User.ID,
		Name:          strings.TrimSpace(req.Name),
		Group:         req.Group,
		RateLimitQPS:  s.defaultTokenQPSIfUnset(req.RateLimitQPS),
		ExpiresAt:     expires,
		AllowedModels: normalizeStringList(req.AllowedModels),
		AllowedIPs:    normalizeStringList(req.AllowedIPs),
		// 未显式指定额度时默认无限（-1）。若默认 0，令牌创建后立即"额度耗尽"，
		// 与产品语义相反（plan 5 节：令牌额度为可选项，缺省跟随用户余额）。
		QuotaLimit: -1,
	}
	if req.QuotaLimit != nil {
		if *req.QuotaLimit < -1 {
			writeError(w, model.BadRequest("quota_limit 必须为 -1（无限）或 >= 0").WithParam("quota_limit"))
			return
		}
		in.QuotaLimit = *req.QuotaLimit
	}
	if in.RateLimitQPS < 0 {
		writeError(w, model.BadRequest("rate_limit_qps 不能为负数").WithParam("rate_limit_qps"))
		return
	}

	res, err := s.Auth.CreateToken(r.Context(), in)
	if err != nil {
		writeError(w, err)
		return
	}
	// 明文只出现一次：显式提示前端立即保存，并在响应后不再可查。
	s.auditSoft(r.Context(), r, "token.create", "token:"+res.Token.UUID, map[string]any{
		"name":        res.Token.Name,
		"key_prefix":  res.Token.KeyPrefix,
		"quota_limit": res.Token.QuotaLimit,
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"token": res.Token,
		"key":   res.Plain,
		"key_notice": "明文密钥仅在本响应中出现一次，请立即妥善保存；" +
			"库中只保存哈希，之后无法再次查看",
	})
}

// handlePatchToken PATCH /api/v1/tokens/{id}
func (s *Server) handlePatchToken(w http.ResponseWriter, r *http.Request) {
	if !s.storeReady(w) {
		return
	}
	p, ok := MustPrincipal(r.Context())
	if !ok || p.User == nil {
		writeError(w, model.Unauthorized("缺少有效会话"))
		return
	}
	tok, err := s.loadOwnToken(r.Context(), p, urlParam(r, "id"))
	if err != nil {
		writeError(w, err)
		return
	}
	var req patchTokenRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, err)
		return
	}
	if req.Name == nil && req.Status == nil && req.QuotaLimit == nil && req.RateLimitQPS == nil &&
		req.AllowedModels == nil && req.AllowedIPs == nil && req.ExpiresAt == nil {
		writeError(w, model.BadRequest("没有需要修改的字段"))
		return
	}

	if req.Name != nil {
		name := strings.TrimSpace(*req.Name)
		if name == "" {
			writeError(w, model.BadRequest("令牌名称不能为空").WithParam("name"))
			return
		}
		if len([]rune(name)) > 64 {
			writeError(w, model.BadRequest("令牌名称过长").WithParam("name"))
			return
		}
		tok.Name = name
	}
	if req.Status != nil {
		switch *req.Status {
		case model.TokenStatusActive, model.TokenStatusDisabled, model.TokenStatusExpired, model.TokenStatusExhaust:
			tok.Status = *req.Status
		default:
			writeError(w, model.BadRequest("status 取值非法，需为 1|2|3|4").WithParam("status"))
			return
		}
	}
	if req.QuotaLimit != nil {
		if *req.QuotaLimit < -1 {
			writeError(w, model.BadRequest("quota_limit 必须为 -1（无限）或 >= 0").WithParam("quota_limit"))
			return
		}
		if !tok.Unlimited() && *req.QuotaLimit >= 0 && tok.QuotaUsed > *req.QuotaLimit {
			writeError(w, model.BadRequest("quota_limit 不能小于已用额度").WithParam("quota_limit"))
			return
		}
		tok.QuotaLimit = *req.QuotaLimit
	}
	if req.RateLimitQPS != nil {
		if *req.RateLimitQPS < 0 || *req.RateLimitQPS > 100000 {
			writeError(w, model.BadRequest("rate_limit_qps 取值非法").WithParam("rate_limit_qps"))
			return
		}
		tok.RateLimitQPS = *req.RateLimitQPS
	}
	if req.AllowedModels != nil {
		tok.AllowedModels = normalizeStringList(*req.AllowedModels)
	}
	if req.AllowedIPs != nil {
		tok.AllowedIPs = normalizeStringList(*req.AllowedIPs)
	}
	if req.ExpiresAt != nil {
		exp, err := parseOptionalTime(req.ExpiresAt)
		if err != nil {
			writeError(w, err)
			return
		}
		if exp != nil && !time.Now().Before(*exp) {
			writeError(w, model.BadRequest("过期时间必须晚于当前时间").WithParam("expires_at"))
			return
		}
		tok.ExpiresAt = exp
	}

	if err := s.Store.Tokens().Update(r.Context(), tok); err != nil {
		writeError(w, model.Internal(err))
		return
	}
	s.auditSoft(r.Context(), r, "token.update", "token:"+tok.UUID, map[string]any{
		"fields": patchTokenFields(req),
	})
	writeJSON(w, http.StatusOK, tok)
}

// handleDeleteToken DELETE /api/v1/tokens/{id}（软删）
func (s *Server) handleDeleteToken(w http.ResponseWriter, r *http.Request) {
	if !s.storeReady(w) {
		return
	}
	p, ok := MustPrincipal(r.Context())
	if !ok || p.User == nil {
		writeError(w, model.Unauthorized("缺少有效会话"))
		return
	}
	tok, err := s.loadOwnToken(r.Context(), p, urlParam(r, "id"))
	if err != nil {
		writeError(w, err)
		return
	}
	if err := s.Store.Tokens().SoftDelete(r.Context(), tok.ID, time.Now().UTC()); err != nil {
		writeError(w, model.Internal(err))
		return
	}
	// 吊销类动作必须留痕：审计失败则回滚语义上无法撤销（已删），因此用软审计 + 错误日志，
	// 但令牌本身已是不可用状态，不会造成越权。
	s.auditSoft(r.Context(), r, "token.delete", "token:"+tok.UUID, map[string]any{
		"name": tok.Name,
	})
	w.WriteHeader(http.StatusNoContent)
}

// handleRotateToken POST /api/v1/tokens/{id}/rotate
func (s *Server) handleRotateToken(w http.ResponseWriter, r *http.Request) {
	if !s.authReady(w) || !s.storeReady(w) {
		return
	}
	p, ok := MustPrincipal(r.Context())
	if !ok || p.User == nil {
		writeError(w, model.Unauthorized("缺少有效会话"))
		return
	}
	uuid := urlParam(r, "id")
	tok, err := s.loadOwnToken(r.Context(), p, uuid)
	if err != nil {
		writeError(w, err)
		return
	}
	plain, err := s.Auth.RotateToken(r.Context(), p.User.ID, uuid)
	if err != nil {
		writeError(w, err)
		return
	}
	s.auditSoft(r.Context(), r, "token.rotate", "token:"+tok.UUID, map[string]any{
		"key_prefix": tok.KeyPrefix,
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"id":         tok.UUID,
		"key":        plain,
		"key_notice": "旧密钥已立即失效，新明文仅在本响应中出现一次",
	})
}

// defaultTokenQPSIfUnset 未指定 QPS 时用配置默认值（0 表示跟随全局默认）。
func (s *Server) defaultTokenQPSIfUnset(v *int) int {
	if v != nil {
		return *v
	}
	if s.Cfg != nil && s.Cfg.RateLimit.DefaultTokenQPS > 0 {
		return s.Cfg.RateLimit.DefaultTokenQPS
	}
	return 0
}

// normalizeStringList 去空白、去空、去重，保持顺序。
func normalizeStringList(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := make([]string, 0, len(in))
	seen := make(map[string]struct{}, len(in))
	for _, v := range in {
		v = strings.TrimSpace(v)
		if v == "" {
			continue
		}
		if _, dup := seen[v]; dup {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// parseOptionalTime 解析可选时间字段（JSON 字符串，RFC3339），空串/null 表示清除。
func parseOptionalTime(raw *string) (*time.Time, error) {
	if raw == nil {
		return nil, nil
	}
	s := strings.TrimSpace(*raw)
	if s == "" {
		return nil, nil
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return nil, model.BadRequest("时间格式非法，需为 RFC3339: " + s).WithParam("expires_at")
	}
	u := t.UTC()
	return &u, nil
}

// patchTokenFields 返回本次实际提交的字段名（审计明细用，不含具体值以免泄露白名单细节）。
func patchTokenFields(req patchTokenRequest) []string {
	fields := make([]string, 0, 7)
	if req.Name != nil {
		fields = append(fields, "name")
	}
	if req.Status != nil {
		fields = append(fields, "status")
	}
	if req.QuotaLimit != nil {
		fields = append(fields, "quota_limit")
	}
	if req.RateLimitQPS != nil {
		fields = append(fields, "rate_limit_qps")
	}
	if req.AllowedModels != nil {
		fields = append(fields, "allowed_models")
	}
	if req.AllowedIPs != nil {
		fields = append(fields, "allowed_ips")
	}
	if req.ExpiresAt != nil {
		fields = append(fields, "expires_at")
	}
	return fields
}
