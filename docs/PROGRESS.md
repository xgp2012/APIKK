# GateHub 开发进度

> 最后更新：2026-12-15 22:30（Asia/Shanghai）
> 依据文档：`plan.md`（需求基线）、`docs/CONTRACTS.md`（并行开发冻结契约）

## 1. 总体状态

| 里程碑 | 状态 | 证据 |
|---|---|---|
| M0 骨架与装配 | ✅ 完成 | `go build ./...` / `go vet ./...` 全绿；`internal/app` 完成进程装配 |
| M0.5 本地可运行 | ✅ 完成 | `scripts/dev.ps1 run` 零外部依赖启动；`tests/smoke.ps1` 全绿 |
| M1 数据面 | ✅ 完成 | 六类适配器 + 转发 + 预扣/结算 + 限流 + 熔断；`tests/e2e-chat.ps1` 全绿（非流式 + SSE + 计量落库 + 余额扣减） |
| M2 商业化 | ✅ 完成（接口层） | 易支付签名/验签/查单、卡密、佣金、提现、发票；12 个单测 |
| M3 前端 | ✅ 构建通过 | Nuxt 4 107 路由预渲染 0 错误，`pnpm build` 3m45s |
| M4 部署资产 | ✅ 完成（未在真机执行） | `deploy/install.sh`（13 步幂等）+ systemd + Caddy/nginx + Dockerfile/compose + CI + runbook |
| M5 稳定性/对账 | 🟡 部分 | 预扣回收、佣金结算已接 worker；每小时对账、月度分区维护为 TODO |
| M6 多机线性度 | ⬜ 未开始 | 需真实 MySQL/Redis 与压测环境 |
| M7 压测报告 | 🟡 脚本就绪 | `tests/k6/scenarios.js` 四场景，未实测 |

## 2. 验证结果（本机实测）

```
go build ./...                        exit 0
go vet ./...                          exit 0
gofmt -l cmd internal tests           无输出
go test ./... -count=1                14 个包全 ok（约 16s）
tests/smoke.ps1                       ✅ 全通过
tests/e2e-chat.ps1                    ✅ 全通过
pnpm build (web/)                     ✅ 107 routes, 0 error, 3m45s
```

端到端实测数据（本地 mock 上游，`--latency 10ms --per-token 5ms`）：
- 非流式：200、`usage.total_tokens=136`、响应头 `X-GateHub-Channel` 存在
- 流式：`Cache-Control: no-store, no-transform`、`X-Accel-Buffering: no`、10 个 SSE 事件、TTFT≈191ms、以 `[DONE]` 结束
- 计费：两次调用 `cost_micro=304`（0.000304 元），余额从 10,000,000 扣到 9,999,696 微元；用量明细 2 条已落库

## 3. 已完成模块

| 模块 | 文件 | 测试 |
|---|---|---|
| 领域实体/错误码 | `internal/model/*` | — |
| 配置分层与校验 | `internal/config/*` | 8 个 |
| SSE 解析 | `internal/sse/*` | 5 个 |
| 计费公式 | `internal/billing/*` | 11 个 |
| 加密/口令/密钥 | `internal/security/*` | 7 个 |
| 缓存/限流（内存 + Redis） | `internal/cache`、`internal/ratelimit` | 4 个 |
| 可观测性 | `internal/observability` | — |
| 鉴权与会话 | `internal/auth/*` | 12 个（含 race） |
| 上游适配器（6 类） | `internal/upstream/*` | 8 个 |
| 数据面 | `internal/proxy` + `quota` + `routing` + `usage` | 29 个 |
| 控制面 | `internal/httpapi/*` | 覆盖 RBAC/参数/错误体 |
| 存储（内存） | `internal/store/mem/*` | 全量仓储与状态机 |
| 存储（MySQL） | `internal/store/mysql/*` + `migrations/*` | 17 个纯函数 + 集成用例（需 DSN） |
| 支付/分销 | `internal/payment`、`internal/affiliate` | 12 个 |
| 装配 | `internal/app` | — |
| CLI | `cmd/cli` | — |
| 假上游 | `cmd/mockupstream` | — |
| 前端 | `web/`（45 个页面/组件） | 构建通过 |

## 4. 本次集成修复记录

1. **令牌默认额度**：创建令牌未传 `quota_limit` 时默认 `-1`（无限），此前落零值 0 导致新建令牌立即「额度耗尽」（`403 quota_exhausted`）。
2. **内存存储状态机对齐**：`AddUsed` 允许负数退款并夹到 0；预扣/佣金/提现/发票/卡密加入终态不可回退（`409 conflict`）；订单进入 paid 自动补 `paid_at`；渠道允许空密钥（内网 vLLM/Ollama）。
3. **MySQL 行为对齐**：同一批状态机与 `AddUsed` 语义在 `store/mysql` 同步实现，保证本地/生产一致。
4. **SSRF 防线可配置**：新增 `server.allow_private_upstream`（默认 false），本地联调与纯内网部署可放行环回/私网，但云元数据地址始终拒绝。
5. **前端 `Card.vue` bug**：`withDefaults` 未接收返回值，`padding` 在 script 中未定义 → 全站预渲染 500。修复后 107 路由 0 错误。
6. **worker context 泄漏**：`cancelSink` 未在所有路径释放，`go vet` 报错，已加 `defer`。

## 5. 遗留与后续

| 项 | 优先级 | 说明 |
|---|---|---|
| TOTP（RFC6238） | P1 | `auth.IssueStepUp` 现返回 501；需接入并绑定 `jti` |
| jti 黑名单写入 | P1 | 登出时把当前 access token jti 写入 `gh:jti:black:*` |
| 订单服务编排 | P1 | 回调金额比对、幂等入账、`raw_notify` 落库、15 分钟关单、人工退款流水、首充赠送（D-05）尚在 handler 层待补 |
| 每小时对账 + 分区维护 | P1 | `usage_hourly` 校验、`REORGANIZE pmax` 建下月分区 |
| 真实 MySQL/Redis 集成 | P1 | 本机无实例，集成测试需 `GATEHUB_TEST_DSN` 与 Redis |
| 前端联调 | P2 | 控制台/后台页面尚无真实后端联调；`/admin/*` 目前也被预渲染 |
| Redis Streams 计量 | P2 | 现为进程内 sink，API 不变可替换 |
| 弱口令字典外置 | P2 | 现内置 30 条，生产需 10 万条 |
| `/v1/responses`、`/v1/audio/*` 二进制 | P2 | 暂按 chat JSON 透传 |
| 压测报告 | P2 | k6 脚本就绪，待环境 |
| install.sh 真机验证 | P2 | 本机无 bash/systemd，仅静态审阅 |

## 6. 关键约束（对所有后续改动）

- 金额：`int64` 微元（1 元 = 1e6），禁止 float 记账，仅倍率相乘后 `math.Ceil`。
- 额度：任何代码不得直写 `users.quota_available`，只能经 `quota.Reserve/Settle/Release` 或 `store.Users().AddQuota`。
- 接口：`docs/CONTRACTS.md` 为冻结真源；实现类型名 `ServiceImpl`（`auth`/`quota`），调用方用接口类型。
- 本地零依赖：`store.driver=memory` + `redis.driver=memory`；密钥由 `scripts/gen-keys.ps1` 生成到 `keys/`（已 gitignore）。
- 格式化：`gofmt -w` 统一 LF；`scripts/verify.ps1` 一键自检。
