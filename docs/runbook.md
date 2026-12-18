# GateHub 运维手册（Runbook）

> 上位依据：[plan.md](../plan.md) 14.10（应急响应）、16.3（systemd）、16.4（升级/回滚/备份）、16.6（多机细则）、16.7（CDN 与源站保护）、21（决策基线）。
> 配套脚本：[install.sh](../install.sh)（一条命令安装 lite）、[deploy/install.sh](../deploy/install.sh)（full/cluster 的 13 步安装）、[deploy/uninstall.sh](../deploy/uninstall.sh)、`gatehub` 子命令与可选的 `gatehubctl`。

**通用约定**

| 项 | 值 |
|---|---|
| 配置 | `/etc/gatehub/config.yaml`（0600，属主 `gatehub`） |
| 密钥 | `/etc/gatehub/{jwt.key,pepper.key,master.key}`（0600，各 32 字节；`deploy/` 形态另有 `origin.token`/`cdn.token`/`epay.key`） |
| 二进制 | lite 单二进制 `/opt/gatehub/bin/gatehub`（上一版 `gatehub.previous`）；full 为 `/opt/gatehub/bin/{gatehub,gatehub-worker,gatehubctl}` |
| 数据 | `/var/lib/gatehub`（附件/spill）· 日志 `/var/log/gatehub` · 备份 `/var/backups/gatehub` |
| 服务 | `gatehub`（lite，单二进制）· `gatehub-gateway`/`gatehub-worker`/`gatehub-web`（full） |
| 探针 | `http://127.0.0.1:8420/healthz`（活）· `/readyz`（就绪，含 `config_hash`/`db_version`）· `/metrics`（仅内网） |
| 统一入口 | `curl -fsS http://127.0.0.1:8420/readyz \| head -c 400` |

**每类事故先做这三件事**（30 秒）：

1. **止血**：切断受影响面（吊销凭据 / 关渠道 / 摘流量），宁可误伤不可漏放。
2. **留证**：`journalctl -u gatehub-gateway --since "-2h" > /tmp/inc-$(date +%s).log`，不要先重启清日志。
3. **通报**：在事故频道报「已发现 + 正在止血 + 预计下次更新」，之后再查根因。

---

## 0. 安装与升级（lite 单二进制）

```bash
# 安装（幂等，可重跑；产物过 SHA256，失败不留半装）
curl -fsSL https://raw.githubusercontent.com/xgp2012/APIKK/main/install.sh | sudo bash -s -- \
  --domain gw.example.com --dsn 'gatehub:pass@tcp(127.0.0.1:3306)/gatehub?parseTime=true'
```

脚本的落点：`/opt/gatehub/bin/gatehub`、`/etc/gatehub/{config.yaml,jwt.key,pepper.key,master.key}`、
`/etc/systemd/system/gatehub.service`，以及命令软链 `/usr/local/bin/gatehub`（所以 `sudo gatehub update` 开箱可用）；
先 `gatehub init`（建表 + 种子 + 管理员）再起服务，最后轮询 `/healthz`。
产物与校验和见 <https://github.com/xgp2012/APIKK/releases/latest>。

**升级**（`gatehub update` 自带回滚，不要手工 `scp` 覆盖二进制）：

```bash
sudo gatehub update --check                  # 只看版本与发布说明
sudo gatehub update                          # 下载→SHA256→migrate up→restart→健康检查
sudo gatehub update --version v1.2.3         # 指定版本（可降级需 --force）
sudo gatehub update --dry-run                # 只打印动作
```

**升级失败的判定与处置**

| 现象 | 含义 | 处置 |
|---|---|---|
| `SHA256 校验失败` / `没有 ... 在 SHA256SUMS` | 产物损坏或被篡改 | 一个字节都没落盘，重跑即可；持续失败查镜像/代理 |
| `数据库迁移失败` 且提示「已回滚」 | 新版本迁移在真实库上失败 | 旧二进制已换回、服务已重启；用 `journalctl` 看迁移错误，修 SQL 后重新发版 |
| `健康检查未通过` 且提示「已回滚」 | 新版本起不来（配置/依赖不兼容） | 同上；`gatehub.previous` 保留，可手工回滚 |
| `没有检测到 systemd 服务` | 非 systemd 部署（容器/裸跑） | 二进制已更新，按你的守护方式重启进程 |

**手工回滚**（自动回滚之外的最后手段）：

```bash
sudo systemctl stop gatehub
sudo mv /opt/gatehub/bin/gatehub.previous /opt/gatehub/bin/gatehub
sudo chmod 0755 /opt/gatehub/bin/gatehub
sudo systemctl start gatehub && curl -fsS http://127.0.0.1:8420/healthz
# 迁移回滚：gatehub migrate down 1 -config /etc/gatehub/config.yaml（确认 down 脚本存在）
```

**密钥与备份**：`*.key` 丢失或重建会使全部会话/API Key 密文失效——升级不会碰这三个文件，
但要纳入备份（`/etc/gatehub` 整个目录，权限 0700）。`gatehub init` 对已有配置只提示、不覆盖。

---

## 1. API Key（用户令牌）泄露

### 15 分钟内动作

```bash
# 1) 定位令牌：按 key 前缀/用户/最后使用时间查（后台「令牌」页或 SQL）
#    tokens 表只存 sha256(pepper‖key)，不可反查明文 → 用用户上报的 key 前缀 + 用户 id 定位
mysql -ugatehub -p gatehub -e "
SELECT id, uuid, user_id, name, key_prefix, status, last_used_at
FROM tokens WHERE key_prefix='<上报前缀>' ORDER BY last_used_at DESC LIMIT 20;"

# 2) 立即吊销（status=2 已吊销）——优先用后台/管理 API，确保审计留痕
curl -sS -X PATCH "http://127.0.0.1:8420/api/v1/tokens/<id>" \
  -H "Authorization: Bearer <管理 JWT>" -H 'Content-Type: application/json' \
  -d '{"status":2}'

# 3) 查该令牌近 24h 用量异常（金额、模型、IP、并发）
mysql -ugatehub -p gatehub -e "
SELECT DATE_FORMAT(created_at,'%H:%i') t, COUNT(*) req, SUM(cost_micro)/1000000 AS yuan
FROM usage_logs WHERE token_id=<id> AND created_at > NOW() - INTERVAL 1 DAY
GROUP BY t ORDER BY t DESC LIMIT 30;"

# 4) 若涉及资金：冻结该用户（status=3 待审核），通知用户改密 + 重新签发令牌
```

### 后续

- 复盘泄露路径：前端仓库/截图/日志/客服工单/浏览器插件；检查 `observability.log_prompt=false`（默认关）与访问日志是否落明文 Key。
- 收紧：对高价值账户启用「查看完整 Key 需 step-up 2FA」；`auth.token_max_age_days` 从 90 天降到 30 天。
- 加固断言：日志中不得出现 `Bearer ` 后的完整 key（CI 加 grep 断言）；支持包 `support-bundle` 自动脱敏断言不过即中止。
- 若确认被滥用产生费用：按账单给用户补偿或追回，记录在事故档案。

---

## 2. 上游渠道密钥（如 OpenAI/Anthropic Key）泄露

### 15 分钟内动作

```bash
# 1) 禁用渠道（enabled=false）——务必先禁，再轮换，避免新请求继续用泄露 Key
curl -sS -X PATCH "http://127.0.0.1:8420/api/v1/admin/channels/<id>" \
  -H "Authorization: Bearer <root JWT>" -H 'Content-Type: application/json' \
  -d '{"enabled":false}'

# 2) 上游厂商后台轮换 Key（禁用旧 Key / 生成新 Key），随后写回（信封加密入库）
curl -sS -X PATCH "http://127.0.0.1:8420/api/v1/admin/channels/<id>" \
  -H "Authorization: Bearer <root JWT>" -H 'Content-Type: application/json' \
  -d '{"api_key":"<新 Key>"}'

# 3) 恢复渠道并验证一次真实调用（管理端「测试」按钮 = POST /api/v1/admin/channels/{id}/test）
curl -sS -X POST "http://127.0.0.1:8420/api/v1/admin/channels/<id>/test" -H "Authorization: Bearer <root JWT>"

# 4) 审计：谁在什么时间读过/改过该渠道
mysql -ugatehub -p gatehub -e "
SELECT created_at, actor_user_id, action, target_type, target_id
FROM audit_logs WHERE target_type='channel' AND target_id=<id>
ORDER BY created_at DESC LIMIT 50;"
```

### 后续

- 收紧二次鉴权：查看/修改渠道 Key 需 root 或 step-up；管理 API 严格 IP 绑定；后台与用户端 API 分路由分限流。
- 轮换 `master.key`（信封加密主密钥）：按 `key_version` 逐步重加密所有上游密钥，旧版本保留一代用于回滚。
- 检查泄露源：前端 `.env`、CI secret、截图工单、第三方 SDK、镜像层（`docker history`）。
- 若泄露 Key 已被用于外部刷量：向厂商申请用量核对并封禁，形成书面记录。

---

## 3. 支付回调伪造（易支付 notify 被伪造/重放）

### 15 分钟内动作

```bash
# 1) 关闭该支付渠道，阻断继续入账
curl -sS -X PATCH "http://127.0.0.1:8420/api/v1/admin/settings" \
  -H "Authorization: Bearer <root JWT>" -H 'Content-Type: application/json' \
  -d '{"payment":{"epay":{"enabled":false}}}'
# 或直接编辑 config.yaml 中 payment.epay.enabled: false 后 reload
systemctl reload gatehub-gateway

# 2) 冻结可疑订单（把状态改为待人工核对，不做入账）
mysql -ugatehub -p gatehub -e "
SELECT order_no, user_id, amount_micro/1000000 AS yuan, status, created_at, paid_at
FROM orders WHERE paid_at > NOW() - INTERVAL 2 HOUR ORDER BY paid_at DESC LIMIT 100;"

# 3) 核对流水：以「上游查单」为准，逐单核实
#    易支付查单接口（后台「订单 → 查单」或直接调 API）
curl -sS "http://127.0.0.1:8420/api/v1/admin/orders?status=1&page=1" -H "Authorization: Bearer <root JWT>"

# 4) 只对核实为真的订单补单（credit），伪造的清零并记录
curl -sS -X POST "http://127.0.0.1:8420/api/v1/admin/orders/<order_no>/credit" -H "Authorization: Bearer <root JWT>"
curl -sS -X POST "http://127.0.0.1:8420/api/v1/admin/orders/<order_no>/refund"  -H "Authorization: Bearer <root JWT>"

# 5) 确认幂等键与验签已生效：同一 notify 重放 100 次只应入账 1 次
#    （验收用例：回调重放 ×100 → 订单 1 条、余额变动 1 条）
```

### 后续

- 增加验签断言测试：`sign`/`sign_type` 校验、金额与 `order_no` 绑定校验、`notify_url` 与来源 IP 校验、时间戳容差 ±5min。
- 补齐**查单兜底**：回调缺失时由对账任务主动查单补齐（plan 9.1）；所有回调报文全量留档（含原始 form）。
- 风控：同支付账号多用户聚类、单用户短时高频小额充值 → 人工审核队列。
- 若已造成资损：冻结相关账户余额（`status=3`）等待人工，财务对账后按流程追回。

---

## 4. 源站被直打（绕过 CDN/WAF）

**症状**：`origin_bypass_requests` 突增、源站带宽/CPU 打满但 CDN 指标正常、访问日志出现非 CDN 网段 IP。

### 15 分钟内动作

```bash
# 1) 防火墙立即只留 CDN 回源段（示例：阿里云 CDN + Cloudflare 官方段）
#    nftables：
nft list ruleset > /tmp/nft-backup-$(date +%s).nft
nft flush chain inet filter input 2>/dev/null || true
# 只放行 SSH（限管理 IP）+ CDN 段 80/443，其余 DROP
# （把 <CDN_CIDR...> 换成供应商当日列表）
cat >/etc/nftables.d/gatehub-allow.nft <<'EOF'
tcp dport { 80, 443 } ip saddr { <CDN_CIDR...> } accept
tcp dport { 80, 443 } drop
EOF
nft -f /etc/nftables.d/gatehub-allow.nft

# 2) 若 CDN 支持：开启「Under Attack」/ 挑战页（注意 /v1/* 不得挑战，会破坏 SDK）
# 3) 换源站 IP：云厂商弹性 IP 换绑 → 更新回源 DNS（origin-<rand>.example.com）→ 观察 CDN 回源恢复
# 4) 必要时临时下线高成本页：/models 返回静态兜底页（避免源站被打穿）
```

### 后续

- 排查 IP 泄露路径：CT 日志、DNS 历史（SecurityTrails 类）、子域枚举、邮件头、错误页、GitHub 仓库、扫描器指纹。
- 长期收敛：回源域名独立且不进 sitemap/页面/邮件；开启 Authenticated Origin Pulls（mTLS）或 `X-Origin-Token`（`/etc/gatehub/origin.token`，可热轮换）；fail2ban 基于 Caddy/Nginx 日志封 4xx/连接异常。
- 定期（每周）跑一次「从非 CDN 段直连源站」的探测，必须被拒；记录在巡检清单。

---

## 5. 多机配置漂移（副本间行为不一致）

**症状**：部分副本 `/readyz` 的 `config_hash` 不同；同一令牌在不同副本上限额/计费表现不一致。

### 15 分钟内动作

```bash
# 1) 抓全量副本的配置指纹（编排层应据此摘除不一致实例）
for h in 10.0.1.11 10.0.1.12 10.0.1.13; do
  echo -n "$h: "; curl -fsS "http://$h:8420/readyz" | head -c 300; echo
done

# 2) 以配置库（单一真源）为准强制重新下发：rsync/Ansible 覆盖 /etc/gatehub/config.yaml
#    然后逐台 reload（改价格/渠道用 reload；改端口/DB 需 restart）
ansible gatehub -m copy -a "src=configs/prod/config.yaml dest=/etc/gatehub/config.yaml mode=0600"
ansible gatehub -m systemd -a "name=gatehub-gateway state=reloaded"

# 3) 摘除哈希仍不一致的实例（LB 健康检查基于 /readyz；先摘流再查原因）
#    确认后重启：systemctl restart gatehub-gateway
```

### 后续

- 强制 `runtime.config_hash_check: true`（默认开）：编排层对哈希不一致的实例**直接不注册**。
- 配置集中管理：配置库 + CI 校验（模板与线上 schema 版本一致才允许发布）；禁止 SSH 手改。
- 全局状态一律走 Redis（限流桶、预扣、熔断、价格版本号），本地缓存 TTL ≤ 30s 且订阅 `invalidate:*` 失效广播 —— 涉及资金的操作不得依赖本地缓存（ADR-002）。
- 时钟：chrony 必装，偏移 > 2s 告警（影响签名时间戳与限流窗口）。

---

## 6. 数据库被入侵

**判定**：异常账号/异地登录、`audit_logs` 被删除或断档、出现未知用户/余额变动、binlog 异常。

### 15 分钟内动作

```bash
# 1) 断网隔离：把 MySQL 只留在管理网段，切断业务流量（宁可停机）
#    云安全组：仅允许 127.0.0.1 与 DBA 跳板；同时把 gateway 摘流
systemctl stop gatehub-gateway gatehub-worker    # 或 LB 摘流 + 停 worker
# 2) 立即全量轮换 secret（假定全部已泄露）
#    master.key / pepper.key / origin.token / 支付 key / DB 口令 / JWT 签名密钥
#    注意：pepper 轮换会使所有 API Key 失效（需重新签发），master.key 轮换需重加密上游密钥
openssl rand -hex 32 > /etc/gatehub/master.key.new && chmod 600 /etc/gatehub/master.key.new
openssl rand -hex 32 > /etc/gatehub/pepper.key.new && chmod 600 /etc/gatehub/pepper.key.new
# 3) 取证镜像留存 30 天（磁盘快照 + binlog + 审计表导出），再动恢复
```

### 后续（恢复顺序，不可跳步）

1. **从 binlog 做时间点恢复**到入侵前的位点（`mysqldump --single-transaction` 全量 + binlog 增量）；不要直接拿最近全量备份覆盖。
2. 恢复后校验：`usage_logs` 行数、余额与 `quota_holds` 对账（每小时任务）、`audit_logs` 连续性。
3. 全量轮换 secret 后重新签发 API Key（通知用户），支付渠道 key 重新绑定。
4. 修复入口：审计表 `UPDATE/DELETE` 权限已被收回（DB 用户只 INSERT）；排查 `store` 层 SQL 拼接、后台弱口令、暴露的 3306、旧的只读账号。
5. 按合规要求通知受影响用户（数据最小化下泄露面为邮箱/用户名/用量，不含正文）。

---

## 7. 日常巡检清单

### 每日（5 分钟）

| 项 | 命令 / 判据 |
|---|---|
| 三个 unit 状态 | `systemctl is-active gatehub-gateway gatehub-worker gatehub-web` 全 `active` |
| 就绪与配置指纹 | `curl -fsS /readyz` 200 且 `config_hash` 与配置库一致 |
| 错误率与延迟 | `/metrics`：上游 5xx 比例 < 1%、P95 < 1.5s |
| 队列 lag | `gatehub_usage_lag` < 10k（超限计量会进入 sample 模式） |
| 预扣对账 | `quota_holds(state=held)` 与 Redis 预扣总和差异 = 0（差异 > 0 立即告警 + 冻结可疑账户） |
| 磁盘 | `df -h /var/lib/gatehub /var/log` > 20%；`du -sh /var/lib/gatehub/spill` < 2GB |
| 日志异常 | `journalctl -u gatehub-gateway --since -24h \| grep -c ERROR`（基线对比，突增 3× 报警） |
| 备份结果 | 当日 `/var/backups/gatehub/` 有新增文件且退出码 0 |

### 每周（30 分钟）

- 复核 CDN：`cdn_cache_hit_ratio`、`cdn_origin_5xx`、`cdn_sse_first_block_ms`（首块 < 1s）、`origin_bypass_requests`（突增 = 攻击或配置错误）。
- 跑一次 SSE 边缘验收：`curl -N -sS -D- --trace-time https://<cdn-host>/v1/chat/completions ...`，断言无 `cf-cache-status: HIT`、块间隔 < 1s。
- 源站直连拒绝验证：从非 CDN 段 `curl --resolve origin-<rand>.example.com:443:<源站IP>` 必须被拒/无响应。
- 依赖与漏洞：`govulncheck ./...`、`npm audit --production`、镜像扫描（trivy），高危项进周迭代。
- 时钟偏移：`chronyc tracking` |offset| < 2s。
- 巡检备份文件名与保留策略（daily 7 份）；抽查一次 `restore --from` 到临时库（见第 9 节）。
- 证书到期（见第 10 节）与 CDN/域名控制台告警确认。

### 每月（2 小时）

- **故障演练**（择一）：kill -9 单副本 / Redis 主从切换 / MySQL 只读闪断 / 上游 50% 错误 / CDN 回源 502。
- 容量复核（plan 16.6 公式）：`副本数 = ceil(峰值QPS / (单副本实测QPS × 0.6))`；`总连接 ≈ 副本数 × 64 ≤ max_connections × 0.8`。
- 审计日志完整性：`audit_logs` 无断档、无 UPDATE/DELETE（DB 权限层面验证一次）。
- 敏感凭据轮换（至少 `origin.token`；`cdn.token` 随 CDN 供应商要求）。
- 计费抽样：随机 20 个订单/用量行与上游账单核对（差异 > 0.5% 排查倍率与安全边际）。
- 依赖升级与 CVE 跟踪；`go.mod` / `pnpm-lock.yaml` 变更走灰度。

---

## 8. 发布与回滚步骤

### 发布（单机 / lite）

```bash
# 0) 预检
sudo /opt/gatehub/bin/gatehubctl -config /etc/gatehub/config.yaml doctor
sudo /opt/gatehub/bin/gatehubctl -config /etc/gatehub/config.yaml backup --to /var/backups/gatehub/

# 1) 升级（脚本内部：下载 → SHA256 校验 → migrate up → 原子 rename → restart → 30s 健康检查）
sudo bash deploy/install.sh --upgrade

# 2) 验收
curl -fsS http://127.0.0.1:8420/healthz && curl -fsS http://127.0.0.1:8420/readyz | head -c 300
curl -N -sS http://127.0.0.1:8420/v1/chat/completions -H "Authorization: Bearer $KEY" \
  -H 'Content-Type: application/json' -d '{"model":"gpt-4o-mini","stream":true,"messages":[{"role":"user","content":"数到20"}]}' | head -20
```

失败会自动回滚（二进制 + `migrate down 1`，仅在本次确有迁移时）。

### 发布（多机，形态 B/C）

严格顺序（plan 16.4 / 16.6）：

1. **停 worker**（排空 Stream 缓冲并 XACK）：`systemctl stop gatehub-worker`（全部副本）。
2. **迁移（expand）**：`gatehubctl migrate up`（先加列/加表，向后兼容；禁止同版本内「改列类型 + 改代码路径」）。
3. **逐台滚动 gateway**：每台 `SIGTERM` 后等在途请求 ≤ 60s（SSE 上限 600s 期间 LB 已摘流）→ 起新版本 → `/readyz` 通过后再处理下一台。任一台失败即整批停止并回滚。
4. **启 worker**：确认 lag 回落后再启。
5. **回填 / contract**：数据回填完成后，旧列删除留给下一版本。

```bash
# 逐台（示例：用编排工具驱动）
ansible 'gateway-01' -m shell -a "sudo install -m0755 /tmp/gatehub /opt/gatehub/bin/gatehub.new && sudo mv -f /opt/gatehub/bin/gatehub.new /opt/gatehub/bin/gatehub && sudo systemctl restart gatehub-gateway"
ansible 'gateway-01' -m shell -a "curl -fsS http://127.0.0.1:8420/readyz"
```

### 回滚

```bash
# 单机/lite：回到上一版二进制（脚本先 rename 再健康检查）
sudo bash deploy/install.sh --rollback

# 需要连带回滚迁移（仅一次）：
sudo /opt/gatehub/bin/gatehubctl -config /etc/gatehub/config.yaml migrate down 1
systemctl restart gatehub-gateway

# 多机：按「反序」逐台换回 *.prev；worker 最后启；先确认迁移兼容性再降版本
```

**回滚判据**：`/readyz` 非 200 超过 30s、错误率 > 5%、流式首块 > 3s、计费差异 > 0.5%。

---

## 9. 备份与恢复演练

### 备份（每日 03:10，systemd timer，保留 7 份）

```bash
sudo /opt/gatehub/bin/gatehubctl -config /etc/gatehub/config.yaml backup --to /var/backups/gatehub/
# 内容：mysqldump --single-transaction 全量 + 配置打包（/etc/gatehub 不含明文以外的密钥导出策略见脚本）
#       + 上传附件 tar；可选 S3/对象存储上传（--s3）
```

timer 参考（安装脚本/运维自行 enable）：

```ini
# /etc/systemd/system/gatehub-backup.service
[Service]
Type=oneshot
ExecStart=/opt/gatehub/bin/gatehubctl -config /etc/gatehub/config.yaml backup --to /var/backups/gatehub/
# /etc/systemd/system/gatehub-backup.timer
[Timer]
OnCalendar=*-*-* 03:10:00
Persistent=true
```

### 恢复演练（每月一次，在临时实例上做，不动生产）

```bash
# 1) 停服务（恢复要求服务停止）
sudo systemctl stop gatehub-gateway gatehub-worker gatehub-web

# 2) 记录当前行数基线
mysql -ugatehub -p gatehub -e "SELECT COUNT(*) FROM usage_logs; SELECT COUNT(*) FROM orders;"

# 3) 恢复
sudo /opt/gatehub/bin/gatehubctl -config /etc/gatehub/config.yaml restore --from /var/backups/gatehub/<file>

# 4) 验证（三项全绿才算通过）
mysql -ugatehub -p gatehub -e "SELECT COUNT(*) FROM usage_logs;"   # 与备份时一致
sudo /opt/gatehub/bin/gatehubctl -config /etc/gatehub/config.yaml migrate status
sudo systemctl start gatehub-gateway && curl -fsS http://127.0.0.1:8420/readyz

# 5) 记录演练报告：备份文件、恢复耗时、行数差异、失败点与修复项
```

**注意**：`restore` 会覆盖现有库，生产上执行前必须确认目标实例；演练用独立实例 + 独立库名。

---

## 10. 证书与域名到期检查

### 证书

```bash
# Caddy（被动 ACME，自动续期；检查到期日与续期结果）
echo | openssl s_client -connect example.com:443 -servername example.com 2>/dev/null \
  | openssl x509 -noout -subject -dates

# 证书文件（Nginx / 手动签发）
openssl x509 -in /etc/letsencrypt/live/example.com/fullchain.pem -noout -enddate

# Caddy 日志里找续期失败
journalctl -u caddy --since -7d | grep -iE "error|renew|acme" | tail -30
```

- 阈值：剩余 **< 30 天** 必须处理；**< 14 天** 升级为事故级（禁止上线发布）。
- 覆盖清单：主域、`www`、`api`、`console`、`admin`、`origin-<rand>`、`api-direct`（五域分离时共 6 张）。
- CDN 侧证书独立持有（主 CDN 阿里云 + 备 Cloudflare），到期时间分别登记；源站证书与 CDN 证书**分离**。
- OCSP stapling 开启检查：`openssl s_client -status` 应返回 `OCSP Response Status: successful`。
- 自动化监控：每日探测脚本写 Prometheus `probe_ssl_earliest_cert_expiry`，告警阈值 21 天。

### 域名与备案

| 检查项 | 频率 | 判据 |
|---|---|---|
| 域名到期 | 每月 | 剩余 > 90 天；开启注册商自动续费 |
| DNS 解析正确性 | 每周 | `dig +short example.com` 指向 CDN；`origin-<rand>` 指向源站且不进 sitemap |
| ICP 备案状态 | 每季 | 备案号有效、主体信息一致；新增域名先备案再上线 |
| NS/注册商账号 2FA | 每季 | 已开启；账号邮箱可恢复 |
| CDN 账号与 API 令牌 | 每季 | `cdn.token` 有效期、purge 权限最小化、双通道（阿里云 + Cloudflare）均可 purge |
| 邮件通知渠道 | 每月 | 证书/域名/备份告警能真实送达值班人 |

---

## 附：一键支持包

```bash
# 脱敏日志 + 配置骨架 + 指标快照 + 迁移状态 + doctor 输出（包内不得含任何密钥明文，自动断言）
sudo /opt/gatehub/bin/gatehubctl -config /etc/gatehub/config.yaml support-bundle
# 事故升级时把它与 /tmp/inc-*.log 一并附在工单里
```