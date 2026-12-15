---
title: 快速开始
description: 五分钟接入 GateHub：注册、创建令牌、发出第一个 chat/completions 请求。
order: 1
---

## 一、注册并获取令牌

1. 打开 `/register` 完成注册（可选填邀请码，双方都会获得返佣比例）。
2. 注册成功后在控制台「API 令牌」页创建一个令牌，**明文只显示一次**，请立即保存。
3. 令牌形如 `sk-gh-` 前缀，等同于密码，不要写进前端代码或公开仓库。

## 二、发出第一个请求

GateHub 的接口与 OpenAI 完全一致，只需要改两处：`baseURL` 与 `apiKey`。

```bash
export GATEHUB_API_KEY="sk-gh-你自己的令牌"
curl https://api.example.com/v1/chat/completions \
  -H "Authorization: Bearer $GATEHUB_API_KEY" \
  -H "Content-Type: application/json" \
  -d '{"model":"gpt-4o-mini","messages":[{"role":"user","content":"你好"}]}'
```

Node.js（OpenAI SDK 无需改造）：

```js
import OpenAI from 'openai'

const client = new OpenAI({
  apiKey: process.env.GATEHUB_API_KEY,
  baseURL: 'https://api.example.com/v1',
})

const res = await client.chat.completions.create({
  model: 'gpt-4o-mini',
  messages: [{ role: 'user', content: '你好' }],
})
console.log(res.choices[0].message.content)
```

## 三、流式输出

把 `stream` 设为 `true`，响应为 SSE。服务端每产生一个事件立即 flush，
响应头带 `Cache-Control: no-store, no-transform` 与 `X-Accel-Buffering: no`，避免代理攒批。

```js
const stream = await client.chat.completions.create({
  model: 'gpt-4o-mini',
  messages: [{ role: 'user', content: '写一段 100 字的自我介绍' }],
  stream: true,
})

for await (const chunk of stream) {
  process.stdout.write(chunk.choices[0]?.delta?.content ?? '')
}
```

## 四、响应头里有什么

| 响应头 | 含义 |
|---|---|
| `X-Request-Id` | 请求唯一标识，排查与对账时提供该值 |
| `X-GateHub-Channel` | 实际命中的渠道编号 |
| `X-GateHub-Cost` | 本次扣费（微元） |
| `X-GateHub-Usage-Estimated` | 是否为估算用量（客户端断开时为 1） |
| `X-RateLimit-Remaining` | 当前令牌剩余 QPS 配额 |

## 五、下一步

- 阅读 [SDK 对接](/docs/sdk) 了解多语言客户端与重试策略
- 阅读 [错误码](/docs/errors) 处理 4xx / 5xx
- 阅读 [计费规则](/docs/billing) 理解预扣与结算