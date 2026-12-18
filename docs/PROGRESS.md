# GateHub 开发进度

> 最后更新：2026-12-18 21:40（Asia/Shanghai）
> 依据文档：`plan.md`（需求基线）、`docs/CONTRACTS.md`（并行开发冻结契约）

## 1. 总体状态

| 里程碑 | 状态 | 证据 |
|---|---|---|
| M0 骨架与装配 | ✅ | `go build ./...` / `go vet ./...` / `gofmt -l` 全绿；`internal/app` 完成进程装配 |
| M0.5 本地可运行 | ✅ | `scripts/dev.ps1 run` 零外部依赖；`tests/smoke.ps1` 全绿 |
| M1 数据面 | ✅ | 六类适配器 + 转发 + 预扣结算 + 双层限流 + SWRR 路由 + 熔断；`tests/e2e-chat.ps1` 全绿 |
| M2 商业化 | ✅ | 易支付双签名、卡密、首充/阶梯赠送、两级分销、提现、发票；`tests/e2e-commerce.ps1` 全绿 |
| M2.5 安全加固 | ✅ | TOTP（RFC6238）+ 可选强制 2FA、jti 黑名单即时吊销、step-up 六类敏感操作 |
| M3 前端 | ✅ | Nuxt 4：111 路由预渲染 0 错误；控制台/后台（含提现/发票/卡密/审计四页）已接真实 API |
| M3.5 前后端不分离 | ✅ | 前端产物 `//go:embed` 编进 gatehub（`-version` → `web_embedded=true`）；单二进制单端口即含站点，无需 web 目录 / Node 运行时 |
| M3.6 视觉重构（黑白工业风） | ✅ | 设计 token 改为纯黑白 + 单一危险红；零圆角、零渐变、零柔光；首页改「规格牌 + 终端样例 + 工程图规格条」；重建 0 错误 |
| M3.7 营销页真实数据 | ✅ | 新增公开 `GET /api/v1/site`（网关自身、取自目录/定价/分组设置）；首页与价格页不再有任何前端常量，加载中「—」、失败「实时数据不可用」；目录快照裁到真实 6 个模型 |
| M3.8 渠道模型显式价 | ✅ | 新表 `channel_prices`（渠道 × 模型 × 单一分组）；命中后**不乘任何倍率**，未命中回落全局价 × 倍率；管理端 `/admin/channel-prices` + 渠道详情页 / 定价页两处入口；实机验证 317（渠道价）→ 删除后 368（全局价） |
| M3.9 站点自定义（品牌） | ✅ | `GET /api/v1/site` 增 `branding`（站名/标题模板/Logo/Favicon/OG/页脚/备案/客服邮箱/社交链接）；新表 `site_assets` 存上传素材（`POST/DELETE /admin/site/assets/{kind}`，公开 `GET /api/v1/site/assets/{kind}` 长缓存）；前端 `useSiteBranding` + 全站 `titleTemplate`（页面不再写死站名）；后台「品牌与站点」结构化面板（上传/预览/实时标题预览） |
| M3.10 一条命令安装 + 自更新 | ✅ | 根目录 `install.sh`（下载→SHA256→`gatehub init`→systemd→健康检查）+ `gatehub update`（校验/迁移/重启/回滚）+ 内嵌迁移 SQL + `release.yml`（5 平台产物 + SHA256SUMS）；WSL2 root + systemd + 真实 MySQL 全链路实测通过 |
| M4 部署资产 | ✅（lite 已真机执行） | 根目录 install.sh（单二进制 lite）、`deploy/install.sh`（full/cluster 13 步）、systemd、Caddy/nginx、Docker、CI + release、runbook |
| M5 稳定性/对账 | ✅ | worker：超时关单（1min）、每小时对账（1h）、usage_logs 分区维护（24h），cache 租约单实例 |
| M6 多机线性度 | ⬜ | 需真实 MySQL/Redis 与压测环境 |
| M7 压测报告 | 🟡 | `tests/k6/scenarios.js` 就绪，未实测 |

## 2. 验证结果（本机实测，2026-12-15/16）

```
go build ./...                        exit 0
go vet ./...                          exit 0
gofmt -l cmd internal tests           无输出
go test ./... -count=1                20 个包全 ok（新增 internal/cpricing）
tests/smoke.ps1                       ✅
tests/e2e-chat.ps1                    ✅ 数据面
tests/e2e-commerce.ps1                ✅ 商业化 + TOTP + 吊销 + 审计/导出
内嵌站点实测（static_dir 置空）        ✅ 单二进制托管站点 + 深链回退 + Range + API 未被劫持
bash -n deploy/{install,uninstall}.sh ✅   scripts/e2e-install.sh ✅   scripts/web-embed.sh ✅
install.sh --dry-run（WSL debian13）    ✅ 13/13 步跑通；内嵌/非内嵌两种二进制的摘要与 static_dir 对账均正确
YAML（config×2 / compose / ci / openapi） ✅ 全部可解析
pnpm build (web/)                     ✅ 93 routes / 0 error（2m09s，产物 13.87 MB，39 个 prerender HTML，6 个真实模型页）
pnpm lint (eslint)                    ✅ 0 error（22 条历史 prop-default warning，非本次引入）
站点视觉回归                          ✅ 内嵌产物 `/`、`/pricing`、`/login`、`/console/tokens` 全 200；生产 CSS 含新 token（`--danger-soft` / `.stencil` / `.ruled-grid` / `bg-ink`）
营销页真实数据                        ✅ `GET /api/v1/site` 公开返回 version=1.0.0 / models=6 / rows=24 / groups=4 / vendors=4；`go test ./internal/httpapi -run TestSiteSummary` 通过（改价后响应跟随变化）；首页与价格页产物中已无 `136 tokens`、`3 / 3`、`5 元`、幽灵模型与 `PRICING_UPDATED_AT`
渠道模型显式价                        ✅ `go test ./internal/cpricing ./internal/proxy ./internal/httpapi`（Resolve 语义 / 端到端 130 vs 100 / 管理端 CRUD 与绑定校验）；实机：渠道价 900-3600 命中 → `X-GateHub-Price-Source=channel`、扣 317；删除后 → `global`、扣 368（= 全局价 1000-4000 + 缓存价 500 的精确值）；分组未绑定 → 400 并指出具体分组
```

端到端实测数据：
- **数据面**：非流式 200 + `usage.total_tokens=136`；SSE 10 事件、TTFT≈191ms、`no-store, no-transform`、`[DONE]`；两次调用计费 304 微元，余额 10,000,000 → 9,999,696。
- **商业化**：发 2 张 5 元卡 → 兑换后余额 5,000,000 / 10,000,000，重复兑换 409；下单 100 元识别首充 → credit 125,000,000（100 + 10% + 阶梯 15）；补单后 135,000,000；重复补单 409；发票 applied（判定金额 100 元）；退款后回到 10,000,000，重复退款 409。
- **TOTP**：setup 出 32 字符 base32 → 动态码绑定 200 → 空码 step-up 401 → 错码 401 → 正确码发票据 → 同码重放 401。
- **会话吊销**：登出 204 后旧 access token 立即 401（`gh:jti:black:*`）。
- **站点同源托管（内嵌形态）**：二进制 11.63 MB 前端产物编入（`bin/gatehub.exe` 17.3 → 28.9 MB）；空 `static_dir` 启动后 `/` 42000 字节 200、`/admin/withdrawals` 5814 字节（与该页预渲染 shell 字节数一致）、`/console/tokens` 5586、`/no-such-page` 回退 `index.html` 200、`/missing.js` 404、`/_nuxt/<hash>.js` 6472 字节 200 且 `immutable` + `nosniff`、`/robots.txt` Range 请求 206 `bytes 0-9/313`、`/blog/*/_payload.json` `application/json`；`/api/v1/auth/login` 仍 200 JSON、`/v1/models` 仍 401 JSON。
- **站点同源托管（外部目录形态，回归）**：`/`、`/pricing`、`/models/gpt-4o-mini`、`/docs/quickstart` 均 200 且标题正确；`/console/*`、`/admin/*` 为 SPA 壳；`/api/v1/health` 仍返回 JSON；缺失资源 404。

### 2.1 真实 MySQL 验收（WSL2 + MySQL 8.0.28，2026-12-17）

环境：Windows 11 + WSL2 Debian 13；MySQL 用官方 8.0.28 tarball 解包到 `~/mysqltest`，
`libaio/libnuma` 也是 `dpkg -x` 解包到本地前缀（**不装系统包、不需要 sudo**），
实例绑 `127.0.0.1:3307` + 独立 datadir + 独立 socket，随用随停。

```
gatehubctl migrate up（空库 gatehub_migrate）    ✅ 4 个迁移全部应用（0001→0004）
gatehubctl migrate status                        ✅ 当前迁移版本: 4（重复 up 幂等）
gatehubctl migrate down 1 / up                   ✅ 0004 可回滚可重放（分组键 4 → 0 → 4）
tests/mysql-integration.ps1 -Dsn ...             ✅ 全绿（含新增的渠道价/分区/分组设置集成用例）
go test -tags=integration ./internal/store/mysql ✅ 全部 PASS（23 表、utf8mb4_0900_ai_ci、channel_prices 4 个索引）
数据面（store=mysql，真库）                       ✅ 渠道价命中扣 317 + X-GateHub-Price-Source=channel；
                                                    重启进程后仍命中（证明读的是库不是内存）；
                                                    删除后立刻回落全局价 368 + source=global；
                                                    usage_logs 落库 prompt=128/completion=64/cache_read=32/cost=317/ratio_applied=1.0000
管理端（store=mysql，真库）                       ✅ 渠道价 CRUD 200；未绑定分组 400 并指名分组；
/admin/users/{uuid} 改额度                       ✅ 200，余额入账
```

真实库暴露并已修复的问题：

1. `migrations/0002_seed` 只写了 `user_groups` 表，**没写** `settings` 里的 `usergroup:<name>` 键，
   而 `auth.LoadUserGroup`、`/api/v1/site` 都只读后者 → MySQL 部署下 vip/svip/enterprise 的倍率与限速
   全部静默退化为内置默认（倍率 1.0、RPM 60），站点分组列表为空，且没有任何报错。
   已用 `0004_usergroup_settings` 以 `user_groups` 为唯一事实来源物化这些键（`INSERT IGNORE` 幂等、
   布尔值用 `CAST('true' AS JSON)` 以免 `is_default` 反序列化失败导致整行被跳过）。
2. `TestIntegrationTokenAddUsed` 的 fixture 用 `"sk-it"+12 位后缀`（17 字符）写 `key_prefix VARCHAR(12)`，
   真实前缀是 `sk-` + 8 位（11 字符）→ 真实库上直接报 1406。已把 fixture 改成 11 字符。
3. 三处分组种子数值不一致（`migrations/0002` / `openstore.seedGroups` / `mem` 内置表），
   且 `install.sh` 从不调用 `gatehubctl seed` → 实际生效的是 0002 那套。**未改动数值**（属产品决策），
   已记录，建议后续统一为单一真源。

### 2.2 站点素材与品牌（同一套 WSL MySQL，2026-12-18）

```
gatehubctl -config tmp/config-migrate-test.yaml migrate up  ✅ 应用 0005_site_assets（先前 0001→0004）
go test -tags=integration ./internal/store/mysql            ✅ 全绿（含 TestIntegrationSiteAssetsCRUD：
                                                              Put 覆盖同槽位仍 1 行 / List 不回字节 /
                                                              Delete 后 ErrNoRows；TestIntegrationSettingsJSONStringUnwrap）
真机 HTTP（memory，127.0.0.1:8420）                          ✅ POST /admin/site/assets/logo 200（image/png, 1797B）
                                                              → GET /api/v1/site.branding.logo_source=asset
                                                              → GET 素材 URL：200 / ETag / immutable / nosniff
                                                              → If-None-Match 命中 304
                                                             ✅ PATCH /admin/settings 写品牌 7 键 → branding 立即反映
                                                              （名称/模板/页脚 {site}{year} 展开/备案/邮箱/社交）
                                                             ✅ 拒绝路径：标题模板缺占位符 400、javascript: 外链 400、
                                                              SVG 400（提示不接受 SVG）、超 512KB 400、未鉴权 401
预渲染产物                                                  ✅ /pricing 的 <title> = 「价格 · 计费说明 · GateHub」
                                                              （构建期占位名），hydrate 后由 branding 覆盖为真实站名
```

第 2.1/2.2 节暴露的跨后端语义差异（已修）：

4. **设置值在两种后端上语义不一致**：控制面 `PATCH /admin/settings` 把纯文本按 JSON 字符串存
   （`settings.v` 是 JSON 列），MySQL 侧 `jsonValueOut` 读取时展开为内层文本，而内存侧原样返回
   `"Acme"`（带引号）→ lite 模式下站点名/页脚会带着引号显示。已让 `store/mem.settingValueOut`
   与 MySQL 对齐（字符串展开、对象/数组保持 JSON 文本），`buildBranding` 再兜一层兼容历史数据。
5. `internal/usage/TestSinkCloseDrains` 在全量并发跑包时出现过一次偶发失败（`Close` 后已入队 5 条
   读到 0 条；单包连跑 50 次 + `-race` 未复现）。疑为关闭瞬时序问题（`Enqueue`/`Close`/`Run`
   竞态），**尚未修复**，已记入遗留项；用量是钱相关路径，建议后续单独复现并加锁或改为 close-then-drain
   由 Run 单协程负责。

### 2.3 一条命令安装与自更新（WSL2 root + systemd + 真实 MySQL，2026-12-18）

验收方式：把本地产物（`1.0.0-test` / `1.0.1-test` / `1.0.2-test`，16MB 含内嵌站点）
打成与 Release 同构的 `gatehub_<ver>_linux_amd64.tar.gz` + `SHA256SUMS`，用本地 HTTP 静态服务
伪造 GitHub Release（含 `releases/tags/vX` JSON），再让 `install.sh` / `gatehub update` 走真实网络路径。

```
bash install.sh --version 1.0.0-test --download-base http://127.0.0.1:8899/dl \
                --service gh-test --store mysql --dsn 'gatehub:...@tcp(127.0.0.1:3307)/gatehub_e2e' \
                --admin-password 'Test@12345' --domain localhost --addr 127.0.0.1:18430
```

| 断言 | 结果 |
|---|---|
| 下载 + SHA256 校验（含 `./` 前缀、`*` 标记） | ✅ 校验通过后落盘 |
| `gatehub init`：配置 + 3 个 0600 密钥 | ✅ `jwt.key`/`pepper.key`/`master.key` 各 32 字节；config 0600、属主 `gatehub` |
| 内嵌迁移（无需 migrations 目录） | ✅ `001_init`→`005_site_assets` 5 个全部应用，`migrate status` = 5 |
| 种子 + root 管理员 | ✅ 登录 200；重复安装不重复建号 |
| systemd | ✅ unit 写入（`ProtectSystem=strict` + 单可写目录）、`enable`、`is-active=active` |
| `/healthz` · 内嵌首页 · `/api/v1/site` | ✅ 200；站点由二进制返回 |
| `gatehub update --check` | ✅ 报告「可更新到 1.0.1-test」，不改动二进制 |
| `gatehub update`（真实升级） | ✅ 下载→校验→新二进制跑 `migrate up`→`systemctl restart`→健康检查；PID 1878→1966，升级后仍可登录 |
| 回滚保护（SHA256SUMS 故意写错） | ✅ 拒绝安装、二进制保持 1.0.1-test、服务未被误重启、`.previous` 保留 |
| 重复安装幂等 | ✅ 密钥/配置不变、旧会话仍有效、服务仍 active |

过程中修掉的真问题：

1. 内嵌迁移 `discoverEmbedded` 曾用 `Name=init`（丢了版本前缀）→ 排序失败，已改为 `Name=文件名去 .up.sql`。
2. Linux 侧 `installBinary` 原来直接 `rename` 覆盖，**没有留备份** → 回滚无可用文件；改为先硬链接（失败则复制）再原子 rename，
   回滚也改为「复制回目标 + 保留 .previous」。Windows 分支保持原 rename 语义。
3. `gatehub migrate status -config X` 的标志在子命令之后被 Go `flag` 丢弃（`flag` 遇首个非标志即停）→ 先摘出子命令再解析。
4. `migrateHook` 在 `store.driver=memory` 时会因「无需迁移」报错并触发回滚 → 现在先读配置，memory 直接跳过迁移。
5. `install.sh` 在 `--no-service` 非 root 场景仍创建系统用户、写 `/var/lib` → 改为按需创建，数据/日志目录落在安装目录内。
6. Release 流水线里对 darwin/windows 产物执行 `-version` 必然失败（runner 是 Linux）→ 只在 linux/amd64 真跑，其余用体积 + version.txt 判定站点已内嵌。

### 2.4 真实 GitHub 发布与安装（xgp2012/APIKK v1.0.0，2026-12-18）

`main` 推到 https://github.com/xgp2012/APIKK，打 `v1.0.0` 触发 `release.yml`，产出 8 个附件：
5 个平台的 tar.gz/zip（linux/amd64 11.3MB，站点已内嵌）+ `SHA256SUMS` + `install.sh` + `config.example.yaml`。
安装与升级的公开入口：

```bash
curl -fsSL https://raw.githubusercontent.com/xgp2012/APIKK/main/install.sh | sudo bash
sudo gatehub update --check   # 之后随时自更新
```

| 断言 | 结果 |
|---|---|
| Actions CI（lint / vet / test / build / web） | ✅ 全绿（run 50317931488） |
| Actions Release（前端 → 5 平台 → 打包 → `gh release create`） | ✅ 全绿（run 50318095034） |
| Release 附件与 `SHA256SUMS` 对账 | ✅ API 的 digest 与本地重算一致（`gatehub_1.0.0_linux_amd64.tar.gz` = `a92c566d…`，`install.sh` = `c298aa2b…`） |
| 已发布的 `install.sh` 真机安装 | ✅ WSL2 root + systemd + MySQL：版本 `1.0.0`、`web_embedded=true`、`/healthz` 200、root 登录 200、`/usr/local/bin/gatehub` 软链就绪 |
| `gatehub update --check`（默认参数，真实 api.github.com） | ✅ 「已是最新版本：1.0.0」 |
| `gatehub update`（无新版） | ✅ 退出码 0、二进制哈希不变、服务未被重启 |
| `gatehub update --check --version v9.9.9` | ✅ 报错可读（Release 不存在），服务不受影响 |
| 损坏 `SHA256SUMS` | ✅ `install.sh` 拒绝安装且不留半装目录 |

真实发布过程中暴露并修掉的问题：

1. **`gatehub update` 不带 `--api-base` 时必然失败**：`Run` 里直接构造 `Client` 绕过了 `NewClient` 的默认值，
   请求 URL 变成 `/repos/...`（`unsupported protocol scheme ""`）——即用户最常用的命令 100% 报错。
   改为走 `NewClient`，补回归测试 `TestRunDefaultsToPublicAPI`。单测里都显式传了 `APIBase`，所以只有真机能发现。
2. `web/package.json` 的 `pnpm` 字段在 pnpm 11 已失效 → 构建脚本白名单要写进 `web/pnpm-workspace.yaml` 的 `allowBuilds`；
   漏掉 `vue-demi` 会让 CI 的 `pnpm install --frozen-lockfile` 以 `ERR_PNPM_IGNORED_BUILDS` 失败（本地因 node_modules 已存在而看不出来）。
3. `release.yml` 直接执行 `./scripts/web-embed.sh` 在 runner 上 Permission denied（仓库里是 100644）→ 改 `bash ./scripts/web-embed.sh`，并把脚本置为 100755。
4. 打包步骤在子 shell `cd stage` 后用 `../../dist` 越界到 workspace 之外，`tar: Cannot open` → 先算绝对 `DIST_DIR`，并 `rm -rf stage` 保证可重跑。
5. go.mod 要求 `go 1.27.1`，而 CI 的 `GO_VERSION=1.24` 导致每次构建都额外下载 toolchain（日志里一堆 tar 报错）→ 版本对齐。
6. `install.sh` 原来只提示 `sudo gatehub update`，但二进制不在 PATH 上 → 安装时软链 `/usr/local/bin/gatehub`（systemd 的 `ExecStart` 仍指向真实路径）。
7. `upload-artifact@v4` **默认不打包隐藏文件**，而 Nuxt 产物在 `.output`（隐藏目录）→ CI 的上传步骤静默跳过（step 仍 success）；
   改为传 `web/.output/public` 并加 `if-no-files-found: error`，让这类失败立刻显形。
8. CI 的 `web` 作业曾用 job 级 `defaults.run.working-directory: web` + `continue-on-error: true`：
   前者让 `uses` 步骤的路径解析一起偏移（`web/web/.output`），后者把真实失败掩盖成「整体 success」。
   现在改为每个 `run` 步骤显式 `working-directory`，并且 web / e2e 都必须绿。
9. CI 新增 `e2e-install`（debian:12 容器）真的跑一遍一条命令安装：`--dry-run` 不落盘 → 内嵌站点二进制装进容器 →
   断言 config/三密钥 0600、`/healthz`、首页 HTML、幂等重装密钥不变、`gatehub update --check` 打真实 API。现在为 CI 必过项。

## 3. 已完成模块

| 模块 | 文件 | 测试 |
|---|---|---|
| 领域实体/错误码 | `internal/model/*` | — |
| 配置分层与校验 | `internal/config/*` | 8 |
| SSE 解析 | `internal/sse/*` | 5 |
| 计费公式 | `internal/billing/*` | 11 |
| 安全（Argon2id/AES-GCM/HMAC） | `internal/security/*` | 7 |
| 缓存/限流（内存 + Redis） | `internal/cache`、`internal/ratelimit` | 4 |
| 可观测性 | `internal/observability` | — |
| 鉴权与会话 + **TOTP** | `internal/auth/*` | 20+（含 RFC6238 官方向量、jti、重放） |
| 上游适配器（6 类） | `internal/upstream/*` | 8 |
| 数据面 | `internal/proxy` + `quota` + `routing` + `usage` | 29 |
| 控制面 | `internal/httpapi/*`（含静态托管外部/内嵌双来源、2FA 守卫） | RBAC/参数/错误体/静态/守卫 |
| 内嵌站点 | `internal/webui`（`//go:embed all:assets`） | 3（FS 形状 / 前缀剥离 / embed 前缀可读） |
| 站点自定义素材 | `internal/siteassets`（魔数校验/大小上限/槽位语义） | 3（位图白名单、拒绝 SVG/ICO 限定、版本化 URL） |
| 存储（内存） | `internal/store/mem/*` | 全量仓储与状态机 |
| 存储（MySQL） | `internal/store/mysql/*` + `migrations/*` | 17 纯函数 + 9 集成（真实 MySQL 8.0.28 实测通过）+ 分区计划 8 |
| 支付/分销 | `internal/payment`、`internal/affiliate` | 12 |
| 对账 | `internal/reconcile` | 5 |
| 装配 + 自动 TLS | `internal/app` | 6 |
| CLI | `cmd/cli` | — |
| 初始化（装完即用） | `internal/bootstrap`（配置模板/密钥/迁移/种子/管理员，幂等） | 6（幂等/force/DSN 转义/权限/内存-注入存储） |
| 自更新 | `internal/selfupdate`（Release 解析/产物命名/SHA256/替换/回滚/钩子） | 16（版本比较、校验失败、回滚、无服务提示、错误信息） |
| 内嵌迁移 | `internal/store/openstore/migrations_gen.go` + `genmigrations -check` | 4（与磁盘 SQL 同步、版本顺序、目录源回退） |
| 一条命令安装 | `install.sh`（下载/校验/init/systemd/健康检查/幂等/离线 `--local-bin`） | WSL2 root + systemd + MySQL 实测 10/10 断言 |
| 发布流水线 | `.github/workflows/release.yml`（web 只建一次 → 5 平台 → SHA256SUMS → Release） | 产物命名与 `selfupdate.AssetName` 对齐 |
| 假上游 | `cmd/mockupstream` | — |
| Worker | `cmd/worker` | — |
| 前端 | `web/`（26 页面 + 16 ui 组件） | 构建通过（vue-tsc 24 既有类型告警，0 在新增页面） |
| 前端设计系统（黑白工业风） | `web/app/assets/css/main.css`（唯一 token 真源） | `pnpm lint` 0 error；111 路由重建；内嵌站点实测 |
| 渠道模型显式价 | `internal/cpricing` + `migrations/0003_channel_prices` + `/admin/channel-prices` | 4（Resolve/缓存/单位口径）+ 2（数据面端到端）+ 5（管理端 CRUD/绑定/越权）+ 2（真实 MySQL 仓储） |
| 分组倍率落库（真实库修复） | `migrations/0004_usergroup_settings` | 1（真实 MySQL 上断言 4 个 `usergroup:*` 键可反序列化且 ratio>0） |

## 4. 本轮新增能力（相对上一里程碑）

1. **TOTP 两步验证**（`internal/auth/totp.go`）：HMAC-SHA1/30s/6 位/±1 窗/常量时间比较；`IssueStepUp` 真实校验，绑定后空码一律 401，同码 90s 防重放；新增 `/user/totp/{setup,enable,disable}` 与状态查询。
2. **jti 黑名单**：登出与改密写 `gh:jti:black:{jti}`（TTL=剩余有效期），`ParseSession` 查库前先命中黑名单 → 旧令牌立即 401。
3. **可选强制 2FA**：`auth.require_2fa_admin=true` 时未绑定 TOTP 的管理员访问 `/admin/*` 403（`totp_guard.go`），能力缺失 503（fail-closed）。
4. **worker 三类任务**：超时关单（`ListPendingBefore` + 审计）、每小时对账（`usage_hourly` vs `usage_logs`，1 元阈值只告警不改账）、分区维护（`REORGANIZE pmax` 补未来两月 + `DROP` 过期，幂等），`cache.Incr` 租约单实例。
5. **网关同源托管前端**：两种来源——`server.static_dir` 外部目录（可热替换）与 `//go:embed` 内嵌产物（默认）；SPA 回退、`/_nuxt/**` immutable、`/v1` 与 `/api` 优先、路径穿越/隐藏文件防线、HEAD/Range 支持。
6. **内置 ACME**（`internal/app/tls.go`）：autocert、证书缓存 0700、:80 挑战与 301、端口占用降级 TLS-ALPN、失败即退出。
7. **install.sh 前端产物**：`--web-src` / 离线包 / Release 下载（SHA256 校验）+ lite 写入 `auto_tls`/`static_dir`；unit 模板的 `[LITE_ONLY]` 能力行已就绪。
8. **前端联调**：`useApi`（Bearer、401 单飞刷新重放、`X-Request-Id`、`ApiError`）、`useStepUp`+`UiStepUp`、16 个 console/admin 页面接真实契约；SEO 页面彻底静态化。
9. **运营接口补齐**（本轮）：`GET /admin/audit-logs`（按 action/actor_id 过滤，可选能力缺失时标注 filtered=false）、`GET /usage/export` 与 `GET /admin/usage/export`（CSV 流式、10 万行上限、UTF-8 BOM、公式注入中和）；`Redemption/Withdrawal/Invoice/AuditLog.id` 与 `Withdrawal/Invoice/Order.user_id`、`Commission.from_user_id` 改为对外可见，使审批/开票/禁卡密在 UI 上可操作。
10. **后台运营页**：提现审核、发票开具、卡密批次（明文一次性导出 .txt）、审计日志四页 + 侧边栏入口。
9. **MySQL 与内存语义对齐**：`AddUsed` 负数夹 0、订单 `paid_at`/状态机、卡密/佣金/提现/发票终态不可回退。
10. **验收脚本**：新增 `tests/e2e-commerce.ps1`、`tests/mysql-integration.ps1`（`-Docker` 或 `-Dsn`）、`dev.ps1 smoke`。
11. **前后端不分离（本轮）**：新增 `internal/webui`（`//go:embed all:assets` 编入 Nuxt 产物）+ `scripts/web-embed.{ps1,sh}` 同步脚本 + `make web-embed` / `dev.ps1 embed`；`Server.mountStaticSite` 支持内嵌来源并保留 `static_dir` 覆盖与自动回退；`gatehub -version` 输出 `web_embedded=true|false`，`install.sh` 据此跳过 web 包下载并把 `static_dir` 置空；Docker/CI 增加产物同步步骤（`dockerignore` 瘦身上下文）。交付形态变为「一个可执行文件 + 一个端口」。
12. **前端视觉重构为黑白工业风**：`main.css` 重写为唯一 token 真源——纸白/墨黑双色 + 单一危险红（`#B3261E`，仅错误与危险操作）、零圆角、零渐变、零柔光；层级改由 1px 硬线、反相块（`.plate`）与硬偏移块影（浮层）表达。组件层：Button 实心墨块悬停整块反相、Badge 用「反相/实线/虚线描边」区分状态、Table 表头 ink 下划线 + 行用软分隔、Input 去柔光 focus ring 交回全局 2px ink outline、Skeleton 改静态灰块+1px 描边。布局层：三套布局去掉 `backdrop-blur`，管理后台侧栏固定纯黑（操作台意象），控制台/后台激活项为反相铭牌。首页改为「顶栏规格牌 → 主张 + 终端请求样例 → 四格工程图规格条 → 整块分格能力面板 → 非对称 CTA」。图表折线去平滑、走线性。
13. **站点自定义（品牌）**：新增 `site_assets` 表与 `internal/siteassets`（PNG/JPEG/WebP/ICO、拒 SVG、≤512KB、魔数判定），公开 `GET /api/v1/site/assets/{kind}` 走内容哈希 + immutable + ETag，管理端 POST/DELETE 全程审计；`/api/v1/site` 增 `branding`（站名/标题模板/页脚/备案/客服邮箱/社交/Logo/Favicon/OG，上传优先于外链）；前端新增 `useSiteBranding`，站点名统一由 `app.vue` 的 `titleTemplate` 拼接、页面标题不再写死品牌，三套布局的 Logo/页脚全部改读运行时品牌，后台「品牌与站点」面板支持上传、预览与标题实时预览。
14. **一条命令安装 + 自更新（本轮）**：根目录 `install.sh` 一条 `curl | sudo bash` 完成「选产物 → SHA256 校验 → `gatehub init`（配置/三密钥/建表/种子/管理员）→ systemd → `/healthz`」；`gatehub` 单二进制新增 `init|migrate|update|version` 子命令，`gatehub update` 自带「下载→校验→新二进制迁移→重启→健康检查→失败回滚」；迁移 SQL 用 `go:embed` 编进二进制（`make gen-migrations` + CI `-check` 防漂移）；`.github/workflows/release.yml` 在 tag 时产出 linux/darwin/windows × amd64/arm64 的 tar.gz/zip + `SHA256SUMS`，并附 `install.sh`、`config.example.yaml`。安装与升级都不再需要仓库目录、Node、migrations 文件夹。

## 5. 关键约束（对所有后续改动）

- 金额：`int64` 微元（1 元 = 1e6），禁止 float 记账，仅倍率相乘后 `math.Ceil`。
- 额度：任何代码不得直写 `users.quota_available`，只能经 `quota.Reserve/Settle/Release` 或 `store.Users().AddQuota`。
- 接口：`docs/CONTRACTS.md` 为冻结真源；实现类型名 `ServiceImpl`，调用方用接口类型；扩展能力一律类型断言可选接口。
- 本地零依赖：`store.driver=memory` + `redis.driver=memory`；密钥由 `scripts/gen-keys.ps1` 生成到 `keys/`（gitignore）。
- 格式化：`gofmt -w` 统一 LF；`.gitattributes` 固定行尾。

## 6. 遗留与后续

| 项 | 优先级 | 说明 |
|---|---|---|
| 真实 MySQL/Redis 集成 | P0 | 本机无实例；`tests/mysql-integration.ps1 -Docker` 与 `GATEHUB_TEST_DSN` 已就绪，需在有 Docker 的机器跑一次 |
| install.sh 真机验证 | ✅ 已完成 | 根目录 `install.sh` 已在 WSL2（root + systemd + 真实 MySQL 8.0.28）实测：安装/升级/回滚/幂等重装 10/10 断言通过（见 2.3）；并用**已发布的产物**再验一次（见 2.4）；`deploy/install.sh`（full/cluster）仍只做过 `--dry-run` |
| 首次 GitHub Release | ✅ 已完成 | https://github.com/xgp2012/APIKK/releases/tag/v1.0.0 —— 5 平台产物 + `SHA256SUMS` + `install.sh` + `config.example.yaml` 共 8 个附件，CI 与 Release 流水线均绿（见 2.4） |
| 国内下载加速 | P1 | `install.sh` / `gatehub update` 均支持 `--download-base` 与 `--api-base`，但还没有官方镜像站；CN 直连 GitHub Release 可能很慢（本次实测 CDN 约 20KB/s） |
| 自更新回滚的迁移回滚 | P2 | 目前回滚只换二进制（迁移按 expand/contract 向前兼容），若发布了不兼容迁移需配合 `migrate down`，尚未自动化 |
| 通知中心持久化 | P1 | `store.NotificationRepo` 未在契约中，当前仅返回站点公告 |
| 用量导出 CSV | ✅ 已完成 | `GET /usage/export`、`GET /admin/usage/export`；前端按钮已接真实下载 |
| `Channel.ID` 未序列化 | P1 | 渠道仍用名称定位（`Channel.ID` 为 `json:"-"`）；如需数字 ID 需改 model，待评审 |
| 管理员页面补全 | ✅ 已完成 | 提现审批 / 开票 / 卡密批次 / 审计日志四页已上线 |
| 定价行内删除 | P2 | 列表无 id，需 model 暴露或提供按 (model,group) 删除 |
| `/v1/responses`、`/v1/audio/*` 二进制 | P2 | 暂按 chat JSON 透传 |
| Redis Streams 计量 | P2 | 现为进程内 sink，API 不变可替换 |
| 弱口令字典外置 | P2 | 内置 30 条，生产需 10 万条 |
| 多设备会话管理 | P2 | 后端无接口 |
| 压测报告 | P2 | k6 脚本就绪 |
| 前端类型存量告警 | P2 | `vue-tsc` 全库 24 个既有错误（echarts `CanvasRenderer`、JSON-LD `useHead`、`nuxt.config` 的 `process`/i18n 选项），新增页面 0 错误，不影响构建 |
| 用量 sink 关闭竞态 | P1 | `TestSinkCloseDrains` 偶发「Close 后 0 条落库」（见 §2.2 第 5 条）；需复现后改成单协程 drain 或加锁 |
| 站点品牌进静态 HTML | P2 | 预渲染产物里的 `<title>`/favicon 仍是构建期占位值，hydrate 后才换；如需爬虫/首屏即正确，需网关在托管 HTML 时做「品牌注入 + 按内容哈希缓存」 |

## 7. 运维要点（新增）

- **强制 2FA 上线顺序**：先让管理员各自绑定 TOTP（`/console/settings`），再打开 `auth.require_2fa_admin=true` 并重启；否则管理面立即 403。
- **ACME**：`auto_tls_domain` 必须与访问域名完全一致，且 80/443 可达；证书缓存目录（默认 `<用户缓存目录>/gatehub/acme`）要备份，否则重建时重新申请可能触顶 Let's Encrypt 限额。
- **静态站点发版**（两种形态任选）：
  - 内嵌（默认）：`cd web && pnpm build` → `./scripts/web-embed.sh` → `make build-gateway` → `install.sh --upgrade`（换二进制即换站点，回滚同样原子）；
  - 外部覆盖：把 `server.static_dir` 指向目录并替换其中产物即可（`index.html` 是 no-cache，`/_nuxt/**` 带哈希 immutable），无需重启进程；目录不可用时自动回退内嵌站点。
- **形态迁移不用手改配置**：`install.sh` 在安装/升级/回滚结束时用 `gatehub -version` 的 `web_embedded` 对账 `static_dir`——内嵌二进制（且未显式 `--web-src`）会把 `static_dir` 置空，回滚到未内嵌的旧版则把 `static_dir` 指回 `${WEB_DIR}/public`（存在时），避免「升了版页面没变」或「回滚后站点 404」。
- **对账告警**：worker 每小时输出 `usage_hourly` 与 `usage_logs` 差异，超过 1 元记 Error + 审计 `reconcile.usage_diff`，需值班跟进，不会自动改账。