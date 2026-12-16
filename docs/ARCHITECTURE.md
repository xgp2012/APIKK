# GateHub 架构说明

> 面向新加入的开发者：先读本文了解分层与数据流，再读 `docs/CONTRACTS.md`（接口冻结清单）与 `plan.md`（需求基线）。

## 1. 进程形态

| 进程 | 入口 | 职责 | 是否监听端口 |
|---|---|---|---|
| gateway | `cmd/gateway` | 数据面 `/v1/*` + 控制面 `/api/v1/*` + 健康与指标；`runtime.worker_embedded=true` 时内嵌计量 sink | 是 |
| worker | `cmd/worker` | 计量落库、预扣回收、佣金结算、对账 | 否 |
| gatehubctl | `cmd/cli` | 迁移、建管理员、种子、体检 | 否 |
| mockupstream | `cmd/mockupstream` | 本地假上游（联调/压测） | 是（测试用） |

网关自身不保存跨实例状态：令牌/分组/定价/渠道/限流/预扣/熔断全部经 `cache` 与 `store` 接口读写（ADR-002）。

## 2. 包依赖分层

```
cmd/*  →  internal/app（装配）
           ├─ httpapi（HTTP 装配 + 控制面 handler）
           │    ├─ auth（会话与 API Key）
           │    └─ dataplane 接口 ← proxy（数据面实现）
           │           ├─ routing（选渠道/熔断）
           │           ├─ upstream（协议适配器）
           │           ├─ quota（预扣/结算）
           │           ├─ billing（计费公式）
           │           └─ usage（计量 sink）
           ├─ catalog（模型与定价读）
           ├─ payment / affiliate（商业化服务）
           └─ store（接口）← store/mem、store/mysql（实现）
                              store/openstore（装配 + 迁移 + 种子）
```

规则：

1. **接口包不反向依赖实现**：`store` 只定义接口，实现在子包，装配在 `openstore`。
2. **handler 不写 SQL**：所有查询走 `store.*Repo`，额度只走 `quota.Service`。
3. **适配器不感知计费**：`upstream.Adapter` 只负责协议转换，计费在 `billing` + `quota`。

## 3. 数据面请求时序（chat completions）

```
Client
 └─▶ Caddy（TLS/H2, /v1/* 不缓存不压缩）
      └─▶ gateway
           ├─[1] requestID / recover / 在途上限（max_inflight）
           ├─[2] auth.AuthenticateAPIKey → Principal{user, token, group, ratio}
           │      （本地缓存 30s → Redis → MySQL 回填）
           ├─[3] 模型白名单校验
           ├─[4] 限流：令牌 QPS + 用户 QPS（Redis 令牌桶；Redis 故障时本地桶 ×2 并标记降级）
           ├─[5] catalog.Pricing(model, group) → ModelPricing（缓存 + 版本号失效）
           ├─[6] billing.EstimateMaxCost + safety_margin → quota.Reserve（402 余额不足）
           ├─[7] routing.Pick(model, group, exclude) → Channel（优先级 + 加权轮询 + 熔断过滤）
           ├─[8] upstream.Get(channel.type).BuildRequest → 转发（每渠道独立 Transport）
           ├─[9] 流式：sse.Parser 逐事件 Flush；非流式：ParseResponse 提 usage
           ├─[10] billing.Calc(actual) → quota.Settle 差额退回 / 失败 quota.Release
           └─[11] usage.Sink.Enqueue(UsageEvent)（异步批量落库，不阻塞响应）
```

关键不变量：

- 客户端拿到 `[DONE]` 即结束，计量异步；计量失败由对账任务兜底。
- 未向客户端写出任何字节前才允许换渠道重试（`429/5xx/超时`）。
- 5xx 上游错误默认不收费（`billing.charge_on_upstream_error=false`）。
- 客户端断开也要结算：中断上游 → 用已解析 usage（或估算）结算。

## 4. 计费与金额

- 内部最小单位：微元（`1 CNY = 1_000_000`），`int64`。
- 单价单位：微元 / 1K tokens；按次计费用 `price_per_call`；阶梯用 `tiers`。
- 取整：先整数累加（token × 单价），最后一次乘倍率后 `ceil`。
- 预扣：`预估输入 + max_tokens 输出` 计价 × 倍率 × (1 + safety_margin)。
- 结算差额可为负（超支补扣），但 `quota.Settle` 保证不会让用户余额被超扣到负无穷——超支部分按实际用量补扣，余额可为负但不产生额外费用。

## 5. 控制面

- 会话：JWT（15min）+ 刷新令牌（7d，轮换，重放即全端下线）。
- RBAC：`user < admin < root`；敏感操作（提现/改密/看密钥/导出/删号/关 2FA）需 step-up 票据。
- 审计：管理端写操作 append-only；审计写失败则拒绝操作（fail-closed）。
- 对象级鉴权：令牌/订单/发票/用量一律强制 `user_id = principal.User.ID`。

### 5.1 公开只读接口 `GET /api/v1/site`

营销页（首页 / 价格页 / 模型页）上出现的每个数字都来自这里，**前端不保留任何价格、倍率、版本常量**：

| 字段 | 来源 |
|---|---|
| `version` / `runtime_mode` / `config_version` | 构建版本（`-ldflags -X main.version`，经 `httpapi.SetBuildVersion` 注入）与运行配置 |
| `models[]`（`slug/name/vendor/context_len/tagline/price_input/price_output`） | `ModelRepo.List(publicOnly=true)` + `PricingRepo` default 分组最新生效价；缺价一律 `null` |
| `vendors[]` | 目录按 provider 聚合（`openai/anthropic/gemini/openai_compatible…`） |
| `groups[]`（`name/display_name/ratio/rpm_limit`） | `usergroup:*` 设置——与鉴权、计费读的是同一份数据 |
| `pricing.rows` / `pricing.groups` / `pricing.updated_at` | 定价表实际行数、出现过的分组、最新 `effective_from` |
| `pricing.lowest_output` | 有正输出价的公开模型里的最小值（输出为 0 的向量模型不参与，避免「0 元起」） |

约定：
- 无鉴权、只读、`Cache-Control: public, max-age=60`；
- 前端加载中显示「—」，请求失败显示「实时数据不可用」并提供重试，**不回落到任何缓存或默认数字**；
- 空存储时返回空数组与 `null`（`TestSiteSummaryWithoutDataHasNoFabricatedNumbers` 断言不会编造数字）；
- 改价后下一次请求即反映新价格（`TestSiteSummaryReflectsStore` 通过改价 + 重新请求验证）。

## 6. 部署形态与切换

| 形态 | 切换动作 |
|---|---|
| lite（单进程） | `--mode lite`，内嵌静态站点 + worker，仅依赖 MySQL |
| full（单机完整） | gateway + worker + Nuxt(node-server) + Caddy |
| cluster（多机） | `runtime.mode=cluster` + 外部 MySQL/Redis + LB，配置项切换即可 |

前端只切 `NITRO_PRESET`（`node-server` / `static` / 边缘），页面代码不感知。

## 7. 本地开发

```powershell
# 零外部依赖（内存存储 + 内存缓存）
.\scripts\dev.ps1 run          # 或 go run ./cmd/gateway --config config.local.yaml

# 假上游（联调用）
go run ./cmd/mockupstream --addr 127.0.0.1:9100

# 冒烟
powershell -ExecutionPolicy Bypass -File tests/smoke.ps1
```

默认账号：`root` / `Admin@12345`（仅内存模式种子数据；生产由 `gatehubctl create-admin` 创建）。