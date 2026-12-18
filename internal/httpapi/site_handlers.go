package httpapi

import (
	"encoding/json"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/gatehub/gatehub/internal/model"
)

// buildVersion 由 cmd/gateway 通过 SetBuildVersion 注入。
// 与内嵌站点（SetEmbeddedSite）同样走 setter，避免改动冻结文件 server.go。
var buildVersion = "dev"

// siteDefaultGroup 营销页价格口径：default 分组（与 /pricing 页默认一致）。
const siteDefaultGroup = "default"

// SetBuildVersion 设置对外展示的构建版本号（源码构建为 dev）。
func SetBuildVersion(v string) {
	if strings.TrimSpace(v) != "" {
		buildVersion = strings.TrimSpace(v)
	}
}

// siteVendor 供应商聚合行（label 只做展示，计数与 ID 全部来自目录）。
type siteVendor struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Count int    `json:"count"`
}

// siteModel 营销页可直接渲染的模型行；价格缺省为 null，前端必须显示「—」而不是兜底数字。
type siteModel struct {
	Slug        string `json:"slug"`
	Name        string `json:"name"`
	Vendor      string `json:"vendor"`
	VendorID    string `json:"vendor_id"`
	ContextLen  *int   `json:"context_len"`
	Tagline     string `json:"tagline"`
	PriceInput  *int64 `json:"price_input"`  // 微元 / 1K tokens（default 分组）
	PriceOutput *int64 `json:"price_output"` // 微元 / 1K tokens（default 分组）
}

// siteGroup 真实分组（倍率与限速来自 usergroup:* 设置，不来自前端常量）。
type siteGroup struct {
	Name        string  `json:"name"`
	DisplayName string  `json:"display_name"`
	Ratio       float64 `json:"ratio"`
	RPMLimit    int     `json:"rpm_limit"`
}

// vendorLabel 供应商展示名；未知供应商原样返回 ID，避免编造。
func vendorLabel(id string) string {
	switch strings.ToLower(strings.TrimSpace(id)) {
	case "openai":
		return "OpenAI"
	case "anthropic":
		return "Anthropic"
	case "gemini":
		return "Google"
	case "openai_compatible":
		return "OpenAI 兼容"
	case "azure":
		return "Azure"
	case "bedrock":
		return "AWS Bedrock"
	case "vertex":
		return "Vertex AI"
	default:
		return id
	}
}

// handleSiteSummary GET /api/v1/site
//
// 公开只读的「站点事实」接口。营销页上的每个数字（模型数 / 供应商 / 最低输出价 /
// 分组倍率与 RPM / 价格更新时间 / 构建版本）都从这里取；前端不保留任何手写兜底值，
// 取不到就显示「实时数据不可用」。数据全部来自存储与目录，不做任何估算或补数。
func (s *Server) handleSiteSummary(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	out := map[string]any{
		"version":        buildVersion,
		"currency":       s.currency(),
		"micro_per_yuan": s.microPerYuan(),
		"generated_at":   time.Now().UTC().Format(time.RFC3339),
		"models":         []siteModel{},
		"vendors":        []siteVendor{},
		"groups":         []siteGroup{},
		"pricing": map[string]any{
			"groups":        []string{},
			"rows":          0,
			"lowest_output": nil,
		},
	}
	if s.Cfg != nil {
		out["runtime_mode"] = s.Cfg.Runtime.Mode
		out["config_version"] = s.Cfg.Runtime.ConfigVersion
	}

	// [1] 目录（只统计公开模型）。
	var models []model.ModelInfo
	if s.Catalog != nil {
		list, err := s.Catalog.ListModels(ctx, true)
		if err != nil {
			writeError(w, model.Internal(err))
			return
		}
		models = list
	}

	// [2] 价格：每个 (slug, group) 取最新生效的一条。
	priceBySlug := map[string]*model.ModelPricing{}
	groupSet := map[string]struct{}{}
	var totalRows int64
	var updatedAt time.Time
	if s.Store != nil {
		all, err := s.Store.Pricing().ListAll(ctx)
		if err != nil {
			writeError(w, model.Internal(err))
			return
		}
		totalRows = int64(len(all))
		latest := map[[2]string]model.ModelPricing{}
		for _, p := range all {
			k := [2]string{p.ModelSlug, p.Group}
			if cur, ok := latest[k]; !ok || p.EffectiveFrom.After(cur.EffectiveFrom) {
				latest[k] = p
			}
			groupSet[p.Group] = struct{}{}
			if p.EffectiveFrom.After(updatedAt) {
				updatedAt = p.EffectiveFrom
			}
		}
		for k, p := range latest {
			if k[1] != siteDefaultGroup {
				continue
			}
			cp := p
			priceBySlug[k[0]] = &cp
		}
	}

	// [3] 模型行 + 供应商聚合。
	rows := make([]siteModel, 0, len(models))
	vendorCount := map[string]int{}
	var lowest *siteModel
	for _, m := range models {
		row := siteModel{
			Slug:       m.Slug,
			Name:       m.DisplayName,
			Vendor:     vendorLabel(m.Provider),
			VendorID:   m.Provider,
			ContextLen: m.ContextLen,
		}
		if m.Description != nil {
			row.Tagline = *m.Description
		}
		if p := priceBySlug[m.Slug]; p != nil {
			in, out := p.PriceInput, p.PriceOutput
			row.PriceInput, row.PriceOutput = &in, &out
		}
		rows = append(rows, row)
		vendorCount[labelOrID(m.Provider)]++

		// 最低输出价只在「有正输出价」的模型里比较：embedding 之类输出为 0 的模型
		// 不能宣称「0 元」，否则就是拿缺价当结论。
		if row.PriceOutput != nil && *row.PriceOutput > 0 {
			if lowest == nil || *row.PriceOutput < *lowest.PriceOutput {
				cp := row
				lowest = &cp
			}
		}
	}
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].PriceOutput == nil || rows[j].PriceOutput == nil {
			return rows[i].Slug < rows[j].Slug
		}
		return *rows[i].PriceOutput < *rows[j].PriceOutput
	})
	vendors := make([]siteVendor, 0, len(vendorCount))
	for label, count := range vendorCount {
		vendors = append(vendors, siteVendor{ID: strings.ToLower(label), Label: label, Count: count})
	}
	sort.Slice(vendors, func(i, j int) bool {
		if vendors[i].Count != vendors[j].Count {
			return vendors[i].Count > vendors[j].Count
		}
		return vendors[i].Label < vendors[j].Label
	})

	// [4] 分组：速率与倍率读 usergroup:* 设置（与鉴权/计费用的是同一份数据）。
	groups := []siteGroup{}
	var settingsAll map[string]string
	if s.Store != nil {
		all, err := s.Store.Settings().All(ctx)
		if err != nil {
			writeError(w, model.Internal(err))
			return
		}
		settingsAll = all
		names := make([]string, 0, len(all))
		for key := range all {
			if strings.HasPrefix(key, "usergroup:") {
				names = append(names, key)
			}
		}
		sort.Strings(names)
		for _, key := range names {
			var g model.UserGroup
			if err := json.Unmarshal([]byte(all[key]), &g); err != nil {
				continue // 坏数据跳过而不是编造默认值
			}
			groups = append(groups, siteGroup{
				Name:        g.Name,
				DisplayName: g.DisplayName,
				Ratio:       g.Ratio,
				RPMLimit:    g.RPMLimit,
			})
		}
	}

	priceGroups := make([]string, 0, len(groupSet))
	for g := range groupSet {
		priceGroups = append(priceGroups, g)
	}
	sort.Strings(priceGroups)

	pricing := map[string]any{
		"groups": priceGroups,
		"rows":   totalRows,
	}
	if !updatedAt.IsZero() {
		pricing["updated_at"] = updatedAt.UTC().Format(time.RFC3339)
	}
	if lowest != nil {
		pricing["lowest_output"] = map[string]any{
			"slug":         lowest.Slug,
			"name":         lowest.Name,
			"micro_per_1k": *lowest.PriceOutput,
		}
	}

	out["models"] = rows
	out["vendors"] = vendors
	out["groups"] = groups
	out["pricing"] = pricing
	out["model_count"] = len(rows)
	// 品牌信息：默认值只在服务端定义（前端不保留站点名/标题/页脚常量兜底）。
	out["branding"] = buildBranding(ctx, settingsAll, siteAssetsRepo)

	// 只读统计，允许边缘缓存 1 分钟；前端拿不到就显示「实时数据不可用」。
	w.Header().Set("Cache-Control", "public, max-age=60")
	writeJSON(w, http.StatusOK, out)
}

// labelOrID 供应商显示名（用于聚合键，避免同一供应商被拆成两行）。
func labelOrID(id string) string { return vendorLabel(id) }
