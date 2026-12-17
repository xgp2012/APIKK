//go:build integration

package mysql

// 迁移与运维路径的集成测试（真实 MySQL）：
//   * usage_logs 按月分区的维护（MaintainUsagePartitions）
//   * 0004 迁移物化出的 usergroup:* 设置键（鉴权/计费/公开站点信息的唯一读取来源）
//
//	GATEHUB_TEST_DSN='gatehub:pass@tcp(127.0.0.1:3306)/gatehub_test?multiStatements=true' \
//	  go test -tags=integration ./internal/store/mysql -run 'TestIntegration(UsagePartitions|UserGroupSettings)'

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/gatehub/gatehub/internal/model"
)

// TestIntegrationUsagePartitions 分区维护在真实库上可执行且幂等。
func TestIntegrationUsagePartitions(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()

	created, dropped, err := st.MaintainUsagePartitions(ctx, 3)
	if err != nil {
		t.Fatalf("分区维护失败: %v", err)
	}
	t.Logf("首次维护：created=%v dropped=%v", created, dropped)

	// 至少应有「本月 + 未来 2 个月」的分区存在，否则插入会落到 p_max 以外的空档。
	var names []string
	rows, err := st.DB().QueryContext(ctx, `SELECT partition_name FROM information_schema.partitions
		WHERE table_schema = DATABASE() AND table_name = 'usage_logs' AND partition_name IS NOT NULL
		ORDER BY partition_name`)
	if err != nil {
		t.Fatalf("读取分区列表失败: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatalf("扫描分区名失败: %v", err)
		}
		names = append(names, n)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("遍历分区失败: %v", err)
	}
	if len(names) < 3 {
		t.Fatalf("分区数量不足（%d）：%v", len(names), names)
	}

	// 幂等：立刻再跑一次不应报错、不应重复建同名分区。
	created2, dropped2, err := st.MaintainUsagePartitions(ctx, 3)
	if err != nil {
		t.Fatalf("重复分区维护失败: %v", err)
	}
	if len(created2) != 0 || len(dropped2) != 0 {
		t.Fatalf("重复维护应无变化，实际 created=%v dropped=%v", created2, dropped2)
	}
}

// TestIntegrationUserGroupSettings 迁移必须把 user_groups 物化成 settings 的 usergroup:* 键。
//
// 这是真实 MySQL 环境暴露过的问题的回归护栏：鉴权/计费（auth.LoadUserGroup）与
// 公开站点信息（GET /api/v1/site）都只读这些键，键缺失会静默退化为 ratio 1.0、
// 分组折扣失效、站点分组列表为空，且没有任何报错。
func TestIntegrationUserGroupSettings(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()

	all, err := st.Settings().All(ctx)
	if err != nil {
		t.Fatalf("读取设置失败: %v", err)
	}
	found := 0
	for key, raw := range all {
		if !strings.HasPrefix(key, "usergroup:") {
			continue
		}
		var g model.UserGroup
		if err := json.Unmarshal([]byte(raw), &g); err != nil {
			t.Errorf("分组键 %s 不是合法的 UserGroup JSON（调用方会整行跳过）: %v", key, err)
			continue
		}
		if g.Name == "" {
			t.Errorf("分组键 %s 缺少 name", key)
		}
		if g.Ratio <= 0 {
			t.Errorf("分组键 %s 的 ratio 非法: %v", key, g.Ratio)
		}
		found++
	}
	if found < 4 {
		t.Fatalf("usergroup:* 设置键只有 %d 条（迁移 0004 未生效？）；实际键：%v", found, keysOf(all, "usergroup:"))
	}
	if _, ok := all["usergroup:default"]; !ok {
		t.Fatalf("缺少 default 分组键；实际键：%v", keysOf(all, "usergroup:"))
	}
}

// keysOf 返回按前缀过滤后的键名，便于失败时报出真实内容。
func keysOf(m map[string]string, prefix string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		if strings.HasPrefix(k, prefix) {
			out = append(out, k)
		}
	}
	return out
}
