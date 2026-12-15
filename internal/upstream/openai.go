// OpenAI 官方接口适配器（chat/completions、embeddings、images、audio）。
package upstream

import (
	"context"
	"fmt"
	"net/http"

	"github.com/gatehub/gatehub/internal/model"
)

// OpenAIAdapter OpenAI 官方 API 适配器。
type OpenAIAdapter struct{}

// NewOpenAIAdapter 创建 OpenAI 适配器。
func NewOpenAIAdapter() *OpenAIAdapter { return &OpenAIAdapter{} }

// Name 适配器名（对应 channels.type）。
func (a *OpenAIAdapter) Name() string { return "openai" }

// BuildRequest 组装 {baseURL}/v1/... 请求，鉴权用 Authorization: Bearer <key>。
func (a *OpenAIAdapter) BuildRequest(ctx context.Context, baseURL, apiKey string, req *CanonicalRequest) (*http.Request, error) {
	if req == nil {
		return nil, model.BadRequest("upstream: nil canonical request")
	}
	url := joinBasePath(baseURL, openAIEndpointPath(req.Endpoint))
	headers := map[string]string{
		"Content-Type": "application/json",
		"Accept":       "application/json",
	}
	if req.Stream {
		headers["Accept"] = "text/event-stream"
	}
	if apiKey != "" {
		headers["Authorization"] = "Bearer " + apiKey
	}
	hreq, err := newJSONRequest(ctx, http.MethodPost, url, buildOpenAIBody(req, false), headers)
	if err != nil {
		return nil, fmt.Errorf("openai: %w", err)
	}
	return hreq, nil
}

// ParseResponse 解析非流式响应（choices + usage）。
func (a *OpenAIAdapter) ParseResponse(_ context.Context, resp *http.Response) (*CanonicalResponse, error) {
	return parseOpenAIResponse(resp)
}

// NewStreamParser 返回 chat.completion.chunk 流式解析器。
func (a *OpenAIAdapter) NewStreamParser() StreamParser {
	return newOpenAIStreamParser(nil)
}

// ListModels GET /v1/models。
func (a *OpenAIAdapter) ListModels(ctx context.Context, baseURL, apiKey string) ([]ModelInfoItem, error) {
	url := joinBasePath(baseURL, "/v1/models")
	status, body, err := doRequest(ctx, http.MethodGet, url, map[string]string{
		"Authorization": "Bearer " + apiKey,
		"Accept":        "application/json",
	})
	if err != nil {
		return nil, err
	}
	if status >= 400 {
		return nil, mapOpenAIError(status, body)
	}
	items, err := parseOpenAIModels(body)
	if err != nil {
		return nil, err
	}
	return items, nil
}

// MapError 解析 OpenAI 错误体并映射 4xx/429/5xx。
func (a *OpenAIAdapter) MapError(status int, body []byte) *model.GatewayError {
	return mapOpenAIError(status, body)
}

// Test GET /v1/models，要求 200。
func (a *OpenAIAdapter) Test(ctx context.Context, baseURL, apiKey string) error {
	url := joinBasePath(baseURL, "/v1/models")
	status, body, err := doRequest(ctx, http.MethodGet, url, map[string]string{
		"Authorization": "Bearer " + apiKey,
		"Accept":        "application/json",
	})
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return mapOpenAIError(status, body)
	}
	return nil
}
