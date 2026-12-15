package mem

import (
	"context"
	"testing"
	"time"

	"github.com/gatehub/gatehub/internal/config"
	"github.com/gatehub/gatehub/internal/model"
)

// TestHourlyTotals 覆盖 reconcile 依赖的全局小时聚合读取（跨用户求和、窗口裁剪）。
func TestHourlyTotals(t *testing.T) {
	ctx := context.Background()
	st, err := Open(ctx, config.Default())
	if err != nil {
		t.Fatalf("打开 mem store 失败: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	base := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	logs := []model.UsageLog{
		{UserID: 1, ModelSlug: "m1", PromptTokens: 10, CompletionTokens: 5, CostMicro: 1_000, StatusCode: 200, CreatedAt: base.Add(5 * time.Minute)},
		{UserID: 2, ModelSlug: "m1", PromptTokens: 20, CompletionTokens: 6, CostMicro: 2_000, StatusCode: 500, CreatedAt: base.Add(30 * time.Minute)},
		// 窗口外（下一个小时），不得计入。
		{UserID: 1, ModelSlug: "m2", PromptTokens: 40, CompletionTokens: 4, CostMicro: 9_000, StatusCode: 200, CreatedAt: base.Add(2 * time.Hour)},
	}
	if err := st.Usage().HourlyUpsert(ctx, logs); err != nil {
		t.Fatalf("HourlyUpsert: %v", err)
	}

	// 先测下一个小时（窗口外那条），确保时间边界确实生效。
	outside, err := st.HourlyTotals(ctx, base.Add(2*time.Hour), base.Add(3*time.Hour))
	if err != nil {
		t.Fatalf("HourlyTotals(窗口外): %v", err)
	}
	if outside.CostMicro != 9_000 || outside.Requests != 1 {
		t.Fatalf("窗口外聚合错误: %+v", outside)
	}

	sum, err := st.HourlyTotals(ctx, base, base.Add(time.Hour))
	if err != nil {
		t.Fatalf("HourlyTotals: %v", err)
	}
	if sum.CostMicro != 3_000 {
		t.Fatalf("CostMicro = %d，期望 3000", sum.CostMicro)
	}
	if sum.Requests != 2 {
		t.Fatalf("Requests = %d，期望 2", sum.Requests)
	}
	if sum.PromptTokens != 30 || sum.CompletionTokens != 11 || sum.TotalTokens != 41 {
		t.Fatalf("token 聚合错误: %+v", sum)
	}
	if sum.Errors != 1 {
		t.Fatalf("Errors = %d，期望 1（status_code>=400）", sum.Errors)
	}

	// 空窗口返回全零，不得报错。
	empty, err := st.HourlyTotals(ctx, base.Add(-2*time.Hour), base.Add(-time.Hour))
	if err != nil {
		t.Fatalf("HourlyTotals(空窗口): %v", err)
	}
	if empty != (model.UsageSummary{}) {
		t.Fatalf("空窗口应返回零值，got %+v", empty)
	}
}

// TestCountNegativeBalanceUsers 负余额统计：只计未注销用户，且随额度变化实时反映。
func TestCountNegativeBalanceUsers(t *testing.T) {
	ctx := context.Background()
	st, err := Open(ctx, config.Default())
	if err != nil {
		t.Fatalf("打开 mem store 失败: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	root, err := st.Users().GetByUsername(ctx, rootUsername)
	if err != nil {
		t.Fatalf("读取 root 用户: %v", err)
	}
	if n, err := st.CountNegativeBalanceUsers(ctx); err != nil || n != 0 {
		t.Fatalf("初始负余额用户 = %d, %v；期望 0", n, err)
	}

	// 扣成负数：余额 -1。
	if _, err := st.Users().AddQuota(ctx, root.ID, -root.QuotaAvailable-1); err != nil {
		t.Fatalf("AddQuota: %v", err)
	}
	if n, err := st.CountNegativeBalanceUsers(ctx); err != nil || n != 1 {
		t.Fatalf("负余额用户 = %d, %v；期望 1", n, err)
	}

	// 注销后不再计入（与 MySQL 的 deleted_at IS NULL 口径一致）。
	if err := st.Users().SoftDelete(ctx, root.ID, time.Now().UTC()); err != nil {
		t.Fatalf("SoftDelete: %v", err)
	}
	if n, err := st.CountNegativeBalanceUsers(ctx); err != nil || n != 0 {
		t.Fatalf("注销后负余额用户 = %d, %v；期望 0", n, err)
	}
}
