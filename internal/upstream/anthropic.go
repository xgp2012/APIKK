// Anthropic Messages API 适配器（/v1/messages）。
package upstream

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"

	"github.com/gatehub/gatehub/internal/model"
)

const (
	// anthropicVersion Anthropic 必带版本头。
	anthropicVersion = "2023-06-01"
	// anthropicDefaultMaxTokens max_tokens 在 Anthropic 侧必填，缺省给 4096。
	anthropicDefaultMaxTokens = 4096
)

// anthropicPassKeys 允许从 Raw 透传的 Anthropic 专属字段（OpenAI 的 n/logprobs 等不可透传）。
var anthropicPassKeys = []string{"thinking", "metadata", "top_k", "service_tier", "container"}

// AnthropicAdapter Anthropic 官方 API 适配器。
type AnthropicAdapter struct{}

// NewAnthropicAdapter 创建 Anthropic 适配器。
func NewAnthropicAdapter() *AnthropicAdapter { return &AnthropicAdapter{} }

// Name 适配器名。
func (a *AnthropicAdapter) Name() string { return "anthropic" }

// BuildRequest 组装 /v1/messages 请求：x-api-key + anthropic-version 鉴权。
func (a *AnthropicAdapter) BuildRequest(ctx context.Context, baseURL, apiKey string, req *CanonicalRequest) (*http.Request, error) {
	if req == nil {
		return nil, model.BadRequest("upstream: nil canonical request")
	}
	url := joinBasePath(baseURL, "/v1/messages")
	headers := map[string]string{
		"Content-Type":      "application/json",
		"Accept":            "application/json",
		"anthropic-version": anthropicVersion,
	}
	if req.Stream {
		headers["Accept"] = "text/event-stream"
	}
	if apiKey != "" {
		headers["x-api-key"] = apiKey
	}
	hreq, err := newJSONRequest(ctx, http.MethodPost, url, buildAnthropicBody(req), headers)
	if err != nil {
		return nil, fmt.Errorf("anthropic: %w", err)
	}
	return hreq, nil
}

// buildAnthropicBody canonical -> Anthropic 请求体。
func buildAnthropicBody(req *CanonicalRequest) map[string]any {
	body := make(map[string]any, 12)
	if req.Model != "" {
		body["model"] = req.Model
	}
	// max_tokens 必填。
	maxTokens := req.MaxTokens
	if maxTokens <= 0 {
		maxTokens = anthropicDefaultMaxTokens
	}
	body["max_tokens"] = maxTokens
	if req.Stream {
		body["stream"] = true
	}
	if req.Temperature != nil {
		body["temperature"] = *req.Temperature
	}
	if req.TopP != nil {
		body["top_p"] = *req.TopP
	}
	if len(req.Stop) > 0 {
		body["stop_sequences"] = req.Stop
	}

	// system 消息抽取为顶层 system（多个合并）。
	var systemParts []string
	msgs := make([]map[string]any, 0, len(req.Messages))
	for _, m := range req.Messages {
		switch strings.ToLower(m.Role) {
		case "system", "developer":
			if text := contentToText(m.Content); text != "" {
				systemParts = append(systemParts, text)
			}
		case "tool":
			// tool 结果在 Anthropic 侧是 user 消息里的 tool_result block。
			block := map[string]any{
				"type":        "tool_result",
				"tool_use_id": m.ToolCallID,
				"content":     contentToText(m.Content),
			}
			msgs = appendAnthropicMessage(msgs, "user", []map[string]any{block})
		case "assistant":
			blocks := anthropicContentBlocks(m.Content)
			for _, tc := range m.ToolCalls {
				input := json.RawMessage(tc.Function.Arguments)
				if !json.Valid(input) {
					input = json.RawMessage("{}")
				}
				blocks = append(blocks, map[string]any{
					"type":  "tool_use",
					"id":    tc.ID,
					"name":  tc.Function.Name,
					"input": input,
				})
			}
			msgs = appendAnthropicMessage(msgs, "assistant", blocks)
		default:
			msgs = appendAnthropicMessage(msgs, "user", anthropicContentBlocks(m.Content))
		}
	}
	if len(systemParts) > 0 {
		body["system"] = strings.Join(systemParts, "\n\n")
	}
	body["messages"] = msgs

	if tools := anthropicTools(req.Tools); len(tools) > 0 {
		body["tools"] = tools
		if tc := anthropicToolChoice(req.ToolChoice); tc != nil {
			body["tool_choice"] = tc
		}
	}

	// 透传 Anthropic 专属扩展字段（thinking/metadata/top_k 等）。
	for _, k := range anthropicPassKeys {
		if v, ok := req.Raw[k]; ok && v != nil {
			body[k] = v
		}
	}
	return body
}

// appendAnthropicMessage 追加消息；相邻同角色消息合并 content 数组
// （Anthropic 要求 user/assistant 交替，合并后 tool_result 才会落在同一个 user 消息里）。
func appendAnthropicMessage(msgs []map[string]any, role string, blocks []map[string]any) []map[string]any {
	if len(blocks) == 0 {
		blocks = []map[string]any{{"type": "text", "text": ""}}
	}
	if n := len(msgs); n > 0 {
		if last := msgs[n-1]; last["role"] == role {
			if prev, ok := last["content"].([]map[string]any); ok {
				last["content"] = append(prev, blocks...)
				return msgs
			}
		}
	}
	return append(msgs, map[string]any{"role": role, "content": blocks})
}

// anthropicContentBlocks 把 canonical content 转为 Anthropic content block 数组。
func anthropicContentBlocks(content any) []map[string]any {
	if content == nil {
		return nil
	}
	if s, ok := content.(string); ok {
		if s == "" {
			return nil
		}
		return []map[string]any{{"type": "text", "text": s}}
	}
	parts, ok := normalizeContentParts(content)
	if !ok {
		if text := contentToText(content); text != "" {
			return []map[string]any{{"type": "text", "text": text}}
		}
		return nil
	}
	blocks := make([]map[string]any, 0, len(parts))
	for _, p := range parts {
		switch p.Type {
		case "text":
			blocks = append(blocks, map[string]any{"type": "text", "text": p.Text})
		case "image_url":
			if p.ImageURL == nil || p.ImageURL.URL == "" {
				continue
			}
			blocks = append(blocks, map[string]any{
				"type":   "image",
				"source": anthropicImageSource(p.ImageURL.URL),
			})
		}
	}
	return blocks
}

// anthropicImageSource data: URL 转 base64 source，否则用 url source。
func anthropicImageSource(rawURL string) map[string]any {
	if rest, ok := strings.CutPrefix(rawURL, "data:"); ok {
		meta, data, found := strings.Cut(rest, ",")
		if found {
			mediaType := strings.TrimSuffix(meta, ";base64")
			if mediaType == "" {
				mediaType = "image/png"
			}
			return map[string]any{
				"type":       "base64",
				"media_type": mediaType,
				"data":       data,
			}
		}
	}
	return map[string]any{"type": "url", "url": rawURL}
}

// anthropicTools canonical tools -> Anthropic tools（input_schema）。
func anthropicTools(tools []Tool) []map[string]any {
	if len(tools) == 0 {
		return nil
	}
	out := make([]map[string]any, 0, len(tools))
	for _, t := range tools {
		schema := t.Function.Parameters
		if len(schema) == 0 || !json.Valid(schema) {
			schema = json.RawMessage(`{"type":"object","properties":{}}`)
		}
		item := map[string]any{
			"name":         t.Function.Name,
			"input_schema": schema,
		}
		if t.Function.Description != "" {
			item["description"] = t.Function.Description
		}
		out = append(out, item)
	}
	return out
}

// anthropicToolChoice canonical tool_choice -> Anthropic tool_choice。
func anthropicToolChoice(choice any) map[string]any {
	switch v := choice.(type) {
	case nil:
		return nil
	case string:
		switch v {
		case "auto":
			return map[string]any{"type": "auto"}
		case "required", "any":
			return map[string]any{"type": "any"}
		case "none":
			// Anthropic 无 none 语义：不设置即等价。
			return nil
		default:
			return map[string]any{"type": "tool", "name": v}
		}
	}
	b, err := json.Marshal(choice)
	if err != nil {
		return nil
	}
	var obj struct {
		Type     string `json:"type"`
		Function struct {
			Name string `json:"name"`
		} `json:"function"`
		Name string `json:"name"`
	}
	if err := json.Unmarshal(b, &obj); err != nil {
		return nil
	}
	switch obj.Type {
	case "auto":
		return map[string]any{"type": "auto"}
	case "any", "required":
		return map[string]any{"type": "any"}
	case "function", "tool":
		name := obj.Function.Name
		if name == "" {
			name = obj.Name
		}
		if name == "" {
			return nil
		}
		return map[string]any{"type": "tool", "name": name}
	}
	return nil
}

// anthropicUsage Anthropic usage。
type anthropicUsage struct {
	InputTokens              int `json:"input_tokens"`
	OutputTokens             int `json:"output_tokens"`
	CacheReadInputTokens     int `json:"cache_read_input_tokens"`
	CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
}

// canonical 转换为内部统一 Usage。
func (u *anthropicUsage) canonical() Usage {
	if u == nil {
		return Usage{}
	}
	out := Usage{
		PromptTokens:     u.InputTokens,
		CompletionTokens: u.OutputTokens,
		CacheReadTokens:  u.CacheReadInputTokens,
		CacheWriteTokens: u.CacheCreationInputTokens,
	}
	out.TotalTokens = out.PromptTokens + out.CompletionTokens
	return out
}

// anthropicResp 非流式响应。
type anthropicResp struct {
	ID      string `json:"id"`
	Type    string `json:"type"`
	Role    string `json:"role"`
	Model   string `json:"model"`
	Content []struct {
		Type  string          `json:"type"`
		Text  string          `json:"text"`
		ID    string          `json:"id"`
		Name  string          `json:"name"`
		Input json.RawMessage `json:"input"`
	} `json:"content"`
	StopReason string          `json:"stop_reason"`
	Usage      *anthropicUsage `json:"usage"`
}

// anthropicFinishReason stop_reason -> OpenAI finish_reason。
func anthropicFinishReason(reason string) string {
	switch reason {
	case "end_turn", "stop_sequence", "pause_turn":
		return "stop"
	case "max_tokens":
		return "length"
	case "tool_use":
		return "tool_calls"
	case "refusal":
		return "content_filter"
	default:
		if reason == "" {
			return "stop"
		}
		return reason
	}
}

// ParseResponse 解析 Anthropic 响应：content[] 的 text/tool_use 映射回 choices。
func (a *AnthropicAdapter) ParseResponse(_ context.Context, resp *http.Response) (*CanonicalResponse, error) {
	if resp == nil {
		return nil, fmt.Errorf("upstream: nil http response")
	}
	body, err := readAllLimited(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("upstream: read response: %w", err)
	}
	if resp.StatusCode >= 400 {
		return nil, a.MapError(resp.StatusCode, body)
	}
	out := &CanonicalResponse{
		RawBody:     body,
		ContentType: resp.Header.Get("Content-Type"),
	}
	var raw anthropicResp
	if err := json.Unmarshal(body, &raw); err != nil {
		return out, nil
	}
	out.ID = raw.ID
	out.Object = "chat.completion"
	out.Model = raw.Model
	out.Usage = raw.Usage.canonical()

	var texts strings.Builder
	var toolCalls []ToolCall
	for _, block := range raw.Content {
		switch block.Type {
		case "text":
			texts.WriteString(block.Text)
		case "tool_use":
			args := "{}"
			if len(block.Input) > 0 && json.Valid(block.Input) {
				args = string(block.Input)
			}
			toolCalls = append(toolCalls, ToolCall{
				ID:       block.ID,
				Type:     "function",
				Function: FunctionCall{Name: block.Name, Arguments: args},
			})
		}
	}
	msg := Message{Role: "assistant", Content: texts.String(), ToolCalls: toolCalls}
	if len(toolCalls) > 0 && texts.Len() == 0 {
		msg.Content = ""
	}
	out.Choices = []Choice{{
		Index:        0,
		Message:      msg,
		FinishReason: anthropicFinishReason(raw.StopReason),
	}}
	return out, nil
}

// NewStreamParser 返回 Anthropic SSE 解析器。
func (a *AnthropicAdapter) NewStreamParser() StreamParser {
	return newAnthropicStreamParser(nil)
}

// anthropicStreamParser 解析 message_start / content_block_delta / message_delta 三类事件。
type anthropicStreamParser struct {
	next EventHandler

	mu    sync.Mutex
	text  strings.Builder
	usage Usage
	done  bool
}

// newAnthropicStreamParser 创建解析器。
func newAnthropicStreamParser(next EventHandler) *anthropicStreamParser {
	return &anthropicStreamParser{next: next}
}

// anthropicStreamEnvelope 单个事件的数据体。
type anthropicStreamEnvelope struct {
	Type    string `json:"type"`
	Index   int    `json:"index"`
	Message *struct {
		ID    string          `json:"id"`
		Model string          `json:"model"`
		Usage *anthropicUsage `json:"usage"`
	} `json:"message"`
	ContentBlock *struct {
		Type string `json:"type"`
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"content_block"`
	Delta *struct {
		Type        string `json:"type"`
		Text        string `json:"text"`
		PartialJSON string `json:"partial_json"`
		StopReason  string `json:"stop_reason"`
	} `json:"delta"`
	Usage *anthropicUsage `json:"usage"`
	Error *struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	} `json:"error"`
}

// OnEvent 处理单个事件：event 名优先，缺省时用 data.type 兜底。
func (p *anthropicStreamParser) OnEvent(event string, data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return nil
	}
	if bytes.Equal(trimmed, []byte("[DONE]")) {
		p.Done()
		return nil
	}
	var env anthropicStreamEnvelope
	if err := json.Unmarshal(trimmed, &env); err != nil {
		p.OnError(fmt.Errorf("upstream: decode anthropic event: %w", err))
		return nil
	}
	name := strings.TrimSpace(event)
	if name == "" {
		name = env.Type
	}
	if env.Error != nil {
		p.OnError(model.Upstream(500, model.ErrUpstreamError, truncateMessage(env.Error.Message)))
		return nil
	}

	p.mu.Lock()
	switch name {
	case "message_start":
		if env.Message != nil && env.Message.Usage != nil {
			p.usage = env.Message.Usage.canonical()
		}
	case "content_block_delta":
		if env.Delta != nil {
			switch env.Delta.Type {
			case "text_delta":
				p.text.WriteString(env.Delta.Text)
			case "thinking_delta":
				// 思维链不计入正文，也不计入文本估算。
			}
		}
	case "message_delta":
		if env.Usage != nil {
			// message_delta 的 usage 只带 output_tokens（及缓存计数），input 来自 message_start。
			out := p.usage
			out.CompletionTokens = env.Usage.OutputTokens
			if env.Usage.CacheReadInputTokens > 0 {
				out.CacheReadTokens = env.Usage.CacheReadInputTokens
			}
			if env.Usage.CacheCreationInputTokens > 0 {
				out.CacheWriteTokens = env.Usage.CacheCreationInputTokens
			}
			out.TotalTokens = out.PromptTokens + out.CompletionTokens
			p.usage = out
		}
	case "message_stop":
		p.mu.Unlock()
		p.Done()
		return p.forward(event, data)
	}
	p.mu.Unlock()
	return p.forward(event, data)
}

// forward 原样向下游转发事件。
func (p *anthropicStreamParser) forward(event string, data []byte) error {
	if p.next == nil {
		return nil
	}
	return p.next.OnEvent(event, data)
}

// OnError 转发错误。
func (p *anthropicStreamParser) OnError(err error) {
	if err != nil && p.next != nil {
		p.next.OnError(err)
	}
}

// Done 标记结束，重复调用只下发一次。
func (p *anthropicStreamParser) Done() {
	p.mu.Lock()
	already := p.done
	p.done = true
	p.mu.Unlock()
	if !already && p.next != nil {
		p.next.Done()
	}
}

// Usage 返回累积 usage（input 来自 message_start，output 来自 message_delta）。
func (p *anthropicStreamParser) Usage() Usage {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.usage
}

// Text 返回累积正文。
func (p *anthropicStreamParser) Text() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.text.String()
}

// ListModels GET /v1/models（Anthropic 2025 起提供该端点）。
func (a *AnthropicAdapter) ListModels(ctx context.Context, baseURL, apiKey string) ([]ModelInfoItem, error) {
	url := joinBasePath(baseURL, "/v1/models")
	status, body, err := doRequest(ctx, http.MethodGet, url, map[string]string{
		"x-api-key":         apiKey,
		"anthropic-version": anthropicVersion,
		"Accept":            "application/json",
	})
	if err != nil {
		return nil, err
	}
	if status >= 400 {
		return nil, a.MapError(status, body)
	}
	var raw struct {
		Data []struct {
			ID          string `json:"id"`
			DisplayName string `json:"display_name"`
			CreatedAt   string `json:"created_at"`
			Type        string `json:"type"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, fmt.Errorf("upstream: decode anthropic models: %w", err)
	}
	out := make([]ModelInfoItem, 0, len(raw.Data))
	for _, m := range raw.Data {
		out = append(out, ModelInfoItem{ID: m.ID, Object: "model", OwnedBy: "anthropic"})
	}
	return out, nil
}

// MapError 映射 Anthropic 错误体。
func (a *AnthropicAdapter) MapError(status int, body []byte) *model.GatewayError {
	msg := extractErrorMessage(body)
	var ge *model.GatewayError
	switch {
	case status == 400 || status == 422:
		ge = model.Upstream(status, model.ErrInvalidRequest, msg)
	case status == 401:
		ge = model.Upstream(status, model.ErrUpstreamAuth, msg)
	case status == 403:
		ge = model.Upstream(status, model.ErrForbidden, msg)
	case status == 404:
		ge = model.Upstream(status, model.ErrNotFound, msg)
	case status == 413:
		ge = model.Upstream(status, model.ErrInvalidRequest, msg)
	case status == 429:
		ge = model.Upstream(status, model.ErrUpstreamRateLimit, msg)
	case status == 529:
		// Anthropic 特有：当前负载过高，可重试。
		ge = model.Upstream(status, model.ErrUpstreamError, msg)
		ge.Retryable = true
	default:
		ge = model.Upstream(status, model.ErrUpstreamError, msg)
	}
	ge.UpstreamRaw = body
	return ge
}

// Test GET /v1/models，要求 200。
func (a *AnthropicAdapter) Test(ctx context.Context, baseURL, apiKey string) error {
	url := joinBasePath(baseURL, "/v1/models")
	status, body, err := doRequest(ctx, http.MethodGet, url, map[string]string{
		"x-api-key":         apiKey,
		"anthropic-version": anthropicVersion,
		"Accept":            "application/json",
	})
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return a.MapError(status, body)
	}
	return nil
}
