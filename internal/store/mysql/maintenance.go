package mysql

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"
	"time"
)

// 本文件实现 usage_logs 分区的日常维护（plan 6.3 / PROGRESS 的「月度分区维护」）。
//
// 策略：
//  1. 通过 information_schema.PARTITIONS 读取现有分区，幂等判断哪些月份已存在；
//  2. 用 ALTER TABLE ... REORGANIZE PARTITION pmax 把 MAXVALUE 段切成「下一个月分区 + pmax」，
//     逐月前推，补足到「当前月 + 2 个月」；
//  3. 仅删除形如 pYYYYMM 且早于保留窗口的历史分区，pmax 永不删除；
//     保留窗口为「最近 keepMonths 个月（含当前月）」。
//
// 安全约束：
//   - 分区名只来自本文件的 pYYYYMM 生成/校验，分区边界只来自 time.Time 计算，
//     不拼接任何外部输入；
//   - 不修改 store.Store 冻结接口，本方法只作为 *Store 的运维能力暴露。
const (
	// usagePartitionTable 分区表名。
	usagePartitionTable = "usage_logs"
	// usagePMaxPartition 兜底分区名（VALUES LESS THAN MAXVALUE）。
	usagePMaxPartition = "pmax"
	// usagePartitionMonthsAhead 需要预建的未来月数（不含当前月）。
	usagePartitionMonthsAhead = 2
	// partitionNameLayout 月分区 pYYYYMM 中的月份布局。
	partitionNameLayout = "200601"
	// partitionBoundaryLayout RANGE COLUMNS 分区边界的日期布局（下月 1 日）。
	partitionBoundaryLayout = "2006-01-02"
)

// usagePartitionListQuery 读取 usage_logs 的分区名（按定义顺序）。
// 未分区的表也会返回一行 PARTITION_NAME = NULL，调用方会过滤掉。
const usagePartitionListQuery = `SELECT PARTITION_NAME FROM information_schema.PARTITIONS
	WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = ?
	ORDER BY PARTITION_ORDINAL_POSITION`

// usagePartitionStep 是一次待执行的 pmax 切分：建成 pYYYYMM 后，其边界为下月 1 日。
type usagePartitionStep struct {
	name  string
	month time.Time
	upper time.Time
}

// usagePartitionPlan 是一轮分区维护的纯计算结果（不访问数据库，便于单测）。
type usagePartitionPlan struct {
	create []usagePartitionStep
	drop   []string
}

// MaintainUsagePartitions 补足 usage_logs 的未来月分区，并按 keepMonths 清理历史分区。
//
// 返回本次实际创建/删除的分区名（重跑时已存在的分区不会出现在 created 中，幂等）。
// keepMonths 为保留月数（含当前月）：worker 传入 3；<= 0 表示只建不删。
func (s *Store) MaintainUsagePartitions(ctx context.Context, keepMonths int) (created []string, dropped []string, err error) {
	if s == nil || s.db == nil {
		return nil, nil, fmt.Errorf("store/mysql: 分区维护需要已打开的 Store")
	}
	names, err := s.usagePartitionNames(ctx)
	if err != nil {
		return nil, nil, err
	}
	plan, err := planUsagePartitions(names, time.Now().UTC(), keepMonths)
	if err != nil {
		return nil, nil, err
	}

	// 先补建未来分区，再删历史分区：任何一步失败都保留已完成的结果，便于重跑。
	for _, step := range plan.create {
		stmt := fmt.Sprintf(`ALTER TABLE %s REORGANIZE PARTITION %s INTO (
			PARTITION %s VALUES LESS THAN ('%s'),
			PARTITION %s VALUES LESS THAN (MAXVALUE)
		)`, usagePartitionTable, usagePMaxPartition, step.name,
			step.upper.Format(partitionBoundaryLayout), usagePMaxPartition)
		if _, execErr := s.db.ExecContext(ctx, stmt); execErr != nil {
			return created, dropped, fmt.Errorf("store/mysql: 创建分区 %s 失败: %w",
				step.name, translateError(execErr))
		}
		created = append(created, step.name)
	}

	for _, name := range plan.drop {
		stmt := fmt.Sprintf("ALTER TABLE %s DROP PARTITION %s", usagePartitionTable, name)
		if _, execErr := s.db.ExecContext(ctx, stmt); execErr != nil {
			// 单个分区删除失败不阻断后续：保留首个错误，让 worker 记录后下轮重试。
			if err == nil {
				err = fmt.Errorf("store/mysql: 删除分区 %s 失败: %w", name, translateError(execErr))
			}
			continue
		}
		dropped = append(dropped, name)
	}
	return created, dropped, err
}

// usagePartitionNames 读取 usage_logs 的现有分区名。
func (s *Store) usagePartitionNames(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, usagePartitionListQuery, usagePartitionTable)
	if err != nil {
		return nil, fmt.Errorf("store/mysql: 读取 %s 分区列表失败: %w", usagePartitionTable, translateError(err))
	}
	defer rows.Close()

	names := make([]string, 0, 16)
	for rows.Next() {
		var name sql.NullString
		if err := rows.Scan(&name); err != nil {
			return nil, fmt.Errorf("store/mysql: 解析分区行失败: %w", err)
		}
		if name.Valid && strings.TrimSpace(name.String) != "" {
			names = append(names, name.String)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store/mysql: 遍历分区列表失败: %w", translateError(err))
	}
	return names, nil
}

// planUsagePartitions 根据现有分区名、基准时刻与保留月数计算待建/待删分区。
//
// 补建起点 = max(已有最大月 + 1, 保留窗口起点)：
//   - 已有最大月之后逐月前推，保证新数据总能落到命名正确的月分区；
//   - 早于保留窗口的月份不补建（其数据若仍在 pmax，会并入最老的保留分区，
//     随该分区到期一并删除），避免「刚建就删」的无效 DDL。
func planUsagePartitions(names []string, now time.Time, keepMonths int) (usagePartitionPlan, error) {
	var plan usagePartitionPlan
	if len(names) == 0 {
		return plan, fmt.Errorf("store/mysql: %s 表不存在或未分区", usagePartitionTable)
	}
	months, hasMax := usageMonthPartitions(names)
	if !hasMax {
		return plan, fmt.Errorf("store/mysql: %s 缺少 %s 分区，无法自动补分区",
			usagePartitionTable, usagePMaxPartition)
	}

	now = now.UTC()
	current := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	horizon := current.AddDate(0, usagePartitionMonthsAhead, 0)
	// 没有历史月分区（只有 pmax）时，从当前月开始补建。
	lastExisting := current.AddDate(0, -1, 0)
	if len(months) > 0 {
		lastExisting = months[len(months)-1].month
	}

	existing := make(map[string]bool, len(months))
	for _, m := range months {
		existing[m.name] = true
	}

	start := lastExisting.AddDate(0, 1, 0)
	if keepMonths > 0 {
		cutoff := current.AddDate(0, -(keepMonths - 1), 0)
		if start.Before(cutoff) {
			start = cutoff
		}
		// 历史分区清理：只收集解析成功的 pYYYYMM，pmax 不在 months 中，天然不会被删。
		for _, m := range months {
			if m.month.Before(cutoff) {
				plan.drop = append(plan.drop, m.name)
			}
		}
	}

	for month := start; !month.After(horizon); month = month.AddDate(0, 1, 0) {
		name := usagePartitionName(month)
		if existing[name] {
			continue // 幂等：已存在的分区直接跳过
		}
		plan.create = append(plan.create, usagePartitionStep{
			name:  name,
			month: month,
			upper: month.AddDate(0, 1, 0),
		})
	}
	return plan, nil
}

// usageMonthPartition 是解析后的月分区。
type usageMonthPartition struct {
	name  string
	month time.Time
}

// usageMonthPartitions 从分区名解析出 pYYYYMM 月分区（按月升序），并报告 pmax 是否存在。
// 其他形态的名字（例如人工创建的 p_before_2026）一律忽略，绝不参与 DROP。
func usageMonthPartitions(names []string) (out []usageMonthPartition, hasMax bool) {
	for _, name := range names {
		if name == usagePMaxPartition {
			hasMax = true
			continue
		}
		month, ok := parseUsagePartitionName(name)
		if !ok {
			continue
		}
		out = append(out, usageMonthPartition{name: name, month: month})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].month.Before(out[j].month) })
	return out, hasMax
}

// parseUsagePartitionName 严格解析 pYYYYMM（7 字符：p + 6 位数字，月份合法）。
func parseUsagePartitionName(name string) (time.Time, bool) {
	if len(name) != 7 || name[0] != 'p' {
		return time.Time{}, false
	}
	month, err := time.Parse(partitionNameLayout, name[1:])
	if err != nil {
		return time.Time{}, false
	}
	return time.Date(month.Year(), month.Month(), 1, 0, 0, 0, 0, time.UTC), true
}

// usagePartitionName 生成某月的分区名 pYYYYMM。
func usagePartitionName(month time.Time) string {
	return "p" + month.UTC().Format(partitionNameLayout)
}
