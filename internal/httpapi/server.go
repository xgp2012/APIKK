package httpapi

import (
	"context"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"

	"github.com/gatehub/gatehub/internal/auth"
	"github.com/gatehub/gatehub/internal/cache"
	"github.com/gatehub/gatehub/internal/config"
	"github.com/gatehub/gatehub/internal/model"
	"github.com/gatehub/gatehub/internal/observability"
	"github.com/gatehub/gatehub/internal/quota"
	"github.com/gatehub/gatehub/internal/ratelimit"
	"github.com/gatehub/gatehub/internal/store"
)

// DataPlane 数据面转发器（由 upstream/proxy 层实现）。
type DataPlane interface {
	// ServeHTTP 处理 /v1/* 兼容层请求。
	ServeHTTP(w http.ResponseWriter, r *http.Request)
}

// Catalog 模型目录读服务（数据面 /v1/models 与控制面 /pricing 共用）。
type Catalog interface {
	ListModels(ctx context.Context, publicOnly bool) ([]model.ModelInfo, error)
	Pricing(ctx context.Context, modelSlug, group string) (*model.ModelPricing, error)
}

// Deps 服务器依赖。
type Deps struct {
	Cfg       *config.Config
	Log       *slog.Logger
	Store     store.Store
	Cache     cache.Cache
	Limiter   ratelimit.Limiter
	Quota     quota.Service
	Auth      auth.Service
	DataPlane DataPlane
	Catalog   Catalog
	// StartAt 进程启动时间，用于 /healthz 运行时长。
	StartAt time.Time
	// ConfigHash 与 /readyz 暴露的配置指纹。
	ConfigHash string
}

// Server 持有依赖与路由。
type Server struct {
	Deps
	ctrlOnce sync.Once
	ctrl     http.Handler
}

// NewServer 构造服务器。
func NewServer(d Deps) *Server {
	if d.StartAt.IsZero() {
		d.StartAt = time.Now()
	}
	return &Server{Deps: d}
}

// Router 组装完整路由。热路径只挂必要中间件（plan 12 节）。
func (s *Server) Router() http.Handler {
	r := chi.NewRouter()
	r.Use(recoverer)
	r.Use(requestID)
	r.Use(observability.HTTPMiddleware)
	if s.Log != nil {
		r.Use(accessLog(s.Log))
	}

	// 健康检查与管理面（独立中间件栈，不受在途上限影响）
	r.Group(func(pub chi.Router) {
		pub.Get("/healthz", s.handleHealthz)
		pub.Get("/readyz", s.handleReadyz)
		pub.Get("/metrics", observability.MetricsHandler().ServeHTTP)
	})

	// 数据面：/v1/*
	r.Group(func(dp chi.Router) {
		dp.Use(inflightLimit(s.Cfg.Server.MaxInflight))
		dp.Handle("/v1/*", http.HandlerFunc(s.serveDataPlane))
		dp.Handle("/v1beta/*", http.HandlerFunc(s.serveDataPlane))
		dp.Handle("/v1", http.HandlerFunc(s.serveDataPlane))
	})

	// 控制面：/api/v1/*
	r.Group(func(cp chi.Router) {
		cp.Use(middleware.Timeout(60 * time.Second))
		cp.Handle("/api/v1/*", http.HandlerFunc(s.serveControlPlane))
	})

	// 静态站点（可选）：配置 server.static_dir 时由本进程同源托管 Nuxt 产物。
	// chi 的静态段优先于通配符，因此 /v1、/api 不会被静态路由抢走。
	s.mountStaticSite(r)

	s.mountExtra(r)
	return r
}

// handleHealthz liveness：只代表进程活着。
func (s *Server) handleHealthz(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"status":         "ok",
		"instance_id":    s.Cfg.Runtime.InstanceID,
		"uptime_seconds": int(time.Since(s.StartAt).Seconds()),
		"version":        s.Cfg.Runtime.ConfigVersion,
	})
}

// readyzBody /readyz 响应体。
type readyzBody struct {
	Status        string            `json:"status"`
	InstanceID    string            `json:"instance_id"`
	ConfigHash    string            `json:"config_hash"`
	ConfigVersion string            `json:"config_version"`
	DBVersion     int               `json:"db_version"`
	Checks        map[string]string `json:"checks"`
	RuntimeMode   string            `json:"runtime_mode"`
	EphemeralKeys []string          `json:"ephemeral_keys,omitempty"`
}

// handleReadyz readiness：检查 DB/Redis/迁移版本。
func (s *Server) handleReadyz(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	checks := map[string]string{}
	ready := true

	if err := s.Store.Ping(ctx); err != nil {
		checks["db"] = "fail: " + err.Error()
		ready = false
	} else {
		checks["db"] = "ok"
	}
	if err := s.Cache.Ping(ctx); err != nil {
		checks["cache"] = "degraded: " + err.Error()
		observability.Degraded.WithLabelValues("cache").Set(1)
	} else {
		checks["cache"] = "ok"
		observability.Degraded.WithLabelValues("cache").Set(0)
	}
	if s.Limiter != nil {
		if err := s.Limiter.Ping(ctx); err != nil {
			checks["ratelimit"] = "degraded: " + err.Error()
		} else {
			checks["ratelimit"] = "ok"
		}
	}
	ver, err := s.Store.SchemaVersion(ctx)
	if err != nil {
		checks["schema"] = "fail: " + err.Error()
		ready = false
	} else if ver == 0 && s.Cfg.Store.Driver == "mysql" {
		checks["schema"] = "fail: 未执行迁移"
		ready = false
	} else {
		checks["schema"] = "ok"
	}

	body := readyzBody{
		Status:        "ready",
		InstanceID:    s.Cfg.Runtime.InstanceID,
		ConfigHash:    s.ConfigHash,
		ConfigVersion: s.Cfg.Runtime.ConfigVersion,
		DBVersion:     ver,
		Checks:        checks,
		RuntimeMode:   s.Cfg.Runtime.Mode,
	}
	if !ready {
		body.Status = "not_ready"
		writeJSON(w, http.StatusServiceUnavailable, body)
		return
	}
	writeJSON(w, http.StatusOK, body)
}

// serveControlPlane 控制面入口（路由由 controlplane.go 提供，懒加载一次）。
func (s *Server) serveControlPlane(w http.ResponseWriter, r *http.Request) {
	s.controlPlaneHandler().ServeHTTP(w, r)
}

// controlPlaneHandler 懒加载控制面路由。
func (s *Server) controlPlaneHandler() http.Handler {
	s.ctrlOnce.Do(func() { s.ctrl = s.mountControlPlane() })
	return s.ctrl
}

// serveDataPlane 数据面入口。
func (s *Server) serveDataPlane(w http.ResponseWriter, r *http.Request) {
	if s.DataPlane == nil {
		writeError(w, model.NewError(http.StatusServiceUnavailable, model.ErrServiceUnavailable, "数据面未就绪"))
		return
	}
	s.DataPlane.ServeHTTP(w, r)
}

// ExtraRouter 供扩展挂载（CLI/测试）。
type extraMount func(r chi.Router)

var extraMounts []extraMount

// mountExtra 挂载扩展路由。
func (s *Server) mountExtra(r chi.Router) {
	for _, m := range extraMounts {
		m(r)
	}
}

// AddExtraRoutes 注册扩展路由（进程启动早期调用）。
func AddExtraRoutes(m func(r chi.Router)) { extraMounts = append(extraMounts, m) }
