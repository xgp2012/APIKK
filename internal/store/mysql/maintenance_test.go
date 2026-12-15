package mysql

import (
	"testing"
	"time"
)

// 本文件是分区维护的纯函数单测：不依赖数据库，go test ./internal/store/mysql/ 可直接跑。
// DDL 本身需要真实 MySQL 才会执行，这里覆盖「补哪些月、删哪些月、幂等与异常」。

// partitionTestNow 固定基准时刻（UTC）。
var partitionTestNow = time.Date(2026, 12, 15, 3, 4, 5, 0, time.UTC)

// monthPartitionNames 生成 [from, from+count) 个月的 pYYYYMM 分区名。
func monthPartitionNames(from time.Time, count int) []string {
	out := make([]string, 0, count)
	for i := 0; i < count; i++ {
		out = append(out, usagePartitionName(from.AddDate(0, i, 0)))
	}
	return out
}

// appendPMax 追加兜底分区名。
func appendPMax(names ...string) []string {
	return append(names, usagePMaxPartition)
}

func TestParseUsagePartitionName(t *testing.T) {
	cases := []struct {
		name string
		ok   bool
	}{
		{"p202601", true},
		{"p202612", true},
		{"p202613", false}, // 月份非法
		{"p20261", false},  // 长度不足
		{"p2026011", false},
		{"pmax", false},
		{"P202601", false},
		{"202601", false},
		{"p2026_manual", false},
	}
	for _, tc := range cases {
		month, ok := parseUsagePartitionName(tc.name)
		if ok != tc.ok {
			t.Errorf("parseUsagePartitionName(%q) ok = %v，期望 %v", tc.name, ok, tc.ok)
		}
		if ok {
			if got := month.Format(partitionNameLayout); got != tc.name[1:] || month.Day() != 1 {
				t.Errorf("parseUsagePartitionName(%q) = %v，期望该月 1 日", tc.name, month)
			}
		}
	}

	if got := usagePartitionName(time.Date(2027, 2, 20, 0, 0, 0, 0, time.UTC)); got != "p202702" {
		t.Errorf("usagePartitionName = %q，期望 p202702", got)
	}
}

func TestUsageMonthPartitions(t *testing.T) {
	names := []string{
		"pmax", "p202602", "p2026_manual", "p202601", "p_before_2026",
	}
	months, hasMax := usageMonthPartitions(names)
	if !hasMax {
		t.Fatal("应识别出 pmax")
	}
	if len(months) != 2 {
		t.Fatalf("只应解析出 2 个 pYYYYMM，got %d: %+v", len(months), months)
	}
	if months[0].name != "p202601" || months[1].name != "p202602" {
		t.Fatalf("月分区应按月份升序: %+v", months)
	}
}

// TestPlanUsagePartitionsHealthy 已连续建到当前月时，只补未来 2 个月，并按 3 个月窗口删旧。
func TestPlanUsagePartitionsHealthy(t *testing.T) {
	names := appendPMax(append(monthPartitionNames(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), 12),
		"p2026_manual")...)

	plan, err := planUsagePartitions(names, partitionTestNow, 3)
	if err != nil {
		t.Fatalf("planUsagePartitions: %v", err)
	}
	if len(plan.create) != 2 || plan.create[0].name != "p202701" || plan.create[1].name != "p202702" {
		t.Fatalf("应补建 p202701/p202702，got %+v", plan.create)
	}
	if got := plan.create[0].upper.Format(partitionBoundaryLayout); got != "2027-02-01" {
		t.Fatalf("p202701 边界 = %q，期望 2027-02-01", got)
	}
	if got := plan.create[1].upper.Format(partitionBoundaryLayout); got != "2027-03-01" {
		t.Fatalf("p202702 边界 = %q，期望 2027-03-01", got)
	}

	// 保留 2026-10/11/12 三个月，删除更早的 p202601..p202609；人工分区名不得出现在 DROP 列表。
	if len(plan.drop) != 9 {
		t.Fatalf("应删除 9 个历史分区，got %d: %v", len(plan.drop), plan.drop)
	}
	if plan.drop[0] != "p202601" || plan.drop[8] != "p202609" {
		t.Fatalf("DROP 列表范围错误: %v", plan.drop)
	}
	for _, name := range plan.drop {
		if name == usagePMaxPartition || name == "p2026_manual" {
			t.Fatalf("DROP 列表不得包含 pmax/人工分区: %v", plan.drop)
		}
	}
}

// TestPlanUsagePartitionsIdempotent 已建好的未来分区不会重复出现在 create 中。
func TestPlanUsagePartitionsIdempotent(t *testing.T) {
	names := appendPMax(monthPartitionNames(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), 14)...)
	plan, err := planUsagePartitions(names, partitionTestNow, 3)
	if err != nil {
		t.Fatalf("planUsagePartitions: %v", err)
	}
	if len(plan.create) != 0 {
		t.Fatalf("分区已存在时不应创建，got %+v", plan.create)
	}
	if len(plan.drop) != 9 {
		t.Fatalf("保留窗口不受幂等影响，drop = %v", plan.drop)
	}
}

// TestPlanUsagePartitionsBackfill 长时间未维护时，补建起点被保留窗口夹紧，避免刚建就删。
func TestPlanUsagePartitionsBackfill(t *testing.T) {
	names := appendPMax("p202601")
	plan, err := planUsagePartitions(names, partitionTestNow, 3)
	if err != nil {
		t.Fatalf("planUsagePartitions: %v", err)
	}
	want := []string{"p202610", "p202611", "p202612", "p202701", "p202702"}
	if len(plan.create) != len(want) {
		t.Fatalf("create = %+v，期望 %v", plan.create, want)
	}
	for i, name := range want {
		if plan.create[i].name != name {
			t.Fatalf("create[%d] = %q，期望 %q", i, plan.create[i].name, name)
		}
	}
	if len(plan.drop) != 1 || plan.drop[0] != "p202601" {
		t.Fatalf("drop = %v，期望 [p202601]", plan.drop)
	}
}

// TestPlanUsagePartitionsNoRetention keepMonths<=0 时只建不删。
func TestPlanUsagePartitionsNoRetention(t *testing.T) {
	names := appendPMax(monthPartitionNames(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), 12)...)
	plan, err := planUsagePartitions(names, partitionTestNow, 0)
	if err != nil {
		t.Fatalf("planUsagePartitions: %v", err)
	}
	if len(plan.create) != 2 {
		t.Fatalf("create = %+v，期望 2 个", plan.create)
	}
	if len(plan.drop) != 0 {
		t.Fatalf("keepMonths<=0 不应删除分区，got %v", plan.drop)
	}
}

// TestPlanUsagePartitionsOnlyPMax 只有 pmax 时从当前月开始补建。
func TestPlanUsagePartitionsOnlyPMax(t *testing.T) {
	plan, err := planUsagePartitions([]string{usagePMaxPartition}, partitionTestNow, 3)
	if err != nil {
		t.Fatalf("planUsagePartitions: %v", err)
	}
	want := []string{"p202612", "p202701", "p202702"}
	if len(plan.create) != len(want) {
		t.Fatalf("create = %+v，期望 %v", plan.create, want)
	}
	for i, name := range want {
		if plan.create[i].name != name {
			t.Fatalf("create[%d] = %q，期望 %q", i, plan.create[i].name, name)
		}
	}
}

// TestPlanUsagePartitionsErrors 异常表结构必须明确报错，而不是静默跳过。
func TestPlanUsagePartitionsErrors(t *testing.T) {
	if _, err := planUsagePartitions(nil, partitionTestNow, 3); err == nil {
		t.Fatal("空分区列表（表不存在/未分区）应报错")
	}
	if _, err := planUsagePartitions([]string{"p202601"}, partitionTestNow, 3); err == nil {
		t.Fatal("缺少 pmax 应报错（无法 REORGANIZE）")
	}
}
