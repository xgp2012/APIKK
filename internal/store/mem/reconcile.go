package mem

import (
	"context"
	"fmt"
	"time"

	"github.com/gatehub/gatehub/internal/model"
)

// 本文件提供与 MySQL 实现对齐的对账可选能力（不修改冻结的 store.Store 接口）。
// internal/reconcile 通过类型断言探测；内存实现同样支持，保证 lite/本地开发也能跑对账。

// HourlyTotals 返回 [from, to) 内 usage_hourly 的全站聚合。
func (s *Store) HourlyTotals(ctx context.Context, from, to time.Time) (model.UsageSummary, error) {
	if s == nil {
		return model.UsageSummary{}, fmt.Errorf("store/mem: Store 未初始化")
	}
	if !to.After(from) {
		return model.UsageSummary{}, nil
	}
	start := from.UTC().Truncate(time.Hour)
	end := to.UTC()

	s.mu.RLock()
	defer s.mu.RUnlock()

	var sum model.UsageSummary
	for k, agg := range s.hourly {
		if k.bucket.Before(start) || !k.bucket.Before(end) {
			continue
		}
		sum.Requests += agg.Requests
		sum.PromptTokens += agg.PromptTokens
		sum.CompletionTokens += agg.CompletionTokens
		sum.CostMicro += agg.CostMicro
		sum.Errors += agg.Errors
	}
	// usage_hourly 不存 total_tokens 列，与 HourlyRange 一致由 prompt+completion 还原。
	sum.TotalTokens = sum.PromptTokens + sum.CompletionTokens
	return sum, nil
}

// CountNegativeBalanceUsers 统计余额为负且未注销的用户数（与 MySQL 口径一致）。
func (s *Store) CountNegativeBalanceUsers(ctx context.Context) (int64, error) {
	if s == nil {
		return 0, fmt.Errorf("store/mem: Store 未初始化")
	}
	s.mu.RLock()
	defer s.mu.RUnlock()

	var n int64
	for _, u := range s.users {
		if u.DeletedAt == nil && u.QuotaAvailable < 0 {
			n++
		}
	}
	return n, nil
}
