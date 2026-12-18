package bootstrap

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/gatehub/gatehub/internal/config"
	"github.com/gatehub/gatehub/internal/store/mem"
)

func TestInitCreatesConfigKeysAndAdmin(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	opts := Options{
		Dir:         dir,
		Domain:      "gw.example.com",
		AdminEmail:  "ops@example.com",
		StoreDriver: "memory",
		AdminUser:   "it-admin",
		Version:     "1.0.0",
	}
	memStore, memErr := mem.Open(ctx, config.Default())
	if memErr != nil {
		t.Fatalf("打开内存存储: %v", memErr)
	}
	defer memStore.Close()
	opts.Store = memStore
	res, err := Init(ctx, opts)
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	if !res.ConfigCreated || res.ConfigPath != filepath.Join(dir, ConfigFile) {
		t.Fatalf("配置未创建: %+v", res)
	}
	if len(res.KeysCreated) != 3 {
		t.Fatalf("应生成 3 个密钥，实际 %v", res.KeysCreated)
	}
	if !res.AdminCreated || res.AdminPassword == "" {
		t.Fatalf("应创建管理员并返回一次性密码: %+v", res)
	}
	if !res.Seeded {
		t.Fatal("应写入种子数据")
	}

	info, err := os.Stat(res.ConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("配置权限应为 0600，实际 %v", info.Mode().Perm())
	}
	for _, p := range res.KeysCreated {
		st, err := os.Stat(p)
		if err != nil {
			t.Fatalf("密钥不存在 %s: %v", p, err)
		}
		if runtime.GOOS != "windows" && st.Mode().Perm() != 0o600 {
			t.Fatalf("密钥权限应为 0600，实际 %v (%s)", st.Mode().Perm(), p)
		}
		b, err := os.ReadFile(p)
		if err != nil || len(b) != 32 {
			t.Fatalf("密钥必须是 32 字节: %d, %v", len(b), err)
		}
	}

	// 配置必须能被正常加载，且指向刚生成的密钥。
	cfg, err := config.Load(res.ConfigPath)
	if err != nil {
		t.Fatalf("生成的配置无法加载: %v", err)
	}
	if cfg.Site.Domain != "gw.example.com" || cfg.Site.AdminEmail != "ops@example.com" {
		t.Fatalf("站点信息未写入: %+v", cfg.Site)
	}
	if cfg.Auth.JWTSecretFile != filepath.Join(dir, JWTKeyFile) {
		t.Fatalf("jwt_secret_file = %q", cfg.Auth.JWTSecretFile)
	}
	if cfg.Store.Driver != "memory" {
		t.Fatalf("store.driver = %q", cfg.Store.Driver)
	}

	// 第二次执行必须幂等：密钥不变、配置不重建、不重复建管理员。
	before := map[string][]byte{}
	for _, name := range []string{JWTKeyFile, PepperKeyFile, MasterKeyFile} {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		before[name] = b
	}
	res2, err := Init(ctx, opts)
	if err != nil {
		t.Fatalf("Init(第二次): %v", err)
	}
	if res2.ConfigCreated || len(res2.KeysCreated) != 0 || res2.AdminCreated {
		t.Fatalf("重复执行不应重建任何东西: %+v", res2)
	}
	if len(res2.Warnings) == 0 {
		t.Fatal("配置已存在时应给出提示")
	}
	for name, want := range before {
		got, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("密钥 %s 被改写（会导致已有会话/密文失效）", name)
		}
	}
}

func TestInitForceRewritesConfig(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	opts := Options{Dir: dir, Domain: "a.example.com", StoreDriver: "memory"}
	if _, err := Init(ctx, opts); err != nil {
		t.Fatalf("Init: %v", err)
	}
	opts.Domain = "b.example.com"
	opts.Force = true
	if _, err := Init(ctx, opts); err != nil {
		t.Fatalf("Init(force): %v", err)
	}
	cfg, err := config.Load(filepath.Join(dir, ConfigFile))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Site.Domain != "b.example.com" {
		t.Fatalf("--force 应重写配置，domain = %q", cfg.Site.Domain)
	}
}

func TestInitRequiresDSNForMySQL(t *testing.T) {
	_, err := Init(context.Background(), Options{Dir: t.TempDir(), StoreDriver: "mysql"})
	if err == nil || !strings.Contains(err.Error(), "DSN") {
		t.Fatalf("mysql 模式缺 DSN 应报错，实际 %v", err)
	}
}

func TestEnsureAdminIsIdempotent(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	st, err := mem.Open(ctx, config.Default())
	if err != nil {
		t.Fatalf("打开内存存储: %v", err)
	}
	defer st.Close()
	opts := Options{Dir: dir, StoreDriver: "memory", AdminUser: "it-admin", AdminEmail: "it2@example.com", Store: st}
	if _, err := Init(ctx, opts); err != nil {
		t.Fatalf("Init: %v", err)
	}

	created, pass, err := EnsureAdmin(ctx, st, "it-admin", "", "other@example.com")
	if err != nil {
		t.Fatalf("EnsureAdmin: %v", err)
	}
	if created || pass != "" {
		t.Fatalf("已存在的管理员不应重复创建: created=%v pass=%q", created, pass)
	}

	created, pass, err = EnsureAdmin(ctx, st, "ops", "S3cret!pass", "ops2@example.com")
	if err != nil || !created || pass != "" {
		t.Fatalf("指定密码创建管理员失败: created=%v pass=%q err=%v", created, pass, err)
	}
}

func TestRenderConfigEscapesDSN(t *testing.T) {
	dir := t.TempDir()
	dsn := "gatehub:p'a&ss@tcp(127.0.0.1:3306)/gatehub?parseTime=true&loc=UTC&charset=utf8mb4"
	body := renderConfig(Options{Dir: dir, Domain: "gw.example.com", StoreDriver: "mysql", DSN: dsn, Version: "1.0.0"})
	path := filepath.Join(dir, ConfigFile)
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatalf("含特殊字符的 DSN 生成的配置无法加载: %v\n%s", err, body)
	}
	if cfg.DB.DSN != dsn {
		t.Fatalf("DSN 往返不一致:\n got %q\nwant %q", cfg.DB.DSN, dsn)
	}
	if cfg.Site.WWW != "https://gw.example.com" {
		t.Fatalf("site.www = %q", cfg.Site.WWW)
	}
}

func TestSiteScheme(t *testing.T) {
	cases := map[string]string{
		"localhost":          "http",
		"127.0.0.1:8420":     "http",
		"192.168.1.10":       "http",
		"gw.example.com":     "https",
		"api.example.com:80": "http",
	}
	for domain, want := range cases {
		if got := siteScheme(domain, false); got != want {
			t.Errorf("siteScheme(%q) = %q，期望 %q", domain, got, want)
		}
	}
	if siteScheme("gw.example.com", true) != "http" {
		t.Error("--http 应强制 http")
	}
}
