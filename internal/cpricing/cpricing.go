// Package cpricing 实现「渠道模型 × 单一分组 × 显式单价」的定价能力。
//
// 语义（product 决策：完全替代倍率）：
//   - 一行 = 某渠道把某个模型卖给某个分组的价格；
//   - 命中该行时，本次请求的最终扣费就是这张表的单价，
//     **不乘** group_ratio / model_ratio / time_ratio；
//   - 未命中时回落到 `model_pricing`（全局价 × 倍率），行为与之前完全一致；
//   - 一个 (channel, model) 可以在多个分组上各有一行，但每行只对一个分组生效。
package cpricing

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/gatehub/gatehub/internal/model"
)

// Price 渠道模型定价行。
type Price struct {
	ID              uint64       `json:"id"`
	ChannelID       uint64       `json:"channel_id"`
	ModelSlug       string       `json:"model_slug"`
	Group           string       `json:"group"`
	Mode            string       `json:"mode"`
	PriceInput      int64        `json:"price_input"`
	PriceOutput     int64        `json:"price_output"`
	PriceCacheRead  int64        `json:"price_cache_read"`
	PriceCacheWrite int64        `json:"price_cache_write"`
	PriceReasoning  int64        `json:"price_reasoning"`
	PricePerCall    int64        `json:"price_per_call"`
	Tiers           []model.Tier `json:"tiers"`
	EffectiveFrom   time.Time    `json:"effective_from"`
}

// ToModelPricing 转成计费引擎认识的定价结构（与 model_pricing 同构，
// 这样 billing.Calc 不需要区分来源）。
func (p *Price) ToModelPricing() *model.ModelPricing {
	if p == nil {
		return nil
	}
	mode := p.Mode
	if mode == "" {
		mode = model.PricingModePerToken
	}
	return &model.ModelPricing{
		ID:              p.ID,
		ModelSlug:       p.ModelSlug,
		Group:           p.Group,
		Mode:            mode,
		PriceInput:      p.PriceInput,
		PriceOutput:     p.PriceOutput,
		PriceCacheRead:  p.PriceCacheRead,
		PriceCacheWrite: p.PriceCacheWrite,
		PriceReasoning:  p.PriceReasoning,
		PricePerCall:    p.PricePerCall,
		Tiers:           p.Tiers,
		EffectiveFrom:   p.EffectiveFrom,
	}
}

// Source 计价来源，用于日志与排查。
type Source string

const (
	// SourceChannel 命中渠道显式价（倍率恒为 1）
	SourceChannel Source = "channel"
	// SourceGlobal 回落到全局定价 × 倍率
	SourceGlobal Source = "global"
)

// Resolve 决定本次请求用哪份定价与哪组倍率。
//
// 关键约束：命中渠道价时倍率一律置 1，不允许「渠道价 × 0.85」这种半替代，
// 否则同一个请求的最终价格既不是渠道价也不是全局价，对账无法解释。
func Resolve(global *model.ModelPricing, channelPrice *Price, groupRatio, modelRatio float64) (pricing *model.ModelPricing, ratioOut, modelRatioOut float64, source Source) {
	if channelPrice != nil {
		return channelPrice.ToModelPricing(), 1, 1, SourceChannel
	}
	return global, groupRatio, modelRatio, SourceGlobal
}

// Repo 渠道定价仓储。与 store.Store 解耦，按需通过类型断言接入
// （MySQL 与内存实现都提供 ChannelPrices() Repo）。
type Repo interface {
	// Upsert 写入/覆盖一条价位（同一 channel+model+group+effective_from 覆盖价格字段）。
	Upsert(ctx context.Context, p *Price) error
	// Get 取当前生效的渠道价（effective_from <= now，取最新一条）。
	// 无记录返回 model.ErrNoRows。
	Get(ctx context.Context, channelID uint64, modelSlug, group string, now time.Time) (*Price, error)
	// ListByChannel 列出渠道全部价位（含历史，按模型/分组/时间倒序）。
	ListByChannel(ctx context.Context, channelID uint64) ([]Price, error)
	// ListAll 列出全部价位（后台总览用）。
	ListAll(ctx context.Context) ([]Price, error)
	// MaxForGroupModel 取「该模型在该分组下所有渠道价里的最高输入/输出价」，
	// 用于预扣取最坏情况，避免渠道价高于全局价时预扣不足。
	MaxForGroupModel(ctx context.Context, modelSlug, group string, now time.Time) (*Price, error)
	// Delete 删除一条价位（按 ID）。
	Delete(ctx context.Context, id uint64) error
}

// Cached 给 Repo 套一层短 TTL 缓存，避免每次转发都对渠道价表做一次查询。
// 写入（Upsert/Delete）时清空自身缓存，保证「改价即生效」。
type Cached struct {
	repo Repo
	ttl  time.Duration
	now  func() time.Time

	mu    sync.Mutex
	items map[string]cachedItem
}

type cachedItem struct {
	price  *Price
	max    *Price
	miss   bool
	expire time.Time
}

// NewCached 包装仓储；ttl<=0 时退化为不缓存（仅直连）。
func NewCached(repo Repo, ttl time.Duration) *Cached {
	if ttl < 0 {
		ttl = 0
	}
	return &Cached{repo: repo, ttl: ttl, now: time.Now, items: make(map[string]cachedItem)}
}

func getKey(channelID uint64, slug, group string) string {
	return fmt.Sprintf("get|%d|%s|%s", channelID, slug, group)
}

func maxKey(slug, group string) string {
	return "max|" + slug + "|" + group
}

// Get 见 Repo。
func (c *Cached) Get(ctx context.Context, channelID uint64, modelSlug, group string, now time.Time) (*Price, error) {
	if c == nil || c.repo == nil {
		return nil, model.ErrNoRows
	}
	if c.ttl == 0 {
		return c.repo.Get(ctx, channelID, modelSlug, group, now)
	}
	key := getKey(channelID, modelSlug, group)
	c.mu.Lock()
	item, ok := c.items[key]
	c.mu.Unlock()
	if ok && item.expire.After(c.now()) {
		if item.miss {
			return nil, model.ErrNoRows
		}
		return item.price, nil
	}
	p, err := c.repo.Get(ctx, channelID, modelSlug, group, now)
	c.mu.Lock()
	defer c.mu.Unlock()
	if err != nil {
		if err == model.ErrNoRows {
			c.items[key] = cachedItem{miss: true, expire: c.now().Add(c.ttl)}
		}
		return nil, err
	}
	c.items[key] = cachedItem{price: p, expire: c.now().Add(c.ttl)}
	return p, nil
}

// MaxForGroupModel 见 Repo。
func (c *Cached) MaxForGroupModel(ctx context.Context, modelSlug, group string, now time.Time) (*Price, error) {
	if c == nil || c.repo == nil {
		return nil, model.ErrNoRows
	}
	if c.ttl == 0 {
		return c.repo.MaxForGroupModel(ctx, modelSlug, group, now)
	}
	key := maxKey(modelSlug, group)
	c.mu.Lock()
	item, ok := c.items[key]
	c.mu.Unlock()
	if ok && item.expire.After(c.now()) {
		if item.miss {
			return nil, model.ErrNoRows
		}
		return item.max, nil
	}
	p, err := c.repo.MaxForGroupModel(ctx, modelSlug, group, now)
	c.mu.Lock()
	defer c.mu.Unlock()
	if err != nil {
		if err == model.ErrNoRows {
			c.items[key] = cachedItem{miss: true, expire: c.now().Add(c.ttl)}
		}
		return nil, err
	}
	c.items[key] = cachedItem{max: p, expire: c.now().Add(c.ttl)}
	return p, nil
}

// Upsert 见 Repo。写后清缓存，保证改价立即生效。
func (c *Cached) Upsert(ctx context.Context, p *Price) error {
	if c == nil || c.repo == nil {
		return fmt.Errorf("cpricing: 未装配仓储")
	}
	if err := c.repo.Upsert(ctx, p); err != nil {
		return err
	}
	c.Invalidate()
	return nil
}

// Delete 见 Repo。
func (c *Cached) Delete(ctx context.Context, id uint64) error {
	if c == nil || c.repo == nil {
		return fmt.Errorf("cpricing: 未装配仓储")
	}
	if err := c.repo.Delete(ctx, id); err != nil {
		return err
	}
	c.Invalidate()
	return nil
}

// ListByChannel 见 Repo（不缓存）。
func (c *Cached) ListByChannel(ctx context.Context, channelID uint64) ([]Price, error) {
	if c == nil || c.repo == nil {
		return nil, fmt.Errorf("cpricing: 未装配仓储")
	}
	return c.repo.ListByChannel(ctx, channelID)
}

// ListAll 见 Repo（不缓存）。
func (c *Cached) ListAll(ctx context.Context) ([]Price, error) {
	if c == nil || c.repo == nil {
		return nil, fmt.Errorf("cpricing: 未装配仓储")
	}
	return c.repo.ListAll(ctx)
}

// Invalidate 清空缓存（改价、删除、以及后台批量操作后调用）。
func (c *Cached) Invalidate() {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.items = make(map[string]cachedItem)
	c.mu.Unlock()
}

// Unwrap 返回底层仓储（测试与后台直写用）。
func (c *Cached) Unwrap() Repo {
	if c == nil {
		return nil
	}
	return c.repo
}
