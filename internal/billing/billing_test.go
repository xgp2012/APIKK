package billing

import (
	"testing"
	"time"

	"github.com/gatehub/gatehub/internal/model"
	"github.com/gatehub/gatehub/internal/upstream"
)

func ptr(f float64) *float64 { return &f }

func TestCalcPerToken(t *testing.T) {
	p := &model.ModelPricing{
		Mode:           model.PricingModePerToken,
		PriceInput:     1500, // 1500 微元 / 1K tokens
		PriceOutput:    6000,
		PriceCacheRead: 150,
	}
	u := upstream.Usage{PromptTokens: 1000, CompletionTokens: 500, TotalTokens: 1500}
	got := Calc(p, u, 1.0, 1.0)
	// 1000*1500/1000 + 500*6000/1000 = 1500 + 3000 = 4500
	if got != 4500 {
		t.Fatalf("want 4500, got %d", got)
	}
}

func TestCalcGroupRatio(t *testing.T) {
	p := &model.ModelPricing{Mode: model.PricingModePerToken, PriceInput: 1000, PriceOutput: 0}
	u := upstream.Usage{PromptTokens: 1000, TotalTokens: 1000}
	if got := Calc(p, u, 0.85, 1.0); got != 850 {
		t.Fatalf("vip 0.85 倍率 want 850, got %d", got)
	}
	if got := Calc(p, u, 0.75, 2.0); got != 1500 {
		t.Fatalf("svip×model_ratio want 1500, got %d", got)
	}
}

func TestCalcCacheRead(t *testing.T) {
	p := &model.ModelPricing{
		Mode:           model.PricingModePerToken,
		PriceInput:     1000,
		PriceOutput:    2000,
		PriceCacheRead: 100, // 缓存读便宜 10 倍
	}
	u := upstream.Usage{PromptTokens: 1000, CacheReadTokens: 800, CompletionTokens: 100, TotalTokens: 1100}
	got := Calc(p, u, 1, 1)
	// 未缓存输入 200*1000/1000 = 200；缓存读 800*100/1000 = 80；输出 100*2000/1000 = 200 → 480
	if got != 480 {
		t.Fatalf("want 480, got %d", got)
	}
}

func TestCalcCacheReadExceedsPromptClamped(t *testing.T) {
	p := &model.ModelPricing{Mode: model.PricingModePerToken, PriceInput: 1000, PriceCacheRead: 0}
	u := upstream.Usage{PromptTokens: 100, CacheReadTokens: 500}
	// 缓存读超过 prompt 时钳制到 prompt，未缓存输入为 0，费用为 0（不得为负）
	if got := Calc(p, u, 1, 1); got != 0 {
		t.Fatalf("缓存读大于 prompt 时应钳制为 0 费用，got %d", got)
	}
}

func TestCalcPerCall(t *testing.T) {
	p := &model.ModelPricing{Mode: model.PricingModePerCall, PricePerCall: 10000}
	u := upstream.Usage{PromptTokens: 9999, CompletionTokens: 9999}
	if got := Calc(p, u, 1, 1); got != 10000 {
		t.Fatalf("按次计费 want 10000, got %d", got)
	}
	if got := Calc(p, u, 0.8, 1); got != 8000 {
		t.Fatalf("按次计费含倍率 want 8000, got %d", got)
	}
}

func TestCalcTiered(t *testing.T) {
	p := &model.ModelPricing{
		Mode: model.PricingModeTiered,
		Tiers: []model.Tier{
			{FromTokens: 0, PriceInput: 1000, PriceOutput: 2000},
			{FromTokens: 1_000_000, PriceInput: 500, PriceOutput: 1000},
		},
	}
	u := upstream.Usage{PromptTokens: 1000, TotalTokens: 1000}
	// 第一档：1000*1000/1000 = 1000
	if got := Calc(p, u, 1, 1); got != 1000 {
		t.Fatalf("第一档 want 1000, got %d", got)
	}
	u2 := upstream.Usage{PromptTokens: 2_000_000, TotalTokens: 2_000_000}
	// 第二档：2_000_000*500/1000 = 1_000_000
	if got := Calc(p, u2, 1, 1); got != 1_000_000 {
		t.Fatalf("第二档 want 1000000, got %d", got)
	}
}

func TestCalcNilPricing(t *testing.T) {
	if got := Calc(nil, upstream.Usage{PromptTokens: 10}, 1, 1); got != 0 {
		t.Fatalf("无定价应返回 0, got %d", got)
	}
}

func TestCalcCeilDirection(t *testing.T) {
	// 1 token @ 1500 微元/1K = 1.5 → ceil 2，绝不多收的取整是「向下」？
	// 规则：向上取整（plan 7.2「向上取整到 0.0001 元」），但单价小数位足够，
	// 这里验证 ceil 行为一致。
	p := &model.ModelPricing{Mode: model.PricingModePerToken, PriceInput: 1500}
	u := upstream.Usage{PromptTokens: 1, TotalTokens: 1}
	if got := Calc(p, u, 1, 1); got != 2 {
		t.Fatalf("ceil(1.5) 应为 2, got %d", got)
	}
}

func TestEstimateMaxCostAndMargin(t *testing.T) {
	p := &model.ModelPricing{Mode: model.PricingModePerToken, PriceInput: 1000, PriceOutput: 2000}
	est := EstimateMaxCost(p, 1000, 500, 1, 1)
	if est != 2000 {
		t.Fatalf("预扣估算 want 2000, got %d", est)
	}
	m := ApplySafetyMargin(est, 0.03)
	if m != 2060 {
		t.Fatalf("3%% 安全边际 want 2060, got %d", m)
	}
	if ApplySafetyMargin(est, 0) != 2000 {
		t.Fatal("边际为 0 时不应放大")
	}
}

func TestMicroToYuan(t *testing.T) {
	cases := []struct {
		micro int64
		want  float64
	}{
		{1_000_000, 1},
		{1_234_567, 1.2346},
		{0, 0},
		{1, 0.0001},
	}
	for _, c := range cases {
		if got := MicroToYuan(c.micro, 1_000_000); got != c.want {
			t.Fatalf("MicroToYuan(%d)=%v want %v", c.micro, got, c.want)
		}
	}
}

func TestMonthStart(t *testing.T) {
	ts := time.Date(2026, 12, 15, 20, 33, 0, 0, time.UTC)
	got := MonthStart(ts)
	want := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	if !got.Equal(want) {
		t.Fatalf("want %v got %v", want, got)
	}
}
