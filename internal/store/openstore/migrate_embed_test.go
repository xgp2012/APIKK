package openstore

// 内嵌迁移的守门测试：migrations/*.sql 改了但忘记重新生成 migrations_gen.go 时，
// CI 会在这里失败（否则单二进制安装会静默停在上一个 schema）。

import (
	"os"
	"path/filepath"
	"testing"
)

// TestEmbeddedMigrationsInSync 校验内嵌 SQL 与仓库 migrations/ 目录逐字节一致。
func TestEmbeddedMigrationsInSync(t *testing.T) {
	dir := filepath.Join("..", "..", "..", "migrations")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("读取 %s: %v", dir, err)
	}
	seen := map[string]bool{}
	for _, e := range entries {
		if e.IsDir() || filepath.Ext(e.Name()) != ".sql" {
			continue
		}
		body, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatalf("读取 %s: %v", e.Name(), err)
		}
		got, ok := embeddedMigrationSQL[e.Name()]
		if !ok {
			t.Fatalf("内嵌迁移缺少 %s —— 执行 go generate ./internal/store/openstore", e.Name())
		}
		if got != string(body) {
			t.Fatalf("内嵌迁移 %s 与磁盘不一致 —— 执行 go generate ./internal/store/openstore", e.Name())
		}
		seen[e.Name()] = true
	}
	for name := range embeddedMigrationSQL {
		if !seen[name] {
			t.Fatalf("内嵌迁移 %s 在磁盘上不存在（已删文件？请重新生成）", name)
		}
	}
}

// TestEmbeddedSourceOrdersVersions 内嵌来源必须按版本升序、且能读到 up/down。
func TestEmbeddedSourceOrdersVersions(t *testing.T) {
	src, err := loadSource("")
	if err != nil {
		t.Fatalf("loadSource: %v", err)
	}
	if len(src.files) < 5 {
		t.Fatalf("内嵌迁移数量 = %d，期望 ≥5", len(src.files))
	}
	prev := 0
	for _, mf := range src.files {
		if mf.Version <= prev {
			t.Fatalf("版本未升序: %d 在 %d 之后", mf.Version, prev)
		}
		prev = mf.Version
		up, err := src.read(mf, true)
		if err != nil || len(up) == 0 {
			t.Fatalf("读不到 %03d up: %v", mf.Version, err)
		}
		down, err := src.read(mf, false)
		if err != nil || len(down) == 0 {
			t.Fatalf("读不到 %03d down: %v", mf.Version, err)
		}
	}
	if LatestEmbeddedVersion() != prev {
		t.Fatalf("LatestEmbeddedVersion = %d，期望 %d", LatestEmbeddedVersion(), prev)
	}
}

// TestLoadSourceFromDir 显式目录仍然按目录读取（开发/迁移脚本路径不变）。
func TestLoadSourceFromDir(t *testing.T) {
	src, err := loadSource(filepath.Join("..", "..", "..", "migrations"))
	if err != nil {
		t.Fatalf("loadSource(dir): %v", err)
	}
	if len(src.files) < 5 {
		t.Fatalf("目录来源迁移数量 = %d", len(src.files))
	}
}

// TestLoadSourceMissingDir 目录不存在时必须报错，不能悄悄回落到内嵌
// （否则「migrate up -dir 打错」会以为迁移了另一个库）。
func TestLoadSourceMissingDir(t *testing.T) {
	if _, err := loadSource(filepath.Join(t.TempDir(), "nope")); err == nil {
		t.Fatal("目录不存在时应返回错误")
	}
}
