package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gatehub/gatehub/internal/auth"
	"github.com/gatehub/gatehub/internal/config"
	"github.com/gatehub/gatehub/internal/model"
	"github.com/gatehub/gatehub/internal/store/mem"
)

// siteAssetTestServer 建一个带站点素材能力的测试服务器（mem store + 假管理员会话）。
func siteAssetTestServer(t *testing.T) (*Server, *mem.Store) {
	t.Helper()
	ctx := context.Background()
	cfg := config.Default()
	st, err := mem.Open(ctx, cfg)
	if err != nil {
		t.Fatalf("打开 mem store 失败: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	admin := &model.User{ID: 1, UUID: "admin-1", Username: "root", Role: model.RoleAdmin,
		Status: model.UserStatusActive, Group: "default"}
	fa := &fakeAuth{sessions: map[string]*auth.Principal{
		"tok-admin": {User: admin, Group: model.UserGroup{Name: "default", Ratio: 1}, Ratio: 1},
	}}
	srv := NewServer(Deps{Cfg: cfg, Store: st, Auth: fa})
	SetSiteAssets(st.SiteAssets())
	t.Cleanup(func() { SetSiteAssets(nil) })
	return srv, st
}

// pngUpload 一个魔数正确的最简 PNG（只校验魔数，不求能解码）。
func pngUpload() []byte {
	out := []byte{0x89, 'P', 'N', 'G', 0x0D, 0x0A, 0x1A, 0x0A}
	return append(out, bytes.Repeat([]byte{0x00}, 100)...)
}

// uploadAsset 以原始字节 body 上传（模拟浏览器直接发图片）。
func uploadAsset(t *testing.T, srv *Server, kind string, body []byte, withAuth bool) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/site/assets/"+kind, bytes.NewReader(body))
	req.Header.Set("Content-Type", "image/png")
	if withAuth {
		req.Header.Set("Authorization", "Bearer tok-admin")
	}
	rr := httptest.NewRecorder()
	srv.Router().ServeHTTP(rr, req)
	return rr
}

// TestSiteAssetLifecycle 上传 → 公开读取（含缓存头）→ 304 → 删除 → 404。
func TestSiteAssetLifecycle(t *testing.T) {
	srv, _ := siteAssetTestServer(t)

	// 未上传时公开读取是 404（而不是 200 空图）
	rr := httptest.NewRecorder()
	srv.Router().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/v1/site/assets/logo", nil))
	if rr.Code != http.StatusNotFound {
		t.Fatalf("未上传时应 404，实际 %d: %s", rr.Code, rr.Body.String())
	}

	body := pngUpload()
	up := uploadAsset(t, srv, "logo", body, true)
	if up.Code != http.StatusOK {
		t.Fatalf("上传失败 %d: %s", up.Code, up.Body.String())
	}
	var meta adminSiteAsset
	if err := json.Unmarshal(up.Body.Bytes(), &meta); err != nil {
		t.Fatalf("解析上传响应失败: %v", err)
	}
	if meta.Kind != "logo" || meta.ContentType != "image/png" || meta.Size != int64(len(body)) {
		t.Fatalf("上传响应不符合预期: %+v", meta)
	}
	if !strings.HasPrefix(meta.URL, "/api/v1/site/assets/logo?v=") {
		t.Fatalf("响应应带版本化访问地址: %q", meta.URL)
	}

	// 公开读取
	rr = httptest.NewRecorder()
	srv.Router().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, meta.URL, nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("公开读取失败 %d", rr.Code)
	}
	if got := rr.Header().Get("Content-Type"); got != "image/png" {
		t.Fatalf("content-type = %q", got)
	}
	if rr.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("缺少 nosniff")
	}
	if cc := rr.Header().Get("Cache-Control"); !strings.Contains(cc, "immutable") {
		t.Fatalf("素材应可长缓存，实际 %q", cc)
	}
	etag := rr.Header().Get("ETag")
	if etag == "" {
		t.Fatal("缺少 ETag")
	}
	if !bytes.Equal(rr.Body.Bytes(), body) {
		t.Fatal("返回字节与上传内容不一致")
	}

	// 条件请求 → 304
	req := httptest.NewRequest(http.MethodGet, meta.URL, nil)
	req.Header.Set("If-None-Match", etag)
	rr = httptest.NewRecorder()
	srv.Router().ServeHTTP(rr, req)
	if rr.Code != http.StatusNotModified {
		t.Fatalf("ETag 命中应 304，实际 %d", rr.Code)
	}

	// 删除 → 204，再删 → 404，公开读取 → 404
	rr = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodDelete, "/api/v1/admin/site/assets/logo", nil)
	req.Header.Set("Authorization", "Bearer tok-admin")
	srv.Router().ServeHTTP(rr, req)
	if rr.Code != http.StatusNoContent {
		t.Fatalf("删除应 204，实际 %d: %s", rr.Code, rr.Body.String())
	}

	rr = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodDelete, "/api/v1/admin/site/assets/logo", nil)
	req.Header.Set("Authorization", "Bearer tok-admin")
	srv.Router().ServeHTTP(rr, req)
	if rr.Code != http.StatusNotFound {
		t.Fatalf("重复删除应 404，实际 %d", rr.Code)
	}

	rr = httptest.NewRecorder()
	srv.Router().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/v1/site/assets/logo", nil))
	if rr.Code != http.StatusNotFound {
		t.Fatalf("删除后应 404，实际 %d", rr.Code)
	}
}

// TestSiteAssetUploadRejections 类型/大小/鉴权/槽位的拒绝路径。
func TestSiteAssetUploadRejections(t *testing.T) {
	srv, _ := siteAssetTestServer(t)

	// SVG：同源返回即是 XSS 通道，必须拒绝
	svg := []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`)
	if rr := uploadAsset(t, srv, "logo", svg, true); rr.Code != http.StatusBadRequest {
		t.Fatalf("SVG 应 400，实际 %d: %s", rr.Code, rr.Body.String())
	}
	if !strings.Contains(uploadAsset(t, srv, "logo", svg, true).Body.String(), "SVG") {
		t.Fatal("拒绝信息应说明不接受 SVG")
	}

	// 超限（512KB + 1 字节）
	big := append(pngUpload(), bytes.Repeat([]byte{0}, 512<<10)...)
	if rr := uploadAsset(t, srv, "logo", big, true); rr.Code != http.StatusBadRequest {
		t.Fatalf("超限应 400，实际 %d", rr.Code)
	}

	// 未知槽位
	if rr := uploadAsset(t, srv, "banner", pngUpload(), true); rr.Code != http.StatusBadRequest {
		t.Fatalf("未知槽位应 400，实际 %d", rr.Code)
	}

	// 未鉴权（上传是非 JSON 写入口，鉴权绝不能因此被绕过）
	if rr := uploadAsset(t, srv, "logo", pngUpload(), false); rr.Code != http.StatusUnauthorized {
		t.Fatalf("未鉴权应 401，实际 %d: %s", rr.Code, rr.Body.String())
	}
}

// TestSiteAssetList 管理端列表不回字节，只回元数据。
func TestSiteAssetList(t *testing.T) {
	srv, _ := siteAssetTestServer(t)
	if rr := uploadAsset(t, srv, "favicon", pngUpload(), true); rr.Code != http.StatusOK {
		t.Fatalf("上传失败 %d", rr.Code)
	}

	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/site/assets", nil)
	req.Header.Set("Authorization", "Bearer tok-admin")
	srv.Router().ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("列表失败 %d: %s", rr.Code, rr.Body.String())
	}
	if strings.Contains(rr.Body.String(), "base64") || len(rr.Body.String()) > 2000 {
		t.Fatalf("列表不应包含图片字节（响应 %d 字节）", len(rr.Body.Bytes()))
	}
	var payload struct {
		Data []adminSiteAsset `json:"data"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &payload); err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if len(payload.Data) != 1 || payload.Data[0].Kind != "favicon" {
		t.Fatalf("列表内容不符合预期: %+v", payload.Data)
	}
}

// TestSiteSummaryIncludesBranding /api/v1/site 的 branding 段落与设置/素材一致。
func TestSiteSummaryIncludesBranding(t *testing.T) {
	srv, st := siteAssetTestServer(t)
	ctx := context.Background()
	for key, value := range map[string]string{
		"site:name":          "Acme 网关",
		"site:title":         "{site} · {page}",
		"site:logo_url":      "https://cdn.example.com/logo.png",
		"site:support_email": "ops@example.com",
	} {
		if err := st.Settings().Set(ctx, key, value); err != nil {
			t.Fatalf("写入设置 %s 失败: %v", key, err)
		}
	}
	if rr := uploadAsset(t, srv, "favicon", pngUpload(), true); rr.Code != http.StatusOK {
		t.Fatalf("上传 favicon 失败 %d", rr.Code)
	}

	rr := httptest.NewRecorder()
	srv.Router().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/v1/site", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("site 接口失败 %d", rr.Code)
	}
	var payload struct {
		Branding struct {
			Name          string `json:"name"`
			TitleTemplate string `json:"title_template"`
			LogoURL       string `json:"logo_url"`
			LogoSource    string `json:"logo_source"`
			FaviconURL    string `json:"favicon_url"`
			FaviconSource string `json:"favicon_source"`
			SupportEmail  string `json:"support_email"`
			FooterText    string `json:"footer_text"`
		} `json:"branding"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &payload); err != nil {
		t.Fatalf("解析 site 响应失败: %v", err)
	}
	b := payload.Branding
	if b.Name != "Acme 网关" || b.TitleTemplate != "{site} · {page}" {
		t.Fatalf("branding 未跟随设置: %+v", b)
	}
	if b.LogoSource != "url" || b.LogoURL != "https://cdn.example.com/logo.png" {
		t.Fatalf("logo 外链未生效: %+v", b)
	}
	if b.FaviconSource != "asset" || !strings.HasPrefix(b.FaviconURL, "/api/v1/site/assets/favicon?v=") {
		t.Fatalf("favicon 上传后应走素材地址: %+v", b)
	}
	if b.SupportEmail != "ops@example.com" || b.FooterText == "" {
		t.Fatalf("联系方式/页脚未生效: %+v", b)
	}
}
