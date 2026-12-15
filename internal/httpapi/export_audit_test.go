package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/gatehub/gatehub/internal/model"
	"github.com/gatehub/gatehub/internal/store"
)

// ---- 测试替身：可过滤审计 + 固定用量 ----

type filterAuditRepo struct {
	store.AuditRepo
	rows    []model.AuditLog
	lastAct string
}

func (f *filterAuditRepo) Append(context.Context, *model.AuditLog) error { return nil }

func (f *filterAuditRepo) List(context.Context, int, int) ([]model.AuditLog, int64, error) {
	return f.rows, int64(len(f.rows)), nil
}

func (f *filterAuditRepo) ListFiltered(_ context.Context, action string, actorID *uint64, limit, offset int) ([]model.AuditLog, int64, error) {
	f.lastAct = action
	var out []model.AuditLog
	for _, r := range f.rows {
		if action != "" && r.Action != action {
			continue
		}
		if actorID != nil && (r.ActorID == nil || *r.ActorID != *actorID) {
			continue
		}
		out = append(out, r)
	}
	total := int64(len(out))
	if offset >= len(out) {
		return []model.AuditLog{}, total, nil
	}
	out = out[offset:]
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, total, nil
}

type csvUsageRepo struct {
	store.UsageRepo
	rows []model.UsageLog
}

func (c *csvUsageRepo) Query(_ context.Context, q model.UsageQuery) ([]model.UsageLog, int64, error) {
	start := q.Offset
	if start > len(c.rows) {
		start = len(c.rows)
	}
	end := len(c.rows)
	if q.Limit > 0 && start+q.Limit < end {
		end = start + q.Limit
	}
	page := c.rows[start:end]
	return page, int64(len(c.rows)), nil
}

func (c *csvUsageRepo) Summary(context.Context, model.UsageQuery) (model.UsageSummary, error) {
	return model.UsageSummary{}, nil
}

// newExportHandler 装配带自定义审计/用量仓储的 handler。
func newExportHandler(t *testing.T, audit store.AuditRepo, usage store.UsageRepo) (http.Handler, *fakeStore) {
	t.Helper()
	h, _, fs := newTestHandler(t)
	fs.audits = audit
	fs.usage = usage
	return h, fs
}

// ---------------------------------------------------------------- 审计日志

func TestAdminAuditLogsRequiresAdmin(t *testing.T) {
	h, fs := newExportHandler(t, &filterAuditRepo{}, &csvUsageRepo{})
	_ = fs
	rec := do(t, h, http.MethodGet, "/api/v1/admin/audit-logs", "", map[string]string{
		"Authorization": "Bearer tok-a", // 普通用户
	})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("普通用户访问审计日志应 403，实际 %d，body=%s", rec.Code, rec.Body.String())
	}
}

func TestAdminAuditLogsFilterAndShape(t *testing.T) {
	actor := uint64(3)
	repo := &filterAuditRepo{rows: []model.AuditLog{
		{ID: 3, Action: "admin.order_refund", ActorID: &actor},
		{ID: 2, Action: "order.close", ActorID: nil},
		{ID: 1, Action: "admin.order_refund", ActorID: &actor},
	}}
	h, _ := newExportHandler(t, repo, &csvUsageRepo{})

	rec := do(t, h, http.MethodGet, "/api/v1/admin/audit-logs?action=admin.order_refund&page_size=1", "", map[string]string{
		"Authorization": "Bearer tok-admin",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("期望 200，实际 %d，body=%s", rec.Code, rec.Body.String())
	}
	var body struct {
		Data     []map[string]any `json:"data"`
		Total    int64            `json:"total"`
		Page     int              `json:"page"`
		PageSize int              `json:"page_size"`
		Filtered bool             `json:"filtered"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("响应不是合法 JSON: %v，body=%s", err, rec.Body.String())
	}
	if repo.lastAct != "admin.order_refund" {
		t.Fatalf("action 未被透传给仓储，得到 %q", repo.lastAct)
	}
	if body.Total != 2 || len(body.Data) != 1 {
		t.Fatalf("期望 total=2 且本页 1 条，实际 total=%d len=%d", body.Total, len(body.Data))
	}
	if !body.Filtered {
		t.Fatal("具备过滤能力时应标记 filtered=true")
	}
	if body.Page != 1 || body.PageSize != 1 {
		t.Fatalf("分页回显错误 page=%d page_size=%d", body.Page, body.PageSize)
	}
}

func TestAdminAuditLogsSystemTaskActorNull(t *testing.T) {
	repo := &filterAuditRepo{rows: []model.AuditLog{
		{ID: 1, Action: "reconcile.usage_diff", ActorID: nil},
	}}
	h, _ := newExportHandler(t, repo, &csvUsageRepo{})
	rec := do(t, h, http.MethodGet, "/api/v1/admin/audit-logs?actor_id=3", "", map[string]string{
		"Authorization": "Bearer tok-admin",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("期望 200，实际 %d", rec.Code)
	}
	var body struct {
		Data  []map[string]any `json:"data"`
		Total int64            `json:"total"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("非法 JSON: %v", err)
	}
	if body.Total != 0 || len(body.Data) != 0 {
		t.Fatalf("actor_id=3 不应匹配系统任务（actor_id 为 NULL），实际 total=%d", body.Total)
	}
}

func TestAdminAuditLogsRejectsBadActorID(t *testing.T) {
	h, _ := newExportHandler(t, &filterAuditRepo{}, &csvUsageRepo{})
	rec := do(t, h, http.MethodGet, "/api/v1/admin/audit-logs?actor_id=root", "", map[string]string{
		"Authorization": "Bearer tok-admin",
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("非数字 actor_id 应 400，实际 %d", rec.Code)
	}
}

// ---------------------------------------------------------------- 用量导出

func TestUsageExportCSVShapeAndEscaping(t *testing.T) {
	now := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	usage := &csvUsageRepo{rows: []model.UsageLog{
		{
			RequestID: "req-1", UserID: 1, TokenID: 1, ModelSlug: "gpt-4o-mini", Group: "default",
			IsStream: true, PromptTokens: 10, CompletionTokens: 20, TotalTokens: 30,
			CostMicro: 1_500_000, StatusCode: 200, LatencyMS: 120, TTFTMS: 40,
			ClientIP: "1.2.3.4", CreatedAt: now,
		},
		{
			// 危险前缀：Excel 公式注入必须被前缀单引号中和。
			RequestID: "=cmd|' /c calc'!A0", UserID: 1, ModelSlug: "@SUM(A1)", Group: "+x",
			CostMicro: 0, StatusCode: 500, ErrorCode: "-2", CreatedAt: now,
		},
	}}
	h, _ := newExportHandler(t, &filterAuditRepo{}, usage)

	rec := do(t, h, http.MethodGet, "/api/v1/usage/export", "", map[string]string{
		"Authorization": "Bearer tok-a",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("期望 200，实际 %d，body=%s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/csv") {
		t.Fatalf("Content-Type 应为 text/csv，实际 %q", ct)
	}
	if cd := rec.Header().Get("Content-Disposition"); !strings.Contains(cd, "attachment") || !strings.Contains(cd, ".csv") {
		t.Fatalf("Content-Disposition 应声明 attachment 与 .csv，实际 %q", cd)
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("导出必须 no-store，实际 %q", rec.Header().Get("Cache-Control"))
	}

	raw := rec.Body.Bytes()
	if len(raw) < 3 || raw[0] != 0xEF || raw[1] != 0xBB || raw[2] != 0xBF {
		t.Fatal("CSV 应带 UTF-8 BOM（Excel 中文兼容）")
	}
	text := string(raw[3:])
	lines := strings.Split(strings.TrimRight(text, "\r\n"), "\n")
	for i := range lines {
		lines[i] = strings.TrimSuffix(lines[i], "\r")
	}
	if len(lines) != 3 {
		t.Fatalf("期望表头 + 2 行数据，实际 %d 行：%v", len(lines), lines)
	}
	if !strings.HasPrefix(lines[0], "request_id,user_id,token_id,model") {
		t.Fatalf("表头不符：%q", lines[0])
	}
	if !strings.Contains(lines[1], "req-1") || !strings.Contains(lines[1], ",1.50,") {
		t.Fatalf("首行数据不符（cost_yuan 应为 1.50）：%q", lines[1])
	}
	// encoding/csv 只在必要时加引号；这里断言「危险前缀已被单引号中和」。
	if !strings.Contains(lines[2], "'=cmd") {
		t.Fatalf("= 开头的单元格应加前导单引号：%q", lines[2])
	}
	if !strings.Contains(lines[2], "'@SUM(A1)") {
		t.Fatalf("@ 开头的单元格应被中和：%q", lines[2])
	}
	if !strings.Contains(lines[2], "'+x") {
		t.Fatalf("+ 开头的单元格应被中和：%q", lines[2])
	}
}

func TestAdminUsageExportScopesByUser(t *testing.T) {
	usage := &csvUsageRepo{rows: []model.UsageLog{
		{RequestID: "r1", UserID: 1, ModelSlug: "m", CostMicro: 1, CreatedAt: time.Now().UTC()},
	}}
	h, _ := newExportHandler(t, &filterAuditRepo{}, usage)

	// 普通用户不能走管理端导出。
	rec := do(t, h, http.MethodGet, "/api/v1/admin/usage/export", "", map[string]string{
		"Authorization": "Bearer tok-a",
	})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("普通用户访问管理端导出应 403，实际 %d", rec.Code)
	}

	rec = do(t, h, http.MethodGet, "/api/v1/admin/usage/export?user_id=abc", "", map[string]string{
		"Authorization": "Bearer tok-admin",
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("非数字 user_id 应 400，实际 %d", rec.Code)
	}

	rec = do(t, h, http.MethodGet, "/api/v1/admin/usage/export?user_id=1", "", map[string]string{
		"Authorization": "Bearer tok-admin",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("管理端导出应 200，实际 %d，body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "r1") {
		t.Fatalf("导出内容应包含数据行，body=%s", rec.Body.String())
	}
}
