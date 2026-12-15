// Command mockupstream 是本地假上游：用于网关端到端联调与压测（plan 12 节场景①③）。
// 用法：
//
//	go run ./cmd/mockupstream --addr 127.0.0.1:9100 --latency 30ms --per-token 20ms --tokens 64
//
// 支持端点：
//
//	POST /v1/chat/completions   非流式/流式（stream=true 时逐 token 推送 SSE）
//	POST /v1/embeddings         假向量
//	GET  /v1/models             模型清单
//	GET  /healthz               探活
//
// 故障注入：--error-rate 0.1 表示 10% 请求返回 500；--fail-nth 可在第 N 次请求注入 429（验证重试）。
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"math/rand"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
)

var (
	addr       = flag.String("addr", "127.0.0.1:9100", "监听地址")
	latency    = flag.Duration("latency", 30*time.Millisecond, "首字节前延迟")
	perToken   = flag.Duration("per-token", 15*time.Millisecond, "流式每 token 间隔")
	tokens     = flag.Int("tokens", 64, "生成的 token 数")
	errorRate  = flag.Float64("error-rate", 0, "随机 5xx 概率（0-1）")
	failNth    = flag.Int64("fail-nth", 0, "第 N 次请求注入 429（0 表示关闭）")
	requireKey = flag.String("require-key", "", "要求 Authorization: Bearer <key>（空则不校验）")
	// uptime 启动时间
	started = time.Now()
	// reqCount 请求计数
	reqCount   atomic.Int64
	tokenCount atomic.Int64
)

func main() {
	flag.Parse()
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]any{"status": "ok", "uptime_s": int(time.Since(started).Seconds())})
	})
	mux.HandleFunc("/v1/models", func(w http.ResponseWriter, r *http.Request) {
		if !authOK(r) {
			writeErr(w, 401, "invalid api key")
			return
		}
		writeJSON(w, 200, map[string]any{
			"object": "list",
			"data": []map[string]any{
				{"id": "mock-gpt-4o-mini", "object": "model", "created": time.Now().Unix(), "owned_by": "mock"},
				{"id": "mock-claude", "object": "model", "created": time.Now().Unix(), "owned_by": "mock"},
			},
		})
	})
	mux.HandleFunc("/v1/embeddings", func(w http.ResponseWriter, r *http.Request) {
		if !authOK(r) {
			writeErr(w, 401, "invalid api key")
			return
		}
		writeJSON(w, 200, map[string]any{
			"object": "list",
			"data":   []map[string]any{{"object": "embedding", "index": 0, "embedding": []float64{0.1, 0.2, 0.3}}},
			"usage":  map[string]any{"prompt_tokens": 12, "total_tokens": 12},
		})
	})
	mux.HandleFunc("/v1/chat/completions", handleChat)
	mux.HandleFunc("/stats", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]any{
			"requests": reqCount.Load(),
			"tokens":   tokenCount.Load(),
			"uptime_s": int(time.Since(started).Seconds()),
		})
	})

	srv := &http.Server{
		Addr:              *addr,
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() {
		log.Printf("mock 上游启动于 http://%s（latency=%s per-token=%s tokens=%d error-rate=%.2f）",
			*addr, *latency, *perToken, *tokens, *errorRate)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("监听失败: %v", err)
		}
	}()

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	<-stop
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = srv.Shutdown(ctx)
}

// handleChat 处理 chat completions（流式/非流式）。
func handleChat(w http.ResponseWriter, r *http.Request) {
	n := reqCount.Add(1)
	if !authOK(r) {
		writeErr(w, 401, "invalid api key")
		return
	}
	if *failNth > 0 && n == *failNth {
		writeErr(w, 429, "mock injected rate limit")
		return
	}
	if *errorRate > 0 && rand.Float64() < *errorRate {
		writeErr(w, 500, "mock injected error")
		return
	}

	var req struct {
		Model         string `json:"model"`
		Stream        bool   `json:"stream"`
		StreamOptions *struct {
			IncludeUsage bool `json:"include_usage"`
		} `json:"stream_options"`
		MaxTokens int `json:"max_tokens"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "invalid json")
		return
	}
	// 首字节前延迟（模拟上游排队）
	time.Sleep(*latency)

	outTokens := *tokens
	if req.MaxTokens > 0 && req.MaxTokens < outTokens {
		outTokens = req.MaxTokens
	}
	promptTokens := 128
	id := fmt.Sprintf("chatcmpl-mock-%d", n)

	if req.Stream {
		handleStream(w, r, id, req.Model, outTokens, promptTokens, req.StreamOptions != nil && req.StreamOptions.IncludeUsage)
		return
	}

	time.Sleep(time.Duration(outTokens) * *perToken)
	tokenCount.Add(int64(outTokens))
	writeJSON(w, 200, map[string]any{
		"id":      id,
		"object":  "chat.completion",
		"created": time.Now().Unix(),
		"model":   req.Model,
		"choices": []map[string]any{{
			"index":         0,
			"message":       map[string]any{"role": "assistant", "content": mockText(outTokens)},
			"finish_reason": "stop",
		}},
		"usage": map[string]any{
			"prompt_tokens":     promptTokens,
			"completion_tokens": outTokens,
			"total_tokens":      promptTokens + outTokens,
			"prompt_tokens_details": map[string]any{
				"cached_tokens": 32,
			},
		},
	})
}

// handleStream 逐 token 推送 SSE，结束时（可选）附带 usage。
func handleStream(w http.ResponseWriter, r *http.Request, id, model string, outTokens, promptTokens int, includeUsage bool) {
	fl, ok := w.(http.Flusher)
	if !ok {
		writeErr(w, 500, "streaming unsupported")
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-store, no-transform")
	h.Set("X-Accel-Buffering", "no")
	h.Set("Connection", "keep-alive")
	w.WriteHeader(200)
	fl.Flush()

	send := func(payload any) {
		b, _ := json.Marshal(payload)
		fmt.Fprintf(w, "data: %s\n\n", b)
		fl.Flush()
	}

	for i := 0; i < outTokens; i++ {
		select {
		case <-r.Context().Done():
			// 客户端断开：立即停止上游生成（网关应据此结算已生成部分）
			return
		case <-time.After(*perToken):
		}
		send(map[string]any{
			"id":      id,
			"object":  "chat.completion.chunk",
			"created": time.Now().Unix(),
			"model":   model,
			"choices": []map[string]any{{
				"index": 0,
				"delta": map[string]any{"content": fmt.Sprintf("tok%d ", i)},
			}},
		})
		tokenCount.Add(1)
	}

	if includeUsage {
		// 收尾 chunk（choices 为空）+ usage，模拟真实上游的最后一个包
		send(map[string]any{
			"id":      id,
			"object":  "chat.completion.chunk",
			"created": time.Now().Unix(),
			"model":   model,
			"choices": []any{},
			"usage": map[string]any{
				"prompt_tokens":     promptTokens,
				"completion_tokens": outTokens,
				"total_tokens":      promptTokens + outTokens,
			},
		})
	}
	fmt.Fprint(w, "data: [DONE]\n\n")
	fl.Flush()
}

func authOK(r *http.Request) bool {
	if *requireKey == "" {
		return true
	}
	h := r.Header.Get("Authorization")
	key := strings.TrimSpace(strings.TrimPrefix(h, "Bearer "))
	return key == *requireKey
}

func mockText(n int) string {
	var sb strings.Builder
	for i := 0; i < n; i++ {
		fmt.Fprintf(&sb, "tok%d ", i)
	}
	return sb.String()
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{
		"error": map[string]any{"message": msg, "type": "mock_error", "code": "mock"},
	})
}
