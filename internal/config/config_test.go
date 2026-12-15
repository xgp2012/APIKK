package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDefaultIsValid(t *testing.T) {
	c := Default()
	if err := c.normalize(); err != nil {
		t.Fatalf("默认配置归一化失败: %v", err)
	}
	if c.Server.Addr == "" {
		t.Fatal("默认监听地址为空")
	}
	if c.Billing.MicroPerYuan != 1_000_000 {
		t.Fatalf("微元换算基数应为 1e6，实际 %d", c.Billing.MicroPerYuan)
	}
	if c.Runtime.InstanceID == "auto" || c.Runtime.InstanceID == "" {
		t.Fatalf("instance_id 应被填充，实际 %q", c.Runtime.InstanceID)
	}
}

func TestLoadEmptyFallsBack(t *testing.T) {
	c, err := Load("")
	if err != nil {
		t.Fatalf("空路径加载失败: %v", err)
	}
	if c.Store.Driver != "memory" {
		t.Fatalf("开发默认应使用内存存储，实际 %q", c.Store.Driver)
	}
}

func TestLoadMissingFileTolerated(t *testing.T) {
	c, err := Load(filepath.Join(t.TempDir(), "nope.yaml"))
	if err != nil {
		t.Fatalf("缺失配置文件不应报错（空配置可启动）：%v", err)
	}
	if c.Site.Domain == "" {
		t.Fatal("站点域名应有默认值")
	}
}

func TestLoadYAMLOverridesDefault(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "c.yaml")
	content := `
site:
  domain: api.test.dev
  admin_email: ops@test.dev
server:
  addr: 127.0.0.1:9999
store:
  driver: mysql
db:
  dsn: "root:pw@tcp(127.0.0.1:3306)/gatehub?parseTime=true"
redis:
  driver: redis
billing:
  safety_margin: 0.05
`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(path)
	if err != nil {
		t.Fatalf("加载失败: %v", err)
	}
	if c.Site.Domain != "api.test.dev" {
		t.Fatalf("site.domain 未覆盖: %q", c.Site.Domain)
	}
	if c.Server.Addr != "127.0.0.1:9999" {
		t.Fatalf("server.addr 未覆盖: %q", c.Server.Addr)
	}
	if c.Billing.SafetyMargin != 0.05 {
		t.Fatalf("billing.safety_margin 未覆盖: %v", c.Billing.SafetyMargin)
	}
	// 未覆盖的字段应保留默认值
	if c.Routing.RetryMax != 2 {
		t.Fatalf("默认值丢失: routing.retry_max=%d", c.Routing.RetryMax)
	}
}

func TestLoadRejectsMysqlWithoutDSN(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "c.yaml")
	if err := os.WriteFile(path, []byte("store:\n  driver: mysql\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil {
		t.Fatal("store.driver=mysql 且无 dsn 时应返回错误")
	}
}

func TestLoadRejectsUnknownDriver(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "c.yaml")
	if err := os.WriteFile(path, []byte("store:\n  driver: sqlite\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil {
		t.Fatal("不支持的驱动应报错（ADR-011：不做 SQLite）")
	}
}

func TestEnvOverridesFile(t *testing.T) {
	t.Setenv("GATEHUB_SITE_DOMAIN", "env.example.org")
	c, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	if c.Site.Domain != "env.example.org" {
		t.Fatalf("环境变量未生效: %q", c.Site.Domain)
	}
}

func TestHashStable(t *testing.T) {
	c := Default()
	if err := c.normalize(); err != nil {
		t.Fatal(err)
	}
	h1 := c.Hash()
	h2 := c.Hash()
	if h1 == "" || h1 == "unhashable" {
		t.Fatal("配置指纹计算失败")
	}
	if h1 != h2 {
		t.Fatalf("同一配置两次哈希不一致: %s vs %s", h1, h2)
	}
	c.Routing.RetryMax++
	if c.Hash() == h1 {
		t.Fatal("配置变更后哈希应变化")
	}
}
