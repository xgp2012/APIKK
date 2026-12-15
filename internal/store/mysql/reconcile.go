package mysql

import (
	"context"
	"fmt"
	"time"

	"github.com/gatehub/gatehub/internal/model"
)

// 本文件提供对账需要的两个可选查询能力（不修改冻结的 store.Store / UsageRepo 接口）。
// internal/reconcile 通过类型断言探测：实现了就走高效路径，未实现则走兜底路径。

// HourlyTotals 返回 [from, to) 内 usage_hourly 的全站聚合。
//
// 冻结的 UsageRepo 只有按用户查询的 HourlyRange，无法直接做全站小时对比；
// 这里按 bucket_hour 范围聚合，可命中 uk_hourly 的唯一索引前缀，只扫描本轮涉及的小时。
func (s *Store) HourlyTotals(ctx context.Context, from, to time.Time) (model.UsageSummary, error) {
	if s == nil || s.db == nil {
		return model.UsageSummary{}, fmt.Errorf("store/mysql: Store 未初始化")
	}
	if !to.After(from) {
		return model.UsageSummary{}, nil
	}
	var sum model.UsageSummary
	err := s.db.QueryRowContext(ctx, `SELECT
			COALESCE(SUM(requests),0), COALESCE(SUM(prompt_tokens),0),
			COALESCE(SUM(completion_tokens),0),
			COALESCE(SUM(prompt_tokens) + SUM(completion_tokens),0),
			COALESCE(SUM(cost_micro),0), COALESCE(SUM(errors),0)
		FROM usage_hourly
		WHERE bucket_hour >= ? AND bucket_hour < ?`,
		from.UTC(), to.UTC()).Scan(
		&sum.Requests, &sum.PromptTokens, &sum.CompletionTokens, &sum.TotalTokens,
		&sum.CostMicro, &sum.Errors,
	)
	if err != nil {
		return model.UsageSummary{}, fmt.Errorf("store/mysql: 汇总小时聚合失败: %w", translateError(err))
	}
	return sum, nil
}

// CountNegativeBalanceUsers 统计余额为负且未注销的用户数（对账巡查指标）。
// 用户余额主线在 Redis 预扣与 DB 流水之间结算，允许短暂为负；这里只统计不修正。
func (s *Store) CountNegativeBalanceUsers(ctx context.Context) (int64, error) {
	if s == nil || s.db == nil {
		return 0, fmt.Errorf("store/mysql: Store 未初始化")
	}
	var n int64
	if err := s.db.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM users WHERE quota_available < 0 AND deleted_at IS NULL").Scan(&n); err != nil {
		return 0, fmt.Errorf("store/mysql: 统计负余额用户失败: %w", translateError(err))
	}
	return n, nil
}
