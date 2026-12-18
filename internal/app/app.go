// Package app 负责进程级依赖装配（网关 + 内嵌 worker）。
// 装配顺序与 plan 16.6 的多机就绪要求一致：所有共享状态走接口，运行时只切实现。
package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/gatehub/gatehub/internal/auth"
	"github.com/gatehub/gatehub/internal/cache"
	"github.com/gatehub/gatehub/internal/catalog"
	"github.com/gatehub/gatehub/internal/config"
	"github.com/gatehub/gatehub/internal/cpricing"
	"github.com/gatehub/gatehub/internal/httpapi"
	"github.com/gatehub/gatehub/internal/observability"
	"github.com/gatehub/gatehub/internal/proxy"
	"github.com/gatehub/gatehub/internal/quota"
	"github.com/gatehub/gatehub/internal/ratelimit"
	"github.com/gatehub/gatehub/internal/routing"
	"github.com/gatehub/gatehub/internal/security"
	"github.com/gatehub/gatehub/internal/siteassets"
	"github.com/gatehub/gatehub/internal/store"
	"github.com/gatehub/gatehub/internal/store/openstore"
	"github.com/gatehub/gatehub/internal/usage"
	"github.com/gatehub/gatehub/internal/webui"
)

// App 进程内全部组件。
type App struct {
	Cfg     *config.Config
	Log     *slog.Logger
	Store   store.Store
	Cache   cache.Cache
	Limiter ratelimit.Limiter
	Quota   quota.Service
	Auth    auth.Service
	Catalog *catalog.Service
	Sink    *usage.Sink
	Router  *routing.Router
	Srv     *httpapi.Server
	http    *http.Server
	// challenge 是可选 :80 ACME 挑战/跳转服务（仅自动 TLS 时存在）。
	challenge *httpChallengeServer
	// EphemeralKeys 记录因缺失密钥文件而临时生成的密钥（生产必须显式配置）。
	EphemeralKeys []string
}

// Version 构建版本号，由 cmd/gateway 在启动时用 -ldflags 注入的 main.version 覆盖。
// 用途：`gatehub -version` 与 `/api/v1/site` 展示同一版本号。
var Version = "dev"

// New 装配依赖。失败时关闭已创建的资源。
func New(ctx context.Context, cfg *config.Config, log *slog.Logger) (*App, error) {
	a := &App{Cfg: cfg, Log: log}
	var closers []func()

	st, err := openstore.Open(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("打开存储失败: %w", err)
	}
	a.Store = st
	closers = append(closers, func() { _ = st.Close() })

	// 缓存：cluster/显式 redis 时用 Redis，失败降级为内存（并在日志与指标中可见）
	ch := cache.Cache(cache.NewMemory())
	if cfg.Redis.Driver == "redis" {
		if rc, err := cache.NewRedis(ctx, cfg); err == nil {
			ch = rc
			log.Info("使用 Redis 缓存", "addr", cfg.Redis.Addr)
		} else {
			log.Warn("Redis 不可用，降级为内存缓存（限流/预扣权威状态不可用时禁止多副本）", "err", err)
			observability.Degraded.WithLabelValues("cache").Set(1)
		}
	}
	a.Cache = ch
	closers = append(closers, func() { _ = ch.Close() })

	// 限流：Redis 全局桶优先，内存桶降级
	lim := ratelimit.Limiter(ratelimit.NewMemory())
	if cfg.Redis.Driver == "redis" && cfg.RateLimit.Global {
		if rl, err := ratelimit.NewRedisLimiter(ctx, cfg); err == nil {
			lim = rl
		} else {
			log.Warn("Redis 限流器不可用，降级为进程内限流", "err", err)
		}
	}
	a.Limiter = lim
	closers = append(closers, func() { _ = lim.Close() })

	// 密钥：pepper（API Key 哈希）与 JWT 签名密钥
	pepperBytes, eph1, err := security.LoadKeyOrEnv(cfg.Auth.KeyPepperFile, cfg.Auth.KeyPepperEnv)
	if err != nil {
		closeAll(closers)
		return nil, fmt.Errorf("加载 pepper 失败: %w", err)
	}
	if eph1 {
		a.EphemeralKeys = append(a.EphemeralKeys, "pepper")
		log.Warn("未配置 auth.key_pepper_file，使用临时随机 pepper（重启后已有 API Key 全部失效）")
	}
	jwtKey, eph2, err := security.LoadKeyOrEnv(cfg.Auth.JWTSecretFile, cfg.Auth.JWTSecretEnv)
	if err != nil {
		closeAll(closers)
		return nil, fmt.Errorf("加载 JWT 密钥失败: %w", err)
	}
	if eph2 {
		a.EphemeralKeys = append(a.EphemeralKeys, "jwt")
		log.Warn("未配置 auth.jwt_secret_file，使用临时随机签名密钥（重启后会话全部失效）")
	}

	authSvc, err := auth.NewService(auth.ServiceDeps{
		Cfg:       cfg,
		Store:     a.Store,
		Cache:     a.Cache,
		Log:       log,
		Pepper:    string(pepperBytes),
		JWTSecret: jwtKey,
	})
	if err != nil {
		closeAll(closers)
		return nil, fmt.Errorf("初始化鉴权服务失败: %w", err)
	}
	a.Auth = authSvc

	qsvc, err := quota.New(cfg, a.Store, a.Cache, log)
	if err != nil {
		closeAll(closers)
		return nil, fmt.Errorf("初始化额度服务失败: %w", err)
	}
	a.Quota = qsvc

	a.Catalog = catalog.New(a.Store, a.Cache, cfg.Pricing.CacheTTL)
	a.Sink = usage.NewSink(cfg, a.Store, log)
	a.Router = routing.NewRouter(cfg, a.Store, a.Cache, log)

	// 渠道模型显式价（可选能力）：MySQL 与内存存储都提供 ChannelPrices()。
	// 命中 (渠道, 模型, 分组) 时按该单价计费且不乘倍率；未命中回落全局价 × 倍率。
	// 外面套 30s 进程内缓存，改价时由 Cached.Upsert/Delete 主动失效。
	var channelPrices cpricing.Repo
	if provider, ok := a.Store.(interface{ ChannelPrices() cpricing.Repo }); ok {
		if repo := provider.ChannelPrices(); repo != nil {
			channelPrices = cpricing.NewCached(repo, 30*time.Second)
			log.Info("渠道模型显式价已启用（命中时不乘分组/模型倍率）")
		}
	}

	// 站点自定义素材（可选能力）：Logo / Favicon / 社交分享图，存库、单二进制形态无额外文件依赖。
	if provider, ok := a.Store.(interface{ SiteAssets() siteassets.Repo }); ok {
		if repo := provider.SiteAssets(); repo != nil {
			httpapi.SetSiteAssets(repo)
			log.Info("站点自定义素材已启用（Logo/Favicon/OG 存库并由网关托管）")
		}
	}

	psrv, err := proxy.New(proxy.Deps{
		Cfg:           cfg,
		Log:           log,
		Store:         a.Store,
		Cache:         a.Cache,
		Limiter:       a.Limiter,
		Quota:         a.Quota,
		Auth:          a.Auth,
		Catalog:       a.Catalog,
		Sink:          a.Sink,
		Router:        a.Router,
		ChannelPrices: channelPrices,
	})
	if err != nil {
		closeAll(closers)
		return nil, fmt.Errorf("初始化数据面失败: %w", err)
	}

	httpapi.SetTrustedProxies(cfg.Server.TrustedProxies)
	// 单二进制不分离形态：把编进二进制的前端产物交给静态托管（server.static_dir 仍可覆盖）。
	if site, ok := webui.FS(); ok {
		httpapi.SetEmbeddedSite(site)
		log.Info("前端产物已内嵌进二进制，站点由网关自身托管（无需单独部署 web 目录）")
	} else if strings.TrimSpace(cfg.Server.StaticDir) == "" {
		log.Info("未内嵌前端产物：当前为纯 API 形态（可用 scripts/web-embed.ps1 同步产物后重建）")
	}
	// 构建版本对外展示（/api/v1/site），与 `gatehub -version` 同源
	httpapi.SetBuildVersion(Version)
	// 渠道定价：管理端写入与数据面读的是同一个（带缓存的）仓储实例
	httpapi.SetChannelPrices(channelPrices)
	a.Srv = httpapi.NewServer(httpapi.Deps{
		Cfg:        cfg,
		Log:        log,
		Store:      a.Store,
		Cache:      a.Cache,
		Limiter:    a.Limiter,
		Quota:      a.Quota,
		Auth:       a.Auth,
		DataPlane:  psrv,
		Catalog:    a.Catalog,
		StartAt:    time.Now(),
		ConfigHash: cfg.Hash(),
	})

	a.http = &http.Server{
		Addr:              cfg.Server.Addr,
		Handler:           a.Srv.Router(),
		ReadHeaderTimeout: cfg.Server.ReadHeaderTimeout,
		IdleTimeout:       cfg.Server.IdleTimeout,
		MaxHeaderBytes:    cfg.Server.MaxHeaderBytes,
		BaseContext:       func(net.Listener) context.Context { return context.Background() },
	}
	return a, nil
}

// Run 启动 HTTP 服务与内嵌计量 sink，返回时已完成优雅退出。
func (a *App) Run(ctx context.Context) error {
	sinkCtx, cancelSink := context.WithCancel(ctx)
	defer cancelSink()
	sinkErr := make(chan error, 1)
	go func() { sinkErr <- a.Sink.Run(sinkCtx) }()

	errCh := make(chan error, 1)
	go func() {
		a.Log.Info("gateway 启动",
			"addr", a.Cfg.Server.Addr,
			"mode", a.Cfg.Server.Mode,
			"runtime_mode", a.Cfg.Runtime.Mode,
			"store", a.Cfg.Store.Driver,
			"config_hash", a.Cfg.Hash(),
			"ephemeral_keys", a.EphemeralKeys,
			"auto_tls", a.tlsConfigured(),
			"web_embedded", webui.Available(),
		)
		a.serve(errCh)
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
		a.Log.Info("收到退出信号，停止接入并等待在途请求")
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	a.stopHTTPChallengeServer(shutdownCtx)
	if err := a.http.Shutdown(shutdownCtx); err != nil {
		a.Log.Warn("优雅退出超时（SSE 长连接需由 LB 先行摘流）", "err", err)
	}
	cancelSink()
	select {
	case err := <-sinkErr:
		if err != nil && !errors.Is(err, context.Canceled) {
			a.Log.Error("计量 sink 退出异常", "err", err)
		}
	case <-time.After(15 * time.Second):
		a.Log.Warn("计量缓冲排空超时")
	}
	a.Log.Info("gateway 已退出")
	return nil
}

// Close 释放底层资源（Run 返回后调用）。
func (a *App) Close() {
	if a.Store != nil {
		_ = a.Store.Close()
	}
	if a.Cache != nil {
		_ = a.Cache.Close()
	}
	if a.Limiter != nil {
		_ = a.Limiter.Close()
	}
}

func closeAll(closers []func()) {
	for i := len(closers) - 1; i >= 0; i-- {
		closers[i]()
	}
}
