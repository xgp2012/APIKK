package main

// 子命令：gatehub init / migrate / update / version。
//
// 单机部署只发一个二进制，所以「装」与「升级」都在这一个入口里完成：
//
//	gatehub init  --dir /etc/gatehub --dsn '...'   # 生成配置/密钥、建表、种子、管理员
//	gatehub migrate up --config /etc/gatehub/config.yaml
//	gatehub update [--check] [--version v1.2.3]   # 自更新（校验 SHA256、迁移、重启、回滚）
//
// 不带子命令时（或以 - 开头）仍然按原来的网关启动参数解析，systemd 的
// ExecStart=/opt/gatehub/bin/gatehub -config /etc/gatehub/config.yaml 不需要改。

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gatehub/gatehub/internal/bootstrap"
	"github.com/gatehub/gatehub/internal/config"
	"github.com/gatehub/gatehub/internal/selfupdate"
	"github.com/gatehub/gatehub/internal/store/openstore"
	"github.com/gatehub/gatehub/internal/webui"
)

// commit 由构建期注入（release.yml 传 -X main.commit=<短 sha>）。
var commit = ""

const rootUsage = `gatehub —— 单二进制 AI API 网关

用法:
  gatehub [-config PATH] [-listen ADDR] [-mode lite|full|cluster] [-store memory|mysql]
  gatehub <command> [flags]

命令:
  init      初始化：生成配置与密钥、建表、写种子数据、创建 root 管理员
  migrate   数据库迁移（up [N] | down [N] | status）
  update    自更新（查 GitHub Release、校验 SHA256、替换二进制、迁移并重启）
  version   打印版本
  help      显示本帮助

示例:
  gatehub -config /etc/gatehub/config.yaml
  gatehub init --dir /etc/gatehub --domain gw.example.com --dsn 'gatehub:pass@tcp(127.0.0.1:3306)/gatehub?parseTime=true'
  gatehub update --check
  gatehub update            # 升级到最新版（失败自动回滚）

一键安装:
  curl -fsSL https://raw.githubusercontent.com/xgp2012/APIKK/main/install.sh | sudo bash
`

func run(args []string) error {
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		return runSubcommand(args, os.Stdout, os.Stderr)
	}
	return runGateway(args)
}

func runSubcommand(args []string, out, errOut io.Writer) error {
	cmd, rest := args[0], args[1:]
	switch cmd {
	case "version":
		printVersion(out)
		return nil
	case "help", "-h", "--help":
		fmt.Fprint(out, rootUsage)
		return nil
	case "init":
		return cmdInit(rest, out, errOut)
	case "migrate":
		return cmdMigrate(rest, out, errOut)
	case "update":
		return cmdUpdate(rest, out, errOut)
	default:
		fmt.Fprint(errOut, rootUsage)
		return fmt.Errorf("未知命令: %s", cmd)
	}
}

func printVersion(w io.Writer) {
	goVersion := ""
	if commit != "" {
		goVersion = " commit=" + commit
	}
	fmt.Fprintf(w, "gatehub %s web_embedded=%t%s\n", version, webui.Available(), goVersion)
}

// cmdInit 初始化单机部署。
func cmdInit(args []string, out, errOut io.Writer) error {
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	fs.SetOutput(errOut)
	dir := fs.String("dir", "/etc/gatehub", "配置与密钥目录")
	domain := fs.String("domain", "localhost", "站点域名（决定生成 http 还是 https 链接）")
	adminEmail := fs.String("admin-email", "", "管理员邮箱（默认 admin@<domain>）")
	addr := fs.String("addr", "127.0.0.1:8420", "监听地址")
	storeDriver := fs.String("store", "mysql", "存储驱动：mysql|memory")
	dsn := fs.String("dsn", "", "MySQL DSN")
	adminUser := fs.String("admin-user", "root", "管理员用户名")
	adminPass := fs.String("admin-password", "", "管理员密码（留空随机生成并只打印一次）")
	owner := fs.String("owner", "", "文件属主（例如 gatehub；需要 root 权限）")
	force := fs.Bool("force", false, "覆盖已存在的 config.yaml")
	useHTTP := fs.Bool("http", false, "站点链接使用 http（默认本地/内网 http，公网 https）")
	asJSON := fs.Bool("json", false, "以 JSON 输出结果")
	if err := fs.Parse(args); err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()

	res, err := bootstrap.Init(ctx, bootstrap.Options{
		Dir:         *dir,
		Domain:      *domain,
		AdminEmail:  *adminEmail,
		Addr:        *addr,
		StoreDriver: *storeDriver,
		DSN:         *dsn,
		AdminUser:   *adminUser,
		AdminPass:   *adminPass,
		Owner:       *owner,
		Version:     version,
		Force:       *force,
		HTTP:        *useHTTP,
	})
	if err != nil {
		return err
	}

	if *asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(res)
	}

	fmt.Fprintf(out, "配置目录     %s\n", res.ConfigPath)
	if res.ConfigCreated {
		fmt.Fprintln(out, "配置文件     已生成（0600）")
	} else {
		fmt.Fprintln(out, "配置文件     已存在，保持不变")
	}
	if len(res.KeysCreated) > 0 {
		fmt.Fprintf(out, "密钥         已生成 %d 个（jwt.key / pepper.key / master.key，0600）\n", len(res.KeysCreated))
	} else {
		fmt.Fprintln(out, "密钥         已存在，保持不变")
	}
	if res.Migrated > 0 {
		fmt.Fprintf(out, "数据库       已应用 %d 个迁移\n", res.Migrated)
	} else if res.Migrated == 0 {
		fmt.Fprintln(out, "数据库       无需迁移（已是最新）")
	}
	if res.Seeded {
		fmt.Fprintln(out, "种子数据     分组/模型/定价已就绪")
	}
	if res.AdminCreated {
		fmt.Fprintf(out, "管理员       %s 已创建\n", res.AdminUser)
		if res.AdminPassword != "" {
			fmt.Fprintf(out, "初始密码     %s（只显示这一次，请立即修改）\n", res.AdminPassword)
		}
	} else {
		fmt.Fprintf(out, "管理员       %s 已存在，未改动\n", res.AdminUser)
	}
	for _, u := range res.URLs {
		fmt.Fprintf(out, "访问地址     %s\n", u)
	}
	for _, w := range res.Warnings {
		fmt.Fprintf(errOut, "提示         %s\n", w)
	}
	return nil
}

// cmdMigrate 迁移子命令（--dir 留空 = 用二进制内嵌的 SQL）。
func cmdMigrate(args []string, out, errOut io.Writer) error {
	fs := flag.NewFlagSet("migrate", flag.ContinueOnError)
	fs.SetOutput(errOut)
	cfgPath := fs.String("config", defaultConfigPath(), "配置文件路径")
	cfgShort := fs.String("c", "", "配置文件路径（简写）")
	dir := fs.String("dir", "", "迁移 SQL 目录（默认用内嵌 SQL）")

	// 既支持 `gatehub migrate up --config X`（标志在子命令之后），
	// 也支持 `gatehub migrate --config X up`（标志在前）。
	// Go 的 flag 包遇到第一个非标志参数就停止解析，所以这里先把子命令摘出来。
	sub := ""
	flagArgs := args
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub = args[0]
		flagArgs = args[1:]
	}
	if err := fs.Parse(flagArgs); err != nil {
		return err
	}
	rest := fs.Args()
	if sub != "" {
		rest = append([]string{sub}, rest...)
	}
	if len(rest) == 0 {
		return fmt.Errorf("用法: migrate up [N] | down [N] | status")
	}
	if *cfgShort != "" {
		*cfgPath = *cfgShort
	}
	cfg, err := config.Load(*cfgPath)
	if err != nil {
		return err
	}
	if cfg.Store.Driver != "mysql" {
		return fmt.Errorf("store.driver=memory 无需迁移（当前配置 %s）", *cfgPath)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	switch rest[0] {
	case "up":
		n := 0
		if len(rest) > 1 {
			fmt.Sscanf(rest[1], "%d", &n)
		}
		applied, err := openstore.MigrateUp(ctx, cfg, *dir, n)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "已应用 %d 个迁移\n", applied)
		return nil
	case "down":
		n := 1
		if len(rest) > 1 {
			fmt.Sscanf(rest[1], "%d", &n)
		}
		rolled, err := openstore.MigrateDown(ctx, cfg, *dir, n)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "已回滚 %d 个迁移\n", rolled)
		return nil
	case "status":
		v, err := openstore.SchemaVersion(ctx, cfg)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "当前迁移版本: %d（内嵌最新: %d）\n", v, openstore.LatestEmbeddedVersion())
		return nil
	default:
		return fmt.Errorf("未知 migrate 子命令: %s", rest[0])
	}
}

// cmdUpdate 自更新。
func cmdUpdate(args []string, out, errOut io.Writer) error {
	fs := flag.NewFlagSet("update", flag.ContinueOnError)
	fs.SetOutput(errOut)
	check := fs.Bool("check", false, "只检查是否有新版本，不做任何改动")
	target := fs.String("version", "", "安装指定版本（例如 v1.2.3），默认最新正式版")
	force := fs.Bool("force", false, "允许降级/重装当前版本")
	dryRun := fs.Bool("dry-run", false, "只打印将要做什么，不下载不替换")
	cfgPath := fs.String("config", defaultConfigPath(), "配置文件路径（用于升级后跑迁移与找监听地址）")
	service := fs.String("service", "gatehub", "systemd 服务名")
	healthURL := fs.String("health-url", "", "健康检查地址（默认按配置的监听地址推导）")
	apiBase := fs.String("api-base", "", "GitHub API 根（镜像/离线测试用，默认 https://api.github.com）")
	downloadBase := fs.String("download-base", "", "产物下载根（镜像用，默认用 Release 里的地址）")
	repo := fs.String("repo", selfupdate.DefaultRepo, "仓库 owner/name")
	token := fs.String("token", "", "GitHub token（可选，提高速率上限；也可用 GITHUB_TOKEN）")
	asJSON := fs.Bool("json", false, "以 JSON 输出结果")
	if err := fs.Parse(args); err != nil {
		return err
	}

	url := *healthURL
	if url == "" && *cfgPath != "" {
		if cfg, err := config.Load(*cfgPath); err == nil {
			url = healthURLFor(cfg)
		}
	}
	if url == "" {
		url = "http://127.0.0.1:8420/healthz"
	}
	// 只检查时不碰数据库与进程。
	opts := selfupdate.Options{
		Current:       version,
		TargetVersion: *target,
		Repo:          *repo,
		APIBase:       *apiBase,
		DownloadBase:  *downloadBase,
		Token:         *token,
		Executable:    os.Args[0],
		ConfigPath:    *cfgPath,
		Service:       *service,
		HealthURL:     url,
		CheckOnly:     *check,
		DryRun:        *dryRun,
		Force:         *force,
		Hooks:         selfupdate.DefaultHooks(),
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()

	// os.Args[0] 可能是相对路径；换成真实路径，避免把新二进制写到当前目录。
	if exe, err := executablePath(); err == nil {
		opts.Executable = exe
	}

	res, err := selfupdate.Run(ctx, opts)
	if err != nil {
		return err
	}

	if *asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(res)
	}
	switch {
	case res.UpToDate:
		fmt.Fprintf(out, "已是最新版本：%s\n", res.Current)
	case res.Updated:
		fmt.Fprintf(out, "已更新：%s → %s\n", res.Current, res.Latest)
		if res.Migrated {
			fmt.Fprintln(out, "数据库迁移     已执行")
		}
		if res.Restarted {
			fmt.Fprintln(out, "服务           已重启并通过健康检查")
		}
		if res.Backup != "" {
			fmt.Fprintf(out, "回滚备份       %s\n", res.Backup)
		}
		if res.ManualHint != "" {
			fmt.Fprintf(out, "提示           %s（请手动重启进程让新版本生效）\n", res.ManualHint)
		}
	case *check:
		fmt.Fprintf(out, "当前 %s，可更新到 %s（执行 gatehub update 安装）\n", res.Current, res.Latest)
		if res.Notes != "" {
			fmt.Fprintf(out, "\n发布说明：\n%s\n", strings.TrimSpace(res.Notes))
		}
	}
	return nil
}

// executablePath 返回当前二进制的真实绝对路径（解析符号链接）。
func executablePath() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		return resolved, nil
	}
	return exe, nil
}

// defaultConfigPath 默认配置：$GATEHUB_CONFIG > /etc/gatehub/config.yaml（存在时）。
func defaultConfigPath() string {
	if v := strings.TrimSpace(os.Getenv("GATEHUB_CONFIG")); v != "" {
		return v
	}
	if _, err := os.Stat("/etc/gatehub/config.yaml"); err == nil {
		return "/etc/gatehub/config.yaml"
	}
	return ""
}

// healthURLFor 由监听地址推导健康检查 URL（0.0.0.0/:: 换成环回）。
func healthURLFor(cfg *config.Config) string {
	addr := strings.TrimSpace(cfg.Server.Addr)
	if addr == "" {
		addr = "127.0.0.1:8420"
	}
	if strings.HasPrefix(addr, ":") {
		addr = "127.0.0.1" + addr
	}
	host, port, ok := strings.Cut(addr, ":")
	if !ok {
		host, port = addr, "8420"
	}
	switch host {
	case "", "0.0.0.0", "::", "[::]":
		host = "127.0.0.1"
	}
	if strings.HasPrefix(host, "[") {
		host = strings.Trim(host, "[]")
	}
	return "http://" + host + ":" + port + "/healthz"
}

// errNoMigrations 供测试断言（未使用变量兜底）。
var _ = errors.Is
