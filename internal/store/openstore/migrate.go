package openstore

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	_ "github.com/go-sql-driver/mysql"

	"github.com/gatehub/gatehub/internal/config"
)

// migrationFile 一个迁移文件。
type migrationFile struct {
	Version  int
	Name     string
	UpPath   string
	DownPath string
}

// openDB 打开可执行多语句的 MySQL 连接（迁移专用）。
func openDB(cfg *config.Config) (*sql.DB, error) {
	dsn := cfg.DB.DSN
	if dsn == "" {
		return nil, fmt.Errorf("db.dsn 为空")
	}
	if !strings.Contains(dsn, "multiStatements=") {
		sep := "?"
		if strings.Contains(dsn, "?") {
			sep = "&"
		}
		dsn += sep + "multiStatements=true"
	}
	db, err := sql.Open("mysql", dsn)
	if err != nil {
		return nil, err
	}
	if err := db.PingContext(context.Background()); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

// discover 扫描迁移目录并按版本排序。
func discover(dir string) ([]migrationFile, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("读取迁移目录 %s: %w", dir, err)
	}
	byVersion := map[int]*migrationFile{}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".sql") {
			continue
		}
		name := e.Name()
		head, _, ok := strings.Cut(name, "_")
		if !ok {
			continue
		}
		ver, err := strconv.Atoi(head)
		if err != nil {
			continue
		}
		mf := byVersion[ver]
		if mf == nil {
			mf = &migrationFile{Version: ver}
			byVersion[ver] = mf
		}
		full := filepath.Join(dir, name)
		switch {
		case strings.HasSuffix(name, ".up.sql"):
			mf.UpPath = full
			mf.Name = strings.TrimSuffix(name, ".up.sql")
		case strings.HasSuffix(name, ".down.sql"):
			mf.DownPath = full
		}
	}
	out := make([]migrationFile, 0, len(byVersion))
	for _, mf := range byVersion {
		if mf.UpPath != "" {
			out = append(out, *mf)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Version < out[j].Version })
	return out, nil
}

// migrationSource 迁移来源：磁盘目录（开发/仓库）或内嵌（单二进制安装）。
//
// 单机部署只发一个 gateway 二进制并内嵌前端，磁盘上没有 migrations/ 目录，
// 因此迁移动词必须能从内嵌的 SQL 建表（见 migrations_gen.go）。
type migrationSource struct {
	files []migrationFile
	read  func(mf migrationFile, up bool) ([]byte, error)
}

// loadSource 解析迁移来源：dir 为空 / "embedded" / "embed" 时用内嵌 SQL。
func loadSource(dir string) (migrationSource, error) {
	switch dir {
	case "", "embed", "embedded":
		return embeddedSource()
	default:
		return dirSource(dir)
	}
}

func dirSource(dir string) (migrationSource, error) {
	files, err := discover(dir)
	if err != nil {
		return migrationSource{}, err
	}
	return migrationSource{
		files: files,
		read: func(mf migrationFile, up bool) ([]byte, error) {
			path := mf.DownPath
			if up {
				path = mf.UpPath
			}
			if path == "" {
				return nil, fmt.Errorf("迁移 %03d 缺少 %s 脚本", mf.Version, upDown(up))
			}
			return os.ReadFile(path)
		},
	}, nil
}

func embeddedSource() (migrationSource, error) {
	files, err := discoverEmbedded()
	if err != nil {
		return migrationSource{}, err
	}
	return migrationSource{
		files: files,
		read: func(mf migrationFile, up bool) ([]byte, error) {
			name := mf.Name + "." + upDown(up) + ".sql"
			body, ok := embeddedMigrationSQL[name]
			if !ok {
				return nil, fmt.Errorf("内嵌迁移缺少 %s", name)
			}
			return []byte(body), nil
		},
	}, nil
}

func upDown(up bool) string {
	if up {
		return "up"
	}
	return "down"
}

// discoverEmbedded 从内嵌 SQL 的文件名还原版本与名称（与目录扫描同规则）。
func discoverEmbedded() ([]migrationFile, error) {
	byVersion := map[int]*migrationFile{}
	names := make([]string, 0, len(embeddedMigrationSQL))
	for name := range embeddedMigrationSQL {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if !strings.HasSuffix(name, ".up.sql") {
			continue
		}
		head, _, ok := strings.Cut(name, "_")
		if !ok {
			continue
		}
		ver, err := strconv.Atoi(head)
		if err != nil {
			continue
		}
		byVersion[ver] = &migrationFile{
			Version: ver,
			Name:    strings.TrimSuffix(name, ".up.sql"),
		}
	}
	out := make([]migrationFile, 0, len(byVersion))
	for _, mf := range byVersion {
		out = append(out, *mf)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("二进制内没有迁移脚本（构建时漏了 migrations_gen.go？）")
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Version < out[j].Version })
	return out, nil
}

// ensureTable 创建迁移版本表（与 golang-migrate 结构兼容）。
func ensureTable(ctx context.Context, db *sql.DB) error {
	const ddl = `CREATE TABLE IF NOT EXISTS schema_migrations (
  version BIGINT NOT NULL,
  dirty TINYINT NOT NULL DEFAULT 0
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4`
	if _, err := db.ExecContext(ctx, ddl); err != nil {
		return fmt.Errorf("创建 schema_migrations 失败: %w", err)
	}
	return nil
}

// currentVersion 读取当前版本（无记录返回 0）。
func currentVersion(ctx context.Context, db *sql.DB) (int, error) {
	var v int
	err := db.QueryRowContext(ctx, `SELECT version FROM schema_migrations ORDER BY version DESC LIMIT 1`).Scan(&v)
	if err == sql.ErrNoRows {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return v, nil
}

// MigrateUp 应用未执行的迁移；n>0 时最多执行 n 个。dir 为空表示用内嵌 SQL。
func MigrateUp(ctx context.Context, cfg *config.Config, dir string, n int) (int, error) {
	src, err := loadSource(dir)
	if err != nil {
		return 0, err
	}
	db, err := openDB(cfg)
	if err != nil {
		return 0, err
	}
	defer db.Close()
	if err := ensureTable(ctx, db); err != nil {
		return 0, err
	}
	cur, err := currentVersion(ctx, db)
	if err != nil {
		return 0, err
	}
	applied := 0
	for _, mf := range src.files {
		if mf.Version <= cur {
			continue
		}
		if n > 0 && applied >= n {
			break
		}
		body, err := src.read(mf, true)
		if err != nil {
			return applied, fmt.Errorf("读取 %03d_%s: %w", mf.Version, mf.Name, err)
		}
		if _, err := db.ExecContext(ctx, string(body)); err != nil {
			return applied, fmt.Errorf("执行迁移 %s 失败: %w", mf.Name, err)
		}
		if _, err := db.ExecContext(ctx, `INSERT INTO schema_migrations (version, dirty) VALUES (?, 0)`, mf.Version); err != nil {
			return applied, err
		}
		applied++
		fmt.Printf("  已应用 %03d_%s\n", mf.Version, mf.Name)
	}
	return applied, nil
}

// MigrateDown 回滚最近 n 个迁移（默认 1）。dir 为空表示用内嵌 SQL。
func MigrateDown(ctx context.Context, cfg *config.Config, dir string, n int) (int, error) {
	if n <= 0 {
		n = 1
	}
	src, err := loadSource(dir)
	if err != nil {
		return 0, err
	}
	db, err := openDB(cfg)
	if err != nil {
		return 0, err
	}
	defer db.Close()
	if err := ensureTable(ctx, db); err != nil {
		return 0, err
	}
	cur, err := currentVersion(ctx, db)
	if err != nil {
		return 0, err
	}
	// 从高到低找已应用版本
	rolled := 0
	for i := len(src.files) - 1; i >= 0 && rolled < n; i-- {
		mf := src.files[i]
		if mf.Version > cur {
			continue
		}
		body, err := src.read(mf, false)
		if err != nil {
			return rolled, err
		}
		if _, err := db.ExecContext(ctx, string(body)); err != nil {
			return rolled, fmt.Errorf("回滚 %s 失败: %w", mf.Name, err)
		}
		if _, err := db.ExecContext(ctx, `DELETE FROM schema_migrations WHERE version = ?`, mf.Version); err != nil {
			return rolled, err
		}
		rolled++
		fmt.Printf("  已回滚 %03d_%s\n", mf.Version, mf.Name)
	}
	return rolled, nil
}

// SchemaVersion 返回当前迁移版本（未迁移为 0）；供 update/doctor/readyz 使用。
func SchemaVersion(ctx context.Context, cfg *config.Config) (int, error) {
	db, err := openDB(cfg)
	if err != nil {
		return 0, err
	}
	defer db.Close()
	if err := ensureTable(ctx, db); err != nil {
		return 0, err
	}
	return currentVersion(ctx, db)
}

// LatestEmbeddedVersion 返回内嵌迁移的最高版本（供 update 判断是否需要迁移）。
func LatestEmbeddedVersion() int {
	files, err := discoverEmbedded()
	if err != nil || len(files) == 0 {
		return 0
	}
	return files[len(files)-1].Version
}
