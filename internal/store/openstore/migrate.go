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

// MigrateUp 应用未执行的迁移；n>0 时最多执行 n 个。
func MigrateUp(ctx context.Context, cfg *config.Config, dir string, n int) (int, error) {
	files, err := discover(dir)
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
	for _, mf := range files {
		if mf.Version <= cur {
			continue
		}
		if n > 0 && applied >= n {
			break
		}
		body, err := os.ReadFile(mf.UpPath)
		if err != nil {
			return applied, fmt.Errorf("读取 %s: %w", mf.UpPath, err)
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

// MigrateDown 回滚最近 n 个迁移（默认 1）。
func MigrateDown(ctx context.Context, cfg *config.Config, dir string, n int) (int, error) {
	if n <= 0 {
		n = 1
	}
	files, err := discover(dir)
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
	for i := len(files) - 1; i >= 0 && rolled < n; i-- {
		mf := files[i]
		if mf.Version > cur {
			continue
		}
		if mf.DownPath == "" {
			return rolled, fmt.Errorf("迁移 %03d 缺少 down 脚本", mf.Version)
		}
		body, err := os.ReadFile(mf.DownPath)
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
