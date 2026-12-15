// Command gateway 是 GateHub 的 API 网关进程（数据面 + 控制面 + 内嵌计量 worker）。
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

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "gateway: "+err.Error())
		os.Exit(1)
	}
}

func run() error {
	var (
		cfgPath = flag.String("config", "", "配置文件路径（可选，缺省用内置默认值 + GATEHUB_ 环境变量）")
		listen  = flag.String("listen", "", "监听地址覆盖，例如 127.0.0.1:8420 或 :443")
		mode    = flag.String("mode", "", "运行模式覆盖：lite|full|cluster")
		driver  = flag.String("store", "", "存储驱动覆盖：memory|mysql")
	)
	flag.Parse()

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
