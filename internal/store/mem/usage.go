package mem

import (
	"context"
	"sort"
	"strings"
	"time"

	"github.com/gatehub/gatehub/internal/model"
	"github.com/gatehub/gatehub/internal/store"
)

// usageRepo 用量仓储的内存实现。
//
// 语义约定（与 MySQL 实现对齐）：
//   - BatchInsert 追加写入，ID 单调递增；单批不设上限（内存实现无 max_allowed_packet 约束）。
//   - Query 过滤 user/token/model/时间范围/仅错误，按 id DESC 排序后分页；
//     返回的总数是**过滤后**的总行数，与分页无关；默认 50 条 / 上限 500 条。
//   - Summary 复用同一过滤条件但不分页，聚合为 UsageSummary。
//   - 「错误」一律以 status_code >= 400 判定（与 MySQL 的 WHERE 条件一致）。
//   - HourlyUpsert 按 (bucket_hour, user, model) 合并累加；小时聚合表不存 total_tokens 列，
//     HourlyRange 用 prompt+completion 还原 TotalTokens。
type usageRepo struct {
	s *Store
}

var _ store.UsageRepo = (*usageRepo)(nil)

// BatchInsert 批量追加用量明细。
func (r *usageRepo) BatchInsert(ctx context.Context, logs []model.UsageLog) error {
	if len(logs) == 0 {
		return nil
	}
	s := r.s
	s.mu.Lock()
	defer s.mu.Unlock()

	s.usage = growUsage(s.usage, len(logs))
	for i := range logs {
		s.seqUsage++
		stored := cloneUsageLog(&logs[i])
		stored.ID = s.seqUsage
		stored.CreatedAt = s.stamp(stored.CreatedAt)
		s.usage = append(s.usage, stored)
	}
	return nil
}

// Query 明细分页查询。
func (r *usageRepo) Query(ctx context.Context, q model.UsageQuery) ([]model.UsageLog, int64, error) {
	s := r.s
	s.mu.RLock()
	defer s.mu.RUnlock()

	matched := make([]*model.UsageLog, 0, len(s.usage))
	for _, l := range s.usage {
		if matchUsage(l, q) {
			matched = append(matched, l)
		}
	}
	sortByIDDesc(matched, func(l *model.UsageLog) uint64 { return l.ID })

	total := int64(len(matched))
	limit, offset := page(q.Limit, q.Offset, 50, 500)
	rows := paginate(matched, limit, offset)
	out := make([]model.UsageLog, len(rows))
	for i, l := range rows {
		out[i] = *cloneUsageLog(l)
	}
	return out, total, nil
}

// Summary 聚合查询（requests/tokens/cost/errors）。
func (r *usageRepo) Summary(ctx context.Context, q model.UsageQuery) (model.UsageSummary, error) {
	s := r.s
	s.mu.RLock()
	defer s.mu.RUnlock()

	var sum model.UsageSummary
	for _, l := range s.usage {
		if !matchUsage(l, q) {
			continue
		}
		sum.Requests++
		sum.PromptTokens += int64(l.PromptTokens)
		sum.CompletionTokens += int64(l.CompletionTokens)
		sum.TotalTokens += int64(l.TotalTokens)
		sum.CostMicro += l.CostMicro
		if isErrorLog(l) {
			sum.Errors++
		}
	}
	return sum, nil
}

// HourlyUpsert 小时聚合合并写入。每条日志贡献一次请求，token/成本累加，
// status_code >= 400 计入 errors。bucket = created_at 截断到整点（UTC）。
func (r *usageRepo) HourlyUpsert(ctx context.Context, logs []model.UsageLog) error {
	if len(logs) == 0 {
		return nil
	}
	s := r.s
	s.mu.Lock()
	defer s.mu.Unlock()

	for i := range logs {
		l := &logs[i]
		key := hourlyKey{
			bucket: s.stamp(l.CreatedAt).Truncate(time.Hour),
			userID: l.UserID,
			model:  l.ModelSlug,
		}
		agg, ok := s.hourly[key]
		if !ok {
			agg = &model.UsageSummary{}
			s.hourly[key] = agg
		}
		agg.Requests++
		agg.PromptTokens += int64(l.PromptTokens)
		agg.CompletionTokens += int64(l.CompletionTokens)
		agg.CostMicro += l.CostMicro
		if isErrorLog(l) {
			agg.Errors++
		}
	}
	return nil
}

// HourlyRange 返回某用户 [from, to) 内的小时聚合，按 bucket 升序。
//
// UsageSummary 不含时间字段，因此返回的是「时间升序的小时序列」：
// 第 i 项对应首个有数据的小时之后的第 i 个桶；没有数据的小时不补零
// （与 MySQL 直接返回聚合行的行为一致）。TotalTokens 由 prompt+completion 还原。
func (r *usageRepo) HourlyRange(ctx context.Context, userID uint64, from, to time.Time) ([]model.UsageSummary, error) {
	if !to.After(from) {
		return nil, nil
	}
	s := r.s
	s.mu.RLock()
	defer s.mu.RUnlock()

	start := from.UTC().Truncate(time.Hour)
	end := to.UTC()

	byBucket := make(map[time.Time]*model.UsageSummary)
	buckets := make([]time.Time, 0, 24)
	for k, agg := range s.hourly {
		if k.userID != userID {
			continue
		}
		if k.bucket.Before(start) || !k.bucket.Before(end) {
			continue
		}
		cur, ok := byBucket[k.bucket]
		if !ok {
			cur = &model.UsageSummary{}
			byBucket[k.bucket] = cur
			buckets = append(buckets, k.bucket)
		}
		cur.Requests += agg.Requests
		cur.PromptTokens += agg.PromptTokens
		cur.CompletionTokens += agg.CompletionTokens
		cur.CostMicro += agg.CostMicro
		cur.Errors += agg.Errors
	}
	sort.Slice(buckets, func(i, j int) bool { return buckets[i].Before(buckets[j]) })

	out := make([]model.UsageSummary, len(buckets))
	for i, b := range buckets {
		sum := *byBucket[b]
		sum.TotalTokens = sum.PromptTokens + sum.CompletionTokens
		out[i] = sum
	}
	return out, nil
}

// Count 明细总行数（对账与压测用）。
func (r *usageRepo) Count(ctx context.Context) (int64, error) {
	s := r.s
	s.mu.RLock()
	defer s.mu.RUnlock()
	return int64(len(s.usage)), nil
}

// matchUsage 判断一条明细是否命中查询条件（口径与 MySQL 的 usageWhere 一致）。
func matchUsage(l *model.UsageLog, q model.UsageQuery) bool {
	if q.UserID != nil && l.UserID != *q.UserID {
		return false
	}
	if q.TokenID != nil && l.TokenID != *q.TokenID {
		return false
	}
	if slug := strings.TrimSpace(strPtrValue(q.ModelSlug)); slug != "" && l.ModelSlug != slug {
		return false
	}
	if q.From != nil && l.CreatedAt.Before(q.From.UTC()) {
		return false
	}
	if q.To != nil && !l.CreatedAt.Before(q.To.UTC()) {
		// To 为开区间：created_at < to。
		return false
	}
	if q.OnlyError && !isErrorLog(l) {
		return false
	}
	return true
}

// isErrorLog 判定错误请求：status_code >= 400（与 MySQL 的判定一致）。
func isErrorLog(l *model.UsageLog) bool {
	return l.StatusCode >= 400
}

// strPtrValue 安全解引用字符串指针（nil 返回空串）。
func strPtrValue(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// growUsage 预分配容量，降低批量追加时的多次扩容。
func growUsage(current []*model.UsageLog, extra int) []*model.UsageLog {
	if cap(current)-len(current) >= extra {
		return current
	}
	grown := make([]*model.UsageLog, len(current), len(current)+extra)
	copy(grown, current)
	return grown
}
