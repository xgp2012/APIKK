package httpapi

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/gatehub/gatehub/internal/model"
	"github.com/gatehub/gatehub/internal/observability"
)

// maxBodyBytes 默认请求体上限（热路径 chat 8MB）。
const maxBodyBytes = 8 << 20

// writeJSON 写出 JSON 响应。
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if v == nil {
		return
	}
	enc := json.NewEncoder(w)
	if err := enc.Encode(v); err != nil {
		slog.Warn("write json failed", "err", err)
	}
}

// ErrorBody OpenAI 风格错误体。
type ErrorBody struct {
	Error ErrorDetail `json:"error"`
}

// ErrorDetail 错误详情。
type ErrorDetail struct {
	Message string `json:"message"`
	Type    string `json:"type"`
	Code    string `json:"code"`
	Param   string `json:"param,omitempty"`
}

// writeError 统一错误输出（含 X-GateHub-Error-Code）。
func writeError(w http.ResponseWriter, err error) {
	ge := model.AsError(err)
	if ge.HTTPStatus == 0 {
		ge.HTTPStatus = 500
	}
	w.Header().Set("X-GateHub-Error-Code", string(ge.Code))
	if ge.Retryable {
		w.Header().Set("Retry-After", "1")
	}
	writeJSON(w, ge.HTTPStatus, ErrorBody{Error: ErrorDetail{
		Message: ge.Message,
		Type:    ge.Type,
		Code:    string(ge.Code),
		Param:   ge.Param,
	}})
}

// decodeJSON 严格解码请求体。
func decodeJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	defer r.Body.Close()
	body := http.MaxBytesReader(w, r.Body, maxBodyBytes)
	dec := json.NewDecoder(body)
	dec.UseNumber()
	if err := dec.Decode(dst); err != nil {
		if errors.Is(err, http.ErrBodyReadAfterClose) {
			return model.BadRequest("请求体读取失败")
		}
		return model.BadRequest("请求体不是合法 JSON: " + err.Error())
	}
	return nil
}

// 日志字段常量。
const (
	ctxKeyRequestID = "request_id"
	ctxKeyPrincipal = "principal"
)

// requestID 中间件：回填 X-Request-Id，并写入 context 与日志。
func requestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.Header.Get("X-Request-Id")
		if !validRequestID(id) {
			id = newRequestID()
		}
		w.Header().Set("X-Request-Id", id)
		ctx := contextWithRequestID(r.Context(), id)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// validRequestID 允许 8-64 位字母数字与连字符。
func validRequestID(id string) bool {
	if len(id) < 8 || len(id) > 64 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '-' || c == '_' {
			continue
		}
		return false
	}
	return true
}

// newRequestID 生成 26 位请求 ID（时间前缀 + 随机）。
func newRequestID() string {
	b := make([]byte, 12)
	if _, err := rand.Read(b); err != nil {
		return "req-" + hex.EncodeToString([]byte(time.Now().String()))[:20]
	}
	return hex.EncodeToString(b)
}

// recoverer 恢复 panic。
func recoverer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				slog.Error("panic recovered", "panic", rec, "path", r.URL.Path, "request_id", RequestIDFrom(r.Context()))
				writeError(w, model.Internal(errors.New("panic")))
			}
		}()
		next.ServeHTTP(w, r)
	})
}

// accessLog 记录访问日志（不含正文）。
func accessLog(log *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()
			sw := &observabilityStatus{ResponseWriter: w, status: 200}
			next.ServeHTTP(sw, r)
			log.Info("http",
				"method", r.Method,
				"path", r.URL.Path,
				"status", sw.status,
				"latency_ms", time.Since(start).Milliseconds(),
				"request_id", RequestIDFrom(r.Context()),
				"client_ip", ClientIP(r),
			)
		})
	}
}

type observabilityStatus struct {
	http.ResponseWriter
	status int
	wrote  bool
}

func (s *observabilityStatus) WriteHeader(code int) {
	if !s.wrote {
		s.status, s.wrote = code, true
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *observabilityStatus) Write(b []byte) (int, error) {
	if !s.wrote {
		s.wrote = true
	}
	return s.ResponseWriter.Write(b)
}

func (s *observabilityStatus) Flush() {
	if f, ok := s.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (s *observabilityStatus) Unwrap() http.ResponseWriter { return s.ResponseWriter }

// inflightLimit 全局在途请求上限，超限 429。
func inflightLimit(max int) func(http.Handler) http.Handler {
	sem := make(chan struct{}, max)
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if max > 0 {
				select {
				case sem <- struct{}{}:
					defer func() { <-sem }()
				default:
					observability.RateLimited.WithLabelValues("inflight").Inc()
					w.Header().Set("Retry-After", "1")
					writeError(w, model.TooManyRequests(model.ErrRateLimited, "服务繁忙，请稍后重试"))
					return
				}
			}
			next.ServeHTTP(w, r)
		})
	}
}

// ClientIP 解析真实客户端 IP。
// 信任链（plan 14.5）：仅当直连对端落在 trusted 网段时才采纳转发头，否则忽略。
var trustedProxyNets []*net.IPNet

// SetTrustedProxies 由配置初始化信任网段。
func SetTrustedProxies(cidrs []string) {
	trustedProxyNets = trustedProxyNets[:0]
	for _, c := range cidrs {
		if _, n, err := net.ParseCIDR(strings.TrimSpace(c)); err == nil {
			trustedProxyNets = append(trustedProxyNets, n)
		}
	}
}

// ClientIP 返回可信客户端 IP。
func ClientIP(r *http.Request) string {
	peer := remoteIP(r)
	if peer == nil {
		return ""
	}
	if !isTrustedProxy(peer) {
		return peer.String()
	}
	if v := strings.TrimSpace(r.Header.Get("CF-Connecting-IP")); v != "" {
		if ip := net.ParseIP(v); ip != nil {
			return ip.String()
		}
	}
	if v := strings.TrimSpace(r.Header.Get("True-Client-IP")); v != "" {
		if ip := net.ParseIP(v); ip != nil {
			return ip.String()
		}
	}
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		// 最左非信任段
		parts := strings.Split(xff, ",")
		for _, p := range parts {
			if ip := net.ParseIP(strings.TrimSpace(p)); ip != nil && !isTrustedProxy(ip) {
				return ip.String()
			}
		}
		if ip := net.ParseIP(strings.TrimSpace(parts[0])); ip != nil {
			return ip.String()
		}
	}
	if v := strings.TrimSpace(r.Header.Get("X-Real-IP")); v != "" {
		if ip := net.ParseIP(v); ip != nil {
			return ip.String()
		}
	}
	return peer.String()
}

func remoteIP(r *http.Request) net.IP {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	return net.ParseIP(host)
}

func isTrustedProxy(ip net.IP) bool {
	for _, n := range trustedProxyNets {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

// bearerToken 提取 Bearer 令牌。
func bearerToken(r *http.Request) string {
	h := r.Header.Get("Authorization")
	if strings.HasPrefix(h, "Bearer ") || strings.HasPrefix(h, "bearer ") {
		return strings.TrimSpace(h[7:])
	}
	if v := r.Header.Get("x-api-key"); v != "" {
		return strings.TrimSpace(v)
	}
	return strings.TrimSpace(r.URL.Query().Get("key"))
}
