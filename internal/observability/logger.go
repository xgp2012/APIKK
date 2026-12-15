// Package observability 提供结构化日志与 Prometheus 指标。
package observability

import (
	"log/slog"
	"os"
	"strings"

	"github.com/gatehub/gatehub/internal/config"
)

// NewLogger 按配置构建 JSON 结构化日志器。默认不落 prompt/response 正文。
func NewLogger(cfg *config.Config) *slog.Logger {
	level := slog.LevelInfo
	switch strings.ToLower(cfg.Observability.LogLevel) {
	case "debug":
		level = slog.LevelDebug
	case "warn":
		level = slog.LevelWarn
	case "error":
		level = slog.LevelError
	}
	opts := &slog.HandlerOptions{Level: level}
	var h slog.Handler
	if strings.EqualFold(cfg.Observability.LogFormat, "text") {
		h = slog.NewTextHandler(os.Stdout, opts)
	} else {
		h = slog.NewJSONHandler(os.Stdout, opts)
	}
	l := slog.New(h).With(slog.String("instance_id", cfg.Runtime.InstanceID))
	slog.SetDefault(l)
	return l
}

// MaskKey 掩码 API Key（sk-abc…34）。
func MaskKey(key string) string {
	if len(key) <= 10 {
		return "***"
	}
	return key[:6] + "…" + key[len(key)-2:]
}

// MaskEmail 掩码邮箱（a***@x.com）。
func MaskEmail(email string) string {
	at := strings.LastIndex(email, "@")
	if at <= 0 {
		return "***"
	}
	return string(email[0]) + "***" + email[at:]
}

// MaskIP 掩码 IP 最后一段（1.2.3.***）。
func MaskIP(ip string) string {
	if ip == "" {
		return ""
	}
	idx := strings.LastIndexAny(ip, ".:")
	if idx < 0 {
		return "***"
	}
	return ip[:idx+1] + "***"
}
