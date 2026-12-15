package mysql

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/gatehub/gatehub/internal/model"
)

// orderRepo 订单仓储。金额全部为微元整数；状态机由 payment 层推进，本层只做持久化。
type orderRepo struct{ db *sql.DB }

const orderColumns = `id, order_no, user_id, kind, amount_micro, credit_micro, pay_method,
	provider, provider_trade_no, status, client_ip, paid_at, closed_at, remark, raw_notify,
	created_at, updated_at`

// scanOrder 把一行结果映射为 model.Order。
func scanOrder(sc rowScanner) (*model.Order, error) {
	var (
		o         model.Order
		kind      string
		provider  string
		tradeNo   sql.NullString
		status    string
		clientIP  sql.NullString
		paidAt    sql.NullTime
		closedAt  sql.NullTime
		remark    sql.NullString
		rawNotify sql.NullString
		createdAt time.Time
		updatedAt time.Time
	)
	err := sc.Scan(&o.ID, &o.OrderNo, &o.UserID, &kind, &o.AmountMicro, &o.CreditMicro,
		&o.PayMethod, &provider, &tradeNo, &status, &clientIP, &paidAt, &closedAt, &remark,
		&rawNotify, &createdAt, &updatedAt)
	if err != nil {
		return nil, translateError(err)
	}
	o.Kind = kind
	o.Provider = provider
	o.Status = status
	if tradeNo.Valid {
		v := tradeNo.String
		o.ProviderTradeNo = &v
	}
	if clientIP.Valid {
		o.ClientIP = clientIP.String
	}
	if paidAt.Valid {
		v := paidAt.Time.UTC()
		o.PaidAt = &v
	}
	if closedAt.Valid {
		v := closedAt.Time.UTC()
		o.ClosedAt = &v
	}
	if remark.Valid {
		v := remark.String
		o.Remark = &v
	}
	if rawNotify.Valid {
		v := jsonValueOut([]byte(rawNotify.String))
		o.RawNotify = &v
	}
	o.CreatedAt = createdAt.UTC()
	o.UpdatedAt = updatedAt.UTC()
	return &o, nil
}

// Create 插入订单（order_no 与 (provider, provider_trade_no) 唯一）。
func (r *orderRepo) Create(ctx context.Context, o *model.Order) error {
	if o == nil {
		return fmt.Errorf("store/mysql: CreateOrder 参数为空")
	}
	if strings.TrimSpace(o.OrderNo) == "" || o.UserID == 0 {
		return fmt.Errorf("store/mysql: 订单缺少 order_no/user_id")
	}
	kind := o.Kind
	if kind == "" {
		kind = model.OrderKindRecharge
	}
	status := o.Status
	if status == "" {
		status = model.OrderStatusCreated
	}
	createdAt := timeIn(o.CreatedAt)
	updatedAt := timeIn(o.UpdatedAt)
	if o.UpdatedAt.IsZero() {
		updatedAt = createdAt
	}
	o.Kind = kind
	o.Status = status
	o.CreatedAt = createdAt
	o.UpdatedAt = updatedAt
	var rawNotify any
	if o.RawNotify != nil && strings.TrimSpace(*o.RawNotify) != "" {
		rawNotify = jsonValueIn(*o.RawNotify)
	}

	res, err := r.db.ExecContext(ctx, `INSERT INTO orders
		(order_no, user_id, kind, amount_micro, credit_micro, pay_method, provider,
		 provider_trade_no, status, client_ip, paid_at, closed_at, remark, raw_notify,
		 created_at, updated_at)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		o.OrderNo, o.UserID, kind, o.AmountMicro, o.CreditMicro, o.PayMethod, o.Provider,
		nullString(o.ProviderTradeNo), status, emptyAsNull(o.ClientIP), nullTime(o.PaidAt),
		nullTime(o.ClosedAt), nullString(o.Remark), rawNotify, createdAt, updatedAt,
	)
	if err != nil {
		return fmt.Errorf("store/mysql: 创建订单失败: %w", translateError(err))
	}
	id, err := res.LastInsertId()
	if err != nil {
		return fmt.Errorf("store/mysql: 读取订单自增 ID 失败: %w", err)
	}
	o.ID = uint64(id)
	return nil
}

// GetByOrderNo 按订单号取订单。
func (r *orderRepo) GetByOrderNo(ctx context.Context, orderNo string) (*model.Order, error) {
	o, err := scanOrder(r.db.QueryRowContext(ctx,
		"SELECT "+orderColumns+" FROM orders WHERE order_no = ?", orderNo))
	if err != nil {
		if err == model.ErrNoRows {
			return nil, model.ErrNoRows
		}
		return nil, fmt.Errorf("store/mysql: 查询订单失败: %w", err)
	}
	return o, nil
}

// GetByProviderTradeNo 回调去重用：按 (provider, provider_trade_no) 取订单。
func (r *orderRepo) GetByProviderTradeNo(ctx context.Context, provider, tradeNo string) (*model.Order, error) {
	o, err := scanOrder(r.db.QueryRowContext(ctx,
		"SELECT "+orderColumns+" FROM orders WHERE provider = ? AND provider_trade_no = ?",
		provider, tradeNo))
	if err != nil {
		if err == model.ErrNoRows {
			return nil, model.ErrNoRows
		}
		return nil, fmt.Errorf("store/mysql: 按交易号查询订单失败: %w", err)
	}
	return o, nil
}

// orderTransitions 订单状态机邻接表（与 store/mem 逐条一致，跨实现行为必须相同）。
var orderTransitions = map[string]map[string]bool{
	model.OrderStatusCreated: {
		model.OrderStatusPending: true,
		model.OrderStatusPaid:    true,
		model.OrderStatusClosed:  true,
		model.OrderStatusFailed:  true,
	},
	model.OrderStatusPending: {
		model.OrderStatusPaid:   true,
		model.OrderStatusClosed: true,
		model.OrderStatusFailed: true,
	},
	model.OrderStatusClosed: {
		// 补入账路径：漏单比重复入账危害小，但必须由回调验签 + 审计兜底。
		model.OrderStatusPaid: true,
	},
	model.OrderStatusPaid: {
		model.OrderStatusRefunded: true,
	},
	model.OrderStatusRefunded: {},
	model.OrderStatusFailed:   {},
}

// Update 更新订单状态与回调信息：先校验状态机，进入 paid 且未给 paid_at 时自动补当前时间。
// 优先按主键定位，主键缺失时回退订单号。
func (r *orderRepo) Update(ctx context.Context, o *model.Order) error {
	if o == nil {
		return fmt.Errorf("store/mysql: UpdateOrder 参数为空")
	}
	where := "order_no = ?"
	var locator any = o.OrderNo
	if o.ID != 0 {
		where = "id = ?"
		locator = o.ID
	} else if o.OrderNo == "" {
		return fmt.Errorf("store/mysql: UpdateOrder 缺少 id/order_no")
	}

	var curStatus string
	var curPaid sql.NullTime
	if err := r.db.QueryRowContext(ctx, "SELECT status, paid_at FROM orders WHERE "+where, locator).
		Scan(&curStatus, &curPaid); err != nil {
		if err == sql.ErrNoRows {
			return model.ErrNoRows
		}
		return fmt.Errorf("store/mysql: 读取订单当前状态失败: %w", translateError(err))
	}
	if o.Status != "" && o.Status != curStatus && !orderTransitions[curStatus][o.Status] {
		return model.Conflict(fmt.Sprintf("订单状态不能从 %s 变为 %s", curStatus, o.Status)).WithParam("status")
	}
	if o.Status == model.OrderStatusPaid && o.PaidAt == nil {
		if curPaid.Valid {
			t := curPaid.Time
			o.PaidAt = &t
		} else {
			now := time.Now().UTC()
			o.PaidAt = &now
		}
	}

	var rawNotify any
	if o.RawNotify != nil && strings.TrimSpace(*o.RawNotify) != "" {
		rawNotify = jsonValueIn(*o.RawNotify)
	}
	query := `UPDATE orders SET
			amount_micro = ?, credit_micro = ?, pay_method = ?, provider = ?,
			provider_trade_no = ?, status = ?, client_ip = ?, paid_at = ?, closed_at = ?,
			remark = ?, raw_notify = ?, updated_at = CURRENT_TIMESTAMP(3)
		WHERE `
	args := []any{
		o.AmountMicro, o.CreditMicro, o.PayMethod, o.Provider, nullString(o.ProviderTradeNo),
		o.Status, emptyAsNull(o.ClientIP), nullTime(o.PaidAt), nullTime(o.ClosedAt),
		nullString(o.Remark), rawNotify,
	}
	// 定位条件已在函数开头解析（where/locator），此处复用，避免两套写法。
	query += where
	args = append(args, locator)

	res, err := r.db.ExecContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("store/mysql: 更新订单失败: %w", translateError(err))
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return model.ErrNoRows
	}
	return nil
}

// List 订单列表：userID 为 nil 表示全站（管理端），status 为空表示不过滤。
func (r *orderRepo) List(ctx context.Context, userID *uint64, status string, limit, offset int) ([]model.Order, int64, error) {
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
	if err := r.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM orders"+where, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("store/mysql: 统计订单失败: %w", translateError(err))
	}

	limit, offset = page(limit, offset, 20, 200)
	listArgs := append(append([]any{}, args...), limit, offset)
	rows, err := r.db.QueryContext(ctx,
		"SELECT "+orderColumns+" FROM orders"+where+" ORDER BY id DESC LIMIT ? OFFSET ?", listArgs...)
	if err != nil {
		return nil, 0, fmt.Errorf("store/mysql: 查询订单列表失败: %w", translateError(err))
	}
	defer rows.Close()

	out := make([]model.Order, 0, limit)
	for rows.Next() {
		o, scanErr := scanOrder(rows)
		if scanErr != nil {
			return nil, 0, fmt.Errorf("store/mysql: 解析订单行失败: %w", scanErr)
		}
		out = append(out, *o)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("store/mysql: 遍历订单列表失败: %w", translateError(err))
	}
	return out, total, nil
}

// ListPendingBefore 供关单任务扫描超时未支付订单（created/pending 且早于 before）。
func (r *orderRepo) ListPendingBefore(ctx context.Context, before time.Time, limit int) ([]model.Order, error) {
	limit, _ = page(limit, 0, 100, 500)
	rows, err := r.db.QueryContext(ctx,
		"SELECT "+orderColumns+` FROM orders
		 WHERE status IN (?, ?) AND created_at <= ?
		 ORDER BY created_at ASC LIMIT ?`,
		model.OrderStatusCreated, model.OrderStatusPending, timeIn(before), limit)
	if err != nil {
		return nil, fmt.Errorf("store/mysql: 查询待关闭订单失败: %w", translateError(err))
	}
	defer rows.Close()

	out := make([]model.Order, 0, limit)
	for rows.Next() {
		o, scanErr := scanOrder(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("store/mysql: 解析待关闭订单行失败: %w", scanErr)
		}
		out = append(out, *o)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store/mysql: 遍历待关闭订单失败: %w", translateError(err))
	}
	return out, nil
}
