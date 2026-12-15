// Google Gemini（Generative Language API）适配器。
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

// GeminiAdapter Gemini 原生 API 适配器。
type GeminiAdapter struct{}

// NewGeminiAdapter 创建 Gemini 适配器。
func NewGeminiAdapter() *GeminiAdapter { return &GeminiAdapter{} }

// Name 适配器名。
func (a *GeminiAdapter) Name() string { return "gemini" }

// geminiModel 去掉 models/ 前缀，Gemini 路径里 model 已是裸名。
func geminiModel(model string) string {
	model = strings.TrimSpace(model)
	return strings.TrimPrefix(model, "models/")
}

// geminiPath 返回 generateContent / streamGenerateContent 路径。
func geminiPath(model string, stream bool) string {
	m := geminiModel(model)
	if stream {
		return "/v1beta/models/" + m + ":streamGenerateContent?alt=sse"
	}
	return "/v1beta/models/" + m + ":generateContent"
}

// BuildRequest 组装 /v1beta/models/{model}:generateContent，鉴权用 x-goog-api-key。
func (a *GeminiAdapter) BuildRequest(ctx context.Context, baseURL, apiKey string, req *CanonicalRequest) (*http.Request, error) {
	if req == nil {
		return nil, model.BadRequest("upstream: nil canonical request")
	}
	if geminiModel(req.Model) == "" {
		return nil, model.BadRequest("gemini: model is required")
	}
	url := joinBasePath(baseURL, geminiPath(req.Model, req.Stream))
	headers := map[string]string{
		"Content-Type": "application/json",
		"Accept":       "application/json",
	}
	if req.Stream {
		headers["Accept"] = "text/event-stream"
	}
	if apiKey != "" {
		headers["x-goog-api-key"] = apiKey
	}
	hreq, err := newJSONRequest(ctx, http.MethodPost, url, buildGeminiBody(req), headers)
	if err != nil {
		return nil, fmt.Errorf("gemini: %w", err)
	}
	return hreq, nil
}

// geminiPart 内容片段。
type geminiPart struct {
	Text             string            `json:"text,omitempty"`
	FunctionCall     *geminiFuncCall   `json:"functionCall,omitempty"`
	FunctionResponse *geminiFuncResp   `json:"functionResponse,omitempty"`
	InlineData       *geminiInlineData `json:"inlineData,omitempty"`
	Thought          bool              `json:"thought,omitempty"`
}

// geminiInlineData 内联图片。
type geminiInlineData struct {
	MimeType string `json:"mimeType"`
	Data     string `json:"data"`
}

// geminiFuncCall 模型发起的工具调用。
type geminiFuncCall struct {
	Name string          `json:"name"`
	Args json.RawMessage `json:"args,omitempty"`
}

// geminiFuncResp 工具返回值。
type geminiFuncResp struct {
	Name     string          `json:"name"`
	Response json.RawMessage `json:"response,omitempty"`
}

// buildGeminiBody canonical -> Gemini 请求体。
func buildGeminiBody(req *CanonicalRequest) map[string]any {
	body := make(map[string]any, 8)

	var systemParts []string
	contents := make([]map[string]any, 0, len(req.Messages))
	for _, m := range req.Messages {
		switch strings.ToLower(m.Role) {
		case "system", "developer":
			if text := contentToText(m.Content); text != "" {
				systemParts = append(systemParts, text)
			}
		case "assistant":
			contents = appendGeminiContent(contents, "model", geminiPartsForAssistant(m))
		case "tool":
			name := m.Name
			if name == "" {
				name = m.ToolCallID
			}
			respBody, _ := json.Marshal(map[string]any{"content": contentToText(m.Content)})
			contents = appendGeminiContent(contents, "user", []geminiPart{{
				FunctionResponse: &geminiFuncResp{Name: name, Response: respBody},
			}})
		default:
			contents = appendGeminiContent(contents, "user", geminiPartsForUser(m.Content))
		}
	}
	if len(systemParts) > 0 {
		body["systemInstruction"] = map[string]any{
			"parts": []geminiPart{{Text: strings.Join(systemParts, "\n\n")}},
		}
	}
	body["contents"] = contents

	gen := map[string]any{}
	if req.MaxTokens > 0 {
		gen["maxOutputTokens"] = req.MaxTokens
	}
	if req.Temperature != nil {
		gen["temperature"] = *req.Temperature
	}
	if req.TopP != nil {
		gen["topP"] = *req.TopP
	}
	if len(req.Stop) > 0 {
		gen["stopSequences"] = req.Stop
	}
	if rf := geminiResponseMimeType(req.ResponseFormat); rf != "" {
		gen["responseMimeType"] = rf
	}
	if len(gen) > 0 {
		body["generationConfig"] = gen
	}

	if decls := geminiFunctionDeclarations(req.Tools); len(decls) > 0 {
		body["tools"] = []map[string]any{{"functionDeclarations": decls}}
		if cfg := geminiToolConfig(req.ToolChoice); cfg != nil {
			body["toolConfig"] = cfg
		}
	}
	return body
}

// appendGeminiContent 追加 content；相邻同角色合并 parts（Gemini 要求 user/model 交替）。
func appendGeminiContent(contents []map[string]any, role string, parts []geminiPart) []map[string]any {
	if len(parts) == 0 {
		parts = []geminiPart{{Text: ""}}
	}
	if n := len(contents); n > 0 {
		last := contents[n-1]
		if last["role"] == role {
			if prev, ok := last["parts"].([]geminiPart); ok {
				last["parts"] = append(prev, parts...)
				return contents
			}
		}
	}
	return append(contents, map[string]any{"role": role, "parts": parts})
}

// geminiPartsForUser 用户消息 -> parts（文本 + 图片内联）。
func geminiPartsForUser(content any) []geminiPart {
	if s, ok := content.(string); ok {
		return []geminiPart{{Text: s}}
	}
	parts, ok := normalizeContentParts(content)
	if !ok {
		if text := contentToText(content); text != "" {
			return []geminiPart{{Text: text}}
		}
		return nil
	}
	out := make([]geminiPart, 0, len(parts))
	for _, p := range parts {
		switch p.Type {
		case "text":
			out = append(out, geminiPart{Text: p.Text})
		case "image_url":
			// Gemini 只接受 base64 的 inlineData；http(s) 图片无法直接使用，跳过。
			if p.ImageURL != nil && strings.HasPrefix(p.ImageURL.URL, "data:") {
				if inline, ok := geminiInlineImage(p.ImageURL.URL); ok {
					out = append(out, geminiPart{InlineData: inline})
				}
			}
		}
	}
	return out
}

// geminiInlineImage data: URL -> inlineData。
func geminiInlineImage(rawURL string) (*geminiInlineData, bool) {
	rest, ok := strings.CutPrefix(rawURL, "data:")
	if !ok {
		return nil, false
	}
	meta, data, found := strings.Cut(rest, ",")
	if !found || data == "" {
		return nil, false
	}
	mimeType := strings.TrimSuffix(meta, ";base64")
	if mimeType == "" {
		mimeType = "image/png"
	}
	return &geminiInlineData{MimeType: mimeType, Data: data}, true
}

// geminiPartsForAssistant assistant 消息 -> parts（正文 + functionCall）。
func geminiPartsForAssistant(m Message) []geminiPart {
	out := make([]geminiPart, 0, 1+len(m.ToolCalls))
	if text := contentToText(m.Content); text != "" {
		out = append(out, geminiPart{Text: text})
	}
	for _, tc := range m.ToolCalls {
		args := json.RawMessage(tc.Function.Arguments)
		if len(args) == 0 || !json.Valid(args) {
			args = json.RawMessage("{}")
		}
		out = append(out, geminiPart{FunctionCall: &geminiFuncCall{Name: tc.Function.Name, Args: args}})
	}
	return out
}

// geminiFunctionDeclarations tools -> functionDeclarations。
func geminiFunctionDeclarations(tools []Tool) []map[string]any {
	if len(tools) == 0 {
		return nil
	}
	out := make([]map[string]any, 0, len(tools))
	for _, t := range tools {
		decl := map[string]any{"name": t.Function.Name}
		if t.Function.Description != "" {
			decl["description"] = t.Function.Description
		}
		if len(t.Function.Parameters) > 0 && json.Valid(t.Function.Parameters) {
			decl["parameters"] = t.Function.Parameters
		}
		out = append(out, decl)
	}
	return out
}

// geminiToolConfig canonical tool_choice -> toolConfig。
func geminiToolConfig(choice any) map[string]any {
	mode := ""
	name := ""
	switch v := choice.(type) {
	case nil:
		return nil
	case string:
		switch v {
		case "auto":
			mode = "AUTO"
		case "required", "any":
			mode = "ANY"
		case "none":
			mode = "NONE"
		default:
			mode = "ANY"
			name = v
		}
	default:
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
			mode = "AUTO"
		case "required", "any":
			mode = "ANY"
		case "none":
			mode = "NONE"
		default:
			mode = "ANY"
			name = obj.Function.Name
			if name == "" {
				name = obj.Name
			}
		}
	}
	cfg := map[string]any{"functionCallingConfig": map[string]any{"mode": mode}}
	if name != "" {
		cfg["functionCallingConfig"].(map[string]any)["allowedFunctionNames"] = []string{name}
	}
	return cfg
}

// geminiResponseMimeType response_format -> responseMimeType。
func geminiResponseMimeType(rf *ResponseFormat) string {
	if rf == nil {
		return ""
	}
	switch rf.Type {
	case "json_object", "json_schema":
		return "application/json"
	}
	return ""
}

// geminiUsage usageMetadata。
type geminiUsage struct {
	PromptTokenCount        int `json:"promptTokenCount"`
	CandidatesTokenCount    int `json:"candidatesTokenCount"`
	TotalTokenCount         int `json:"totalTokenCount"`
	CachedContentTokenCount int `json:"cachedContentTokenCount"`
	ThoughtsTokenCount      int `json:"thoughtsTokenCount"`
}

// canonical 转换为内部统一 Usage。
func (u *geminiUsage) canonical() Usage {
	if u == nil {
		return Usage{}
	}
	out := Usage{
		PromptTokens:     u.PromptTokenCount,
		CompletionTokens: u.CandidatesTokenCount,
		TotalTokens:      u.TotalTokenCount,
		CacheReadTokens:  u.CachedContentTokenCount,
		ReasoningTokens:  u.ThoughtsTokenCount,
	}
	if out.TotalTokens == 0 {
		out.TotalTokens = out.PromptTokens + out.CompletionTokens + out.ReasoningTokens
	}
	return out
}

// geminiCandidate 候选结果。
type geminiCandidate struct {
	Index   int `json:"index"`
	Content struct {
		Role  string       `json:"role"`
		Parts []geminiPart `json:"parts"`
	} `json:"content"`
	FinishReason string `json:"finishReason"`
}

// geminiResp 非流式/流式共用响应体。
type geminiResp struct {
	Candidates    []geminiCandidate `json:"candidates"`
	UsageMetadata *geminiUsage      `json:"usageMetadata"`
	Error         *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		Status  string `json:"status"`
	} `json:"error"`
}

// geminiFinishReason Gemini finishReason -> OpenAI finish_reason。
func geminiFinishReason(reason string) string {
	switch reason {
	case "STOP":
		return "stop"
	case "MAX_TOKENS":
		return "length"
	case "SAFETY", "RECITATION", "BLOCKLIST", "PROHIBITED_CONTENT", "SPII":
		return "content_filter"
	case "":
		return "stop"
	default:
		return strings.ToLower(reason)
	}
}

// ParseResponse 解析非流式响应：candidates[0] + usageMetadata。
func (a *GeminiAdapter) ParseResponse(_ context.Context, resp *http.Response) (*CanonicalResponse, error) {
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
		Object:      "chat.completion",
		RawBody:     body,
		ContentType: resp.Header.Get("Content-Type"),
	}
	var raw geminiResp
	if err := json.Unmarshal(body, &raw); err != nil {
		return out, nil
	}
	if raw.Error != nil {
		return nil, a.MapError(raw.Error.Code, body)
	}
	out.Usage = raw.UsageMetadata.canonical()
	for _, cand := range raw.Candidates {
		var texts strings.Builder
		var toolCalls []ToolCall
		for _, p := range cand.Content.Parts {
			if p.Text != "" && !p.Thought {
				texts.WriteString(p.Text)
			}
			if p.FunctionCall != nil {
				args := "{}"
				if len(p.FunctionCall.Args) > 0 && json.Valid(p.FunctionCall.Args) {
					args = string(p.FunctionCall.Args)
				}
				toolCalls = append(toolCalls, ToolCall{
					ID:       fmt.Sprintf("call_%d_%s", cand.Index, p.FunctionCall.Name),
					Type:     "function",
					Function: FunctionCall{Name: p.FunctionCall.Name, Arguments: args},
				})
			}
		}
		out.Choices = append(out.Choices, Choice{
			Index: cand.Index,
			Message: Message{
				Role:      "assistant",
				Content:   texts.String(),
				ToolCalls: toolCalls,
			},
			FinishReason: geminiFinishReason(cand.FinishReason),
		})
	}
	return out, nil
}

// NewStreamParser 返回 Gemini alt=sse 解析器。
func (a *GeminiAdapter) NewStreamParser() StreamParser {
	return newGeminiStreamParser(nil)
}

// geminiStreamParser 逐 data 累积 text 与 usageMetadata。
type geminiStreamParser struct {
	next EventHandler

	mu    sync.Mutex
	text  strings.Builder
	usage Usage
	done  bool
}

// newGeminiStreamParser 创建解析器。
func newGeminiStreamParser(next EventHandler) *geminiStreamParser {
	return &geminiStreamParser{next: next}
}

// OnEvent 处理单个 chunk。
func (p *geminiStreamParser) OnEvent(event string, data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return nil
	}
	if bytes.Equal(trimmed, []byte("[DONE]")) {
		p.Done()
		return nil
	}
	var chunk geminiResp
	if err := json.Unmarshal(trimmed, &chunk); err != nil {
		p.OnError(fmt.Errorf("upstream: decode gemini event: %w", err))
		return nil
	}
	if chunk.Error != nil {
		p.OnError(model.Upstream(500, model.ErrUpstreamError, truncateMessage(chunk.Error.Message)))
		return nil
	}
	p.mu.Lock()
	for _, cand := range chunk.Candidates {
		for _, part := range cand.Content.Parts {
			if part.Text != "" && !part.Thought {
				p.text.WriteString(part.Text)
			}
		}
	}
	if chunk.UsageMetadata != nil {
		// usageMetadata 在流中可能多次出现，取最新（末次为累计值）。
		p.usage = chunk.UsageMetadata.canonical()
	}
	p.mu.Unlock()

	if p.next != nil {
		return p.next.OnEvent(event, data)
	}
	return nil
}

// OnError 转发错误。
func (p *geminiStreamParser) OnError(err error) {
	if err != nil && p.next != nil {
		p.next.OnError(err)
	}
}

// Done 标记结束。
func (p *geminiStreamParser) Done() {
	p.mu.Lock()
	already := p.done
	p.done = true
	p.mu.Unlock()
	if !already && p.next != nil {
		p.next.Done()
	}
}

// Usage 返回累积 usage。
func (p *geminiStreamParser) Usage() Usage {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.usage
}

// Text 返回累积文本。
func (p *geminiStreamParser) Text() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.text.String()
}

// ListModels GET /v1beta/models。
func (a *GeminiAdapter) ListModels(ctx context.Context, baseURL, apiKey string) ([]ModelInfoItem, error) {
	url := joinBasePath(baseURL, "/v1beta/models")
	status, body, err := doRequest(ctx, http.MethodGet, url, map[string]string{
		"x-goog-api-key": apiKey,
		"Accept":         "application/json",
	})
	if err != nil {
		return nil, err
	}
	if status >= 400 {
		return nil, a.MapError(status, body)
	}
	var raw struct {
		Models []struct {
			Name        string `json:"name"`
			DisplayName string `json:"displayName"`
		} `json:"models"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, fmt.Errorf("upstream: decode gemini models: %w", err)
	}
	out := make([]ModelInfoItem, 0, len(raw.Models))
	for _, m := range raw.Models {
		out = append(out, ModelInfoItem{
			ID:      geminiModel(m.Name),
			Object:  "model",
			OwnedBy: "google",
		})
	}
	return out, nil
}

// MapError 映射 Gemini 错误体（{"error":{"code":400,"message":..,"status":..}}）。
func (a *GeminiAdapter) MapError(status int, body []byte) *model.GatewayError {
	msg := extractErrorMessage(body)
	var env struct {
		Error struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
			Status  string `json:"status"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &env); err == nil {
		if env.Error.Code > 0 && (status == 0 || status == http.StatusOK) {
			status = env.Error.Code
		}
		if env.Error.Message != "" {
			msg = truncateMessage(env.Error.Message)
		}
	}
	if status == 0 {
		status = http.StatusBadGateway
	}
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

// Test GET /v1beta/models，要求 200。
func (a *GeminiAdapter) Test(ctx context.Context, baseURL, apiKey string) error {
	url := joinBasePath(baseURL, "/v1beta/models")
	status, body, err := doRequest(ctx, http.MethodGet, url, map[string]string{
		"x-goog-api-key": apiKey,
		"Accept":         "application/json",
	})
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return a.MapError(status, body)
	}
	return nil
}
