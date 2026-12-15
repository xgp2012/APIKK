// 自建/野生产商适配器：openai_compatible 与 custom。
// 二者共用 OpenAI 协议，差异在 baseURL 模板与未知字段透传策略。
package upstream

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/gatehub/gatehub/internal/model"
)

// contextKey 避免与其它包的 context key 冲突。
type contextKey string

const ctxKeyExtraHeaders contextKey = "gatehub.upstream.extra_headers"

// ContextWithExtraHeaders 把渠道级 extra_headers 放进 context（custom 渠道使用）。
// proxy 在转发前调用，缺省时适配器回落到自身默认头。
func ContextWithExtraHeaders(ctx context.Context, headers map[string]string) context.Context {
	if len(headers) == 0 {
		return ctx
	}
	return context.WithValue(ctx, ctxKeyExtraHeaders, headers)
}

// extraHeadersFromContext 读取 context 中的 extra_headers。
func extraHeadersFromContext(ctx context.Context) map[string]string {
	if ctx == nil {
		return nil
	}
	if v, ok := ctx.Value(ctxKeyExtraHeaders).(map[string]string); ok {
		return v
	}
	return nil
}

// compatBase 承载 OpenAI 兼容渠道的公共实现，两个公开适配器通过嵌入复用。
type compatBase struct {
	// passthroughRaw 为 true 时把 req.Raw 中的未知字段原样透传。
	// openai_compatible 与 custom 都开启透传，这是接入野生产商的关键。
	passthroughRaw bool
	// defaultExtraHeaders 渠道默认附加头（context 里没有时使用）。
	defaultExtraHeaders map[string]string
}

// assignHeaders 合并默认头、context 头与鉴权头（鉴权头仅在未被覆盖时写入）。
func (c *compatBase) assignHeaders(ctx context.Context, req *CanonicalRequest, apiKey string, target map[string]string) {
	for k, v := range c.defaultExtraHeaders {
		target[k] = v
	}
	for k, v := range extraHeadersFromContext(ctx) {
		target[k] = v
	}
	overrideAuth := false
	for _, h := range []string{"Authorization", "x-api-key", "api-key"} {
		if _, ok := target[h]; ok {
			overrideAuth = true // 渠道已显式指定鉴权头，尊重配置
			break
		}
	}
	if apiKey != "" && !overrideAuth {
		target["Authorization"] = "Bearer " + apiKey
	}
	if req != nil && req.Stream {
		target["Accept"] = "text/event-stream"
	}
}

// buildRequest 组装 OpenAI 兼容请求。
func (c *compatBase) buildRequest(ctx context.Context, baseURL, apiKey string, req *CanonicalRequest, resolve func(string) string) (*http.Request, error) {
	if req == nil {
		return nil, model.BadRequest("upstream: nil canonical request")
	}
	url := resolve(joinBasePath(baseURL, openAIEndpointPath(req.Endpoint)))
	headers := map[string]string{
		"Content-Type": "application/json",
		"Accept":       "application/json",
	}
	c.assignHeaders(ctx, req, apiKey, headers)
	hreq, err := newJSONRequest(ctx, http.MethodPost, url, buildOpenAIBody(req, c.passthroughRaw), headers)
	if err != nil {
		return nil, fmt.Errorf("custom: %w", err)
	}
	return hreq, nil
}

// ParseResponse 走 OpenAI 兼容解析。
func (c *compatBase) ParseResponse(_ context.Context, resp *http.Response) (*CanonicalResponse, error) {
	return parseOpenAIResponse(resp)
}

// NewStreamParser 走 OpenAI chat.completion.chunk 解析。
func (c *compatBase) NewStreamParser() StreamParser {
	return newOpenAIStreamParser(nil)
}

// ListModels GET {base}/v1/models；模板渠道（含 {model}）无法枚举，返回空列表。
func (c *compatBase) ListModels(ctx context.Context, baseURL, apiKey string) ([]ModelInfoItem, error) {
	if strings.Contains(baseURL, "{model}") {
		return []ModelInfoItem{}, nil
	}
	url := joinBasePath(baseURL, "/v1/models")
	headers := map[string]string{"Accept": "application/json"}
	c.assignHeaders(ctx, nil, apiKey, headers)
	status, body, err := doRequest(ctx, http.MethodGet, url, headers)
	if err != nil {
		return nil, err
	}
	if status >= 400 {
		return nil, mapOpenAIError(status, body)
	}
	return parseOpenAIModels(body)
}

// MapError 走 OpenAI 错误映射。
func (c *compatBase) MapError(status int, body []byte) *model.GatewayError {
	return mapOpenAIError(status, body)
}

// Test GET /v1/models，要求 200；模板渠道无从探测，直接放行。
func (c *compatBase) Test(ctx context.Context, baseURL, apiKey string) error {
	if strings.Contains(baseURL, "{model}") {
		return nil
	}
	url := joinBasePath(baseURL, "/v1/models")
	headers := map[string]string{"Accept": "application/json"}
	c.assignHeaders(ctx, nil, apiKey, headers)
	status, body, err := doRequest(ctx, http.MethodGet, url, headers)
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return mapOpenAIError(status, body)
	}
	return nil
}

// ---------------------------------------------------------------------------
// 公开适配器 1：openai_compatible（标准 OpenAI 兼容站点）
// ---------------------------------------------------------------------------

// OpenAICompatibleAdapter 兼容 vLLM / OneAPI / NewAPI / Ollama 代理等 OpenAI 协议站点。
type OpenAICompatibleAdapter struct {
	compatBase
}

// NewOpenAICompatibleAdapter 创建 openai_compatible 适配器。
func NewOpenAICompatibleAdapter() *OpenAICompatibleAdapter {
	return &OpenAICompatibleAdapter{compatBase: compatBase{passthroughRaw: true}}
}

// Name 适配器名。
func (a *OpenAICompatibleAdapter) Name() string { return "openai_compatible" }

// BuildRequest 组装 OpenAI 兼容请求，未知字段透传。
func (a *OpenAICompatibleAdapter) BuildRequest(ctx context.Context, baseURL, apiKey string, req *CanonicalRequest) (*http.Request, error) {
	return a.buildRequest(ctx, baseURL, apiKey, req, func(u string) string { return u })
}

// ---------------------------------------------------------------------------
// 公开适配器 2：custom（路径模板 + extra_headers）
// ---------------------------------------------------------------------------

// CustomAdapter 野生产商渠道：baseURL 可含 {model} 占位符，附加头可从 context 注入。
type CustomAdapter struct {
	compatBase
}

// NewCustomAdapter 创建 custom 适配器。
func NewCustomAdapter() *CustomAdapter {
	return &CustomAdapter{compatBase: compatBase{passthroughRaw: true}}
}

// Name 适配器名。
func (a *CustomAdapter) Name() string { return "custom" }

// BuildRequest 组装请求：先替换 {model} 占位符，再拼端点路径；extra_headers 由 context 注入。
func (a *CustomAdapter) BuildRequest(ctx context.Context, baseURL, apiKey string, req *CanonicalRequest) (*http.Request, error) {
	modelName := ""
	endpoint := ""
	if req != nil {
		modelName = req.Model
		endpoint = req.Endpoint
	}
	resolve := func(u string) string {
		u = strings.ReplaceAll(u, "{model}", modelName)
		// baseURL 已经写到具体端点时不再追加路径。
		for _, suffix := range []string{"/chat/completions", "/embeddings", "/images/generations", "/audio/"} {
			if strings.Contains(u, suffix) {
				return u
			}
		}
		return joinBasePath(u, openAIEndpointPath(endpoint))
	}
	return a.buildRequest(ctx, baseURL, apiKey, req, resolve)
}

// WithDefaultHeaders 设置渠道默认附加头（链式调用，便于构造时配置）。
func (a *CustomAdapter) WithDefaultHeaders(h map[string]string) *CustomAdapter {
	a.defaultExtraHeaders = h
	return a
}
