package httpapi

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/gatehub/gatehub/internal/model"
	"github.com/gatehub/gatehub/internal/siteassets"
)

// fakeSiteAssets 内存版素材仓储（只用于品牌组装与校验类单测）。
type fakeSiteAssets struct {
	items map[siteassets.Kind]*siteassets.Asset
	list  []*siteassets.Asset
	err   error
}

func (f *fakeSiteAssets) Put(_ context.Context, a *siteassets.Asset) error {
	if f.items == nil {
		f.items = map[siteassets.Kind]*siteassets.Asset{}
	}
	f.items[a.Kind] = a
	return nil
}

func (f *fakeSiteAssets) Get(_ context.Context, kind siteassets.Kind) (*siteassets.Asset, error) {
	if f.err != nil {
		return nil, f.err
	}
	if a, ok := f.items[kind]; ok {
		return a, nil
	}
	return nil, model.ErrNoRows
}

func (f *fakeSiteAssets) List(_ context.Context) ([]*siteassets.Asset, error) {
	if f.err != nil {
		return nil, f.err
	}
	if f.list != nil {
		return f.list, nil
	}
	out := make([]*siteassets.Asset, 0, len(f.items))
	for _, kind := range siteassets.AllKinds {
		if a, ok := f.items[kind]; ok {
			out = append(out, a)
		}
	}
	return out, nil
}

func (f *fakeSiteAssets) Delete(_ context.Context, kind siteassets.Kind) error {
	delete(f.items, kind)
	return nil
}

// TestBuildBrandingDefaults 没有任何配置时，服务端给出可用的品牌默认值（前端不再自带常量）。
func TestBuildBrandingDefaults(t *testing.T) {
	b := buildBranding(context.Background(), nil, nil)

	if b.Name != defaultBrandName {
		t.Fatalf("name = %q；want %q", b.Name, defaultBrandName)
	}
	if b.TitleTemplate != defaultTitleTemplate {
		t.Fatalf("title_template = %q；want %q", b.TitleTemplate, defaultTitleTemplate)
	}
	if b.Description != "" || b.ICP != "" || b.SupportEmail != "" {
		t.Fatalf("未配置时这些字段应为空: %+v", b)
	}
	if b.LogoSource != "none" || b.FaviconSource != "none" || b.OGImageSource != "none" {
		t.Fatalf("未上传也未填外链时 source 应为 none: %+v", b)
	}
	if len(b.Social) != 0 {
		t.Fatalf("社交链接应为空数组（不是 nil）: %+v", b.Social)
	}
	if !strings.Contains(b.FooterText, defaultBrandName) || !strings.Contains(b.FooterText, "©") {
		t.Fatalf("默认页脚应展开站点名与版权年: %q", b.FooterText)
	}
	if b.Assets == nil {
		t.Fatal("assets 必须是空 map 而不是 nil（前端直接索引）")
	}
}

// TestBuildBrandingFromSettings 文本配置直接生效。
func TestBuildBrandingFromSettings(t *testing.T) {
	settings := map[string]string{
		"site:name":          "Acme 网关",
		"site:title":         "{site} — {page}",
		"site:description":   "内部统一模型入口",
		"site:logo_url":      "https://cdn.example.com/logo.png",
		"site:favicon_url":   "/static/favicon.ico",
		"site:og_image_url":  "https://cdn.example.com/og.png",
		"site:footer_text":   "© {year} {site} · 内部使用",
		"site:icp":           "京ICP备 00000000 号",
		"site:support_email": "ops@example.com",
		"site:social":        `[{"label":"GitHub","url":"https://github.com/acme"}]`,
	}
	b := buildBranding(context.Background(), settings, nil)

	if b.Name != "Acme 网关" || b.TitleTemplate != "{site} — {page}" {
		t.Fatalf("name/template 未生效: %+v", b)
	}
	if b.LogoSource != "url" || b.LogoURL != "https://cdn.example.com/logo.png" {
		t.Fatalf("logo 外链未生效: %+v", b)
	}
	if b.FaviconSource != "url" || b.FaviconURL != "/static/favicon.ico" {
		t.Fatalf("favicon 站内路径未生效: %+v", b)
	}
	if !strings.Contains(b.FooterText, "Acme 网关") || !strings.Contains(b.FooterText, "内部使用") {
		t.Fatalf("页脚占位符未展开: %q", b.FooterText)
	}
	if len(b.Social) != 1 || b.Social[0].Label != "GitHub" {
		t.Fatalf("社交链接未生效: %+v", b.Social)
	}
}

// TestBuildBrandingAssetBeatsURL 上传素材优先于外链（并且带上内容哈希版本参数）。
func TestBuildBrandingAssetBeatsURL(t *testing.T) {
	asset := &siteassets.Asset{
		Kind:        siteassets.KindLogo,
		ContentType: "image/png",
		SHA256:      strings.Repeat("a", 64),
		Size:        123,
		UpdatedAt:   time.Date(2026, 12, 18, 1, 2, 3, 0, time.UTC),
	}
	repo := &fakeSiteAssets{items: map[siteassets.Kind]*siteassets.Asset{siteassets.KindLogo: asset}}
	settings := map[string]string{
		"site:logo_url": "https://cdn.example.com/logo.png",
		"site:name":     "Acme",
	}
	b := buildBranding(context.Background(), settings, repo)

	if b.LogoSource != "asset" {
		t.Fatalf("上传素材应优先于外链，实际 source=%q url=%q", b.LogoSource, b.LogoURL)
	}
	if !strings.Contains(b.LogoURL, "?v="+strings.Repeat("a", 12)) {
		t.Fatalf("素材 URL 应带内容版本参数: %q", b.LogoURL)
	}
	meta := b.Assets["logo"]
	if meta == nil || meta.Size != 123 || meta.ContentType != "image/png" {
		t.Fatalf("素材元数据缺失: %+v", meta)
	}
}

// TestBuildBrandingToleratesQuotedSettings 历史数据/直接写库可能留下带引号的 JSON 字符串，
// 品牌值不能被引号包住（否则站点名会显示成 "Acme"）。
func TestBuildBrandingToleratesQuotedSettings(t *testing.T) {
	b := buildBranding(context.Background(), map[string]string{
		"site:name":        `"Acme 网关"`,
		"site:icp":         `"京ICP备 00000000 号"`,
		"site:footer_text": `"© {year} {site}"`,
	}, nil)
	if b.Name != "Acme 网关" {
		t.Fatalf("name = %q", b.Name)
	}
	if b.ICP != "京ICP备 00000000 号" {
		t.Fatalf("icp = %q", b.ICP)
	}
	if !strings.HasPrefix(b.FooterText, "© ") || strings.Contains(b.FooterText, `"`) {
		t.Fatalf("页脚不应带引号: %q", b.FooterText)
	}
}

// TestBuildBrandingIgnoresUnsafeURLs 非 http(s)/站内 的地址一律不采用（避免 javascript: / data: 注入）。
func TestBuildBrandingIgnoresUnsafeURLs(t *testing.T) {
	settings := map[string]string{
		"site:logo_url":     "javascript:alert(1)",
		"site:favicon_url":  "data:image/png;base64,AAAA",
		"site:og_image_url": "//evil.example.com/x.png",
		"site:social":       `[{"label":"bad","url":"javascript:alert(1)"}]`,
	}
	b := buildBranding(context.Background(), settings, nil)
	if b.LogoSource != "none" || b.FaviconSource != "none" || b.OGImageSource != "none" {
		t.Fatalf("不安全地址不应被采用: %+v", b)
	}
	if len(b.Social) != 0 {
		t.Fatalf("不安全的社交链接应被丢弃: %+v", b.Social)
	}
}

// TestValidateBrandingSettings 后台写入时的拦截规则。
func TestValidateBrandingSettings(t *testing.T) {
	cases := []struct {
		name    string
		updates map[string]string
		wantErr bool
	}{
		{"标题模板缺占位符", map[string]string{"site:title": "GateHub"}, true},
		{"标题模板合法", map[string]string{"site:title": "{page} · {site}"}, false},
		{"清空标题模板", map[string]string{"site:title": ""}, false},
		{"logo 非法协议", map[string]string{"site:logo_url": "javascript:alert(1)"}, true},
		{"logo 站内路径", map[string]string{"site:logo_url": "/assets/logo.png"}, false},
		{"logo 协议相对", map[string]string{"site:logo_url": "//cdn.example.com/a.png"}, true},
		{"社交链接不是数组", map[string]string{"site:social": `{"label":"x"}`}, true},
		{"社交链接合法", map[string]string{"site:social": `[{"label":"Docs","url":"https://docs.example.com"}]`}, false},
		{"社交链接过多", map[string]string{"site:social": socialJSON(9)}, true},
		{"客服邮箱非法", map[string]string{"site:support_email": "not-an-email"}, true},
		{"名称含控制字符", map[string]string{"site:name": "Ac\x1bme"}, true},
		{"名称过长", map[string]string{"site:name": strings.Repeat("长", maxBrandTextLen)}, true},
		{"与品牌无关的键放行", map[string]string{"pay:epay_enabled": "false"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := validateBrandingSettings(tc.updates)
			if tc.wantErr && err == nil {
				t.Fatalf("期望被拒绝，实际通过")
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("不应被拒绝: %v", err)
			}
		})
	}
}

// socialJSON 生成 n 条合法社交链接。
func socialJSON(n int) string {
	items := make([]string, 0, n)
	for i := 0; i < n; i++ {
		items = append(items, `{"label":"L","url":"https://example.com"}`)
	}
	return "[" + strings.Join(items, ",") + "]"
}

// TestRenderFooter 只替换已知占位符，未知原样保留（不猜）。
func TestRenderFooter(t *testing.T) {
	got := renderFooter("© {year} {site} · {unknown}", "Acme", 2026)
	if !strings.Contains(got, "Acme") || !strings.Contains(got, "2026") {
		t.Fatalf("已知占位符未展开: %q", got)
	}
	if !strings.Contains(got, "{unknown}") {
		t.Fatalf("未知占位符应原样保留: %q", got)
	}
}

// TestTruncateBytesKeepsUTF8 截断不能把中文切成半个字符。
func TestTruncateBytesKeepsUTF8(t *testing.T) {
	s := strings.Repeat("站点", 50) // 每字 3 字节
	got := truncateBytes(s, 7)    // 落在第二个字符内部
	if strings.Contains(got, "\ufffd") {
		t.Fatalf("出现替换字符，说明切坏了: %q", got)
	}
	if len(got) > 7 {
		t.Fatalf("超长: %d 字节", len(got))
	}
	for _, r := range got {
		if r == 0xFFFD {
			t.Fatalf("非法 UTF-8: %q", got)
		}
	}
}
