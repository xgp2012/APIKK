package httpapi

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
