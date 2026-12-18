# GateHub

**一个 OpenAI 兼容的多模型 AI API 网关：统一令牌、按量计费、渠道路由容错、商业闭环（充值/卡密/分销/发票），一套制品覆盖单机、多机与 CDN 边缘三种形态。**

> 决策依据：[plan.md](plan.md)（16 节部署架构、21 节决策基线）与 [docs/CONTRACTS.md](docs/CONTRACTS.md)（已冻结的内部契约）。
> 部署与运维：本文件 + [docs/runbook.md](docs/runbook.md) + [docs/ADR-001-compat.md](docs/ADR-001-compat.md)。

---

## 1. 能力清单

| 维度 | 能力 |
|---|---|
| **协议兼容** | `/v1/chat/completions`、`/v1/completions`、`/v1/embeddings`、`/v1/responses`、`/v1/images/generations`、`/v1/audio/*`、Anthropic `/v1/messages`、Gemini `/v1beta/models/{model}:generateContent`；内部统一 `CanonicalRequest/Response` + 适配器层，新增厂商不改路由/计费/鉴权 |
| **商业闭环** | 令牌与分组倍率、预扣 + 结算 + 每小时对账、易支付（彩虹标准）下单/回调/查单、充值卡与兑换码、两级分销（8%/2%）、提现、发票与对公转账、账单明细导出 |
| **多形态** | `lite` 单进程（网关 + worker + 预渲染站点 + 内置 ACME，只需 MySQL）；`full`（gateway + worker + Nuxt SSR + Caddy）；`cluster`（多副本 + Redis 全局状态 + LB）；接 CDN 后 `/v1/*` 永久 bypass。**同一 commit / 同一二进制，只改配置** |
| **安全** | API Key 只存 `sha256(pepper‖key)`、上游密钥信封加密（`master.key`）、Argon2id 口令、JWT + 刷新令牌轮换、**TOTP（RFC6238）两步验证**（可 `auth.require_2fa_admin` 强制管理员绑定，未绑定即拒绝管理面）、登出/改密写 jti 黑名单即时吊销、六类敏感操作 step-up、真实 IP 信任链（伪造 `X-Forwarded-For` 无效）、fail-closed（`master.key` 缺失拒绝启动、审计写失败即拒绝操作）、systemd 沙箱加固 |
| **站点自定义** | 站名、浏览器标题模板（`{page}`/`{site}`）、Logo / Favicon / 社交分享图（上传存库或外链，512KB 内、只收位图、拒 SVG）、页脚文案、备案号、客服邮箱、社交链接；改完即时生效，前端无写死的品牌常量 |
| **可观测** | `/healthz`（liveness）、`/readyz`（DB/Redis/迁移版本/`config_hash`）、`/metrics`（Prometheus：inflight、上游错误率、队列 lag、预扣对账差异）、结构化 JSON 日志带 `instance_id` |

**明确不做（v1）**：SQLite（坚持单一 MySQL）、官方支付直连（只有易支付/卡密/对公）、多地域多写（单主 + 就近读）、境外独立集群。

---

## 2. 部署路径

### 路径 1：一条命令安装（推荐；单二进制，含内嵌站点）

```bash
curl -fsSL https://raw.githubusercontent.com/xgp2012/APIKK/main/install.sh | sudo bash
```

脚本做五件事，全程 **SHA256 校验 + 失败自动回滚**，可反复重跑（幂等）：

1. 按 `uname -m` 选产物，从 GitHub Release 下载 `gatehub_<ver>_linux_<arch>.tar.gz` 与 `SHA256SUMS`，**校验不通过一个字节都不落盘**；
2. 装到 `/opt/gatehub/bin/gatehub`（上一版保留为 `gatehub.previous`），建系统用户 `gatehub`，并把命令软链到 `/usr/local/bin/gatehub`；
3. `gatehub init`：生成 `config.yaml` + 三个 32 字节密钥（`jwt.key` / `pepper.key` / `master.key`，均 0600）、跑内嵌迁移建表、写种子数据、建 root 管理员（密码只打印一次）；
4. 写 `/etc/systemd/system/gatehub.service`（沙箱加固：`ProtectSystem=strict` + 单可写数据目录）、`enable --now`；
5. 轮询 `/healthz`（≤30s）后打印访问地址与管理员信息。

发布页：<https://github.com/xgp2012/APIKK/releases/latest>（每个版本附 `SHA256SUMS`，可 `sha256sum -c SHA256SUMS` 自行核验）。

```bash
# 指定版本 / 域名 / 数据库（默认 store=mysql，必须给 DSN）
curl -fsSL https://raw.githubusercontent.com/xgp2012/APIKK/main/install.sh | sudo bash -s -- \
  --version v1.0.0 --domain gw.example.com --addr 127.0.0.1:8420 \
  --dsn 'gatehub:pass@tcp(127.0.0.1:3306)/gatehub?parseTime=true'

sudo bash install.sh --help          # 全部参数（--no-service / --store memory / --local-bin ...）
sudo bash install.sh --dry-run       # 只打印动作，不落盘
```

**更新**（内置自更新，不需要重新跑安装脚本）：

```bash
sudo gatehub update --check     # 只看有没有新版（列出发布说明）
sudo gatehub update             # 下载 → 校验 SHA256 → 迁移 → 重启 → 健康检查
sudo gatehub update --force     # 允许重装当前版本 / 降级
```

升级顺序是安全的：新二进制先落盘并保留旧文件 → 用**新二进制**跑 `migrate up` → `systemctl restart` → 轮询 `/healthz`；任一步失败自动把旧二进制换回去并重启，服务不会停在半升级状态。

**其它子命令**（同一个二进制，不再分 `gatehubctl`）：

```bash
sudo gatehub init --dir /etc/gatehub --dsn '...'    # 手工初始化（幂等）
sudo gatehub migrate status -config /etc/gatehub/config.yaml
sudo gatehub migrate up -config /etc/gatehub/config.yaml
sudo gatehub -config /etc/gatehub/config.yaml       # 前台运行（systemd 的 ExecStart 形态）
```

> 迁移 SQL 已用 `go:embed` 编进二进制（`internal/store/openstore/migrations_gen.go`），
> 所以「装」和「升级」都不需要仓库目录、不需要 `migrations/` 文件夹。
> 改过 `migrations/*.sql` 后执行 `make gen-migrations`（CI 有 `-check` 保证同步）。

**卸载**：

```bash
sudo systemctl disable --now gatehub
sudo rm -rf /opt/gatehub /etc/gatehub /var/lib/gatehub /etc/systemd/system/gatehub.service
```

### 路径 2：Docker（不污染主机）

```bash
cd deploy
docker compose up -d          # caddy + gateway + worker + web + mysql + redis
docker compose ps             # 六个服务均带 healthcheck 与 depends_on: service_healthy
```

细节与首次初始化（`deploy/etc` 配置与密钥）见 [deploy/docker-compose.yml](deploy/docker-compose.yml) 头部注释；镜像构建见 [deploy/Dockerfile](deploy/Dockerfile)（golang:1.24 → distroless/static:nonroot，CGO_ENABLED=0 + `-trimpath`）。

### 路径 3：离线 / 内网安装

```bash
# 有网的机器：直接把 Release 里的 tar.gz 拷进内网
tar -xzf gatehub_1.0.0_linux_amd64.tar.gz && cd gatehub_1.0.0_linux_amd64

# 内网机器：不用访问 GitHub，直接装本地二进制
sudo bash install.sh --local-bin ./gatehub \
  --dsn 'gatehub:pass@tcp(10.0.0.5:3306)/gatehub?parseTime=true' --domain gw.internal

# 有私有镜像站时也可以只改下载源（产物布局需与 GitHub Release 一致）
sudo bash install.sh --version v1.0.0 \
  --download-base https://mirrors.example.com/gatehub --api-base https://api.github.com
```

`--api-base` / `--download-base` 对 `gatehub update` 同样可用，镜像站只需要提供
`gatehub_<ver>_<os>_<arch>.tar.gz` 与 `SHA256SUMS`。

---

## 3. 本地开发 5 分钟

**前置**：Go 1.24+；前端另需 Node 20+ 与 pnpm 9+；数据库可选（默认内存实现，零外部依赖）。

```powershell
# Windows（无 make 时用等价脚本）
pwsh -File scripts/dev.ps1 run      # 构建 + 启动，内存存储
```

```bash
# Linux / macOS
make run                            # = go run ./cmd/gateway --config config.local.yaml
```

启动后：

| 地址 | 用途 |
|---|---|
| <http://127.0.0.1:8420> | 网关（数据面 + 控制面） |
| <http://127.0.0.1:8420/healthz> | 存活探针 |
| <http://127.0.0.1:8420/readyz> | 就绪探针（`instance_id` / `config_hash` / `db_version`） |
| <http://127.0.0.1:8420/metrics> | Prometheus 指标 |
| <http://127.0.0.1:8421> | 控制台（另开终端 `pwsh -File scripts/dev.ps1 web` 或 `make web`） |

**预置账号**：`root` / `Admin@12345`（仅内存模式的种子数据，重启即重置）。

首调验收（不需要真实上游，先用假上游/模拟渠道）：

```bash
curl -sS http://127.0.0.1:8420/v1/chat/completions \
  -H 'Authorization: Bearer <你的令牌>' \
  -H 'Content-Type: application/json' \
  -d '{"model":"gpt-4o-mini","stream":true,"messages":[{"role":"user","content":"数到20"}]}' | head -20
```

流式验收判定：首块 < 1s、相邻块间隔 < 1s、不出现「一次性吐出全部」（SSE 未被缓冲）。

### 3.1 一键验收（三条链路，全部零外部依赖）

```powershell
pwsh -File scripts/dev.ps1 smoke        # = 下面三个脚本依次执行，任一失败即中止
```

| 脚本 | 覆盖 |
|---|---|
| `tests/smoke.ps1` | 健康检查、注册/登录/刷新、令牌创建、鉴权失败路径、错误码头 |
| `tests/e2e-chat.ps1` | 建渠道 → 渠道测试 → 非流式 → SSE 流式（逐块/`[DONE]`/`no-transform`）→ 用量落库 → 余额扣减 |
| `tests/e2e-commerce.ps1` | 批量发卡 → 卡密兑换与重复拒绝 → 首充+阶梯赠送 → 人工补单 → 退款 → 发票 → TOTP 绑定与 step-up → 登出吊销 |

有 MySQL 时再补一条真库验收（没有 Docker 也能用 `-Dsn` 指向现成实例）：

```powershell
pwsh -File tests/mysql-integration.ps1 -Docker          # 拉起临时 mysql:8.0，跑完自动删除
pwsh -File tests/mysql-integration.ps1 -Dsn "u:p@tcp(127.0.0.1:3306)/gatehub_test?parseTime=true&loc=UTC&multiStatements=true"
```

前端与站点（**前后端不分离**：产物编进二进制，单进程单端口对外）：

```powershell
pwsh -File scripts/dev.ps1 web          # 开发期：Nuxt dev（:8421 代理到 :8420）
pwsh -File scripts/dev.ps1 embed        # 发布期：web/.output/public → internal/webui/assets
pwsh -File scripts/dev.ps1 build        # 编出的 gatehub 自带站点（go:embed）
.\bin\gatehub.exe -version              # gatehub 0.1.0 web_embedded=true
```

`internal/webui/assets` 是构建产物（已 gitignore），由 `scripts/web-embed.ps1`（或
`make web-embed` / `make all`）从 `web/.output/public` 同步；未同步时构建仍可用，只是
只提供 API。`server.static_dir` 保留为**覆盖**手段：要在不重建二进制的前提下换站点时，
把它指向外部目录即可，配置了但不可用会自动回退内嵌站点。

---

## 4. 目录结构

```
.
├── cmd/
│   ├── gateway/        # 数据面 + 控制面进程
│   ├── worker/         # 异步消费者（计量/订单/对账/通知）
│   ├── admin/          # 可选：管理面独立进程
│   └── cli/            # gatehubctl：migrate / create-admin / seed / doctor / version
├── internal/           # config  model  store  cache  ratelimit  security  sse
│                       # billing  quota  upstream  catalog  auth  httpapi  proxy
│                       # routing  usage  payment  affiliate  observability  webui
│                       # webui：//go:embed 前端产物（单二进制不分离形态）
├── migrations/         # 0001_init.up/down.sql、0002_seed.*（expand/contract 迁移）
├── api/                # openapi.yaml（契约源）
├── web/                # Nuxt 4 前端（产物由 web-embed 同步进 internal/webui/assets）
├── install.sh                  # 一条命令安装（单二进制：下载→校验→init→systemd→健康检查）
├── internal/bootstrap/         # init 的落地实现（配置/密钥/迁移/种子/管理员，幂等）
├── internal/selfupdate/        # 自更新（GitHub Release + SHA256 + 迁移 + 重启 + 回滚）
├── deploy/
│   ├── install.sh              # full/cluster 的 13 步安装（Caddy + 独立 worker + Nuxt SSR）
│   ├── uninstall.sh            # 停止并 disable unit，--keep-data 保留数据
│   ├── systemd/                # gateway / worker / web 三个 unit（沙箱加固）
│   ├── caddy/Caddyfile         # 反代 + SSE 不缓冲 + 16.7 缓存表
│   ├── nginx/gatehub.conf      # 备选反代（least_conn + buffering off + 600s）
│   ├── docker-compose.yml      # 六服务 + healthcheck + depends_on
│   └── Dockerfile              # 多阶段：golang:1.24 → distroless/static:nonroot
├── scripts/
│   ├── dev.ps1                 # Windows 开发脚本（run|build|test|gc|web|clean|doctor|embed）
│   ├── web-embed.ps1           # 前端产物 → internal/webui/assets（Windows）
│   ├── web-embed.sh            # 同上（Linux/macOS/CI，make web-embed 调用）
│   └── e2e-install.sh          # debian:12 容器冒烟（CI）
├── .github/workflows/
│   ├── ci.yml                  # lint / test / build / web / e2e-install
│   └── release.yml             # tag v* → 5 平台产物 + SHA256SUMS + GitHub Release
├── docs/                       # CONTRACTS.md（冻结契约）runbook.md ADR-001-compat.md
├── config.example.yaml         # 生产配置样例（0600）
├── config.local.yaml           # 本地开发配置（内存存储）
└── Makefile                    # build / test / cover / lint / migrate / run / ci
```

---

## 5. 常用命令

**Makefile 目标**

```bash
make build        # 三个二进制到 bin/（-trimpath + 版本注入）
make test         # go test ./...
make test-race    # CGO_ENABLED=1 go test -race ./...
make cover        # 覆盖率报告（coverage/cover.out）
make lint         # go vet（+ 有则 golangci-lint）
make check        # fmt + vet + test（提交前）
make web-install  # cd web && pnpm install
make web-build    # cd web && pnpm build
make web-embed    # 前端产物编进二进制（单二进制/不分离形态）
make all          # check + web-build + web-embed + build（一步出「自带站点」的二进制）
make migrate-up   # go run ./cmd/cli migrate up
make migrate-down # go run ./cmd/cli migrate down 1
make run          # 内存模式启动（127.0.0.1:8420）
make clean        # 删除 bin/ coverage/ web/.output web/.nuxt
make ci           # check + web-build + web-embed + build
make gen-migrations   # migrations/*.sql → internal/store/openstore/migrations_gen.go（改 SQL 后必跑）
make release-assets   # 本地产出与 Release 同构的 tar.gz + SHA256SUMS（验证 install.sh / update）
```

**gatehub 子命令（单二进制，运维命令都在里面）**

```bash
gatehub init --dir /etc/gatehub --dsn '...' --domain gw.example.com   # 幂等初始化
gatehub migrate up|down [N]|status -config /etc/gatehub/config.yaml
gatehub update --check | --version v1.2.3 | --force                  # 自更新（含回滚）
gatehub version
gatehub -config /etc/gatehub/config.yaml                             # 前台运行
```

**gatehubctl（可选的多形态运维 CLI，仍可用于 full/cluster）**

```bash
gatehubctl -config /etc/gatehub/config.yaml migrate up|down [N]|status
gatehubctl -config /etc/gatehub/config.yaml create-admin -username root -password '***' -email admin@example.com
gatehubctl -config /etc/gatehub/config.yaml seed            # 分组/模型/定价种子
gatehubctl -config /etc/gatehub/config.yaml doctor          # 体检：只检查不修复，每条结论带修复命令
gatehubctl version
```

**systemd（生产）**

```bash
systemctl status gatehub-gateway gatehub-worker gatehub-web   # full
systemctl reload gatehub-gateway                              # SIGHUP：热加载价格与渠道
journalctl -u gatehub-gateway -f
```

---

## 6. 配置分层

优先级（后者覆盖前者）：

```
内置默认值  <  /etc/gatehub/config.yaml  <  环境变量（GATEHUB_ 前缀，_ 转 .）  <  命令行
```

- **只需 `site.domain` 与 `site.admin_email` 两项即可启动**，其余走默认；空配置启动会提示「用向导完成」而不是抛栈。
- 密钥不写进 YAML，只写路径：`auth.jwt_secret_file` / `auth.key_pepper_file` / `crypto.master_key_file` / `server.origin_token_file`（均可热轮换）。
- 形态差异只在配置：`server.mode`（lite|full）、`runtime.mode`（single|cluster）、`runtime.worker_embedded`、`cache.cdn.enabled`。代码里不允许出现 preset 判断。
- 改端口/DB 需 `restart`；改价格、渠道、价格缓存 TTL 用 `reload`。

完整样例见 [config.example.yaml](config.example.yaml)（生产）与 [config.local.yaml](config.local.yaml)（本地）。

---

## 7. 安全与合规边界

**默认开启（fail-closed，少一次资损胜过少一次便利）**

- `master.key` 缺失 → 拒绝启动；审计写入失败 → 拒绝该操作。
- 真实 IP：只信任 `server.trusted_proxies` 列出的网段；未命中则整条转发头丢弃，只用 TCP 对端。上线前必须验证：带 `X-Forwarded-For: 1.2.3.4` 的请求仍按真实 IP 限流。
- 管理后台：独立域名或 `/admin` + IP 白名单，未通过返回 **404**（不暴露存在性）；`admin`/`root` 强制 2FA；提现/改密/看完整 Key/导出/删号/关 2FA 六类操作需 5 分钟内 step-up。
- 端口收敛：公网只开 80/443；gateway/web 只听 `127.0.0.1`（单机）；MySQL/Redis 严禁公网；`/metrics` 仅内网。
- 数据最小化：`usage_logs` 只存 token 数与耗时，不存正文；`client_ip` 为 `VARBINARY(16)`，可 90 天后置 NULL。

**合规边界（运营方责任）**

- 内地部署必须完成 **ICP 备案**（域名实名且注册满 3 个月、主体资质、服务器为内地节点），经营性服务另需评估 ICP 许可证；备案期间不得使用内地 CDN 节点、不对外营业。
- 模型清单自查：不默认上架未在内地合规的境外模型（后台「仅允许指定模型」默认收紧）。
- 内容安全：提供 AUP + 举报入口 + 应急下架；`/legal/{terms,privacy,refund,aup}` 必须上线。
- 本项目不代替用户承担上游厂商 ToS 责任；明确禁止转售未授权模型与违法内容。
- 日志留存按当地要求（访问日志 ≥ 6 个月），跨境链路（内地 → 境外上游）需稳定代理并做超时/重试预算。

---

## 8. 文档索引

| 文档 | 内容 |
|---|---|
| [plan.md](plan.md) | 项目计划书：SLO、技术选型、领域模型、DDL、转发与计费链路、商业化、SEO、安全（14 节）、可观测、部署架构（16 节）、测试、里程碑、配置样例、决策基线（21 节）、ADR 摘要（23 节） |
| [docs/CONTRACTS.md](docs/CONTRACTS.md) | **内部契约（冻结版 v1）**：代码地图、已冻结的构造函数签名、数据面语义、控制面路由清单、表与字段约定 |
| [docs/runbook.md](docs/runbook.md) | 应急响应（六类事故 15 分钟动作 + 后续）、日常巡检清单、发布与回滚、备份恢复演练、证书域名到期检查 |
| [docs/ADR-001-compat.md](docs/ADR-001-compat.md) | ADR-001/002/005/011：兼容双形态、多实例默认假设、计量异步 + 预扣悲观、lite 单进程 + 单一 MySQL（决策 / 理由 / 代价 / 复活条件） |
| [deploy/install.sh](deploy/install.sh) | 一键安装脚本（`--help` 看全部参数与幂等策略） |
| [deploy/docker-compose.yml](deploy/docker-compose.yml) | Docker 部署拓扑与首次初始化步骤 |

---

## 9. 快速验收清单（M0 / 每次发布）

- [ ] `make check` 全绿（fmt + vet + test）
- [ ] `bash deploy/install.sh --dry-run --lite` 通过，`scripts/e2e-install.sh` 通过
- [ ] `/healthz` 200、`/readyz` 200 且 `config_hash` 与写入配置一致
- [ ] `migrate up` / `migrate down 1` 可来回
- [ ] 流式：`curl -N` 首块 < 1s，无攒批
- [ ] 越权用例集全 403；伪造 `XFF` 绕过 IP 白名单失败；回调重放 100 次只入账 1 次
- [ ] 备份 → 恢复演练后 `usage_logs` 行数一致