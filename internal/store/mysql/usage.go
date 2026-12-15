package mysql

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/gatehub/gatehub/internal/model"
)

// usageRepo 用量明细与小时聚合。
// usage_logs 是分区表（按 created_at 月分区），只由 worker 批量写入；查询一律带时间条件，
// 以便优化器做分区裁剪。
type usageRepo struct{ db *sql.DB }

const usageLogColumns = `id, request_id, user_id, token_id, channel_id, model_slug, group_name,
	is_stream, prompt_tokens, completion_tokens, cache_read_tokens, total_tokens, cost_micro,
	upstream_cost_micro, ratio_applied, usage_estimated, status_code, error_code,
	latency_ms, ttft_ms, upstream_ms, client_ip, created_at`

// usageInsertColumns 与 usageInsertArgs 的顺序必须严格一致。
const usageInsertColumns = `request_id, user_id, token_id, channel_id, model_slug, group_name,
	is_stream, prompt_tokens, completion_tokens, cache_read_tokens, total_tokens, cost_micro,
	upstream_cost_micro, ratio_applied, usage_estimated, status_code, error_code,
	latency_ms, ttft_ms, upstream_ms, client_ip, created_at`

// usageInsertFieldCount 单行占位符个数。
const usageInsertFieldCount = 22

// scanUsageLog 把一行结果映射为 model.UsageLog。
func scanUsageLog(sc rowScanner) (*model.UsageLog, error) {
	var (
		l         model.UsageLog
		channelID sql.NullInt64
		isStream  bool
		estimated bool
		ratio     float64
		errorCode sql.NullString
		clientIP  []byte
		createdAt time.Time
	)
	err := sc.Scan(
		&l.ID, &l.RequestID, &l.UserID, &l.TokenID, &channelID, &l.ModelSlug, &l.Group,
		&isStream, &l.PromptTokens, &l.CompletionTokens, &l.CacheReadTokens, &l.TotalTokens,
		&l.CostMicro, &l.UpstreamCostMicro, &ratio, &estimated, &l.StatusCode, &errorCode,
		&l.LatencyMS, &l.TTFTMS, &l.UpstreamMS, &clientIP, &createdAt,
	)
	if err != nil {
		return nil, translateError(err)
	}
	if channelID.Valid {
		v := uint64(channelID.Int64)
		l.ChannelID = &v
	}
	l.IsStream = isStream
	l.RatioApplied = ratio
	l.UsageEstimated = estimated
	if errorCode.Valid {
		l.ErrorCode = errorCode.String
	}
	l.ClientIP = varbinaryIPOut(clientIP)
	l.CreatedAt = createdAt.UTC()
	return &l, nil
}

// BatchInsert 多值 INSERT 批量落库，每批最多 maxBatchRows（500）行。
// 分批而不是单条超大语句：避免单语句超过 max_allowed_packet，也避免长事务放大锁与 undo。
func (r *usageRepo) BatchInsert(ctx context.Context, logs []model.UsageLog) error {
	if len(logs) == 0 {
		return nil
	}
	rowPlaceholder := "(" + placeholders(usageInsertFieldCount) + ")"
	for start := 0; start < len(logs); start += maxBatchRows {
		end := start + maxBatchRows
		if end > len(logs) {
			end = len(logs)
		}
		chunk := logs[start:end]
		args := make([]any, 0, len(chunk)*usageInsertFieldCount)
		for i := range chunk {
			l := &chunk[i]
			args = append(args,
				l.RequestID, l.UserID, l.TokenID, nullableUint64(l.ChannelID), l.ModelSlug, l.Group,
				l.IsStream, l.PromptTokens, l.CompletionTokens, l.CacheReadTokens, l.TotalTokens,
				l.CostMicro, l.UpstreamCostMicro, ratioDecimal(l.RatioApplied), l.UsageEstimated,
				l.StatusCode, emptyAsNull(l.ErrorCode), l.LatencyMS, l.TTFTMS, l.UpstreamMS,
				varbinaryIPIn(l.ClientIP), timeIn(l.CreatedAt),
			)
		}
		query := "INSERT INTO usage_logs (" + usageInsertColumns + ") VALUES " +
			strings.Repeat(rowPlaceholder+",", len(chunk)-1) + rowPlaceholder
		if _, err := r.db.ExecContext(ctx, query, args...); err != nil {
			return fmt.Errorf("store/mysql: 批量写入用量明细失败: %w", translateError(err))
		}
	}
	return nil
}

// usageWhere 把 UsageQuery 翻译成 WHERE 子句与参数（Query 与 Summary 共用，保证口径一致）。
func usageWhere(q model.UsageQuery) (string, []any) {
	conds := make([]string, 0, 6)
	args := make([]any, 0, 6)
	if q.UserID != nil {
		conds = append(conds, "user_id = ?")
		args = append(args, *q.UserID)
	}
	if q.TokenID != nil {
		conds = append(conds, "token_id = ?")
		args = append(args, *q.TokenID)
	}
	if q.ModelSlug != nil && strings.TrimSpace(*q.ModelSlug) != "" {
		conds = append(conds, "model_slug = ?")
		args = append(args, *q.ModelSlug)
	}
	if q.From != nil {
		conds = append(conds, "created_at >= ?")
		args = append(args, q.From.UTC())
	}
	if q.To != nil {
		// 上界取开区间：后台筛选「到某天」由调用方传次日 0 点，避免毫秒边界漏单。
		conds = append(conds, "created_at < ?")
		args = append(args, q.To.UTC())
	}
	if q.OnlyError {
		conds = append(conds, "status_code >= 400")
	}
	if len(conds) == 0 {
		return "", args
	}
	return " WHERE " + strings.Join(conds, " AND "), args
}

// Query 分页查询用量明细，附带同条件 total。
func (r *usageRepo) Query(ctx context.Context, q model.UsageQuery) ([]model.UsageLog, int64, error) {
	where, args := usageWhere(q)

	var total int64
	if err := r.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM usage_logs"+where, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("store/mysql: 统计用量明细失败: %w", translateError(err))
	}

	limit, offset := page(q.Limit, q.Offset, 50, 500)
	listArgs := append(append([]any{}, args...), limit, offset)
	rows, err := r.db.QueryContext(ctx,
		"SELECT "+usageLogColumns+" FROM usage_logs"+where+" ORDER BY created_at DESC, id DESC LIMIT ? OFFSET ?",
		listArgs...)
	if err != nil {
		return nil, 0, fmt.Errorf("store/mysql: 查询用量明细失败: %w", translateError(err))
	}
	defer rows.Close()

	out := make([]model.UsageLog, 0, limit)
	for rows.Next() {
		l, scanErr := scanUsageLog(rows)
		if scanErr != nil {
			return nil, 0, fmt.Errorf("store/mysql: 解析用量明细行失败: %w", scanErr)
		}
		out = append(out, *l)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("store/mysql: 遍历用量明细失败: %w", translateError(err))
	}
	return out, total, nil
}

// Summary 汇总用量：请求数、输入/输出/总 token、金额、错误数。
func (r *usageRepo) Summary(ctx context.Context, q model.UsageQuery) (model.UsageSummary, error) {
	where, args := usageWhere(q)
	var s model.UsageSummary
	query := `SELECT COUNT(*),
			COALESCE(SUM(prompt_tokens),0), COALESCE(SUM(completion_tokens),0),
			COALESCE(SUM(total_tokens),0), COALESCE(SUM(cost_micro),0),
			COALESCE(SUM(CASE WHEN status_code >= 400 THEN 1 ELSE 0 END),0)
		FROM usage_logs` + where
	if err := r.db.QueryRowContext(ctx, query, args...).Scan(
		&s.Requests, &s.PromptTokens, &s.CompletionTokens, &s.TotalTokens, &s.CostMicro, &s.Errors,
	); err != nil {
		return model.UsageSummary{}, fmt.Errorf("store/mysql: 汇总用量失败: %w", translateError(err))
	}
	return s, nil
}

// hourlyRow 小时聚合的一行。
type hourlyRow struct {
	bucket           time.Time
	userID           uint64
	modelSlug        string
	requests         int64
	promptTokens     int64
	completionTokens int64
	costMicro        int64
	errors           int64
}

// HourlyUpsert 把明细在内存里按 (小时, 用户, 模型) 聚合后批量 upsert。
// 使用 INSERT ... ON DUPLICATE KEY UPDATE x = x + VALUES(x) —— MySQL 8.0 与 MariaDB 10.11
// 都支持的写法（8.0.20 起标记弃用但可用；不用 AS new 别名以保证 MariaDB 兼容）。
func (r *usageRepo) HourlyUpsert(ctx context.Context, logs []model.UsageLog) error {
	if len(logs) == 0 {
		return nil
	}
	agg := make(map[hourlyKey]*hourlyRow, len(logs))
	order := make([]hourlyKey, 0, len(logs))
	for _, l := range logs {
		k := hourlyKey{bucket: l.CreatedAt.UTC().Truncate(time.Hour), userID: l.UserID, modelSlug: l.ModelSlug}
		row, ok := agg[k]
		if !ok {
			row = &hourlyRow{bucket: k.bucket, userID: k.userID, modelSlug: k.modelSlug}
			agg[k] = row
			order = append(order, k)
		}
		row.requests++
		row.promptTokens += int64(l.PromptTokens)
		row.completionTokens += int64(l.CompletionTokens)
		row.costMicro += l.CostMicro
		if l.StatusCode >= 400 {
			row.errors++
		}
	}

	for start := 0; start < len(order); start += maxBatchRows {
		end := start + maxBatchRows
		if end > len(order) {
			end = len(order)
		}
		chunk := order[start:end]
		args := make([]any, 0, len(chunk)*8)
		for _, k := range chunk {
			row := agg[k]
			args = append(args, row.bucket, row.userID, row.modelSlug,
				row.requests, row.promptTokens, row.completionTokens, row.costMicro, row.errors)
		}
		query := `INSERT INTO usage_hourly
			(bucket_hour, user_id, model_slug, requests, prompt_tokens, completion_tokens, cost_micro, errors)
			VALUES ` + strings.Repeat("(?,?,?,?,?,?,?,?),", len(chunk)-1) + `(?,?,?,?,?,?,?,?)
			ON DUPLICATE KEY UPDATE
				requests = requests + VALUES(requests),
				prompt_tokens = prompt_tokens + VALUES(prompt_tokens),
				completion_tokens = completion_tokens + VALUES(completion_tokens),
				cost_micro = cost_micro + VALUES(cost_micro),
				errors = errors + VALUES(errors)`
		if _, err := r.db.ExecContext(ctx, query, args...); err != nil {
			return fmt.Errorf("store/mysql: 写入小时聚合失败: %w", translateError(err))
		}
	}
	return nil
}

// hourlyKey 是内存聚合的分组键。
type hourlyKey struct {
	bucket    time.Time
	userID    uint64
	modelSlug string
}

// HourlyRange 返回某用户 [from, to) 的小时聚合，按小时升序，每个元素是一小时的汇总。
func (r *usageRepo) HourlyRange(ctx context.Context, userID uint64, from, to time.Time) ([]model.UsageSummary, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT
			COALESCE(SUM(requests),0), COALESCE(SUM(prompt_tokens),0),
			COALESCE(SUM(completion_tokens),0),
			COALESCE(SUM(prompt_tokens) + SUM(completion_tokens),0),
			COALESCE(SUM(cost_micro),0), COALESCE(SUM(errors),0)
		FROM usage_hourly
		WHERE user_id = ? AND bucket_hour >= ? AND bucket_hour < ?
		GROUP BY bucket_hour
		ORDER BY bucket_hour ASC`,
		userID, from.UTC(), to.UTC())
	if err != nil {
		return nil, fmt.Errorf("store/mysql: 查询小时聚合失败: %w", translateError(err))
	}
	defer rows.Close()

	out := make([]model.UsageSummary, 0, 24)
	for rows.Next() {
		var s model.UsageSummary
		if err := rows.Scan(&s.Requests, &s.PromptTokens, &s.CompletionTokens, &s.TotalTokens,
			&s.CostMicro, &s.Errors); err != nil {
			return nil, fmt.Errorf("store/mysql: 解析小时聚合行失败: %w", translateError(err))
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store/mysql: 遍历小时聚合失败: %w", translateError(err))
	}
	return out, nil
}

// Count 返回明细总行数（运维校验 / 升级前后行数比对用；会扫描全部分区，避免在热路径调用）。
func (r *usageRepo) Count(ctx context.Context) (int64, error) {
	var n int64
	if err := r.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM usage_logs").Scan(&n); err != nil {
		return 0, fmt.Errorf("store/mysql: 统计明细行数失败: %w", translateError(err))
	}
	return n, nil
}
