// Azure OpenAI 适配器：路径带 deployment，鉴权用 api-key 头，响应复用 OpenAI 解析。
package upstream

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/gatehub/gatehub/internal/model"
)

const (
	// azureDefaultAPIVersion chat/completions 与 embeddings 使用的稳定版 api-version。
	azureDefaultAPIVersion = "2024-10-21"
	// azureDeploymentsSegment Azure 资源路径中的固定段。
	azureDeploymentsSegment = "/deployments/"
)

// azureAPIVersionByEndpoint 各端点对 api-version 的要求不同：图片与语音仍在 preview 通道。
var azureAPIVersionByEndpoint = map[string]string{
	"images": "2024-05-01-preview",
	"audio":  "2025-03-01-preview",
}

// AzureAdapter Azure OpenAI 适配器。
type AzureAdapter struct{}

// NewAzureAdapter 创建 Azure 适配器。
func NewAzureAdapter() *AzureAdapter { return &AzureAdapter{} }

// Name 适配器名。
func (a *AzureAdapter) Name() string { return "azure" }

// azureEndpointPath Azure 端点路径（不带 /v1 前缀）。
func azureEndpointPath(ep string) string {
	ep = strings.ToLower(strings.TrimSpace(ep))
	switch {
	case strings.HasPrefix(ep, "embedding"):
		return "/embeddings"
	case strings.HasPrefix(ep, "image"):
		return "/images/generations"
	case strings.HasPrefix(ep, "audio/transcri"):
		return "/audio/transcriptions"
	case strings.HasPrefix(ep, "audio"):
		return "/audio/speech"
	default:
		return "/chat/completions"
	}
}

// azureAPIVersion 返回端点对应的 api-version。
func azureAPIVersion(ep string) string {
	if v, ok := azureAPIVersionByEndpoint[endpointKey(ep)]; ok {
		return v
	}
	return azureDefaultAPIVersion
}

// azureBase 归一化基础地址：未包含 /deployments/ 时按 model 补全。
func azureBase(baseURL, model string) string {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if strings.Contains(base, azureDeploymentsSegment) {
		return base
	}
	if model == "" {
		return base
	}
	if strings.HasSuffix(base, "/openai") {
		return base + "/deployments/" + model
	}
	return base + "/openai/deployments/" + model
}

// azureURL 组装带 api-version 的完整 URL。
func azureURL(baseURL, model, endpoint string) string {
	return joinBasePath(azureBase(baseURL, model), azureEndpointPath(endpoint)+"?api-version="+azureAPIVersion(endpoint))
}

// BuildRequest 组装 /chat/completions?api-version=...，Header 用 api-key。
func (a *AzureAdapter) BuildRequest(ctx context.Context, baseURL, apiKey string, req *CanonicalRequest) (*http.Request, error) {
	if req == nil {
		return nil, model.BadRequest("upstream: nil canonical request")
	}
	url := azureURL(baseURL, req.Model, req.Endpoint)
	headers := map[string]string{
		"Content-Type": "application/json",
		"Accept":       "application/json",
	}
	if req.Stream {
		headers["Accept"] = "text/event-stream"
	}
	if apiKey != "" {
		headers["api-key"] = apiKey
	}
	hreq, err := newJSONRequest(ctx, http.MethodPost, url, buildOpenAIBody(req, false), headers)
	if err != nil {
		return nil, fmt.Errorf("azure: %w", err)
	}
	return hreq, nil
}

// ParseResponse 复用 OpenAI 解析逻辑。
func (a *AzureAdapter) ParseResponse(_ context.Context, resp *http.Response) (*CanonicalResponse, error) {
	return parseOpenAIResponse(resp)
}

// NewStreamParser 复用 OpenAI chat.completion.chunk 解析器。
func (a *AzureAdapter) NewStreamParser() StreamParser {
	return newOpenAIStreamParser(nil)
}

// ListModels GET /openai/models?api-version=...（新版 Azure 提供；老资源返回 404）。
func (a *AzureAdapter) ListModels(ctx context.Context, baseURL, apiKey string) ([]ModelInfoItem, error) {
	base := azureBase(baseURL, "")
	if i := strings.Index(base, azureDeploymentsSegment); i > 0 {
		base = base[:i]
	}
	base = strings.TrimSuffix(base, "/openai")
	url := joinBasePath(base, "/openai/models?api-version="+azureDefaultAPIVersion)
	status, body, err := doRequest(ctx, http.MethodGet, url, map[string]string{
		"api-key": apiKey,
		"Accept":  "application/json",
	})
	if err != nil {
		return nil, err
	}
	if status >= 400 {
		return nil, a.MapError(status, body)
	}
	items, err := parseOpenAIModels(body)
	if err != nil {
		return nil, err
	}
	return items, nil
}

// MapError 复用 OpenAI 错误映射（Azure 错误体同构）。
func (a *AzureAdapter) MapError(status int, body []byte) *model.GatewayError {
	return mapOpenAIError(status, body)
}

// Test Azure 没有统一的模型列表：探测 /openai/models；老资源 404 视为“可达但无列表”。
func (a *AzureAdapter) Test(ctx context.Context, baseURL, apiKey string) error {
	base := azureBase(baseURL, "")
	if i := strings.Index(base, azureDeploymentsSegment); i > 0 {
		base = base[:i]
	}
	base = strings.TrimSuffix(base, "/openai")
	url := joinBasePath(base, "/openai/models?api-version="+azureDefaultAPIVersion)
	status, body, err := doRequest(ctx, http.MethodGet, url, map[string]string{
		"api-key": apiKey,
		"Accept":  "application/json",
	})
	if err != nil {
		return err
	}
	switch {
	case status == http.StatusOK:
		return nil
	case status == http.StatusNotFound || status == http.StatusMethodNotAllowed:
		// 资源不支持模型列表：只要能连通就认为探测成功，真实可用性由转发验证。
		return nil
	default:
		return a.MapError(status, body)
	}
}
