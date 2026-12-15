package mysql

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/gatehub/gatehub/internal/model"
	"github.com/gatehub/gatehub/internal/store"
)

// userRepo 用户仓储。quota_available 只允许通过 AddQuota 原子修改。
type userRepo struct{ db *sql.DB }

const userColumns = `id, uuid, username, email, password_hash, role, user_group, status,
	quota_available, quota_consumed, invite_code, inviter_id, aff_ratio, aff_code_used,
	last_login_at, last_login_ip, deleted_at, created_at, updated_at`

// rowScanner 抽象 *sql.Row 与 *sql.Rows 的共同 Scan 行为。
type rowScanner interface {
	Scan(dest ...any) error
}

// scanUser 把一行结果映射为 model.User。
func scanUser(sc rowScanner) (*model.User, error) {
	var (
		u         model.User
		role      string
		group     string
		email     sql.NullString
		password  sql.NullString
		status    int8
		inviterID sql.NullInt64
		affRatio  float64
		affUsed   bool
		lastLogin sql.NullTime
		lastIP    sql.NullString
		deletedAt sql.NullTime
		createdAt time.Time
		updatedAt time.Time
	)
	err := sc.Scan(
		&u.ID, &u.UUID, &u.Username, &email, &password, &role, &group, &status,
		&u.QuotaAvailable, &u.QuotaConsumed, &u.InviteCode, &inviterID, &affRatio, &affUsed,
		&lastLogin, &lastIP, &deletedAt, &createdAt, &updatedAt,
	)
	if err != nil {
		return nil, translateError(err)
	}
	u.Role = model.Role(role)
	u.Group = group
	if email.Valid {
		v := email.String
		u.Email = &v
	}
	if password.Valid {
		v := password.String
		u.PasswordHash = &v
	}
	u.Status = status
	if inviterID.Valid {
		v := uint64(inviterID.Int64)
		u.InviterID = &v
	}
	u.AffRatioBps = ratioToBps(affRatio)
	u.AffCodeUsed = affUsed
	if lastLogin.Valid {
		v := lastLogin.Time.UTC()
		u.LastLoginAt = &v
	}
	if lastIP.Valid {
		u.LastLoginIP = lastIP.String
	}
	if deletedAt.Valid {
		v := deletedAt.Time.UTC()
		u.DeletedAt = &v
	}
	u.CreatedAt = createdAt.UTC()
	u.UpdatedAt = updatedAt.UTC()
	return &u, nil
}

// Create 插入用户。UUID 与邀请码为空时自动生成，保证 NOT NULL/UNIQUE 约束不被空串破坏。
func (r *userRepo) Create(ctx context.Context, u *model.User) error {
	if u == nil {
		return fmt.Errorf("store/mysql: CreateUser 参数为空")
	}
	if u.UUID == "" {
		u.UUID = newUUID()
	}
	if strings.TrimSpace(u.Username) == "" {
		return fmt.Errorf("store/mysql: 用户名不能为空")
	}
	if u.InviteCode == "" {
		u.InviteCode = newInviteCode()
	}
	role := string(u.Role)
	if role == "" {
		role = string(model.RoleUser)
	}
	group := u.Group
	if group == "" {
		group = "default"
	}
	status := u.Status
	if status == 0 {
		status = model.UserStatusActive
	}
	createdAt := timeIn(u.CreatedAt)
	u.CreatedAt = createdAt
	u.UpdatedAt = createdAt
	u.Status = status
	if u.Role == "" {
		u.Role = model.Role(role)
	}
	if u.Group == "" {
		u.Group = group
	}

	res, err := r.db.ExecContext(ctx, `INSERT INTO users
		(uuid, username, email, password_hash, role, user_group, status,
		 quota_available, quota_consumed, invite_code, inviter_id, aff_ratio, aff_code_used,
		 last_login_at, last_login_ip, created_at, updated_at)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		u.UUID, u.Username, nullString(u.Email), nullString(u.PasswordHash), role, group, status,
		u.QuotaAvailable, u.QuotaConsumed, u.InviteCode, nullableUint64(u.InviterID),
		ratioDecimal(float64(u.AffRatioBps)/10000.0), u.AffCodeUsed,
		nullTime(u.LastLoginAt), emptyAsNull(u.LastLoginIP), createdAt, createdAt,
	)
	if err != nil {
		return fmt.Errorf("store/mysql: 创建用户失败: %w", translateError(err))
	}
	id, err := res.LastInsertId()
	if err != nil {
		return fmt.Errorf("store/mysql: 读取用户自增 ID 失败: %w", err)
	}
	u.ID = uint64(id)
	return nil
}

// GetByID 按主键取用户；不过滤 deleted_at（内部对账需要看到已注销账户的余额）。
func (r *userRepo) GetByID(ctx context.Context, id uint64) (*model.User, error) {
	return r.getOne(ctx, userColumns+" FROM users WHERE id = ?", id)
}

// GetByUUID 按对外 UUID 取用户。
func (r *userRepo) GetByUUID(ctx context.Context, uuid string) (*model.User, error) {
	return r.getOne(ctx, userColumns+" FROM users WHERE uuid = ? AND deleted_at IS NULL", uuid)
}

// GetByUsername 按登录名取用户。
func (r *userRepo) GetByUsername(ctx context.Context, username string) (*model.User, error) {
	return r.getOne(ctx, userColumns+" FROM users WHERE username = ? AND deleted_at IS NULL", username)
}

// GetByEmail 按邮箱取用户（大小写不敏感由 utf8mb4_0900_ai_ci 排序规则保证）。
func (r *userRepo) GetByEmail(ctx context.Context, email string) (*model.User, error) {
	return r.getOne(ctx, userColumns+" FROM users WHERE email = ? AND deleted_at IS NULL", email)
}

// GetByInviteCode 按邀请码取用户。
func (r *userRepo) GetByInviteCode(ctx context.Context, code string) (*model.User, error) {
	return r.getOne(ctx, userColumns+" FROM users WHERE invite_code = ? AND deleted_at IS NULL", code)
}

func (r *userRepo) getOne(ctx context.Context, query string, args ...any) (*model.User, error) {
	u, err := scanUser(r.db.QueryRowContext(ctx, "SELECT "+query, args...))
	if err != nil {
		if err == model.ErrNoRows {
			return nil, model.ErrNoRows
		}
		return nil, fmt.Errorf("store/mysql: 查询用户失败: %w", err)
	}
	return u, nil
}

// Update 更新用户资料与状态。
// 注意：quota_available / quota_consumed 不在此处更新 —— 它们只能由 AddQuota /
// AddConsumed 原子增减（契约不变量 2）。
func (r *userRepo) Update(ctx context.Context, u *model.User) error {
	if u == nil || u.ID == 0 {
		return fmt.Errorf("store/mysql: UpdateUser 参数不完整")
	}
	role := string(u.Role)
	if role == "" {
		role = string(model.RoleUser)
	}
	group := u.Group
	if group == "" {
		group = "default"
	}
	res, err := r.db.ExecContext(ctx, `UPDATE users SET
			username = ?, email = ?, password_hash = ?, role = ?, user_group = ?, status = ?,
			aff_ratio = ?, aff_code_used = ?, last_login_at = ?, last_login_ip = ?,
			updated_at = CURRENT_TIMESTAMP(3)
		WHERE id = ? AND deleted_at IS NULL`,
		u.Username, nullString(u.Email), nullString(u.PasswordHash), role, group, u.Status,
		ratioDecimal(float64(u.AffRatioBps)/10000.0), u.AffCodeUsed,
		nullTime(u.LastLoginAt), emptyAsNull(u.LastLoginIP), u.ID,
	)
	if err != nil {
		return fmt.Errorf("store/mysql: 更新用户失败: %w", translateError(err))
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return model.ErrNoRows
	}
	return nil
}

// List 后台用户列表：关键词模糊匹配用户名/邮箱/UUID，其余条件精确匹配，附带 total。
func (r *userRepo) List(ctx context.Context, q store.UserQuery) ([]model.User, int64, error) {
	conds := []string{"deleted_at IS NULL"}
	args := make([]any, 0, 6)
	if kw := strings.TrimSpace(q.Keyword); kw != "" {
		pattern := "%" + escapeLike(kw) + "%"
		conds = append(conds, "(username LIKE ? ESCAPE '!' OR email LIKE ? ESCAPE '!' OR uuid = ?)")
		args = append(args, pattern, pattern, kw)
	}
	if q.Role != "" {
		conds = append(conds, "role = ?")
		args = append(args, q.Role)
	}
	if q.Group != "" {
		conds = append(conds, "user_group = ?")
		args = append(args, q.Group)
	}
	if q.Status != nil {
		conds = append(conds, "status = ?")
		args = append(args, *q.Status)
	}
	where := " WHERE " + strings.Join(conds, " AND ")

	var total int64
	if err := r.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM users"+where, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("store/mysql: 统计用户失败: %w", translateError(err))
	}

	limit, offset := page(q.Limit, q.Offset, 20, 200)
	listArgs := append(append([]any{}, args...), limit, offset)
	rows, err := r.db.QueryContext(ctx,
		"SELECT "+userColumns+" FROM users"+where+" ORDER BY id DESC LIMIT ? OFFSET ?", listArgs...)
	if err != nil {
		return nil, 0, fmt.Errorf("store/mysql: 查询用户列表失败: %w", translateError(err))
	}
	defer rows.Close()

	out := make([]model.User, 0, limit)
	for rows.Next() {
		u, scanErr := scanUser(rows)
		if scanErr != nil {
			return nil, 0, fmt.Errorf("store/mysql: 解析用户行失败: %w", scanErr)
		}
		out = append(out, *u)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("store/mysql: 遍历用户列表失败: %w", translateError(err))
	}
	return out, total, nil
}

// AddQuota 原子增减可用额度并回读余额，同时追加一条额度变动流水。
// delta 为 0 时只读返回，避免「值未变化 → RowsAffected=0」被误判为无此用户。
func (r *userRepo) AddQuota(ctx context.Context, userID uint64, deltaMicro int64) (int64, error) {
	if deltaMicro == 0 {
		var balance int64
		err := r.db.QueryRowContext(ctx, "SELECT quota_available FROM users WHERE id = ?", userID).Scan(&balance)
		if err != nil {
			if err == sql.ErrNoRows {
				return 0, model.ErrNoRows
			}
			return 0, fmt.Errorf("store/mysql: 查询用户额度失败: %w", translateError(err))
		}
		return balance, nil
	}

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("store/mysql: 开启额度事务失败: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	res, err := tx.ExecContext(ctx,
		"UPDATE users SET quota_available = quota_available + ?, updated_at = CURRENT_TIMESTAMP(3) WHERE id = ?",
		deltaMicro, userID)
	if err != nil {
		return 0, fmt.Errorf("store/mysql: 调整用户额度失败: %w", translateError(err))
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("store/mysql: 读取额度更新行数失败: %w", err)
	}
	if affected == 0 {
		return 0, model.ErrNoRows
	}

	var balance int64
	if err := tx.QueryRowContext(ctx, "SELECT quota_available FROM users WHERE id = ?", userID).Scan(&balance); err != nil {
		return 0, fmt.Errorf("store/mysql: 回读用户额度失败: %w", translateError(err))
	}

	kind := "grant"
	if deltaMicro < 0 {
		kind = "adjust"
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO quota_changes
			(user_id, kind, amount_micro, balance_after, ref_type, ref_id, remark)
			VALUES (?,?,?,?,?,?,?)`,
		userID, kind, deltaMicro, balance, "manual", "", fmt.Sprintf("AddQuota %+d", deltaMicro),
	); err != nil {
		return 0, fmt.Errorf("store/mysql: 写入额度流水失败: %w", translateError(err))
	}

	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("store/mysql: 提交额度事务失败: %w", err)
	}
	return balance, nil
}

// AddConsumed 原子累加已消费额度。
func (r *userRepo) AddConsumed(ctx context.Context, userID uint64, deltaMicro int64) error {
	if deltaMicro == 0 {
		return nil
	}
	res, err := r.db.ExecContext(ctx,
		"UPDATE users SET quota_consumed = quota_consumed + ?, updated_at = CURRENT_TIMESTAMP(3) WHERE id = ?",
		deltaMicro, userID)
	if err != nil {
		return fmt.Errorf("store/mysql: 累加已消费额度失败: %w", translateError(err))
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return model.ErrNoRows
	}
	return nil
}

// CountByInviter 统计直接下级数量（不含已注销）。
func (r *userRepo) CountByInviter(ctx context.Context, inviterID uint64) (int64, error) {
	var n int64
	if err := r.db.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM users WHERE inviter_id = ? AND deleted_at IS NULL", inviterID).Scan(&n); err != nil {
		return 0, fmt.Errorf("store/mysql: 统计下级用户失败: %w", translateError(err))
	}
	return n, nil
}

// SoftDelete 匿名化注销：保留财务相关记录，清空可识别字段并吊销登录凭据。
// username 改写为 deleted_<id> 以释放原登录名，同时避免与既有行冲突。
func (r *userRepo) SoftDelete(ctx context.Context, userID uint64, at time.Time) error {
	if userID == 0 {
		return fmt.Errorf("store/mysql: SoftDelete 用户 ID 为空")
	}
	res, err := r.db.ExecContext(ctx, `UPDATE users SET
			username = CONCAT('deleted_', id),
			email = NULL,
			password_hash = NULL,
			status = ?,
			deleted_at = ?,
			updated_at = CURRENT_TIMESTAMP(3)
		WHERE id = ? AND deleted_at IS NULL`,
		model.UserStatusDeleted, timeIn(at), userID,
	)
	if err != nil {
		return fmt.Errorf("store/mysql: 注销用户失败: %w", translateError(err))
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return model.ErrNoRows
	}
	return nil
}
