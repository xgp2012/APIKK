#!/usr/bin/env bash
# ===========================================================================
# GateHub 一键安装脚本（单二进制：网关 + 内嵌站点 + 迁移 + 自更新）
#
#   安装（推荐）：
#     curl -fsSL https://raw.githubusercontent.com/xgp2012/APIKK/main/install.sh | sudo bash
#
#   指定版本 / 数据库 / 域名：
#     curl -fsSL https://raw.githubusercontent.com/xgp2012/APIKK/main/install.sh \
#       | sudo bash -s -- --version v1.0.0 --domain gw.example.com \
#                      --dsn 'gatehub:pass@tcp(127.0.0.1:3306)/gatehub?parseTime=true'
#
#   已装过再跑一次 = 幂等安装（配置与密钥不会被覆盖）；升级用：
#     sudo gatehub update
#
#   设计要点：
#     1. 产物必须过 SHA256 校验，校验失败一个字节都不落盘；
#     2. 先跑 init（建表/种子/管理员）再起服务，失败时不留「半装」状态；
#     3. 全部可重入：目录、用户、服务、配置都先探测再创建。
# ===========================================================================
set -euo pipefail

# ------------------------------- 默认值 ----------------------------------
REPO="${GATEHUB_REPO:-xgp2012/APIKK}"
VERSION="${GATEHUB_VERSION:-}"          # 空 = 用 latest release
INSTALL_DIR="${GATEHUB_INSTALL_DIR:-/opt/gatehub}"
CONFIG_DIR="${GATEHUB_CONFIG_DIR:-/etc/gatehub}"
DATA_DIR="${GATEHUB_DATA_DIR:-/var/lib/gatehub}"
LOG_DIR="${GATEHUB_LOG_DIR:-/var/log/gatehub}"
SERVICE_NAME="${GATEHUB_SERVICE:-gatehub}"
SVC_USER="${GATEHUB_SERVICE_USER:-gatehub}"
DOMAIN="${GATEHUB_DOMAIN:-localhost}"
ADMIN_EMAIL="${GATEHUB_ADMIN_EMAIL:-}"
ADMIN_USER="${GATEHUB_ADMIN_USER:-root}"
ADMIN_PASSWORD="${GATEHUB_ADMIN_PASSWORD:-}"
ADDR="${GATEHUB_ADDR:-127.0.0.1:8420}"
STORE="${GATEHUB_STORE:-mysql}"
DSN="${GATEHUB_DSN:-}"
WITH_SERVICE=1
FORCE_CONFIG=0
DRY_RUN=0
USE_HTTP=0
API_BASE="${GATEHUB_API_BASE:-https://api.github.com}"
DOWNLOAD_BASE="${GATEHUB_DOWNLOAD_BASE:-}"
LOCAL_BIN=""

usage() {
  sed -n '3,18p' "${BASH_SOURCE[0]:-$0}" | sed 's/^# \{0,1\}//'
  cat <<'EOF'

参数（也可用同名 GATEHUB_* 环境变量）：
  --version vX.Y.Z     安装指定版本（默认 latest）
  --dsn DSN            MySQL DSN；store=mysql 时必填
  --store memory|mysql 存储驱动（默认 mysql；memory 仅用于试用）
  --domain HOST        站点域名（决定生成 http/https 链接）
  --addr HOST:PORT     监听地址（默认 127.0.0.1:8420）
  --admin-user NAME    管理员用户名（默认 root）
  --admin-password PWD 管理员密码（留空随机生成并只打印一次）
  --admin-email MAIL   管理员邮箱
  --install-dir DIR    程序目录（默认 /opt/gatehub）
  --config-dir DIR     配置与密钥目录（默认 /etc/gatehub）
  --service NAME       systemd 服务名（默认 gatehub）
  --no-service         只装二进制与配置，不创建/启动 systemd 服务（也不建 /usr/local/bin 软链）
  --http               站点链接强制 http（默认公网 https）
  --force-config       覆盖已存在的 config.yaml（密钥仍保留）
  --api-base URL       GitHub API 根（镜像/离线测试）
  --download-base URL  产物下载根（镜像；默认 GitHub Release 地址）
  --local-bin PATH     直接安装本地已编译的二进制（离线/内网）
  --dry-run            只打印将执行的动作，不落盘
  -h, --help           显示帮助
EOF
}

log()  { printf '\033[1m==>\033[0m %s\n' "$*"; }
warn() { printf '\033[33m警告:\033[0m %s\n' "$*" >&2; }
die()  { printf '\033[31m错误:\033[0m %s\n' "$*" >&2; exit 1; }

while [ $# -gt 0 ]; do
  case "$1" in
    --version)        VERSION="${2:?}"; shift 2 ;;
    --version=*)      VERSION="${1#*=}"; shift ;;
    --dsn)            DSN="${2:?}"; shift 2 ;;
    --dsn=*)          DSN="${1#*=}"; shift ;;
    --store)          STORE="${2:?}"; shift 2 ;;
    --store=*)        STORE="${1#*=}"; shift ;;
    --domain)         DOMAIN="${2:?}"; shift 2 ;;
    --domain=*)       DOMAIN="${1#*=}"; shift ;;
    --addr)           ADDR="${2:?}"; shift 2 ;;
    --addr=*)         ADDR="${1#*=}"; shift ;;
    --admin-user)     ADMIN_USER="${2:?}"; shift 2 ;;
    --admin-password) ADMIN_PASSWORD="${2:?}"; shift 2 ;;
    --admin-email)    ADMIN_EMAIL="${2:?}"; shift 2 ;;
    --install-dir)    INSTALL_DIR="${2:?}"; shift 2 ;;
    --config-dir)     CONFIG_DIR="${2:?}"; shift 2 ;;
    --service)        SERVICE_NAME="${2:?}"; shift 2 ;;
    --no-service)     WITH_SERVICE=0; shift ;;
    --http)           USE_HTTP=1; shift ;;
    --force-config)   FORCE_CONFIG=1; shift ;;
    --api-base)       API_BASE="${2:?}"; shift 2 ;;
    --download-base)  DOWNLOAD_BASE="${2:?}"; shift 2 ;;
    --local-bin)      LOCAL_BIN="${2:?}"; shift 2 ;;
    --dry-run)        DRY_RUN=1; shift ;;
    -h|--help)        usage; exit 0 ;;
    *)                die "未知参数：$1（--help 查看用法）" ;;
  esac
done

# 非 root 的本地安装（--no-service）把数据/日志目录放在安装目录里，避免写 /var。
if [ "$(id -u)" -ne 0 ] && [ "${WITH_SERVICE}" -eq 0 ]; then
  [ -z "${GATEHUB_DATA_DIR:-}" ] && DATA_DIR="${INSTALL_DIR}/data"
  [ -z "${GATEHUB_LOG_DIR:-}" ] && LOG_DIR="${INSTALL_DIR}/log"
fi

BIN="${INSTALL_DIR}/bin/gatehub"
CONFIG="${CONFIG_DIR}/config.yaml"
RESTART_CMD="systemctl restart ${SERVICE_NAME}"

# ------------------------------- 环境检查 --------------------------------
[ "$(uname -s)" = "Linux" ] || die "当前只支持 Linux（macOS 请下载对应产物手工运行）"
case "$(uname -m)" in
  x86_64|amd64)   ARCH=amd64 ;;
  aarch64|arm64)  ARCH=arm64 ;;
  *)              die "不支持的架构：$(uname -m)（只有 amd64 / arm64 产物）" ;;
esac

need_tools() {
  local missing=0 t
  for t in "$@"; do command -v "$t" >/dev/null 2>&1 || { warn "缺少命令：$t"; missing=1; }; done
  [ "${missing}" -eq 0 ] || die "请先安装缺失的工具（Debian/Ubuntu: apt-get install -y curl tar gzip）"
}
if [ -z "${LOCAL_BIN}" ]; then
  need_tools curl tar gzip
fi
if command -v sha256sum >/dev/null 2>&1; then
  SHA256="sha256sum"
elif command -v shasum >/dev/null 2>&1; then
  SHA256="shasum -a 256"
else
  die "缺少 sha256sum/shasum，无法校验下载产物"
fi

if [ "${WITH_SERVICE}" -eq 1 ] && [ "$(id -u)" -ne 0 ]; then
  die "安装 systemd 服务需要 root：请用 sudo 运行，或加 --no-service --install-dir \$HOME/gatehub"
fi
if [ "$(id -u)" -ne 0 ] && [ "${WITH_SERVICE}" -eq 0 ]; then
  case "${INSTALL_DIR}${CONFIG_DIR}" in
    /etc/*|/opt/*|/var/*)
      die "非 root 运行时请显式指定可写目录：
      --no-service --install-dir \$HOME/gatehub --config-dir \$HOME/.config/gatehub" ;;
  esac
fi
if [ "${STORE}" = "mysql" ] && [ -z "${DSN}" ]; then
  die "store=mysql 需要 --dsn（示例：--dsn 'gatehub:pass@tcp(127.0.0.1:3306)/gatehub?parseTime=true'）
      没有 MySQL？可用 --store memory 先试用（数据不落库，重启即清空）。"
fi
if [ "${STORE}" = "memory" ]; then
  warn "store=memory：数据只存在进程内存里，重启即清空，init 创建的管理员不会保留到服务进程。
      正式使用请改用 --store mysql --dsn '...'（本脚本默认就是 mysql）。"
fi
if [ "${STORE}" = "mysql" ]; then
  # 只做提示，不阻断：DSN 可能指向远程库或 unix socket。
  if ! command -v mysql >/dev/null 2>&1; then
    warn "本机没有 mysql 客户端；若 DSN 指向远程库可忽略"
  fi
fi

run() {
  if [ "${DRY_RUN}" -eq 1 ]; then
    printf '  [dry-run] %s\n' "$*"
  else
    "$@"
  fi
}

# ------------------------------- 解析版本 --------------------------------
resolve_version() {
  [ -n "${VERSION}" ] && { VERSION="${VERSION#v}"; return 0; }
  log "查询最新版本（${API_BASE}/repos/${REPO}/releases/latest）"
  local json tag
  if ! json="$(curl -fsSL --max-time 30 \
        -H 'Accept: application/vnd.github+json' \
        -H 'User-Agent: gatehub-install' \
        "${API_BASE}/repos/${REPO}/releases/latest")"; then
    die "查询最新版本失败。可改用 --version vX.Y.Z 指定版本，或 --api-base / --download-base 指向镜像。"
  fi
  tag="$(printf '%s' "${json}" | grep -o '"tag_name"[[:space:]]*:[[:space:]]*"[^"]*"' | head -n1 | sed 's/.*"\([^"]*\)"$/\1/')"
  [ -n "${tag}" ] || die "GitHub 返回里没有 tag_name（镜像格式不对？）"
  VERSION="${tag#v}"
}

# ------------------------------- 下载与校验 ------------------------------
download_release() {
  local asset="${1}" dest="${2}" url
  if [ -n "${DOWNLOAD_BASE}" ]; then
    url="${DOWNLOAD_BASE%/}/${asset}"
  else
    url="https://github.com/${REPO}/releases/download/v${VERSION}/${asset}"
  fi
  log "下载 ${asset}"
  if [ "${DRY_RUN}" -eq 1 ]; then
    printf '  [dry-run] curl -fL %s -o %s\n' "${url}" "${dest}"
    return 0
  fi
  curl -fL --retry 3 --retry-delay 2 --max-time 600 -o "${dest}" "${url}" \
    || die "下载失败：${url}"
}

verify_asset() {
  local asset="${1}" file="${2}" sums="${3}" want got
  want="$(awk -v name="${asset}" '{ n=$2; sub(/^\*\.\//,"*",n); sub(/^\.\//,"",n); sub(/^\*/,"",n); if (n==name) { print tolower($1); exit } }' "${sums}")"
  [ -n "${want}" ] || die "SHA256SUMS 里没有 ${asset}（发布不完整，拒绝安装）"
  got="$(${SHA256} "${file}" | awk '{print tolower($1)}')"
  [ "${want}" = "${got}" ] || die "SHA256 校验失败：期望 ${want}，实际 ${got}（产物被篡改或下载损坏）"
  log "SHA256 校验通过 ${got:0:16}…"
}

# ------------------------------- 安装 -------------------------------------
ensure_service_user() {
  [ "${WITH_SERVICE}" -eq 1 ] || return 0
  if id -u "${SVC_USER}" >/dev/null 2>&1; then
    return 0
  fi
  log "创建系统用户 ${SVC_USER}"
  run useradd --system --home-dir "${DATA_DIR}" --shell /usr/sbin/nologin \
      --comment 'GateHub gateway' "${SVC_USER}"
}

install_binary() {
  local src="${1}"
  run mkdir -p "${INSTALL_DIR}/bin" "${CONFIG_DIR}" "${DATA_DIR}" "${LOG_DIR}"
  if [ -f "${BIN}" ]; then
    log "备份现有二进制 → ${BIN}.previous"
    run cp -f "${BIN}" "${BIN}.previous"
  fi
  log "安装二进制 → ${BIN}"
  if [ "${DRY_RUN}" -eq 1 ]; then
    printf '  [dry-run] install -m 0755 %s %s\n' "${src}" "${BIN}"
  else
    install -m 0755 "${src}" "${BIN}.new"
    mv -f "${BIN}.new" "${BIN}"
  fi
  if [ "${WITH_SERVICE}" -eq 1 ] || [ "$(id -u)" -eq 0 ]; then
    run chown -R "${SVC_USER}:${SVC_USER}" "${INSTALL_DIR}" "${DATA_DIR}" "${LOG_DIR}" 2>/dev/null || true
  fi
}

link_command() {
  # 让 `gatehub update` 这类命令直接可用（systemd 的 ExecStart 仍用真实路径）
  [ "$(id -u)" -eq 0 ] || return 0
  [ "${WITH_SERVICE}" -eq 1 ] || return 0
  log "建立命令软链 /usr/local/bin/gatehub"
  run ln -sfn "${BIN}" /usr/local/bin/gatehub
}

init_config() {
  local args=(init --dir "${CONFIG_DIR}" --domain "${DOMAIN}" --addr "${ADDR}"
              --store "${STORE}" --admin-user "${ADMIN_USER}")
  [ -n "${DSN}" ] && args+=(--dsn "${DSN}")
  [ -n "${ADMIN_EMAIL}" ] && args+=(--admin-email "${ADMIN_EMAIL}")
  [ -n "${ADMIN_PASSWORD}" ] && args+=(--admin-password "${ADMIN_PASSWORD}")
  [ "${FORCE_CONFIG}" -eq 1 ] && args+=(--force)
  [ "${USE_HTTP}" -eq 1 ] && args+=(--http)
  if [ "${WITH_SERVICE}" -eq 1 ]; then
    args+=(--owner "${SVC_USER}")
  fi

  log "初始化配置与数据库（建表 / 种子 / 管理员）"
  if [ "${DRY_RUN}" -eq 1 ]; then
    printf '  [dry-run] %s %s\n' "${BIN}" "${args[*]}"
    return 0
  fi
  if ! "${BIN}" "${args[@]}"; then
    die "初始化失败。常见原因：DSN 错误、MySQL 未启动、端口/目录权限。
     修复后可重跑本脚本（已生成的配置与密钥不会被覆盖）。"
  fi
  # 配置里含 DSN，收紧权限；密钥由 init 写成 0600。
  chmod 600 "${CONFIG}" 2>/dev/null || true
}

write_service() {
  [ "${WITH_SERVICE}" -eq 1 ] || return 0
  local unit="/etc/systemd/system/${SERVICE_NAME}.service"
  log "写入 systemd 服务 ${unit}"
  if [ "${DRY_RUN}" -eq 1 ]; then
    printf '  [dry-run] 写入 %s 并 systemctl enable --now %s\n' "${unit}" "${SERVICE_NAME}"
    return 0
  fi
  cat > "${unit}" <<EOF
[Unit]
Description=GateHub AI API Gateway (single binary)
Documentation=https://github.com/${REPO}
After=network-online.target mysql.service mariadb.service
Wants=network-online.target

[Service]
Type=simple
User=${SVC_USER}
Group=${SVC_USER}
ExecStart=${BIN} -config ${CONFIG}
Restart=always
RestartSec=3
LimitNOFILE=65536
# 沙箱：只读系统，唯一可写目录是数据目录
NoNewPrivileges=true
ProtectSystem=strict
ProtectHome=true
PrivateTmp=true
ReadWritePaths=${DATA_DIR} ${LOG_DIR}
TimeoutStopSec=30

[Install]
WantedBy=multi-user.target
EOF
  systemctl daemon-reload
  systemctl enable "${SERVICE_NAME}" >/dev/null
  systemctl restart "${SERVICE_NAME}"
}

health_check() {
  [ "${WITH_SERVICE}" -eq 1 ] || return 0
  [ "${DRY_RUN}" -eq 1 ] && return 0
  local host port
  host="${ADDR%:*}"
  port="${ADDR##*:}"
  case "${host}" in ""|0.0.0.0|::|"[::]") host="127.0.0.1" ;; esac
  host="${host#[}"; host="${host%]}"
  local url="http://${host}:${port}/healthz" i
  log "等待服务就绪 ${url}"
  for i in $(seq 1 30); do
    if curl -fsS --max-time 2 "${url}" >/dev/null 2>&1; then
      log "服务已就绪"
      return 0
    fi
    sleep 1
  done
  warn "健康检查未通过，最近日志："
  journalctl -u "${SERVICE_NAME}" -n 30 --no-pager >&2 || true
  die "服务没有起来（配置见 ${CONFIG}，可 systemctl status ${SERVICE_NAME} 查看）"
}

# ------------------------------- 主流程 -----------------------------------
log "GateHub 安装器（${REPO}，linux/${ARCH}）"

TMP="$(mktemp -d)"
cleanup() { rm -rf "${TMP}"; }
trap cleanup EXIT

if [ -n "${LOCAL_BIN}" ]; then
  [ -f "${LOCAL_BIN}" ] || die "本地二进制不存在：${LOCAL_BIN}"
  log "使用本地二进制 ${LOCAL_BIN}"
  cp -f "${LOCAL_BIN}" "${TMP}/gatehub"
else
  resolve_version
  ASSET="gatehub_${VERSION}_linux_${ARCH}.tar.gz"
  download_release "${ASSET}" "${TMP}/${ASSET}"
  download_release "SHA256SUMS" "${TMP}/SHA256SUMS"
  verify_asset "${ASSET}" "${TMP}/${ASSET}" "${TMP}/SHA256SUMS"
  tar -xzf "${TMP}/${ASSET}" -C "${TMP}"
  # 产物里是 gatehub_<ver>_<os>_<arch>/gatehub
  found="$(find "${TMP}" -maxdepth 3 -type f -name gatehub ! -path "${TMP}/gatehub" | head -n1)"
  [ -n "${found}" ] || die "压缩包里没有 gatehub 二进制"
  mv -f "${found}" "${TMP}/gatehub"
fi

# 产物自检：必须是内嵌站点的构建（否则装完只有 API，没有页面）
if [ "${DRY_RUN}" -eq 0 ]; then
  chmod +x "${TMP}/gatehub"
  version_out="$("${TMP}/gatehub" -version 2>&1)" || die "下载的二进制无法执行：${version_out}"
  printf '  产物自检：%s\n' "${version_out}"
  printf '%s' "${version_out}" | grep -q 'web_embedded=true' \
    || die "该产物没有内嵌站点（web_embedded=false），不是发布用的构建"
fi

ensure_service_user
install_binary "${TMP}/gatehub"
link_command
init_config

if [ "${WITH_SERVICE}" -eq 1 ]; then
  write_service
  health_check
else
  log "已跳过 systemd（--no-service）"
fi

CONFIG_OWNER_NOTE=""
if [ "${WITH_SERVICE}" -eq 1 ] || [ "$(id -u)" -eq 0 ]; then
  chown "${SVC_USER}:${SVC_USER}" "${CONFIG}" 2>/dev/null || true
  [ -f "${CONFIG_DIR}/jwt.key" ] && chown "${SVC_USER}:${SVC_USER}" "${CONFIG_DIR}"/*.key 2>/dev/null || true
fi

scheme="https"
case "${DOMAIN}" in localhost|127.*|192.168.*|10.*) scheme="http" ;; esac
[ "${USE_HTTP}" -eq 1 ] && scheme="http"

VER_LINE="$("${BIN}" -version 2>/dev/null || echo "gatehub ${VERSION:-?}")"
if [ -n "${ADMIN_PASSWORD}" ]; then
  ADMIN_NOTE="${ADMIN_USER} / ${ADMIN_PASSWORD}（安装时指定的）"
else
  ADMIN_NOTE="${ADMIN_USER}（密码见上方「初始密码」，只显示这一次）"
fi
if [ "${WITH_SERVICE}" -eq 1 ]; then
  SERVICE_NOTE="systemctl status ${SERVICE_NAME}"
else
  SERVICE_NOTE="未安装（手动运行：${BIN} -config ${CONFIG}）"
fi

cat <<EOF

===========================================================================
GateHub 安装完成
  版本       ${VER_LINE}
  二进制     ${BIN}（上一版本保留为 ${BIN}.previous）
  配置       ${CONFIG}（0600，密钥在 ${CONFIG_DIR}/*.key）
  服务       ${SERVICE_NOTE}
  访问       ${scheme}://${DOMAIN}   （本机直连：http://${ADDR}）
  管理员     ${ADMIN_NOTE}
  升级       sudo gatehub update --check   # 看有没有新版
             sudo gatehub update           # 校验 SHA256 → 迁移 → 重启，失败自动回滚
  卸载       systemctl disable --now ${SERVICE_NAME}
             rm -rf ${INSTALL_DIR} ${CONFIG_DIR} /etc/systemd/system/${SERVICE_NAME}.service
             rm -f /usr/local/bin/gatehub
===========================================================================
EOF