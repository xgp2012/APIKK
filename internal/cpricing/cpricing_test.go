package cpricing

import (
	"context"
	"testing"
	"time"

	"github.com/gatehub/gatehub/internal/model"
)

func ptr(p Price) *Price { return &p }

// TestResolvePrefersChannelPriceAndDropsRatios 「完全替代倍率」的核心断言：
// 命中渠道价时，倍率必须被置 1，而不是与渠道价相乘。
func TestResolvePrefersChannelPriceAndDropsRatios(t *testing.T) {
	global := &model.ModelPricing{
		ModelSlug: "gpt-4o-mini", Group: "default",
		Mode: model.PricingModePerToken, PriceInput: 1000, PriceOutput: 4000,
	}
	channel := ptr(Price{
		ChannelID: 7, ModelSlug: "gpt-4o-mini", Group: "default",
		Mode: model.PricingModePerToken, PriceInput: 900, PriceOutput: 3600,
	})

	got, ratio, modelRatio, src := Resolve(global, channel, 0.85, 1.2)
	if src != SourceChannel {
		t.Fatalf("source = %q；want %q", src, SourceChannel)
	}
	if ratio != 1 || modelRatio != 1 {
		t.Fatalf("倍率 = %v/%v；want 1/1（渠道价不乘倍率）", ratio, modelRatio)
	}
	if got.PriceInput != 900 || got.PriceOutput != 3600 {
		t.Fatalf("定价 = %d/%d；want 渠道价 900/3600", got.PriceInput, got.PriceOutput)
	}

	// 未命中渠道价：回落到全局价并保留倍率。
	got2, ratio2, modelRatio2, src2 := Resolve(global, nil, 0.85, 1.2)
	if src2 != SourceGlobal {
		t.Fatalf("source = %q；want %q", src2, SourceGlobal)
	}
	if ratio2 != 0.85 || modelRatio2 != 1.2 {
		t.Fatalf("倍率 = %v/%v；want 0.85/1.2", ratio2, modelRatio2)
	}
	if got2.PriceInput != 1000 {
		t.Fatalf("定价应为全局价，实际 %d", got2.PriceInput)
	}
}

// fakeRepo 极简仓储，用于缓存行为测试。
type fakeRepo struct {
	gets     int
	maxes    int
	upserts  int
	lastGet  *Price
	invalids int
}

func (f *fakeRepo) Upsert(context.Context, *Price) error { f.upserts++; return nil }
func (f *fakeRepo) Get(_ context.Context, channelID uint64, slug, group string, _ time.Time) (*Price, error) {
	f.gets++
	if f.lastGet == nil {
		return nil, model.ErrNoRows
	}
	cp := *f.lastGet
	return &cp, nil
}
func (f *fakeRepo) ListByChannel(context.Context, uint64) ([]Price, error) { return nil, nil }
func (f *fakeRepo) ListAll(context.Context) ([]Price, error)               { return nil, nil }
func (f *fakeRepo) MaxForGroupModel(_ context.Context, slug, group string, _ time.Time) (*Price, error) {
	f.maxes++
	if f.lastGet == nil {
		return nil, model.ErrNoRows
	}
	cp := *f.lastGet
	return &cp, nil
}
func (f *fakeRepo) Delete(context.Context, uint64) error { return nil }

// TestCachedAvoidsRepeatedLookupsAndInvalidatesOnWrite 缓存必须命中、且写入后失效。
func TestCachedAvoidsRepeatedLookupsAndInvalidatesOnWrite(t *testing.T) {
	repo := &fakeRepo{lastGet: ptr(Price{ChannelID: 1, ModelSlug: "m", Group: "default", PriceInput: 10})}
	c := NewCached(repo, time.Minute)
	now := time.Now().UTC()

	for i := 0; i < 3; i++ {
		if _, err := c.Get(context.Background(), 1, "m", "default", now); err != nil {
			t.Fatalf("Get 失败: %v", err)
		}
	}
	if repo.gets != 1 {
		t.Fatalf("底层 Get 调用 %d 次；want 1（其余命中缓存）", repo.gets)
	}

	if err := c.Upsert(context.Background(), ptr(Price{ChannelID: 1, ModelSlug: "m", Group: "default"})); err != nil {
		t.Fatalf("Upsert 失败: %v", err)
	}
	if _, err := c.Get(context.Background(), 1, "m", "default", now); err != nil {
		t.Fatalf("改价后 Get 失败: %v", err)
	}
	if repo.gets != 2 {
		t.Fatalf("改价后底层 Get 共 %d 次；want 2（写后必须失效）", repo.gets)
	}
}

// TestCachedCachesMiss 未配置时也要缓存「没有」，否则热路径会反复查空表。
func TestCachedCachesMiss(t *testing.T) {
	repo := &fakeRepo{}
	c := NewCached(repo, time.Minute)
	now := time.Now().UTC()
	for i := 0; i < 5; i++ {
		if _, err := c.Get(context.Background(), 2, "m", "vip", now); err != model.ErrNoRows {
			t.Fatalf("want ErrNoRows，got %v", err)
		}
	}
	if repo.gets != 1 {
		t.Fatalf("底层 Get 调用 %d 次；want 1（miss 也缓存）", repo.gets)
	}
}

// TestPriceToModelPricingKeepsUnitSemantics 单位口径不能变：微元 / 1K tokens。
func TestPriceToModelPricingKeepsUnitSemantics(t *testing.T) {
	p := ptr(Price{ModelSlug: "m", Group: "vip", PriceInput: 1234, PriceOutput: 5678, PricePerCall: 9})
	mp := p.ToModelPricing()
	if mp.PriceInput != 1234 || mp.PriceOutput != 5678 || mp.PricePerCall != 9 {
		t.Fatalf("单位或数值被改写: %+v", mp)
	}
	if mp.Group != "vip" || mp.ModelSlug != "m" {
		t.Fatalf("分组/模型被改写: %+v", mp)
	}
	if mp.Mode != model.PricingModePerToken {
		t.Fatalf("默认 mode = %q；want per_token", mp.Mode)
	}
}
