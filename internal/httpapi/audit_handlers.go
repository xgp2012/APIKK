package httpapi

// 审计日志查询：GET /api/v1/admin/audit-logs
//
// 审计表只追加（plan 14.7），管理面只读。store.AuditRepo 冻结在 List(limit, offset)，
// 因此按动作/操作者过滤走「可选能力」接口：实现存在就用，不存在则退化为全量分页并
// 在响应里标注 filtered=false，前端据此提示「筛选未生效」，绝不静默给出错误结果。

import (
	"context"
	"net/http"
	"strconv"
	"strings"

	"github.com/gatehub/gatehub/internal/model"
)

// auditFilteredLister 是 mem / mysql 审计仓储的可选扩展能力。
type auditFilteredLister interface {
	ListFiltered(ctx context.Context, action string, actorID *uint64, limit, offset int) ([]model.AuditLog, int64, error)
}

// handleAdminListAuditLogs GET /api/v1/admin/audit-logs?page=1&page_size=50&action=&actor_id=
func (s *Server) handleAdminListAuditLogs(w http.ResponseWriter, r *http.Request) {
	if !s.storeReady(w) {
		return
	}
	page, err := parsePage(r)
	if err != nil {
		writeError(w, err)
		return
	}

	action := strings.TrimSpace(queryString(r, "action"))
	var actorID *uint64
	if raw := strings.TrimSpace(queryString(r, "actor_id")); raw != "" {
		v, perr := strconv.ParseUint(raw, 10, 64)
		if perr != nil {
			writeError(w, model.BadRequest("actor_id 必须是数字").WithParam("actor_id"))
			return
		}
		actorID = &v
	}

	logs := s.Store.Audits()
	if lister, ok := logs.(auditFilteredLister); ok {
		list, total, lerr := lister.ListFiltered(r.Context(), action, actorID, page.Limit, page.Offset)
		if lerr != nil {
			writeError(w, model.Internal(lerr))
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"data":      nonNilAudits(list),
			"total":     total,
			"page":      page.Page,
			"page_size": page.Limit,
			"filtered":  true,
		})
		return
	}

	// 退化路径：仅支持全量倒序分页。带筛选条件时明确告知调用方筛选未生效。
	list, total, lerr := logs.List(r.Context(), page.Limit, page.Offset)
	if lerr != nil {
		writeError(w, model.Internal(lerr))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"data":      nonNilAudits(list),
		"total":     total,
		"page":      page.Page,
		"page_size": page.Limit,
		"filtered":  action == "" && actorID == nil,
	})
}

// nonNilAudits 保证 JSON 里是 [] 而不是 null，前端无需判空。
func nonNilAudits(in []model.AuditLog) []model.AuditLog {
	if in == nil {
		return []model.AuditLog{}
	}
	return in
}
