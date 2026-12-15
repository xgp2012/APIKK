package app

import (
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/gatehub/gatehub/internal/config"
)

// newTLSApp 造一个只用于 TLS 决策测试的最小 App。
func newTLSApp(t *testing.T, autoTLS bool, domain, cacheDir string) *App {
	t.Helper()
	cfg := &config.Config{}
	cfg.Server.AutoTLS = autoTLS
	cfg.Server.AutoTLSDomain = domain
	cfg.Server.AutoTLSCacheDir = cacheDir
	cfg.Site.AdminEmail = "ops@example.com"
	return &App{Cfg: cfg, Log: slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))}
}

func TestTLSConfigured(t *testing.T) {
	cases := []struct {
		name   string
		on     bool
		domain string
		want   bool
	}{
		{"未开关", false, "api.example.com", false},
		{"开关但域名空", true, "", false},
		{"开关但域名空白", true, "   ", false},
		{"完整配置", true, "api.example.com", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := newTLSApp(t, c.on, c.domain, "").tlsConfigured(); got != c.want {
				t.Fatalf("tlsConfigured() = %v, want %v", got, c.want)
			}
		})
	}
}

func TestACMECacheDirPreference(t *testing.T) {
	custom := t.TempDir()
	if got := newTLSApp(t, true, "a.example.com", custom).acmeCacheDir(); got != custom {
		t.Fatalf("应优先使用显式配置目录，得到 %q", got)
	}

	// 未配置时应回退到用户缓存目录下的 gatehub/acme（不再依赖临时目录）。
	got := newTLSApp(t, true, "a.example.com", "").acmeCacheDir()
	if base, err := os.UserCacheDir(); err == nil && base != "" {
		want := filepath.Join(base, "gatehub", "acme")
		if got != want {
			t.Fatalf("默认缓存目录 = %q, want %q", got, want)
		}
	}
	if !filepath.IsAbs(got) {
		t.Fatalf("缓存目录必须是绝对路径，得到 %q", got)
	}
}

func TestNewACMEManagerCreatesCacheDir(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "nested", "acme")
	a := newTLSApp(t, true, "API.Example.com", dir)

	m, err := a.newACMEManager()
	if err != nil {
		t.Fatalf("newACMEManager: %v", err)
	}
	if m == nil || m.HostPolicy == nil {
		t.Fatal("管理器与 HostPolicy 必须非空")
	}
	st, err := os.Stat(dir)
	if err != nil || !st.IsDir() {
		t.Fatalf("证书缓存目录应被创建：err=%v", err)
	}
	// 缓存目录含私钥，权限必须收紧到 0700（Windows 的 POSIX 权限位不生效，跳过该断言）。
	if runtime.GOOS != "windows" {
		if perm := st.Mode().Perm(); perm != 0o700 {
			t.Fatalf("缓存目录权限 = %o, want 700", perm)
		}
	}
}

func TestNewACMEManagerFailsOnUnwritableCache(t *testing.T) {
	// 用一个普通文件当目录，MkdirAll 必然失败 → 必须返回错误而不是静默降级。
	parent := t.TempDir()
	blocker := filepath.Join(parent, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatalf("prepare: %v", err)
	}
	a := newTLSApp(t, true, "api.example.com", filepath.Join(blocker, "acme"))
	if _, err := a.newACMEManager(); err == nil {
		t.Fatal("缓存目录不可创建时应返回错误")
	}
	if a.challenge != nil {
		t.Fatal("构造失败时不应启动 :80 挑战服务")
	}
}
