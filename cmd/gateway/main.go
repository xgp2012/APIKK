// Command gateway 是 GateHub 的 API 网关进程（数据面 + 控制面 + 内嵌计量 worker）。
//
// 同一个二进制还带运维子命令（init / migrate / update / version），
// 单机部署只需要这一个文件：见 cli.go 的说明。
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/gatehub/gatehub/internal/app"
	"github.com/gatehub/gatehub/internal/config"
	"github.com/gatehub/gatehub/internal/observability"
)

// version 由构建期 -ldflags "-X main.version=<版本>" 注入；源码构建时为 dev。
var version = "dev"

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "gateway: "+err.Error())
		os.Exit(1)
	}
}

// runGateway 按原来的启动参数运行网关（systemd 的 ExecStart 形态不变）。
func runGateway(args []string) error {
	fs := flag.NewFlagSet("gateway", flag.ExitOnError)
	cfgPath := fs.String("config", "", "配置文件路径（可选，缺省用内置默认值 + GATEHUB_ 环境变量）")
	listen := fs.String("listen", "", "监听地址覆盖，例如 127.0.0.1:8420 或 :443")
	mode := fs.String("mode", "", "运行模式覆盖：lite|full|cluster")
	driver := fs.String("store", "", "存储驱动覆盖：memory|mysql")
	showVersion := fs.Bool("version", false, "打印版本与构建特性后退出（web_embedded 供安装脚本探测）")
	if err := fs.Parse(args); err != nil {
		return err
	}

	if *showVersion {
		printVersion(os.Stdout)
		return nil
	}

	cfg, err := config.Load(*cfgPath)
	if err != nil {
		return err
	}
	if *listen != "" {
		cfg.Server.Addr = *listen
	}
	if *mode != "" {
		cfg.Server.Mode = *mode
	}
	if *driver != "" {
		cfg.Store.Driver = *driver
	}
	log := observability.NewLogger(cfg)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// 让装配层与 /api/v1/site 拿到同一个构建版本号
	app.Version = version

	a, err := app.New(ctx, cfg, log)
	if err != nil {
		return err
	}
	defer a.Close()

	if err := a.Run(ctx); err != nil {
		return err
	}
	return nil
}
