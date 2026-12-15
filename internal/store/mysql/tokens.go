package mysql

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/gatehub/gatehub/internal/model"
)

// tokenRepo 令牌仓储。key_hash 唯一，明文永不落库。
type tokenRepo struct{ db *sql.DB }

// ErrQuotaExceeded 表示本次累加会让令牌已用额度超过 quota_limit。
// 契约要求冲突返回 model.ErrConflict；由于 model.ErrConflict 是 ErrorCode 常量（不是
// error 值），这里返回携带 Code=model.ErrConflict 的 *model.GatewayError（409），
// 调用方可用 errors.As 取 Code，也可直接透传给 HTTP 层。
var ErrQuotaExceeded error = model.NewError(409, model.ErrConflict, "令牌已用额度超出上限")

const tokenColumns = `id, uuid, user_id, name, key_prefix, key_hash, group_name, status,
	quota_limit, quota_used, rate_limit_qps, expires_at, allowed_models, allowed_ips,
	created_at, accessed_at, deleted_at`

// scanToken 把一行结果映射为 model.Token。
func scanToken(sc rowScanner) (*model.Token, error) {
	var (
		t          model.Token
		group      sql.NullString
		status     int8
		expiresAt  sql.NullTime
		modelsRaw  sql.NullString
		ipsRaw     sql.NullString
		createdAt  time.Time
		accessedAt sql.NullTime
		deletedAt  sql.NullTime
	)
	err := sc.Scan(
		&t.ID, &t.UUID, &t.UserID, &t.Name, &t.KeyPrefix, &t.KeyHash, &group, &status,
		&t.QuotaLimit, &t.QuotaUsed, &t.RateLimitQPS, &expiresAt, &modelsRaw, &ipsRaw,
		&createdAt, &accessedAt, &deletedAt,
	)
	if err != nil {
		return nil, translateError(err)
	}
	if group.Valid {
		v := group.String
		t.Group = &v
	}
	t.Status = status
	if expiresAt.Valid {
		v := expiresAt.Time.UTC()
		t.ExpiresAt = &v
	}
	if modelsRaw.Valid {
		t.AllowedModels = jsonArrayOut([]byte(modelsRaw.String))
	}
	if ipsRaw.Valid {
		t.AllowedIPs = jsonArrayOut([]byte(ipsRaw.String))
	}
	t.CreatedAt = createdAt.UTC()
	if accessedAt.Valid {
		v := accessedAt.Time.UTC()
		t.AccessedAt = &v
	}
	if deletedAt.Valid {
		v := deletedAt.Time.UTC()
		t.DeletedAt = &v
	}
	return &t, nil
}

// Create 插入令牌。quota_used 恒从 0 起算，避免调用方传入已用额度破坏统计口径。
func (r *tokenRepo) Create(ctx context.Context, t *model.Token) error {
	if t == nil {
		return fmt.Errorf("store/mysql: CreateToken 参数为空")
	}
	if t.UserID == 0 || t.KeyHash == "" || t.Name == "" {
		return fmt.Errorf("store/mysql: 令牌缺少 user_id/key_hash/name")
	}
	if t.UUID == "" {
		t.UUID = newUUID()
	}
	status := t.Status
	if status == 0 {
		status = model.TokenStatusActive
	}
	// quota_limit 语义：-1 表示无限，0 表示零额度（任何 AddUsed 都会被拒绝）。
	// 这里不做 0 → -1 的「友好」修正：把额度限制悄悄放宽成无限属于 fail-open，
	// 调用方要无限额度必须显式传 -1。
	createdAt := timeIn(t.CreatedAt)
	t.CreatedAt = createdAt
	t.Status = status

	res, err := r.db.ExecContext(ctx, `INSERT INTO tokens
		(uuid, user_id, name, key_prefix, key_hash, group_name, status, quota_limit, quota_used,
		 rate_limit_qps, expires_at, allowed_models, allowed_ips, created_at)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		t.UUID, t.UserID, t.Name, t.KeyPrefix, t.KeyHash, nullString(t.Group), status, t.QuotaLimit, 0,
		t.RateLimitQPS, nullTime(t.ExpiresAt), jsonArrayIn(t.AllowedModels), jsonArrayIn(t.AllowedIPs),
		createdAt,
	)
	if err != nil {
		return fmt.Errorf("store/mysql: 创建令牌失败: %w", translateError(err))
	}
	id, err := res.LastInsertId()
	if err != nil {
		return fmt.Errorf("store/mysql: 读取令牌自增 ID 失败: %w", err)
	}
	t.ID = uint64(id)
	return nil
}

// GetByID 按主键取令牌（含已软删，供管理员审计与明细回查）。
func (r *tokenRepo) GetByID(ctx context.Context, id uint64) (*model.Token, error) {
	return r.getOne(ctx, "SELECT "+tokenColumns+" FROM tokens WHERE id = ?", id)
}

// GetByUUID 按对外 UUID 取令牌。
func (r *tokenRepo) GetByUUID(ctx context.Context, uuid string) (*model.Token, error) {
	return r.getOne(ctx, "SELECT "+tokenColumns+" FROM tokens WHERE uuid = ? AND deleted_at IS NULL", uuid)
}

// GetByKeyHash 鉴权热路径的缓存未命中分支。
func (r *tokenRepo) GetByKeyHash(ctx context.Context, hash string) (*model.Token, error) {
	return r.getOne(ctx, "SELECT "+tokenColumns+" FROM tokens WHERE key_hash = ? AND deleted_at IS NULL", hash)
}

func (r *tokenRepo) getOne(ctx context.Context, query string, args ...any) (*model.Token, error) {
	t, err := scanToken(r.db.QueryRowContext(ctx, query, args...))
	if err != nil {
		if err == model.ErrNoRows {
			return nil, model.ErrNoRows
		}
		return nil, fmt.Errorf("store/mysql: 查询令牌失败: %w", err)
	}
	return t, nil
}

// ListByUser 列出某用户未删除的令牌（新建的在前）。
func (r *tokenRepo) ListByUser(ctx context.Context, userID uint64) ([]model.Token, error) {
	rows, err := r.db.QueryContext(ctx,
		"SELECT "+tokenColumns+" FROM tokens WHERE user_id = ? AND deleted_at IS NULL ORDER BY id DESC", userID)
	if err != nil {
		return nil, fmt.Errorf("store/mysql: 查询用户令牌失败: %w", translateError(err))
	}
	defer rows.Close()
	return collectTokens(rows)
}

// ListAll 管理员全局令牌列表（分页，按 id 倒序）。
func (r *tokenRepo) ListAll(ctx context.Context, limit, offset int) ([]model.Token, error) {
	limit, offset = page(limit, offset, 50, 500)
	rows, err := r.db.QueryContext(ctx,
		"SELECT "+tokenColumns+" FROM tokens WHERE deleted_at IS NULL ORDER BY id DESC LIMIT ? OFFSET ?",
		limit, offset)
	if err != nil {
		return nil, fmt.Errorf("store/mysql: 查询令牌列表失败: %w", translateError(err))
	}
	defer rows.Close()
	return collectTokens(rows)
}

func collectTokens(rows *sql.Rows) ([]model.Token, error) {
	out := make([]model.Token, 0, 16)
	for rows.Next() {
		t, err := scanToken(rows)
		if err != nil {
			return nil, fmt.Errorf("store/mysql: 解析令牌行失败: %w", err)
		}
		out = append(out, *t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store/mysql: 遍历令牌列表失败: %w", translateError(err))
	}
	return out, nil
}

// Update 更新令牌可配置项。quota_used 只能由 AddUsed 原子累加，不在此写入。
func (r *tokenRepo) Update(ctx context.Context, t *model.Token) error {
	if t == nil || t.ID == 0 {
		return fmt.Errorf("store/mysql: UpdateToken 参数不完整")
	}
	res, err := r.db.ExecContext(ctx, `UPDATE tokens SET
			name = ?, group_name = ?, status = ?, quota_limit = ?, rate_limit_qps = ?,
			expires_at = ?, allowed_models = ?, allowed_ips = ?
		WHERE id = ? AND deleted_at IS NULL`,
		t.Name, nullString(t.Group), t.Status, t.QuotaLimit, t.RateLimitQPS,
		nullTime(t.ExpiresAt), jsonArrayIn(t.AllowedModels), jsonArrayIn(t.AllowedIPs), t.ID,
	)
	if err != nil {
		return fmt.Errorf("store/mysql: 更新令牌失败: %w", translateError(err))
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return model.ErrNoRows
	}
	return nil
}

// AddUsed 原子累加令牌已用额度（deltaMicro 可为负，用于结算差额退回）。
// 正值超限返回 ErrQuotaExceeded（409，Code=conflict）；负值把 quota_used 夹到 0。
// 条件全部下推到 WHERE，禁止「读余额-判断-写回」，保证多副本并发下不超卖。
func (r *tokenRepo) AddUsed(ctx context.Context, tokenID uint64, deltaMicro int64) error {
	if deltaMicro == 0 {
		return nil
	}
	res, err := r.db.ExecContext(ctx, `UPDATE tokens
		SET quota_used = CASE WHEN quota_used + ? < 0 THEN 0 ELSE quota_used + ? END
		WHERE id = ? AND deleted_at IS NULL AND (? <= 0 OR quota_limit < 0 OR quota_used + ? <= quota_limit)`,
		deltaMicro, deltaMicro, tokenID, deltaMicro, deltaMicro)
	if err != nil {
		return fmt.Errorf("store/mysql: 累加令牌额度失败: %w", translateError(err))
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store/mysql: 读取令牌更新行数失败: %w", err)
	}
	if n == 0 {
		return ErrQuotaExceeded
	}
	return nil
}

// TouchAccessed 记录最近使用时间（异步低频更新，直接覆盖）。
func (r *tokenRepo) TouchAccessed(ctx context.Context, tokenID uint64, at time.Time) error {
	if _, err := r.db.ExecContext(ctx, "UPDATE tokens SET accessed_at = ? WHERE id = ?", timeIn(at), tokenID); err != nil {
		return fmt.Errorf("store/mysql: 更新令牌访问时间失败: %w", translateError(err))
	}
	return nil
}

// SoftDelete 软删令牌并同时置为禁用，保证缓存未失效期间也不会被继续使用。
func (r *tokenRepo) SoftDelete(ctx context.Context, tokenID uint64, at time.Time) error {
	res, err := r.db.ExecContext(ctx,
		"UPDATE tokens SET deleted_at = ?, status = ? WHERE id = ? AND deleted_at IS NULL",
		timeIn(at), model.TokenStatusDisabled, tokenID)
	if err != nil {
		return fmt.Errorf("store/mysql: 删除令牌失败: %w", translateError(err))
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return model.ErrNoRows
	}
	return nil
}
