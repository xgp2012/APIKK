package mysql

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/gatehub/gatehub/internal/model"
)

// holdRepo 额度预扣仓储。预扣是「事后结算」的兜底记录，热路径真正扣减在 Redis 里做。
type holdRepo struct{ db *sql.DB }

const holdColumns = `id, hold_id, user_id, token_id, amount_micro, state, expires_at, created_at`

// scanHold 把一行结果映射为 model.QuotaHold。
func scanHold(sc rowScanner) (*model.QuotaHold, error) {
	var (
		h         model.QuotaHold
		state     string
		expiresAt time.Time
		createdAt time.Time
	)
	if err := sc.Scan(&h.ID, &h.HoldID, &h.UserID, &h.TokenID, &h.AmountMicro, &state,
		&expiresAt, &createdAt); err != nil {
		return nil, translateError(err)
	}
	h.State = state
	h.ExpiresAt = expiresAt.UTC()
	h.CreatedAt = createdAt.UTC()
	return &h, nil
}

// Create 插入预扣记录（hold_id 唯一，天然幂等）。
func (r *holdRepo) Create(ctx context.Context, h *model.QuotaHold) error {
	if h == nil || h.HoldID == "" || h.UserID == 0 || h.TokenID == 0 {
		return fmt.Errorf("store/mysql: CreateHold 参数不完整")
	}
	state := h.State
	if state == "" {
		state = model.HoldStateHeld
	}
	expiresAt := timeIn(h.ExpiresAt)
	createdAt := timeIn(h.CreatedAt)
	h.State = state
	h.ExpiresAt = expiresAt
	h.CreatedAt = createdAt

	res, err := r.db.ExecContext(ctx, `INSERT INTO quota_holds
		(hold_id, user_id, token_id, amount_micro, state, expires_at, created_at)
		VALUES (?,?,?,?,?,?,?)`,
		h.HoldID, h.UserID, h.TokenID, h.AmountMicro, state, expiresAt, createdAt)
	if err != nil {
		return fmt.Errorf("store/mysql: 创建预扣失败: %w", translateError(err))
	}
	id, err := res.LastInsertId()
	if err != nil {
		return fmt.Errorf("store/mysql: 读取预扣自增 ID 失败: %w", err)
	}
	h.ID = uint64(id)
	return nil
}

// GetByHoldID 按 hold_id 取预扣记录。
func (r *holdRepo) GetByHoldID(ctx context.Context, holdID string) (*model.QuotaHold, error) {
	h, err := scanHold(r.db.QueryRowContext(ctx,
		"SELECT "+holdColumns+" FROM quota_holds WHERE hold_id = ?", holdID))
	if err != nil {
		if err == model.ErrNoRows {
			return nil, model.ErrNoRows
		}
		return nil, fmt.Errorf("store/mysql: 查询预扣失败: %w", err)
	}
	return h, nil
}

// UpdateState 推进预扣状态机 held → settled/released。
// 已终结的记录再次调用视为幂等成功（worker 重投不会报错），记录不存在返回 ErrNoRows。
func (r *holdRepo) UpdateState(ctx context.Context, holdID, state string, at time.Time) error {
	if holdID == "" || state == "" {
		return fmt.Errorf("store/mysql: UpdateHoldState 参数不完整")
	}
	res, err := r.db.ExecContext(ctx,
		"UPDATE quota_holds SET state = ?, expires_at = ? WHERE hold_id = ? AND state = ?",
		state, timeIn(at), holdID, model.HoldStateHeld)
	if err != nil {
		return fmt.Errorf("store/mysql: 更新预扣状态失败: %w", translateError(err))
	}
	if n, err := res.RowsAffected(); err == nil && n > 0 {
		return nil
	}
	var current string
	err = r.db.QueryRowContext(ctx, "SELECT state FROM quota_holds WHERE hold_id = ?", holdID).Scan(&current)
	if err != nil {
		if err == sql.ErrNoRows {
			return model.ErrNoRows
		}
		return fmt.Errorf("store/mysql: 读取预扣状态失败: %w", translateError(err))
	}
	if current == state {
		return nil
	}
	return model.Conflict(fmt.Sprintf("预扣状态不可回退（%s → %s）", current, state)).WithParam("state")
}

// ListExpired 扫描超时仍未结算的预扣（worker 定时释放，防进程崩溃泄漏额度）。
func (r *holdRepo) ListExpired(ctx context.Context, now time.Time, limit int) ([]model.QuotaHold, error) {
	limit, _ = page(limit, 0, 200, 1000)
	rows, err := r.db.QueryContext(ctx,
		"SELECT "+holdColumns+` FROM quota_holds
		 WHERE state = ? AND expires_at <= ?
		 ORDER BY expires_at ASC LIMIT ?`,
		model.HoldStateHeld, timeIn(now), limit)
	if err != nil {
		return nil, fmt.Errorf("store/mysql: 查询超时预扣失败: %w", translateError(err))
	}
	defer rows.Close()

	out := make([]model.QuotaHold, 0, limit)
	for rows.Next() {
		h, scanErr := scanHold(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("store/mysql: 解析预扣行失败: %w", scanErr)
		}
		out = append(out, *h)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store/mysql: 遍历超时预扣失败: %w", translateError(err))
	}
	return out, nil
}

// SumHeld 汇总当前仍处于预扣中的金额（对账三方校验之一）。
func (r *holdRepo) SumHeld(ctx context.Context) (int64, error) {
	var total int64
	if err := r.db.QueryRowContext(ctx,
		"SELECT COALESCE(SUM(amount_micro),0) FROM quota_holds WHERE state = ?",
		model.HoldStateHeld).Scan(&total); err != nil {
		return 0, fmt.Errorf("store/mysql: 汇总预扣金额失败: %w", translateError(err))
	}
	return total, nil
}
