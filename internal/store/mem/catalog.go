package mem

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/gatehub/gatehub/internal/model"
	"github.com/gatehub/gatehub/internal/store"
)

// modelRepo 模型目录仓储的内存实现（主键 slug）。
//
// 与 MySQL 实现的 ON DUPLICATE KEY UPDATE 一致：Upsert 命中已有 slug 时保留原
// ID 与 created_at，只覆盖展示字段；空 display_name/provider/modality 使用默认值。
type modelRepo struct {
	s *Store
}

var _ store.ModelRepo = (*modelRepo)(nil)

// Upsert 按 slug 插入或覆盖。
func (r *modelRepo) Upsert(ctx context.Context, m *model.ModelInfo) error {
	if m == nil || strings.TrimSpace(m.Slug) == "" {
		return fmt.Errorf("store/mem: 模型 slug 不能为空")
	}
	s := r.s
	s.mu.Lock()
	defer s.mu.Unlock()

	stored := cloneModel(m)
	if stored.DisplayName == "" {
		stored.DisplayName = stored.Slug
	}
	if stored.Provider == "" {
		stored.Provider = "custom"
	}
	if stored.Modality == "" {
		stored.Modality = "text"
	}
	if cur, ok := s.models[stored.Slug]; ok {
		stored.ID = cur.ID
		stored.CreatedAt = cur.CreatedAt
	} else {
		s.seqModel++
		stored.ID = s.seqModel
		stored.CreatedAt = s.stamp(stored.CreatedAt)
	}
	s.models[stored.Slug] = stored
	return nil
}

// GetBySlug 按 slug 读取。
func (r *modelRepo) GetBySlug(ctx context.Context, slug string) (*model.ModelInfo, error) {
	s := r.s
	s.mu.RLock()
	defer s.mu.RUnlock()
	m, ok := s.models[slug]
	if !ok {
		return nil, model.ErrNoRows
	}
	return cloneModel(m), nil
}

// List 列出模型（publicOnly=true 只返回进 SEO 目录的）。
// 排序：sort_order DESC, slug ASC（与 MySQL 实现一致）。
func (r *modelRepo) List(ctx context.Context, publicOnly bool) ([]model.ModelInfo, error) {
	s := r.s
	s.mu.RLock()
	defer s.mu.RUnlock()

	matched := make([]*model.ModelInfo, 0, len(s.models))
	for _, m := range s.models {
		if publicOnly && !m.IsPublic {
			continue
		}
		matched = append(matched, m)
	}
	slices.SortStableFunc(matched, func(a, b *model.ModelInfo) int {
		switch {
		case a.SortOrder != b.SortOrder:
			if a.SortOrder > b.SortOrder {
				return -1
			}
			return 1
		case a.Slug < b.Slug:
			return -1
		case a.Slug > b.Slug:
			return 1
		}
		return 0
	})
	out := make([]model.ModelInfo, len(matched))
	for i, m := range matched {
		out[i] = *cloneModel(m)
	}
	return out, nil
}

// Delete 删除模型（不存在返回 ErrNoRows；定价行不级联删除，由后台显式清理）。
func (r *modelRepo) Delete(ctx context.Context, slug string) error {
	s := r.s
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.models[slug]; !ok {
		return model.ErrNoRows
	}
	delete(s.models, slug)
	return nil
}

// pricingRepo 定价仓储的内存实现。
type pricingRepo struct {
	s *Store
}

var _ store.PricingRepo = (*pricingRepo)(nil)

// Upsert 按 (model_slug, group, effective_from) 插入或覆盖价格数值。
// 唯一键里的 effective_from 参与去重：同一时刻同分组同模型只有一行，
// 调价必须写新的 effective_from（plan「改价只追加新行」）。group 为空回退 default。
func (r *pricingRepo) Upsert(ctx context.Context, p *model.ModelPricing) error {
	if p == nil || strings.TrimSpace(p.ModelSlug) == "" {
		return fmt.Errorf("store/mem: 定价需要 model_slug")
	}
	s := r.s
	s.mu.Lock()
	defer s.mu.Unlock()

	stored := clonePricing(p)
	if stored.Group == "" {
		stored.Group = "default"
	}
	stored.EffectiveFrom = s.stamp(stored.EffectiveFrom)
	if stored.Mode == "" {
		stored.Mode = model.PricingModePerToken
	}
	if id, ok := s.findPricing(stored.ModelSlug, stored.Group, stored.EffectiveFrom); ok {
		stored.ID = id
	}
	if stored.ID == 0 {
		s.seqPricing++
		stored.ID = s.seqPricing
	}
	s.pricing[stored.ID] = stored
	return nil
}

// Get 取当前生效的最新一条（effective_from <= now）。
func (r *pricingRepo) Get(ctx context.Context, modelSlug, group string, now time.Time) (*model.ModelPricing, error) {
	if strings.TrimSpace(modelSlug) == "" || strings.TrimSpace(group) == "" {
		return nil, model.ErrNoRows
	}
	at := now.UTC()
	s := r.s
	s.mu.RLock()
	defer s.mu.RUnlock()

	var best *model.ModelPricing
	for _, p := range s.pricing {
		if p.ModelSlug != modelSlug || p.Group != group {
			continue
		}
		if p.EffectiveFrom.After(at) {
			continue
		}
		if best == nil || p.EffectiveFrom.After(best.EffectiveFrom) {
			best = p
		}
	}
	if best == nil {
		return nil, model.ErrNoRows
	}
	return clonePricing(best), nil
}

// ListByModel 列出某模型的全部定价行（effective_from 倒序，与 MySQL 一致）。
func (r *pricingRepo) ListByModel(ctx context.Context, modelSlug string) ([]model.ModelPricing, error) {
	s := r.s
	s.mu.RLock()
	defer s.mu.RUnlock()

	matched := make([]*model.ModelPricing, 0, 8)
	for _, p := range s.pricing {
		if p.ModelSlug == modelSlug {
			matched = append(matched, p)
		}
	}
	sortPricingByEffectiveDesc(matched)
	return clonePricingSlice(matched), nil
}

// ListAll 列出全部定价行（slug 升序、分组升序、effective_from 倒序）。
func (r *pricingRepo) ListAll(ctx context.Context) ([]model.ModelPricing, error) {
	s := r.s
	s.mu.RLock()
	defer s.mu.RUnlock()

	matched := make([]*model.ModelPricing, 0, len(s.pricing))
	for _, p := range s.pricing {
		matched = append(matched, p)
	}
	slices.SortStableFunc(matched, func(a, b *model.ModelPricing) int {
		switch {
		case a.ModelSlug != b.ModelSlug:
			if a.ModelSlug < b.ModelSlug {
				return -1
			}
			return 1
		case a.Group != b.Group:
			if a.Group < b.Group {
				return -1
			}
			return 1
		}
		return compareEffectiveDesc(a, b)
	})
	return clonePricingSlice(matched), nil
}

// Delete 按主键删除定价行。
func (r *pricingRepo) Delete(ctx context.Context, id uint64) error {
	s := r.s
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.pricing[id]; !ok {
		return model.ErrNoRows
	}
	delete(s.pricing, id)
	return nil
}

// findPricing 查找 (slug, group, effective_from) 对应的行 ID。必须在持有写锁时调用。
func (s *Store) findPricing(slug, group string, effective time.Time) (uint64, bool) {
	for id, p := range s.pricing {
		if p.ModelSlug == slug && p.Group == group && p.EffectiveFrom.Equal(effective) {
			return id, true
		}
	}
	return 0, false
}

// sortPricingByEffectiveDesc 按 effective_from 倒序（同时间按 id 倒序兜底）。
func sortPricingByEffectiveDesc(list []*model.ModelPricing) {
	slices.SortStableFunc(list, func(a, b *model.ModelPricing) int {
		if c := compareEffectiveDesc(a, b); c != 0 {
			return c
		}
		switch {
		case a.ID > b.ID:
			return -1
		case a.ID < b.ID:
			return 1
		}
		return 0
	})
}

// compareEffectiveDesc 比较生效时间（倒序）。
func compareEffectiveDesc(a, b *model.ModelPricing) int {
	switch {
	case a.EffectiveFrom.After(b.EffectiveFrom):
		return -1
	case a.EffectiveFrom.Before(b.EffectiveFrom):
		return 1
	}
	return 0
}

// clonePricingSlice 深拷贝定价切片。
func clonePricingSlice(list []*model.ModelPricing) []model.ModelPricing {
	out := make([]model.ModelPricing, len(list))
	for i, p := range list {
		out[i] = *clonePricing(p)
	}
	return out
}
