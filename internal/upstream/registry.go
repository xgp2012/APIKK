// 适配器注册表：把 channels.type 映射到具体实现。
package upstream

import "strings"

// Registry 返回全部预注册适配器（每次返回新 map，调用方随便改）。
func Registry() map[string]Adapter {
	return map[string]Adapter{
		"openai":            NewOpenAIAdapter(),
		"anthropic":         NewAnthropicAdapter(),
		"gemini":            NewGeminiAdapter(),
		"azure":             NewAzureAdapter(),
		"openai_compatible": NewOpenAICompatibleAdapter(),
		"custom":            NewCustomAdapter(),
	}
}

// adapterAliases 常见别名（大小写与连字符差异已由 Get 归一为下划线形式）。
var adapterAliases = map[string]string{
	"openai_compatible": "openai_compatible",
	"openaicompatible":  "openai_compatible",
	"openai_compat":     "openai_compatible",
	"compatible":        "openai_compatible",
	"oneapi":            "openai_compatible",
	"newapi":            "openai_compatible",
	"vllm":              "openai_compatible",
	"azure_openai":      "azure",
	"azureopenai":       "azure",
	"claude":            "anthropic",
	"google":            "gemini",
	"googleai":          "gemini",
	"google_ai":         "gemini",
	"palm":              "gemini",
	"gpt":               "openai",
	"generic":           "custom",
}

// Get 按 kind 取适配器；未知类型返回 (nil,false)。
func Get(kind string) (Adapter, bool) {
	k := strings.ToLower(strings.TrimSpace(kind))
	k = strings.ReplaceAll(k, "-", "_")
	if k == "" {
		k = "openai"
	}
	if alias, ok := adapterAliases[k]; ok {
		k = alias
	}
	a, ok := Registry()[k]
	return a, ok
}
