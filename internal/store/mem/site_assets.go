package mem

import (
	"context"

	"github.com/gatehub/gatehub/internal/model"
	"github.com/gatehub/gatehub/internal/siteassets"
)

// siteAssetRepo 站点自定义素材（logo / favicon / og）：每个槽位只存一张。
// 与 MySQL 表 site_assets 语义一致（主键 = kind）。
type siteAssetRepo struct{ s *Store }

// 编译期断言：仓储满足 siteassets.Repo（可选能力，通过类型断言接入）。
var _ siteassets.Repo = (*siteAssetRepo)(nil)

// SiteAssets 暴露站点素材仓储。
func (s *Store) SiteAssets() siteassets.Repo { return s.siteAssetRepo }

// copyAsset 深拷贝（字节切片不能与内部状态共享，避免调用方改动污染存储）。
func copyAsset(a *siteassets.Asset) *siteassets.Asset {
	if a == nil {
		return nil
	}
	cp := *a
	if a.Bytes != nil {
		cp.Bytes = append([]byte(nil), a.Bytes...)
	}
	return &cp
}

// Put 覆盖写入某个槽位。
func (r *siteAssetRepo) Put(ctx context.Context, a *siteassets.Asset) error {
	_ = ctx
	if a == nil {
		return model.BadRequest("素材不能为空")
	}
	if _, err := siteassets.ParseKind(string(a.Kind)); err != nil {
		return model.BadRequest("未知素材类型: " + string(a.Kind))
	}
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	cp := copyAsset(a)
	if cp.UpdatedAt.IsZero() {
		cp.UpdatedAt = r.s.now().UTC()
	} else {
		cp.UpdatedAt = cp.UpdatedAt.UTC()
	}
	r.s.siteAssets[cp.Kind] = cp
	a.UpdatedAt = cp.UpdatedAt
	return nil
}

// Get 读取某个槽位。
func (r *siteAssetRepo) Get(ctx context.Context, kind siteassets.Kind) (*siteassets.Asset, error) {
	_ = ctx
	r.s.mu.RLock()
	defer r.s.mu.RUnlock()
	a, ok := r.s.siteAssets[kind]
	if !ok {
		return nil, model.ErrNoRows
	}
	return copyAsset(a), nil
}

// List 列出全部槽位（按固定顺序，便于后台稳定展示）。
func (r *siteAssetRepo) List(ctx context.Context) ([]*siteassets.Asset, error) {
	_ = ctx
	r.s.mu.RLock()
	defer r.s.mu.RUnlock()
	out := make([]*siteassets.Asset, 0, len(r.s.siteAssets))
	for _, kind := range siteassets.AllKinds {
		if a, ok := r.s.siteAssets[kind]; ok {
			out = append(out, copyAsset(a))
		}
	}
	return out, nil
}

// Delete 删除某个槽位。
func (r *siteAssetRepo) Delete(ctx context.Context, kind siteassets.Kind) error {
	_ = ctx
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	if _, ok := r.s.siteAssets[kind]; !ok {
		return model.ErrNoRows
	}
	delete(r.s.siteAssets, kind)
	return nil
}
