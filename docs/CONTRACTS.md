# GateHub 内部契约（冻结版 v1）

> 本文件是并行开发的唯一真源。**已冻结的接口、类型、文件名不得修改**；如确需变更，先在本文件追加"变更记录"再改代码。
> 所有编码风格：Go 1.24+，包注释中文，错误一律用 `model.GatewayError`（对外）与 `fmt.Errorf(...%w)`（内部）。
> 禁止：跨包直接读环境变量、在 handler 里写 SQL、绕过 quota 包直接改余额。

## 1. 代码地图与责任边界

| 目录 | 责任 | 负责 |
|---|---|---|
| `internal/model` | 领域实体、错误码（已冻结） | 基线 |
| `internal/config` | 配置结构与加载（已冻结） | 基线 |
| `internal/store` | 仓储接口（已冻结） | 基线 |
| `internal/store/mem` | 内存实现（本地可跑） | S1 |
| `internal/store/mysql` | MySQL 实现 | S2 |
| `internal/cache` | 缓存接口 + memory（已冻结）+ redis | S1 补 redis |
| `internal/ratelimit` | 限流接口 + memory（已冻结）+ redis | S1 补 redis |
| `internal/security` | Argon2id/API Key/AES-GCM（已冻结） | 基线 |
| `internal/sse` | SSE 解析器（已冻结） | 基线 |
| `internal/billing` | 计费算法（已冻结） | 基线 |
| `internal/quota` | 预扣/结算接口（已冻结）+ 实现 | S6 |
| `internal/upstream` | 适配器契约（已冻结）+ 各厂商实现 | S5 |
| `internal/catalog` | 目录/定价读服务（已冻结） | 基线 |
| `internal/auth` | 鉴权契约（已冻结）+ 服务实现 | S3 |
| `internal/httpapi` | HTTP 装配（server.go 已冻结）+ 控制面 handler | S4 |
| `internal/proxy` | 数据面转发实现（httpapi.DataPlane） | S6 |
| `internal/routing` | 渠道路由/熔断/重试 | S6 |
| `internal/usage` | 计量事件 sink（批量落库） | S6 |
| `internal/payment` | 易支付签名/验签/下单/回调解析 | S7 |
| `internal/affiliate` | 两级分销佣金 | S7 |
| `web/` | Nuxt 4 前端 | S8 |

## 2. 已冻结的构造函数签名（必须一字不差）

```go
// internal/store/mem
func Open(ctx context.Context, cfg *config.Config) (*Store, error)

// internal/store/mysql
func Open(ctx context.Context, cfg *config.Config) (*Store, error)

// internal/cache
func NewRedis(ctx context.Context, cfg *config.Config) (*Redis, error) // 实现 Cache 接口

// internal/ratelimit
func NewRedisLimiter(ctx context.Context, cfg *config.Config) (*RedisLimiter, error) // 实现 Limiter 接口

// internal/auth
type ServiceDeps struct {
    Cfg       *config.Config
    Store     store.Store
    Cache     cache.Cache
    Log       *slog.Logger
    Pepper    string // API Key 哈希 pepper（32+ 字节）
    JWTSecret []byte // 会话签名密钥（32 字节）
}
func NewService(deps ServiceDeps) (*Service, error) // 实现 auth.Service 接口

// internal/quota
func New(cfg *config.Config, st store.Store, ch cache.Cache, log *slog.Logger) (*Service, error) // 实现 quota.Service

// internal/usage
func NewSink(cfg *config.Config, st store.Store, log *slog.Logger) *Sink
func (s *Sink) Enqueue(ev model.UsageEvent)      // 非阻塞，满则丢弃并计数
func (s *Sink) Run(ctx context.Context) error     // 批量 flush，ctx 取消时排空
func (s *Sink) Lag() int64

// internal/routing
type Router struct{ /* ... */ }
func NewRouter(cfg *config.Config, st store.Store, ch cache.Cache, log *slog.Logger) *Router
func (r *Router) Pick(ctx context.Context, modelSlug, group string, exclude []uint64) (*model.Channel, error)
func (r *Router) ReportSuccess(channelID uint64)
func (r *Router) ReportFailure(channelID uint64, code model.ErrorCode)

// internal/upstream
func Registry() map[string]Adapter
func Get(kind string) (Adapter, bool)

// internal/proxy
type Deps struct {
    Cfg     *config.Config
    Log     *slog.Logger
    Store   store.Store
    Cache   cache.Cache
    Limiter ratelimit.Limiter
    Quota   quota.Service
    Auth    auth.Service
    Catalog *catalog.Service
    Sink    *usage.Sink
    Router  *routing.Router
}
func New(d Deps) (*Server, error) // 实现 httpapi.DataPlane

// internal/payment
func NewEpay(cfg config.EpayConfig) (*Epay, error)
func (e *Epay) BuildPayURL(orderNo string, amountMicro int64, method, subject string) (string, error)
func (e *Epay) VerifyNotify(form map[string]string) (*NotifyResult, error)
func (e *Epay) QueryOrder(ctx context.Context, orderNo string) (*NotifyResult, error)

// internal/affiliate
func New(cfg *config.Config, st store.Store, log *slog.Logger) *Service
func (s *Service) OnOrderPaid(ctx context.Context, order *model.Order) error
func (s *Service) SettleDue(ctx context.Context, now time.Time, limit int) (int, error)
```

## 3. 数据面（S6）必须实现的语义

1. 入口 `/v1/chat/completions`、`/v1/completions`、`/v1/embeddings`、`/v1/responses`、`/v1/images/generations`、`/v1/audio/*`、`/v1/messages`、`/v1/models`、`/v1beta/models/{model}:generateContent`。
2. 顺序：鉴权（`auth.AuthenticateAPIKey`）→ 模型白名单 → 限流（令牌 QPS + 用户 QPS）→ 定价查询 → 预扣（`quota.Reserve`）→ 路由（`routing.Pick`）→ 转发 → 结算（`quota.Settle`）/失败 `Release` → `Sink.Enqueue`。
3. 流式：每收到一个 SSE event 立即 `Flush`；响应头 `Content-Type: text/event-stream`、`Cache-Control: no-store, no-transform`、`X-Accel-Buffering: no`。
4. 上游错误：可重试码在「未写出任何字节」时换渠道重试，最多 `routing.retry_max` 次；4xx 直接透传不重试。
5. 客户端断开：捕获 write error → 取消上游 context → 按已解析 usage（或估算）结算，不退款全款。
6. 响应头回填：`X-Request-Id`、`X-GateHub-Channel`、`X-GateHub-Cost`、`X-GateHub-Usage-Estimated`、`X-RateLimit-*`。
7. 失败计费规则：`charging_on_upstream_error=false` 时 5xx 不收费；4xx 默认不收费。

## 4. 控制面（S4）路由清单（必须全部挂载）

```
POST /api/v1/auth/register|login|refresh|logout
GET  /api/v1/user/me            PATCH /api/v1/user/me
POST /api/v1/user/password
GET  /api/v1/user/dashboard
GET|POST /api/v1/tokens         PATCH|DELETE /api/v1/tokens/{id}
POST /api/v1/tokens/{id}/rotate
GET  /api/v1/usage/logs|summary GET /api/v1/pricing  GET /api/v1/models
GET|POST /api/v1/orders         GET /api/v1/orders/{no}  POST /api/v1/orders/{no}/cancel
POST /api/v1/redemptions/redeem POST /api/v1/pay/epay/notify
GET  /api/v1/affiliate/summary|commissions
GET|POST /api/v1/withdrawals    GET|POST /api/v1/invoices
GET  /api/v1/notifications      POST /api/v1/notifications/read
# 管理端（/api/v1/admin/*，角色 >= admin；改密钥/改价/退款需 root 或 step-up）
GET|POST|PATCH|DELETE /api/v1/admin/users...
GET|POST|PATCH|DELETE /api/v1/admin/channels... + POST /admin/channels/{id}/test
GET|POST|PATCH|DELETE /api/v1/admin/models|pricing...
GET /api/v1/admin/orders  POST /api/v1/admin/orders/{no}/credit|refund
GET|POST /api/v1/admin/redemptions/batch  POST /api/v1/admin/redemptions/{id}/disable
GET|POST /api/v1/admin/withdrawals/{id}/approve|reject
GET|POST /api/v1/admin/invoices/{id}/issue
GET /api/v1/admin/logs|stats|settings  PATCH /api/v1/admin/settings
```

约定：响应体一律 `{"data": ..., "total": n}`（列表）或裸对象；错误用 `httpapi.writeError`。

## 5. 表与字段约定

- 金额 `BIGINT` 微元；时间 `DATETIME(3)`；软删 `deleted_at`；主键自增，对外用 `uuid`。
- `tokens.key_hash = sha256(pepper‖key)` 的十六进制串（64 字符），与 `security.HashAPIKey` 一致。
- `users.quota_available` 只能由 `store.Users().AddQuota` 更改。
- `usage_logs` 只由 usage sink 批量写入。

## 6. 变更记录

- v1（2026-12-15）：首版冻结。
- v1.1（2026-12-15）：
  1. `internal/auth` 实现类型命名为 `ServiceImpl`（`auth.Service` 已是接口名），`auth.NewService` 返回 `*ServiceImpl`，调用方一律使用 `auth.Service` 接口类型。
  2. JWT 与 UUID 用标准库自实现（`internal/auth/jwt.go`），不依赖 `golang-jwt/jwt/v5`；如需替换只改该文件内的签发/解析函数。
  3. 刷新令牌状态暂存 `Settings` 仓储（键 `refresh:{sha256}`、索引 `refresh:index:{userID}`），无 `refresh_tokens` 表；后续换表只改 auth 内 4 个私有方法。
  4. 分组配置以 `Settings` 键 `usergroup:{name}` 承载（JSON），`store.Settings` 必须支持任意键 Set/Get。
  5. 存储装配在 `internal/store/openstore`（`Open/MigrateUp/MigrateDown/Seed`），避免接口包反向依赖实现子包。
  6. 进程装配在 `internal/app`（`New/Run/Close`），`cmd/gateway` 只负责 flag 与信号。
  7. 本地假上游在 `cmd/mockupstream`，压测脚本在 `tests/k6/scenarios.js`，冒烟脚本在 `tests/smoke.ps1`。