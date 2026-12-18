package mysql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/gatehub/gatehub/internal/siteassets"
)

// siteAssetRepo 站点自定义素材（表 site_assets，见 migrations/0005）。
// 主键 = kind，因此每个槽位只保留一张，Put 即覆盖。
type siteAssetRepo struct{ db *sql.DB }

// 编译期断言：仓储满足 siteassets.Repo（可选能力，通过类型断言接入）。
var _ siteassets.Repo = (*siteAssetRepo)(nil)

// SiteAssets 暴露站点素材仓储。
func (s *Store) SiteAssets() siteassets.Repo { return &siteAssetRepo{db: s.db} }

const siteAssetColumns = `kind, content_type, bytes, sha256, size_bytes, updated_at`

// Put 覆盖写入某个槽位。
func (r *siteAssetRepo) Put(ctx context.Context, a *siteassets.Asset) error {
	if a == nil {
		return fmt.Errorf("store/mysql: 素材不能为空")
	}
	if _, err := siteassets.ParseKind(string(a.Kind)); err != nil {
		return fmt.Errorf("store/mysql: %w", err)
	}
	_, err := r.db.ExecContext(ctx, `INSERT INTO site_assets (`+siteAssetColumns+`)
		VALUES (?, ?, ?, ?, ?, ?)
		ON DUPLICATE KEY UPDATE content_type = VALUES(content_type), bytes = VALUES(bytes),
			sha256 = VALUES(sha256), size_bytes = VALUES(size_bytes)`,
		string(a.Kind), a.ContentType, a.Bytes, a.SHA256, a.Size, a.UpdatedAt.UTC())
	if err != nil {
		return fmt.Errorf("store/mysql: 写入站点素材失败: %w", translateError(err))
	}
	return nil
}

// Get 读取某个槽位；不存在返回 model.ErrNoRows。
func (r *siteAssetRepo) Get(ctx context.Context, kind siteassets.Kind) (*siteassets.Asset, error) {
	row := r.db.QueryRowContext(ctx, `SELECT `+siteAssetColumns+` FROM site_assets WHERE kind = ?`, string(kind))
	a := &siteassets.Asset{}
	var k string
	if err := row.Scan(&k, &a.ContentType, &a.Bytes, &a.SHA256, &a.Size, &a.UpdatedAt); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, translateError(err)
		}
		return nil, fmt.Errorf("store/mysql: 读取站点素材失败: %w", translateError(err))
	}
	a.Kind = siteassets.Kind(k)
	a.UpdatedAt = a.UpdatedAt.UTC()
	return a, nil
}

// List 列出全部槽位（不含字节，避免后台列表把图片整包传一遍）。
func (r *siteAssetRepo) List(ctx context.Context) ([]*siteassets.Asset, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT kind, content_type, sha256, size_bytes, updated_at
		FROM site_assets`)
	if err != nil {
		return nil, fmt.Errorf("store/mysql: 列出站点素材失败: %w", translateError(err))
	}
	defer rows.Close()

	out := make([]*siteassets.Asset, 0, len(siteassets.AllKinds))
	for rows.Next() {
		a := &siteassets.Asset{}
		var k string
		if err := rows.Scan(&k, &a.ContentType, &a.SHA256, &a.Size, &a.UpdatedAt); err != nil {
			return nil, fmt.Errorf("store/mysql: 解析站点素材行失败: %w", translateError(err))
		}
		a.Kind = siteassets.Kind(k)
		a.UpdatedAt = a.UpdatedAt.UTC()
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store/mysql: 遍历站点素材失败: %w", translateError(err))
	}
	return out, nil
}

// Delete 删除某个槽位；不存在返回 model.ErrNoRows。
func (r *siteAssetRepo) Delete(ctx context.Context, kind siteassets.Kind) error {
	res, err := r.db.ExecContext(ctx, `DELETE FROM site_assets WHERE kind = ?`, string(kind))
	if err != nil {
		return fmt.Errorf("store/mysql: 删除站点素材失败: %w", translateError(err))
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return translateError(sql.ErrNoRows)
	}
	return nil
}
