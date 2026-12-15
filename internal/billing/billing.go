// Package billing 实现计费算法。所有金额为 int64 微元，任何计算不得引入浮点累加误差，
// 只在最后一次乘法后向上取整（ceil），保证「不多收」的取整方向一致。
package billing

import (
	"math"
	"time"

	"github.com/gatehub/gatehub/internal/model"
	"github.com/gatehub/gatehub/internal/upstream"
)

// Params 计费参数（来自配置）。
type Params struct {
	MicroPerYuan int64
	SafetyMargin float64
}

// Calc 计算一次请求的费用（微元）。
//
// 公式（plan 7.2）：
//
//	cost = ceil( (prompt-cache_read)*price_input/1000
//	           + cache_read*price_cache_read/1000
//	           + completion*price_output/1000
//	           + reasoning*price_reasoning/1000
//	           + per_call ) × group_ratio × model_ratio × time_ratio
func Calc(p *model.ModelPricing, u upstream.Usage, groupRatio, modelRatio float64) int64 {
	if p == nil {
		return 0
	}
	if groupRatio <= 0 {
		groupRatio = 1
	}
	if modelRatio <= 0 {
		modelRatio = 1
	}
	if p.Mode == model.PricingModePerCall {
		return int64(math.Ceil(float64(p.PricePerCall) * groupRatio * modelRatio))
	}
	if p.Mode == model.PricingModeTiered {
		if t := pickTier(p.Tiers, u.TotalTokens); t != nil {
			return calcToken(t.PriceInput, t.PriceOutput, 0, 0, u, p.PricePerCall, groupRatio, modelRatio)
		}
	}
	cacheRead := u.CacheReadTokens
	if cacheRead > u.PromptTokens {
		cacheRead = u.PromptTokens
	}
	return calcToken(p.PriceInput, p.PriceOutput, p.PriceCacheRead, p.PriceReasoning, u, p.PricePerCall, groupRatio, modelRatio)
}

// calcToken 按 token 计价（单价为「微元/1K tokens」）。
func calcToken(priceIn, priceOut, priceCacheRead, priceReasoning int64, u upstream.Usage, perCall int64, groupRatio, modelRatio float64) int64 {
	cacheRead := u.CacheReadTokens
	if cacheRead > u.PromptTokens {
		cacheRead = u.PromptTokens
	}
	billableIn := u.PromptTokens - cacheRead
	if billableIn < 0 {
		billableIn = 0
	}
	// 全部用整数「微元 × token」累加，最后除 1000 并向上取整。
	nano := int64(billableIn)*priceIn +
		int64(cacheRead)*priceCacheRead +
		int64(u.CompletionTokens)*priceOut +
		int64(u.ReasoningTokens)*priceReasoning +
		perCall*1000
	if nano <= 0 {
		return 0
	}
	// 先乘倍率（浮点仅用于倍率相乘，误差 < 1 微元可控），再 ceil。
	scaled := float64(nano) / 1000.0 * groupRatio * modelRatio
	return int64(math.Ceil(scaled))
}

// pickTier 选择阶梯：按本自然月累计 token 落在哪一档（from_tokens 升序）。
func pickTier(tiers []model.Tier, monthTokens int) *model.Tier {
	if len(tiers) == 0 {
		return nil
	}
	var chosen *model.Tier
	for i := range tiers {
		if monthTokens >= tiers[i].FromTokens {
			chosen = &tiers[i]
		}
	}
	if chosen == nil {
		chosen = &tiers[0]
	}
	return chosen
}

// EstimateMaxCost 预估「最坏情况」费用，用于预扣。
// 输入按实际 prompt token，输出按 MaxTokens 上限。
func EstimateMaxCost(p *model.ModelPricing, promptTokens, maxOutputTokens int, groupRatio, modelRatio float64) int64 {
	if p == nil {
		return 0
	}
	u := upstream.Usage{PromptTokens: promptTokens, CompletionTokens: maxOutputTokens}
	u.TotalTokens = promptTokens + maxOutputTokens
	return Calc(p, u, groupRatio, modelRatio)
}

// ApplySafetyMargin 预扣时加安全边际（默认 +3%），结算时按实际退还差额。
func ApplySafetyMargin(micro int64, margin float64) int64 {
	if margin <= 0 {
		return micro
	}
	return int64(math.Ceil(float64(micro) * (1 + margin)))
}

// MicroToYuan 微元转「元」字符串（4 位小数，向上取整）。
func MicroToYuan(micro int64, microPerYuan int64) float64 {
	if microPerYuan <= 0 {
		microPerYuan = 1_000_000
	}
	return math.Ceil(float64(micro)*10000/float64(microPerYuan)) / 10000
}

// MonthStart 返回给定时间所在自然月的起始（UTC）。
func MonthStart(t time.Time) time.Time {
	y, m, _ := t.UTC().Date()
	return time.Date(y, m, 1, 0, 0, 0, 0, time.UTC)
}
