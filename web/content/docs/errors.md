---
title: 错误码
description: GateHub 的 HTTP 状态码、错误体结构与常见排查路径。
order: 3
---

## 一、错误体结构

所有错误响应体统一为：

```json
{
  "error": {
    "code": "insufficient_quota",
    "message": "额度不足，请充值后重试",
    "request_id": "req_01HZX..."
  }
}
```

排查时请同时提供响应头里的 `X-Request-Id`（与我们内部日志一一对应）。

## 二、状态码对照

| 状态码 | code | 含义 | 处理建议 |
|---|---|---|---|
| 400 | `invalid_request` | 请求体缺字段或类型错误 | 校验 JSON，检查 `model` 是否存在于目录 |
| 401 | `invalid_api_key` | 令牌无效 / 已删除 / 已过期 | 重新创建或轮换令牌 |
| 402 | `insufficient_quota` | 可用额度不足以覆盖预扣 | 充值或降低 `max_tokens` |
| 403 | `model_not_allowed` | 令牌白名单不含该模型 | 在控制台调整令牌模型范围 |
| 404 | `model_not_found` | 模型 slug 不存在 | 对照 [模型目录](/models) |
| 409 | `duplicate_request` | 幂等键冲突 | 更换请求标识 |
| 413 | `payload_too_large` | 请求体超限（chat 8MB / 图像音频 64MB） | 拆分请求或改用文件直传 |
| 429 | `rate_limited` | 命中 QPS / TPM / 并发上限 | 按 `Retry-After` 退避重试 |
| 499 | `client_closed_request` | 客户端主动断开 | 非错误，按已用量结算 |
| 500 | `internal_error` | 网关内部错误 | 可重试；持续出现请联系支持 |
| 502 | `upstream_error` | 上游返回错误 | 可重试；未写出字节前会自动换渠道 |
| 503 | `no_available_channel` | 无可用渠道（熔断/并发已满） | 退避重试或换模型 |
| 504 | `upstream_timeout` | 上游超时 | 缩短 `max_tokens` 或改流式 |

## 三、流式请求中的错误

流式响应一旦开始写出 `data:` 帧，就不能再用 HTTP 状态码表达错误，此时会在流内下发：

```json
{"error":{"code":"upstream_error","message":"上游中断","request_id":"req_..."}}
```

客户端需要监听该事件并结束读取；已产生的 token 仍会计费。

## 四、常见问题

**401 但令牌刚创建**
检查请求头是否为 `Authorization: Bearer sk-gh-...`，注意不要带多余空格，也不要用 `x-api-key` 调 OpenAI 兼容路径。

**429 频率远低于限速**
可能是分组 rpm 与令牌 rpm 双重限制（取较小值），或全局并发信号量已满。看用量页的「被限流次数」曲线。

**502 集中出现**
通常是单个渠道异常，网关会自动切换；若长尾持续，请在控制台查看渠道健康或提交工单。