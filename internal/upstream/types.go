// Package upstream 定义上游适配器契约与内部统一请求/响应模型（Canonical，语义以 OpenAI 为准）。
// 新增厂商只需实现 Adapter，不改路由、计费与鉴权。
package upstream

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/gatehub/gatehub/internal/model"
)

// CanonicalRequest 内部统一请求。
type CanonicalRequest struct {
	Model          string          `json:"model"`
	Messages       []Message       `json:"messages"`
	MaxTokens      int             `json:"max_tokens,omitempty"`
	Temperature    *float64        `json:"temperature,omitempty"`
	TopP           *float64        `json:"top_p,omitempty"`
	Stop           []string        `json:"stop,omitempty"`
	Stream         bool            `json:"stream"`
	StreamOptions  *StreamOptions  `json:"stream_options,omitempty"`
	Tools          []Tool          `json:"tools,omitempty"`
	ToolChoice     any             `json:"tool_choice,omitempty"`
	ResponseFormat *ResponseFormat `json:"response_format,omitempty"`
	Seed           *int            `json:"seed,omitempty"`
	User           string          `json:"user,omitempty"`
	// Raw 保存原始请求体，供适配器透传未知字段（custom 渠道）。
	Raw map[string]any `json:"-"`
	// Endpoint 标识请求类型：chat/completions/embeddings/images/audio。
	Endpoint string `json:"-"`
}

// Message 统一消息。
type Message struct {
	Role       string     `json:"role"`
	Content    any        `json:"content"` // string 或 []ContentPart
	Name       string     `json:"name,omitempty"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
}

// ContentPart 多模态内容片段。
type ContentPart struct {
	Type     string    `json:"type"` // text | image_url
	Text     string    `json:"text,omitempty"`
	ImageURL *ImageURL `json:"image_url,omitempty"`
}

// ImageURL 图片引用。
type ImageURL struct {
	URL    string `json:"url"`
	Detail string `json:"detail,omitempty"`
}

// Tool 工具定义。
type Tool struct {
	Type     string       `json:"type"`
	Function ToolFunction `json:"function"`
}

// ToolFunction 函数定义。
type ToolFunction struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
}

// ToolCall 模型发起的工具调用。
type ToolCall struct {
	ID       string       `json:"id"`
	Type     string       `json:"type"`
	Function FunctionCall `json:"function"`
}

// FunctionCall 函数调用内容。
type FunctionCall struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// StreamOptions 流式选项。
type StreamOptions struct {
	IncludeUsage bool `json:"include_usage"`
}

// ResponseFormat 输出格式。
type ResponseFormat struct {
	Type       string          `json:"type"`
	JSONSchema json.RawMessage `json:"json_schema,omitempty"`
}

// Usage token 用量（统一命名与 OpenAI 一致）。
type Usage struct {
	PromptTokens     int  `json:"prompt_tokens"`
	CompletionTokens int  `json:"completion_tokens"`
	TotalTokens      int  `json:"total_tokens"`
	CacheReadTokens  int  `json:"cache_read_tokens,omitempty"`
	CacheWriteTokens int  `json:"cache_write_tokens,omitempty"`
	ReasoningTokens  int  `json:"reasoning_tokens,omitempty"`
	Estimated        bool `json:"-"`
}

// Choice 非流式响应选项。
type Choice struct {
	Index        int     `json:"index"`
	Message      Message `json:"message"`
	FinishReason string  `json:"finish_reason"`
}

// CanonicalResponse 内部统一响应。
type CanonicalResponse struct {
	ID      string   `json:"id"`
	Object  string   `json:"object"`
	Created int64    `json:"created"`
	Model   string   `json:"model"`
	Choices []Choice `json:"choices"`
	Usage   Usage    `json:"usage"`
	// RawBody 原始响应体（图片/音频等非文本响应直通时使用）。
	RawBody []byte `json:"-"`
	// ContentType 原始内容类型。
	ContentType string `json:"-"`
}

// ModelInfoItem 上游模型清单条目。
type ModelInfoItem struct {
	ID      string `json:"id"`
	Object  string `json:"object"`
	Created int64  `json:"created"`
	OwnedBy string `json:"owned_by"`
}

// EventHandler SSE 事件回调。
type EventHandler interface {
	// OnEvent 收到一个完整 SSE event。data 为去掉 "data: " 前缀的内容。
	OnEvent(event string, data []byte) error
	// OnError 解析或转发过程中的错误。
	OnError(err error)
	// Done 收到 [DONE] 或流结束。
	Done()
}

// Adapter 上游适配器。
type Adapter interface {
	// Name 适配器名（对应 channels.type）。
	Name() string
	// BuildRequest 组装上游 HTTP 请求。
	BuildRequest(ctx context.Context, baseURL, apiKey string, req *CanonicalRequest) (*http.Request, error)
	// ParseResponse 解析非流式响应。
	ParseResponse(ctx context.Context, resp *http.Response) (*CanonicalResponse, error)
	// NewStreamParser 返回流式解析回调。
	NewStreamParser() StreamParser
	// ListModels 拉取上游模型清单。
	ListModels(ctx context.Context, baseURL, apiKey string) ([]ModelInfoItem, error)
	// MapError 将上游错误映射为网关错误。
	MapError(status int, body []byte) *model.GatewayError
	// Test 连通性探测。
	Test(ctx context.Context, baseURL, apiKey string) error
}

// StreamParser 流式解析器，逐事件回调并累积 usage。
type StreamParser interface {
	EventHandler
	// Usage 返回解析到的 usage（可能来自最后一个 chunk 或 message_delta）。
	Usage() Usage
	// Text 返回累积的文本（用于估算兜底）。
	Text() string
}

// ForwardResult 一次上游转发的统计结果。
type ForwardResult struct {
	ChannelID  uint64
	Usage      Usage
	TTFT       time.Duration
	Upstream   time.Duration
	Total      time.Duration
	Stream     bool
	StatusCode int
}
