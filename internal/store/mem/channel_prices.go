package mem

import (
	"context"
	"sort"
	"time"

	"github.com/gatehub/gatehub/internal/cpricing"
	"github.com/gatehub/gatehub/internal/model"
)

// channelPriceRepo 渠道模型显式价（渠道 × 模型 × 分组）。
// 唯一键 (channel_id, model_slug, group, effective_from)，语义与 MySQL 表一致。
type channelPriceRepo struct{ s *Store }

// 编译期断言：仓储满足 cpricing.Repo（可选能力，通过类型断言接入）。
var _ cpricing.Repo = (*channelPriceRepo)(nil)

// ChannelPrices 暴露渠道定价仓储（数据面/后台通过类型断言拿到底层实现）。
func (s *Store) ChannelPrices() cpricing.Repo { return s.channelPriceRepo }

func (r *channelPriceRepo) snapshot(p *cpricing.Price) cpricing.Price {
	cp := *p
	if p.Tiers != nil {
		cp.Tiers = append([]model.Tier(nil), p.Tiers...)
	}
	return cp
}

// Upsert 写入价位：同一 (channel, model, group, effective_from) 覆盖价格字段，否则新增。
func (r *channelPriceRepo) Upsert(ctx context.Context, p *cpricing.Price) error {
	_ = ctx
	if p == nil || p.ModelSlug == "" {
		return model.BadRequest("渠道定价缺少 model_slug")
	}
	if p.ChannelID == 0 {
		return model.BadRequest("渠道定价缺少 channel_id")
	}
	group := p.Group
	if group == "" {
		group = "default"
	}
	mode := p.Mode
	if mode == "" {
		mode = model.PricingModePerToken
	}

	r.s.mu.Lock()
	defer r.s.mu.Unlock()

	effective := p.EffectiveFrom.UTC()
	if effective.IsZero() {
		effective = r.s.now().UTC()
	}
	for id, cur := range r.s.channelPrices {
		if cur.ChannelID == p.ChannelID && cur.ModelSlug == p.ModelSlug &&
			cur.Group == group && cur.EffectiveFrom.Equal(effective) {
			cur.Mode = mode
			cur.PriceInput = p.PriceInput
			cur.PriceOutput = p.PriceOutput
			cur.PriceCacheRead = p.PriceCacheRead
			cur.PriceCacheWrite = p.PriceCacheWrite
			cur.PriceReasoning = p.PriceReasoning
			cur.PricePerCall = p.PricePerCall
			cur.Tiers = append([]model.Tier(nil), p.Tiers...)
			p.ID = id
			return nil
		}
	}

	r.s.seqChannelPrice++
	cp := &cpricing.Price{
		ID:              r.s.seqChannelPrice,
		ChannelID:       p.ChannelID,
		ModelSlug:       p.ModelSlug,
		Group:           group,
		Mode:            mode,
		PriceInput:      p.PriceInput,
		PriceOutput:     p.PriceOutput,
		PriceCacheRead:  p.PriceCacheRead,
		PriceCacheWrite: p.PriceCacheWrite,
		PriceReasoning:  p.PriceReasoning,
		PricePerCall:    p.PricePerCall,
		Tiers:           append([]model.Tier(nil), p.Tiers...),
		EffectiveFrom:   effective,
	}
	r.s.channelPrices[cp.ID] = cp
	p.ID = cp.ID
	return nil
}

// Get 取当前生效的渠道价（effective_from <= now，取最新）。
func (r *channelPriceRepo) Get(_ context.Context, channelID uint64, modelSlug, group string, now time.Time) (*cpricing.Price, error) {
	r.s.mu.RLock()
	defer r.s.mu.RUnlock()

	var best *cpricing.Price
	for _, cur := range r.s.channelPrices {
		if cur.ChannelID != channelID || cur.ModelSlug != modelSlug || cur.Group != group {
			continue
		}
		if cur.EffectiveFrom.After(now) {
			continue
		}
		if best == nil || cur.EffectiveFrom.After(best.EffectiveFrom) {
			best = cur
		}
	}
	if best == nil {
		return nil, model.ErrNoRows
	}
	cp := r.snapshot(best)
	return &cp, nil
}

// ListByChannel 列出某渠道的全部价位（含历史）。
func (r *channelPriceRepo) ListByChannel(_ context.Context, channelID uint64) ([]cpricing.Price, error) {
	r.s.mu.RLock()
	defer r.s.mu.RUnlock()

	out := make([]cpricing.Price, 0, 8)
	for _, cur := range r.s.channelPrices {
		if cur.ChannelID == channelID {
			out = append(out, r.snapshot(cur))
		}
	}
	sortPrices(out)
	return out, nil
}

// ListAll 列出全部价位（后台总览）。
func (r *channelPriceRepo) ListAll(_ context.Context) ([]cpricing.Price, error) {
	r.s.mu.RLock()
	defer r.s.mu.RUnlock()

	out := make([]cpricing.Price, 0, len(r.s.channelPrices))
	for _, cur := range r.s.channelPrices {
		out = append(out, r.snapshot(cur))
	}
	sortPrices(out)
	return out, nil
}

// MaxForGroupModel 取该 (模型, 分组) 下各渠道当前生效价中的最高输入/输出价。
// 预扣用最坏情况，避免渠道价高于全局价时把余额预扣穿。
func (r *channelPriceRepo) MaxForGroupModel(_ context.Context, modelSlug, group string, now time.Time) (*cpricing.Price, error) {
	r.s.mu.RLock()
	defer r.s.mu.RUnlock()

	var out *cpricing.Price
	for _, cur := range r.s.channelPrices {
		if cur.ModelSlug != modelSlug || cur.Group != group {
			continue
		}
		if cur.EffectiveFrom.After(now) {
			continue
		}
		if out == nil {
			cp := r.snapshot(cur)
			out = &cp
			continue
		}
		if cur.PriceInput > out.PriceInput {
			out.PriceInput = cur.PriceInput
		}
		if cur.PriceOutput > out.PriceOutput {
			out.PriceOutput = cur.PriceOutput
		}
		if cur.PriceCacheRead > out.PriceCacheRead {
			out.PriceCacheRead = cur.PriceCacheRead
		}
		if cur.PriceReasoning > out.PriceReasoning {
			out.PriceReasoning = cur.PriceReasoning
		}
		if cur.PricePerCall > out.PricePerCall {
			out.PricePerCall = cur.PricePerCall
		}
	}
	if out == nil {
		return nil, model.ErrNoRows
	}
	return out, nil
}

// Delete 按 ID 删除一条价位。
func (r *channelPriceRepo) Delete(_ context.Context, id uint64) error {
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	if _, ok := r.s.channelPrices[id]; !ok {
		return model.ErrNoRows
	}
	delete(r.s.channelPrices, id)
	return nil
}

func sortPrices(list []cpricing.Price) {
	sort.SliceStable(list, func(i, j int) bool {
		if list[i].ModelSlug != list[j].ModelSlug {
			return list[i].ModelSlug < list[j].ModelSlug
		}
		if list[i].Group != list[j].Group {
			return list[i].Group < list[j].Group
		}
		if list[i].ChannelID != list[j].ChannelID {
			return list[i].ChannelID < list[j].ChannelID
		}
		return list[i].EffectiveFrom.After(list[j].EffectiveFrom)
	})
}
