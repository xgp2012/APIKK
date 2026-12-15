package httpapi

// 计量与目录查询：GET /usage/logs、GET /usage/summary、GET /pricing、GET /models。
// 越权防护：所有量查询强制 user_id = principal.User.ID（plan 14.4：「用户只能访问自己的用量」）。

import (
	"net/http"
	"sort"
	"strings"

	"github.com/gatehub/gatehub/internal/model"
)

// handleUsageLogs GET /api/v1/usage/logs?page=1&page_size=20&from=&to=&token_id=&model=&only_error=1
func (s *Server) handleUsageLogs(w http.ResponseWriter, r *http.Request) {
	if !s.storeReady(w) {
		return
	}
	p, ok := MustPrincipal(r.Context())
	if !ok || p.User == nil {
		writeError(w, model.Unauthorized("缺少有效会话"))
		return
	}
	q, err := s.buildUsageQuery(r)
	if err != nil {
		writeError(w, err)
		return
	}
	logs, total, err := s.Store.Usage().Query(r.Context(), q)
	if err != nil {
		writeError(w, model.Internal(err))
		return
	}
	writeList(w, logs, total)
}

// handleUsageSummary GET /api/v1/usage/summary
func (s *Server) handleUsageSummary(w http.ResponseWriter, r *http.Request) {
	if !s.storeReady(w) {
		return
	}
	p, ok := MustPrincipal(r.Context())
	if !ok || p.User == nil {
		writeError(w, model.Unauthorized("缺少有效会话"))
		return
	}
	q, err := s.buildUsageQuery(r)
	if err != nil {
		writeError(w, err)
		return
	}
	// 汇总不分页：清掉分页字段，避免 store 实现把 LIMIT 应用到聚合上。
	q.Limit, q.Offset = 0, 0
	summary, err := s.Store.Usage().Summary(r.Context(), q)
	if err != nil {
		writeError(w, model.Internal(err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"summary":        summary,
		"from":           q.From,
		"to":             q.To,
		"micro_per_yuan": s.microPerYuan(),
		"cost_yuan":      microToYuan(summary.CostMicro),
	})
}

// buildUsageQuery 组装用量查询条件，强制注入当前用户。
func (s *Server) buildUsageQuery(r *http.Request) (model.UsageQuery, error) {
	p, ok := MustPrincipal(r.Context())
	if !ok || p.User == nil {
		return model.UsageQuery{}, model.Unauthorized("缺少有效会话")
	}
	page, err := parsePage(r)
	if err != nil {
		return model.UsageQuery{}, err
	}
	from, to, err := parseTimeRange(r)
	if err != nil {
		return model.UsageQuery{}, err
	}
	q := model.UsageQuery{
		UserID: &p.User.ID, // 硬绑定：不信任任何客户端传入的 user_id
		From:   from,
		To:     to,
		Limit:  page.Limit,
		Offset: page.Offset,
	}
	if raw := queryString(r, "token_id"); raw != "" {
		// token_id 既接受 UUID 也接受数字 ID；无论哪种，叠加 UserID 条件后都不会返回他人数据。
		var tid uint64
		if v, perr := parseUintSafe(raw); perr == nil {
			tid = v
		} else if tok, terr := s.Store.Tokens().GetByUUID(r.Context(), raw); terr == nil && tok != nil {
			// 对象级校验：他人令牌直接 403，避免通过用量接口探测令牌存在性。
			if tok.UserID != p.User.ID {
				return model.UsageQuery{}, model.Forbidden("无权查询该令牌的用量")
			}
			tid = tok.ID
		} else if isNotFound(terr) {
			return model.UsageQuery{}, model.NotFound("令牌不存在")
		} else if terr != nil {
			return model.UsageQuery{}, model.Internal(terr)
		}
		q.TokenID = &tid
	}
	if raw := queryString(r, "model"); raw != "" {
		slug := raw
		q.ModelSlug = &slug
	}
	switch strings.ToLower(queryString(r, "only_error")) {
	case "1", "true", "yes":
		q.OnlyError = true
	}
	return q, nil
}

// handlePricing GET /api/v1/pricing
// 返回按分组组织的当前生效价格（前端定价页与模型页共用）。
func (s *Server) handlePricing(w http.ResponseWriter, r *http.Request) {
	if !s.storeReady(w) {
		return
	}
	list, err := s.Store.Pricing().ListAll(r.Context())
	if err != nil {
		writeError(w, model.Internal(err))
		return
	}
	// 只保留每个 (model, group) 的最新生效价：ListAll 可能按 effective_from 返回多条历史。
	type key struct{ slug, group string }
	latest := map[key]model.ModelPricing{}
	for _, p := range list {
		k := key{p.ModelSlug, p.Group}
		if cur, ok := latest[k]; !ok || p.EffectiveFrom.After(cur.EffectiveFrom) {
			latest[k] = p
		}
	}
	groups := map[string][]model.ModelPricing{}
	for _, p := range latest {
		groups[p.Group] = append(groups[p.Group], p)
	}
	names := make([]string, 0, len(groups))
	for name := range groups {
		names = append(names, name)
	}
	sort.Strings(names)
	type groupBlock struct {
		Group  string               `json:"group"`
		Models []model.ModelPricing `json:"models"`
	}
	blocks := make([]groupBlock, 0, len(names))
	total := int64(0)
	for _, name := range names {
		models := groups[name]
		sort.Slice(models, func(i, j int) bool {
			if models[i].ModelSlug == models[j].ModelSlug {
				return models[i].EffectiveFrom.Before(models[j].EffectiveFrom)
			}
			return models[i].ModelSlug < models[j].ModelSlug
		})
		blocks = append(blocks, groupBlock{Group: name, Models: models})
		total += int64(len(models))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"data":           blocks,
		"total":          total,
		"groups":         names,
		"currency":       s.currency(),
		"micro_per_yuan": s.microPerYuan(),
		"unit_note":      "price_input/price_output 单位为「微元 / 1K tokens」，1 元 = 1,000,000 微元",
	})
}

// handleModels GET /api/v1/models
// 控制面模型列表：只返回 is_public=true 的目录项（营销页可直接复用）。
func (s *Server) handleModels(w http.ResponseWriter, r *http.Request) {
	if !s.catalogReady(w) {
		return
	}
	models, err := s.Catalog.ListModels(r.Context(), true)
	if err != nil {
		writeError(w, model.Internal(err))
		return
	}
	writeList(w, models, int64(len(models)))
}

// parseUintSafe 解析十进制 uint64（失败返回错误，不 panic）。
func parseUintSafe(raw string) (uint64, error) {
	var v uint64
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if c < '0' || c > '9' {
			return 0, model.BadRequest("数值非法")
		}
		v = v*10 + uint64(c-'0')
		if v > 1<<62 {
			return 0, model.BadRequest("数值超出范围")
		}
	}
	if raw == "" {
		return 0, model.BadRequest("数值为空")
	}
	return v, nil
}
