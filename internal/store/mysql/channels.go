package mysql

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/gatehub/gatehub/internal/model"
)

// channelRepo 渠道仓储。上游密钥以 AES-256-GCM 密文（含 nonce）原样存取，本层不解密。
type channelRepo struct{ db *sql.DB }

const channelColumns = `id, name, type, base_url, api_key_enc, key_version, models_raw,
	group_names, priority, weight, status, max_conns, timeout_ms, proxy_url, balance_cents,
	last_tested_at, last_error, created_at, deleted_at`

// scanChannel 把一行结果映射为 model.Channel。
func scanChannel(sc rowScanner) (*model.Channel, error) {
	var (
		c            model.Channel
		channelType  string
		modelsRaw    sql.NullString
		groupNames   string
		status       int8
		proxyURL     sql.NullString
		balanceCents sql.NullInt64
		lastTested   sql.NullTime
		lastError    sql.NullString
		createdAt    time.Time
		deletedAt    sql.NullTime
	)
	err := sc.Scan(
		&c.ID, &c.Name, &channelType, &c.BaseURL, &c.APIKeyEnc, &c.KeyVersion, &modelsRaw,
		&groupNames, &c.Priority, &c.Weight, &status, &c.MaxConns, &c.TimeoutMS, &proxyURL,
		&balanceCents, &lastTested, &lastError, &createdAt, &deletedAt,
	)
	if err != nil {
		return nil, translateError(err)
	}
	c.Type = channelType
	c.GroupNames = splitGroups(groupNames)
	c.Status = status
	if modelsRaw.Valid {
		v := modelsRaw.String
		c.ModelsRaw = &v
	}
	if proxyURL.Valid {
		v := proxyURL.String
		c.ProxyURL = &v
	}
	if balanceCents.Valid {
		v := balanceCents.Int64
		c.BalanceCents = &v
	}
	if lastTested.Valid {
		v := lastTested.Time.UTC()
		c.LastTestedAt = &v
	}
	if lastError.Valid {
		v := lastError.String
		c.LastError = &v
	}
	c.CreatedAt = createdAt.UTC()
	if deletedAt.Valid {
		v := deletedAt.Time.UTC()
		c.DeletedAt = &v
	}
	return &c, nil
}

// splitGroups 把逗号分隔的分组串切成切片（去空白、去空项）。
func splitGroups(s string) []string {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if v := strings.TrimSpace(p); v != "" {
			out = append(out, v)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// joinGroups 把分组切片拼成逗号分隔串；空切片回退 'default'（列 NOT NULL）。
func joinGroups(groups []string) string {
	if len(groups) == 0 {
		return "default"
	}
	return strings.Join(groups, ",")
}

// Create 插入渠道。
func (r *channelRepo) Create(ctx context.Context, c *model.Channel) error {
	if c == nil {
		return fmt.Errorf("store/mysql: CreateChannel 参数为空")
	}
	if c.Name == "" || c.Type == "" || c.BaseURL == "" {
		return fmt.Errorf("store/mysql: 渠道缺少 name/type/base_url")
	}
	if len(c.APIKeyEnc) == 0 {
		return fmt.Errorf("store/mysql: 渠道缺少加密后的上游密钥")
	}
	status := c.Status
	if status == 0 {
		status = model.ChannelStatusEnabled
	}
	keyVersion := c.KeyVersion
	if keyVersion == 0 {
		keyVersion = 1
	}
	weight := c.Weight
	if weight <= 0 {
		weight = 100
	}
	timeoutMS := c.TimeoutMS
	if timeoutMS <= 0 {
		timeoutMS = 60000
	}
	createdAt := timeIn(c.CreatedAt)
	c.Status = status
	c.KeyVersion = keyVersion
	c.Weight = weight
	c.TimeoutMS = timeoutMS
	c.CreatedAt = createdAt

	res, err := r.db.ExecContext(ctx, `INSERT INTO channels
		(name, type, base_url, api_key_enc, key_version, models_raw, group_names, priority, weight,
		 status, max_conns, timeout_ms, proxy_url, balance_cents, last_tested_at, last_error, created_at)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		c.Name, c.Type, c.BaseURL, c.APIKeyEnc, keyVersion, nullString(c.ModelsRaw), joinGroups(c.GroupNames),
		c.Priority, weight, status, c.MaxConns, timeoutMS, nullString(c.ProxyURL),
		nullableInt64(c.BalanceCents), nullTime(c.LastTestedAt), nullString(c.LastError), createdAt,
	)
	if err != nil {
		return fmt.Errorf("store/mysql: 创建渠道失败: %w", translateError(err))
	}
	id, err := res.LastInsertId()
	if err != nil {
		return fmt.Errorf("store/mysql: 读取渠道自增 ID 失败: %w", err)
	}
	c.ID = uint64(id)
	return nil
}

// GetByID 按主键取渠道（含已软删，供审计回查）。
func (r *channelRepo) GetByID(ctx context.Context, id uint64) (*model.Channel, error) {
	c, err := scanChannel(r.db.QueryRowContext(ctx, "SELECT "+channelColumns+" FROM channels WHERE id = ?", id))
	if err != nil {
		if err == model.ErrNoRows {
			return nil, model.ErrNoRows
		}
		return nil, fmt.Errorf("store/mysql: 查询渠道失败: %w", err)
	}
	return c, nil
}

// List 列出渠道；includeDisabled=false 时只返回 status=1。
func (r *channelRepo) List(ctx context.Context, includeDisabled bool) ([]model.Channel, error) {
	query := "SELECT " + channelColumns + " FROM channels WHERE deleted_at IS NULL"
	if !includeDisabled {
		query += " AND status = 1"
	}
	query += " ORDER BY priority DESC, weight DESC, id ASC"
	rows, err := r.db.QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("store/mysql: 查询渠道列表失败: %w", translateError(err))
	}
	defer rows.Close()
	return collectChannels(rows)
}

// ListByModel 路由用：取某模型在某分组下可用的渠道（按 priority desc / weight desc 排序）。
// group 为空表示不限分组；group_names 用 FIND_IN_SET 匹配逗号列表（MySQL/MariaDB 交集特性）。
func (r *channelRepo) ListByModel(ctx context.Context, modelSlug, group string) ([]model.Channel, error) {
	query := "SELECT " + channelColumns + ` FROM channels
		WHERE deleted_at IS NULL AND status = 1
		  AND id IN (SELECT channel_id FROM channel_abilities WHERE model_name = ? AND enabled = 1)
		  AND (? = '' OR FIND_IN_SET(?, group_names) > 0)
		ORDER BY priority DESC, weight DESC, id ASC`
	rows, err := r.db.QueryContext(ctx, query, modelSlug, group, group)
	if err != nil {
		return nil, fmt.Errorf("store/mysql: 按模型查询渠道失败: %w", translateError(err))
	}
	defer rows.Close()
	return collectChannels(rows)
}

func collectChannels(rows *sql.Rows) ([]model.Channel, error) {
	out := make([]model.Channel, 0, 8)
	for rows.Next() {
		c, err := scanChannel(rows)
		if err != nil {
			return nil, fmt.Errorf("store/mysql: 解析渠道行失败: %w", err)
		}
		out = append(out, *c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store/mysql: 遍历渠道列表失败: %w", translateError(err))
	}
	return out, nil
}

// Update 更新渠道可配置项（含密钥密文与 key_version，用于主密钥轮换）。
func (r *channelRepo) Update(ctx context.Context, c *model.Channel) error {
	if c == nil || c.ID == 0 {
		return fmt.Errorf("store/mysql: UpdateChannel 参数不完整")
	}
	res, err := r.db.ExecContext(ctx, `UPDATE channels SET
			name = ?, type = ?, base_url = ?, api_key_enc = ?, key_version = ?, models_raw = ?,
			group_names = ?, priority = ?, weight = ?, status = ?, max_conns = ?, timeout_ms = ?,
			proxy_url = ?, balance_cents = ?, last_tested_at = ?, last_error = ?
		WHERE id = ? AND deleted_at IS NULL`,
		c.Name, c.Type, c.BaseURL, c.APIKeyEnc, c.KeyVersion, nullString(c.ModelsRaw),
		joinGroups(c.GroupNames), c.Priority, c.Weight, c.Status, c.MaxConns, c.TimeoutMS,
		nullString(c.ProxyURL), nullableInt64(c.BalanceCents), nullTime(c.LastTestedAt),
		nullString(c.LastError), c.ID,
	)
	if err != nil {
		return fmt.Errorf("store/mysql: 更新渠道失败: %w", translateError(err))
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return model.ErrNoRows
	}
	return nil
}

// SoftDelete 软删渠道，同时禁用其全部能力绑定，避免路由继续命中。
func (r *channelRepo) SoftDelete(ctx context.Context, id uint64, at time.Time) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store/mysql: 开启渠道删除事务失败: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	res, err := tx.ExecContext(ctx,
		"UPDATE channels SET deleted_at = ?, status = ? WHERE id = ? AND deleted_at IS NULL",
		timeIn(at), model.ChannelStatusDisabled, id)
	if err != nil {
		return fmt.Errorf("store/mysql: 删除渠道失败: %w", translateError(err))
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return model.ErrNoRows
	}
	if _, err := tx.ExecContext(ctx,
		"UPDATE channel_abilities SET enabled = 0 WHERE channel_id = ?", id); err != nil {
		return fmt.Errorf("store/mysql: 禁用渠道能力失败: %w", translateError(err))
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store/mysql: 提交渠道删除事务失败: %w", err)
	}
	return nil
}

// SetAbilities 覆盖式写入渠道能力：先删旧绑定再批量插入（事务内，幂等）。
// 单条 INSERT 最多 maxBatchRows 行，超出拆批。
func (r *channelRepo) SetAbilities(ctx context.Context, channelID uint64, models []string) error {
	if channelID == 0 {
		return fmt.Errorf("store/mysql: SetAbilities 渠道 ID 为空")
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store/mysql: 开启能力写入事务失败: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, "DELETE FROM channel_abilities WHERE channel_id = ?", channelID); err != nil {
		return fmt.Errorf("store/mysql: 清理渠道能力失败: %w", translateError(err))
	}
	unique := make([]string, 0, len(models))
	seen := make(map[string]struct{}, len(models))
	for _, m := range models {
		name := strings.TrimSpace(m)
		if name == "" {
			continue
		}
		if _, ok := seen[name]; ok {
			continue
		}
		seen[name] = struct{}{}
		unique = append(unique, name)
	}
	for start := 0; start < len(unique); start += maxBatchRows {
		end := start + maxBatchRows
		if end > len(unique) {
			end = len(unique)
		}
		chunk := unique[start:end]
		args := make([]any, 0, len(chunk)*3)
		for _, name := range chunk {
			args = append(args, channelID, name, 1)
		}
		query := "INSERT INTO channel_abilities (channel_id, model_name, enabled) VALUES " +
			strings.Repeat("(?,?,?),", len(chunk)-1) + "(?,?,?)"
		if _, err := tx.ExecContext(ctx, query, args...); err != nil {
			return fmt.Errorf("store/mysql: 写入渠道能力失败: %w", translateError(err))
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store/mysql: 提交能力写入事务失败: %w", err)
	}
	return nil
}

// ListAbilities 列出渠道全部能力绑定。
func (r *channelRepo) ListAbilities(ctx context.Context, channelID uint64) ([]model.ChannelAbility, error) {
	rows, err := r.db.QueryContext(ctx,
		"SELECT id, channel_id, model_name, enabled FROM channel_abilities WHERE channel_id = ? ORDER BY model_name",
		channelID)
	if err != nil {
		return nil, fmt.Errorf("store/mysql: 查询渠道能力失败: %w", translateError(err))
	}
	defer rows.Close()

	out := make([]model.ChannelAbility, 0, 16)
	for rows.Next() {
		var (
			a       model.ChannelAbility
			enabled bool
		)
		if err := rows.Scan(&a.ID, &a.ChannelID, &a.ModelName, &enabled); err != nil {
			return nil, fmt.Errorf("store/mysql: 解析渠道能力行失败: %w", translateError(err))
		}
		a.Enabled = enabled
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store/mysql: 遍历渠道能力失败: %w", translateError(err))
	}
	return out, nil
}

// SetStatus 更新渠道状态与最近错误（熔断/恢复由路由层调用）。
func (r *channelRepo) SetStatus(ctx context.Context, id uint64, status int8, lastError string) error {
	res, err := r.db.ExecContext(ctx,
		"UPDATE channels SET status = ?, last_error = ?, last_tested_at = CURRENT_TIMESTAMP(3) WHERE id = ?",
		status, emptyAsNull(lastError), id)
	if err != nil {
		return fmt.Errorf("store/mysql: 更新渠道状态失败: %w", translateError(err))
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return model.ErrNoRows
	}
	return nil
}
