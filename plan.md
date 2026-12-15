# AI API 网关（代号：GateHub）—— 项目计划书

> 定位：NEWAPI 型多用户 AI API 网关。统一 OpenAI 兼容入口，聚合多家上游（OpenAI / Anthropic / Gemini / Azure / 国内兼容模型 / 自定义），提供令牌、渠道分组、额度计费、充值、卡密、分销返佣、发票、对公转账的完整商业化闭环。
> 技术栈：Go 1.24（后端）+ MySQL 8.0（主库）+ Redis 7（缓存/限流/队列）+ Nuxt 4（前端）+ Caddy（反代/TLS）+ systemd（Linux 服务化，一行命令安装）。
> 本文件的用途：作为可执行的施工蓝图 + 需求基线。凡标 `【待确认】` 的条目已在第 21 节汇总，均给出默认决策，不阻塞开发。

---

## 1. 项目目标与边界

### 1.1 产品目标（按优先级）

| 优先级 | 目标 | 可度量标准 |
|---|---|---|
| P0 | 协议兼容 | 客户端把 `base_url` 指向网关即可跑通 OpenAI Chat/Responses/Embeddings/Images/Audio；Anthropic Messages、Gemini native 走 `/v1beta` 兼容层 |
| P0 | 商业闭环 | 注册 → 充值（易支付/卡密/对公）→ 创建令牌 → 调用 → 扣费 → 明细可查 → 分销返佣 → 开票申请，全链路可用 |
| P0 | 性能 | 非流式代理附加延迟 P99 ≤ 15ms；流式首字节附加 ≤ 20ms；单实例（4C8G）稳定承载 5000 并发 SSE、计费路径 3000 QPS |
| P1 | SEO | 营销页/定价页/模型详情页可被完整索引，Lighthouse SEO ≥ 95，LCP < 1.8s |
| P1 | 可运维 | 一行命令安装、升级、回滚、备份；内置健康检查与 Prometheus 指标 |
| P2 | 多渠道细分 | 渠道分组、权重路由、失败重试、熔断、模型别名与参数改写 |

### 1.2 明确不做（v1）

- 不做多租户 SaaS 的独立数据库隔离（先做单库 + `user_group` 逻辑隔离，表结构预留 `tenant_id` 列）。
- 不做多地域**多写**（形态 C 只做「地域内主 + 跨地域就近读/就近回源」，避免双写冲突与资损对账复杂化）。
- 不做自建模型推理（只做网关/聚合）。
- 不做移动端 App（前端响应式，PWA 可选）。
- 不做微信/支付宝官方直连（v1 只做易支付聚合 + 对公人工入账；官方直连作为插件位保留）。

---

## 2. 非功能目标（SLO）

| 维度 | 指标 | 说明 |
|---|---|---|
| 可用性 | 99.9%/月 | 单机 systemd + 快速重启（< 2s 冷启动，热路径无阻塞初始化） |
| API 延迟 | 直连计费路径 P99 ≤ 15ms 附加 | 不含上游耗时 |
| 流式 | 首 token 附加 ≤ 20ms；中途 flush 不堆积 | 每收到一个 SSE event 立即 Flush |
| 吞吐 | 3000 QPS（4C8G），5000 并发流 | 见第 12 节压测验收 |
| 计量准确率 | 差额 < 0.1% | 以上游返回 usage 为准，缺 usage 用本地分词估算并打标 |
| 数据一致性 | 额度不超支 | 预扣 + 结算 + 对账任务三重保障 |
| SEO | 索引覆盖率 100%，Core Web Vitals 全绿 | 见第 14 节 |
| 安全 | 令牌不明文存库、上游密钥加密落库、回调验签与防重放 | 见第 16 节 |
| 恢复 | RPO ≤ 5min（binlog + 定时快照），RTO ≤ 30min | 见第 16.6 / 18 节 |
| 水平扩展 | 副本数线性扩展度 ≥ 85%（2→8 副本） | 无状态网关 + 共享 Redis 全局状态，见 16.6 |
| 滚动升级 | 零停机、零在途请求丢失 | LB 摘流 + 优雅退出 30s，SSE 连接最长 600s 排空 |
| CDN | 静态命中率 ≥ 98%；HTML 边缘 TTFB ≤ 80ms；`/v1/*` 缓存命中率恒为 0（强制 bypass） | 见 16.7 |
| 限流一致性 | 多实例令牌 QPS 超发误差 < 2% | Redis 全局桶，见 7.1 / 16.6 |

---

## 3. 技术选型与理由

### 3.1 后端（Go）

| 组件 | 选型 | 理由 |
|---|---|---|
| HTTP 框架 | `net/http` + `chi v5` | 标准库兼容，中间件开销小，避免框架反射绑定 |
| JSON | `bytedance/sonic`（amd64/arm64）+ 标准库 fallback | 大请求体解析快 2-3 倍，GPU 无关 |
| 数据库 | MySQL 8.0（InnoDB，utf8mb4，可选 MariaDB 10.11+） | 用户指定；成熟生态，分区表支持明细表冷热分离 |
| 查询层 | `sqlc` 生成类型安全查询 + 手写热路径 SQL，迁移用 `golang-migrate` | ORM 不适合高并发计量写入；SQL 文件可审计、可回滚 |
| 缓存/限流 | Redis 7（`go-redis v9`，cluster 兼容） | 令牌校验、价格表、限流桶、锁、预扣、异步队列 |
| 异步任务 | 自研 Redis Streams 批量 sink（usage/日志）+ `hibiken/asynq`（订单/通知/对账类低 QPS 任务） | 计量数据是高频小写入，自研批量器吞吐更高；低频任务用 asynq 省事 |
| 配置 | `knadh/koanf`（YAML + env + flag 三层覆盖） | 支持一行安装脚本注入 env |
| 日志 | `log/slog`（JSON handler）+ lumberjack 轮转 | 结构化、可对接 Loki |
| 指标 | `prometheus/client_golang` + `otel`（trace 可选） | 见第 17 节指标清单 |
| 加密 | AES-256-GCM（上游密钥），Argon2id（密码），SHA-256+pepper（API Key 哈希） | 令牌可查前 8 位明文前缀用于识别 |
| 分词估算 | `tiktoken-go`（o200k/cl100k）+ 简单字符估算（中文/其他模型） | 上游缺 usage 时估算，标记 `usage_estimated=1` |
| 构建/发布 | GoReleaser（linux amd64/arm64）+ 静态链接（`CGO_ENABLED=0`）+ distroless 镜像 | 单二进制，systemd 友好 |
| 单测/压测 | `testify`、`go test -race`、`k6`、`vegeta` | |

### 3.2 前端（Nuxt）

| 组件 | 选型 | 理由 |
|---|---|---|
| 框架 | Nuxt 4（`node-server` preset，Nitro SSR + ISR） | SEO 需要 SSR/增量静态；控制台用 CSR 混合路由 |
| 样式 | Tailwind CSS v4（`@theme` 令牌）+ 少量自研 headless 组件 | 扁平极简设计系统需完全掌控 token |
| 组件基座 | `reka-ui`（headless）+ 自研 `ui/` 组件层 | 避免成品 UI 库的默认视觉，保证风格统一 |
| 状态/请求 | Pinia（会话/主题）+ `@tanstack/vue-query`（控制台数据） | 缓存、重试、水合友好 |
| 图表 | `ECharts`（按需引入） | 用量看板/收入曲线 |
| 内容 | `@nuxt/content`（文档、博客、更新日志，MD 驱动） | 内容营销与 SEO |
| i18n | `@nuxtjs/i18n`（zh-CN 默认，en 可选） | hreflang、本地化定价页 |
| SEO | `@nuxtjs/seo`（sitemap/robots/schema-org/og-image） | 一站式 |
| 图表/图标 | `lucide-vue-next` | 线性图标契合极简风 |

### 3.3 基础设施

| 组件 | 用途 |
|---|---|
| Caddy 2 | 反代 + 自动 HTTPS + HTTP/2/3 + 静态资源压缩缓存 |
| LB（形态 B/C） | `least_conn` + 主动健康检查 + `proxy_buffering off` + 600s 读超时；云 LB 或 Nginx/HAProxy |
| CDN（形态 C） | 静态与 HTML 边缘缓存 + DDoS 清洗 + WAF；`/v1/*` 强制 bypass（见 16.7） |
| 对象存储（形态 B/C） | 附件、导出文件、备份、CDN 回源静态（S3 兼容：OSS/COS/MinIO） |
| systemd | `gatehub-gateway.service`、`gatehub-web.service`、`gatehub-worker.service` 三个 unit |
| MySQL 8.0 | 主数据 + 计量明细（按月分区） |
| Redis 7 | 缓存、限流、队列、分布式锁 |
| （可选）Loki + Grafana + Prometheus | 观测栈，安装脚本 `--with-monitoring` 可选 |

### 3.4 兼容设计原则（本项目「兼容方案」的正式定义）

> 一个代码库、一份制品（同一 commit / 同一 tag），用配置与构建 preset 覆盖「单机 → 多机 → CDN 边缘」全部形态。任何形态差异只能来自配置和构建开关，不得产生分叉分支、并行版本或第二套实现。

**后端形态兼容（同一个 `gatehub` 二进制，子命令 `serve/worker/migrate/backup`）**

| 开关 | 单机（默认） | 多机集群 | 多地域 + CDN |
|---|---|---|---|
| `runtime.mode` | `single` | `cluster` | `cluster` |
| MySQL | 本机 socket 或 `127.0.0.1` | 外部主库 + 可选只读副本（ProxySQL 可选） | 地域内主库 + 跨地域只读 |
| Redis | 本机 | 外部 Sentinel/Cluster | 地域内独立集群 |
| worker | 内嵌进程（`--worker-embedded=true`） | 独立进程/Deployment，多副本 | 同左，按地域部署 |
| 进程数 | **1 个**（`--mode lite`：网关 + worker + 静态站点 + TLS 全内嵌） | 3 类进程（gateway/worker/web） | 同左 |
| 前端产物 | 预渲染静态打进二进制（`go:embed`），无需 Node | Nitro `node-server` 独立进程 | 同左 |
| 限流 | 本地漏桶 + Redis 令牌桶 | 纯 Redis 全局桶（本地桶降级） | 同左 |
| 文件/附件 | 本地盘 `--data-dir` | S3 兼容对象存储（presigned 直传） | 对象存储 + CDN 加速 |
| 会话 | JWT 无状态 | 同左（天然支持多机） | 同左 |
| 制品 | 同一静态链接二进制（linux amd64/arm64） | 同 | 同 |

**前端渲染兼容（`web/` 一份代码，只切 preset）**

| `NITRO_PRESET` | 产物 | 适用 | 价格页新鲜度 | 运行依赖 |
|---|---|---|---|---|
| `node-server`（默认） | Node SSR + ISR(swr) | 自托管 + 任意 CDN 前置 | 实时（改价 webhook revalidate + CDN purge） | 需 Node 进程 |
| `static` | 全预渲染 + SPA 回退 | 纯对象存储/CDN 托管（最省） | 定时重建（默认 30 分钟） | 无 Node |
| `cloudflare-pages` / `vercel` | 边缘 SSR | 海外、免运维 | 实时 | 托管平台 |

- 页面代码内禁止出现 preset 判断；差异全部收敛到 `nuxt.config.ts` 的 `routeRules` + `runtimeConfig`：
  - `runtimeConfig.public.apiBase` 同时支持**同域** `/api`（推荐，零 CORS）与**独立 API 域名**（CORS 白名单 + 预检缓存）。
  - 预渲染路由清单集中在 `prerenderRoutes` 单一常量，三种 preset 共用。
  - `routeRules` 表格化维护（`/`、`/pricing`、`/models/**`、`/console/**`、`/admin/**`），一处修改全形态生效。
- 构建命令：`pnpm build:node` / `build:static` / `build:cf`；安装脚本按 `--web-preset` 选择，升级时保持原 preset。

**协议兼容**：内部 `CanonicalRequest/Response`（以 OpenAI 语义为基准）+ 适配器层，新增厂商不改路由、计费与鉴权。
**存储兼容**：只用 MySQL 8.0 与 MariaDB 10.11 的**交集**特性（不依赖 generated column、不依赖 MySQL 专有 JSON 函数、不依赖 `SKIP LOCKED` 之外的 8.0 特性），启动时探测版本并在 `/readyz` 暴露 `db_version`，版本不符直接拒绝启动而非静默降级。

---

## 4. 仓库结构

```
gatehub/
├── cmd/
│   ├── gateway/main.go          # API 网关进程（数据面）
│   ├── worker/main.go           # 异步消费者（计量落库、订单、对账、通知）
│   ├── admin/main.go            # 可选：管理面独立进程（默认与 gateway 同进程）
│   └── cli/main.go              # gatehubctl：迁移/建管理员/删密钥/发卡密/对账
├── internal/
│   ├── config/                  # koanf 加载与校验
│   ├── httpapi/                 # 路由、中间件、handler（openai 兼容层、anthropic 层、admin API）
│   ├── auth/                    # 令牌解析、会话、RBAC
│   ├── quota/                   # 预扣、结算、退款、计费算法
│   ├── billing/                 # 价格表、倍率、阶梯、套餐
│   ├── routing/                 # 渠道路由、权重、重试、熔断、健康探测
│   ├── upstream/                # 上游适配器（openai/anthropic/gemini/azure/custom）
│   ├── sse/                     # SSE 解析器、usage 提取
│   ├── ratelimit/               # Redis Lua 令牌桶 + 本地漏桶
│   ├── store/                   # sqlc 生成的查询、事务封装、迁移
│   ├── cache/                   # Redis 封装、本地 LRU（价格/令牌/渠道）
│   ├── queue/                   # Streams 生产者/消费者、批量 sink
│   ├── payment/                 # 易支付、卡密、对公、退款
│   ├── affiliate/               # 分销、佣金账本、提现
│   ├── observability/           # 指标、trace、健康检查
│   ├── security/                # 加密、验签、防重放、IP 规则
│   └── model/                   # 领域实体与错误码
├── migrations/                  # golang-migrate SQL（up/down 成对）
├── web/                         # Nuxt 4 应用
│   ├── app/ (pages, components, composables, layouts, assets)
│   ├── content/ (docs, blog, legal)
│   ├── server/ (Nitro API 中间层、sitemap、feed)
│   ├── public/
│   └── nuxt.config.ts
├── deploy/
│   ├── install.sh               # 一行安装（幂等、可升级、可回滚）
│   ├── uninstall.sh
│   ├── systemd/*.service
│   ├── caddy/Caddyfile
│   ├── docker-compose.yml       # 备选部署方式
│   └── nginx/gatehub.conf       # 备选
├── api/openapi.yaml             # 管理 API 契约（生成 TS 客户端）
├── docs/                        # ADR、runbook、协议对照表
├── Makefile
└── go.mod
```

---

## 5. 领域模型

```
User(用户) ──1:N── Token(令牌) ──N:1── UserGroup(分组, 决定倍率)
   │                   │
   │                   └──1:N── UsageLog(用量明细, 分区表)
   ├──1:N── Order(充值订单) ──┬── Redemption(卡密换额)
   │                          └── Invoice(发票申请)
   ├──1:N── Commission(佣金) ── Withdrawal(提现)
   └── inviter_id ── 自引用（两级分销）

Channel(上游渠道) ──1:N── ChannelAbility(模型能力绑定) ──N:1── Model(模型目录)
Model ──1:N── ModelPricing(分组×计价规则) ──阶梯档位
RequestTrace(请求级指标，可选采样落库)
```

关键不变量：

1. `users.quota_available = quota_granted + sum(paid) + sum(invite/卡密/赠送) - sum(consumed) - sum(held)`，其中 `held` 为预扣未结算。
2. 扣费只能通过 `quota.Reserve → Quota.Settle/Release` 两条路径，任何代码不得直接 UPDATE 余额。
3. 所有金额为整数「微元」（1 CNY = 1,000,000 微元），禁止浮点。
4. 令牌明文只在创建响应中出现一次；库中仅存 `sha256(pepper + key)` 与 `key_prefix`。
5. 上游渠道密钥以 AES-256-GCM 密文存储，`master_key` 来自文件 `0600` 权限或 env。

---

## 6. 数据库设计（MySQL 8.0）

### 6.1 总览

- 库名 `gatehub`，字符集 `utf8mb4_0900_ai_ci`，时区 UTC 存储，展示层转换。
- **多实例假设**：所有表都能被 N 个网关副本并发访问；表中不存进程内状态；计量明细只由 worker 批量写入（多副本通过 Redis 消费者组分流，按 `user_id` 取模分片保证同一用户顺序）。
- 主键统一 `BIGINT UNSIGNED AUTO_INCREMENT`，对外暴露 `uuid`/`no`（订单号、令牌 ID）。
- 金额 `BIGINT`（微元）；tokens 用 `INT`；时间 `DATETIME(3)`。
- 软删除用 `deleted_at DATETIME(3) NULL` + 唯一索引包含 `deleted_at` 的方案（或状态列）。
- 明细表 `usage_logs` 按月 RANGE 分区，保留 3 个月在线，历史归档到 OSS/自建 S3 后 DROP PARTITION。

### 6.2 核心表 DDL（要点版）

```sql
-- 用户
CREATE TABLE users (
  id            BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
  uuid          CHAR(36) NOT NULL,
  username      VARCHAR(64)  NOT NULL,
  email         VARCHAR(191) NULL,
  password_hash VARCHAR(255) NULL,          -- Argon2id，三方登录可为空
  role          ENUM('user','admin','root') NOT NULL DEFAULT 'user',
  user_group    VARCHAR(32) NOT NULL DEFAULT 'default',
  status        TINYINT NOT NULL DEFAULT 1,  -- 1 正常 2 封禁 3 欠费停用
  quota_available BIGINT NOT NULL DEFAULT 0,
  quota_consumed  BIGINT NOT NULL DEFAULT 0,
  invite_code   CHAR(8) NOT NULL,
  inviter_id    BIGINT UNSIGNED NULL,
  aff_ratio     DECIMAL(5,4) NOT NULL DEFAULT 0,   -- 该用户自购返佣比例
  aff_code_used TINYINT NOT NULL DEFAULT 0,
  last_login_at DATETIME(3) NULL,
  last_login_ip VARCHAR(45) NULL,
  deleted_at    DATETIME(3) NULL,
  created_at    DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
  updated_at    DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3) ON UPDATE CURRENT_TIMESTAMP(3),
  UNIQUE KEY uk_users_username (username),
  UNIQUE KEY uk_users_email (email),
  UNIQUE KEY uk_users_invite (invite_code),
  UNIQUE KEY uk_users_uuid (uuid),
  KEY idx_users_inviter (inviter_id)
) ENGINE=InnoDB;

-- 令牌（API Key）
CREATE TABLE tokens (
  id           BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
  user_id      BIGINT UNSIGNED NOT NULL,
  name         VARCHAR(64) NOT NULL,
  key_prefix   VARCHAR(12) NOT NULL,        -- sk-abc12345
  key_hash     CHAR(64) NOT NULL,           -- sha256(pepper||key)
  group_name   VARCHAR(32) NULL,            -- 覆盖用户分组
  status       TINYINT NOT NULL DEFAULT 1,  -- 1 启用 2 禁用 3 过期 4 额度耗尽
  quota_limit  BIGINT NOT NULL DEFAULT -1,  -- -1 无限
  quota_used   BIGINT NOT NULL DEFAULT 0,
  rate_limit_qps INT NOT NULL DEFAULT 0,
  expires_at   DATETIME(3) NULL,
  allowed_models TEXT NULL,                 -- JSON 数组，NULL 为全部
  allowed_ips  TEXT NULL,                   -- JSON CIDR 列表
  created_at   DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
  accessed_at  DATETIME(3) NULL,
  deleted_at   DATETIME(3) NULL,
  UNIQUE KEY uk_tokens_hash (key_hash),
  KEY idx_tokens_user (user_id, deleted_at),
  KEY idx_tokens_prefix (key_prefix)
) ENGINE=InnoDB;

-- 分组倍率
CREATE TABLE user_groups (
  name        VARCHAR(32) PRIMARY KEY,
  display_name VARCHAR(64) NOT NULL,
  ratio       DECIMAL(8,4) NOT NULL DEFAULT 1.0000,  -- 计费倍率
  rpm_limit   INT NOT NULL DEFAULT 0,
  tpm_limit   INT NOT NULL DEFAULT 0,
  concurrency INT NOT NULL DEFAULT 0,
  is_default  TINYINT NOT NULL DEFAULT 0,
  description VARCHAR(255) NULL
) ENGINE=InnoDB;

-- 渠道（上游）
CREATE TABLE channels (
  id          BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
  name        VARCHAR(64) NOT NULL,
  type        ENUM('openai','anthropic','gemini','azure','custom','openai_compatible') NOT NULL,
  base_url    VARCHAR(255) NOT NULL,
  api_key_enc VARBINARY(1024) NOT NULL,      -- AES-256-GCM，含 nonce
  key_version SMALLINT NOT NULL DEFAULT 1,
  models_raw  TEXT NULL,                     -- 上游 /models 原始返回缓存
  group_names VARCHAR(255) NOT NULL DEFAULT 'default',
  priority    INT NOT NULL DEFAULT 0,        -- 越大越优先
  weight      INT NOT NULL DEFAULT 100,
  status      TINYINT NOT NULL DEFAULT 1,    -- 1 启用 2 手动禁用 3 自动熔断
  max_conns   INT NOT NULL DEFAULT 0,
  timeout_ms  INT NOT NULL DEFAULT 60000,
  proxy_url   VARCHAR(255) NULL,
  balance_cents BIGINT NULL,                 -- 上游余额缓存（可选）
  last_tested_at DATETIME(3) NULL,
  last_error  VARCHAR(255) NULL,
  created_at  DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
  deleted_at  DATETIME(3) NULL,
  KEY idx_channels_status (status, priority)
) ENGINE=InnoDB;

-- 渠道-模型能力（路由索引的核心）
CREATE TABLE channel_abilities (
  id         BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
  channel_id BIGINT UNSIGNED NOT NULL,
  model_name VARCHAR(128) NOT NULL,
  enabled    TINYINT NOT NULL DEFAULT 1,
  UNIQUE KEY uk_ability (channel_id, model_name),
  KEY idx_ability_lookup (model_name, enabled, channel_id)
) ENGINE=InnoDB;

-- 模型目录（SEO 定价页数据源）
CREATE TABLE models (
  id          BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
  slug        VARCHAR(128) NOT NULL,       -- gpt-4o-mini
  display_name VARCHAR(128) NOT NULL,
  provider    VARCHAR(32) NOT NULL,
  modality    ENUM('text','image','audio','embedding','video','multimodal') NOT NULL,
  context_len INT NULL,
  max_output  INT NULL,
  description TEXT NULL,
  features    JSON NULL,                   -- ["vision","tools","json_mode","streaming"]
  is_public   TINYINT NOT NULL DEFAULT 1,  -- 是否进 SEO 目录
  seo_title   VARCHAR(160) NULL,
  seo_desc    VARCHAR(320) NULL,
  sort_order  INT NOT NULL DEFAULT 0,
  created_at  DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
  UNIQUE KEY uk_models_slug (slug)
) ENGINE=InnoDB;

-- 模型定价（分组 × 模型 × 阶梯）
CREATE TABLE model_pricing (
  id           BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
  model_slug   VARCHAR(128) NOT NULL,
  group_name   VARCHAR(32) NOT NULL,
  mode         ENUM('per_token','per_call','per_second','tiered') NOT NULL DEFAULT 'per_token',
  price_input  BIGINT NOT NULL DEFAULT 0,    -- 微元 / 1K tokens
  price_output BIGINT NOT NULL DEFAULT 0,
  price_cache_read  BIGINT NOT NULL DEFAULT 0,
  price_cache_write BIGINT NOT NULL DEFAULT 0,
  price_reasoning   BIGINT NOT NULL DEFAULT 0,
  price_per_call    BIGINT NOT NULL DEFAULT 0,
  tier_json    JSON NULL,                    -- [{from_tokens, price_input, price_output}]
  effective_from DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
  UNIQUE KEY uk_pricing (model_slug, group_name, effective_from)
) ENGINE=InnoDB;

-- 用量明细（分区；只由 worker 批量写入）
CREATE TABLE usage_logs (
  id            BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
  request_id    CHAR(26) NOT NULL,
  user_id       BIGINT UNSIGNED NOT NULL,
  token_id      BIGINT UNSIGNED NOT NULL,
  channel_id    BIGINT UNSIGNED NULL,
  model_slug    VARCHAR(128) NOT NULL,
  group_name    VARCHAR(32) NOT NULL,
  is_stream     TINYINT NOT NULL DEFAULT 0,
  prompt_tokens     INT NOT NULL DEFAULT 0,
  completion_tokens INT NOT NULL DEFAULT 0,
  cache_read_tokens INT NOT NULL DEFAULT 0,
  total_tokens      INT NOT NULL DEFAULT 0,
  cost_micro    BIGINT NOT NULL DEFAULT 0,
  upstream_cost_micro BIGINT NOT NULL DEFAULT 0,
  ratio_applied DECIMAL(8,4) NOT NULL DEFAULT 1,
  usage_estimated TINYINT NOT NULL DEFAULT 0,
  status_code   SMALLINT NOT NULL DEFAULT 200,
  error_code    VARCHAR(64) NULL,
  latency_ms    INT NOT NULL DEFAULT 0,
  ttft_ms       INT NOT NULL DEFAULT 0,
  upstream_ms   INT NOT NULL DEFAULT 0,
  client_ip     VARBINARY(16) NULL,
  created_at    DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
  PRIMARY KEY (id, created_at),
  KEY idx_usage_user_time (user_id, created_at),
  KEY idx_usage_token_time (token_id, created_at),
  KEY idx_usage_model_time (model_slug, created_at),
  KEY idx_usage_request (request_id)
) ENGINE=InnoDB
PARTITION BY RANGE COLUMNS(created_at) (
  PARTITION p202601 VALUES LESS THAN ('2026-02-01'),
  PARTITION p202602 VALUES LESS THAN ('2026-03-01'),
  PARTITION pmax    VALUES LESS THAN MAXVALUE
);

-- 小时聚合（看板用，worker 增量合并）
CREATE TABLE usage_hourly (
  id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
  bucket_hour DATETIME NOT NULL,
  user_id BIGINT UNSIGNED NOT NULL,
  model_slug VARCHAR(128) NOT NULL,
  requests BIGINT NOT NULL DEFAULT 0,
  prompt_tokens BIGINT NOT NULL DEFAULT 0,
  completion_tokens BIGINT NOT NULL DEFAULT 0,
  cost_micro BIGINT NOT NULL DEFAULT 0,
  errors BIGINT NOT NULL DEFAULT 0,
  UNIQUE KEY uk_hourly (bucket_hour, user_id, model_slug)
) ENGINE=InnoDB;

-- 预扣（幂等 + TTL 兜底）
CREATE TABLE quota_holds (
  id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
  hold_id CHAR(26) NOT NULL,
  user_id BIGINT UNSIGNED NOT NULL,
  token_id BIGINT UNSIGNED NOT NULL,
  amount_micro BIGINT NOT NULL,
  state ENUM('held','settled','released') NOT NULL DEFAULT 'held',
  expires_at DATETIME(3) NOT NULL,
  created_at DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
  UNIQUE KEY uk_holds (hold_id),
  KEY idx_holds_expire (state, expires_at)
) ENGINE=InnoDB;

-- 订单
CREATE TABLE orders (
  id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
  order_no VARCHAR(32) NOT NULL,             -- GH + yyyymmdd + 12 位随机
  user_id BIGINT UNSIGNED NOT NULL,
  kind ENUM('recharge','subscription','invoice_fee') NOT NULL DEFAULT 'recharge',
  amount_micro BIGINT NOT NULL,              -- 用户实付（含优惠后）
  credit_micro BIGINT NOT NULL,              -- 到账额度（可能含赠送，如 1:1.05）
  pay_method VARCHAR(32) NOT NULL,           -- alipay/wxpay/qqpay/usdt/manual/bank
  provider ENUM('epay','redemption','manual','bank') NOT NULL,
  provider_trade_no VARCHAR(64) NULL,
  status ENUM('created','pending','paid','closed','refunded','failed') NOT NULL DEFAULT 'created',
  client_ip VARCHAR(45) NULL,
  paid_at DATETIME(3) NULL,
  closed_at DATETIME(3) NULL,
  remark VARCHAR(255) NULL,
  raw_notify JSON NULL,
  created_at DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
  updated_at DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3) ON UPDATE CURRENT_TIMESTAMP(3),
  UNIQUE KEY uk_orders_no (order_no),
  UNIQUE KEY uk_orders_provider_trade (provider, provider_trade_no),
  KEY idx_orders_user (user_id, created_at),
  KEY idx_orders_status (status, created_at)
) ENGINE=InnoDB;

-- 卡密
CREATE TABLE redemptions (
  id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
  code_hash CHAR(64) NOT NULL,
  code_prefix VARCHAR(12) NOT NULL,
  batch_no VARCHAR(32) NOT NULL,
  credit_micro BIGINT NOT NULL,
  status ENUM('unused','used','disabled','expired') NOT NULL DEFAULT 'unused',
  used_by BIGINT UNSIGNED NULL,
  used_at DATETIME(3) NULL,
  expires_at DATETIME(3) NULL,
  created_by BIGINT UNSIGNED NULL,
  created_at DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
  UNIQUE KEY uk_redeem_hash (code_hash),
  KEY idx_redeem_batch (batch_no, status)
) ENGINE=InnoDB;

-- 佣金（两级）/ 提现 / 发票
CREATE TABLE commissions (
  id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
  user_id BIGINT UNSIGNED NOT NULL,          -- 受益人
  from_user_id BIGINT UNSIGNED NOT NULL,     -- 被推荐人
  order_id BIGINT UNSIGNED NOT NULL,
  level TINYINT NOT NULL,                    -- 1 或 2
  amount_micro BIGINT NOT NULL,
  state ENUM('pending','settled','reversed') NOT NULL DEFAULT 'pending',
  settled_at DATETIME(3) NULL,
  created_at DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
  UNIQUE KEY uk_comm (order_id, user_id, level)
) ENGINE=InnoDB;

CREATE TABLE withdrawals (
  id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
  user_id BIGINT UNSIGNED NOT NULL,
  amount_micro BIGINT NOT NULL,
  method VARCHAR(32) NOT NULL,
  account_info JSON NOT NULL,
  status ENUM('applied','approved','rejected','paid') NOT NULL DEFAULT 'applied',
  reviewer_id BIGINT UNSIGNED NULL,
  reviewed_at DATETIME(3) NULL,
  created_at DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3)
) ENGINE=InnoDB;

CREATE TABLE invoices (
  id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
  user_id BIGINT UNSIGNED NOT NULL,
  order_ids JSON NOT NULL,
  title_type ENUM('personal','company') NOT NULL,
  title VARCHAR(191) NOT NULL,
  tax_no VARCHAR(64) NULL,
  amount_micro BIGINT NOT NULL,
  email VARCHAR(191) NOT NULL,
  status ENUM('applied','issuing','issued','rejected') NOT NULL DEFAULT 'applied',
  file_url VARCHAR(255) NULL,
  created_at DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3)
) ENGINE=InnoDB;

-- 配置 / 审计 / 通知 / 回调幂等
CREATE TABLE settings (k VARCHAR(191) PRIMARY KEY, v JSON NOT NULL, updated_at DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3) ON UPDATE CURRENT_TIMESTAMP(3));
CREATE TABLE audit_logs (id BIGINT UNSIGNED AUTO_INCREMENT PRIMARY KEY, actor_id BIGINT UNSIGNED NULL, action VARCHAR(64) NOT NULL, target VARCHAR(191) NULL, ip VARCHAR(45) NULL, detail JSON NULL, created_at DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3), KEY idx_audit_time (created_at));
CREATE TABLE notifications (id BIGINT UNSIGNED AUTO_INCREMENT PRIMARY KEY, user_id BIGINT UNSIGNED NULL, channel ENUM('inbox','email','webhook') NOT NULL, title VARCHAR(191), body TEXT, read_at DATETIME(3) NULL, created_at DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3));
CREATE TABLE idempotency_keys (k VARCHAR(191) PRIMARY KEY, scope VARCHAR(32) NOT NULL, result JSON NULL, created_at DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3), KEY idx_idem_time (created_at));
```

### 6.3 索引与容量策略

- 热路径读全部走 Redis，MySQL 只承担写入与后台查询，因此索引按后台筛选场景设计（见上表）。
- `usage_logs` 单月预估 2000 万行（5000 并发 × 平均），分区裁剪使后台查询只扫 1-2 个分区。
- `usage_logs` 不建二级索引过多（每增索引写入放大 2 倍），只保留 4 个必要索引。
- 连接池：`max_open_conns=64`、`max_idle=32`、`conn_max_lifetime=30m`；worker 独立池（32）。
- 慢查询阈值 200ms，`performance_schema` 常驻。

---

## 7. 核心链路设计

### 7.1 请求转发链路（数据面，热路径）

```
Client
  │ POST /v1/chat/completions  (Authorization: Bearer sk-xxx)
  ▼
[1] 接入层：Caddy（TLS/H2）→ gateway
[2] 请求识别：路径→协议族(openai/anthropic/gemini)、是否流式、模型名
[3] 鉴权（<1ms，热路径无 MySQL）
     - 取 key_prefix 命中本地 LRU(10k, TTL 30s) → 未命中查 Redis → 未命中查 MySQL 并回填
     - 校验：状态/过期/IP 白名单/模型白名单/令牌额度
     - 挂载 AuthCtx{user, token, group, ratio} 到 request context
[4] 限额与限流（本地漏桶 + Redis 令牌桶双层）
     - 令牌 QPS、用户 QPS、分组 RPM/TPM、全局并发信号量（channel.max_conns）
     - 多机语义（`runtime.mode=cluster`）：所有计数都在 Redis 原子脚本里做，本地桶只作为 Redis 抖动时的降级（阈值放宽 2× 并在响应头标记降级态）；跨实例超发误差 < 2%
     - 边缘粗限流（CDN/WAF）+ 网关细限流叠加：边缘负责挡洪水，网关负责商业额度
[5] 额度预扣 quota.Reserve
     - 预估 max_tokens（客户端给的或模型默认上限）→ 预扣额 = 预估输入 + 预估输出 计价 × 倍率
     - Redis HINCRBY 原子预扣 + 写 quota_holds（异步批写）；余额不足→402
[6] 路由选渠道 routing.Pick(model, group)
     - Redis 中维护 model → []ability 的有序列表（priority desc, weight 加权随机）
     - 过滤：status=1、熔断未开、并发未满、分组匹配
[7] 上游转发 upstream.Forward
     - 组装上游请求（协议改写：模型别名、参数白名单、max_tokens 归一、多模态映射）
     - http.Client 复用连接池（每渠道独立 Transport，MaxIdleConnsPerHost=256）
[8] 响应处理
     - 非流式：读 body（限 32MB）→ 提取 usage → 结算 → 写回
     - 流式：逐 event 解析 → 立即 Flush 给客户端 → 同时旁路扫描 usage（message_delta/最后的 chunk）
     - 上游 5xx/429/超时 → 在预算内重试下一个渠道（默认最多 2 次，流式仅在首字节前重试）
[9] 结算 quota.Settle(actual) → 差额退回；失败 Release
[10] 异步产出：usage 事件推入 Redis Stream（不阻塞响应），worker 批量落库
[11] 响应头回填：X-Request-Id、X-GateHub-Channel、X-GateHub-Cost、X-RateLimit-*
```

**关键设计点**

- 响应返回与计量解耦：客户端拿到 `[DONE]` 后立即结束，计量走异步；计量失败有对账任务兜底（Redis Stream 未 ACK 重投）。
- 客户端断开（context canceled）也要结算：ssE 转发协程捕获 write error → 中断上游 → 用已解析的部分 usage 或估算结算。
- 上游 usage 优先级：上游返回 > 本地分词估算（`usage_estimated=1`，用于对账时标注）。
- 预留心跳：预扣记录 TTL 5 分钟，超时由 worker 扫描释放（防进程崩溃泄漏额度）。

### 7.2 计费算法

```
cost = ceil( (prompt_tokens - cache_read) * price_input / 1000
           + cache_read * price_cache_read / 1000
           + completion_tokens * price_output / 1000
           + reasoning_tokens * price_reasoning / 1000
           + per_call ) × group_ratio × model_ratio × time_ratio
```

- 所有价格查询命中本地 LRU（价格表版本号 `pricing:v{n}`，后台改价后 `INCR` 版本并广播（Redis Pub/Sub）→ 各实例重载）。
- 阶梯价（`mode=tiered`）：按月累计 token 选择档位，档位索引由 `usage_monthly` 聚合表提供并缓存。
- 显示与结算分离：内部微元 → 前端以「元」两位小数展示（进位规则：向上取整到 0.0001 元）。
- 退款/失败：4xx 客户端错误不收费（可配置），5xx 上游错误不收费；已预扣则 Release。

### 7.3 异步与队列

| 队列 | 载体 | 内容 | 消费策略 |
|---|---|---|---|
| `usage` | Redis Stream `stream:usage` | 计量事件（~300B JSON） | 每实例 2 消费者，每 200ms 或 500 条批量 `INSERT ... VALUES` 多值；XACK 在写库成功后 |
| `usage_agg` | 内存聚合 + 定时任务 | 小时聚合 | 每 60s 把内存 Map 批量 upsert 到 `usage_hourly` |
| `order` | asynq `critical` | 支付回调入账、关单、卡密生成 | 10 并发，指数退避重试 5 次 |
| `notify` | asynq `default` | 邮件/Webhook 通知 | 5 并发 |
| `reconcile` | asynq `low`（cron） | 每小时对账（Redis 预扣 vs DB 明细）、每日归档分区 | 单实例持锁 |
| `health` | asynq `low`（cron） | 渠道探测（/models、1-token ping），失败计数触发熔断 | |

- Stream 消费者组 `gatehub`，`XADD MAXLEN ~ 1M`；积压超阈值（lag > 50k）自动降低采样明细（仅保留聚合），保证不雪崩。
- **多机语义**：`consumers_per_instance=2`，消费者名 `{instance_id}-{n}`；写入按 `user_id % shards` 分片到多个 Stream（`stream:usage:{0..7}`），同一用户的明细顺序由分片保证；`XPENDING` 超 5 分钟的条目由后台 `XAUTOCLAIM` 接管，保证副本崩溃不丢事件。
- **Redis 不可用**：计量事件先写本地磁盘 spill（`spill_dir`，上限 2GB），恢复后回灌；超过上限则丢弃**非关键**明细（保留聚合与失败请求），并打 `usage_dropped_total` 计数告警。
- 全部 IO 采用 `context` 超时；worker 优雅退出（先停消费、flush 缓冲、XACK）。
- 空跑时零 CPU：批量 sink 用 `time.Ticker` + 条件变量，不使用忙轮询。

### 7.4 渠道路由与容错

- 匹配顺序：`model_slug` 精确 → 别名表 → 通配（`gpt-4o-*`）→ 回退默认渠道组。
- 排序：`priority DESC`，同级按 `weight` 加权随机（平滑加权轮询），保证负载均衡且避免固定打到同一渠道。
- 健康度：滑动窗口（最近 50 次）计算错误率与 P95 延迟；错误率 > 50% 或连续 5 次失败 → 熔断 60s（指数递增至 600s），成功后恢复。状态存 Redis（`circuit:{channel}`），跨实例一致。
- 重试策略：仅在「未向客户端写出任何字节」时重试；可重试错误码：`429/500/502/503/504/连接错误/上游超时`；不可重试：`400/401/403/404/422`（直接透传）。
- 粘性会话：请求带 `X-Session-Id` 或 tools 多轮场景，30 分钟内优先复用上次渠道（保证缓存命中与上下文一致）。
- 渠道级参数：`timeout_ms`、`max_conns`、`proxy_url`、`extra_headers`（JSON）、`param_override`（JSON，用于强制 `stream_options.include_usage=true` 等）。

### 7.5 上游适配器

统一接口：

```go
type Adapter interface {
    Name() string
    BuildRequest(ctx context.Context, req *CanonicalRequest) (*http.Request, error)
    ParseResponse(ctx context.Context, resp *http.Response) (*CanonicalResponse, error)
    StreamParser() sse.EventHandler            // 逐事件回调（含 usage 增量）
    ListModels(ctx context.Context) ([]ModelInfo, error)
    MapError(status int, body []byte) *GatewayError
    Test(ctx context.Context) error             // 健康探测
}
```

- `CanonicalRequest` 内部统一为 OpenAI 语义（messages/tools/response_format/stream/max_tokens…），各适配器做映射：
  - `anthropic`：`system` 提取、`max_tokens` 必填、`tools` → `tool_use`、`/v1/messages` 入口互转、SSE `message_delta` 取 `output_tokens`。
  - `gemini`：`/v1beta/models/{model}:generateContent|streamGenerateContent`、`contents[]` ↔ `messages`、`usageMetadata`。
  - `azure`：`api-version` 拼装、`deployment` 名映射、`api-key` 头。
  - `custom`：可配置路径模板、鉴权头名、响应字段映射（JSONPath 式），用于接入野生产商。
- 错误统一为 `GatewayError{HTTPStatus, Code, Type, Message, Retryable, UpstreamRaw}`，对外输出 OpenAI 风格错误体，同时保留 `X-GateHub-Error-Code`。
- 流式 SSE 解析器要求：不整包缓冲、行内 `\r\n` 兼容、`data:` 跨包拼接、`[DONE]` 识别、单 event 上限 1MB、超限转估算。

---

## 8. 对外 API 设计

### 8.1 兼容层（数据面）

| 方法 | 路径 | 说明 |
|---|---|---|
| POST | `/v1/chat/completions` | 主入口，stream/non-stream |
| POST | `/v1/responses` | OpenAI Responses 语义（转 canonical） |
| POST | `/v1/completions` | 兼容旧版 |
| POST | `/v1/embeddings` | |
| POST | `/v1/images/generations` | 按次计费 |
| POST | `/v1/audio/speech`、`/v1/audio/transcriptions` | |
| POST | `/v1/messages` | Anthropic 原生入口（x-api-key 鉴权也接受） |
| POST | `/v1beta/models/{model}:generateContent` | Gemini 原生入口 |
| GET | `/v1/models` | 返回可用模型（按令牌权限过滤） |
| GET | `/v1/models/{model}` | |
| GET | `/healthz`、`/readyz`、`/metrics` | |

鉴权：`Authorization: Bearer <key>`（同时兼容 `x-api-key`、`?key=`）。CORS 可配置（默认允许 `*` 但仅对 `/v1/*` GET，写请求限制来源，见 16 节）。

### 8.2 管理 API（控制面，`/api/v1/...`，JWT + RBAC）

- Auth：`POST /auth/register`、`/auth/login`、`/auth/refresh`、`/auth/logout`、`/auth/oauth/{provider}/callback`、`POST /auth/forgot`、`/auth/reset`
- 用户：`GET/PATCH /user/me`、`POST /user/password`、`GET /user/dashboard`（用量卡片/趋势）
- 令牌：`GET/POST /tokens`、`PATCH/DELETE /tokens/{id}`、`POST /tokens/{id}/rotate`
- 计费：`GET /usage/logs`（分页+筛选）、`GET /usage/summary`、`GET /pricing`
- 充值：`GET /orders`、`POST /orders`（创建充值单，返回支付跳转 URL）、`GET /orders/{no}`、`POST /orders/{no}/cancel`、`POST /redemptions/redeem`
- 分销：`GET /affiliate/summary`、`GET /affiliate/commissions`、`POST /withdrawals`、`GET /withdrawals`
- 发票：`POST /invoices`、`GET /invoices`
- 通知：`GET /notifications`、`POST /notifications/read`
- 管理端：`/admin/users`、`/admin/channels`、`/admin/models`、`/admin/pricing`、`/admin/orders`、`/admin/redemptions`、`/admin/withdrawals`、`/admin/invoices`、`/admin/logs`、`/admin/settings`、`/admin/stats`、`/admin/channels/{id}/test`

契约以 `api/openapi.yaml` 为唯一真源，CI 生成 TS 客户端（`openapi-typescript`）供 Nuxt 使用，避免手写类型漂移。

---

## 9. 商业化功能细则

### 9.1 易支付（彩虹易支付标准）

- 配置项：`epay_url`（如 `https://pay.example.com`）、`pid`、`key`（MD5 密钥）或 `platform_public_key`（RSA）、`sign_type`（MD5/RSA）、`notify_url`（`https://{domain}/api/v1/pay/epay/notify`）、`return_url`（`https://{domain}/console/recharge?no=...`）。
- 下单（GET 跳转 + POST API 双模式，默认 POST API `api.php?act=submit`）：
  ```
  money=10.00&name=额度充值-100点&notify_url=...&pid=1000&return_url=...
  &out_trade_no=GH20261215AB12CD34&sitename=GateHub&type=alipay&sign=<签名>&sign_type=MD5
  ```
- 签名（MD5）：参数剔除 `sign`、`sign_type` 与空值 → 按 key ASCII 升序拼 `a=1&b=2` → 末尾直拼 `KEY` → 小写 MD5。RSA：同样串用商户私钥 SHA1withRSA 签名，回调用平台公钥验签。
- 回调处理：验签 → 校验 `pid`、`trade_status == TRADE_SUCCESS`、`money` 与订单 `amount_micro` 一致（分/元换算严格比对）→ 幂等入账（唯一索引 + 状态机 `created/pending → paid`）。
- 主动查单兜底：`api.php?act=order&pid=&key=&out_trade_no=`，由 `reconcile` 每 2 分钟扫描 10 分钟内 `pending` 订单。
- 关单：15 分钟未支付自动 `closed`（asynq 延迟任务）；已关单再收到成功回调 → 允许补入账并记录告警（防漏单）。
- 退款：v1 只做后台人工退款（记录 `refund` 流水、扣回额度、状态 `refunded`），不做自动 API 退款。
- 安全：回调接口限流（IP + 订单号）、原始报文存 `orders.raw_notify` 便于对账、拒绝金额不一致（记 `failed` + 审计）。

### 9.2 充值卡/兑换码

- 后台批量生成：`POST /admin/redemptions/batch {count, credit, batch_no, expires_at}` → 生成 24 位 `GH-XXXX-XXXX-XXXX`，仅存 `sha256`，导出 CSV（一次性下载，落审计）。
- 用户兑换：`POST /redemptions/redeem {code}` → 行级锁 `SELECT ... FOR UPDATE` → 置 `used` → 加额度 → 记 `quota_change` 流水。
- 约束：不可叠加自身邀请返佣；批量作废/禁用支持；过期任务每 10 分钟扫描。

### 9.3 分销与返佣（两级）

- 用户唯一 `invite_code`；注册时可填 `aff_code`（或链接 `?aff=`cookie 30 天）。
- 返佣规则（可在设置中配置）：一级 `aff_ratio_1`（默认 8%）、二级 `aff_ratio_2`（默认 2%），按**实付金额**计算，佣金进入「待结算」。
- 结算：订单 `paid` 后 7 天自动转为 `settled`（可配置冷却期，防退款套利）；期间退款则 `reversed`。
- 提现：用户申请 → 后台审批 → 记录打款凭证 → `paid`；单笔最低额与手续费可配置。
- 反作弊：同 IP/设备注册、同支付账号自买自返、短时大量小额充值 → 进入人工审核队列。

### 9.4 套餐与订阅（P2，结构预留）

- `plans` 表：`{name, price, period_days, credit_quota, rpm/tpm 提升, 模型白名单}`；订阅生效时提升分组倍率与限额，到期降级。v1 先以「充值送额」+ 分组实现，不用订阅表。

### 9.5 发票 / 对公转账

- 发票：用户勾选已支付订单（≥ 100 元）→ 提交抬头/税号 → 后台「开具中 → 已开具」上传 PDF/图片 → 邮件通知。
- 对公转账：用户提交申请（金额 + 汇款凭证）→ 后台核对流水 → 手动入账（生成 `manual` 订单，`status=paid`）；全程审计。

---

## 10. 管理后台功能清单

| 模块 | 功能 |
|---|---|
| 仪表盘 | 今日请求/Token/收入、渠道健康、错误 Top、实时 QPS 曲线（SSE 推送） |
| 用户 | 列表/搜索/封禁/改分组/改额度/重置密码/查看明细/模拟登录 |
| 令牌 | 全局令牌列表、强制禁用、异常使用（短时高并发、异地 IP）标记 |
| 渠道 | CRUD、批量导入（文本一键导入 new-api 格式）、测试连通性、余额查询、权重/优先级、模型同步 |
| 模型/定价 | 模型目录（SEO 字段）、分组定价、倍率、阶梯、批量调价（CSV）、价格变更历史 |
| 订单 | 筛选/导出、手动补单、退款、异常回调排查（raw_notify 查看） |
| 卡密 | 批量生成/导出/作废/使用记录 |
| 分销 | 佣金流水、提现审批、异常检测 |
| 发票/对公 | 审批、附件上传、批量导出 |
| 日志 | 请求明细（按 request_id 全链路检索）、错误日志、审计日志 |
| 设置 | 站点信息、注册开关与邮箱验证、易支付参数、返佣比例、限流默认值、公告、SMTP、SEO 默认值 |
| 系统 | 版本/升级提示、迁移状态、队列积压、Redis/MySQL 健康、缓存清理 |

权限：`root`（全权）> `admin`（不含密钥查看、不含设置修改）> `user`。敏感操作（改密钥、改定价、退款）双人确认可选 + 审计留痕。

---

## 11. 前端设计系统（扁平极简 · 多色调 · 现代）

### 11.1 设计原则

1. **扁平**：不用拟物与重阴影。层级靠 `1px 边框 + 背景色阶 + 字重` 表达，唯一允许的阴影是浮层（弹窗/下拉）的 `shadow-lg`。
2. **极简**：单屏单一主行动（Primary Action），信息密度靠留白与灰度分层，装饰性元素为零。
3. **多色调**：中性灰为骨架，主色仅用于交互与数据强调；功能键用「语义色板」区分模块（渠道/模型/订单/分销各有一色），形成可识别的色彩语言而不花哨。
4. **现代**：8pt 网格、10px 圆角、等宽数字（tabular-nums）展示金额与延迟、微动效 120–200ms。

### 11.2 Design Tokens（CSS 变量 + Tailwind v4 `@theme`）

```css
:root {
  /* 中性骨架（浅色） */
  --bg: #fbfbfc;        --surface: #ffffff;   --surface-2: #f4f5f7;
  --border: #e6e8ec;    --border-strong: #d3d7de;
  --text: #101114;      --text-2: #5b6270;    --text-3: #8b92a0;
  /* 主色（交互） */
  --primary: #4f46e5;   --primary-hover: #4338ca; --primary-soft: #eef0ff;
  /* 多色调语义板：模块识别色 */
  --tone-cyan: #0ea5b7;   --tone-cyan-soft: #e6f7fa;
  --tone-violet: #7c5cfc; --tone-violet-soft: #f0ecff;
  --tone-amber: #d97706;  --tone-amber-soft: #fdf4e3;
  --tone-emerald: #0f9d63;--tone-emerald-soft: #e7f7ef;
  --tone-rose: #e11d48;   --tone-rose-soft: #fdeaee;
  /* 状态 */
  --ok: #0f9d63; --warn: #d97706; --danger: #e11d48; --info: #4f46e5;
  /* 尺度 */
  --radius: 10px; --radius-sm: 6px; --radius-lg: 16px;
  --space-1: 4px; --space-2: 8px; --space-3: 12px; --space-4: 16px;
  --space-5: 24px; --space-6: 32px; --space-7: 48px; --space-8: 64px;
  --font-ui: 'InterVariable', 'Noto Sans SC', system-ui, sans-serif;
  --font-mono: 'JetBrains Mono', ui-monospace, monospace;
  --shadow-overlay: 0 8px 24px -8px rgb(16 17 20 / 0.16);
}
.dark {
  --bg: #0b0c0f; --surface: #111318; --surface-2: #171a20;
  --border: #23262e; --border-strong: #313640;
  --text: #f2f3f5; --text-2: #a3a9b6; --text-3: #6d7481;
  --primary: #6d67f0; --primary-soft: #1b1c33;
  --tone-cyan-soft: #0c2a2f; --tone-violet-soft: #1d1a33;
  --tone-amber-soft: #2b2110; --tone-emerald-soft: #0d2419; --tone-rose-soft: #2c1119;
}
```

- 字号阶梯：`12 / 13 / 14 / 16 / 20 / 24 / 32 / 44`（正文 14，营销页正文 16，H1 clamp 36–56）。
- 数字一律 `font-variant-numeric: tabular-nums`，金额右对齐，延迟用等宽。
- 深色模式：跟随系统 + 手动切换（存 cookie，SSR 首屏无闪烁：`useHead` 注入 class）。
- 组件规范：按钮（solid/outline/ghost，高度 32/36/40）、输入（48px 触控友好、错误态左侧 3px 语义色条）、表格（斑马纹关闭，行 hover `surface-2`，粘性表头）、标签（语义色 soft 底 + 同色文字，圆角 6px）、图表统一用 tone 色板并降低饱和度 15%。
- 无自定义滚动条装饰、无渐变背景（唯一例外：营销页 hero 的极淡径向光晕，2 处以内）。

### 11.3 页面结构（Nuxt）

| 路由 | 渲染 | 说明 |
|---|---|---|
| `/` | prerender | 营销首页：价值主张、模型覆盖、价格速览、CTA、客户评价、FAQ |
| `/pricing` | prerender + 每日 ISR | 分组价格表（由 API 构建时拉取），含对比表与计费说明 |
| `/models` | ISR(swr 600) | 模型目录，可搜索/筛选（hydration 后客户端过滤） |
| `/models/[slug]` | ISR(swr 3600) | 单模型 SEO 落地页：价格、上下文、能力、代码示例、FAQ（结构化数据） |
| `/docs/**` | prerender | `@nuxt/content` 文档：快速开始、SDK 对接、错误码、计费规则 |
| `/blog/**`、`/changelog` | prerender | 内容营销与更新日志 |
| `/login`、`/register` | CSR | 登录注册（含邀请码） |
| `/console/**` | CSR + `noindex` | 仪表盘、令牌、充值、用量、分销、发票、设置 |
| `/admin/**` | CSR + `noindex` + 角色守卫 | 管理后台 |
| `/legal/{terms,privacy,refund,aup}` | prerender | 商业站点必需法律页 |

导航：顶部极简（Logo + 产品/价格/文档/状态 + 登录/控制台），控制台用左侧 240px 侧栏 + 顶部面包屑，移动端折叠为抽屉。

---

## 12. 性能与并发优化清单（Go 侧）

**进程与内存**
- `GOMAXPROCS` 默认；`GOMEMLIMIT` = 容器/机器内存 80%（`debug.SetMemoryLimit`）。
- 启动时预热：连接池、价格表、令牌 LRU（避免冷启动抖动）。

**HTTP 层**
- 单 `http.Server`，关闭不必要的中间件（热路径只挂 middleware：recover → requestid → auth → ratelimit），管理路由独立 mux。
- `ReadHeaderTimeout=10s`、`IdleTimeout=90s`、`MaxHeaderBytes=1MB`；请求体上限按端点（chat 8MB，图片/音频 64MB 走流式解析）。
- 上游 `Transport`：`MaxIdleConns=0(无限)`、`MaxIdleConnsPerHost=256`、`IdleConnTimeout=90s`、`ForceAttemptHTTP2=true`、`DialContext` 超时 5s；每渠道可配 `proxy_url`。
- 响应写出使用 `bufio.Writer`（4KB）+ `http.Flusher`；SSE 关闭压缩（`Cache-Control: no-transform`）避免代理缓冲。
- 反代侧（Caddy）：`flush_interval -1`、关闭 `encode` 对 `/v1/*` 的 gzip。

**数据解析**
- `sonic` 用于请求/响应 JSON；流式 chunk 解析用预分配结构体 + `sync.Pool` 复用。
- 大文件（音视频）使用 `io.Copy` 直通，不进内存。
- SSE 行解析器零分配：状态机 + 固定 buffer，避免 `strings.Split`。

**并发控制**
- 每渠道并发信号量（Redis + 本地双计数），超限请求选择下一渠道而非排队。
- 全局在途请求上限（`--max-inflight`），超限返回 429（带 `Retry-After`），防止 OOM。
- 所有阻塞点带 `context` 超时；goroutine 泄漏检测（测试期 `goleak`）。

**MySQL**
- 计量批量写，单批 500 行 / 200ms；worker 池化；`innodb_flush_log_at_trx_commit=2`（数据面可承受）+ binlog 保证 RPO。
- 后台查询强制走只读连接 + 限制单次扫描分区数；导出走异步任务生成文件。

**Redis**
- Pipeline 批量（令牌回填、价格读）；所有 key 带 TTL；避免大 key（令牌黑名单用 SET 分片）。
- 限流用单脚本（`EVALSHA` 缓存）返回 `{allowed, remaining, resetAt}`。

**CDN/前端**
- 静态资源 `immutable, max-age=31536000`（内容哈希）；HTML `s-maxage` 按路由；字体子集化 + `font-display: swap`（自托管，避免第三方 RTT）。
- 首屏 JS 预算 ≤ 120KB gzip；控制台按路由分包；ECharts 动态 import。

**压测验收**
- `k6` 场景（单机）：① 3000 QPS 短请求（mock 上游 30ms）；② 5000 并发 SSE（mock 上游每秒 20 token）；③ 混合 1:3；④ 长稳 2 小时。
- 通过标准（单机）：无 5xx（除 mock 注入）、P99 附加延迟 ≤ 15ms、内存稳态波动 < 10%、无 goroutine 增长、MySQL 写入延迟 < 20ms。
- 多机场景：2 / 4 / 8 副本同一压测脚本，测线性度（吞吐 / 副本数 ≥ 85% 基线）；验证跨实例令牌 QPS 一致（同一令牌 100 QPS 限额，8 副本并发打 → 实测 ≤ 102 QPS）；验证渠道全局并发信号量不超卖；验证预扣与结算跨实例不丢不重（对账差异为 0）。
- CDN 场景：静态页命中率 ≥ 98%、回源 5xx = 0、HTML 边缘 TTFB ≤ 80ms、经 CDN 的 SSE 首字节附加 ≤ 30ms 且逐块到达无攒批（用 `curl -N --trace-time` 打在 CDN 边缘域名上验收）。
- 故障演练：随机 `kill -9` 一个副本（在途请求错误率 < 0.5%，LB 30s 内剔除）；Redis 主从切换（降级态生效、无重复扣费）；MySQL 只读闪断（计量缓冲、恢复后 flush）；CDN 回源 502 时 DNS 切直连（降级开关）。

---

## 13. SEO 方案

### 13.1 渲染策略

- 营销/定价/文档：构建期 prerender（`nitro.prerender.routes` + crawler），产物由 Caddy 直出或推 CDN，零 Node 参与。
- `/models`、`/models/[slug]`：`routeRules: { swr: 600 / 3600 }`（Nitro ISR），后台改价后调用内部 revalidate webhook（`POST /__revalidate?paths=...`）即时刷新，避免过期价格。
- 控制台/管理：CSR + `X-Robots-Tag: noindex, nofollow`（Caddy/CDN 对 `/console/*`、`/admin/*` 直接加响应头）。
- 兜底：SSR 失败时返回预渲染的 SPA fallback（不 5xx），保证可用性不拖累收录。
- **兼容双形态（见 3.4）**：`static` preset 下 `/models/*` 改为构建时快照 + 定时重建（默认 30 分钟）+ 发布后 CDN purge；页面组件不感知 preset，仅 `routeRules` 与构建命令不同。SEO 效果差异仅在「改价后多久更新」，以「价格更新时间」字段显式展示，避免客诉。

### 13.2 技术项清单

- `sitemap.xml`（动态：`/sitemap-models.xml` 和 `/sitemap-pages.xml`，由 Nitro 从 API 生成，含 `lastmod`）。
- `robots.txt`：允许营销与模型页，`Disallow: /console /admin /api`；声明 sitemap。
- Canonical（每页自指）、`hreflang`（zh-CN / en / x-default）、Open Graph + Twitter Card、动态 OG 图（`/__og/{slug}.png` 用 satori 渲染，缓存 24h）。
- 结构化数据：`Organization`、`WebSite`(SearchAction)、`Product`+`AggregateOffer`（模型页价格）、`BreadcrumbList`、`FAQPage`（定价 FAQ）、`SoftwareApplication`（首页）。
- 内链：模型页互相「相关模型」；文档链到模型页；定价页链到分组说明。
- 内容 SEO：每个模型页必须有独立 title（`{模型} API 价格与接入 - GateHub`）、120–180 字描述、价格表、可用性参数、3 段代码示例（curl/node/python）、2–4 条 FAQ。由后台字段 `seo_title/seo_desc` + 模板兜底生成，程序化 SEO 但不重复内容（描述含真实价格与上下文长度）。
- Core Web Vitals 预算：LCP < 1.8s（首屏 hero 文本非图片）、CLS < 0.05、INP < 200ms、TTFB < 300ms（静态）。
- 监测：`/admin/seo` 展示索引覆盖率、sitemap 提交状态（可选 Google/Bing Indexing API）、404/软 404 报告、CWV 采样。

---

## 14. 安全设计

| 面 | 措施 |
|---|---|
| 令牌 | 仅存 `sha256(pepper‖key)`，前缀可识别；创建后一次性展示；支持轮换（旧 key 保留可配宽限期） |
| 用户口令 | Argon2id（64MB, t=3, p=4）；登录失败计数 + 验证码 + IP 慢速哈希 |
| 上游密钥 | AES-256-GCM；`master_key` 从 `/etc/gatehub/master.key`（0600）或 env；管理端只显示 `sk-****abcd`；查看/复制需二次鉴权 + 审计 |
| 会话 | JWT（访问 15min）+ 刷新令牌（HttpOnly, SameSite=Lax, 7d, 轮换检测盗用）；CSRF 双提交 |
| 回调 | 验签 + 金额校验 + 幂等键 + 限流 + 原始报文留档 |
| 防重放 | 管理 API 敏感写操作需 `Idempotency-Key`；签名请求含 `timestamp+nonce`，Redis 5 分钟去重 |
| 传输 | 全站 HTTPS（Caddy 自动证书）、HSTS 1 年、HTTP/2；仅监听 127.0.0.1 的网关端口 |
| 注入/越权 | sqlc 参数化；RBAC 中间件 + 对象级校验（用户只能访问自己的 token/order/usage） |
| 滥用防护 | 注册限流（IP/邮箱域）、邮箱验证/邀请制开关、异常消费告警（单 token 单小时超阈值）、模型白名单、IP 白名单 |
| 内容安全 | 可选上游审查通道（fail-open）+ 敏感词拦截（仅对公开注册场景启用） |
| 合规 | 用户可导出/删除数据（GDPR 式接口）、日志脱敏（不记录 prompt 明文，默认仅记录 token 数与哈希）、审计日志不可改（禁止 UPDATE/DELETE 权限） |
| 部署加固 | systemd：`NoNewPrivileges=yes`、`ProtectSystem=strict`、`ProtectHome=yes`、`PrivateTmp=yes`、`RestrictAddressFamilies`、`LimitNOFILE=65535`、`MemoryMax` 可配、`StateDirectory=gatehub` |
| 依赖 | `govulncheck` + `npm audit` 进 CI；SBOM（syft）+ 镜像签名（可选 cosign） |

> 下表为总览；多机与 CDN 场景下的具体控制项见 14.1–14.10，全部标注默认值与验证方式。原则：**默认拒绝、最小权限、失败关闭（fail-closed）**，任何降级必须在日志与指标中显式可见。

### 14.1 威胁模型（先定对手，再定控制）

| 资产 | 对手 | 攻击路径 | 一号控制 |
|---|---|---|---|
| 用户额度/资金（订单、返佣、卡密） | 薅羊毛、刷单团伙、内部滥用 | 伪造回调、并发兑换、退款套利、自买自返 | 验签+金额校验+幂等唯一键+冷却期+人工审核 |
| API Key（`sk-*`） | 撞库、日志泄露、前端误提交 | 泄露 key 白嫖、撞库爆破、代理转发滥用 | 哈希存储、前缀+限流、异常自动熔断、泄露扫描 |
| 上游渠道密钥（真金白银） | 内部人员、服务器被入侵 | 后台越权读密钥、配置文件外泄、备份泄露 | AES-GCM 加密+二次鉴权+配置 0600+备份加密+审计 |
| 全站可用性 | DDoS、CC 攻击、恶意刷量 | 打爆源站、耗尽连接、SSE 长连接堆积 | CDN/WAF 边缘清洗、全局在途上限、单 IP/单用户连接上限 |
| 用户数据（邮箱、IP、用量） | 爬虫、越权访问 | 遍历 ID、IDOR、导出接口滥用 | 对象级鉴权、不可枚举 UUID、导出限流与审计 |
| 源站 IP | 绕过 CDN 直接攻击 | 扫描发现源站、证书透明度日志泄露 | 回源域名+防火墙白名单+mTLS/Origin Pull、无直连 DNS 记录 |

### 14.2 身份与凭据（默认开启）

- 口令：Argon2id（`m=64MiB, t=3, p=4`，salt 16B）；禁止明文/弱口令；注册时做常见弱口令字典校验（本地 10 万条）。
- 登录：失败计数（用户 5 次/15min、IP 20 次/15min）→ 图形验证码 → 滑动窗口封禁；成功后重置计数；登录通知邮件（异地/新设备）。
- 令牌（API Key）：格式 `sk-` + 40 位 base62；库中仅 `sha256(pepper‖key)` + `key_prefix`（前 8 位）；创建/轮换后仅显示一次；支持 `key_version` 轮换（旧版本可设 72h 宽限）。
- 令牌安全：`X-GateHub-Key-Age` 响应头提示过期；后台可配置「令牌最长期限 90 天」；检测到同 key 在 10 分钟内出现 ≥ 5 个不相关 /24 网段 → 自动告警并可选自动禁用。
- 会话：JWT（HS256/ES256，15min）+ 刷新令牌（不透明串，HttpOnly+Secure+SameSite=Lax，7d，使用即轮换，检测重放→全端下线）；`jti` 黑名单存 Redis（TTL=剩余有效期）。
- 2FA：TOTP（RFC6238），`admin`/`root` 强制，普通用户可选；恢复码一次性；`root` 另需操作口令（敏感操作二次确认）。**step-up 规则（D-15）**：提现申请、修改密码/邮箱、查看上游完整密钥、导出全量用量、删除账户、关闭 2FA —— 六类操作即使用户已登录也必须重新验证 TOTP（有效期 5 分钟的 step-up 票据），票据存在 Redis 并与 `jti` 绑定。
- 邮箱验证：默认开启（可关），验证链接 15 分钟有效、一次一用、`token` 哈希存储。

### 14.3 密钥与数据加密（默认开启）

- 信封加密：`master.key`（32B，`/etc/gatehub/master.key`，0600，属主 gatehub）→ 派生/包裹 `data_key`（`key_version`）→ AES-256-GCM 加密上游渠道密钥、SMTP 口令、易支付私钥。轮换：新增 `key_version`，双版本可读，后台「重新加密」任务逐步迁移，完成后下线旧版本。
- 备份加密：`age`/`openssl enc -aes-256-gcm`，密钥单独保存（`/etc/gatehub/backup.pub`），备份文件不含明文 secret；恢复需两把钥匙。
- 日志：默认不落 prompt/response 正文与 Authorization 头；错误日志对 key、email、IP 做掩码（`sk-abc…4f2`、`a***@x.com`、`1.2.3.***`）；调试采样仅 root 开启 10 分钟并写审计。
- 上传（发票附件/工单）：存对象存储私有桶，presigned 5 分钟，类型白名单（pdf/png/jpg）+ 大小上限 10MB + 文件名去路径化 + 图片重编码（去 EXIF/潜在 polyglot）。
- 密钥不出进程：`root` 在后台也看不到上游明文（只能「测试连通性」由服务端代发），查看需二次 2FA + 审计 + 可配置双人审批。

### 14.4 应用面防护（默认开启）

| 攻击 | 控制 |
|---|---|
| 请求走私 / header 注入 | 单一 HTTP 解析器（Go），LB 与源站对 `Content-Length`/`Transfer-Encoding` 处理一致；拒绝同时存在两者、拒绝非法 header 名、header 总大小 ≤ 1MB |
| SSRF | 渠道 `base_url` 仅允许 https + 白名单域名/ASN；禁止私网/回环/链路本地（169.254）/元数据地址解析（DNS 解析后校验 IP，防 rebinding）；代理地址单独白名单 |
| 资源耗尽 | 请求体上限按端点、JSON 深度 ≤ 32、数组长度 ≤ 2048、`max_tokens` 上限校验、全局在途上限、单连接读超时、上传流式落盘 |
| 参数注入到上游 | 参数白名单 + 类型校验 + 剥离未知字段（可配透传模式）；`tools`/`response_format` schema 大小上限 |
| 路径穿越/文件读取 | 无用户可控文件路径；内容目录静态化编译期确定；导出文件用一次性 token 下载 |
| 反序列化 | 不使用不安全反序列化；JSON → struct 严格模式（未知字段拒绝或忽略可配） |
| 越权（IDOR） | 所有用户态接口强制 `user_id = ctx.user.id` 的 SQL 条件（sqlc 查询内置），UUID 对外暴露而非自增 ID |
| 缓存投毒 | CDN 缓存键含 `Host` + 路径 + 查询白名单；`Vary` 明确；用户态响应一律 `Cache-Control: private, no-store` |
| 点击劫持/明文混合 | `X-Frame-Options: DENY`（控制台）+ CSP `frame-ancestors 'none'`；`upgrade-insecure-requests` |
| CSP | 营销页 `default-src 'self'` + 必要 `connect-src` 到 API 域；控制台禁止 `unsafe-eval`；逐步用 nonce 替代 `unsafe-inline` |

### 14.5 网络与边缘（多机 + CDN 必做）

- 端口收敛：公网只开 80/443（或仅 443）；gateway/web 只听 `127.0.0.1`（单机）或集群内网（多机）；MySQL/Redis 严禁公网，`bind 127.0.0.1` 或内网 + 安全组白名单。
- TLS：仅 1.2/1.3，禁用弱套件；HSTS `max-age=31536000; includeSubDomains`（preload 需评估，先不加）；源站证书与 CDN 证书分离；OCSP stapling。
- 真实 IP 信任链：只信任「已知 CDN/LB 网段」的转发头；实现三级校验 `CDN头(CF-Connecting-IP) → LB追加的XFF → 直连对端IP`；直连对端不在信任段时**忽略**所有转发头，防止客户端伪造 `X-Forwarded-For` 绕过 IP 限流/IP 白名单。信任段由配置 `server.trusted_proxies` 显式给出 CIDR，支持 `--trust-cdn-segments` 自动拉取并 24h 刷新 + 变更告警。
- 源站保护：回源专用子域（`origin-xxx.example.com`，不进任何公开链接与 sitemap）；防火墙仅允许 CDN 回源段；启用 Authenticated Origin Pulls（mTLS）或自定义共享头 `X-Origin-Token`（不落日志、可轮换）；证书透明度日志监控（发现源站 IP 出现在 CT/扫描器 → 立即换 IP）。
- 抗 D：CDN/WAF 托管规则 + 速率规则（按 IP/路径/UA）+ Bot 管理 + 挑战页（仅针对可疑流量，不挑战 `/v1/*` 合法客户端）；源站保留 fail2ban（Nginx/Caddy 日志驱动的 4xx/连接异常封禁）。
- 内网横向：仅 worker 需要出网到 SMTP/上游；gateway 不需要访问对象存储时不给凭证；systemd 沙箱（见 16.5）限制可写路径与地址族。

### 14.6 反滥用与业务风控（默认开启）

- 注册：IP/设备指纹/邮箱域限流（同 IP 24h ≤ 5）；一次性邮箱域名黑名单（可订阅列表）；邀请码可选；「新用户首日限额」（如 5 元额度、RPM 3），通过风控后自动提升。
- 支付：同支付账号-多用户聚类、单用户短时高频小额充值、退款率异常 → 人工审核队列；同一 IP 注册的用户不可互为上下级（防自返佣）。
- 用量异常：单令牌 1 小时用量 > 该用户历史 P99×10、单 IP 并发 > 阈值、请求模型与令牌白名单不符 → 告警 + 可选自动暂停令牌（`status=4`）并通知。
- 内容滥用：v1 只在「公开注册 + 无审核」场景提供可开关的敏感词前置拦截（命中 451 并计审计），默认关闭以保兼容性；提供「上游 400/内容策略错误」的分类统计。
- 爬虫/刷接口：`/api/v1/*` 管理面全部需登录 + CSRF 双提交；公开接口（模型列表）边缘缓存 + 单 IP 限速。
- 黑名单：IP/CIDR、ASN、邮箱域、支付账号、设备指纹（可选）四级；支持临时封禁（TTL）与永久封禁，后台可查原因与操作人。

### 14.7 管理后台加固（默认开启）

- 独立入口：`--admin-host admin.example.com`（独立域名）或路径 `/admin` + IP 白名单（默认允许内网，公网需显式开启）；未通过白名单返回 404 而非 403（不暴露存在性）。
- 强制 2FA + 会话 30 分钟闲置超时；危险操作（改密钥、退款、改价、导出用户、修改支付配置）需二次确认 + 审计 + 可选双人审批（四眼原则）。
- 审计日志只追加：DB 用户无 `UPDATE/DELETE` 权限；审计写入失败则拒绝该操作（fail-closed）。
- 后台与用户端 API 分离路由与限流（后台低 QPS、严格 IP 绑定）。
- 不做「模拟登录」写操作；`模拟登录`仅只读模式并可被用户侧日志看见。

### 14.8 数据保护与合规

- 数据最小化：`usage_logs` 只存 token 数与耗时，不存正文；`client_ip` 存 `VARBINARY(16)`（可 90 天后置 NULL）。
- 保留期：明细 3 个月在线 + 归档 12 个月；审计 12 个月；订单/发票按财务要求 7 年（不可删，仅脱敏）。
- 用户权利：`GET /user/export`（异步打包，15 分钟内邮件给下载链接，7 天有效）、`DELETE /user`（匿名化：替换邮箱/用户名，保留订单财务记录，令牌全部吊销）。
- 传输：全站 HTTPS；内部 gateway↔MySQL/Redis 走内网；可选 TLS 连接。
- 合规边界：不代替用户承担上游 ToS 责任；服务条款与 AUP 明确「禁止转售未授权模型、禁止违法内容」；提供 abuse 举报入口与 24h 响应承诺（写进 `/legal/aup`）。

### 14.9 供应链与构建安全

- 依赖锁定：`go.sum` + `pnpm-lock.yaml`；CI 强制 `govulncheck`（失败阻断）、`npm audit --production`；Dependabot/ renovate 周更。
- 构建可复现：`-trimpath`、固定 Go 版本、`SOURCE_DATE_EPOCH`；发布附 SHA256 + 签名（minisign/cosign），安装脚本校验签名后才安装。
- 容器：distroless 非 root、只读根文件系统、无 shell；镜像扫描（trivy，高危阻断）。
- CI 权限：发布密钥仅在 tag 触发的受保护 workflow 可用；PR 不得读取生产 secret；第三方 Action 固定 SHA。

### 14.10 应急响应（runbook 摘要）

| 场景 | 15 分钟内动作 | 后续 |
|---|---|---|
| API Key 泄露 | 吊销该 token → 查用量异常 → 通知用户 → 若涉资金追回 | 复盘日志定位泄露源（前端仓库/截图/日志） |
| 上游渠道密钥泄露 | 禁用渠道 → 上游后台轮换 → 重新加密入库 → 审计谁读过 | 收紧二次鉴权与查看权限 |
| 支付回调伪造 | 关闭该渠道 `enabled=false` → 冻结相关订单 → 核对流水 → 补单/退款 | 增加验签断言测试 |
| 源站被直打 | 防火墙仅留 CDN 段 → 换源站 IP → 更新回源 DNS → 开挑战页 | 排查 IP 泄露路径（CT、DNS 历史、子域枚举） |
| 多机配置漂移 | 以配置库为准强制重新下发 → `/readyz` 配置哈希不一致的实例摘除 | 引入配置版本号与自动校验 |
| 数据库被入侵 | 断网隔离 → 从 binlog 时间点恢复 → 全量轮换 secret（master.key、JWT、pepper、支付 key）→ 通知用户 | 取证镜像留存 30 天 |

**安全验收（每个里程碑跑一次）**：越权用例集（跨用户读 token/order/usage 全 403）、伪造 XFF 绕过 IP 白名单失败、回调重放 100 次只入账 1 次、并发兑换同卡密只有一次成功、`master.key` 缺失时拒绝启动、审计日志 DELETE 被数据库拒绝、CDN 边缘测 SSE 无攒批。

---

## 15. 可观测性

**指标（Prometheus）**

```
gatehub_http_requests_total{route,method,status,model,group}
gatehub_http_request_duration_seconds{route,model}      # histogram
gatehub_upstream_duration_seconds{channel,type,model}   # histogram
gatehub_ttft_seconds{channel,model}                     # histogram
gatehub_tokens_total{model,type=prompt|completion|cache}
gatehub_cost_micro_total{model,group}
gatehub_quota_hold_active / gatehub_quota_hold_expired_total
gatehub_channel_circuit_state{channel}                  # 0 closed 1 open
gatehub_channel_concurrency{channel}
gatehub_queue_stream_lag{stream}
gatehub_usage_flush_batch_size / flush_duration_seconds
gatehub_db_query_duration_seconds{op}
gatehub_auth_cache_hit_ratio
gatehub_rate_limited_total{scope}
gatehub_degraded{mode}                        # 0 正常 / 1 限流降级 / 2 计量缓冲
gatehub_config_hash{instance}
gatehub_cdn_purge_total{result}
gatehub_cdn_origin_bypass_ratio               # 绕过 CDN 直连源站的比例（突增=攻击或配置错）
gatehub_sse_first_block_seconds{edge}         # 边缘侧首块耗时（由 CDN 日志/探测回填）
```

> 多机看板必备四张图：**各副本 QPS 与在途请求**（判断负载均衡是否均匀）、**跨实例限额超发量**（应为 0）、**队列 lag 与消费者数**、**CDN 命中率与回源 5xx**。所有指标带 `instance_id` 标签，聚合视图与单实例视图都要能看。

**日志**：JSON（`ts,level,msg,request_id,user_id,token_id,channel_id,model,status,latency_ms,ttft_ms,tokens,cost`），默认不落 prompt/response 正文；开关式「调试采样」（仅 root，10 分钟自动关闭）。
**追踪**：可选 OTLP，采样 1%（错误全采），跨 gateway→upstream 打 `traceparent`。
**告警**：渠道错误率 > 20%（5min）、P99 > 3s、队列 lag > 10k、预扣泄漏 > 100、对账差异 > 0、磁盘/证书到期。
**健康**：`/healthz`（liveness，仅进程）、`/readyz`（检查 Redis/MySQL/迁移版本）、`/metrics`（仅内网/IP 白名单）。

---

## 16. 部署架构：单机 / 多机 / 单地域 + CDN（多地域预留 v2）

### 16.0 形态选择（同一制品，只改配置）

| 形态 | 适用规模 | 关键组件 | 切换动作 | 成本量级 |
|---|---|---|---|---|
| **A. 单机最简（lite，默认推荐）** | 起步 / 个人 / 小团队，日均 ≤ 50 万请求 | 1 台 2C4G：单进程 `gatehub --mode lite`（内嵌预渲染站点 + SPA + worker + ACME TLS）+ MySQL | 无 | 1 台 VPS（最低 2C2G） |
| **A2. 单机完整**（Caddy + Nuxt SSR） | 需要 ISR 实时价格、文档站 | 1 台 4C8G：Caddy + gateway + web + MySQL + Redis | 加 `--full` | 1 台 VPS |
| **B. 多机**（`runtime.mode=cluster`） | 万级 QPS、需零停机 | LB + N×gateway(2C4G) + M×worker + 独立 MySQL 主从 + Redis Sentinel + 对象存储 | 改 config + 加副本 + 迁移数据源 | 3–6 台 |
| **C. 单地域 + CDN**（v1 目标，按 D-12） | 内地主站对外营业、抗 D、静态低延迟 | 内地主站：LB + gateway×N + worker×M + MySQL 主库/只读 + Redis Sentinel + 对象存储；前方阿里云 CDN（主）+ Cloudflare（备） | 接 CDN + 开 cluster | 3–6 台 + CDN |
| **D. 多地域**（v2 预留，v1 不做） | 海外独立合规/低延迟需求 | 各地域一套 B 形态 + 中心 MySQL 主库 + 地域只读 | 加地域 + 跨地域只读 | 按地域线性 |

升级路径是**单向且可回退**的：A → A2 加 `--full`（同一二进制换参）；A/A2 → B 只需把 MySQL/Redis 换成外部地址与开 `cluster` 模式（网关代码不变）；B → C 只加 CDN 与边缘规则；C → D 才需要第二地域。反向同样成立，因为不存在分叉制品。

### 16.1 单机拓扑（A2 完整形态；lite 单进程形态见 16.8）

```
Internet ── Caddy :443 ──┬── /v1/*, /api/*  → gatehub-gateway 127.0.0.1:8420
                         ├── /console, /admin（静态 shell）→ gatehub-web 127.0.0.1:8421（Nitro CSR）
                         └── 预渲染静态（/ /pricing /docs）→ 本地目录 + 缓存头
                              MySQL :3306（本机 socket 优先）
                              Redis :6379（本机 socket 优先）
                              gatehub-worker（独立进程，无监听端口）
```

### 16.2 快速部署（三条命令，按需选一条）

**路径 1：一键脚本（推荐，自动装依赖，5 分钟可用）**

```bash
curl -fsSL https://get.gatehub.dev/install.sh | sudo bash -s -- \
  --domain example.com --admin-email admin@example.com --lite --with-deps
```

- `--lite`：**单进程部署** —— 内嵌预渲染站点 + 控制台 SPA + 内置 ACME TLS + 内嵌 worker。不需要 Node、不需要 Caddy、不需要独立 worker，只需 MySQL。适合 1–2 台机器起步。
- `--full`：完整形态（gateway + worker + Nuxt node-server + Caddy），SEO 的 ISR 实时性最好。
- `--with-deps`：自动安装 MySQL/MariaDB + Redis + Caddy；`--no-deps`：只探测不安装（先跑 `gatehubctl doctor`，缺什么给一条可复制修复命令）。
- 其余：`--mirror cn|global`（国内镜像加速）、`--mysql-remote <dsn>`、`--no-tls`、`--port`、`--admin-pass`、`--with-monitoring`、`--upgrade`、`--rollback`、`--uninstall --keep-data`、`--dry-run`。
- 不带 `--domain` 时，安装完成后进程以 **wizard 模式**启动，浏览器访问 `http://<ip>:8420/install` 完成域名/管理员/数据库/支付配置（见 16.8）。

**路径 2：Docker 一条命令（不污染主机）**

```bash
docker run -d --name gatehub -p 80:80 -p 443:443 \
  -v gatehub-data:/var/lib/gatehub -v gatehub-etc:/etc/gatehub \
  -e DOMAIN=example.com -e ADMIN_EMAIL=admin@example.com \
  -e GATEHUB_LITE=true \
  -e DB_DSN='gatehub:***@tcp(mysql:3306)/gatehub?parseTime=true&loc=UTC' \
  ghcr.io/gatehub/gatehub:latest
# 需要连 MySQL/Redis 一起起：curl -fsSL https://get.gatehub.dev/compose.yaml | docker compose -f - up -d
```

**路径 3：离线包（内网 / 无外网 / 批量装机）**

```bash
tar -xzf gatehub-1.0.0-linux-amd64.tar.gz && sudo ./install.sh --offline . --lite
# 包内容：gatehub 二进制 + web 产物 + migrations + install.sh + systemd 模板 + SHA256SUMS + 签名
```

**安装脚本执行序列（幂等：每步先检测再执行，可反复重跑）**

1. 环境检测：Debian/Ubuntu/RHEL/Rocky/Alma/Fedora/Arch/Alpine（静态二进制）、`amd64/arm64`、root 或 sudo、`curl/tar/openssl`。
2. `--no-deps` 时先跑 `gatehubctl doctor` 预检 DB/Redis/端口/磁盘/时钟/证书，缺项给出可复制的修复命令。
3. 建系统用户 `gatehub`（nologin）+ `/var/lib/gatehub`、`/var/log/gatehub`（`/etc/gatehub` 0700）。
4. `--with-deps`：按发行版装 MySQL 或 MariaDB（utf8mb4、UTC）、Redis、Caddy；`--mirror cn` 切换镜像源。
5. 建库建用户（随机 32 位口令），生成 `/etc/gatehub/config.yaml`（0600）、`master.key`、`pepper.key`、`origin.token`。
6. 下载或解压二进制 → **SHA256 + 签名校验**（失败立即中止，不留半装状态）→ `/opt/gatehub/bin/gatehub`。
7. `gatehubctl migrate up`（失败打印修复建议，退出码 2）。
8. 创建 root 管理员（`--admin-pass` 或随机生成并只打印一次）。
9. `--lite`：只写 `gatehub-gateway.service`（内嵌 worker）；`--full`：写 gateway/worker/web 三个 unit → `enable --now`。
10. `--full`：配置 Caddy 站点块并 `caddy validate` 后 reload；`--lite`：由二进制内置 ACME 直接监听 443（Caddy 不参与）。
11. 防火墙提示（ufw/firewalld 放行 80/443）与 SELinux 上下文（RHEL 系 `semanage port`）。
12. 健康检查循环（`/healthz` + `/readyz`，≤ 30s）；失败自动输出 `journalctl` 摘要并 `gatehubctl support-bundle` 一键打包。
13. 输出摘要卡（访问地址、管理员账号、配置路径、常用 5 条命令）并写入 `/etc/gatehub/INSTALL.txt`。

**脚本自检（每次安装/升级都跑）**：`systemctl is-active` 全绿、`/readyz` 200 且 `config_hash` 与写入一致、`curl -k https://<domain>/healthz` 200、数据库分区表存在、重新访问向导显示「已初始化」、`install.sh --upgrade` 后明细行数不变。

### 16.3 systemd unit 要点（gateway）

```ini
[Unit]
Description=GateHub API Gateway
After=network-online.target mysql.service redis.service
Wants=network-online.target

[Service]
Type=exec
User=gatehub
Group=gatehub
WorkingDirectory=/var/lib/gatehub
ExecStart=/opt/gatehub/bin/gatehub serve --config /etc/gatehub/config.yaml
ExecReload=/bin/kill -HUP $MAINPID      # 热重载价格表/渠道（SIGHUP）
Restart=always
RestartSec=2
TimeoutStopSec=30                       # 优雅退出：停止接入→等在途请求→flush 队列
LimitNOFILE=65535
Environment=GOMEMLIMIT=6GiB
NoNewPrivileges=yes
ProtectSystem=strict
ProtectHome=yes
PrivateTmp=yes
StateDirectory=gatehub
ReadWritePaths=/var/log/gatehub
MemoryMax=8G
[Install]
WantedBy=multi-user.target
```

**lite 模式**只需一个 unit（`gatehub-gateway.service`）：`ExecStart=/opt/gatehub/bin/gatehub serve --mode lite --config /etc/gatehub/config.yaml --listen :443`（内置 ACME，需 `CAP_NET_BIND_SERVICE` 或 `AmbientCapabilities=CAP_NET_BIND_SERVICE`）；如用 80/443 之外的端口再由防火墙做 443→端口转发。`--mode lite` 下 worker 与静态站点在同进程内，`ExecReload` 支持热加载价格与渠道配置。

### 16.4 升级/回滚/备份

- 升级：下载新二进制到 `/opt/gatehub/bin/gatehub.new` → 校验 → `migrate up`（向前兼容迁移，先加列后删）→ 原子 `rename` 切换 → `restart` → 健康检查失败 30s 内自动切回旧二进制并 `migrate down 1`（仅当本次有迁移）。
- 多机升级顺序（形态 B/C）：**先停 worker → 迁移（expand）→ 逐台 gateway 滚动（每台 `SIGTERM` 后等在途请求 ≤ 60s，SSE 上限 600s 期间 LB 已摘流）→ 启 worker → 回填（contract 留到下一版）**；任一台 `readyz` 失败即整批自动停止并回滚。
- lite 模式升级：单进程 `gatehubctl upgrade` 完成下载→校验→迁移→`systemctl restart`→健康检查，失败自动回滚二进制与迁移；升级期间 `--drain` 会先停止接受新连接（默认等 60s）。
- 备份：`gatehubctl backup --to /var/backups/gatehub/`（`mysqldump --single-transaction` + `tar` 配置/上传附件），systemd timer 每日 03:10，保留 7 份；可选 S3 上传。
- 恢复：`gatehubctl restore --from <file>`（要求服务停止）。
- 卸载：`--uninstall` 停止并禁用 unit、可选保留数据（`--keep-data`）。

### 16.5 备选部署（Docker/K8s）

`docker-compose.yml`：`gateway`、`worker`、`web`、`mysql:8`、`redis:7`、`caddy`；`healthcheck` + `depends_on: condition: service_healthy`。镜像 distroless，非 root（`65532`）。

K8s（形态 B/C）必备清单：

```yaml
# gateway Deployment 要点
replicas: 4
strategy: { type: RollingUpdate, rollingUpdate: { maxUnavailable: 0, maxSurge: 1 } }
terminationGracePeriodSeconds: 60
lifecycle:
  preStop: { exec: { command: ["/bin/sh","-c","sleep 8 && kill -TERM 1"] } }  # 先让 LB 摘流
readinessProbe: { httpGet: { path: /readyz, port: 8420 }, periodSeconds: 5, failureThreshold: 2 }
livenessProbe:  { httpGet: { path: /healthz, port: 8420 }, periodSeconds: 10, failureThreshold: 3 }
resources: { requests: { cpu: 500m, memory: 512Mi }, limits: { cpu: "2", memory: 2Gi } }
env: [ { name: GOMEMLIMIT, value: 1600MiB } ]
topologySpreadConstraints: [ { maxSkew: 1, topologyKey: topology.kubernetes.io/zone, whenUnsatisfiable: ScheduleAnyway } ]
# 另需：HPA(cpu 60% / 自定义指标 gatehub_inflight)、PDB minAvailable=2、NetworkPolicy 限制 egress 仅上游/DB/Redis/SMTP
```

- worker 用 `Deployment`（不要 HPA，按队列 lag 手动/定时扩），`replicas=2`，通过 Redis 租约保证对账类定时任务单实例执行。
- web（Nitro）无状态，`replicas≥2`；若选 `static` preset 则整块由 CDN/对象存储替代，K8s 里只剩 gateway/worker。

### 16.6 多机部署细则（形态 B/C）

**拓扑**

```
                    ┌──────────── CDN / WAF（静态 + HTML 缓存，/v1/* bypass）────────────┐
Client ──TLS──▶ CDN ─┼─▶ 地域A LB ─▶ gateway×N ─┬─▶ Redis（Sentinel/Cluster，全局限流/预扣/熔断/队列）
                     │                          ├─▶ MySQL 主库（写）+ 只读×1~2（后台查询）
                     │                          └─▶ 对象存储（附件/导出/备份）
                     └─（D-12：地域B 为 v2 预留，v1 只部署内地单地域）
                          worker×2（订阅 Redis Streams，批量落库/对账/订单）
```

**LB 关键配置（Nginx/HAProxy/云 LB 通用，直连或 CDN 回源）**

```nginx
upstream gateway { least_conn; server 10.0.1.11:8420 max_fails=3 fail_timeout=10s; server 10.0.1.12:8420 max_fails=3 fail_timeout=10s; keepalive 256; }

location /v1/ {
    proxy_http_version 1.1;
    proxy_set_header Connection "";
    proxy_buffering off;              # SSE 必须
    proxy_request_buffering off;      # 大包直通
    proxy_read_timeout 600s;          # 最长流式时长
    proxy_send_timeout 600s;
    proxy_next_upstream error timeout http_502 http_503;   # 仅在未写出响应时生效
    proxy_next_upstream_tries 2;
}
location /api/ { proxy_read_timeout 60s; proxy_buffering off; }
```

- **会话无状态**：JWT 不依赖粘性；**SSE 也不需要粘性**（单连接内完成），因此 LB 可用 `least_conn`。
- **全局状态一律放 Redis**（多副本必须共享，禁止进程内存做权威判定）：令牌/用户缓存、额度预扣与结算、限流桶、渠道熔断状态、渠道全局并发计数、价格版本号、队列 Stream、对账租约、幂等键、粘性会话亲和。
- **本地缓存只做加速**：TTL ≤ 30s，订阅 Redis Pub/Sub 失效广播（`invalidate:token:{id}`），允许最多 30s 滞后；涉及资金的操作（结算、扣费、兑换）**不得**依赖本地缓存。
- **时钟同步**：chrony/systemd-timesyncd 必装；偏移 > 2s 触发告警（影响签名时间戳、限流窗口、退避计算）；启动时校验并写日志。
- **配置一致性**：`config_version` + `config_hash` 在 `/readyz` 返回；编排层对哈希不一致的实例直接不注册到 LB；CI 校验仓库配置模板与线上 schema 版本。
- **迁移与滚动升级（expand/contract）**：
  1. 先加列/加表（向后兼容），发布 N+1 版本（新旧同时可读）；
  2. 后台回填数据，切读新列；
  3. 代码移除旧读写，再删旧列（下一版本）。
  - 禁止在单次发布里同时「改列类型 + 改代码路径」；`gatehubctl migrate up` 在升级前自动执行，失败即不切流量。
  - worker 升级顺序：**先停 worker（排空 Stream 缓冲并 XACK）→ 升级 gateway → 再启 worker**；worker 停机期间计量事件在 Stream 中堆积，恢复后批量追平（lag 指标告警阈值 10k）。
- **连接数与容量公式**：`每条副本 DB 连接 = 64`，`总连接 ≈ 副本数 × 64 ≤ MySQL max_connections × 0.8`；每副本 SSE 上限 ≈ `内存/每连接约 40–90KB`（含 bufio 与解析器），4C8G 副本建议 `max_inflight=2500`；副本数 = `ceil(峰值 QPS / (单副本实测 QPS × 0.6))`。
- **一致性校验（每小时）**：Redis 预扣总和 vs `quota_holds(state=held)` vs 用户余额变动流水三方对账；差异 > 0 立即告警并冻结可疑账户（`status=3`）等待人工。
- **多机故障矩阵**：
  | 故障 | 影响 | 自动动作 |
  |---|---|---|
  | 单副本崩溃 | 该副本在途请求失败（<0.5%） | LB 摘除；重启后 `readyz` 通过再注册 |
  | Redis 主故障 | 限流失准、预扣不可用 | Sentinel 30s 内切换；期间进入「本地降级」：限流放宽 2×、预扣改为「上限校验 + 事后结算」，响应头 `X-GateHub-Degraded: ratelimit` |
  | MySQL 主故障 | 写入失败 | 计量走 Stream 缓冲（本地磁盘 spill，上限 2GB，超限丢弃聚合保明细）；订单写入失败→客户端 503 + 重试提示；恢复后追平 |
  | 单地域网络抖动 | 该地域延迟升高 | DNS/Anycast 切到另一地域；`routing.region_affinity` 允许跨地域回源降级 |

### 16.7 CDN 接入细则（形态 C）

**先说结论**：CDN 只缓存三类东西 —— ① 带 hash 的静态资源；② 已预渲染的营销/文档 HTML；③ 模型目录页 HTML（短 TTL + 主动 purge）。`/v1/*`、`/api/*`、`/console/*` **必须 bypass 缓存**，只可借用其 TLS/协议优化与 DDoS 清洗；否则 SSE 会被缓冲成「假死」、用户数据会被错误共享。

**供应商已定（D-11）**：主 CDN = 阿里云 CDN（内地节点，需备案）；备 CDN = Cloudflare（海外访问 + 内地回源兜底）。purge 走双通道（`aliyun` + `cloudflare`），任一失败告警但不阻断改价。迁移到其他厂商只需实现 `CDNPurger` 接口的 `Purge(urls)` 与 `PurgePrefix(prefix)` 两个方法 —— 这是唯一需要厂商定制的部分。

**缓存策略表（源站响应头 + CDN 规则必须一致）**

| 路径 | 源站 `Cache-Control` | CDN 规则 | 失效方式 |
|---|---|---|---|
| `/_nuxt/*`、`/assets/*`、字体、图片 | `public, max-age=31536000, immutable` | 缓存 1 年 | 内容 hash 变更即新 URL，无需 purge |
| `/`、`/pricing`、`/docs/**`、`/legal/**`、`/blog/**` | `public, s-maxage=300, stale-while-revalidate=86400` | 缓存 5 分钟，SWR 1 天 | 发布时按 URL purge |
| `/models`、`/models/*` | `public, s-maxage=600, stale-while-revalidate=3600` | 缓存 10 分钟 | 改价 webhook → Nitro revalidate → CDN purge `/models/*` |
| `/sitemap*.xml`、`/robots.txt` | `public, s-maxage=3600` | 缓存 1 小时 | 改价后 purge |
| `/api/*` | `private, no-store` | **bypass** | — |
| `/v1/*`、`/healthz`、`/metrics` | `no-store, no-transform` | **bypass**（含关闭压缩与任何「优化」） | — |
| `/console/**`、`/admin/**` | `private, no-store` + `X-Robots-Tag: noindex` | **bypass** | — |

**SSE 经 CDN 的硬性要求（逐条验收，缺一即故障）**

1. CDN 对该路径**关闭缓存**且**关闭响应缓冲**（Cloudflare：Cache Rule = Bypass；阿里云/腾讯云：不缓存 + 关闭「智能压缩/内容优化」；Akamai：`Cache-Control: no-store` + 关闭 `Buffering`）。
2. 关闭自动压缩（`text/event-stream` 不得被 gzip/br 处理，或有则必须保持逐块 flush）；源站响应加 `Cache-Control: no-transform`。
3. 关闭平台级「HTML 优化/延迟加载/邮件混淆/JS 注入」等功能（这些会改写 HTML 与阻塞解析）。
4. HTTP/1.1 与 HTTP/2 均需透传 `Transfer-Encoding: chunked`/DATA 帧，不得攒批；回源连接若为 H2 需确认 CDN 支持双向流式。
5. `X-Accel-Buffering: no` 源站响应头（兼容 Nginx 型 CDN）。
6. 超时：CDN 边缘读超时 ≥ 600s（或与模型最长输出匹配）；否则长回答中途被切断。
7. 验收脚本（发布前必跑）：
   ```bash
   curl -N -sS -D- --trace-time https://<cdn-host>/v1/chat/completions \
     -H "Authorization: Bearer $KEY" -H "Content-Type: application/json" \
     -d '{"model":"gpt-4o-mini","stream":true,"messages":[{"role":"user","content":"数到20"}]}' \
     | head -40
   # 判定：无 cf-cache-status: HIT；首块到达 < 1s；相邻块间隔 < 1s 且不出现「一次性吐出全部」
   ```
8. 若某 CDN 无法满足上述任一条 → 该域名的 `/v1/*` **走直连子域**（`api-direct.example.com`，DNS 上指向源站 LB，不进 CDN），前端 `apiBase` 对 SDK 文档默认给直连域名。

**真实 IP 与信任链**

- 取值优先级：`CF-Connecting-IP`（Cloudflare）> `True-Client-IP`（部分 CDN）> `X-Forwarded-For` 最左可信段 > TCP 对端。
- 只信任配置中显式列出的 CDN 网段与 LB 网段（`server.trusted_proxies`）；未命中则**整条转发头丢弃**，只用 TCP 对端 IP。上线前用伪造头测试：`curl -H 'X-Forwarded-For: 1.2.3.4'` 必须仍按真实 IP 限流。
- CDN 网段自动拉取（Cloudflare/Fastly 官方列表）每日刷新，变化写日志并告警；拉取失败沿用旧列表（不清空）。
- `X-Forwarded-Proto` 决定是否发 `Secure` Cookie 与生成重定向，必须经同一套信任校验，禁止无条件信任。

**源站保护（与 14.5 呼应）**

- 源站仅接受 CDN 回源段（云防火墙/安全组/`nftables` allowlist），并叠加 `Authenticated Origin Pulls`（Cloudflare mTLS）或共享头 `X-Origin-Token`（随机 32B，仅存 config，日志脱敏，可热轮换）。
- 回源域名独立（`origin-<rand>.example.com`），**不进** sitemap、页面、邮件、文档；`robots.txt` 不引用；证书用独立子域。
- 定期源站 IP 泄露自查：DNS 历史（SecurityTrails 类）、CT 日志、子域枚举；发现即换 IP 并更新回源 DNS。
- 攻击来袭时：CDN 侧开「Under Attack」/挑战 → 源站防火墙只留 CDN 段 → 必要时临时关闭 `/models` 页（静态兜底页）。

**边缘防护与限流叠加**

- CDN/WAF 层：托管规则集（OWASP）+ 自定义规则（路径扫描、异常 UA、空 UA、超大 header）+ 速率规则（IP 100 req/10s 到 `/api/*`、IP 3 req/s 到 `/v1/*` 的**粗**阈值，仅挡洪水，不做商业额度）+ Bot 分数挑战（不挑战已鉴权的 API 客户端，用 `User-Agent`+`Authorization` 白名单）。
- 网关层：令牌/用户/分组额度（精确、计费相关）。两层职责不重叠：边缘防打爆，网关防超支。
- 挑战与 API：`/v1/*` 禁用 JS 挑战（会破坏 SDK），改用「可疑直接 403 + 边缘日志」。

**失效联动（改价 → 缓存新鲜）**

```
后台改价 → DB 提交 → 发 Redis `pricing:bump` → 各实例重载价格（内存版号+1）
           → 调 web 内部接口 POST /__revalidate {paths:["/pricing","/models/*"]}
           → Nitro 重建对应 ISR 页 → 调 CDN purge API（按 URL/前缀）
           → sitemap `lastmod` 更新 → Search Console 增量提交（可选）
```

- purge 令牌存 `/etc/gatehub/cdn.token`（0600），失败重试 3 次+告警；purge 失败不阻断改价（页面最迟 TTL 后自然过期）。
- 灰度/回滚：CDN 支持 `stale-while-revalidate`，回源抖动时用户仍拿旧页（≤ 1 天），不会白屏。

**中国大陆合规（若部署内地）**

- 域名需 **ICP 备案**（CDN 与源站均需；无备案域名不得用内地节点）；经营性服务另需 ICP 许可证（视业务性质）。
- 内容安全：用户可提交 prompt → 需 AUP+举报入口+应急下架；模型列表不出现未获批的境外模型直连（合规风险由运营方决策，配置层提供「仅允许指定模型」开关）。
- 跨境：内地→境外上游的链路需稳定代理/专线，配置 `channel.proxy_url` 每渠道独立；对跨境链路做超时与重试预算（跨境 P95 常 800ms+）。
- 双 CDN 容灾：主 CDN（内地节点）+ 备 CDN（另一厂商），DNS 智能解析按地域+健康检查切换；证书各自持有。
- 日志留存：按当地要求保留访问日志 ≥ 6 个月（CDN 日志回传对象存储）。

**CDN 观测指标**

`cdn_cache_hit_ratio{path_group}`、`cdn_origin_5xx`、`cdn_edge_ttfb`、`cdn_bandwidth_gb`、`cdn_purge_total{result}`、`cdn_sse_first_block_ms`、`origin_bypass_requests`（异常绕过 CDN 直连源站的比例，突增即攻击或配置错误）。看板并入 `/admin` 的「系统」页，数据由 CDN API 拉取并缓存 5 分钟。

### 16.8 部署便利性（DX）专项

**目标：裸机到「能成功调用一次 `/v1/chat/completions`」≤ 5 分钟、≤ 3 条命令、不需要手工编辑任何配置文件。**

| 能力 | 设计 | 验收标准 |
|---|---|---|
| **lite 单进程** | `gatehub --mode lite`：`embed.FS` 内嵌预渲染站点 + 控制台 SPA + 内嵌 worker + 内置 ACME（Let's Encrypt/ZeroSSL，HTTP-01 + TLS-ALPN）；只依赖 MySQL | 2C2G VPS 安装到首调用成功 ≤ 5 分钟，RSS < 300MB，常驻 1 个进程 |
| **依赖自举** | `--with-deps` 装 MySQL/MariaDB、Redis、Caddy；`--mirror cn` 用国内镜像；`--no-deps` 只探测 | 空 Debian 12 / Rocky 9 / Alpine 各装成功一次 |
| **首次配置向导** | 未初始化时自动进入 `/install`（仅本机或 `--wizard-allow <ip>` 可访问，10 分钟无操作退出）；3 步填完域名/管理员/数据库/支付；提交即写配置并平滑重启；已初始化后再访问返回「已初始化」 | 向导内完成全部必需配置，无需 SSH 编辑 YAML；所有变更有审计 |
| **配置分层** | 内置默认值 < `config.yaml` < 环境变量 < 命令行；**只需 `domain` 与 `admin_email` 两项即可启动**，其余走默认 | 空配置启动时提示「用向导完成」而不是抛堆栈 |
| **体检 `doctor`** | `gatehubctl doctor` 检查 DB 连通/版本/分区、Redis、端口占用、磁盘余量、时钟偏移、证书有效期、CDN purge 凭证、队列 lag、迁移版本与二进制版本是否匹配；每条结论附一条可复制的修复命令 | 故意停 Redis：doctor 能定位并给出 `systemctl start redis` |
| **一键备份/恢复** | `gatehubctl backup [--s3]`（mysqldump `--single-transaction` + 配置打包 + age 加密）；`restore --from` 需停机确认 | 恢复后 `/readyz` 通过，`usage_logs` 行数与备份一致 |
| **一键升级/回滚** | `gatehubctl upgrade [--check] [--rollback]`：下载 → 校验签名 → 迁移 → 原子切换 → 健康检查 → 失败 30s 自动回滚（含迁移 down） | 断网模拟下载失败，旧版本继续可用；升级后明细不丢 |
| **支持包** | `gatehubctl support-bundle`：脱敏日志 + 配置骨架 + 指标快照 + 迁移状态 + `doctor` 输出，一个 tar.gz | 包内不含任何密钥明文（自动断言，命中即中止） |
| **诊断页** | `/admin/系统` 显示版本、迁移版本、配置哈希、队列 lag、CDN 状态、依赖连通性、升级可用性 | 与 `doctor` 输出一致 |

**为什么不做 SQLite**：宁可要求一个 MySQL，也不引入第二套 SQL 方言与一致性路径（违反 ADR-001 的「单一实现」原则）。lite 的 MySQL 由安装脚本容器式/包管理器安装，或用 `--mysql-remote` 指向外部托管库 —— 方便来自「自动装 + 向导」，不来自「减弱数据库能力」。

**支持矩阵（M5 CI 必须全绿）**：Debian 12、Ubuntu 22.04/24.04、Rocky 9、Alma 9、Fedora 40+、Alpine 3.20（静态二进制）、arm64（ARM 云/树莓派）、Docker（distroless 非 root）、Podman。每台机器跑 `tests/e2e-install`：装 → 首调用 → 升级 → 回滚 → 卸载，并记录耗时。

---

## 17. 测试策略与验收

| 层 | 内容 | 工具 |
|---|---|---|
| 单元 | 计费算法、预扣/结算、验签、SSE 解析器、路由权重、错误映射、真实 IP 解析、CDN purge 决策 | `go test -race`，覆盖率 ≥ 70%（`quota`/`billing`/`payment`/`security` ≥ 85%） |
| 集成 | 用 `httptest` 假上游：流式/非流式/超时/中断/429/畸形 SSE；MySQL/Redis 用 testcontainers | `go test -tags=integration` |
| 契约 | `api/openapi.yaml` lint + TS 客户端生成 diff 检查 | redocly / openapi-typescript |
| 前端 | 关键流（注册→建令牌→充值→查用量）Playwright；axe 无障碍检查；Lighthouse CI 预算 | Playwright |
| 压测 | 单机四场景（12 节）+ 多机线性度/全局限流一致性（16.6）+ 经 CDN 的流式验收（16.7） | k6 |
| 混沌 | `kill -9` 副本、Redis 主从切换、MySQL 只读闪断、上游 50% 错误、时钟偏移、CDN 回源 502（走直连降级） | 脚本 + 手工 |
| 安全 | `govulncheck`、`npm audit`、依赖许可扫描、越权用例集、伪造 `XFF` 绕过 IP 白名单、回调重放 ×100、并发兑换同一卡密、密钥缺失拒绝启动 | CI |
| SEO | sitemap 全量可访问、canonical 自指、结构化数据校验（Rich Results）、`noindex` 生效、ISR 改价 purge 生效时间 ≤ 2 分钟 | 脚本 + Search Console |

**里程碑验收（Definition of Done）**：功能可用 + 单测/集成过 + 指标与日志齐 + 文档更新（含 docs 页与 runbook）+ 迁移可回滚 + 前端 Lighthouse ≥ 90（性能/SEO/无障碍）。

---

## 18. 里程碑与排期

假设 1 名后端 + 1 名前端（可并行），M5 起加 0.5 名运维/安全；后端为主路径；每周 5 天，含缓冲。若只 1 人，M3 前端与 M6 可后置，总周期约 22 周。

**从第一行代码起就以「多实例」为默认假设**：限流、缓存、预扣、渠道状态全部定义为 Go interface（`Limiter`、`Cache`、`QuotaStore`、`ChannelState`），同时提供 `local` 与 `redis` 两种实现，`runtime.mode` 只负责装配。这样 M6 是「打开配置 + 压测验证」，而不是「重构」。同理，前端两条 preset 共用同一套 `routeRules` 常量，切换零代码改动。

| 阶段 | 周期 | 交付物 | 验收 |
|---|---|---|---|
| **M0 骨架** | 第 1–2 周 | 仓库结构、koanf 配置、chi 路由、gorm-less sqlc + migrate、登录鉴权、令牌 CRUD、日志/指标骨架、Makefile、CI | `go run` 起服务，`/healthz` 通，迁移可上可下，CI 绿 |
| **M1 数据面** | 第 3–5 周 | OpenAI 适配器、SSE 转发、usage 提取、渠道 CRUD/路由、限流、预扣结算（最小可用）、mock 上游压测 | curl 跑通 chat 流式/非流式；500 QPS 无错；预扣不泄漏 |
| **M2 商业化** | 第 6–8 周 | 易支付下单/回调/查单/关单、订单状态机、卡密、分销两级、提现、发票/对公、账单与明细 API、对账任务 | 沙箱支付全链路通；重复回调不重复入账；对账 0 差异 |
| **M3 前端** | 第 6–9 周（并行） | 设计系统与组件层、营销首页、定价页、模型目录与详情、文档、登录注册、控制台（仪表盘/令牌/充值/用量/分销/发票）、管理后台 | 页面全可用；Lighthouse ≥ 90；SEO 结构化数据校验通过 |
| **M4 多协议与容错** | 第 9–10 周 | Anthropic/Gemini/Azure/custom 适配器、熔断、重试、粘性会话、渠道健康探测、模型同步、价格热更新 | 三协议互通测试通过；熔断注入测试通过 |
| **M5 部署与安全基线** | 第 11–12 周 | install.sh（含升级/回滚/卸载/离线包）、**lite 单进程 + 浏览器配置向导 + `gatehubctl doctor`**、systemd units、Caddy 模板、备份恢复、Docker 备选、runbook、观测栈可选安装；安全基线（14.2–14.4、14.7–14.9）落地 + 越权用例集 + 回调重放测试；21.3 备案材料并行提交 | 7 种发行版一键安装 e2e 全绿（含 arm64），**lite 模式 ≤ 5 分钟首调用成功**；升级演练回滚成功；安全验收清单全绿 |
| **M6 多机与 CDN** | 第 13 周 | `cluster` 模式（全局限流/预扣/熔断共享、队列多消费者、配置一致性、滚动升级）、LB 配置模板、K8s 清单与 HPA/PDB、CDN 接入（缓存规则、SSE bypass、源站保护、purge 联动）、故障演练脚本 | 8 副本线性度 ≥ 85%；跨实例令牌限额误差 < 2%；CDN 边缘 SSE 首块 ≤ 1s 且无攒批；kill 副本在途错误率 < 0.5% |
| **M7 压测与发布** | 第 14–15 周 | 压测报告与调优、安全自查、SEO 提交（sitemap/索引）、灰度发布流程（1→10%→100%）、文档定稿、双 CDN 容灾演练 | 达到第 2 节全部 SLO（含多机与 CDN 行）；无 P0 缺陷；灰度回滚演练成功 |

> 并行建议：M1 后半段即可让前端接手「定价页 + 模型页」，用 mock API 先行；M2 与 M3 大量并行。

---

## 19. 风险与对策

| 风险 | 影响 | 对策 |
|---|---|---|
| 上游协议频繁变更 | 适配器失效 | 适配器隔离 + 契约测试 + 渠道健康探测快速摘除 + 可配置参数改写 |
| 计量不准导致超支 | 资损 | 预扣悲观 + 结算差额 + 每小时对账 + 差异化倍率留 buffer（默认 +3% 安全边际，可关） |
| 流式连接泄漏 | 内存/端口耗尽 | 全局在途上限、context 超时（硬上限 max 600s）、压测长稳 |
| 支付回调伪造/漏单 | 资损/客诉 | 验签+金额校验+查单兜底+人工补单入口+全量报文留档 |
| SEO 页面价格过期 | 客诉 | ISR + 改价 webhook revalidate + 页面展示 `价格更新时间` |
| 单机 MySQL 成为瓶颈 | 性能 | 计量异步批量、读写分离预留、分区裁剪、SQLite 不做（用户已定 MySQL） |
| 分销刷单 | 资损 | 冷却期 7 天 + 设备/IP/支付账号聚类 + 人工审核队列 + 单日上限 |
| 密钥泄露 | 严重 | 加密落库、最小权限展示、二次鉴权、审计、支持轮换 `key_version` |
| CDN 缓冲 SSE 导致「假死」 | 核心功能不可用 | 强制 bypass + 关闭压缩/优化 + 发布前 `curl -N` 边缘验收用例 + 无法满足时切直连子域（配置项 `cdn.sse_direct_fallback`） |
| 多实例限流失真 | 额度超发/资损 | 全局 Redis 桶 + 本地桶仅降级 + 超发误差测试纳入 CI 压测 |
| 配置漂移（副本间不一致） | 行为不可预测 | `config_version/hash` 写入 `/readyz`，不一致实例不注册；配置集中管理 + 启动校验签名 |
| 源站 IP 泄露被直打 | 绕过 CDN/WAF，源站瘫痪 | 独立回源域名 + 防火墙仅放 CDN 段 + mTLS/共享头 + 定期泄露扫描 + 换 IP runbook |
| 滚动升级中迁移不兼容 | 停机/数据错乱 | expand/contract 迁移法 + 迁移前置检查 + 自动回滚（二进制+迁移） |
| 时钟漂移 | 签名验签失败、限流窗口错乱 | chrony 必装 + 偏移 > 2s 告警 + 验签容差 ±5min |
| CDN 计费（API 流量走 CDN 成本高） | 成本失控 | `/v1/*` 默认直连或仅用「TCP/TLS 加速」不缓存档；流量告警阈值；账单周报 |
| 内地备案/合规缺失 | 服务不可上线 | M5 前完成备案与许可证评估；提供「仅境外节点」部署模式作为过渡 |
| 组件多导致装不起来 | 客户直接流失，转化率杀手 | **lite 单进程**（无 Node/无 Caddy/无独立 worker）+ `--with-deps` 自举 + `doctor` 预检 + 浏览器向导；7 种发行版跑一键安装 e2e 进 CI |
| 向导/安装脚本被公网滥用 | 被抢占初始化 | `/install` 仅本机与 `--wizard-allow` 白名单可访问；已初始化后关闭；10 分钟闲置退出；初始化动作写审计 |

---

## 20. 配置样例（`/etc/gatehub/config.yaml`）

```yaml
site:
  domain: example.com                  # 真实域名替换此处
  www: https://www.example.com         # 营销（CDN 缓存）
  api: https://api.example.com         # /v1/* 直连不缓存
  console: https://console.example.com # 控制台 + /api 同域反代
  admin: https://admin.example.com     # 独立域名 + IP 白名单
  origin: https://origin-a1b2.example.com   # 回源专用，不进任何公开链接
  api_direct: https://api-direct.example.com # SSE 直连兜底
server:
  addr: 127.0.0.1:8420
  read_header_timeout: 10s
  idle_timeout: 90s
  max_inflight: 8000
  trusted_proxies: ["127.0.0.1/32", "10.0.0.0/8", "172.16.0.0/12"]
  trust_cdn_segments: true         # 自动拉取 CDN 官方网段，24h 刷新
  origin_token_file: /etc/gatehub/origin.token   # 回源共享头，可与 mTLS 二选一
db:
  dsn: "gatehub:***@unix(/run/mysqld/mysqld.sock)/gatehub?parseTime=true&loc=UTC&interpolateParams=true"
  max_open: 64
  max_idle: 32
  reader_dsn: ""            # 可选只读
redis:
  addr: "127.0.0.1:6379"
  db: 0
  pool_size: 128
auth:
  jwt_secret_file: /etc/gatehub/master.key
  access_ttl: 15m
  refresh_ttl: 168h
  key_pepper_file: /etc/gatehub/pepper.key
crypto:
  master_key_file: /etc/gatehub/master.key
billing:
  currency: CNY
  micro_per_yuan: 1000000
  default_ratio: 1.0
  safety_margin: 0.03
  charge_on_client_error: false
  charge_on_upstream_error: false
pricing:
  cache_ttl: 60s
  hot_reload: true
routing:
  retry_max: 2
  retry_budget_ms: 3000
  circuit_error_rate: 0.5
  circuit_min_samples: 20
  circuit_open_sec: 60
  circuit_max_open_sec: 600
  affinity_ttl: 30m
ratelimit:
  local_bucket: true
  redis_bucket: true
  global: true               # cluster 模式必须为 true
  local_fallback_on_redis_down: true
  local_fallback_factor: 2.0 # 降级时阈值放宽倍数，响应头标记 X-GateHub-Degraded
  default_token_qps: 20
  default_user_qps: 50
payment:
  epay:
    enabled: true
    gateway: "https://pay.example.com"
    pid: "1000"
    key: ""                  # 或用 key_file
    sign_type: MD5            # MD5 | RSA
    platform_public_key_file: ""
    methods: ["alipay","wxpay","qqpay"]
    notify_url: "https://api.example.com/api/v1/pay/epay/notify"
    return_url: "https://api.example.com/console/recharge"
    order_ttl: 15m
affiliate:
  level1_ratio: 0.08
  level2_ratio: 0.02
  settle_cooling_days: 7
  min_withdraw_micro: 10000000   # 10 元
usage:
  stream_maxlen: 1000000
  batch_size: 500
  flush_interval: 200ms
  sample_when_lag_over: 50000
seo:
  site_url: "https://api.example.com"
  default_title: "GateHub - 统一 AI API 网关"
  revalidate_token: "<随机>"
runtime:
  mode: cluster              # single | cluster
  instance_id: auto          # 启动时生成 uuid，用于队列消费者名与日志
  worker_embedded: false     # single 模式下为 true
  config_version: "2026-12-15.1"
  config_hash_check: true    # /readyz 暴露，编排层据此注册
  region: cn-east
  ntp_check: true            # 偏移 > 2s 告警
cache:
  cdn:
    enabled: true
    provider: aliyun                 # 主 CDN（内地节点，需备案）
    secondary_provider: cloudflare   # 备 CDN（海外 + 应急），purge 双通道
    purge_api_token_file: /etc/gatehub/cdn.token
    purge_on_pricing_change: true
    purge_paths: ["/", "/pricing", "/models/*", "/sitemap-models.xml"]
    sse_direct_fallback: true      # CDN 无法透传流式时切直连子域
    edge_rate_limit_hint: true     # 边缘粗限流开关提示（实际规则在 CDN 控制台）
  local_ttl: 30s
  invalidate_via_pubsub: true
queue:
  mode: redis_streams
  consumer_group: gatehub
  consumers_per_instance: 2
  shard_by: user_id_mod_8     # 大流量下按用户分片，保证同一用户的明细顺序
  spill_dir: /var/lib/gatehub/spill
  spill_max_mb: 2048
observability:
  metrics_addr: 127.0.0.1:8420
  otel_endpoint: ""
  log_level: info
  log_prompt: false
```

---

## 21. 决策基线（v1 全部已定，按此执行）

> 本节取代原「待确认项」：16 项全部取推荐值并已落到各章节。如需变更，改此表并在 23 节追加一条 ADR。**真正还需要你后补的只有三样**：真实域名、易支付商户信息、首台服务器规格（见 21.2）。

| # | 事项 | 定值 | 落在哪节 |
|---|---|---|---|
| D-01 | 站点名 / 主域 | `GateHub`、`example.com`（占位，替换为真实域名） | 13.2 / 20 |
| D-02 | 计价 | CNY 微元整数存储；默认只显示「元」；USD 折算仅在设置项开启时出现在营销页 | 7.2 / 9 |
| D-03 | 分组与倍率 | `default 1.00` / `vip 0.85` / `svip 0.75` / `free 1.00`（rpm 3、首日 5 元额度）；**不自动升降级**，由后台 + 风控脚本人工调整 | 6.2 / 9 |
| D-04 | 注册政策 | 开放注册 + 邮箱验证默认开启 + 图形验证码；同 IP 24h ≤ 5；一次性邮箱域名黑名单 | 14.6 |
| D-05 | 充值比例 | 1 元 = 1 元额度；首充赠 10%；阶梯「满 100 送 15 / 满 500 送 100」（后台可改） | 9.1 |
| D-06 | 分销 | 两级 8% / 2%，结算冷却 7 天，最低提现 10 元，自返佣与同 IP 上下级拦截 | 9.3 |
| D-07 | 通知 | SMTP（必需）+ 站内信；Telegram / 企业微信 Webhook 作为可选适配器（接口预留，v1 不内置 UI） | 9 / 15 |
| D-08 | 上游首批 | OpenAI / Anthropic / Gemini / Azure / OpenAI-compatible；Bedrock、Vertex、国内厂商走 `custom` JSON 映射，v1 不做专用适配器 | 7.5 |
| D-09 | 发布通道 | GitHub Release 主 + 国内对象存储镜像（`--mirror`）；安装脚本校验 SHA256 + 签名 | 16.2 / 14.9 |
| D-10 | Nuxt 形态 | **兼容双形态**：`node-server` 默认 / `static` 可选，一份代码 | 3.4 / 13.1 |
| D-11 | CDN 供应商 | **主：阿里云 CDN（内地节点）；备：Cloudflare（海外 + 应急）**；purge 双通道；`/v1/*` 永久 bypass | 16.7 |
| D-12 | 部署区域 | 内地主站单区域（华东或华南二选一）+ 备案前置；海外靠 Cloudflare 加速回源，**不建境外独立集群** | 16.0 / 21.3 |
| D-13 | 规模基线 | 起步 3 副本（2C4G）+ MySQL 8C16G 单主 1 只读 + Redis Sentinel 3 节点；设计上限 8 副本，HPA 预留 12 | 16.6 |
| D-14 | 域名规划 | 五域分离，见 21.1 | 14.7 / 16.7 |
| D-15 | 2FA | `admin`/`root` 强制；普通用户可选，但**提现 / 改密 / 查看完整 Key / 导出数据必须 step-up 2FA** | 14.2 |
| D-16 | SSE 兜底 | 保留 `api-direct.example.com` 直连；CDN 验收不通过即自动切直连并打 `X-GateHub-Route: direct` | 16.7 |

### 21.1 域名规划（已定）

| 域名 | 用途 | 缓存 | 访问控制 |
|---|---|---|---|
| `www.example.com` | 营销 / 定价 / 模型目录 / 文档 / 博客 | CDN 缓存（按 16.7 表） | 公开 |
| `api.example.com` | `/v1/*` API 入口 | **不缓存** | 令牌鉴权 + 边缘粗限流 |
| `console.example.com` | 用户控制台；其 `/api/*` 同域反代到网关（零 CORS） | HTML 不缓存、静态资源缓存 | 登录态 + CSRF |
| `admin.example.com` | 管理后台 | 不缓存 + `noindex` | IP 白名单 + 强制 2FA |
| `origin-<rand>.example.com` | CDN 回源专用 | 不缓存 | 仅 CDN 段 + mTLS / 共享头 |
| `api-direct.example.com` | SSE / 直连兜底 | 不缓存 | 令牌鉴权 |

### 21.2 需要你后补的三样（其余全定）

1. **真实域名**（替换 `example.com`）+ 证书通知邮箱。
2. **易支付商户信息**：网关地址、`pid`、`key`（或用平台 RSA 公钥）。
3. **首台服务器**：默认 4C8G / 100GB SSD / 带宽 ≥ 5Mbps，Debian 12 或 Ubuntu 24.04。

### 21.3 备案与上线前置清单（内地部署必须，M5 前完成）

- [ ] 域名实名认证完成且注册满 3 个月
- [ ] 主体资质（个人/企业）+ 网站备案（服务类目：「技术服务平台 / API 服务」）
- [ ] 服务器为内地节点，接入服务商备案系统
- [ ] 备案期间不使用内地 CDN 节点、不对外营业（只跑内测）
- [ ] `/legal/{terms,privacy,refund,aup}` 上线，含举报入口与 24h 响应承诺
- [ ] 评估是否需要 ICP 经营许可证（涉及向公众收费的技术服务建议办理）
- [ ] 模型清单自查：不默认上架未在内地合规的境外模型（后台「仅允许指定模型」开关默认收紧）

---

## 22. 立即开始的下一步（可直接执行）

1. 建仓库骨架与 `Makefile`、CI（`lint + test + build`），落地 `migrations/0001_init.sql`（第 6 节 DDL）。
2. 实现 `internal/config` + `cmd/gateway` 最小服务（`/healthz`、`/readyz`、`/metrics`）。
3. 实现鉴权中间件 + 令牌 CRUD（含 Argon2id 注册登录），用 `httptest` 验收。
4. 打通「假上游 chat 流式转发」端到端（第 7.1 链路 1–8 步），先不做计费，验证 SSE 不缓冲。
5. 接计量（usage stream + 批量落库）与预扣结算，跑 500 QPS 压测拿到基线。
6. 前端并行启动：design tokens + 布局 + 定价页（读 mock API），先把 SEO 骨架与 sitemap 打通。
7. 多机就绪（从 M0 就铺路，不在 M6 补）：① `/readyz` 返回 `{instance_id, config_hash, db_version}`；② 限流/缓存/预扣走 interface；③ 所有定时任务用 Redis 租约（`SETNX` + TTL）保证单实例执行；④ 日志带 `instance_id`；⑤ `runtime.mode` 配置项与 `local/redis` 双实现同时进 CI。
8. CDN 就绪（M3 前端出来即接）：① 源站响应头按 16.7 缓存表写好；② 上线前跑 `curl -N` 边缘验收脚本；③ 准备 `api-direct.example.com` 直连兜底；④ 防火墙只放 CDN 回源段并验证一次「从非 CDN 段直连被拒」。
9. 部署便利性从 M0 铺路（不要留到 M5）：① `web/.output/public` 用 `go:embed` 打进二进制，先把 lite 模式的空壳跑起来；② 配置分层 + 默认值先写好（空配置能启动并提示向导）；③ `gatehubctl doctor` 先交付「只检查不修复」最小版；④ `install.sh` 骨架在本地 Debian 容器里跑通一次；⑤ CI 加一条 `e2e-install` 冒烟（Docker-in-Docker）。

---

## 23. 决策记录（ADR 摘要）

> 本节记录「反复敲定」后定下的硬决策。每条含**代价**与**复活条件** —— 只有复活条件成立时才允许重新讨论，避免反复摇摆。

| 编号 | 决策 | 理由 | 代价 / 复活条件 |
|---|---|---|---|
| ADR-001 | **兼容双形态**：后端单二进制 + 配置，前端 `node-server` 与 `static` 双构建共用页面代码 | 一套代码覆盖单机→多机→CDN，升级路径单向可回退 | 代价：`routeRules` 与 `prerenderRoutes` 必须收敛成常量表；复活条件：出现两种形态性能无法兼顾的实测证据 |
| ADR-002 | **多实例为默认假设**：所有共享状态走 Redis，本地只做 TTL ≤ 30s 的加速缓存 | 避免 M6 重构；单机也能跑（Redis 本地实例） | 代价：单机形态多一跳 Redis RTT（约 0.2ms，可接受）；复活条件：无 |
| ADR-003 | **CDN 只缓存静态与 HTML，`/v1/*` 永久 bypass** | SSE 被缓冲即功能故障；API 流量走 CDN 成本高且无收益 | 代价：API 流量不享受边缘抗 D（用 WAF 规则 + 源站清洗补）；复活条件：CDN 提供可验证的流式透传 SLA |
| ADR-004 | **安全 fail-closed 且默认开启**：审计写失败即拒绝操作、`master.key` 缺失拒绝启动、IP 白名单不通过返回 404 | 少一次资损胜过少一次便利 | 代价：熟手操作偶尔被拦（提供 root 紧急通道 + 审计）；复活条件：无 |
| ADR-005 | **计量异步 + 预扣悲观 + 每小时对账** | 热路径不写 MySQL，额度不超支 | 代价：极端故障下可能出现「少收」而非「多收」（对账可补）；复活条件：无 |
| ADR-006 | **MySQL 单主写，多地域只做就近读/就近回源**，不做多写 | 多写带来的对账与冲突成本远超收益 | 代价：跨地域写入延迟（写操作低 QPS，可接受）；复活条件：单主写入成为实测瓶颈（> 3000 TPS 持续） |
| ADR-007 | **易支付 + 卡密 + 对公**三通道，v1 不接官方直连 | 覆盖国内外主流收款，开发成本最低 | 代价：依赖第三方聚合的稳定性（用查单兜底 + 人工补单）；复活条件：官方直连成为主要营收来源 |
| ADR-008 | **CDN 双通道**：主阿里云（内地）+ 备 Cloudflare，purge 走 `CDNPurger` 接口（`Purge`/`PurgePrefix` 两个方法） | 内地是主战场且备案可控；海外与内地回源抖动用 Cloudflare 兜底；厂商差异收敛到 2 个方法 | 代价：两套账号与 API 维护；复活条件：主 CDN 不可用或备案受阻 |
| ADR-009 | **五域分离 + step-up 2FA**：admin 独立域名 + IP 白名单；提现/改密/看 Key/导出/删号/关 2FA 六类操作强制 5 分钟内重新验证 | 把「一次登录后的无限权限」压到最小；日常体验不受影响 | 代价：敏感操作多一步（6 位码）；复活条件：出现大规模客户流失证据，则退为「仅管理员 step-up」 |
| ADR-010 | **规模基线**：3 副本起步（2C4G）、设计上限 8（HPA 预留 12）、MySQL 单主 + 1 只读、Redis Sentinel 3 | 成本与复杂度平衡，先满足万级 QPS | 代价：超 8 副本需引分库/多主；复活条件：长期稳定 > 8 副本或单库写入 > 3000 TPS |
| ADR-011 | **lite 单进程 + 浏览器配置向导；坚持单一 MySQL，不做 SQLite** | 部署门槛是转化率第一杀手；单实现保证一致性（ADR-001） | 代价：lite 下模型页为预渲染（价格靠定时重建 + purge），控制台走 SPA；复活条件：lite 用户占比 > 80% 且要求实时价格，则改默认 `--full` |

### 版本记录

- **v0.1**（初版）：产品定位、技术选型、MySQL 表设计、转发与计费链路、商业化模块、设计系统、SEO、单机部署、单机压测、14 周里程碑。
- **v0.2**（本次修订，按「兼容方案 + 多机 + CDN + 安全」四点敲定）：
  1. 新增 **3.4 兼容设计原则**（后端形态矩阵、前端 preset 矩阵、协议与存储兼容约束）。
  2. 第 2 节 SLO 增 4 行：水平扩展线性度、滚动升级零停机、CDN 指标、限流一致性。
  3. 7.1 限流补多机语义与边缘/网关两层职责；7.3 补消费者分片、`XAUTOCLAIM` 接管、spill 降级。
  4. 第 14 节安全由「一页表格」扩为 **14.1–14.10**（威胁模型、凭据、信封加密、应用面、网络与边缘、反滥用、后台加固、数据合规、供应链、应急 runbook + 安全验收清单）。
  5. 第 16 节重构为 **部署架构：单机/多机/多地域+CDN**，新增 16.0 形态选择、16.6 多机细则（LB 配置、全局状态清单、时钟、expand/contract 迁移、容量公式、故障矩阵）、16.7 CDN 细则（缓存表、SSE 硬性要求 8 条 + 验收脚本、真实 IP 信任链、源站隐藏、purge 联动、内地合规、CDN 观测）。
  6. 17 节测试表扩为 8 行（含 CDN/多机/SEO/混沌注入用例）。
  7. 18 节里程碑由 6 段改为 7 段（M5 拆出安全基线，新增 M6 多机与 CDN、M7 压测发布，总 15 周），并写明「多实例从第一行代码起」。
  8. 19 节风险表增 9 条（SSE 假死、限流失真、配置漂移、源站泄露、迁移兼容、时钟漂移、CDN 计费、备案合规）。
  9. 20 节配置样例增 `runtime` / `cache.cdn` / `trusted_proxies` / `queue.shard_by` 等 30 余项。
  10. 21 节待确认项由 10 条更新为 16 条（第 10 条已决策，新增 CDN 供应商、内地部署、多机规模、域名规划、2FA 范围、SSE 直连兜底 —— 已于 v0.3 全部闭环）。

- **v0.3**（本轮，「都按你认为好的来」→ 全部待确认项闭环）：
  1. 第 21 节由「待确认项」改为 **决策基线**：D-01–D-16 全表定值 + 21.1 五域规划 + 21.2 三样后补 + 21.3 备案前置清单。
  2. 14.2 增 **step-up 2FA**（六类敏感操作，5 分钟票据，绑定 `jti`）。
  3. 16.7 增**供应商定值**（主阿里云 / 备 Cloudflare）与 `CDNPurger` 两方法抽象，明确唯一厂商定制点。
  4. 20 节配置增 `site.*` 六个域名字段与 CDN 主备双通道字段。
  5. 23 节增 **ADR-008（CDN 双通道）/ ADR-009（五域分离 + step-up 2FA）/ ADR-010（规模基线）**。

**下一步**：M0 立即开工（22 节 1–9 条）；只等你补 21.2 的三样信息（域名、易支付参数、服务器规格），缺失期间全部用占位符推进，不阻塞。

- **v0.4**（本轮「要方便部署」）：
  1. 16.0 形态表拆出 **A. lite 单进程**（默认推荐，2C4G 最低 2C2G）与 **A2. 单机完整**（Caddy + Nuxt SSR）。
  2. 3.4 后端形态矩阵增「进程数」「前端产物」两行，明确 lite 用 `go:embed` 内嵌预渲染站点。
  3. 16.2 重写为**三条部署路径**（一键脚本 / Docker 一条命令 / 离线包）+ 13 步幂等安装序列 + 脚本自检项。
  4. 新增 **16.8 部署便利性（DX）专项**：lite 模式、依赖自举、浏览器配置向导、配置分层、`doctor` 体检、一键备份/升级/支持包、诊断页、支持矩阵与 e2e 安装测试；并明确**不做 SQLite** 的理由。
  5. 19 节风险表增 2 条（组件多导致装不起来、`/install` 被公网滥用）。
  6. 18 节 M5 交付物与验收改为「lite ≤ 5 分钟首调用 + 7 发行版 e2e 全绿」。
  7. 22 节新增第 9 条：部署便利性从 M0 铺路（embed、配置分层、doctor 最小版、install.sh 骨架、e2e 冒烟）。
  8. 23 节增 **ADR-011（lite 单进程 + 向导，不做 SQLite）**。