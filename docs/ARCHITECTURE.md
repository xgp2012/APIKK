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

### 4.1 渠道模型显式价（`channel_prices`，完全替代倍率）

同一份目录价 + 分组倍率无法表达「A 渠道的 gpt-4o-mini 只卖给 vip，且一口价 X」。因此新增一张
`channel_prices` 表与 `internal/cpricing` 包：

| 项 | 规则 |
|---|---|
| 粒度 | 一行 = `(channel_id, model_slug, group_name)`；一个 (渠道, 模型) 可以在多个分组各有一行，但每行只对一个分组生效 |
| 计价 | 命中该行时 `cost = ceil(Σ(price × tokens)/1000 + per_call)`，**不乘** `group_ratio` / `model_ratio` / `time_ratio`（`cpricing.Resolve` 把三个倍率强制置 1） |
| 回落 | 未命中（或渠道未配置）→ `model_pricing` 全局价 × 倍率，行为与之前完全一致 |
| 生效 | 改价只追加新的 `effective_from`，历史价位保留；数据面取 `effective_from <= now` 的最新一条 |
| 预扣 | 取「该模型该分组下所有渠道价里的最高价」与全局价估算的大值，避免渠道价更高时预扣不足 |
| 路由 | **不改变路由**：价格行只影响计价。写入时强制校验「该分组必须已在该渠道的 `group_names` 里」，否则这条价格永远命中不到 → 直接 400，避免死数据 |
| 缓存 | 进程内 30s 缓存（`cpricing.NewCached`），`Upsert`/`Delete` 主动失效，改价下一次请求即生效 |
| 可观测 | 响应头 `X-GateHub-Price-Source: channel\|global`，一眼看出这单按哪套价扣的 |

入口：`GET|POST|PATCH /api/v1/admin/channel-prices`、`DELETE /api/v1/admin/channel-prices/{id}`、
`GET /api/v1/admin/channels/{idOrName}/prices`；前端在「渠道管理 → 编辑渠道」与「模型与定价 → 渠道价格」两处。

### 4.2 分组倍率的数据来源（真实 MySQL 上踩过的坑）

分组倍率/RPM 的唯一读取来源是 `settings` 里的 `usergroup:<name>` 键（`auth.LoadUserGroup`、
`GET /api/v1/site` 都读它，命中后进缓存）。`user_groups` 表只是后台编辑用的存储。

因此在 MySQL 部署里必须显式把表物化成设置键：`migrations/0004_usergroup_settings` 用
`INSERT IGNORE ... SELECT ... FROM user_groups` 完成（幂等、可回滚），并注意：

- `is_default` 要 `CAST('true' AS JSON)`，否则 JSON 里是 `1/0`，`bool` 字段反序列化失败，
  调用方会整行跳过 → 分组直接消失（`/api/v1/site` 就是这么静默丢分组的）；
- 两处种子（`migrations/0002_seed` 的表数据、`openstore.seedGroups` 的 `gatehubctl seed`）
  数值目前不一致，且 `install.sh` 从不调用 `seed` → 线上实际生效的是 0002 那套；改动前先对齐。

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

### 5.2 站点自定义（品牌 / 徽标 / 标题模板）

同一份 `GET /api/v1/site` 里还有 `branding` 段落，负责「站点长什么样」：

| 配置 | 键 / 表 | 说明 |
|---|---|---|
| 站点名 | `settings.site:name` | 未配置时服务端回落 `GateHub`（`defaultBrandName`） |
| 浏览器标题模板 | `settings.site:title` | 默认 `{page} · {site}`；`{page}` = 页面名，`{site}` = 站点名；写入时必须含其一 |
| 简介 / 页脚 / 备案 / 客服邮箱 | `site:description`、`site:footer_text`（支持 `{site}`/`{year}`）、`site:icp`、`site:support_email` | 页脚未配置时服务端生成版权行 |
| 社交链接 | `site:social`（JSON 数组，≤8 条，仅 http(s)） | 页脚展示 |
| Logo / Favicon / OG 图 | 上传：`site_assets` 表；外链：`site:logo_url` / `site:favicon_url` / `site:og_image_url` | **上传优先**，删除后回落外链 |

数据通路：

```
浏览器 ── GET /api/v1/site（60s 公共缓存）──▶ branding{name,title_template,logo_url,favicon_url,og_image_url,footer_text,icp,support_email,social,assets}
        └─ GET /api/v1/site/assets/{kind}?v=<sha256前12位>（长缓存 + ETag，304 命中）
管理端 ── POST/DELETE /api/v1/admin/site/assets/{kind}（body=图片字节，审计 fail-closed）
        └─ PATCH /api/v1/admin/settings（root 或 step-up）
```

前端侧（`web/app/composables/useSiteBranding.ts`）：

- **默认值只在服务端定义**：前端不再判断「没配置就用 GateHub」，否则两边会漂移；
- 页面只声明「自己叫什么」（`useSeoMeta({ title: '价格 · 计费说明' })`），站点名由 `app.vue` 的
  `titleTemplate` 统一拼接 → 改站点名不需要动任何页面；
- 唯一的构建期常量是 `PRE_HYDRATION_NAME`（预渲染时不知道运行时站名，产物里必须有静态标题），
  hydrate 后立即被真实品牌替换；
- 未配置 Logo 时回落为「站点名首字符 + 墨色底」的排版字标，不编造图形。

素材安全约束（`internal/siteassets`，上传即校验，不信 `Content-Type`）：

- 只接受 PNG / JPEG / WebP；favicon 额外允许 ICO；**拒绝 SVG**（同源返回 SVG = XSS 通道）；
- 单文件 ≤ 512KB（`MaxBytes`），超限直接 400；字节落 `MEDIUMBLOB`，每个槽位只有一行（主键 `kind`）；
- 响应固定 `X-Content-Type-Options: nosniff` + `Content-Security-Policy: default-src 'none'; sandbox`；
- URL 自带内容哈希（`?v=<sha256[:12]>`），因此可以 `Cache-Control: public, max-age=31536000, immutable`；
- 上传接口是全站除易支付回调之外唯一的非 JSON 写入口（`middleware.requireJSONBody` 按路径白名单放行），
  但仍在 admin 组内，鉴权/CORS/Origin 校验照旧。

设置读取的一致性坑（本轮修复）：`settings.v` 是 JSON 列，控制面把纯文本包成 JSON 字符串存储。
MySQL 侧 `jsonValueOut` 会展开成内层文本，而内存侧原本原样返回 `"Acme"`（带引号）——同一条代码在
lite 模式会把引号显示到站点名上。现在 `store/mem.settingValueOut` 与 MySQL 语义对齐，
`buildBranding` 再兜一层 `settingText` 兼容历史数据。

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