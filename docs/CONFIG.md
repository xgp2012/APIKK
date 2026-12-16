# 配置项说明（`config.yaml`）

> 完整样例见 `config.example.yaml`；本地开发用 `config.local.yaml`。
> 分层优先级：**内置默认值 < YAML 文件 < 环境变量（`GATEHUB_` 前缀，`_` → `.`）< 命令行 flag**。
> 只需 `site.domain` 与 `site.admin_email` 即可启动，其余走默认值。

## site（站点与域名）

| 键 | 默认 | 说明 |
|---|---|---|
| `domain` | `localhost` | 主域名 |
| `admin_email` | `admin@localhost` | 管理员邮箱（引导与告警接收） |
| `www` / `api` / `console` / `admin` | 同 domain | 五域分离时分别配置；`admin` 建议独立域名 + IP 白名单 |
| `origin` | 空 | 回源专用域名（不进任何公开链接） |
| `api_direct` | 空 | SSE 直连兜底域名（CDN 不缓冲问题时的切换目标） |

## server（HTTP）

| 键 | 默认 | 说明 |
|---|---|---|
| `addr` | `127.0.0.1:8420` | 仅监听本机，外网由反代终结 TLS |
| `read_header_timeout` | `10s` | 防慢速头攻击 |
| `read_timeout` / `write_timeout` | `0` | 0 表示不限制（SSE 必须有写超时由 context 控制，不要设 write_timeout 否则长连接会被切断） |
| `idle_timeout` | `90s` | keep-alive 空闲 |
| `max_inflight` | `8000` | 全局在途上限，超限 429 + Retry-After |
| `trusted_proxies` | `127.0.0.1/32` | **只在直连对端落在此段时才采信 XFF/CF 头** |
| `trust_cdn_segments` | `false` | 自动拉取 CDN 官方网段（24h 刷新） |
| `origin_token_file` | 空 | 回源共享头令牌文件（0600） |
| `mode` | `lite` | `lite` / `full` / `cluster` |
| `cors_allow_origins` | `["*"]` | 控制面 `Origin` 白名单；生产请显式列举 |
| `allow_private_upstream` | `false` | 允许渠道 `base_url` 指向环回/私网/明文 http。**生产必须 false**（SSRF 防线）；仅本地联调或纯内网（vLLM/Ollama）开启，云元数据地址始终拒绝 |
| `static_dir` | 空 | 站点来源**覆盖**项。发行二进制默认已把前端产物 `//go:embed` 编进自身（`gatehub -version` 显示 `web_embedded=true`），此时留空即由网关同源托管站点，单二进制单端口即可对外。仅当要在「不重建二进制」的前提下换站点时，才把它指向外部目录（如 `web/.output/public`）；配置了但目录不可用会自动回退内嵌站点。两种来源行为一致：未命中页面回退 `index.html`、`/_nuxt/**` 长缓存、`/v1` 与 `/api` 优先于静态路由 |

## store / db / redis（存储）

| 键 | 默认 | 说明 |
|---|---|---|
| `store.driver` | `memory` | `memory`（本地/单测）或 `mysql`（生产）；**不提供 SQLite**（ADR-011） |
| `db.dsn` | 空 | `user:pass@unix(/run/mysqld/mysqld.sock)/gatehub?parseTime=true&loc=UTC&interpolateParams=true` |
| `db.max_open` / `max_idle` | 64 / 32 | 连接池；`max_open` 应 ≈ 连接数上限 / 副本数 |
| `db.reader_dsn` | 空 | 只读副本（后台报表） |
| `redis.driver` | `memory` | `redis` 时多副本必须开启（限流/预扣/熔断依赖共享状态） |
| `redis.addr` / `password` / `db` | 127.0.0.1:6379 | 支持 cluster 客户端（go-redis v9） |
| `redis.pool_size` | 128 | 单副本连接数 |

## auth / crypto（密钥）

| 键 | 默认 | 说明 |
|---|---|---|
| `auth.key_pepper_file` | 空 | API Key 哈希 pepper（32 字节文件）；缺失则用临时随机值并在启动日志告警（重启后 key 全部失效） |
| `auth.jwt_secret_file` | 空 | 会话签名密钥（32 字节） |
| `auth.access_ttl` / `refresh_ttl` | 15m / 168h | 访问/刷新有效期 |
| `auth.step_up_ttl` | 5m | 敏感操作二次验证票据有效期 |
| `auth.require_2fa_admin` | `false` | 为 `true` 时，未绑定 TOTP 的管理员访问 `/api/v1/admin/*` 一律 403（只能先走 `/user/totp/*` 完成绑定）。生产建议开启 |
| `server.auto_tls` / `auto_tls_domain` | `false` / 空 | 内置 ACME 自动签发证书（lite 形态监听 :443）；`auto_tls_domain` 必须与访问域名一致 |
| `server.acme_cache_dir` | `<用户缓存目录>/gatehub/acme` | ACME 证书与私钥缓存（0700）；必须可写且纳入备份 |
| `crypto.master_key_file` | 空 | 上游密钥 AES-256-GCM 主密钥（32 字节，0600） |

> 三个密钥文件**不应相同**；`install.sh` 会分别生成。

## billing / pricing（计费）

| 键 | 默认 | 说明 |
|---|---|---|
| `billing.micro_per_yuan` | 1000000 | 1 元 = 1e6 微元（内部最小单位） |
| `billing.default_ratio` | 1.0 | 未匹配分组时的倍率 |
| `billing.safety_margin` | 0.03 | 预扣时的安全边际，结算按实际退还 |
| `billing.charge_on_client_error` | false | 4xx（客户端错误）是否收费 |
| `billing.charge_on_upstream_error` | false | 上游 5xx 是否收费 |
| `pricing.cache_ttl` | 60s | 价格缓存；改价走版本号失效 + revalidate webhook |
| `pricing.default_max_tokens` | 4096 | 请求未给 max_tokens 时用于预扣估算 |

## routing（路由与容错）

| 键 | 默认 | 说明 |
|---|---|---|
| `retry_max` | 2 | 未写出字节前的换渠道重试次数 |
| `retry_budget` | 3s | 重试总预算 |
| `circuit_error_rate` | 0.5 | 熔断触发错误率阈值 |
| `circuit_min_samples` | 20 | 最小样本数（防小样本误熔断） |
| `circuit_open_sec` | 60s | 初始打开时长（指数退避至 `circuit_max_open_sec`） |
| `affinity_ttl` | 30m | 渠道亲和（同会话尽量同渠道） |

## ratelimit（限流）

| 键 | 默认 | 说明 |
|---|---|---|
| `global` | false（本地）/ true（多副本） | Redis 全局桶开关 |
| `local_bucket` / `redis_bucket` | true / true | 双层桶 |
| `local_fallback_on_redis_down` | true | Redis 故障时本地降级 |
| `local_fallback_factor` | 2.0 | 降级阈值放宽倍数（响应头 `X-GateHub-Degraded`） |
| `default_token_qps` / `default_user_qps` | 20 / 50 | 未单独配置时的默认值 |

## payment / affiliate（商业化）

| 键 | 默认 | 说明 |
|---|---|---|
| `payment.epay.enabled` | false | 关闭时充值只能走卡密/对公人工 |
| `payment.epay.gateway` | 空 | 易支付网关地址 |
| `payment.epay.sign_type` | MD5 | `MD5` 或 `RSA`（RSA 需 `platform_public_key_file`） |
| `payment.epay.notify_url` | 空 | 必须为公网 HTTPS，且与 `site.api` 一致 |
| `payment.epay.order_ttl` | 15m | 订单超时关单时间 |
| `affiliate.level1_ratio_bps` / `level2_ratio_bps` | 800 / 200 | 一级 8%、二级 2%（基点） |
| `affiliate.settle_cooling_days` | 7 | 返佣冷却期（防刷单） |
| `affiliate.min_withdraw_micro` | 10000000 | 提现门槛（10 元） |

## usage / queue（计量）

| 键 | 默认 | 说明 |
|---|---|---|
| `usage.batch_size` | 500 | 批量落库行数 |
| `usage.flush_interval` | 200ms | 批量刷新间隔 |
| `usage.hold_ttl` | 5m | 预扣超时自动释放 |
| `usage.stream_maxlen` | 1000000 | Redis Streams 上限（当前实现为进程内 sink，保留配置） |
| `queue.mode` | redis_streams | 多机形态的生产队列；lite 用内嵌 sink |
| `queue.spill_dir` / `spill_max_mb` | spill / 2048 | MySQL 故障时落盘缓冲 |

## observability（观测）

| 键 | 默认 | 说明 |
|---|---|---|
| `log_level` | info | debug/info/warn/error |
| `log_format` | json | json/text（本地开发用 text） |
| `log_prompt` | false | **生产禁止开启**（会把 prompt 写入日志） |
| `metrics_addr` | 127.0.0.1:8420 | `/metrics` 仅内网 |
| `otel_endpoint` | 空 | OTLP 采集地址（可选） |

## runtime（形态）

| 键 | 默认 | 说明 |
|---|---|---|
| `mode` | single | `single` / `cluster`；cluster 下必须 `ratelimit.global=true` |
| `instance_id` | auto | 启动生成；用于队列消费者名与日志 |
| `worker_embedded` | true | lite 模式内嵌计量 worker |
| `config_version` / `config_hash_check` | — | `/readyz` 暴露配置指纹，不一致实例不注册（防配置漂移） |
| `region` / `ntp_check` | cn-east / true | 多地域与时钟偏移检查 |

## 环境变量示例

```bash
export GATEHUB_SITE_DOMAIN=api.example.com
export GATEHUB_DB_DSN='gatehub:pw@tcp(127.0.0.1:3306)/gatehub?parseTime=true&loc=UTC'
export GATEHUB_REDIS_DRIVER=redis
export GATEHUB_OBSERVABILITY_LOG_LEVEL=debug
```

> 优先级：命令行 flag（`--listen`、`--mode`、`--store`）> 环境变量 > YAML > 默认值。