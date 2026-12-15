package observability

import (
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// 指标清单（plan 15 节子集，全部带 instance_id 之外的通用标签）。
var (
	// HTTPRequests HTTP 请求计数。
	HTTPRequests = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "gatehub_http_requests_total",
		Help: "HTTP 请求总数",
	}, []string{"route", "method", "status", "model", "group"})

	// HTTPDuration HTTP 耗时直方图。
	HTTPDuration = promauto.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "gatehub_http_request_duration_seconds",
		Help:    "HTTP 请求耗时",
		Buckets: []float64{0.001, 0.005, 0.01, 0.015, 0.02, 0.05, 0.1, 0.3, 1, 3, 10, 60},
	}, []string{"route", "model"})

	// UpstreamDuration 上游耗时。
	UpstreamDuration = promauto.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "gatehub_upstream_duration_seconds",
		Help:    "上游耗时",
		Buckets: []float64{0.01, 0.05, 0.1, 0.3, 1, 3, 10, 30, 60, 120},
	}, []string{"channel", "type", "model"})

	// TTFT 首 token 耗时。
	TTFT = promauto.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "gatehub_ttft_seconds",
		Help:    "首 token 耗时",
		Buckets: []float64{0.05, 0.1, 0.2, 0.5, 1, 2, 5, 10, 30},
	}, []string{"channel", "model"})

	// TokensTotal token 计数。
	TokensTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "gatehub_tokens_total",
		Help: "token 计数",
	}, []string{"model", "type"})

	// CostMicro 费用累计（微元）。
	CostMicro = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "gatehub_cost_micro_total",
		Help: "累计费用（微元）",
	}, []string{"model", "group"})

	// QuotaHoldActive 活跃预扣数。
	QuotaHoldActive = promauto.NewGauge(prometheus.GaugeOpts{
		Name: "gatehub_quota_hold_active",
		Help: "活跃预扣数",
	})

	// QuotaHoldExpired 过期预扣释放数。
	QuotaHoldExpired = promauto.NewCounter(prometheus.CounterOpts{
		Name: "gatehub_quota_hold_expired_total",
		Help: "过期预扣释放总数",
	})

	// ChannelCircuitState 渠道熔断状态（0 closed / 1 open）。
	ChannelCircuitState = promauto.NewGaugeVec(prometheus.GaugeOpts{
		Name: "gatehub_channel_circuit_state",
		Help: "渠道熔断状态",
	}, []string{"channel"})

	// ChannelConcurrency 渠道并发。
	ChannelConcurrency = promauto.NewGaugeVec(prometheus.GaugeOpts{
		Name: "gatehub_channel_concurrency",
		Help: "渠道当前并发",
	}, []string{"channel"})

	// StreamLag 队列积压。
	StreamLag = promauto.NewGaugeVec(prometheus.GaugeOpts{
		Name: "gatehub_queue_stream_lag",
		Help: "Stream 积压条数",
	}, []string{"stream"})

	// FlushBatchSize 批量落库大小。
	FlushBatchSize = promauto.NewHistogram(prometheus.HistogramOpts{
		Name:    "gatehub_usage_flush_batch_size",
		Help:    "计量批量写入条数",
		Buckets: []float64{1, 10, 50, 100, 200, 500, 1000},
	})

	// FlushDuration 批量落库耗时。
	FlushDuration = promauto.NewHistogram(prometheus.HistogramOpts{
		Name:    "gatehub_usage_flush_duration_seconds",
		Help:    "计量批量写入耗时",
		Buckets: []float64{0.001, 0.005, 0.01, 0.05, 0.1, 0.5, 1},
	})

	// RateLimited 限流拒绝计数。
	RateLimited = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "gatehub_rate_limited_total",
		Help: "限流拒绝总数",
	}, []string{"scope"})

	// Degraded 降级状态。
	Degraded = promauto.NewGaugeVec(prometheus.GaugeOpts{
		Name: "gatehub_degraded",
		Help: "降级状态（0 正常 / 1 限流降级 / 2 计量缓冲）",
	}, []string{"mode"})

	// Inflight 在途请求。
	Inflight = promauto.NewGauge(prometheus.GaugeOpts{
		Name: "gatehub_inflight_requests",
		Help: "当前在途请求数",
	})

	// UpstreamErrors 上游错误。
	UpstreamErrors = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "gatehub_upstream_errors_total",
		Help: "上游错误总数",
	}, []string{"channel", "code"})
)

// MetricsHandler 返回 /metrics handler。
func MetricsHandler() http.Handler { return promhttp.Handler() }

// routesToSkip 不记录指标的路由。
var routesToSkip = map[string]bool{"/healthz": true, "/metrics": true}

// HTTPMiddleware 记录请求指标与耗时。
func HTTPMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		Inflight.Inc()
		defer Inflight.Dec()

		ww := &statusWriter{ResponseWriter: w, status: 200}
		next.ServeHTTP(ww, r)

		route := routePattern(r)
		if routesToSkip[route] {
			return
		}
		HTTPRequests.WithLabelValues(route, r.Method, strconv.Itoa(ww.status), "", "").Inc()
		HTTPDuration.WithLabelValues(route, "").Observe(time.Since(start).Seconds())
	})
}

func routePattern(r *http.Request) string {
	if ctx := chi.RouteContext(r.Context()); ctx != nil {
		if p := ctx.RoutePattern(); p != "" {
			return p
		}
	}
	return "other"
}

// statusWriter 捕获状态码。
type statusWriter struct {
	http.ResponseWriter
	status int
	wrote  bool
}

// WriteHeader 记录状态码。
func (w *statusWriter) WriteHeader(code int) {
	if !w.wrote {
		w.status = code
		w.wrote = true
	}
	w.ResponseWriter.WriteHeader(code)
}

// Write 隐式 200。
func (w *statusWriter) Write(b []byte) (int, error) {
	if !w.wrote {
		w.wrote = true
	}
	return w.ResponseWriter.Write(b)
}

// Flush 透传 Flush（SSE 必需）。
func (w *statusWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap 支持 http.ResponseController。
func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
