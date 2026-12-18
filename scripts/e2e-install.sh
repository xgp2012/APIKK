#!/usr/bin/env bash
# ---------------------------------------------------------------------------
# GateHub 一条命令安装冒烟测试（CI 用）
#
#   在干净的 debian:12 容器里跑根目录 install.sh（lite 单二进制路径）：
#     ① go build 出 linux/amd64 二进制
#     ② install.sh --dry-run 必须成功且不落盘
#     ③ 真实安装（--local-bin + --store memory + --no-service）
#     ④ 断言：内嵌站点、config 0600、三个 32 字节密钥、/healthz、首页
#     ⑤ 重跑安装，断言密钥哈希不变（幂等）
#     ⑥ gatehub update --check 打真实 api.github.com（默认参数，验证 URL 拼接）
#
#   用法：bash scripts/e2e-install.sh
#   环境：
#     E2E_INSTALL_SKIP=1        跳过（本机无 docker 时的兜底）
#     E2E_INSTALL_TIMEOUT=900   单容器超时秒数
#     E2E_INSTALL_IMAGE         Debian 镜像（默认 debian:12）
#
#   说明：容器里没有 systemd，所以用 --no-service；验证的是安装流程与文件契约，
#   不验证 TLS/ACME 与真实 MySQL（那条路径由 WSL2 真机验收覆盖，见 docs/PROGRESS.md §2.3）。
# ---------------------------------------------------------------------------
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
readonly REPO_ROOT

IMAGE="${E2E_INSTALL_IMAGE:-debian:12}"
TIMEOUT_SECONDS="${E2E_INSTALL_TIMEOUT:-900}"
BIN_DIR="$(mktemp -d)"
trap 'rm -rf "$BIN_DIR"' EXIT

log()  { printf '==> %s\n' "$*"; }
ok()   { printf '✔ %s\n' "$*"; }
skip() { printf '⏭ SKIP: %s\n' "$*"; exit 0; }
die()  { printf '✘ %s\n' "$*" >&2; exit 1; }

[ "${E2E_INSTALL_SKIP:-0}" = "1" ] && skip "E2E_INSTALL_SKIP=1"
command -v docker >/dev/null 2>&1 || skip "本机没有 docker"

log "构建 linux/amd64 二进制"
if [ -f "$REPO_ROOT/web/.output/public/index.html" ]; then
  ( cd "$REPO_ROOT" && bash ./scripts/web-embed.sh >/dev/null ) || die "内嵌前端产物失败"
  ok "已把站点同步进 internal/webui/assets"
else
  die "缺少 web/.output/public（CI 由 web 作业的 artifact 提供；本地先 cd web && pnpm build）"
fi
(
  cd "$REPO_ROOT"
  CGO_ENABLED=0 GOOS=linux GOARCH=amd64 \
    go build -trimpath -ldflags "-s -w -X main.version=0.0.0-e2e -X main.commit=e2e" \
    -o "$BIN_DIR/gatehub" ./cmd/gateway
)
ok "已构建 $(du -h "$BIN_DIR/gatehub" | cut -f1) 的二进制"

log "在 $IMAGE 里跑安装流程"
rc=0
timeout "$TIMEOUT_SECONDS" docker run --rm \
  -v "$BIN_DIR:/bins:ro" \
  -v "$REPO_ROOT/install.sh:/install.sh:ro" \
  -e DEBIAN_FRONTEND=noninteractive \
  "$IMAGE" bash -c '
set -euo pipefail
ok()   { printf "  [ok] %s\n" "$*"; }
bad()  { printf "  [x] %s\n" "$*"; exit 1; }

# debian:12 官方镜像很干净：install.sh 与下面的断言都要 curl/证书
export DEBIAN_FRONTEND=noninteractive
apt-get update -qq >/dev/null
apt-get install -y -qq --no-install-recommends curl ca-certificates >/dev/null
ok "容器依赖就绪（curl / ca-certificates）"

INSTALL_ARGS=(
  --local-bin /bins/gatehub
  --store memory --no-service
  --install-dir /opt/gatehub --config-dir /etc/gatehub
  --addr 127.0.0.1:18420 --domain localhost
  --admin-user root --admin-password "Test@12345"
)

echo "== 1. --dry-run 不应落盘 =="
bash /install.sh "${INSTALL_ARGS[@]}" --dry-run >/tmp/dry.log 2>&1 || { tail -20 /tmp/dry.log; bad "dry-run 失败"; }
[ ! -d /opt/gatehub ] || bad "dry-run 竟然创建了 /opt/gatehub"
ok "dry-run 通过且未落盘"

echo "== 2. 真实安装 =="
bash /install.sh "${INSTALL_ARGS[@]}" >/tmp/install.log 2>&1 || { tail -40 /tmp/install.log; bad "install.sh 失败"; }
tail -6 /tmp/install.log | sed "s/^/     /"
[ -x /opt/gatehub/bin/gatehub ] || bad "二进制未安装"
/opt/gatehub/bin/gatehub -version | grep -q "web_embedded=true" || bad "产物未内嵌站点"
ok "安装完成：$(/opt/gatehub/bin/gatehub -version)"

echo "== 3. 文件契约 =="
[ "$(stat -c %a /etc/gatehub/config.yaml)" = "600" ] || bad "config.yaml 权限不是 600"
for f in jwt.key pepper.key master.key; do
  [ -f "/etc/gatehub/$f" ] || bad "缺少 /etc/gatehub/$f"
  [ "$(stat -c %a "/etc/gatehub/$f")" = "600" ] || bad "$f 权限不是 600"
  [ "$(stat -c %s "/etc/gatehub/$f")" = "32" ] || bad "$f 不是 32 字节"
done
ok "config 与三个密钥均 0600 / 32 字节"

echo "== 4. 服务可用（容器内手动拉起） =="
/opt/gatehub/bin/gatehub -config /etc/gatehub/config.yaml >/tmp/gw.log 2>&1 &
GW=$!
trap "kill $GW 2>/dev/null || true" EXIT
for i in $(seq 1 30); do
  curl -fsS http://127.0.0.1:18420/healthz >/dev/null 2>&1 && break
  sleep 0.5
done
curl -fsS http://127.0.0.1:18420/healthz >/dev/null || { tail -20 /tmp/gw.log; bad "/healthz 不可用"; }
ok "/healthz 200"
curl -fsS http://127.0.0.1:18420/ | grep -qi "<html" || bad "内嵌首页不可用"
ok "内嵌站点返回 HTML"
kill $GW 2>/dev/null || true
trap - EXIT

echo "== 5. 幂等重装 =="
before=$(sha256sum /etc/gatehub/jwt.key | cut -d" " -f1)
bash /install.sh "${INSTALL_ARGS[@]}" >/tmp/reinstall.log 2>&1 || { tail -30 /tmp/reinstall.log; bad "重装失败"; }
[ "$(sha256sum /etc/gatehub/jwt.key | cut -d" " -f1)" = "$before" ] || bad "重装后密钥变了（旧会话会失效）"
ok "密钥未变，重装幂等"

echo "== 6. gatehub update --check（真实 api.github.com） =="
/opt/gatehub/bin/gatehub update --check >/tmp/check.log 2>&1 || { cat /tmp/check.log; bad "update --check 失败"; }
sed "s/^/     /" /tmp/check.log
grep -qE "可更新到|已是最新" /tmp/check.log || bad "更新提示不可读"
ok "--check 正常（默认 API 地址可用）"

echo "全部通过"
' 2>&1 || rc=$?

[ "$rc" -eq 0 ] || die "容器内安装冒烟失败（rc=$rc）"
ok "e2e 通过"