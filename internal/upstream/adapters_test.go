// 适配器单元测试：用 httptest 起假上游，覆盖非流式/流式解析、usage 提取、错误映射与字段透传。
package upstream

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gatehub/gatehub/internal/model"
	"github.com/gatehub/gatehub/internal/sse"
)

// eventRecorder 记录 StreamParser 向下游转发的事件。
type eventRecorder struct {
	events []string
	datas  [][]byte
	errs   []error
	done   int
}

func (r *eventRecorder) OnEvent(event string, data []byte) error {
	r.events = append(r.events, event)
	r.datas = append(r.datas, append([]byte(nil), data...))
	return nil
}

func (r *eventRecorder) OnError(err error) { r.errs = append(r.errs, err) }

func (r *eventRecorder) Done() { r.done++ }

// feedStream 用 internal/sse 逐事件喂给解析器，模拟数据面读取上游流的过程。
func feedStream(t *testing.T, r io.Reader, sp StreamParser) {
	t.Helper()
	p := sse.NewParser(r)
	for {
		ev, err := p.Next()
		if errors.Is(err, io.EOF) {
			return
		}
		if err != nil {
			t.Fatalf("sse parse: %v", err)
		}
		if err := sp.OnEvent(ev.Name, ev.Data); err != nil {
			t.Fatalf("stream parser rejected event: %v", err)
		}
	}
}

// captured 记录假上游收到的请求，便于断言路径/头/body。
type captured struct {
	path   string
	query  string
	header http.Header
	body   map[string]any
}

// echoServer 起一个假上游，把请求信息送到 channel 并回写固定响应。
func echoServer(t *testing.T, status int, contentType, body string) (*httptest.Server, <-chan captured) {
	t.Helper()
	ch := make(chan captured, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var decoded map[string]any
		if len(raw) > 0 {
			_ = json.Unmarshal(raw, &decoded)
		}
		ch <- captured{path: r.URL.Path, query: r.URL.RawQuery, header: r.Header.Clone(), body: decoded}
		w.Header().Set("Content-Type", contentType)
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv, ch
}

// TestOpenAIAdapterNonStreamUsage OpenAI 非流式：choices 与 usage（含 cached/reasoning 明细）。
func TestOpenAIAdapterNonStreamUsage(t *testing.T) {
	payload := `{"id":"chatcmpl-1","object":"chat.completion","created":1700000000,"model":"gpt-4o",
"choices":[{"index":0,"message":{"role":"assistant","content":"hello"},"finish_reason":"stop"}],
"usage":{"prompt_tokens":100,"completion_tokens":20,"total_tokens":120,
"prompt_tokens_details":{"cached_tokens":64},"completion_tokens_details":{"reasoning_tokens":8}}}`
	srv, got := echoServer(t, http.StatusOK, "application/json", payload)

	a := NewOpenAIAdapter()
	req := &CanonicalRequest{
		Model:    "gpt-4o",
		Messages: []Message{{Role: "user", Content: "hi"}},
		Endpoint: "chat/completions",
	}
	hreq, err := a.BuildRequest(context.Background(), srv.URL, "sk-test", req)
	if err != nil {
		t.Fatalf("BuildRequest: %v", err)
	}
	resp, err := http.DefaultClient.Do(hreq)
	if err != nil {
		t.Fatalf("do: %v", err)
	}
	defer resp.Body.Close() //nolint:errcheck // 测试收尾

	out, err := a.ParseResponse(context.Background(), resp)
	if err != nil {
		t.Fatalf("ParseResponse: %v", err)
	}
	if out.Usage.PromptTokens != 100 || out.Usage.CompletionTokens != 20 || out.Usage.TotalTokens != 120 {
		t.Fatalf("usage mismatch: %+v", out.Usage)
	}
	if out.Usage.CacheReadTokens != 64 {
		t.Fatalf("cached tokens not mapped: %+v", out.Usage)
	}
	if out.Usage.ReasoningTokens != 8 {
		t.Fatalf("reasoning tokens not mapped: %+v", out.Usage)
	}
	if len(out.Choices) != 1 || out.Choices[0].Message.Content != "hello" {
		t.Fatalf("choices mismatch: %+v", out.Choices)
	}

	req2 := <-got
	if req2.path != "/v1/chat/completions" {
		t.Fatalf("path = %s", req2.path)
	}
	if req2.header.Get("Authorization") != "Bearer sk-test" {
		t.Fatalf("authorization = %q", req2.header.Get("Authorization"))
	}
	if req2.header.Get("Content-Type") != "application/json" {
		t.Fatalf("content-type = %q", req2.header.Get("Content-Type"))
	}
}

// TestOpenAIAdapterStreamUsage OpenAI 流式：逐 chunk 累积文本与 usage，[DONE] 触发 Done。
func TestOpenAIAdapterStreamUsage(t *testing.T) {
	stream := strings.Join([]string{
		`data: {"id":"c1","object":"chat.completion.chunk","created":1,"model":"gpt-4o","choices":[{"index":0,"delta":{"role":"assistant","content":"He"}}]}`,
		``,
		`data: {"id":"c1","object":"chat.completion.chunk","created":1,"model":"gpt-4o","choices":[{"index":0,"delta":{"content":"llo"},"finish_reason":"stop"}]}`,
		``,
		`data: {"id":"c1","object":"chat.completion.chunk","created":1,"model":"gpt-4o","choices":[],"usage":{"prompt_tokens":9,"completion_tokens":3,"total_tokens":12,"prompt_tokens_details":{"cached_tokens":4}}}`,
		``,
		`data: [DONE]`,
		``,
	}, "\n")
	srv, got := echoServer(t, http.StatusOK, "text/event-stream", stream)

	a := NewOpenAIAdapter()
	req := &CanonicalRequest{
		Model:    "gpt-4o",
		Messages: []Message{{Role: "user", Content: "hi"}},
		Stream:   true,
		Endpoint: "chat/completions",
	}
	hreq, err := a.BuildRequest(context.Background(), srv.URL, "sk-test", req)
	if err != nil {
		t.Fatalf("BuildRequest: %v", err)
	}
	resp, err := http.DefaultClient.Do(hreq)
	if err != nil {
		t.Fatalf("do: %v", err)
	}
	defer resp.Body.Close() //nolint:errcheck // 测试收尾

	rec := &eventRecorder{}
	sp := newOpenAIStreamParser(rec)
	feedStream(t, resp.Body, sp)

	if sp.Text() != "Hello" {
		t.Fatalf("accumulated text = %q", sp.Text())
	}
	u := sp.Usage()
	if u.PromptTokens != 9 || u.CompletionTokens != 3 || u.TotalTokens != 12 || u.CacheReadTokens != 4 {
		t.Fatalf("stream usage mismatch: %+v", u)
	}
	if rec.done != 1 {
		t.Fatalf("Done called %d times", rec.done)
	}
	if len(rec.events) != 3 {
		t.Fatalf("forwarded events = %d, want 3 (chunks only, [DONE] 由 Done 承载)", len(rec.events))
	}

	req2 := <-got
	if v, ok := req2.body["stream"].(bool); !ok || !v {
		t.Fatalf("stream flag = %#v", req2.body["stream"])
	}
	opts, ok := req2.body["stream_options"].(map[string]any)
	if !ok || opts["include_usage"] != true {
		t.Fatalf("stream_options = %#v", req2.body["stream_options"])
	}
}

// TestAnthropicStreamUsage Anthropic 流式：message_delta 的 output_tokens 与 input_tokens 合并。
func TestAnthropicStreamUsage(t *testing.T) {
	stream := strings.Join([]string{
		`event: message_start`,
		`data: {"type":"message_start","message":{"id":"msg_1","model":"claude-3-5-sonnet","usage":{"input_tokens":37,"output_tokens":1,"cache_read_input_tokens":12}}}`,
		``,
		`event: content_block_delta`,
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Hi"}}`,
		``,
		`event: message_delta`,
		`data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":23}}`,
		``,
		`event: message_stop`,
		`data: {"type":"message_stop"}`,
		``,
	}, "\n")
	srv, got := echoServer(t, http.StatusOK, "text/event-stream", stream)

	a := NewAnthropicAdapter()
	req := &CanonicalRequest{
		Model:    "claude-3-5-sonnet",
		Messages: []Message{{Role: "system", Content: "be terse"}, {Role: "user", Content: "hi"}},
		Stream:   true,
	}
	hreq, err := a.BuildRequest(context.Background(), srv.URL, "sk-ant", req)
	if err != nil {
		t.Fatalf("BuildRequest: %v", err)
	}
	resp, err := http.DefaultClient.Do(hreq)
	if err != nil {
		t.Fatalf("do: %v", err)
	}
	defer resp.Body.Close() //nolint:errcheck // 测试收尾

	rec := &eventRecorder{}
	sp := newAnthropicStreamParser(rec)
	feedStream(t, resp.Body, sp)

	u := sp.Usage()
	if u.PromptTokens != 37 {
		t.Fatalf("input tokens = %d, want 37", u.PromptTokens)
	}
	if u.CompletionTokens != 23 {
		t.Fatalf("output tokens = %d, want 23 (来自 message_delta)", u.CompletionTokens)
	}
	if u.CacheReadTokens != 12 {
		t.Fatalf("cache read tokens = %d", u.CacheReadTokens)
	}
	if u.TotalTokens != 60 {
		t.Fatalf("total tokens = %d", u.TotalTokens)
	}
	if sp.Text() != "Hi" {
		t.Fatalf("text = %q", sp.Text())
	}
	if rec.done != 1 {
		t.Fatalf("Done called %d times", rec.done)
	}

	req2 := <-got
	if req2.path != "/v1/messages" {
		t.Fatalf("path = %s", req2.path)
	}
	if req2.header.Get("x-api-key") != "sk-ant" {
		t.Fatalf("x-api-key = %q", req2.header.Get("x-api-key"))
	}
	if v := req2.header.Get("anthropic-version"); v != anthropicVersion {
		t.Fatalf("anthropic-version = %q", v)
	}
	if sys, ok := req2.body["system"].(string); !ok || sys != "be terse" {
		t.Fatalf("system 未抽取到顶层: %#v", req2.body["system"])
	}
	msgs, _ := req2.body["messages"].([]any)
	if len(msgs) != 1 {
		t.Fatalf("system 消息应被移出 messages，实际 %d 条", len(msgs))
	}
	if mt, ok := req2.body["max_tokens"].(float64); !ok || int(mt) != anthropicDefaultMaxTokens {
		t.Fatalf("max_tokens 缺省值错误: %#v", req2.body["max_tokens"])
	}
}

// TestGeminiUsage Gemini 非流式与流式的 usageMetadata（含 cachedContentTokenCount）。
func TestGeminiUsage(t *testing.T) {
	nonStream := `{"candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"你好"}]},"finishReason":"STOP"}],
"usageMetadata":{"promptTokenCount":11,"candidatesTokenCount":5,"totalTokenCount":16,"cachedContentTokenCount":4,"thoughtsTokenCount":2}}`
	srv, got := echoServer(t, http.StatusOK, "application/json", nonStream)

	a := NewGeminiAdapter()
	req := &CanonicalRequest{
		Model:     "models/gemini-1.5-flash",
		Messages:  []Message{{Role: "system", Content: "be brief"}, {Role: "user", Content: "hi"}},
		MaxTokens: 256,
	}
	hreq, err := a.BuildRequest(context.Background(), srv.URL, "goog-key", req)
	if err != nil {
		t.Fatalf("BuildRequest: %v", err)
	}
	resp, err := http.DefaultClient.Do(hreq)
	if err != nil {
		t.Fatalf("do: %v", err)
	}
	defer resp.Body.Close() //nolint:errcheck // 测试收尾

	out, err := a.ParseResponse(context.Background(), resp)
	if err != nil {
		t.Fatalf("ParseResponse: %v", err)
	}
	if out.Usage.PromptTokens != 11 || out.Usage.CompletionTokens != 5 || out.Usage.TotalTokens != 16 {
		t.Fatalf("usage mismatch: %+v", out.Usage)
	}
	if out.Usage.CacheReadTokens != 4 {
		t.Fatalf("cachedContentTokenCount not mapped: %+v", out.Usage)
	}
	if len(out.Choices) != 1 || out.Choices[0].Message.Content != "你好" {
		t.Fatalf("choices mismatch: %+v", out.Choices)
	}

	req2 := <-got
	if req2.path != "/v1beta/models/gemini-1.5-flash:generateContent" {
		t.Fatalf("path = %s", req2.path)
	}
	if req2.header.Get("x-goog-api-key") != "goog-key" {
		t.Fatalf("x-goog-api-key = %q", req2.header.Get("x-goog-api-key"))
	}
	if _, ok := req2.body["systemInstruction"]; !ok {
		t.Fatalf("systemInstruction missing: %#v", req2.body)
	}
	gen, _ := req2.body["generationConfig"].(map[string]any)
	if gen["maxOutputTokens"] == nil {
		t.Fatalf("maxOutputTokens missing: %#v", req2.body["generationConfig"])
	}

	// 流式
	stream := strings.Join([]string{
		`data: {"candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"你"}]}}],"usageMetadata":{"promptTokenCount":11,"candidatesTokenCount":1,"totalTokenCount":12}}`,
		``,
		`data: {"candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"好"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":11,"candidatesTokenCount":5,"totalTokenCount":16,"cachedContentTokenCount":4}}`,
		``,
	}, "\n")
	srv2, got2 := echoServer(t, http.StatusOK, "text/event-stream", stream)
	req3 := &CanonicalRequest{
		Model:    "gemini-1.5-flash",
		Messages: []Message{{Role: "user", Content: "hi"}},
		Stream:   true,
	}
	hreq2, err := a.BuildRequest(context.Background(), srv2.URL, "goog-key", req3)
	if err != nil {
		t.Fatalf("BuildRequest(stream): %v", err)
	}
	resp2, err := http.DefaultClient.Do(hreq2)
	if err != nil {
		t.Fatalf("do(stream): %v", err)
	}
	defer resp2.Body.Close() //nolint:errcheck // 测试收尾

	rec := &eventRecorder{}
	sp := newGeminiStreamParser(rec)
	feedStream(t, resp2.Body, sp)

	if sp.Text() != "你好" {
		t.Fatalf("stream text = %q", sp.Text())
	}
	u := sp.Usage()
	if u.PromptTokens != 11 || u.CompletionTokens != 5 || u.CacheReadTokens != 4 {
		t.Fatalf("stream usage mismatch: %+v", u)
	}
	req4 := <-got2
	if req4.path != "/v1beta/models/gemini-1.5-flash:streamGenerateContent" {
		t.Fatalf("stream path = %s", req4.path)
	}
	if req4.query != "alt=sse" {
		t.Fatalf("stream query = %s", req4.query)
	}
}

// TestMapError 4xx/429/5xx 映射。
func TestMapError(t *testing.T) {
	cases := []struct {
		status    int
		wantCode  model.ErrorCode
		retryable bool
	}{
		{http.StatusBadRequest, model.ErrInvalidRequest, false},
		{http.StatusUnauthorized, model.ErrUpstreamAuth, false},
		{http.StatusTooManyRequests, model.ErrUpstreamRateLimit, true},
		{http.StatusInternalServerError, model.ErrUpstreamError, true},
	}
	body := []byte(`{"error":{"message":"boom","type":"invalid_request_error","code":"bad"}}`)
	for _, tc := range cases {
		for _, a := range []Adapter{NewOpenAIAdapter(), NewAzureAdapter(), NewAnthropicAdapter(), NewOpenAICompatibleAdapter()} {
			ge := a.MapError(tc.status, body)
			if ge == nil {
				t.Fatalf("%s status %d: nil error", a.Name(), tc.status)
			}
			if ge.HTTPStatus != tc.status {
				t.Fatalf("%s status %d: HTTPStatus = %d", a.Name(), tc.status, ge.HTTPStatus)
			}
			if ge.Code != tc.wantCode {
				t.Fatalf("%s status %d: Code = %s, want %s", a.Name(), tc.status, ge.Code, tc.wantCode)
			}
			if ge.Retryable != tc.retryable {
				t.Fatalf("%s status %d: Retryable = %v", a.Name(), tc.status, ge.Retryable)
			}
			if ge.Message != "boom" {
				t.Fatalf("%s status %d: Message = %q", a.Name(), tc.status, ge.Message)
			}
			if len(ge.UpstreamRaw) == 0 {
				t.Fatalf("%s status %d: UpstreamRaw 丢失", a.Name(), tc.status)
			}
		}
	}
}

// TestCustomAdapterPassthrough custom 渠道：未知字段透传、{model} 占位符、extra_headers。
func TestCustomAdapterPassthrough(t *testing.T) {
	srv, got := echoServer(t, http.StatusOK, "application/json",
		`{"id":"x","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)

	a := NewCustomAdapter()
	req := &CanonicalRequest{
		Model:    "vendor-model-1",
		Messages: []Message{{Role: "user", Content: "hi"}},
		Endpoint: "chat/completions",
		Raw: map[string]any{
			"custom_field":     "keep-me",
			"vendor_opt":       map[string]any{"level": 2},
			"presence_penalty": 0.5,
		},
	}
	ctx := ContextWithExtraHeaders(context.Background(), map[string]string{
		"X-Vendor-Key":  "v-123",
		"Authorization": "Token custom-abc",
	})
	base := srv.URL + "/{model}"
	hreq, err := a.BuildRequest(ctx, base, "sk-default", req)
	if err != nil {
		t.Fatalf("BuildRequest: %v", err)
	}
	resp, err := http.DefaultClient.Do(hreq)
	if err != nil {
		t.Fatalf("do: %v", err)
	}
	defer resp.Body.Close() //nolint:errcheck // 测试收尾

	req2 := <-got
	if req2.path != "/vendor-model-1/v1/chat/completions" {
		t.Fatalf("path = %s（{model} 占位符未替换）", req2.path)
	}
	if req2.body["custom_field"] != "keep-me" {
		t.Fatalf("未知字段未透传: %#v", req2.body["custom_field"])
	}
	if v, ok := req2.body["vendor_opt"].(map[string]any); !ok || v["level"] != float64(2) {
		t.Fatalf("嵌套未知字段未透传: %#v", req2.body["vendor_opt"])
	}
	if req2.body["model"] != "vendor-model-1" {
		t.Fatalf("model = %#v", req2.body["model"])
	}
	if _, ok := req2.body["messages"]; !ok {
		t.Fatalf("messages 缺失")
	}
	if req2.header.Get("X-Vendor-Key") != "v-123" {
		t.Fatalf("extra_headers 未注入: %q", req2.header.Get("X-Vendor-Key"))
	}
	if req2.header.Get("Authorization") != "Token custom-abc" {
		t.Fatalf("自定义鉴权头应优先于 Bearer: %q", req2.header.Get("Authorization"))
	}
}

// TestOpenAIWhitelist openai 适配器只发白名单字段（不被 Raw 里的私有字段污染）。
func TestOpenAIWhitelist(t *testing.T) {
	srv, got := echoServer(t, http.StatusOK, "application/json", `{"choices":[],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)
	a := NewOpenAIAdapter()
	req := &CanonicalRequest{
		Model:    "gpt-4o-mini",
		Messages: []Message{{Role: "user", Content: "hi"}},
		Endpoint: "chat/completions",
		Raw:      map[string]any{"vendor_private": "x", "logprobs": true},
	}
	hreq, err := a.BuildRequest(context.Background(), srv.URL+"/v1/", "k", req)
	if err != nil {
		t.Fatalf("BuildRequest: %v", err)
	}
	resp, err := http.DefaultClient.Do(hreq)
	if err != nil {
		t.Fatalf("do: %v", err)
	}
	defer resp.Body.Close() //nolint:errcheck // 测试收尾

	req2 := <-got
	if req2.path != "/v1/chat/completions" {
		t.Fatalf("path = %s（baseURL 已含 /v1 时不应重复拼接）", req2.path)
	}
	if _, ok := req2.body["vendor_private"]; ok {
		t.Fatalf("openai 不应透传未知字段: %#v", req2.body)
	}
	if _, ok := req2.body["logprobs"]; ok {
		t.Fatalf("openai 不应透传白名单外字段: %#v", req2.body)
	}
}

// TestRegistry 注册表与别名。
func TestRegistry(t *testing.T) {
	want := []string{"openai", "anthropic", "gemini", "azure", "openai_compatible", "custom"}
	reg := Registry()
	for _, k := range want {
		if _, ok := reg[k]; !ok {
			t.Fatalf("Registry 缺少 %s", k)
		}
	}
	for _, k := range []string{"OpenAI", "azure-openai", "claude", "custom", "openai_compatible"} {
		if _, ok := Get(k); !ok {
			t.Fatalf("Get(%q) 失败", k)
		}
	}
	if _, ok := Get("no-such-kind"); ok {
		t.Fatalf("未知类型不应命中")
	}
}
