// 本文件集中放置 OpenAI 兼容协议（openai / azure / openai_compatible / custom）共用的
// 请求组包、响应解析、流式解析与错误映射实现，避免各适配器之间复制粘贴大段同构代码。
package upstream

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"

	"github.com/gatehub/gatehub/internal/model"
)

const (
	// maxResponseBytes 非流式响应读取上限（16MB），防止异常上游把进程内存打爆。
	maxResponseBytes = 16 << 20
	// maxUpstreamMessage 错误信息截断长度，避免把整页 HTML 回写给客户端。
	maxUpstreamMessage = 1024
)

// ---------------------------------------------------------------------------
// URL 与通用 HTTP 工具
// ---------------------------------------------------------------------------

// joinBasePath 把上游基础地址与接口路径拼成完整 URL。
// 基础地址已带 /v1、/v1beta 版本段时自动去重，避免拼出 /v1/v1/chat/completions。
func joinBasePath(base, path string) string {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	p, query, hasQuery := strings.Cut(path, "?")
	if base == "" {
		if hasQuery {
			return p + "?" + query
		}
		return p
	}
	for _, prefix := range []string{"/v1beta", "/v1"} {
		if strings.HasSuffix(base, prefix) && strings.HasPrefix(p, prefix+"/") {
			p = strings.TrimPrefix(p, prefix)
			break
		}
	}
	out := base + p
	if hasQuery {
		out += "?" + query
	}
	return out
}

// newJSONRequest 用 encoding/json 组包并构造带 context 的请求。
func newJSONRequest(ctx context.Context, method, rawURL string, payload any, headers map[string]string) (*http.Request, error) {
	var buf bytes.Buffer
	if payload != nil {
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(payload); err != nil {
			return nil, fmt.Errorf("upstream: encode request body: %w", err)
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, rawURL, bytes.NewReader(buf.Bytes()))
	if err != nil {
		return nil, fmt.Errorf("upstream: build request: %w", err)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	return req, nil
}

// readAllLimited 带上限读取响应体。
func readAllLimited(r io.Reader) ([]byte, error) {
	if r == nil {
		return nil, fmt.Errorf("upstream: nil response body")
	}
	b, err := io.ReadAll(io.LimitReader(r, maxResponseBytes+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxResponseBytes {
		return nil, fmt.Errorf("upstream: response exceeds %d bytes", maxResponseBytes)
	}
	return b, nil
}

// doRequest 发送无 body 的探测请求（ListModels / Test 使用）。
func doRequest(ctx context.Context, method, rawURL string, headers map[string]string) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, rawURL, nil)
	if err != nil {
		return 0, nil, fmt.Errorf("upstream: build request: %w", err)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("upstream: %s %s: %w", method, rawURL, err)
	}
	defer resp.Body.Close() //nolint:errcheck // 只读响应，关闭失败无意义
	body, err := readAllLimited(resp.Body)
	if err != nil {
		return resp.StatusCode, nil, fmt.Errorf("upstream: read body: %w", err)
	}
	return resp.StatusCode, body, nil
}

// ---------------------------------------------------------------------------
// 请求组包：canonical -> OpenAI 风格 body
// ---------------------------------------------------------------------------

// openAIEndpointExtra 非 chat 端点必需的请求字段。
// canonical 上没有 input/prompt/voice 等字段，只能从 Raw 里按白名单取。
var openAIEndpointExtra = map[string][]string{
	"embeddings": {"input", "encoding_format", "dimensions"},
	"images":     {"prompt", "n", "size", "quality", "style", "response_format", "output_format", "background", "moderation"},
	"audio":      {"input", "voice", "response_format", "speed", "instructions", "timestamp_granularities"},
}

// endpointKey 把外部传入的 endpoint 归一为四类。
func endpointKey(ep string) string {
	ep = strings.ToLower(strings.TrimSpace(ep))
	switch {
	case strings.HasPrefix(ep, "embedding"):
		return "embeddings"
	case strings.HasPrefix(ep, "image"):
		return "images"
	case strings.HasPrefix(ep, "audio"):
		return "audio"
	default:
		return "chat"
	}
}

// buildOpenAIBody 组装 OpenAI 协议请求体。
// passthroughRaw=true 时先铺 req.Raw（custom/openai_compatible 的未知字段透传），
// 再由 canonical 强制覆盖白名单字段；passthroughRaw=false 时只取 canonical 字段与端点白名单。
func buildOpenAIBody(req *CanonicalRequest, passthroughRaw bool) map[string]any {
	if req == nil {
		return map[string]any{}
	}
	body := make(map[string]any, 16)
	if passthroughRaw {
		for k, v := range req.Raw {
			body[k] = v
		}
	}
	if req.Model != "" {
		body["model"] = req.Model
	}
	if req.Stream {
		body["stream"] = true
	}

	key := endpointKey(req.Endpoint)
	if key != "chat" {
		// embeddings / images / audio：canonical 字段基本不适用，只按端点白名单取 Raw。
		for _, k := range openAIEndpointExtra[key] {
			if v, ok := req.Raw[k]; ok {
				body[k] = v
			}
		}
		if req.User != "" {
			body["user"] = req.User
		}
		return body
	}

	// chat/completions：严格参数白名单（model/messages/max_tokens/temperature/
	// top_p/stop/stream/stream_options/tools/tool_choice/response_format/seed/user）。
	if req.Messages != nil {
		body["messages"] = req.Messages
	}
	if req.MaxTokens > 0 {
		body["max_tokens"] = req.MaxTokens
	}
	if req.Temperature != nil {
		body["temperature"] = *req.Temperature
	}
	if req.TopP != nil {
		body["top_p"] = *req.TopP
	}
	if len(req.Stop) > 0 {
		body["stop"] = req.Stop
	}
	if len(req.Tools) > 0 {
		body["tools"] = req.Tools
	}
	if req.ToolChoice != nil {
		body["tool_choice"] = req.ToolChoice
	}
	if req.ResponseFormat != nil {
		body["response_format"] = req.ResponseFormat
	}
	if req.Seed != nil {
		body["seed"] = *req.Seed
	}
	if req.User != "" {
		body["user"] = req.User
	}
	if req.Stream {
		// 流式强制带 usage 统计，否则末尾拿不到 token 数只能估算。
		body["stream_options"] = map[string]any{"include_usage": true}
	}
	return body
}

// openAIEndpointPath 返回 OpenAI 协议下各端点的路径。
func openAIEndpointPath(ep string) string {
	ep = strings.ToLower(strings.TrimSpace(ep))
	switch {
	case strings.HasPrefix(ep, "embedding"):
		return "/v1/embeddings"
	case strings.HasPrefix(ep, "image"):
		return "/v1/images/generations"
	case strings.HasPrefix(ep, "audio/transcri"):
		return "/v1/audio/transcriptions"
	case strings.HasPrefix(ep, "audio"):
		return "/v1/audio/speech"
	default:
		return "/v1/chat/completions"
	}
}

// ---------------------------------------------------------------------------
// 非流式响应解析
// ---------------------------------------------------------------------------

// openAIUsage OpenAI 风格 usage（含缓存与推理明细）。
type openAIUsage struct {
	PromptTokens            int                 `json:"prompt_tokens"`
	CompletionTokens        int                 `json:"completion_tokens"`
	TotalTokens             int                 `json:"total_tokens"`
	PromptTokensDetails     *openAIPromptDetail `json:"prompt_tokens_details,omitempty"`
	CompletionTokensDetails *openAIComplDetail  `json:"completion_tokens_details,omitempty"`
}

// openAIPromptDetail prompt 明细。
type openAIPromptDetail struct {
	CachedTokens int `json:"cached_tokens"`
}

// openAIComplDetail completion 明细。
type openAIComplDetail struct {
	ReasoningTokens int `json:"reasoning_tokens"`
}

// canonical 转换为内部统一 Usage。
func (u *openAIUsage) canonical() Usage {
	if u == nil {
		return Usage{}
	}
	out := Usage{
		PromptTokens:     u.PromptTokens,
		CompletionTokens: u.CompletionTokens,
		TotalTokens:      u.TotalTokens,
	}
	if u.PromptTokensDetails != nil {
		out.CacheReadTokens = u.PromptTokensDetails.CachedTokens
	}
	if u.CompletionTokensDetails != nil {
		out.ReasoningTokens = u.CompletionTokensDetails.ReasoningTokens
	}
	if out.TotalTokens == 0 {
		out.TotalTokens = out.PromptTokens + out.CompletionTokens
	}
	return out
}

// openAIRespMessage 响应中的 message（content 用 RawMessage 保留原始形态）。
type openAIRespMessage struct {
	Role       string          `json:"role"`
	Content    json.RawMessage `json:"content"`
	Name       string          `json:"name,omitempty"`
	ToolCalls  []ToolCall      `json:"tool_calls,omitempty"`
	ToolCallID string          `json:"tool_call_id,omitempty"`
}

// openAIChoice 响应 choice。
type openAIChoice struct {
	Index        int               `json:"index"`
	Message      openAIRespMessage `json:"message"`
	FinishReason string            `json:"finish_reason"`
}

// openAIChatResp chat/completions 响应体。
type openAIChatResp struct {
	ID      string         `json:"id"`
	Object  string         `json:"object"`
	Created int64          `json:"created"`
	Model   string         `json:"model"`
	Choices []openAIChoice `json:"choices"`
	Usage   *openAIUsage   `json:"usage"`
}

// decodeMessageContent 把 content 解成 string 或 []ContentPart，保持多模态结构。
func decodeMessageContent(raw json.RawMessage) any {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err == nil {
			return s
		}
		return ""
	}
	if trimmed[0] == '[' {
		var parts []ContentPart
		if err := json.Unmarshal(trimmed, &parts); err == nil {
			return parts
		}
	}
	return json.RawMessage(append([]byte(nil), trimmed...))
}

// parseOpenAIResponseBody 解析 OpenAI 协议响应体。
// 非 chat 结构（embeddings/images 或二进制）不报错，仅保留 RawBody 交给直通逻辑。
func parseOpenAIResponseBody(body []byte, contentType string) (*CanonicalResponse, error) {
	resp := &CanonicalResponse{RawBody: body, ContentType: contentType}
	var raw openAIChatResp
	if err := json.Unmarshal(body, &raw); err != nil {
		return resp, nil
	}
	resp.ID = raw.ID
	resp.Object = raw.Object
	resp.Created = raw.Created
	resp.Model = raw.Model
	resp.Usage = raw.Usage.canonical()
	for _, c := range raw.Choices {
		msg := Message{
			Role:       c.Message.Role,
			Content:    decodeMessageContent(c.Message.Content),
			Name:       c.Message.Name,
			ToolCalls:  c.Message.ToolCalls,
			ToolCallID: c.Message.ToolCallID,
		}
		if msg.Role == "" {
			msg.Role = "assistant"
		}
		resp.Choices = append(resp.Choices, Choice{
			Index:        c.Index,
			Message:      msg,
			FinishReason: c.FinishReason,
		})
	}
	return resp, nil
}

// parseOpenAIResponse 读取并解析非流式响应；status>=400 时返回 *model.GatewayError。
func parseOpenAIResponse(resp *http.Response) (*CanonicalResponse, error) {
	if resp == nil {
		return nil, fmt.Errorf("upstream: nil http response")
	}
	body, err := readAllLimited(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("upstream: read response: %w", err)
	}
	ct := resp.Header.Get("Content-Type")
	if resp.StatusCode >= 400 {
		return nil, mapOpenAIError(resp.StatusCode, body)
	}
	return parseOpenAIResponseBody(body, ct)
}

// parseOpenAIModels 解析 /v1/models 响应。
func parseOpenAIModels(body []byte) ([]ModelInfoItem, error) {
	var raw struct {
		Data   []ModelInfoItem `json:"data"`
		Models []ModelInfoItem `json:"models"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, fmt.Errorf("upstream: decode models: %w", err)
	}
	if raw.Data != nil {
		return raw.Data, nil
	}
	return raw.Models, nil
}

// ---------------------------------------------------------------------------
// 错误映射
// ---------------------------------------------------------------------------

// extractErrorMessage 从 OpenAI/Anthropic/Gemini 三种错误体中提取可读信息。
func extractErrorMessage(body []byte) string {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return "upstream returned empty error body"
	}
	var wrapper struct {
		Error   json.RawMessage `json:"error"`
		Message string          `json:"message"`
	}
	if err := json.Unmarshal(trimmed, &wrapper); err == nil {
		if len(wrapper.Error) > 0 {
			if msg := messageFromRaw(wrapper.Error); msg != "" {
				return truncateMessage(msg)
			}
		}
		if wrapper.Message != "" {
			return truncateMessage(wrapper.Message)
		}
	}
	return truncateMessage(string(trimmed))
}

// messageFromRaw error 字段可能是对象，也可能是字符串。
func messageFromRaw(raw json.RawMessage) string {
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	var obj struct {
		Message string `json:"message"`
	}
	if err := json.Unmarshal(raw, &obj); err == nil {
		return obj.Message
	}
	return ""
}

// truncateMessage 截断且不破坏 UTF-8。
func truncateMessage(s string) string {
	if len(s) <= maxUpstreamMessage {
		return s
	}
	return strings.ToValidUTF8(s[:maxUpstreamMessage], "") + "…"
}

// mapOpenAIError 将上游状态码映射为网关错误（保留原始 body 供排障）。
func mapOpenAIError(status int, body []byte) *model.GatewayError {
	msg := extractErrorMessage(body)
	var ge *model.GatewayError
	switch {
	case status == 400 || status == 422:
		ge = model.Upstream(status, model.ErrInvalidRequest, msg)
	case status == 401:
		ge = model.Upstream(status, model.ErrUpstreamAuth, msg)
	case status == 402:
		ge = model.Upstream(status, model.ErrQuotaExhausted, msg)
	case status == 403:
		ge = model.Upstream(status, model.ErrForbidden, msg)
	case status == 404:
		ge = model.Upstream(status, model.ErrNotFound, msg)
	case status == 429:
		ge = model.Upstream(status, model.ErrUpstreamRateLimit, msg)
	case status >= 500:
		ge = model.Upstream(status, model.ErrUpstreamError, msg)
	default:
		ge = model.Upstream(status, model.ErrUpstreamError, msg)
	}
	ge.UpstreamRaw = body
	return ge
}

// ---------------------------------------------------------------------------
// 流式解析（chat.completion.chunk）
// ---------------------------------------------------------------------------

// openAIStreamDelta 流式增量。
type openAIStreamDelta struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// openAIStreamChoice 流式 choice。
type openAIStreamChoice struct {
	Index        int               `json:"index"`
	Delta        openAIStreamDelta `json:"delta"`
	FinishReason *string           `json:"finish_reason"`
}

// openAIStreamEnvelope 单个流式事件。
type openAIStreamEnvelope struct {
	ID      string               `json:"id"`
	Object  string               `json:"object"`
	Created int64                `json:"created"`
	Model   string               `json:"model"`
	Choices []openAIStreamChoice `json:"choices"`
	Usage   *openAIUsage         `json:"usage"`
	Error   *struct {
		Message string `json:"message"`
		Type    string `json:"type"`
	} `json:"error"`
}

// openAIStreamParser OpenAI 协议流式解析器：逐事件累积文本与 usage。
type openAIStreamParser struct {
	next EventHandler // 可选的向下游转发目标

	mu       sync.Mutex
	text     strings.Builder
	usage    Usage
	sawUsage bool
	done     bool
	id       string
	model    string
	created  int64
}

// newOpenAIStreamParser 创建解析器。next 为 nil 表示只解析不转发。
func newOpenAIStreamParser(next EventHandler) *openAIStreamParser {
	return &openAIStreamParser{next: next}
}

// Name 便于日志定位（非接口要求）。
func (p *openAIStreamParser) Name() string { return "openai-stream" }

// OnEvent 处理单个 SSE 事件。
func (p *openAIStreamParser) OnEvent(event string, data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return nil
	}
	if bytes.Equal(trimmed, []byte("[DONE]")) {
		p.Done()
		return nil
	}
	var env openAIStreamEnvelope
	if err := json.Unmarshal(trimmed, &env); err != nil {
		p.OnError(fmt.Errorf("upstream: decode stream event: %w", err))
		return nil // 单事件损坏不终止整条流，由 usage 兜底估算
	}
	if env.Error != nil {
		p.OnError(model.Upstream(500, model.ErrUpstreamError, truncateMessage(env.Error.Message)))
		return nil
	}

	p.mu.Lock()
	if env.ID != "" {
		p.id = env.ID
	}
	if env.Model != "" {
		p.model = env.Model
	}
	if env.Created != 0 {
		p.created = env.Created
	}
	for _, c := range env.Choices {
		if c.Delta.Content != "" {
			p.text.WriteString(c.Delta.Content)
		}
	}
	if env.Usage != nil {
		p.usage = env.Usage.canonical()
		p.sawUsage = true
	}
	p.mu.Unlock()

	if p.next != nil {
		return p.next.OnEvent(event, data)
	}
	return nil
}

// OnError 转发解析错误。
func (p *openAIStreamParser) OnError(err error) {
	if err != nil && p.next != nil {
		p.next.OnError(err)
	}
}

// Done 标记流结束；重复调用只向下游发一次。
func (p *openAIStreamParser) Done() {
	p.mu.Lock()
	already := p.done
	p.done = true
	p.mu.Unlock()
	if !already && p.next != nil {
		p.next.Done()
	}
}

// Usage 返回解析到的 usage。
func (p *openAIStreamParser) Usage() Usage {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.usage
}

// Text 返回累积文本（用于无 usage 时的估算兜底）。
func (p *openAIStreamParser) Text() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.text.String()
}

// contentToText 把任意 content 归一为纯文本（system 提取、估算使用）。
func contentToText(content any) string {
	switch v := content.(type) {
	case nil:
		return ""
	case string:
		return v
	}
	parts, ok := normalizeContentParts(content)
	if !ok {
		b, err := json.Marshal(content)
		if err != nil {
			return ""
		}
		return string(b)
	}
	var sb strings.Builder
	for _, p := range parts {
		if p.Type == "text" && p.Text != "" {
			if sb.Len() > 0 {
				sb.WriteString("\n")
			}
			sb.WriteString(p.Text)
		}
	}
	return sb.String()
}

// normalizeContentParts 通过 JSON 往返把任意形态的 content 归一为 []ContentPart
// （兼容 proxy 传入的 []any / map[string]any 形态）。
func normalizeContentParts(content any) ([]ContentPart, bool) {
	if content == nil {
		return nil, false
	}
	if parts, ok := content.([]ContentPart); ok {
		return parts, true
	}
	b, err := json.Marshal(content)
	if err != nil {
		return nil, false
	}
	var parts []ContentPart
	if err := json.Unmarshal(b, &parts); err != nil {
		return nil, false
	}
	return parts, true
}
