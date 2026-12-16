package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gatehub/gatehub/internal/config"
	"github.com/gatehub/gatehub/internal/model"
	"github.com/gatehub/gatehub/internal/store"
	"github.com/gatehub/gatehub/internal/store/mem"
)

// siteCatalog 直接用 mem store 作为目录源，避免为测试引入缓存层。
type siteCatalog struct{ st store.Store }

func (c siteCatalog) ListModels(ctx context.Context, publicOnly bool) ([]model.ModelInfo, error) {
	return c.st.Models().List(ctx, publicOnly)
}

func (c siteCatalog) Pricing(ctx context.Context, slug, group string) (*model.ModelPricing, error) {
	return c.st.Pricing().Get(ctx, slug, group, time.Now().UTC())
}

type siteSummary struct {
	Version      string `json:"version"`
	ModelCount   int    `json:"model_count"`
	Currency     string `json:"currency"`
	MicroPerYuan int64  `json:"micro_per_yuan"`
	Models       []struct {
		Slug        string `json:"slug"`
		Name        string `json:"name"`
		Vendor      string `json:"vendor"`
		ContextLen  *int   `json:"context_len"`
		PriceInput  *int64 `json:"price_input"`
		PriceOutput *int64 `json:"price_output"`
	} `json:"models"`
	Vendors []struct {
		Label string `json:"label"`
		Count int    `json:"count"`
	} `json:"vendors"`
	Groups []struct {
		Name     string  `json:"name"`
		Ratio    float64 `json:"ratio"`
		RPMLimit int     `json:"rpm_limit"`
	} `json:"groups"`
	Pricing struct {
		Groups      []string `json:"groups"`
		Rows        int64    `json:"rows"`
		UpdatedAt   string   `json:"updated_at"`
		LowestOutpt *struct {
			Slug       string `json:"slug"`
			MicroPer1k int64  `json:"micro_per_1k"`
		} `json:"lowest_output"`
	} `json:"pricing"`
}

func getSiteSummary(t *testing.T, srv *Server) (siteSummary, *httptest.ResponseRecorder) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/site", nil)
	rr := httptest.NewRecorder()
	srv.Router().ServeHTTP(rr, req)
	var got siteSummary
	if rr.Code == http.StatusOK {
		if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil {
			t.Fatalf("解析 /site 响应失败: %v（body=%s）", err, rr.Body.String())
		}
	}
	return got, rr
}

// TestSiteSummaryReflectsStore 断言 /api/v1/site 的每个数字都来自存储，不是常量。
// 故意先改一条价格再看响应是否跟着变——常量实现会立刻失败。
func TestSiteSummaryReflectsStore(t *testing.T) {
	ctx := context.Background()
	cfg := config.Default()
	st, err := mem.Open(ctx, cfg)
	if err != nil {
		t.Fatalf("打开 mem store 失败: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	SetBuildVersion("9.9.9-test")
	t.Cleanup(func() { SetBuildVersion("dev") })

	srv := NewServer(Deps{Cfg: cfg, Store: st, Catalog: siteCatalog{st}})
	got, rr := getSiteSummary(t, srv)

	if rr.Code != http.StatusOK {
		t.Fatalf("状态码 = %d；want 200（body=%s）", rr.Code, rr.Body.String())
	}
	if ct := rr.Header().Get("Content-Type"); ct == "" || ct[:16] != "application/json" {
		t.Fatalf("Content-Type = %q；want application/json", ct)
	}
	if cc := rr.Header().Get("Cache-Control"); cc == "" {
		t.Fatalf("缺少 Cache-Control（营销页应允许短缓存）")
	}
	if got.Version != "9.9.9-test" {
		t.Fatalf("version = %q；want 注入值", got.Version)
	}

	// 模型数与目录一致（不接受硬编码）。
	models, err := st.Models().List(ctx, true)
	if err != nil {
		t.Fatalf("读取目录失败: %v", err)
	}
	if got.ModelCount != len(models) || len(got.Models) != len(models) {
		t.Fatalf("model_count=%d len(models)=%d；目录=%d", got.ModelCount, len(got.Models), len(models))
	}

	// 每行价格必须来自 default 分组定价；缺失时必须是 null 而不是 0。
	priced := 0
	var computedLowest int64
	var computedLowestSlug string
	for _, row := range got.Models {
		p, err := st.Pricing().Get(ctx, row.Slug, "default", time.Now().UTC())
		if err != nil || p == nil {
			if row.PriceOutput != nil {
				t.Fatalf("%s 无 default 定价却返回了 price_output=%d", row.Slug, *row.PriceOutput)
			}
			continue
		}
		if row.PriceInput == nil || *row.PriceInput != p.PriceInput {
			t.Fatalf("%s price_input 与存储不一致", row.Slug)
		}
		if row.PriceOutput == nil || *row.PriceOutput != p.PriceOutput {
			t.Fatalf("%s price_output 与存储不一致", row.Slug)
		}
		priced++
		if p.PriceOutput > 0 && (computedLowest == 0 || p.PriceOutput < computedLowest) {
			computedLowest, computedLowestSlug = p.PriceOutput, row.Slug
		}
	}
	if priced != len(got.Models) {
		t.Fatalf("定价行数 %d != 模型数 %d", priced, len(got.Models))
	}

	// 最低输出价必须是真实最小值（输出为 0 的 embedding 不参与）。
	if got.Pricing.LowestOutpt == nil {
		t.Fatalf("缺少 lowest_output")
	}
	if got.Pricing.LowestOutpt.MicroPer1k != computedLowest || got.Pricing.LowestOutpt.Slug != computedLowestSlug {
		t.Fatalf("lowest_output = %s/%d；want %s/%d",
			got.Pricing.LowestOutpt.Slug, got.Pricing.LowestOutpt.MicroPer1k, computedLowestSlug, computedLowest)
	}

	// 分组倍率/限速必须与 usergroup:* 设置一致。
	if len(got.Groups) == 0 {
		t.Fatalf("groups 为空")
	}
	for _, g := range got.Groups {
		raw, err := st.Settings().Get(ctx, "usergroup:"+g.Name)
		if err != nil {
			t.Fatalf("缺少分组设置 %s: %v", g.Name, err)
		}
		var want model.UserGroup
		if err := json.Unmarshal([]byte(raw), &want); err != nil {
			t.Fatalf("解析分组设置失败: %v", err)
		}
		if g.Ratio != want.Ratio || g.RPMLimit != want.RPMLimit {
			t.Fatalf("分组 %s = %v/%d；want %v/%d", g.Name, g.Ratio, g.RPMLimit, want.Ratio, want.RPMLimit)
		}
	}
	if _, err := time.Parse(time.RFC3339, got.Pricing.UpdatedAt); err != nil {
		t.Fatalf("updated_at 非法: %q", got.Pricing.UpdatedAt)
	}

	// 改价后响应必须跟着变（证明没有缓存常量）。
	newOut := int64(777)
	if err := st.Pricing().Upsert(ctx, &model.ModelPricing{
		ModelSlug:     models[0].Slug,
		Group:         "default",
		Mode:          model.PricingModePerToken,
		PriceInput:    1,
		PriceOutput:   newOut,
		EffectiveFrom: time.Now().UTC().Add(time.Second),
	}); err != nil {
		t.Fatalf("改价失败: %v", err)
	}
	time.Sleep(1100 * time.Millisecond) // Upsert 以 effective_from 生效
	after, _ := getSiteSummary(t, srv)
	for _, row := range after.Models {
		if row.Slug == models[0].Slug {
			if row.PriceOutput == nil || *row.PriceOutput != newOut {
				t.Fatalf("%s 改价后 price_output=%v；want %d", row.Slug, row.PriceOutput, newOut)
			}
			return
		}
	}
	t.Fatalf("改价后的模型未出现在响应中")
}

// TestSiteSummaryWithoutDataHasNoFabricatedNumbers 断言空依赖时不编造任何数字。
func TestSiteSummaryWithoutDataHasNoFabricatedNumbers(t *testing.T) {
	srv := NewServer(Deps{Cfg: config.Default()})
	got, rr := getSiteSummary(t, srv)
	if rr.Code != http.StatusOK {
		t.Fatalf("状态码 = %d；want 200", rr.Code)
	}
	if got.ModelCount != 0 || len(got.Models) != 0 || len(got.Vendors) != 0 || len(got.Groups) != 0 {
		t.Fatalf("无数据时出现了编造内容: %+v", got)
	}
	if got.Pricing.LowestOutpt != nil {
		t.Fatalf("无数据时不应有 lowest_output")
	}
	if got.Pricing.UpdatedAt != "" {
		t.Fatalf("无数据时不应有 updated_at: %q", got.Pricing.UpdatedAt)
	}
}
