---
title: SDK 对接
description: OpenAI SDK、原生 HTTP、Anthropic 与 Gemini 协议的接入方式与推荐重试策略。
order: 2
---

## 一、OpenAI SDK（推荐）

任何兼容 OpenAI 的 SDK 都能直接使用，只需替换 `baseURL` 与 `apiKey`。

```python
from openai import OpenAI

client = OpenAI(api_key="sk-gh-...", base_url="https://api.example.com/v1")

resp = client.chat.completions.create(
    model="deepseek-chat",
    messages=[{"role": "user", "content": "帮我总结这段文字"}],
    timeout=60,
)
print(resp.choices[0].message.content)
```

Go 客户端：

```go
client := openai.NewClient(
    option.WithBaseURL("https://api.example.com/v1"),
    option.WithAPIKey(os.Getenv("GATEHUB_API_KEY")),
)
resp, err := client.CreateChatCompletion(ctx, openai.ChatCompletionRequest{
    Model:    "deepseek-chat",
    Messages: []openai.ChatCompletionMessage{{Role: "user", Content: "你好"}},
})
```

## 二、原生 HTTP

`/v1/chat/completions` 完全按 OpenAI 语义实现，包含 `messages`、`tools`、`response_format`、
`max_tokens`（或 `max_completion_tokens`）、`stream_options.include_usage` 等字段。

```bash
curl https://api.example.com/v1/embeddings \
  -H "Authorization: Bearer $GATEHUB_API_KEY" \
  -H "Content-Type: application/json" \
  -d '{"model":"text-embedding-3-small","input":["第一段","第二段"]}'
```

## 三、其它协议

| 协议 | 路径 | 说明 |
|---|---|---|
| Anthropic Messages | `/v1/messages` | 支持 `system`、`tools`、`stream`，`x-api-key` 与 Bearer 均可 |
| Gemini 原生 | `/v1beta/models/{model}:generateContent` | 支持 `contents`、`safetySettings` |
| OpenAI Responses | `/v1/responses` | 新版响应式接口，语义与官方一致 |
| 图像 / 音频 | `/v1/images/generations`、`/v1/audio/*` | 二进制响应直通，不进内存 |

## 四、重试与超时策略

- **超时**：非流式建议 60s；流式建议读超时 ≥ 600s（网关侧读超时也是 600s）。
- **重试**：只重试 429、500、502、503、504 与网络错误，且必须幂等（同一 `X-Request-Id` 可能被渠道重试处理）。
- **退避**：指数退避 + 抖动，基准 300ms，最多 3 次；命中 `Retry-After` 时以响应头为准。
- **幂等**：同一业务请求建议复用自定义请求头，便于在接受方日志中串联。

```js
async function callWithRetry(fn, retries = 3) {
  for (let attempt = 0; ; attempt += 1) {
    try {
      return await fn()
    } catch (err) {
      const status = err?.status
      const retryable = status === 429 || (status >= 500 && status <= 504)
      if (!retryable || attempt >= retries) throw err
      await new Promise(r => setTimeout(r, 300 * 2 ** attempt + Math.random() * 200))
    }
  }
}
```

## 五、并发与限流

- 每个令牌有独立 QPS 上限，用户级另有全局上限；超限返回 429 与 `Retry-After`。
- 建议客户端控制在 QPS 上限的 80% 以内，并把并发连接数限制在合理范围（如 32）。
- 长任务（> 60s）建议改为流式，避免中间代理超时。可以配合用量看板观察 P99 延迟。