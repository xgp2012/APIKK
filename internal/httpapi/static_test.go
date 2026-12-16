package httpapi

import (
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/gatehub/gatehub/internal/config"
)

// newStaticTestServer 构造只挂静态站点的最小 Server（不依赖 store/auth）。
func newStaticTestServer(t *testing.T, dir string) http.Handler {
	t.Helper()
	cfg := &config.Config{}
	cfg.Server.StaticDir = dir
	s := &Server{Cfg: cfg}
	return s.Router()
}

// seedStaticDir 造一个形似 Nuxt 产物的目录。
func seedStaticDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	files := map[string]string{
		"index.html":          "<html><body>root-index</body></html>",
		"pricing/index.html":  "<html><body>pricing-page</body></html>",
		"_nuxt/app.abc123.js": "console.log('nuxt')",
		"_nuxt/entry.css":     "body{color:#000}",
		"robots.txt":          "User-agent: *",
	}
	for name, content := range files {
		full := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatalf("write: %v", err)
		}
	}
	return dir
}

func TestStaticSiteServesFilesAndFallback(t *testing.T) {
	h := newStaticTestServer(t, seedStaticDir(t))

	cases := []struct {
		name       string
		method     string
		path       string
		accept     string
		wantStatus int
		wantBody   string
		wantCache  string
	}{
		{"根路径", http.MethodGet, "/", "text/html", 200, "root-index", "no-cache"},
		{"预渲染目录页", http.MethodGet, "/pricing", "text/html", 200, "pricing-page", "no-cache"},
		{"哈希资源长缓存", http.MethodGet, "/_nuxt/app.abc123.js", "*/*", 200, "console.log", "immutable"},
		{"普通静态文件", http.MethodGet, "/robots.txt", "*/*", 200, "User-agent", "max-age=3600"},
		{"未命中页面回退 index", http.MethodGet, "/console/tokens", "text/html", 200, "root-index", "no-cache"},
		{"未命中资源不回退", http.MethodGet, "/missing.png", "image/png", 404, "", ""},
		{"POST 不回退", http.MethodPost, "/console", "text/html", 405, "", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			req := httptest.NewRequest(c.method, c.path, nil)
			req.Header.Set("Accept", c.accept)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != c.wantStatus {
				t.Fatalf("status = %d, want %d (body=%s)", rec.Code, c.wantStatus, rec.Body.String())
			}
			if c.wantBody != "" && !strings.Contains(rec.Body.String(), c.wantBody) {
				t.Fatalf("body 未包含 %q: %s", c.wantBody, rec.Body.String())
			}
			if c.wantCache != "" {
				got := rec.Header().Get("Cache-Control")
				if !strings.Contains(got, c.wantCache) {
					t.Fatalf("Cache-Control = %q, 期望包含 %q", got, c.wantCache)
				}
			}
		})
	}
}

func TestStaticSiteDisabledWhenUnset(t *testing.T) {
	h := newStaticTestServer(t, "")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("未配置 static_dir 时应 404，实际 %d", rec.Code)
	}
}

func TestStaticSiteMissingDirDoesNotPanic(t *testing.T) {
	h := newStaticTestServer(t, filepath.Join(t.TempDir(), "nope"))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("目录不存在时应 404，实际 %d", rec.Code)
	}
}

// 数据面与控制面必须优先于静态通配路由（防止静态站点抢走 API）。
func TestStaticSiteDoesNotShadowAPI(t *testing.T) {
	h := newStaticTestServer(t, seedStaticDir(t))
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader("{}"))
	req.Header.Set("Accept", "text/html")
	h.ServeHTTP(rec, req)
	if rec.Code == http.StatusOK && strings.Contains(rec.Body.String(), "root-index") {
		t.Fatal("静态站点不应吞掉 /api/v1 路由")
	}
	if ct := rec.Header().Get("Content-Type"); strings.HasPrefix(ct, "text/html") {
		t.Fatalf("/api/v1 返回了 HTML（%s），静态路由抢占了 API", ct)
	}
}

func TestSafeStaticPath(t *testing.T) {
	bad := []string{"/../etc/passwd", "/a/../b", "/./x", "/.env", "/.git/config", "/a\\b", "/a\x00b", "/.well-known/../x"}
	for _, p := range bad {
		if safeStaticPath(p) {
			t.Fatalf("%q 应被拒绝", p)
		}
	}
	good := []string{"/", "/index.html", "/_nuxt/app.js", "/pricing/index.html", "/blog/a-b-c"}
	for _, p := range good {
		if !safeStaticPath(p) {
			t.Fatalf("%q 应被允许", p)
		}
	}
}

// withEmbeddedSite 在单个用例内替换内嵌站点根，用例结束自动还原（避免污染其它测试）。
func withEmbeddedSite(t *testing.T, root fs.FS) {
	t.Helper()
	prev := embeddedSite
	SetEmbeddedSite(root)
	t.Cleanup(func() { SetEmbeddedSite(prev) })
}

// seedEmbeddedSite 造一份内存版 Nuxt 产物（形状与 seedStaticDir 一致）。
func seedEmbeddedSite() fstest.MapFS {
	return fstest.MapFS{
		"index.html":          {Data: []byte("<html><body>embedded-index</body></html>")},
		"pricing/index.html":  {Data: []byte("<html><body>embedded-pricing</body></html>")},
		"_nuxt/app.abc123.js": {Data: []byte("console.log('embedded')")},
		"robots.txt":          {Data: []byte("User-agent: *")},
	}
}

// TestEmbeddedSiteServesFilesAndFallback 断言内嵌站点与外部目录行为等价。
func TestEmbeddedSiteServesFilesAndFallback(t *testing.T) {
	withEmbeddedSite(t, seedEmbeddedSite())
	h := newStaticTestServer(t, "")

	cases := []struct {
		name       string
		method     string
		path       string
		accept     string
		wantStatus int
		wantBody   string
		wantCache  string
	}{
		{"根路径", http.MethodGet, "/", "text/html", 200, "embedded-index", "no-cache"},
		{"预渲染目录页", http.MethodGet, "/pricing", "text/html", 200, "embedded-pricing", "no-cache"},
		{"哈希资源长缓存", http.MethodGet, "/_nuxt/app.abc123.js", "*/*", 200, "embedded", "immutable"},
		{"普通静态文件", http.MethodGet, "/robots.txt", "*/*", 200, "User-agent", "max-age=3600"},
		{"未命中页面回退 index", http.MethodGet, "/console/tokens", "text/html", 200, "embedded-index", "no-cache"},
		{"未命中资源不回退", http.MethodGet, "/missing.png", "image/png", 404, "", ""},
		{"POST 不回退", http.MethodPost, "/console", "text/html", 405, "", ""},
		{"路径穿越被拒", http.MethodGet, "/../etc/passwd", "text/html", 404, "", ""},
		{"隐藏文件被拒", http.MethodGet, "/.env", "text/html", 404, "", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			req := httptest.NewRequest(c.method, c.path, nil)
			req.Header.Set("Accept", c.accept)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != c.wantStatus {
				t.Fatalf("status = %d, want %d (body=%s)", rec.Code, c.wantStatus, rec.Body.String())
			}
			if c.wantBody != "" && !strings.Contains(rec.Body.String(), c.wantBody) {
				t.Fatalf("body 未包含 %q: %s", c.wantBody, rec.Body.String())
			}
			if c.wantCache != "" {
				if got := rec.Header().Get("Cache-Control"); !strings.Contains(got, c.wantCache) {
					t.Fatalf("Cache-Control = %q, 期望包含 %q", got, c.wantCache)
				}
			}
		})
	}
}

// TestEmbeddedSiteContentType 断言内嵌资源带正确的 Content-Type（浏览器才能执行脚本/样式）。
func TestEmbeddedSiteContentType(t *testing.T) {
	withEmbeddedSite(t, seedEmbeddedSite())
	h := newStaticTestServer(t, "")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/_nuxt/app.abc123.js", nil))
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "javascript") {
		t.Fatalf("Content-Type = %q，期望包含 javascript", ct)
	}
	if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("X-Content-Type-Options = %q", got)
	}
}

// TestEmbeddedSiteHeadAndRange 断言 HEAD 与 Range 请求由 ServeContent 正确处理。
func TestEmbeddedSiteHeadAndRange(t *testing.T) {
	withEmbeddedSite(t, seedEmbeddedSite())
	h := newStaticTestServer(t, "")

	head := httptest.NewRecorder()
	h.ServeHTTP(head, httptest.NewRequest(http.MethodHead, "/robots.txt", nil))
	if head.Code != 200 || head.Body.Len() != 0 {
		t.Fatalf("HEAD 期望 200 且空体，实际 %d / %d 字节", head.Code, head.Body.Len())
	}

	req := httptest.NewRequest(http.MethodGet, "/robots.txt", nil)
	req.Header.Set("Range", "bytes=0-3")
	part := httptest.NewRecorder()
	h.ServeHTTP(part, req)
	if part.Code != http.StatusPartialContent {
		t.Fatalf("Range 期望 206，实际 %d", part.Code)
	}
	if got := part.Body.String(); got != "User" {
		t.Fatalf("Range 正文 = %q，期望 %q", got, "User")
	}
}

// TestEmbeddedSiteMissingIndexNotMounted 断言产物残缺（无 index.html）时不挂载站点，避免返回空页面。
func TestEmbeddedSiteMissingIndexNotMounted(t *testing.T) {
	withEmbeddedSite(t, fstest.MapFS{"robots.txt": {Data: []byte("User-agent: *")}})
	h := newStaticTestServer(t, "")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("缺 index.html 时应 404，实际 %d", rec.Code)
	}
}

// TestStaticDirWinsOverEmbedded 断言显式配置且可用的 static_dir 优先于内嵌产物（支持在线替换站点）。
func TestStaticDirWinsOverEmbedded(t *testing.T) {
	withEmbeddedSite(t, seedEmbeddedSite())
	h := newStaticTestServer(t, seedStaticDir(t))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if !strings.Contains(rec.Body.String(), "root-index") {
		t.Fatalf("static_dir 未优先：%s", rec.Body.String())
	}
}

// TestEmbeddedSiteFallsBackWhenStaticDirInvalid 断言 static_dir 配了但不可用时回退到内嵌站点。
func TestEmbeddedSiteFallsBackWhenStaticDirInvalid(t *testing.T) {
	withEmbeddedSite(t, seedEmbeddedSite())
	h := newStaticTestServer(t, filepath.Join(t.TempDir(), "missing"))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "embedded-index") {
		t.Fatalf("期望回退到内嵌站点，实际 %d / %s", rec.Code, rec.Body.String())
	}
}

// TestSetEmbeddedSiteNilDisables 断言显式置空可关闭内嵌站点（纯 API 形态）。
func TestSetEmbeddedSiteNilDisables(t *testing.T) {
	withEmbeddedSite(t, nil)
	if embeddedSite != nil {
		t.Fatal("SetEmbeddedSite(nil) 未能清空内嵌站点")
	}
	h := newStaticTestServer(t, "")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("内嵌站点禁用时 / 应 404，实际 %d", rec.Code)
	}
}
