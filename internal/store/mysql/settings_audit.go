package mysql

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/gatehub/gatehub/internal/model"
)

// settingRepo 站点配置仓储。值以 JSON 存储，字符串值往返无需额外转义约定。
type settingRepo struct{ db *sql.DB }

// Get 读取单个配置；不存在返回 model.ErrNoRows。
func (r *settingRepo) Get(ctx context.Context, key string) (string, error) {
	if key == "" {
		return "", fmt.Errorf("store/mysql: 配置键为空")
	}
	var raw []byte
	err := r.db.QueryRowContext(ctx, "SELECT v FROM settings WHERE k = ?", key).Scan(&raw)
	if err != nil {
		if err == sql.ErrNoRows {
			return "", model.ErrNoRows
		}
		return "", fmt.Errorf("store/mysql: 读取配置失败: %w", translateError(err))
	}
	return jsonValueOut(raw), nil
}

// Set 写入或覆盖配置。
func (r *settingRepo) Set(ctx context.Context, key, value string) error {
	if key == "" {
		return fmt.Errorf("store/mysql: 配置键为空")
	}
	encoded := jsonValueIn(value)
	if _, err := r.db.ExecContext(ctx,
		"INSERT INTO settings (k, v) VALUES (?, ?) ON DUPLICATE KEY UPDATE v = ?",
		key, encoded, encoded); err != nil {
		return fmt.Errorf("store/mysql: 写入配置失败: %w", translateError(err))
	}
	return nil
}

// All 读取全部配置（后台设置页与启动预热用）。
func (r *settingRepo) All(ctx context.Context) (map[string]string, error) {
	rows, err := r.db.QueryContext(ctx, "SELECT k, v FROM settings")
	if err != nil {
		return nil, fmt.Errorf("store/mysql: 读取配置列表失败: %w", translateError(err))
	}
	defer rows.Close()

	out := make(map[string]string, 32)
	for rows.Next() {
		var (
			key string
			raw []byte
		)
		if err := rows.Scan(&key, &raw); err != nil {
			return nil, fmt.Errorf("store/mysql: 解析配置行失败: %w", translateError(err))
		}
		out[key] = jsonValueOut(raw)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store/mysql: 遍历配置失败: %w", translateError(err))
	}
	return out, nil
}

// auditRepo 审计日志仓储。只追加；DB 层应为该表收回 UPDATE/DELETE 权限。
type auditRepo struct{ db *sql.DB }

const auditColumns = `id, actor_id, action, target, ip, detail, created_at`

// scanAudit 把一行结果映射为 model.AuditLog。
func scanAudit(sc rowScanner) (*model.AuditLog, error) {
	var (
		a         model.AuditLog
		actorID   sql.NullInt64
		target    sql.NullString
		ip        sql.NullString
		detail    sql.NullString
		createdAt time.Time
	)
	if err := sc.Scan(&a.ID, &actorID, &a.Action, &target, &ip, &detail, &createdAt); err != nil {
		return nil, translateError(err)
	}
	if actorID.Valid {
		v := uint64(actorID.Int64)
		a.ActorID = &v
	}
	if target.Valid {
		a.Target = target.String
	}
	if ip.Valid {
		a.IP = ip.String
	}
	if detail.Valid {
		a.Detail = jsonValueOut([]byte(detail.String))
	}
	a.CreatedAt = createdAt.UTC()
	return &a, nil
}

// Append 追加一条审计记录。action 为空视为编程错误直接拒绝。
func (r *auditRepo) Append(ctx context.Context, a *model.AuditLog) error {
	if a == nil || strings.TrimSpace(a.Action) == "" {
		return fmt.Errorf("store/mysql: 审计日志缺少 action")
	}
	var detail any
	if strings.TrimSpace(a.Detail) != "" {
		detail = jsonValueIn(a.Detail)
	}
	res, err := r.db.ExecContext(ctx, `INSERT INTO audit_logs
		(actor_id, action, target, ip, detail, created_at) VALUES (?,?,?,?,?,?)`,
		nullableUint64(a.ActorID), a.Action, emptyAsNull(a.Target), emptyAsNull(a.IP),
		detail, timeIn(a.CreatedAt))
	if err != nil {
		return fmt.Errorf("store/mysql: 写入审计日志失败: %w", translateError(err))
	}
	id, err := res.LastInsertId()
	if err != nil {
		return fmt.Errorf("store/mysql: 读取审计自增 ID 失败: %w", err)
	}
	a.ID = uint64(id)
	return nil
}

// List 分页读取审计日志（倒序），附带 total。
func (r *auditRepo) List(ctx context.Context, limit, offset int) ([]model.AuditLog, int64, error) {
	var total int64
	if err := r.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM audit_logs").Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("store/mysql: 统计审计日志失败: %w", translateError(err))
	}

	limit, offset = page(limit, offset, 50, 500)
	rows, err := r.db.QueryContext(ctx,
		"SELECT "+auditColumns+" FROM audit_logs ORDER BY id DESC LIMIT ? OFFSET ?", limit, offset)
	if err != nil {
		return nil, 0, fmt.Errorf("store/mysql: 查询审计日志失败: %w", translateError(err))
	}
	defer rows.Close()

	out := make([]model.AuditLog, 0, limit)
	for rows.Next() {
		a, scanErr := scanAudit(rows)
		if scanErr != nil {
			return nil, 0, fmt.Errorf("store/mysql: 解析审计行失败: %w", scanErr)
		}
		out = append(out, *a)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("store/mysql: 遍历审计日志失败: %w", translateError(err))
	}
	return out, total, nil
}

// ListFiltered 按动作与操作者过滤后分页（可选能力，接口未冻结该方法）。
// action 为空表示不过滤；actorID 为 nil 表示不过滤（含系统任务 NULL）。
func (r *auditRepo) ListFiltered(ctx context.Context, action string, actorID *uint64, limit, offset int) ([]model.AuditLog, int64, error) {
	conds := make([]string, 0, 2)
	args := make([]any, 0, 2)
	if a := strings.TrimSpace(action); a != "" {
		conds = append(conds, "action = ?")
		args = append(args, a)
	}
	if actorID != nil {
		conds = append(conds, "actor_id = ?")
		args = append(args, *actorID)
	}
	where := ""
	if len(conds) > 0 {
		where = " WHERE " + strings.Join(conds, " AND ")
	}

	var total int64
	if err := r.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM audit_logs"+where, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("store/mysql: 统计审计日志失败: %w", translateError(err))
	}

	limit, offset = page(limit, offset, 50, 500)
	query := "SELECT " + auditColumns + " FROM audit_logs" + where + " ORDER BY id DESC LIMIT ? OFFSET ?"
	rows, err := r.db.QueryContext(ctx, query, append(args, limit, offset)...)
	if err != nil {
		return nil, 0, fmt.Errorf("store/mysql: 查询审计日志失败: %w", translateError(err))
	}
	defer rows.Close()

	out := make([]model.AuditLog, 0, limit)
	for rows.Next() {
		a, scanErr := scanAudit(rows)
		if scanErr != nil {
			return nil, 0, fmt.Errorf("store/mysql: 解析审计行失败: %w", scanErr)
		}
		out = append(out, *a)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("store/mysql: 遍历审计日志失败: %w", translateError(err))
	}
	return out, total, nil
}
