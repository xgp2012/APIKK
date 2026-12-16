#!/usr/bin/env bash
# ---------------------------------------------------------------------------
# GateHub 安装脚本冒烟测试（CI 用）：在 debian:12 容器里跑 deploy/install.sh
#
#   流程：构建 linux 二进制 → 起一个 mysql:8 → 容器内
#         ① install.sh --dry-run 必须成功（命令预演不落盘）
#         ② 真实安装（--lite --no-deps --mysql-remote，跳过 systemd）
#         ③ 断言目录/密钥/unit/迁移版本
#         ④ 再跑一次真实安装，验证幂等（密钥文件哈希不变）
#         ⑤ uninstall.sh --keep-data，验证只删二进制、保留配置
#
#   用法：bash scripts/e2e-install.sh
#   环境：
#     E2E_INSTALL_SKIP=1        直接跳过（本机无 docker 时的兜底）
#     E2E_INSTALL_TIMEOUT=900   单容器超时秒数
#     E2E_INSTALL_IMAGE         Debian 镜像（默认 debian:12）
#
#   注意：本脚本允许「跳过」。它验证的是安装流程与文件契约，不验证真实 TLS/ACME。
# ---------------------------------------------------------------------------
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
readonly REPO_ROOT

DEBIAN_IMAGE="${E2E_INSTALL_IMAGE:-debian:12}"
MYSQL_IMAGE="${E2E_MYSQL_IMAGE:-mysql:8}"
TIMEOUT_SECONDS="${E2E_INSTALL_TIMEOUT:-900}"
RUN_ID="$$-$(date +%s)"
CONTAINER="gatehub-e2e-${RUN_ID}"
MYSQL_CONTAINER="gatehub-e2e-mysql-${RUN_ID}"
MYSQL_ROOT_PASS="e2e_root_pw"
MYSQL_DB_PASS="e2e_gatehub_pw"
MYSQL_HOST_PORT="${E2E_MYSQL_HOST_PORT:-13306}"

log()  { printf '==> %s\n' "$*"; }
ok()   { printf '✔ %s\n' "$*"; }
warn() { printf '⚠ %s\n' "$*" >&2; }
die()  { printf '✘ %s\n' "$*" >&2; exit 1; }
skip() { printf '⏭ SKIP: %s\n' "$*"; exit 0; }

cleanup() {
  local rc=$?
  docker rm -f "${CONTAINER}" >/dev/null 2>&1 || true
  docker rm -f "${MYSQL_CONTAINER}" >/dev/null 2>&1 || true
  if [ -n "${TMP_DIR:-}" ] && [ -d "${TMP_DIR}" ]; then rm -rf "${TMP_DIR}"; fi
  if [ "${rc}" -ne 0 ]; then
    printf '✘ e2e 失败（退出码 %s）\n' "${rc}" >&2
  fi
  exit "${rc}"
}

# ---------------------------------------------------------------------------
# 前置检查：缺依赖就明确跳过（不伪装成功）
# ---------------------------------------------------------------------------
if [ "${E2E_INSTALL_SKIP:-0}" = "1" ]; then
  skip "E2E_INSTALL_SKIP=1"
fi
command -v docker >/dev/null 2>&1 || skip "未安装 docker（CI 里用 docker-in-docker 或跳过）"
docker info >/dev/null 2>&1 || skip "docker daemon 不可用（无权限或未启动）"
command -v go >/dev/null 2>&1 || skip "未安装 go：无法构建被测二进制"

TMP_DIR="$(mktemp -d "${TMPDIR:-/tmp}/gatehub-e2e.XXXXXX")"
trap cleanup EXIT
mkdir -p "${TMP_DIR}/bin"

# ---------------------------------------------------------------------------
# 1) 构建 linux/amd64 静态二进制（install.sh 的 GATEHUB_BIN_SRC 会用它们）
# ---------------------------------------------------------------------------
log "构建 linux/amd64 二进制到 ${TMP_DIR}/bin"
# 前端产物存在时先同步进 internal/webui/assets，使被测二进制携带内嵌站点
# （install.sh 探测到 web_embedded=true 时不会再去拉 web 包）。
if [ -f "${REPO_ROOT}/web/.output/public/index.html" ]; then
  log "同步前端产物 → internal/webui/assets（内嵌站点）"
  ( cd "${REPO_ROOT}" && ./scripts/web-embed.sh )
else
  warn "web/.output/public 不存在：被测二进制不含内嵌站点（pnpm build 后重跑可覆盖该路径）"
fi
(
  cd "${REPO_ROOT}"
  CGO_ENABLED=0 GOOS=linux GOARCH=amd64 \
    go build -trimpath -ldflags "-s -w" -o "${TMP_DIR}/bin/gatehub" ./cmd/gateway
  CGO_ENABLED=0 GOOS=linux GOARCH=amd64 \
    go build -trimpath -ldflags "-s -w" -o "${TMP_DIR}/bin/gatehub-worker" ./cmd/worker
  CGO_ENABLED=0 GOOS=linux GOARCH=amd64 \
    go build -trimpath -ldflags "-s -w" -o "${TMP_DIR}/bin/gatehubctl" ./cmd/cli
)
ok "二进制构建完成"

# ---------------------------------------------------------------------------
# 2) 起 MySQL（install.sh 用 --mysql-remote 指向它，避免容器内装数据库）
# ---------------------------------------------------------------------------
log "启动 ${MYSQL_IMAGE}（宿主端口 ${MYSQL_HOST_PORT}）"
docker run -d --name "${MYSQL_CONTAINER}" \
  -e MYSQL_ROOT_PASSWORD="${MYSQL_ROOT_PASS}" \
  -e MYSQL_DATABASE=gatehub \
  -e MYSQL_USER=gatehub \
  -e MYSQL_PASSWORD="${MYSQL_DB_PASS}" \
  -p "127.0.0.1:${MYSQL_HOST_PORT}:3306" \
  "${MYSQL_IMAGE}" \
  --character-set-server=utf8mb4 --collation-server=utf8mb4_general_ci --default-time-zone=+00:00 \
  >/dev/null

log "等待 MySQL 就绪（≤60s）"
for i in $(seq 1 60); do
  if docker exec "${MYSQL_CONTAINER}" mysqladmin ping -h 127.0.0.1 -u root -p"${MYSQL_ROOT_PASS}" --silent >/dev/null 2>&1; then
    ok "MySQL 就绪（${i}s）"
    break
  fi
  [ "${i}" -eq 60 ] && die "MySQL 60s 内未就绪"
  sleep 1
done

# ---------------------------------------------------------------------------
# 3) 容器内脚本
# ---------------------------------------------------------------------------
cat > "${TMP_DIR}/inside.sh" <<'INSIDE'
set -euo pipefail

DSN="gatehub:__DB_PASS__@tcp(host.docker.internal:__DB_PORT__)/gatehub?parseTime=true&loc=UTC&interpolateParams=true"
COMMON_ARGS=(--domain example.com --admin-email admin@example.com --lite --no-deps --mysql-remote "${DSN}")

say() { printf '\n=== %s ===\n' "$*"; }

say "安装依赖（curl/tar/openssl/passwd）"
export DEBIAN_FRONTEND=noninteractive
apt-get update -qq
apt-get install -y -qq --no-install-recommends bash curl tar openssl ca-certificates passwd >/dev/null

say "① --dry-run（不得落盘）"
bash /repo/deploy/install.sh "${COMMON_ARGS[@]}" --dry-run --admin-pass 'E2e@Passw0rd!'
test ! -d /opt/gatehub || { echo "dry-run 不应创建 /opt/gatehub"; exit 1; }
echo "dry-run OK"

say "② 真实安装（GATEHUB_INSTALL_SKIP_SYSTEMD=1）"
export GATEHUB_INSTALL_SKIP_SYSTEMD=1
export GATEHUB_BIN_SRC=/bins
bash /repo/deploy/install.sh "${COMMON_ARGS[@]}" --admin-pass 'E2e@Passw0rd!'

say "③ 断言安装产物"
test -x /opt/gatehub/bin/gatehub
test -x /opt/gatehub/bin/gatehubctl
test -f /etc/gatehub/config.yaml
test -s /etc/gatehub/master.key
test -s /etc/gatehub/pepper.key
test -s /etc/gatehub/origin.token
test -f /etc/systemd/system/gatehub-gateway.service
test ! -f /etc/systemd/system/gatehub-worker.service   # lite 单 unit
grep -q 'GATEHUB-MANAGED\|GateHub 安装完成' /etc/gatehub/INSTALL.txt
grep -q 'worker_embedded: true' /etc/gatehub/config.yaml
grep -q 'mode: lite' /etc/gatehub/config.yaml
/opt/gatehub/bin/gatehubctl -config /etc/gatehub/config.yaml migrate status
echo "断言通过"

say "④ 幂等：再跑一次并比对密钥哈希"
SUM1="$(sha256sum /etc/gatehub/master.key /etc/gatehub/pepper.key | sha256sum)"
bash /repo/deploy/install.sh "${COMMON_ARGS[@]}" --admin-pass 'E2e@Passw0rd!' >/dev/null
SUM2="$(sha256sum /etc/gatehub/master.key /etc/gatehub/pepper.key | sha256sum)"
test "${SUM1}" = "${SUM2}" || { echo "重跑后密钥被覆盖（违反幂等）"; exit 1; }
echo "幂等 OK"

say "⑤ 卸载 --keep-data：只删二进制，保留配置"
bash /repo/deploy/uninstall.sh --keep-data --yes
test ! -d /opt/gatehub
test -f /etc/gatehub/config.yaml
test -s /etc/gatehub/master.key
echo "卸载 OK"

echo
echo "E2E-INSTALL: PASS"
INSIDE

# 注入数据库口令与端口（用 sed 而不是 envsubst，避免依赖）
sed -i -e "s|__DB_PASS__|${MYSQL_DB_PASS}|" -e "s|__DB_PORT__|${MYSQL_HOST_PORT}|" "${TMP_DIR}/inside.sh"
chmod 0644 "${TMP_DIR}/inside.sh"

# ---------------------------------------------------------------------------
# 4) 跑容器
# ---------------------------------------------------------------------------
log "在 ${DEBIAN_IMAGE} 中执行（超时 ${TIMEOUT_SECONDS}s）"
set +e
timeout "${TIMEOUT_SECONDS}" docker run --rm --name "${CONTAINER}" \
  --add-host=host.docker.internal:host-gateway \
  -v "${REPO_ROOT}:/repo:ro" \
  -v "${TMP_DIR}/bin:/bins:ro" \
  -v "${TMP_DIR}/inside.sh:/e2e/inside.sh:ro" \
  "${DEBIAN_IMAGE}" \
  bash -euo pipefail /e2e/inside.sh
RC=$?
set -e

if [ "${RC}" -eq 124 ]; then
  die "e2e 超时（${TIMEOUT_SECONDS}s）：检查容器内 apt 网络或 MySQL 连通性"
fi
if [ "${RC}" -ne 0 ]; then
  die "e2e 失败（退出码 ${RC}）：镜像 ${DEBIAN_IMAGE}，日志见上"
fi

ok "E2E-INSTALL 全绿（dry-run → 真实安装 → 幂等 → 卸载 --keep-data）"