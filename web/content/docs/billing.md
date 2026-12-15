---
title: 计费规则
description: 预扣与结算、分组倍率、缓存计费、失败退费与对账口径。
order: 4
---

## 一、计费单位

- 内部记账单位是**微元**：1 元 = 1,000,000 微元，避免浮点误差。
- 展示单位是「元 / 百万 tokens」，便于和上游官方价格横向对比。
- 结算结果向上取整到 0.0001 元。

## 二、计算公式

```text
cost = ceil(
    (prompt_tokens - cache_read) * price_input / 1000
  + cache_read               * price_cache_read / 1000
  + completion_tokens        * price_output / 1000
  + reasoning_tokens         * price_reasoning / 1000
  + per_call
) × group_ratio × model_ratio × time_ratio
```

- `group_ratio`：default 1.00、vip 0.85、svip 0.75、free 1.00。
- `model_ratio`：后台对单个模型的临时浮动系数（默认 1.0），用于上游涨价时的缓冲。
- `time_ratio`：时段系数，默认 1.0，仅部分渠道启用。

## 三、预扣与结算

1. 请求进入，按「预估输入 tokens + 客户端给的 `max_tokens`（或模型默认上限）」计算预扣额。
2. 可用额度 < 预扣额时立即返回 402，不发起上游请求。
3. 响应完成后按真实 `usage` 结算，多扣部分退回到 `quota_available`。
4. 客户端断开时按已解析 usage 或估算用量结算（`X-GateHub-Usage-Estimated: 1`）。

> 预扣是悲观策略：宁可短暂占用多一点额度，也不允许透支。因此并发很高时，同一时刻的可用额度可能比账面余额略低。

## 四、哪些情况不收费

- 上游返回 5xx（`charging_on_upstream_error=false` 时）。
- 客户端请求本身不合法导致的 4xx。
- 请求在网关内部完成前即失败（无 token 产生）。

以下情况仍然计费：客户端主动断开的流式请求、上游已完成生成但连接中断的请求。

## 五、缓存计费

支持提示缓存的模型（如 Claude 系列）会返回 `cache_read_input_tokens`。
这部分按 `price_cache_read` 计费，通常为输入价的 50%；缓存写入按 `price_cache_write` 计。

## 六、对账

- 每次请求的扣费都会写入 `usage_logs`，字段包含模型、分组、四类 token 数与金额。
- 每小时做一次对账：`预扣 - 结算差额` 应与额度变动一致，差异为 0 视为正常。
- 若发现差异，请提供 `X-Request-Id` 与时间范围，我们会在 3 个工作日内核对并双倍返还多扣部分。

## 七、发票与对公转账

在控制台「充值」页可提交开票申请；对公转账需提供企业名称、税号与回单截图，审核通过后按实际到账金额开票。