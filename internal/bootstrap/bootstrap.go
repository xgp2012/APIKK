// Package bootstrap 负责「装完就能用」的初始化：生成配置与密钥、建表、写种子数据、建 root 管理员。
//
// 它同时服务两个入口：
//   - install.sh 调 `gatehub init`（单机一键安装）；
//   - 运维手工调 `gatehubctl init`（幂等，可重复执行）。
package bootstrap

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/gatehub/gatehub/internal/config"
	"github.com/gatehub/gatehub/internal/model"
	"github.com/gatehub/gatehub/internal/security"
	"github.com/gatehub/gatehub/internal/store"
	"github.com/gatehub/gatehub/internal/store/openstore"
)

// 密钥文件名（与 config 里的路径一一对应）。
const (
	JWTKeyFile    = "jwt.key"
	PepperKeyFile = "pepper.key"
	MasterKeyFile = "master.key"
	ConfigFile    = "config.yaml"
)

// Options 初始化参数。
type Options struct {
	Dir         string // 配置与密钥目录（/etc/gatehub）
	Domain      string // 站点域名（默认 localhost）
	AdminEmail  string
	Addr        string // 监听地址（默认 127.0.0.1:8420）
	StoreDriver string // mysql|memory（默认 mysql）
	DSN         string
	AdminUser   string // 默认 root
	AdminPass   string // 留空则随机生成
	Version     string // 写进 runtime.config_version
	Force       bool   // 覆盖已存在的 config.yaml
	Owner       string // 文件属主（Linux 服务用户）；空则不改
	HTTP        bool   // 站点 URL 用 http（默认按域名推断）

	// 供测试注入（nil 时按配置自行打开；注入的存储不会被关闭）。
	Store store.Store

	// 供测试注入
	Now func() time.Time
}

// Result 初始化结果。
type Result struct {
	ConfigPath    string
	ConfigCreated bool
	KeysCreated   []string
	Migrated      int
	Seeded        bool
	AdminCreated  bool
	AdminUser     string
	AdminPassword string // 仅在本次生成时非空
	URLs          []string
	Warnings      []string
}

// Init 幂等初始化：已存在的配置/密钥/管理员不会被覆盖或重建。
func Init(ctx context.Context, opts Options) (*Result, error) {
	opts = withDefaults(opts)
	if opts.Dir == "" {
		return nil, errors.New("bootstrap: 配置目录不能为空")
	}
	if opts.StoreDriver == "mysql" && strings.TrimSpace(opts.DSN) == "" {
		return nil, errors.New("store=mysql 时必须提供数据库 DSN")
	}
	res := &Result{AdminUser: opts.AdminUser}

	if err := os.MkdirAll(opts.Dir, 0o750); err != nil {
		return nil, fmt.Errorf("创建配置目录 %s 失败: %w", opts.Dir, err)
	}

	// 密钥：只在缺失时生成（重建会导致已有 API Key/会话/密文全部失效）。
	for _, name := range []string{JWTKeyFile, PepperKeyFile, MasterKeyFile} {
		path := filepath.Join(opts.Dir, name)
		created, err := ensureKeyFile(path)
		if err != nil {
			return nil, err
		}
		if created {
			res.KeysCreated = append(res.KeysCreated, path)
		}
	}

	cfgPath := filepath.Join(opts.Dir, ConfigFile)
	res.ConfigPath = cfgPath
	if _, err := os.Stat(cfgPath); err == nil && !opts.Force {
		res.Warnings = append(res.Warnings, "配置已存在，保持不变（如需重写加 --force）")
	} else {
		body := renderConfig(opts)
		if err := writeFileAtomic(cfgPath, []byte(body), 0o600); err != nil {
			return nil, fmt.Errorf("写入配置失败: %w", err)
		}
		res.ConfigCreated = true
	}

	cfg, err := config.Load(cfgPath)
	if err != nil {
		return nil, err
	}

	if cfg.Store.Driver == "mysql" {
		applied, err := openstore.MigrateUp(ctx, cfg, "", 0)
		if err != nil {
			return nil, fmt.Errorf("初始化数据库失败（DSN 是否正确、MySQL 是否已启动？）: %w", err)
		}
		res.Migrated = applied
	}

	st := opts.Store
	if st == nil {
		opened, err := openstore.Open(ctx, cfg)
		if err != nil {
			return nil, fmt.Errorf("连接存储失败: %w", err)
		}
		defer opened.Close()
		st = opened
	}

	if err := openstore.Seed(ctx, st); err != nil {
		return nil, fmt.Errorf("写入种子数据失败: %w", err)
	}
	res.Seeded = true

	created, pass, err := EnsureAdmin(ctx, st, opts.AdminUser, opts.AdminPass, opts.AdminEmail)
	if err != nil {
		return nil, err
	}
	res.AdminCreated = created
	if created {
		res.AdminPassword = pass
	}

	res.URLs = siteURLs(opts)

	if opts.Owner != "" {
		if err := chownTree(opts.Dir, opts.Owner); err != nil {
			res.Warnings = append(res.Warnings, fmt.Sprintf("文件属主改为 %s 失败: %v", opts.Owner, err))
		}
	}
	return res, nil
}

func withDefaults(o Options) Options {
	if o.Domain == "" {
		o.Domain = "localhost"
	}
	if o.Addr == "" {
		o.Addr = "127.0.0.1:8420"
	}
	if o.StoreDriver == "" {
		o.StoreDriver = "mysql"
	}
	if o.AdminUser == "" {
		o.AdminUser = "root"
	}
	if o.Version == "" {
		o.Version = "dev"
	}
	if o.AdminEmail == "" {
		o.AdminEmail = "admin@" + o.Domain
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return o
}

// ensureKeyFile 写 32 字节随机密钥（0600）；已存在则跳过并返回 created=false。
func ensureKeyFile(path string) (bool, error) {
	if _, err := os.Stat(path); err == nil {
		return false, nil
	}
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return false, err
	}
	if err := writeFileAtomic(path, buf, 0o600); err != nil {
		return false, fmt.Errorf("写入密钥 %s 失败: %w", path, err)
	}
	return true, nil
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmpPath, perm); err != nil {
		return err
	}
	return os.Rename(tmpPath, path)
}

// schema 站点 URL：本地/内网默认 http，其余默认 https。
func siteScheme(domain string, forceHTTP bool) string {
	if forceHTTP {
		return "http"
	}
	d := strings.ToLower(domain)
	if d == "localhost" || strings.HasPrefix(d, "127.") || strings.HasPrefix(d, "192.168.") ||
		strings.HasPrefix(d, "10.") || strings.HasSuffix(d, ":8080") || strings.Contains(d, ":") {
		return "http"
	}
	return "https"
}

func siteURLs(o Options) []string {
	scheme := siteScheme(o.Domain, o.HTTP)
	return []string{
		scheme + "://" + o.Domain,
		o.Addr,
	}
}

// renderConfig 生成最小可用配置（其余用内置默认值）。
func renderConfig(o Options) string {
	scheme := siteScheme(o.Domain, o.HTTP)
	base := scheme + "://" + o.Domain
	var b strings.Builder
	b.WriteString("# GateHub 单机配置（由 gatehub init 生成，可手工编辑后重启生效）\n")
	b.WriteString("# 密钥文件必须保持 0600：jwt.key / pepper.key / master.key\n")
	b.WriteString("site:\n")
	fmt.Fprintf(&b, "  domain: %s\n", yamlScalar(o.Domain))
	fmt.Fprintf(&b, "  admin_email: %s\n", yamlScalar(o.AdminEmail))
	fmt.Fprintf(&b, "  www: %s\n", yamlScalar(base))
	fmt.Fprintf(&b, "  api: %s\n", yamlScalar(base))
	fmt.Fprintf(&b, "  console: %s\n", yamlScalar(base))
	fmt.Fprintf(&b, "  admin: %s\n", yamlScalar(base))
	b.WriteString("\nserver:\n")
	fmt.Fprintf(&b, "  addr: %s\n", yamlScalar(o.Addr))
	b.WriteString("  mode: lite\n")
	b.WriteString("  trusted_proxies: [\"127.0.0.1/32\"]\n")
	b.WriteString("  allow_private_upstream: false\n")
	b.WriteString("  static_dir: \"\"          # 留空=用二进制内嵌站点\n")
	b.WriteString("\nstore:\n")
	fmt.Fprintf(&b, "  driver: %s\n", yamlScalar(o.StoreDriver))
	if o.StoreDriver == "mysql" {
		b.WriteString("\ndb:\n")
		fmt.Fprintf(&b, "  dsn: %s\n", yamlScalar(o.DSN))
		b.WriteString("  max_open: 64\n  max_idle: 32\n")
	}
	b.WriteString("\nredis:\n  driver: memory          # 单机不需要 Redis\n")
	b.WriteString("\nauth:\n")
	fmt.Fprintf(&b, "  jwt_secret_file: %s\n", yamlScalar(filepath.Join(o.Dir, JWTKeyFile)))
	fmt.Fprintf(&b, "  key_pepper_file: %s\n", yamlScalar(filepath.Join(o.Dir, PepperKeyFile)))
	b.WriteString("  access_ttl: 15m\n  refresh_ttl: 168h\n  step_up_ttl: 5m\n")
	b.WriteString("\ncrypto:\n")
	fmt.Fprintf(&b, "  master_key_file: %s\n", yamlScalar(filepath.Join(o.Dir, MasterKeyFile)))
	b.WriteString("\nruntime:\n  mode: lite\n  worker_embedded: true\n")
	fmt.Fprintf(&b, "  config_version: %s\n", yamlScalar(o.Version))
	b.WriteString("\nobservability:\n  log_level: info\n  log_format: text\n")
	return b.String()
}

// yamlScalar 按需加引号：含特殊字符时用单引号（YAML 单引号内只需把 ' 写两次）。
func yamlScalar(s string) string {
	if s == "" {
		return `""`
	}
	safe := true
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' ||
			r == '.' || r == '-' || r == '_' || r == '/' || r == ':' || r == '@' || r == '%' || r == '+') {
			safe = false
			break
		}
	}
	if safe && !strings.HasPrefix(s, " ") && !strings.HasPrefix(s, "-") {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

// EnsureAdmin 创建 root 管理员；已存在同名用户时返回 created=false。
//
// 密码留空则随机生成（只在这里返回一次，调用方负责打印一次）。
func EnsureAdmin(ctx context.Context, st store.Store, username, password, email string) (bool, string, error) {
	username = strings.TrimSpace(username)
	if username == "" {
		username = "root"
	}
	if _, err := st.Users().GetByUsername(ctx, username); err == nil {
		return false, "", nil
	} else if !errors.Is(err, model.ErrNoRows) {
		return false, "", fmt.Errorf("查询用户失败: %w", err)
	}

	generated := false
	if strings.TrimSpace(password) == "" {
		tok, err := security.RandomToken(15)
		if err != nil {
			return false, "", err
		}
		password = "Gh@" + tok
		generated = true
	}
	hash, err := security.HashPassword(password)
	if err != nil {
		return false, "", err
	}
	invite, err := security.InviteCode()
	if err != nil {
		return false, "", err
	}
	mail := strings.TrimSpace(email)
	var mailPtr *string
	if mail != "" {
		mailPtr = &mail
	}
	u := &model.User{
		UUID:           newUUID(),
		Username:       username,
		Email:          mailPtr,
		PasswordHash:   &hash,
		Role:           model.RoleRoot,
		Group:          "default",
		Status:         model.UserStatusActive,
		InviteCode:     invite,
		QuotaAvailable: 0,
	}
	if err := st.Users().Create(ctx, u); err != nil {
		return false, "", fmt.Errorf("创建管理员失败（可能邮箱已被占用）: %w", err)
	}
	if generated {
		return true, password, nil
	}
	return true, "", nil
}

func newUUID() string {
	b, _ := security.RandomToken(16)
	s := strings.NewReplacer("-", "", "_", "").Replace(b)
	for len(s) < 32 {
		s += "0"
	}
	s = s[:32]
	return fmt.Sprintf("%s-%s-%s-%s-%s", s[0:8], s[8:12], s[12:16], s[16:20], s[20:32])
}

// chownTree 把目录与其中文件属主改为 user（仅 Linux；失败不致命）。
func chownTree(dir, username string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	u, err := user.Lookup(username)
	if err != nil {
		return err
	}
	uid, err := strconv.Atoi(u.Uid)
	if err != nil {
		return err
	}
	gid, err := strconv.Atoi(u.Gid)
	if err != nil {
		return err
	}
	return filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		return os.Chown(path, uid, gid)
	})
}
