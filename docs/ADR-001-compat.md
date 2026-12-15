# ADR-001（合集）：兼容形态的四个硬决策

- **状态**：已接受（Accepted），v1 生效中
- **日期**：2026-12-15
- **来源**：[plan.md](../plan.md) 第 23 节「决策记录（ADR 摘要）」中的 ADR-001 / ADR-002 / ADR-005 / ADR-011
- **影响范围**：后端装配（`runtime.mode`）、前端 preset、存储与计量、部署便利性（install.sh / lite / doctor）
- **一句话**：**一套代码、一份制品，用配置覆盖单机 → 多机 → CDN，且部署门槛压到最低。**

> 本文件把四条彼此耦合的决策收在一处，因为它们在实现上互相支撑：
> ADR-001（双形态）决定「不许分叉制品」，ADR-011（lite）是它最极端的落地形态，
> ADR-002（多实例为默认假设）保证从 lite 到 cluster 不需要重写，
> ADR-005（计量异步 + 预扣悲观）是保证「形态变化不影响资损边界」的底线。

---

## ADR-001：兼容双形态（后端单二进制 + 配置；前端 `node-server` / `static` 共用页面代码）

### 决策

- 后端只有**一个** `gatehub` 二进制（linux amd64/arm64 静态链接），形态差异全部来自配置：`runtime.mode`（`single`|`cluster`）、`server.mode`（`lite`|`full`）、`runtime.worker_embedded`、`cache.cdn.enabled`。
- 前端只有**一份** `web/` 代码，通过 `NITRO_PRESET`（`node-server` 默认 / `static` / `cloudflare-pages` / `vercel`）切换产物；页面组件内**禁止**出现 preset 判断。
- 差异收敛到两个常量：`prerenderRoutes`（预渲染路由清单）与 `routeRules`（`/`、`/pricing`、`/models/**`、`/console/**`、`/admin/**` 的表格化规则），一处修改全形态生效。
- 升级路径单向且可回退：A（lite）→ A2（`--full`，同一二进制换参）→ B（改外部 MySQL/Redis + `cluster`）→ C（加 CDN + 边缘规则），反向同样成立。

### 理由

- 三种形态的运维动作几乎相同（同一 unit、同一迁移、同一 doctor），只是拓扑不同；一旦分叉制品，就会产生「修 A 忘 B」的长期成本与不可控的版本漂移。
- 形态切换是**每个客户都会走的路**（起步用 lite，长大加机器），若切换等于重装/重构，转化与留存都会受损。
- 单一制品让「测试一次 = 验证所有形态的代码路径」，CI 只需覆盖 preset 与 `runtime.mode` 的组合矩阵。

### 代价

- `routeRules` / `prerenderRoutes` 必须收敛成常量表：任何「这里特殊判断一下」的诱惑都要被拒绝，否则双形态立刻退化为两套实现。
- lite 形态下模型页是预渲染（价格靠定时重建 + purge），**不是实时**；控制台必须走 SPA，不能依赖 SSR 首屏。
- Caddy/full 形态额外引入 Node 进程与 Caddy 配置面，运维复杂度高于 lite。
- 存储层必须只用 MySQL 8.0 与 MariaDB 10.11 的**交集**特性（不依赖 generated column、不依赖 8.0 专有 JSON 函数），牺牲部分表达能力换兼容。

### 复活条件（只有成立才允许重新讨论）

- 出现**实测证据**表明两种形态的性能无法兼顾（例如 static preset 的边缘 SSR 需求导致 node-server 路径无法优化到 SLO）。
- 或前端框架不再支持「一份代码多 preset」（上游破坏性变更）。

### 落地约束与验收

- `grep -r "NITRO_PRESET" web/` 只允许出现在 `nuxt.config.ts`。
- CI 跑 `build:node` 与 `build:static` 两种产物，且 `pnpm build` 在两种 preset 下页面数量一致。
- 形态切换演练：同一台机器 `--lite` ↔ `--full` 只改参数与配置，不重装、不改二进制哈希。

---

## ADR-002：多实例为默认假设（共享状态一律 Redis，本地只做 TTL ≤ 30s 的加速缓存）

### 决策

- 从第一行代码起把「多副本」当默认：限流、缓存、预扣、渠道状态、价格版本号、队列、对账租约、幂等键全部定义为 Go interface（`Limiter`、`Cache`、`QuotaStore`、`ChannelState`），同时提供 `local`（内存）与 `redis` 两种实现，`runtime.mode` 只负责装配。
- **权威状态一律在 Redis**；进程内存只做加速，TTL ≤ 30s，并订阅 Redis Pub/Sub 失效广播（`invalidate:token:{id}` 等），允许最多 30s 滞后。
- 涉及资金的操作（结算、扣费、兑换、退款）**不得**依赖本地缓存。
- 定时任务（对账、清理）用 Redis 租约（`SETNX` + TTL）保证单实例执行；日志带 `instance_id`；`/readyz` 暴露 `instance_id` / `config_hash` / `db_version`。

### 理由

- 如果把「单机」写成默认、共享状态放在进程内存，那么 M6 的多机化就是一次**重构**而不是**开配置**；重构意味着重新压测、重新验资损边界、重新出事故。
- 单机也能跑（本地 Redis 实例），因此「默认多实例」不牺牲单机体验，只要求容器/进程旁有一个 Redis。
- `config_hash` 让编排层能直接拒绝注册行为不一致的副本，把「配置漂移」从事故变成自动化动作。

### 代价

- 单机形态多一跳 Redis RTT（约 0.2ms，可接受），但要求 Redis 必须可用；Redis 故障时必须进入**显式降级**（限流放宽 2×、预扣改为「上限校验 + 事后结算」，响应头 `X-GateHub-Degraded: ratelimit`），而不是静默失准。
- 两套实现（memory / redis）要同时进 CI，测试量与代码量增加。
- 本地缓存 30s 滞后是**有意的**设计取舍：必须保证「资金路径不走缓存」，否则会超支。

### 复活条件

- **无**。这是资损与可扩展性的底线决策，不设复活条件。
- 唯一允许的演进：在形态 D（多地域，v2）中把「地域内 Redis」替换为「地域内 Redis Cluster」，接口不变。

### 落地约束与验收

- CI 必须同时跑 `local` 与 `redis` 两套实现的用例（`go test -tags=integration`）。
- 压测验收：8 副本线性度 ≥ 85%；跨实例令牌限额误差 < 2%；`kill -9` 单副本在途错误率 < 0.5%。
- 故障验收：停 Redis → `readyz` 反映状态、进入降级并打 `X-GateHub-Degraded`，而不是 500 洪泛。

---

## ADR-005：计量异步 + 预扣悲观 + 每小时对账

### 决策

- **热路径不写 MySQL**：转发链路上只做「鉴权 → 白名单 → 限流 → 定价 → 预扣 → 路由 → 转发 → 结算/释放 → `Sink.Enqueue`」；用量事件先进 Redis Streams，由 worker 批量落库（`batch_size=500`，`flush_interval=200ms`）。
- **预扣悲观**：请求前按「输入 token 估算 + `default_max_tokens`」预扣额度（`quota.Reserve`）；结束后按真实 usage 结算差额（`Settle`），失败/中断走 `Release`（客户端断开按已解析 usage 或估算结算，不全额退款）。
- **每小时对账**：Redis 预扣总和 vs `quota_holds(state=held)` vs 用户余额变动流水三方核对；差异 > 0 立即告警并冻结可疑账户（`status=3`）等人工。
- 失败计费规则固定：`charge_on_upstream_error=false` 时 5xx 不收费；4xx 默认不收费；倍率默认带 +3% 安全边际（`billing.safety_margin`，可关）。
- Redis/MySQL 故障降级：Streams 溢出 → 本地磁盘 spill（上限 2GB，超限丢弃聚合保明细）；订单写入失败 → 客户端 503 + 重试提示。

### 理由

- 同步写 MySQL 会让计费成为吞吐瓶颈，且一次 DB 抖动会直接放大成数据面 5xx；异步批量把「计量」从关键路径摘出去。
- 预扣悲观是**唯一能在并发下防超支**的做法（先扣后算，差额补退）；乐观后算在万级 QPS 下必然超发。
- 每小时对账是「异步带来的可观测性缺口」的补丁：异步允许少量少收，但必须**可发现、可追平**，不能变成静默黑洞。

### 代价

- 极端故障下会出现「少收」而不是「多收」（spill 丢弃、进程崩溃丢最后一批），需要靠对账补收或核销，属于**有意的方向性取舍**。
- 端到端计量有秒级延迟（200ms flush + 批量），「实时余额」在控制台可能短暂滞后（用预扣值展示，结算后修正）。
- 需要额外维护 spill 目录磁盘水位、Streams 长度（`stream_maxlen=1000000` 上限）与 lag 告警（10k 阈值）。
- 对账任务本身要有租约（ADR-002），否则多副本重复执行会误冻账户。

### 复活条件

- **无**。方向性取舍（宁可少收不可多收）不随规模变化而改变。
- 若上游厂商提供**官方事后账单**且覆盖全部模型，可把对账源从「三方核对」升级为「以厂商账单为准」，但预扣悲观与异步计量不变。

### 落地约束与验收

- 预扣不泄漏：并发 1000 请求压测后 `held` 集合必须清零，`held` 总和与余额变动流水一致。
- 结算准确性：单元测试覆盖「流式中断」「上游 429/5xx」「客户端断开」「usage 缺失走估算」四类分支，覆盖率 ≥ 85%（`quota`/`billing`/`payment`）。
- 回填能力：kill -9 worker 后重启，Streams 中未 `XACK` 的事件必须被 `XAUTOCLAIM` 接管并落库，行数不少。

---

## ADR-011：lite 单进程 + 浏览器配置向导；坚持单一 MySQL，不做 SQLite

### 决策

- `gatehub --mode lite`：**一个进程**内嵌 worker + 预渲染站点（`go:embed`）+ 控制台 SPA + 内置 ACME（Let's Encrypt/ZeroSSL，HTTP-01 + TLS-ALPN）。只依赖 MySQL，不需要 Node、不需要 Caddy、不需要独立 worker。
- 未初始化时自动进入 `/install` 向导：仅本机或 `--wizard-allow <ip>` 可访问，10 分钟无操作退出；3 步填完域名/管理员/数据库/支付；提交即写配置并平滑重启；已初始化后再访问返回「已初始化」。所有变更写审计。
- 配置分层：内置默认值 < `config.yaml` < 环境变量 < 命令行；**只需 `domain` 与 `admin_email` 两项即可启动**，空配置启动提示「用向导完成」而不是抛栈。
- `gatehubctl doctor` 只检查不修复，每条结论附一条**可复制的修复命令**。
- **不做 SQLite**：宁可要求一个 MySQL，也不引入第二套 SQL 方言与一致性路径。lite 的 MySQL 由安装脚本包管理器/容器安装，或用 `--mysql-remote` 指向外部托管库。

### 理由

- 部署门槛是转化率第一杀手：装 4 个组件、改 3 个 YAML、申请证书失败的组合，会让绝大多数人在 10 分钟内流失。「2C2G 上三条命令、5 分钟首调成功」是产品级指标，不是运维优化。
- 单进程把「端口、TLS、静态站点、worker」四件事收进一个可执行文件，故障面与重启面都只有一个。
- 拒绝 SQLite 是 ADR-001（单一实现）的直接推论：两套 SQL 方言意味着两条一致性路径、两套迁移、两套测试矩阵，并且分页/并发/分区能力差异会在规模上来时反噬。

### 代价

- lite 下模型页为预渲染（价格靠定时重建 + purge），**不是实时**；控制台走 SPA（首屏无 SSR）。需要实时价格与更好 SEO 的用户必须切 `--full`。
- 单进程意味着「worker 与网关同生共死」：网关重启会影响计量消费（靠 Streams 堆积与 `XAUTOCLAIM` 追平，lag 会短暂升高）。
- 内置 ACME 要求进程绑定 443：需要 `AmbientCapabilities=CAP_NET_BIND_SERVICE`（或 setcap），SELinux 系还需 `semanage port` 放行——这些都得由 install.sh 处理掉，脚本复杂度上升。
- 仍然必须有一个 MySQL：无法做到「真正零依赖」，`--mysql-remote` 与包管理器装库是唯一出路。

### 复活条件

- **lite 用户占比 > 80% 且明确要求实时价格** → 改默认为 `--full`（把完整形态当默认，lite 变可选）。
- 出现「无法提供 MySQL 的部署环境」且占比足够大 → 才讨论引入第二数据库（届时必须按 ADR-001 的方式重新评估，而不是悄悄加一条 SQLite 分支）。

### 落地约束与验收

- 2C2G VPS：安装到首调成功 ≤ 5 分钟、≤ 3 条命令、不需要手工编辑任何配置文件；RSS < 300MB；常驻 1 个进程。
- 支持矩阵（M5 CI 必须全绿）：Debian 12、Ubuntu 22.04/24.04、Rocky 9、Alma 9、Fedora 40+、Alpine 3.20、arm64、Docker（distroless 非 root）、Podman；每台跑「装 → 首调 → 升级 → 回滚 → 卸载」并记录耗时。
- 向导安全：仅本机/白名单可访问；已初始化后返回「已初始化」；初始化动作写审计；10 分钟闲置退出。
- `master.key` 缺失时**拒绝启动**（fail-closed），不允许「先生起来再说」。

---

## 附：四条决策的相互关系

```
ADR-001（一套代码多形态）
   ├─ 后端：单二进制 + runtime.mode ────────┐
   ├─ 前端：一份代码 + NITRO_PRESET ────────┤
   │                                        ├─→ ADR-011（lite 是最极端落地形态：单进程 + 向导 + 单一 MySQL）
   └─ 存储：MySQL/MariaDB 交集特性 ─────────┘
                                            
ADR-002（多实例为默认假设） ── 保证 lite → cluster 是「开配置」而不是「重构」
ADR-005（计量异步 + 预扣悲观 + 对账） ── 保证形态变化不改变资损边界
```

**变更流程**：任何一条的复活条件成立时，先在本文件追加「变更记录」，再改 [plan.md](../plan.md) 第 23 节与对应实现；不允许绕过 ADR 直接改代码。