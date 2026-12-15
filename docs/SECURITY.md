# GateHub 安全基线落地清单

> 对照 `plan.md` 第 14 节（14.1–14.10），标注每项在代码中的**落点**与**验证方式**。
> 原则：默认拒绝、最小权限、失败关闭（fail-closed）；任何降级必须显式可见（日志 + 指标）。

## 14.2 身份与凭据

| 控制项 | 落点 | 验证 |
|---|---|---|
| 口令 Argon2id（m=64MiB,t=3,p=4） | `internal/security.HashPassword` / `VerifyPassword` | `security_test.go` 往返 + 随机盐 + 错误密码拒绝 |
| 弱口令校验 | `internal/auth` 注册路径内置 30 条字典 | `auth_test.go`（生产需换外置 10 万条字典，见 TODO） |
| 登录失败计数（用户 5/15min、IP 20/15min） | `internal/auth` 用 `cache.Incr` 键 `gh:loginfail:*` | `auth_test.go` 覆盖超限 429 |
| API Key 仅存哈希 | `security.HashAPIKey(pepper‖key)` + `tokens.key_hash` | `security_test.go`；明文只出现在创建响应 |
| 令牌前缀可识别 | `tokens.key_prefix`（`sk-` + 8 位） | 令牌列表响应 |
| JWT 会话 + jti 黑名单 | `internal/auth/jwt.go` + `gh:jti:black:{jti}` | `auth_test.go` 过期/篡改/alg=none 拒绝 |
| 刷新令牌轮换 + 重放检测 | `internal/auth`（sha256 存储、旧记录 revoked） | `auth_test.go` 重放 → 全端下线 |
| step-up 票据（5 分钟） | `auth.IssueStepUp`/`VerifyStepUp`（TOTP 待接） | 骨架返回 501 说明未启用 |
| 令牌最长有效期 | `auth.token_max_age_days`（待强制） | TODO |

## 14.3 密钥与数据加密

| 控制项 | 落点 | 验证 |
|---|---|---|
| 上游密钥 AES-256-GCM 落库 | `security.Cipher` + `channels.api_key_enc` | `security_test.go` 密文不含明文 + 篡改检测 |
| master.key 缺失拒绝启动 | `security.LoadKeyFile`（长度 ≠ 32 直接报错） | `security_test.go` |
| 本地开发临时密钥可见 | `app.New` 写 `EphemeralKeys` 并在启动日志 `WARN` | 启动日志 |
| 日志掩码 | `observability.MaskKey/MaskEmail/MaskIP` | 单元检查 |
| 不记录 prompt/response 正文 | `observability.log_prompt=false` 默认 | 日志抽查 |

## 14.4 应用面防护

| 控制项 | 落点 |
|---|---|
| 请求体上限（chat 8MB，图片/音频 64MB 后续按端点细分） | `httpapi.decodeJSON` 用 `http.MaxBytesReader` |
| 真实 IP 信任链（伪造 XFF 不可绕过） | `httpapi.ClientIP` + `SetTrustedProxies`（非信任对端丢弃全部转发头） |
| 全局在途上限 → 429 + Retry-After | `httpapi.inflightLimit` |
| 参数白名单 + 未知名剔除 | `internal/upstream` 各适配器（openai 严格白名单，custom 透传） |
| 对象级鉴权（IDOR） | 控制面 handler 强制 `user_id = principal.User.ID` |
| SQL 参数化 | `internal/store/mysql` 全部占位符 |
| panic 恢复 | `httpapi.recoverer` |
| 响应不缓存用户态数据 | `writeJSON` 设 `Cache-Control: no-store` |

## 14.5 网络与边缘（部署侧）

- 端口收敛、TLS 1.2/1.3、HSTS：`deploy/caddy/Caddyfile`。
- 源站保护（仅 CDN 段、`X-Origin-Token`）：`config.server.origin_token_file` + 防火墙清单（`docs/runbook.md`）。
- 信任段 CIDR 显式配置：`server.trusted_proxies`。

## 14.6 反滥用

| 控制项 | 落点 |
|---|---|
| 注册/登录限速 | `auth` 登录计数 + `httpapi.corsMiddleware` 前置的 IP 限速（控制面 middleware） |
| 异常用量告警 | `usage` 事件与指标（`gatehub_tokens_total`、`gatehub_rate_limited_total`） |
| 卡密并发兑换幂等 | `store.Redemptions` 状态机 + 唯一键（`redemptions.code_hash`） |
| 自返佣拦截 | `internal/affiliate`（inviter == 买家 / 同 IP 跳过） |

## 14.7 管理后台加固

- 独立域名与 IP 白名单：`site.admin` + 反向代理规则（部署侧）。
- 敏感操作审计 fail-closed：控制面 handler 调 `store.Audits().Append`，失败即拒绝。
- 审计只追加：MySQL 实现不提供 UPDATE/DELETE 方法（`store.AuditRepo` 只有 Append/List）。
- 密钥脱敏展示：渠道列表返回 `api_key_masked`，不返回明文。

## 14.9 供应链

- `go.sum` 锁定 + `.github/workflows/ci.yml` 跑 `go vet` / `go test`（`govulncheck` 建议加为独立 job）。
- 构建 `-trimpath`、`CGO_ENABLED=0`、distroless 非 root：`deploy/Dockerfile`。
- 发布校验 SHA256 + 签名：`deploy/install.sh` 第 6 步。

## 14.10 应急响应

见 `docs/runbook.md`（六类事故 15 分钟动作 + 后续）。

## 待补齐（M5 前）

1. TOTP（RFC6238）接入 step-up，票据绑定 `jti`。
2. 登录图形验证码与异地登录通知。
3. VIP/root 双人审批（四眼原则）。
4. `govulncheck` / `npm audit` 进 CI 阻断。
5. 外置弱口令字典（10 万条）。
6. 导出接口一次性 token 下载与限流。
7. `/metrics` 仅内网 + IP 白名单加固（部署侧已完成，代码侧可加 mTLS 校验）。