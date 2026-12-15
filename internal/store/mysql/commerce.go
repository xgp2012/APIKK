package mysql

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/gatehub/gatehub/internal/model"
)

// redemptionRepo 卡密仓储。库中只存 sha256 哈希与前缀，明文仅导出时出现一次。
type redemptionRepo struct{ db *sql.DB }

const redemptionColumns = `id, code_hash, code_prefix, batch_no, credit_micro, status,
	used_by, used_at, expires_at, created_by, created_at`

// scanRedemption 把一行结果映射为 model.Redemption。
func scanRedemption(sc rowScanner) (*model.Redemption, error) {
	var (
		r         model.Redemption
		status    string
		usedBy    sql.NullInt64
		usedAt    sql.NullTime
		expiresAt sql.NullTime
		createdBy sql.NullInt64
		createdAt time.Time
	)
	err := sc.Scan(&r.ID, &r.CodeHash, &r.CodePrefix, &r.BatchNo, &r.CreditMicro, &status,
		&usedBy, &usedAt, &expiresAt, &createdBy, &createdAt)
	if err != nil {
		return nil, translateError(err)
	}
	r.Status = status
	if usedBy.Valid {
		v := uint64(usedBy.Int64)
		r.UsedBy = &v
	}
	if usedAt.Valid {
		v := usedAt.Time.UTC()
		r.UsedAt = &v
	}
	if expiresAt.Valid {
		v := expiresAt.Time.UTC()
		r.ExpiresAt = &v
	}
	if createdBy.Valid {
		v := uint64(createdBy.Int64)
		r.CreatedBy = &v
	}
	r.CreatedAt = createdAt.UTC()
	return &r, nil
}

// CreateBatch 批量生成卡密（单事务，每批最多 500 行）。
func (r *redemptionRepo) CreateBatch(ctx context.Context, items []model.Redemption) error {
	if len(items) == 0 {
		return nil
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store/mysql: 开启卡密事务失败: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	const cols = `code_hash, code_prefix, batch_no, credit_micro, status, used_by, used_at,
		expires_at, created_by, created_at`
	for start := 0; start < len(items); start += maxBatchRows {
		end := start + maxBatchRows
		if end > len(items) {
			end = len(items)
		}
		chunk := items[start:end]
		args := make([]any, 0, len(chunk)*10)
		for i := range chunk {
			it := &chunk[i]
			if it.CodeHash == "" || it.BatchNo == "" {
				return fmt.Errorf("store/mysql: 卡密缺少 code_hash/batch_no")
			}
			status := it.Status
			if status == "" {
				status = model.RedemptionUnused
			}
			args = append(args, it.CodeHash, it.CodePrefix, it.BatchNo, it.CreditMicro, status,
				nullableUint64(it.UsedBy), nullTime(it.UsedAt), nullTime(it.ExpiresAt),
				nullableUint64(it.CreatedBy), timeIn(it.CreatedAt))
		}
		query := "INSERT INTO redemptions (" + cols + ") VALUES " +
			strings.Repeat("(?,?,?,?,?,?,?,?,?,?),", len(chunk)-1) + "(?,?,?,?,?,?,?,?,?,?)"
		if _, err := tx.ExecContext(ctx, query, args...); err != nil {
			return fmt.Errorf("store/mysql: 写入卡密失败: %w", translateError(err))
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store/mysql: 提交卡密事务失败: %w", err)
	}
	return nil
}

// GetByCodeHash 按卡密哈希取记录（兑换时配合行级锁在业务层完成）。
func (r *redemptionRepo) GetByCodeHash(ctx context.Context, hash string) (*model.Redemption, error) {
	it, err := scanRedemption(r.db.QueryRowContext(ctx,
		"SELECT "+redemptionColumns+" FROM redemptions WHERE code_hash = ?", hash))
	if err != nil {
		if err == model.ErrNoRows {
			return nil, model.ErrNoRows
		}
		return nil, fmt.Errorf("store/mysql: 查询卡密失败: %w", err)
	}
	return it, nil
}

// Update 更新卡密状态与使用信息。状态机：used 之后不可回退（防已充值卡密二次使用），
// 迁移条件下推到 WHERE，多副本并发下不会出现「两个兑换都成功」。
func (r *redemptionRepo) Update(ctx context.Context, it *model.Redemption) error {
	if it == nil || it.ID == 0 {
		return fmt.Errorf("store/mysql: UpdateRedemption 参数不完整")
	}
	res, err := r.db.ExecContext(ctx, `UPDATE redemptions SET
			status = ?, used_by = ?, used_at = ?, expires_at = ?
		WHERE id = ? AND (status <> ? OR status = ?)`,
		it.Status, nullableUint64(it.UsedBy), nullTime(it.UsedAt), nullTime(it.ExpiresAt),
		it.ID, model.RedemptionUsed, it.Status)
	if err != nil {
		return fmt.Errorf("store/mysql: 更新卡密失败: %w", translateError(err))
	}
	if n, err := res.RowsAffected(); err == nil && n > 0 {
		return nil
	}
	var cur string
	switch err := r.db.QueryRowContext(ctx, "SELECT status FROM redemptions WHERE id = ?", it.ID).Scan(&cur); {
	case err == sql.ErrNoRows:
		return model.ErrNoRows
	case err != nil:
		return fmt.Errorf("store/mysql: 读取卡密状态失败: %w", translateError(err))
	}
	return model.Conflict(fmt.Sprintf("卡密已使用，状态不可从 %s 改为 %s", cur, it.Status)).WithParam("status")
}

// List 卡密列表（batchNo/status 为空表示不过滤），附带 total。
func (r *redemptionRepo) List(ctx context.Context, batchNo, status string, limit, offset int) ([]model.Redemption, int64, error) {
	conds := make([]string, 0, 2)
	args := make([]any, 0, 2)
	if batchNo != "" {
		conds = append(conds, "batch_no = ?")
		args = append(args, batchNo)
	}
	if status != "" {
		conds = append(conds, "status = ?")
		args = append(args, status)
	}
	where := ""
	if len(conds) > 0 {
		where = " WHERE " + strings.Join(conds, " AND ")
	}

	var total int64
	if err := r.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM redemptions"+where, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("store/mysql: 统计卡密失败: %w", translateError(err))
	}

	limit, offset = page(limit, offset, 50, 500)
	listArgs := append(append([]any{}, args...), limit, offset)
	rows, err := r.db.QueryContext(ctx,
		"SELECT "+redemptionColumns+" FROM redemptions"+where+" ORDER BY id DESC LIMIT ? OFFSET ?", listArgs...)
	if err != nil {
		return nil, 0, fmt.Errorf("store/mysql: 查询卡密列表失败: %w", translateError(err))
	}
	defer rows.Close()

	out := make([]model.Redemption, 0, limit)
	for rows.Next() {
		it, scanErr := scanRedemption(rows)
		if scanErr != nil {
			return nil, 0, fmt.Errorf("store/mysql: 解析卡密行失败: %w", scanErr)
		}
		out = append(out, *it)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("store/mysql: 遍历卡密列表失败: %w", translateError(err))
	}
	return out, total, nil
}

// ListExpired 扫描已过期但仍是 unused 的卡密（定时任务置 expired）。
func (r *redemptionRepo) ListExpired(ctx context.Context, now time.Time, limit int) ([]model.Redemption, error) {
	limit, _ = page(limit, 0, 200, 1000)
	rows, err := r.db.QueryContext(ctx,
		"SELECT "+redemptionColumns+` FROM redemptions
		 WHERE status = ? AND expires_at IS NOT NULL AND expires_at <= ?
		 ORDER BY expires_at ASC LIMIT ?`,
		model.RedemptionUnused, timeIn(now), limit)
	if err != nil {
		return nil, fmt.Errorf("store/mysql: 查询过期卡密失败: %w", translateError(err))
	}
	defer rows.Close()

	out := make([]model.Redemption, 0, limit)
	for rows.Next() {
		it, scanErr := scanRedemption(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("store/mysql: 解析过期卡密行失败: %w", scanErr)
		}
		out = append(out, *it)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store/mysql: 遍历过期卡密失败: %w", translateError(err))
	}
	return out, nil
}

// ---------------------------------------------------------------------------
// 佣金
// ---------------------------------------------------------------------------

// commissionRepo 两级分销佣金仓储。
type commissionRepo struct{ db *sql.DB }

const commissionColumns = `id, user_id, from_user_id, order_id, level, amount_micro, state,
	settled_at, created_at`

// scanCommission 把一行结果映射为 model.Commission。
func scanCommission(sc rowScanner) (*model.Commission, error) {
	var (
		c         model.Commission
		state     string
		settledAt sql.NullTime
		createdAt time.Time
	)
	if err := sc.Scan(&c.ID, &c.UserID, &c.FromUserID, &c.OrderID, &c.Level, &c.AmountMicro,
		&state, &settledAt, &createdAt); err != nil {
		return nil, translateError(err)
	}
	c.State = state
	if settledAt.Valid {
		v := settledAt.Time.UTC()
		c.SettledAt = &v
	}
	c.CreatedAt = createdAt.UTC()
	return &c, nil
}

// Create 写入佣金；(order_id, user_id, level) 唯一，重复回调返回 ErrDuplicate。
func (r *commissionRepo) Create(ctx context.Context, c *model.Commission) error {
	if c == nil || c.OrderID == 0 || c.UserID == 0 || c.Level == 0 {
		return fmt.Errorf("store/mysql: CreateCommission 参数不完整")
	}
	state := c.State
	if state == "" {
		state = model.CommissionPending
	}
	res, err := r.db.ExecContext(ctx, `INSERT INTO commissions
		(user_id, from_user_id, order_id, level, amount_micro, state, settled_at, created_at)
		VALUES (?,?,?,?,?,?,?,?)`,
		c.UserID, c.FromUserID, c.OrderID, c.Level, c.AmountMicro, state,
		nullTime(c.SettledAt), timeIn(c.CreatedAt))
	if err != nil {
		return fmt.Errorf("store/mysql: 创建佣金失败: %w", translateError(err))
	}
	id, err := res.LastInsertId()
	if err != nil {
		return fmt.Errorf("store/mysql: 读取佣金自增 ID 失败: %w", err)
	}
	c.ID = uint64(id)
	c.State = state
	return nil
}

// ListByUser 受益人佣金流水。
func (r *commissionRepo) ListByUser(ctx context.Context, userID uint64, limit, offset int) ([]model.Commission, int64, error) {
	return r.list(ctx, "user_id = ?", []any{userID}, limit, offset)
}

// ListByState 按状态列佣金（管理端待结算队列）。
func (r *commissionRepo) ListByState(ctx context.Context, state string, limit, offset int) ([]model.Commission, int64, error) {
	if state == "" {
		return r.list(ctx, "1 = 1", nil, limit, offset)
	}
	return r.list(ctx, "state = ?", []any{state}, limit, offset)
}

func (r *commissionRepo) list(ctx context.Context, cond string, args []any, limit, offset int) ([]model.Commission, int64, error) {
	var total int64
	if err := r.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM commissions WHERE "+cond, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("store/mysql: 统计佣金失败: %w", translateError(err))
	}

	limit, offset = page(limit, offset, 50, 500)
	listArgs := append(append([]any{}, args...), limit, offset)
	rows, err := r.db.QueryContext(ctx,
		"SELECT "+commissionColumns+" FROM commissions WHERE "+cond+" ORDER BY id DESC LIMIT ? OFFSET ?",
		listArgs...)
	if err != nil {
		return nil, 0, fmt.Errorf("store/mysql: 查询佣金失败: %w", translateError(err))
	}
	defer rows.Close()

	out := make([]model.Commission, 0, limit)
	for rows.Next() {
		c, scanErr := scanCommission(rows)
		if scanErr != nil {
			return nil, 0, fmt.Errorf("store/mysql: 解析佣金行失败: %w", scanErr)
		}
		out = append(out, *c)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("store/mysql: 遍历佣金失败: %w", translateError(err))
	}
	return out, total, nil
}

// UpdateState 推进佣金状态；置为 settled 时同时写 settled_at。
// 终态（settled/reversed）不可回退到 pending（与 store/mem 一致）。
func (r *commissionRepo) UpdateState(ctx context.Context, id uint64, state string, at time.Time) error {
	if id == 0 || state == "" {
		return fmt.Errorf("store/mysql: UpdateCommissionState 参数不完整")
	}
	var (
		res sql.Result
		err error
	)
	if state == model.CommissionSettled {
		res, err = r.db.ExecContext(ctx,
			"UPDATE commissions SET state = ?, settled_at = ? WHERE id = ? AND (state = ? OR state = ?)",
			state, timeIn(at), id, model.CommissionPending, state)
	} else {
		res, err = r.db.ExecContext(ctx,
			"UPDATE commissions SET state = ? WHERE id = ? AND (state = ? OR state = ?)",
			state, id, model.CommissionPending, state)
	}
	if err != nil {
		return fmt.Errorf("store/mysql: 更新佣金状态失败: %w", translateError(err))
	}
	if n, err := res.RowsAffected(); err == nil && n > 0 {
		return nil
	}
	var cur string
	switch err := r.db.QueryRowContext(ctx, "SELECT state FROM commissions WHERE id = ?", id).Scan(&cur); {
	case err == sql.ErrNoRows:
		return model.ErrNoRows
	case err != nil:
		return fmt.Errorf("store/mysql: 读取佣金状态失败: %w", translateError(err))
	}
	return model.Conflict(fmt.Sprintf("佣金状态不可从 %s 改为 %s", cur, state)).WithParam("state")
}

// SumByUser 汇总某用户已结算与待结算佣金。
func (r *commissionRepo) SumByUser(ctx context.Context, userID uint64) (settled int64, pending int64, err error) {
	err = r.db.QueryRowContext(ctx, `SELECT
			COALESCE(SUM(CASE WHEN state = ? THEN amount_micro ELSE 0 END),0),
			COALESCE(SUM(CASE WHEN state = ? THEN amount_micro ELSE 0 END),0)
		FROM commissions WHERE user_id = ?`,
		model.CommissionSettled, model.CommissionPending, userID).Scan(&settled, &pending)
	if err != nil {
		return 0, 0, fmt.Errorf("store/mysql: 汇总佣金失败: %w", translateError(err))
	}
	return settled, pending, nil
}

// ---------------------------------------------------------------------------
// 提现
// ---------------------------------------------------------------------------

// withdrawalRepo 提现申请仓储。
type withdrawalRepo struct{ db *sql.DB }

const withdrawalColumns = `id, user_id, amount_micro, method, account_info, status,
	reviewer_id, reviewed_at, created_at`

// scanWithdrawal 把一行结果映射为 model.Withdrawal。
func scanWithdrawal(sc rowScanner) (*model.Withdrawal, error) {
	var (
		w           model.Withdrawal
		accountInfo []byte
		status      string
		reviewerID  sql.NullInt64
		reviewedAt  sql.NullTime
		createdAt   time.Time
	)
	if err := sc.Scan(&w.ID, &w.UserID, &w.AmountMicro, &w.Method, &accountInfo, &status,
		&reviewerID, &reviewedAt, &createdAt); err != nil {
		return nil, translateError(err)
	}
	w.AccountInfo = string(accountInfo)
	w.Status = status
	if reviewerID.Valid {
		v := uint64(reviewerID.Int64)
		w.ReviewerID = &v
	}
	if reviewedAt.Valid {
		v := reviewedAt.Time.UTC()
		w.ReviewedAt = &v
	}
	w.CreatedAt = createdAt.UTC()
	return &w, nil
}

// Create 写入提现申请。
func (r *withdrawalRepo) Create(ctx context.Context, w *model.Withdrawal) error {
	if w == nil || w.UserID == 0 {
		return fmt.Errorf("store/mysql: CreateWithdrawal 参数不完整")
	}
	status := w.Status
	if status == "" {
		status = model.WithdrawalApplied
	}
	account := jsonValueIn(w.AccountInfo)
	res, err := r.db.ExecContext(ctx, `INSERT INTO withdrawals
		(user_id, amount_micro, method, account_info, status, reviewer_id, reviewed_at, created_at)
		VALUES (?,?,?,?,?,?,?,?)`,
		w.UserID, w.AmountMicro, w.Method, account, status, nullableUint64(w.ReviewerID),
		nullTime(w.ReviewedAt), timeIn(w.CreatedAt))
	if err != nil {
		return fmt.Errorf("store/mysql: 创建提现申请失败: %w", translateError(err))
	}
	id, err := res.LastInsertId()
	if err != nil {
		return fmt.Errorf("store/mysql: 读取提现自增 ID 失败: %w", err)
	}
	w.ID = uint64(id)
	w.Status = status
	return nil
}

// List 提现列表（userID 为 nil 表示全站），附带 total。
func (r *withdrawalRepo) List(ctx context.Context, userID *uint64, status string, limit, offset int) ([]model.Withdrawal, int64, error) {
	conds := make([]string, 0, 2)
	args := make([]any, 0, 2)
	if userID != nil {
		conds = append(conds, "user_id = ?")
		args = append(args, *userID)
	}
	if status != "" {
		conds = append(conds, "status = ?")
		args = append(args, status)
	}
	where := ""
	if len(conds) > 0 {
		where = " WHERE " + strings.Join(conds, " AND ")
	}

	var total int64
	if err := r.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM withdrawals"+where, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("store/mysql: 统计提现失败: %w", translateError(err))
	}

	limit, offset = page(limit, offset, 50, 500)
	listArgs := append(append([]any{}, args...), limit, offset)
	rows, err := r.db.QueryContext(ctx,
		"SELECT "+withdrawalColumns+" FROM withdrawals"+where+" ORDER BY id DESC LIMIT ? OFFSET ?", listArgs...)
	if err != nil {
		return nil, 0, fmt.Errorf("store/mysql: 查询提现列表失败: %w", translateError(err))
	}
	defer rows.Close()

	out := make([]model.Withdrawal, 0, limit)
	for rows.Next() {
		w, scanErr := scanWithdrawal(rows)
		if scanErr != nil {
			return nil, 0, fmt.Errorf("store/mysql: 解析提现行失败: %w", scanErr)
		}
		out = append(out, *w)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("store/mysql: 遍历提现失败: %w", translateError(err))
	}
	return out, total, nil
}

// withdrawalTransitions 提现状态机（与 store/mem 一致）：必须先审核（approved）才能打款。
var withdrawalTransitions = map[string]map[string]bool{
	model.WithdrawalApplied: {
		model.WithdrawalApproved: true,
		model.WithdrawalRejected: true,
	},
	model.WithdrawalApproved: {
		model.WithdrawalPaid:     true,
		model.WithdrawalRejected: true,
	},
}

// Update 更新提现审批状态，非法迁移（如 applied → paid）返回 conflict。
func (r *withdrawalRepo) Update(ctx context.Context, w *model.Withdrawal) error {
	if w == nil || w.ID == 0 {
		return fmt.Errorf("store/mysql: UpdateWithdrawal 参数不完整")
	}
	var cur string
	switch err := r.db.QueryRowContext(ctx, "SELECT status FROM withdrawals WHERE id = ?", w.ID).Scan(&cur); {
	case err == sql.ErrNoRows:
		return model.ErrNoRows
	case err != nil:
		return fmt.Errorf("store/mysql: 读取提现状态失败: %w", translateError(err))
	}
	if w.Status != "" && w.Status != cur && !withdrawalTransitions[cur][w.Status] {
		return model.Conflict(fmt.Sprintf("提现状态不能从 %s 变为 %s", cur, w.Status)).WithParam("status")
	}
	res, err := r.db.ExecContext(ctx, `UPDATE withdrawals SET
			status = ?, reviewer_id = ?, reviewed_at = ?, account_info = ?
		WHERE id = ?`,
		w.Status, nullableUint64(w.ReviewerID), nullTime(w.ReviewedAt),
		jsonValueIn(w.AccountInfo), w.ID)
	if err != nil {
		return fmt.Errorf("store/mysql: 更新提现失败: %w", translateError(err))
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return model.ErrNoRows
	}
	return nil
}

// ---------------------------------------------------------------------------
// 发票
// ---------------------------------------------------------------------------

// invoiceRepo 发票申请仓储。
type invoiceRepo struct{ db *sql.DB }

const invoiceColumns = `id, user_id, order_ids, title_type, title, tax_no, amount_micro,
	email, status, file_url, created_at`

// scanInvoice 把一行结果映射为 model.Invoice。
func scanInvoice(sc rowScanner) (*model.Invoice, error) {
	var (
		inv       model.Invoice
		orderIDs  []byte
		titleType string
		taxNo     sql.NullString
		status    string
		fileURL   sql.NullString
		createdAt time.Time
	)
	if err := sc.Scan(&inv.ID, &inv.UserID, &orderIDs, &titleType, &inv.Title, &taxNo,
		&inv.AmountMicro, &inv.Email, &status, &fileURL, &createdAt); err != nil {
		return nil, translateError(err)
	}
	inv.TitleType = titleType
	if len(orderIDs) > 0 {
		if err := json.Unmarshal(orderIDs, &inv.OrderIDs); err != nil {
			inv.OrderIDs = nil
		}
	}
	if taxNo.Valid {
		v := taxNo.String
		inv.TaxNo = &v
	}
	inv.Status = status
	if fileURL.Valid {
		v := fileURL.String
		inv.FileURL = &v
	}
	inv.CreatedAt = createdAt.UTC()
	return &inv, nil
}

// Create 写入发票申请。
func (r *invoiceRepo) Create(ctx context.Context, inv *model.Invoice) error {
	if inv == nil || inv.UserID == 0 {
		return fmt.Errorf("store/mysql: CreateInvoice 参数不完整")
	}
	status := inv.Status
	if status == "" {
		status = model.InvoiceApplied
	}
	orderIDs := jsonArrayIn(inv.OrderIDs)
	if orderIDs == nil {
		orderIDs = "[]"
	}
	res, err := r.db.ExecContext(ctx, `INSERT INTO invoices
		(user_id, order_ids, title_type, title, tax_no, amount_micro, email, status, file_url, created_at)
		VALUES (?,?,?,?,?,?,?,?,?,?)`,
		inv.UserID, orderIDs, inv.TitleType, inv.Title, nullString(inv.TaxNo), inv.AmountMicro,
		inv.Email, status, nullString(inv.FileURL), timeIn(inv.CreatedAt))
	if err != nil {
		return fmt.Errorf("store/mysql: 创建发票申请失败: %w", translateError(err))
	}
	id, err := res.LastInsertId()
	if err != nil {
		return fmt.Errorf("store/mysql: 读取发票自增 ID 失败: %w", err)
	}
	inv.ID = uint64(id)
	inv.Status = status
	return nil
}

// List 发票列表（userID 为 nil 表示全站），附带 total。
func (r *invoiceRepo) List(ctx context.Context, userID *uint64, status string, limit, offset int) ([]model.Invoice, int64, error) {
	conds := make([]string, 0, 2)
	args := make([]any, 0, 2)
	if userID != nil {
		conds = append(conds, "user_id = ?")
		args = append(args, *userID)
	}
	if status != "" {
		conds = append(conds, "status = ?")
		args = append(args, status)
	}
	where := ""
	if len(conds) > 0 {
		where = " WHERE " + strings.Join(conds, " AND ")
	}

	var total int64
	if err := r.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM invoices"+where, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("store/mysql: 统计发票失败: %w", translateError(err))
	}

	limit, offset = page(limit, offset, 50, 500)
	listArgs := append(append([]any{}, args...), limit, offset)
	rows, err := r.db.QueryContext(ctx,
		"SELECT "+invoiceColumns+" FROM invoices"+where+" ORDER BY id DESC LIMIT ? OFFSET ?", listArgs...)
	if err != nil {
		return nil, 0, fmt.Errorf("store/mysql: 查询发票列表失败: %w", translateError(err))
	}
	defer rows.Close()

	out := make([]model.Invoice, 0, limit)
	for rows.Next() {
		inv, scanErr := scanInvoice(rows)
		if scanErr != nil {
			return nil, 0, fmt.Errorf("store/mysql: 解析发票行失败: %w", scanErr)
		}
		out = append(out, *inv)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("store/mysql: 遍历发票失败: %w", translateError(err))
	}
	return out, total, nil
}

// invoiceTransitions 发票状态机（与 store/mem 一致）：applied → issuing|rejected；issuing → issued|rejected。
var invoiceTransitions = map[string]map[string]bool{
	model.InvoiceApplied: {
		model.InvoiceIssuing:  true,
		model.InvoiceRejected: true,
	},
	model.InvoiceIssuing: {
		model.InvoiceIssued:   true,
		model.InvoiceRejected: true,
	},
}

// Update 更新发票状态与文件地址，非法迁移（如 applied → issued）返回 conflict。
func (r *invoiceRepo) Update(ctx context.Context, inv *model.Invoice) error {
	if inv == nil || inv.ID == 0 {
		return fmt.Errorf("store/mysql: UpdateInvoice 参数不完整")
	}
	var cur string
	switch err := r.db.QueryRowContext(ctx, "SELECT status FROM invoices WHERE id = ?", inv.ID).Scan(&cur); {
	case err == sql.ErrNoRows:
		return model.ErrNoRows
	case err != nil:
		return fmt.Errorf("store/mysql: 读取发票状态失败: %w", translateError(err))
	}
	if inv.Status != "" && inv.Status != cur && !invoiceTransitions[cur][inv.Status] {
		return model.Conflict(fmt.Sprintf("发票状态不能从 %s 变为 %s", cur, inv.Status)).WithParam("status")
	}
	orderIDs := jsonArrayIn(inv.OrderIDs)
	if orderIDs == nil {
		orderIDs = "[]"
	}
	res, err := r.db.ExecContext(ctx, `UPDATE invoices SET
			order_ids = ?, title_type = ?, title = ?, tax_no = ?, amount_micro = ?,
			email = ?, status = ?, file_url = ?
		WHERE id = ?`,
		orderIDs, inv.TitleType, inv.Title, nullString(inv.TaxNo), inv.AmountMicro,
		inv.Email, inv.Status, nullString(inv.FileURL), inv.ID)
	if err != nil {
		return fmt.Errorf("store/mysql: 更新发票失败: %w", translateError(err))
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return model.ErrNoRows
	}
	return nil
}
