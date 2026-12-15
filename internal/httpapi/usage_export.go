package httpapi

// 用量导出：GET /api/v1/usage/export?from=&to=&model=&format=csv
//           GET /api/v1/admin/usage/export?user_id=&from=&to=&model=
//
// 设计要点：
//   - 分页拉取 + 流式写盘：单页 1000 行，最多 EXPORT_MAX_ROWS 行，内存恒定，不把全表读进切片；
//   - 强制 user 作用域：普通用户只能用自己（复用 buildUsageQuery 的硬绑定）；管理端可指定 user_id；
//   - CSV 注入防护：任何以 = + - @ TAB CR 开头的单元格前置单引号（Excel 公式注入，plan 14.8）；
//   - 明确告知截断：达到 MAX 行时在最后一行的 note 列写 truncated，并由 header 提示（前端也提示）。

import (
	"encoding/csv"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gatehub/gatehub/internal/model"
)

const (
	exportPageSize = 1000
	exportMaxRows  = 100000
)

// csvCell 防公式注入：以危险字符开头的单元格加前导单引号。
func csvCell(v string) string {
	if v == "" {
		return v
	}
	switch v[0] {
	case '=', '+', '-', '@', '\t', '\r':
		return "'" + v
	}
	return v
}

// handleUsageExport GET /api/v1/usage/export
func (s *Server) handleUsageExport(w http.ResponseWriter, r *http.Request) {
	if !s.storeReady(w) {
		return
	}
	q, err := s.buildUsageQuery(r)
	if err != nil {
		writeError(w, err)
		return
	}
	s.streamUsageCSV(w, r, q, "usage")
}

// handleAdminUsageExport GET /api/v1/admin/usage/export
// 管理端可跨用户导出；未指定 user_id 时导出全部（仍受行数上限约束）。
func (s *Server) handleAdminUsageExport(w http.ResponseWriter, r *http.Request) {
	if !s.storeReady(w) {
		return
	}
	page, err := parsePage(r)
	if err != nil {
		writeError(w, err)
		return
	}
	_ = page // 导出不分页，忽略 page/page_size（接受但不用，避免客户端 400）
	from, to, err := parseTimeRange(r)
	if err != nil {
		writeError(w, err)
		return
	}
	q := model.UsageQuery{From: from, To: to}
	if raw := strings.TrimSpace(queryString(r, "user_id")); raw != "" {
		v, perr := strconv.ParseUint(raw, 10, 64)
		if perr != nil {
			writeError(w, model.BadRequest("user_id 必须是数字").WithParam("user_id"))
			return
		}
		q.UserID = &v
	}
	if raw := strings.TrimSpace(queryString(r, "token_id")); raw != "" {
		if v, perr := strconv.ParseUint(raw, 10, 64); perr == nil {
			q.TokenID = &v
		}
	}
	if raw := strings.TrimSpace(queryString(r, "model")); raw != "" {
		q.ModelSlug = &raw
	}
	switch strings.ToLower(strings.TrimSpace(queryString(r, "only_error"))) {
	case "1", "true", "yes":
		q.OnlyError = true
	}
	s.streamUsageCSV(w, r, q, "admin_usage")
}

// streamUsageCSV 以流式方式写出 CSV。
func (s *Server) streamUsageCSV(w http.ResponseWriter, r *http.Request, q model.UsageQuery, name string) {
	filename := fmt.Sprintf("gatehub-%s-%s.csv", name, time.Now().UTC().Format("20060102-150405"))
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no") // 反代不缓冲，边查边下

	cw := csv.NewWriter(w)
	// BOM：让 Excel 正确识别 UTF-8 中文表头。
	_, _ = w.Write([]byte{0xEF, 0xBB, 0xBF})

	header := []string{
		"request_id", "user_id", "token_id", "model", "group", "is_stream",
		"prompt_tokens", "completion_tokens", "cache_read_tokens", "total_tokens",
		"cost_micro", "cost_yuan", "status_code", "error_code",
		"latency_ms", "ttft_ms", "client_ip", "created_at",
	}
	if err := cw.Write(header); err != nil {
		return
	}

	written := 0
	truncated := false
	offset := 0
	for {
		limit := exportPageSize
		if remain := exportMaxRows - written; remain < limit {
			limit = remain
		}
		if limit <= 0 {
			truncated = true
			break
		}
		batch := q
		batch.Limit, batch.Offset = limit, offset

		logs, _, err := s.Store.Usage().Query(r.Context(), batch)
		if err != nil {
			// 已开始写响应体：只能中断连接，由客户端感知不完整。写一条注释行便于排障。
			_, _ = w.Write([]byte("# error: " + csvCell(err.Error()) + "\n"))
			cw.Flush()
			return
		}
		for i := range logs {
			l := &logs[i]
			row := []string{
				csvCell(l.RequestID),
				strconv.FormatUint(l.UserID, 10),
				strconv.FormatUint(l.TokenID, 10),
				csvCell(l.ModelSlug),
				csvCell(l.Group),
				boolCell(l.IsStream),
				strconv.Itoa(l.PromptTokens),
				strconv.Itoa(l.CompletionTokens),
				strconv.Itoa(l.CacheReadTokens),
				strconv.Itoa(l.TotalTokens),
				strconv.FormatInt(l.CostMicro, 10),
				microToYuan(l.CostMicro),
				strconv.Itoa(l.StatusCode),
				csvCell(l.ErrorCode),
				strconv.Itoa(l.LatencyMS),
				strconv.Itoa(l.TTFTMS),
				csvCell(l.ClientIP),
				l.CreatedAt.UTC().Format(time.RFC3339),
			}
			if err := cw.Write(row); err != nil {
				return
			}
			written++
		}
		cw.Flush()
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		if len(logs) < limit {
			break
		}
		offset += len(logs)
		if written >= exportMaxRows {
			truncated = true
			break
		}
	}

	if truncated {
		_ = cw.Write([]string{"# truncated", "", "", "", "", "", "", "", "", "", "", "", "", "", "", "", "",
			fmt.Sprintf("超过 %d 行上限，请缩小时间范围", exportMaxRows)})
	}
	cw.Flush()
}

func boolCell(b bool) string {
	if b {
		return "true"
	}
	return "false"
}
