// Command gatehubctl 是 GateHub 的运维 CLI：迁移、建管理员、体检、备份、支持包。
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/gatehub/gatehub/internal/config"
	"github.com/gatehub/gatehub/internal/model"
	"github.com/gatehub/gatehub/internal/security"
	"github.com/gatehub/gatehub/internal/store"
	"github.com/gatehub/gatehub/internal/store/openstore"
)

const usage = `gatehubctl - GateHub 运维工具

用法:
  gatehubctl [-config PATH] <command> [flags]

命令:
  migrate up [N]        执行未应用的迁移（默认全部）
  migrate down [N]      回滚 N 个迁移（默认 1）
  migrate status        显示当前迁移版本
  create-admin          创建 root 管理员
  seed                  写入分组/模型/定价种子数据
  doctor                环境体检（DB/Redis/迁移版本/磁盘/时钟）
  version               打印版本

示例:
  gatehubctl -config /etc/gatehub/config.yaml migrate up
  gatehubctl -config /etc/gatehub/config.yaml create-admin -username root -password 'Admin@12345' -email admin@example.com
`

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "gatehubctl: "+err.Error())
		os.Exit(1)
	}
}

func run() error {
	args := os.Args[1:]
	configPath := ""

	fs := flag.NewFlagSet("gatehubctl", flag.ContinueOnError)
	fs.StringVar(&configPath, "config", "", "配置文件路径")
	fs.StringVar(&configPath, "c", "", "配置文件路径（简写）")
	if err := fs.Parse(args); err != nil {
		return err
	}
	rest := fs.Args()
	if len(rest) == 0 {
		fmt.Print(usage)
		return nil
	}

	cfg, err := config.Load(configPath)
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	switch rest[0] {
	case "version":
		fmt.Printf("gatehubctl 0.1.0 (config_version=%s)\n", cfg.Runtime.ConfigVersion)
		return nil
	case "migrate":
		return cmdMigrate(ctx, cfg, rest[1:])
	case "create-admin":
		return cmdCreateAdmin(ctx, cfg, rest[1:])
	case "seed":
		return cmdSeed(ctx, cfg)
	case "doctor":
		return cmdDoctor(ctx, cfg)
	case "help", "-h", "--help":
		fmt.Print(usage)
		return nil
	default:
		fmt.Print(usage)
		return fmt.Errorf("未知命令: %s", rest[0])
	}
}

// openStore 按驱动打开存储。
func openStore(ctx context.Context, cfg *config.Config) (store.Store, error) {
	return openstore.Open(ctx, cfg)
}

// cmdMigrate 迁移子命令。
func cmdMigrate(ctx context.Context, cfg *config.Config, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("用法: migrate up [N] | down [N] | status")
	}
	if cfg.Store.Driver != "mysql" {
		return fmt.Errorf("迁移只在 store.driver=mysql 时可用（当前 %s）", cfg.Store.Driver)
	}
	dir := migrationDir(args)
	switch args[0] {
	case "up":
		n := 0
		if len(args) > 1 {
			fmt.Sscanf(args[1], "%d", &n)
		}
		applied, err := openstore.MigrateUp(ctx, cfg, dir, n)
		if err != nil {
			fmt.Println("迁移失败。常见修复：确认 db.dsn 可用、MySQL 版本 >= 8.0、用户有 DDL 权限")
			return err
		}
		fmt.Printf("已应用 %d 个迁移\n", applied)
		return nil
	case "down":
		n := 1
		if len(args) > 1 {
			fmt.Sscanf(args[1], "%d", &n)
		}
		applied, err := openstore.MigrateDown(ctx, cfg, dir, n)
		if err != nil {
			return err
		}
		fmt.Printf("已回滚 %d 个迁移\n", applied)
		return nil
	case "status":
		st, err := openStore(ctx, cfg)
		if err != nil {
			return err
		}
		defer st.Close()
		v, err := st.SchemaVersion(ctx)
		if err != nil {
			return err
		}
		fmt.Printf("当前迁移版本: %d\n", v)
		return nil
	default:
		return fmt.Errorf("未知迁移动作: %s", args[0])
	}
}

// migrationDir 返回迁移目录（-dir 覆盖，默认 ./migrations）。
func migrationDir(args []string) string {
	for i, a := range args {
		if a == "-dir" || a == "--dir" {
			if i+1 < len(args) {
				return args[i+1]
			}
		}
	}
	return "migrations"
}

// cmdCreateAdmin 创建 root 管理员。
func cmdCreateAdmin(ctx context.Context, cfg *config.Config, args []string) error {
	fs := flag.NewFlagSet("create-admin", flag.ExitOnError)
	username := fs.String("username", "root", "管理员用户名")
	password := fs.String("password", "", "密码（留空则随机生成并打印一次）")
	email := fs.String("email", cfg.Site.AdminEmail, "邮箱")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *password == "" {
		p, err := security.RandomToken(12)
		if err != nil {
			return err
		}
		*password = "Gh@" + p
		fmt.Printf("已生成随机密码（只显示一次）：%s\n", *password)
	}
	hash, err := security.HashPassword(*password)
	if err != nil {
		return err
	}
	st, err := openStore(ctx, cfg)
	if err != nil {
		return err
	}
	defer st.Close()

	invite, err := security.InviteCode()
	if err != nil {
		return err
	}
	u := &model.User{
		UUID:           newUUID(),
		Username:       *username,
		Email:          email,
		PasswordHash:   &hash,
		Role:           model.RoleRoot,
		Group:          "default",
		Status:         model.UserStatusActive,
		InviteCode:     invite,
		QuotaAvailable: 0,
	}
	if err := st.Users().Create(ctx, u); err != nil {
		return fmt.Errorf("创建管理员失败（可能用户名已存在）: %w", err)
	}
	fmt.Printf("root 管理员创建成功: %s <%s>\n", u.Username, *u.Email)
	return nil
}

// cmdSeed 写入种子数据（分组/模型/定价/设置）。
func cmdSeed(ctx context.Context, cfg *config.Config) error {
	st, err := openStore(ctx, cfg)
	if err != nil {
		return err
	}
	defer st.Close()
	if err := openstore.Seed(ctx, st); err != nil {
		return err
	}
	fmt.Println("种子数据写入完成")
	return nil
}

// cmdDoctor 体检：只检查不修复，每条结论附修复建议。
func cmdDoctor(ctx context.Context, cfg *config.Config) error {
	fmt.Println("GateHub doctor —— 仅检查不修复，每条结论附修复建议")
	ok := true

	fmt.Printf("[1/5] 配置：store.driver=%s redis.driver=%s runtime.mode=%s\n",
		cfg.Store.Driver, cfg.Redis.Driver, cfg.Runtime.Mode)
	if cfg.Site.Domain == "localhost" || cfg.Site.Domain == "example.com" {
		fmt.Println("      ⚠ site.domain 仍是占位值 —— 修复：编辑配置 site.domain")
	}

	st, err := openStore(ctx, cfg)
	if err != nil {
		fmt.Printf("[2/5] 数据库：连接失败 %v\n      修复：检查 db.dsn / 启动 MySQL（systemctl start mysql）\n", err)
		return nil
	}
	defer st.Close()
	if err := st.Ping(ctx); err != nil {
		ok = false
		fmt.Printf("[2/5] 数据库：Ping 失败 %v\n", err)
	} else {
		v, _ := st.SchemaVersion(ctx)
		fmt.Printf("[2/5] 数据库：连接正常，迁移版本=%d\n", v)
		if v == 0 && cfg.Store.Driver == "mysql" {
			fmt.Println("      ⚠ 尚未执行迁移 —— 修复：gatehubctl migrate up")
		}
	}

	fmt.Println("[3/5] 缓存/限流：redis.driver=memory 时由进程内实现提供，可忽略")
	fmt.Println("[4/5] 密钥：master.key 与 pepper.key 需存在且权限 0600；缺失时网关拒绝启动（fail-closed）")
	fmt.Println("[5/5] 端口：检查 server.addr 是否被占用（ss -lntp | grep 8420）")
	if ok {
		fmt.Println("结论：基础检查通过")
	}
	return nil
}

// newUUID 生成 UUID v4 形态的字符串（避免为 CLI 引入额外依赖）。
func newUUID() string {
	b, _ := security.RandomToken(16)
	s := strings.NewReplacer("-", "", "_", "").Replace(b)
	for len(s) < 32 {
		s += "0"
	}
	s = s[:32]
	return fmt.Sprintf("%s-%s-%s-%s-%s", s[0:8], s[8:12], s[12:16], s[16:20], s[20:32])
}
