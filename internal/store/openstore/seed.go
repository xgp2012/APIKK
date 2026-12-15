package openstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/gatehub/gatehub/internal/model"
	"github.com/gatehub/gatehub/internal/store"
)

// seedGroups 内置分组（plan D-03）。
func seedGroups() []model.UserGroup {
	return []model.UserGroup{
		{Name: "default", DisplayName: "默认分组", Ratio: 1.0, IsDefault: true, Description: "标准计费倍率"},
		{Name: "vip", DisplayName: "VIP 分组", Ratio: 0.85, RPMLimit: 600, TPMLimit: 200000, Description: "0.85 倍率"},
		{Name: "svip", DisplayName: "SVIP 分组", Ratio: 0.75, RPMLimit: 1800, TPMLimit: 600000, Description: "0.75 倍率"},
		{Name: "free", DisplayName: "免费试用", Ratio: 1.0, RPMLimit: 3, TPMLimit: 20000, Description: "首日 5 元额度、RPM 3"},
	}
}

// seedModels 模型目录与定价（微元 / 1K tokens 占位值，后台可改）。
func seedModels() ([]model.ModelInfo, []model.ModelPricing) {
	now := time.Now().UTC()
	models := []model.ModelInfo{
		{Slug: "gpt-4o-mini", DisplayName: "GPT-4o mini", Provider: "openai", Modality: "text", ContextLen: intPtr(128000), MaxOutput: intPtr(16384), Features: []string{"vision", "tools", "json_mode", "streaming"}, IsPublic: true, SortOrder: 10},
		{Slug: "gpt-4o", DisplayName: "GPT-4o", Provider: "openai", Modality: "multimodal", ContextLen: intPtr(128000), MaxOutput: intPtr(16384), Features: []string{"vision", "tools", "json_mode", "streaming"}, IsPublic: true, SortOrder: 20},
		{Slug: "claude-3-5-sonnet", DisplayName: "Claude 3.5 Sonnet", Provider: "anthropic", Modality: "multimodal", ContextLen: intPtr(200000), MaxOutput: intPtr(8192), Features: []string{"vision", "tools", "streaming"}, IsPublic: true, SortOrder: 30},
		{Slug: "gemini-2.0-flash", DisplayName: "Gemini 2.0 Flash", Provider: "gemini", Modality: "multimodal", ContextLen: intPtr(1000000), MaxOutput: intPtr(8192), Features: []string{"vision", "tools", "streaming"}, IsPublic: true, SortOrder: 40},
		{Slug: "deepseek-chat", DisplayName: "DeepSeek Chat", Provider: "openai_compatible", Modality: "text", ContextLen: intPtr(65536), MaxOutput: intPtr(8192), Features: []string{"tools", "json_mode", "streaming"}, IsPublic: true, SortOrder: 50},
		{Slug: "text-embedding-3-small", DisplayName: "Text Embedding 3 Small", Provider: "openai", Modality: "embedding", ContextLen: intPtr(8191), Features: []string{"embedding"}, IsPublic: true, SortOrder: 60},
	}
	// 价格单位：微元 / 1K tokens（约等于 0.15 元/1M 输入）
	price := map[string][2]int64{
		"gpt-4o-mini":            {1500, 6000},
		"gpt-4o":                 {25000, 100000},
		"claude-3-5-sonnet":      {30000, 150000},
		"gemini-2.0-flash":       {750, 3000},
		"deepseek-chat":          {1000, 2000},
		"text-embedding-3-small": {200, 0},
	}
	var pricing []model.ModelPricing
	for _, g := range seedGroups() {
		for _, m := range models {
			p := price[m.Slug]
			pricing = append(pricing, model.ModelPricing{
				ModelSlug:     m.Slug,
				Group:         g.Name,
				Mode:          model.PricingModePerToken,
				PriceInput:    p[0],
				PriceOutput:   p[1],
				EffectiveFrom: now.Add(-24 * time.Hour),
			})
		}
	}
	return models, pricing
}

// Seed 幂等写入分组/模型/定价与站点设置（重复数据静默跳过）。
func Seed(ctx context.Context, st store.Store) error {
	var errs []error
	for _, g := range seedGroups() {
		b, err := json.Marshal(g)
		if err != nil {
			return err
		}
		if err := st.Settings().Set(ctx, "usergroup:"+g.Name, string(b)); err != nil {
			errs = append(errs, err)
		}
	}
	models, pricing := seedModels()
	for i := range models {
		if err := st.Models().Upsert(ctx, &models[i]); err != nil && !errors.Is(err, model.ErrDuplicate) {
			errs = append(errs, fmt.Errorf("模型 %s: %w", models[i].Slug, err))
		}
	}
	for i := range pricing {
		if err := st.Pricing().Upsert(ctx, &pricing[i]); err != nil && !errors.Is(err, model.ErrDuplicate) {
			errs = append(errs, fmt.Errorf("定价 %s/%s: %w", pricing[i].ModelSlug, pricing[i].Group, err))
		}
	}
	defaults := map[string]string{
		"site:name":                  "GateHub",
		"site:announcement":          "",
		"recharge:bonus":             `{"first_charge_bps":1000,"tiers":[{"min_micro":100000000,"bonus_micro":15000000},{"min_micro":500000000,"bonus_micro":100000000}]}`,
		"register:enabled":           "true",
		"register:need_email_verify": "true",
	}
	for k, v := range defaults {
		if err := st.Settings().Set(ctx, k, v); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func intPtr(v int) *int { return &v }
