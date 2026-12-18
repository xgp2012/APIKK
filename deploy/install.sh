#!/usr/bin/env bash
# ---------------------------------------------------------------------------
# GateHub 一键安装 / 升级 / 回滚 / 卸载脚本
#
#   设计依据：plan.md 16.2（13 步幂等安装序列）、16.3（systemd）、16.4（升级回滚备份）、
#             16.8（DX：lite 单进程 / 依赖自举 / doctor）、14.5（网络加固）、21（决策基线）
#
#   设计原则：
#     1. 幂等：每一步「先检测再执行」，可反复重跑；已存在的密钥/配置不会被覆盖。
#     2. 失败即中止：二进制 SHA256 校验失败时不留半装状态（全部校验通过后才 mv 落地）。
#     3. 全部动作可用 --dry-run 预演，只打印命令不落盘。
#     4. 不打印密钥明文（除缺省生成的管理员口令，仅打印一次并写入 INSTALL.txt）。
#
#   用法：sudo bash deploy/install.sh --domain example.com --admin-email admin@example.com --lite --with-deps
# ---------------------------------------------------------------------------
set -euo pipefail

# =========================== 常量与全局状态 ===========================
SCRIPT_PATH="${BASH_SOURCE[0]:-$0}"
SCRIPT_DIR="$(cd "$(dirname "${SCRIPT_PATH}")" && pwd)"
readonly SCRIPT_DIR

GATEHUB_USER="${GATEHUB_USER:-gatehub}"
readonly OPT_DIR="/opt/gatehub"
readonly BIN_DIR="${OPT_DIR}/bin"
readonly WEB_DIR="${OPT_DIR}/web"
readonly ETC_DIR="/etc/gatehub"
readonly DATA_DIR="/var/lib/gatehub"
readonly LOG_DIR="/var/log/gatehub"
readonly BACKUP_DIR="/var/backups/gatehub"
readonly UNIT_DIR="/etc/systemd/system"
readonly CADDYFILE="/etc/caddy/Caddyfile"
readonly INSTALL_NOTE="${ETC_DIR}/INSTALL.txt"
readonly INSTALL_STATE="${ETC_DIR}/.install-state"

readonly GATEWAY_ADDR="127.0.0.1:8420"
readonly WEB_ADDR="127.0.0.1:8421"

VERSION="${GATEHUB_VERSION:-1.0.0}"
# 发布地址：GitHub Release 主通道 + 国内镜像（--mirror cn）
# 注意：单机（lite）部署请优先用仓库根目录的 install.sh（单二进制 + gatehub update）；
#       本脚本面向 full/cluster（Caddy + 独立 worker + Nuxt SSR）。
RELEASE_BASE_GLOBAL="https://github.com/xgp2012/APIKK/releases/download"
RELEASE_BASE_CN="https://dl.example.com/gatehub/releases"
RELEASE_BASE="${RELEASE_BASE_GLOBAL}"

# 命令行参数（默认值即「最少输入即可启动」）
DOMAIN="example.com"
DOMAIN_GIVEN=0
ADMIN_EMAIL=""
MODE="lite"                 # lite | full
DEPS="ask"                  # yes | no | ask
MIRROR="global"             # cn | global
MYSQL_REMOTE=""
NO_TLS=0
PORT=""
ADMIN_PASS=""
WITH_MONITORING=0
ACTION="install"            # install | upgrade | rollback | uninstall
KEEP_DATA=0
DRY_RUN=0
OFFLINE_DIR=""
SKIP_SYSTEMD="${GATEHUB_INSTALL_SKIP_SYSTEMD:-0}"

# 运行期推导值
OS_ID=""
OS_LIKE=""
OS_VERSION=""
ARCH=""
PKG_MANAGER=""
DISTRO_FAMILY=""
DB_PASS=""
DB_NAME="gatehub"
DB_USER="gatehub"
DB_DSN=""
DB_SOCKET=""
STEP_TOTAL=13
STEP_CURRENT=0
HEALTH_BASE=""
HEALTH_TIMEOUT=30
INSTALL_STARTED_TS=""
STAGING_DIR=""
TMP_DIR=""
BINARY_INSTALLED=0
WEB_EMBEDDED=0             # 1 = 安装的二进制已内嵌前端产物（无需外部 web 目录）
MIGRATION_BEFORE=0
MIGRATION_AFTER=0
MIGRATION_APPLIED=0
ORIGIN_TOKEN_RAND=""
ADMIN_PASS_SHOWN="（未变更）"
LITE_LISTEN=":443"

# =========================== 输出与执行封装 ===========================
if [ -t 1 ]; then
  C_RESET=$'\033[0m'; C_DIM=$'\033[2m'; C_RED=$'\033[31m'
  C_GREEN=$'\033[32m'; C_YELLOW=$'\033[33m'; C_CYAN=$'\033[36m'
else
  C_RESET=''; C_DIM=''; C_RED=''; C_GREEN=''; C_YELLOW=''; C_CYAN=''
fi

log()  { printf '%s\n' "$*"; }
ok()   { printf '%s✔%s %s\n' "${C_GREEN}" "${C_RESET}" "$*"; }
warn() { printf '%s⚠%s %s\n' "${C_YELLOW}" "${C_RESET}" "$*" >&2; }
die()  { printf '%s✘ %s%s\n' "${C_RED}" "$*" "${C_RESET}" >&2; exit 1; }

# 打印步骤头：[n/13]
step() {
  STEP_CURRENT=$((STEP_CURRENT + 1))
  printf '\n%s[%s/%s]%s %s\n' "${C_CYAN}" "${STEP_CURRENT}" "${STEP_TOTAL}" "${C_RESET}" "$*"
}

# 执行命令（--dry-run 时只打印）
run() {
  if [ "${DRY_RUN}" = "1" ]; then
    printf '   %s[dry-run] %s%s\n' "${C_DIM}" "$*" "${C_RESET}"
    return 0
  fi
  "$@"
}

# 执行 shell 片段（--dry-run 时只打印）
sh_run() {
  if [ "${DRY_RUN}" = "1" ]; then
    printf '   %s[dry-run] %s%s\n' "${C_DIM}" "$*" "${C_RESET}"
    return 0
  fi
  bash -c "$*"
}

# 写文件：$1 = 目标路径，内容从 stdin 读取
write_file() {
  local target="$1" content
  content="$(cat)"
  if [ "${DRY_RUN}" = "1" ]; then
    printf '   %s[dry-run] 写入 %s（%s 行）%s\n' \
      "${C_DIM}" "${target}" "$(printf '%s' "${content}" | wc -l | tr -d ' ')" "${C_RESET}"
    return 0
  fi
  mkdir -p "$(dirname "${target}")"
  printf '%s\n' "${content}" > "${target}"
}

# =========================== 帮助 ===========================
usage() {
  cat <<'USAGE'
GateHub 一键安装 / 运维脚本

用法：
  sudo bash deploy/install.sh [选项]

基础（缺省时进程以向导模式启动，浏览器访问 http://<ip>:8420/install 完成初始化）：
  --domain <域名>            主域名（占位示例：example.com）
  --admin-email <邮箱>       管理员邮箱

形态与依赖：
  --lite                     lite 单进程（默认）：内嵌预渲染站点 + 控制台 SPA + 内置 ACME + 内嵌 worker
  --full                     完整形态：gateway + worker + Nuxt SSR（node-server）+ Caddy
  --with-deps                自动安装 MySQL/MariaDB、Redis、（full 时）Caddy
  --no-deps                  只探测不安装；先跑 gatehubctl doctor 预检并给出修复命令
  --mirror cn|global         下载与系统包镜像（默认 global）
  --mysql-remote <dsn>       使用外部 MySQL，跳过本机建库
  --no-tls                   不启用 HTTPS（Caddy 走 :80；lite 直接监听本地端口）
  --port <端口>              lite 监听端口覆盖（默认 TLS 时 443，否则 8420）
  --admin-pass <口令>        指定 root 管理员口令；缺省随机生成并只打印一次
  --with-monitoring          额外写入 Prometheus 抓取配置骨架（可选）

生命周期动作：
  --upgrade                  原地升级：下载到 .new → SHA256 校验 → migrate up → 原子 rename
                             → restart → 30s 健康检查失败自动回滚（含 migrate down 1）
  --rollback                 回滚到上一版本二进制（gatehub.prev）并做健康检查
  --uninstall                卸载（停止并 disable unit）
  --keep-data                与 --uninstall 搭配：保留 /var/lib/gatehub 与 /etc/gatehub
  --offline <目录>           从离线包目录安装（内含二进制 + SHA256SUMS，可选 web/ 或 gatehub-web-<ver>.tar.gz）
  --web-src <目录>           覆盖站点来源：用本机前端构建产物（含 public/ 与 server/，如 web/.output）
                             发行制品默认已把站点内嵌进 gatehub（单二进制、单端口，不需要该参数）；
                             仅在需要「不重建二进制就换站点」时才用它，并会把 static_dir 指回外部目录
  --dry-run                  只打印将要执行的命令，不落盘
  -h, --help                 显示本帮助

环境变量：
  GATEHUB_VERSION                       指定版本（默认 1.0.0）
  GATEHUB_INSTALL_SKIP_SYSTEMD=1        跳过 systemd 安装/启动（容器内 e2e 用）
  GATEHUB_BIN_SRC=<目录>                 直接使用该目录下已编译的二进制
  GATEHUB_WEB_SRC=<目录>                 同 --web-src（前端构建产物）
  GATEHUB_SPLIT_DOMAINS=1               启用五域分离（www/api/console/admin 各自子域）

示例：
  # 1) lite 单进程（最低 2C2G，5 分钟可用）
  sudo bash deploy/install.sh --domain example.com --admin-email admin@example.com --lite --with-deps

  # 2) 完整形态（Caddy + Nuxt SSR，需要 ISR 实时价格）
  sudo bash deploy/install.sh --domain example.com --admin-email admin@example.com --full --with-deps

  # 3) 内网离线包
  tar -xzf gatehub-1.0.0-linux-amd64.tar.gz && sudo bash install.sh --offline . --lite --no-deps

  # 4) 升级 / 回滚 / 卸载
  sudo bash deploy/install.sh --upgrade
  sudo bash deploy/install.sh --rollback
  sudo bash deploy/install.sh --uninstall --keep-data
USAGE
}

# =========================== 参数解析 ===========================
need_value() { # $1 = 选项名，$2 = 当前参数个数，$3 = 候选值
  [ "$2" -ge 2 ] || die "$1 需要一个参数值"
  [ -n "${3:-}" ] || die "$1 需要一个参数值"
}

parse_args() {
  while [ $# -gt 0 ]; do
    case "$1" in
      --domain)          need_value "$1" $# "${2:-}"; DOMAIN="$2"; DOMAIN_GIVEN=1; shift 2 ;;
      --domain=*)        DOMAIN="${1#*=}"; DOMAIN_GIVEN=1; shift ;;
      --admin-email)     need_value "$1" $# "${2:-}"; ADMIN_EMAIL="$2"; shift 2 ;;
      --admin-email=*)   ADMIN_EMAIL="${1#*=}"; shift ;;
      --lite)            MODE="lite"; shift ;;
      --full)            MODE="full"; shift ;;
      --with-deps)       DEPS="yes"; shift ;;
      --no-deps)         DEPS="no"; shift ;;
      --mirror)          need_value "$1" $# "${2:-}"; MIRROR="$2"; shift 2 ;;
      --mirror=*)        MIRROR="${1#*=}"; shift ;;
      --mysql-remote)    need_value "$1" $# "${2:-}"; MYSQL_REMOTE="$2"; shift 2 ;;
      --mysql-remote=*)  MYSQL_REMOTE="${1#*=}"; shift ;;
      --no-tls)          NO_TLS=1; shift ;;
      --tls)             NO_TLS=0; shift ;;
      --port)            need_value "$1" $# "${2:-}"; PORT="$2"; shift 2 ;;
      --port=*)          PORT="${1#*=}"; shift ;;
      --admin-pass)      need_value "$1" $# "${2:-}"; ADMIN_PASS="$2"; shift 2 ;;
      --admin-pass=*)    ADMIN_PASS="${1#*=}"; shift ;;
      --with-monitoring) WITH_MONITORING=1; shift ;;
      --upgrade)         ACTION="upgrade"; shift ;;
      --rollback)        ACTION="rollback"; shift ;;
      --uninstall)       ACTION="uninstall"; shift ;;
      --keep-data)       KEEP_DATA=1; shift ;;
      --offline)         need_value "$1" $# "${2:-}"; OFFLINE_DIR="$2"; shift 2 ;;
      --offline=*)       OFFLINE_DIR="${1#*=}"; shift ;;
      --web-src)         need_value "$1" $# "${2:-}"; GATEHUB_WEB_SRC="$2"; shift 2 ;;
      --web-src=*)       GATEHUB_WEB_SRC="${1#*=}"; shift ;;
      --dry-run)         DRY_RUN=1; shift ;;
      -h|--help)         usage; exit 0 ;;
      *)                 die "未知参数：$1（用 --help 查看可用参数）" ;;
    esac
  done

  case "${MIRROR}" in
    cn)     RELEASE_BASE="${RELEASE_BASE_CN}" ;;
    global) RELEASE_BASE="${RELEASE_BASE_GLOBAL}" ;;
    *)      die "--mirror 只接受 cn 或 global" ;;
  esac
  case "${MODE}" in
    lite|full) ;;
    *) die "--lite / --full 之一（当前 ${MODE}）" ;;
  esac
}

# =========================== 通用工具 ===========================
have() { command -v "$1" >/dev/null 2>&1; }

sha256_of() {
  if have sha256sum; then sha256sum "$1" | awk '{print $1}'
  elif have shasum; then shasum -a 256 "$1" | awk '{print $1}'
  elif have openssl; then openssl dgst -sha256 "$1" | awk '{print $NF}'
  else die "无法计算 SHA256（缺 sha256sum / shasum / openssl）"
  fi
}

gen_secret_hex() { # 32 字节随机 → 64 位十六进制
  if have openssl; then
    openssl rand -hex 32
  else
    head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n'
  fi
}

gen_secret_b64() { # 32 字节随机 → base64url（无填充）
  if have openssl; then
    openssl rand -base64 32 | tr '+/' '-_' | tr -d '=\n'
  else
    head -c 32 /dev/urandom | base64 | tr '+/' '-_' | tr -d '=\n'
  fi
}

gen_password() { # 32 位可打印随机口令（去掉易混淆字符与符号）
  local raw out
  raw="$(gen_secret_b64)"
  out="$(printf '%s' "${raw}" | tr -dc 'A-Za-z0-9' | cut -c1-32)"
  if [ "${#out}" -lt 32 ]; then
    out="$(printf '%s%s' "${out}" "$(printf '%s' "$(gen_secret_b64)" | tr -dc 'A-Za-z0-9')" | cut -c1-32)"
  fi
  printf '%s' "${out}"
}

require_root() {
  if [ "$(id -u)" -ne 0 ]; then
    if [ "${DRY_RUN}" = "1" ]; then
      warn "非 root 运行 --dry-run：仅做命令预演"
    else
      die "需要 root 权限：sudo bash deploy/install.sh ..."
    fi
  fi
}

# 校验单个文件与 SHA256SUMS 一致；不一致直接退出（不留半装）
verify_sha256() {
  local file="$1" sums="$2" base want got
  base="$(basename "${file}")"
  [ -f "${sums}" ] || die "缺少 SHA256SUMS：${sums}"
  # 支持「裸文件名」与「归档内路径」两种写法
  want="$(awk -v b="${base}" '{ n=split($2,p,"/"); if (p[n]==b) { print tolower($1); exit } }' "${sums}")"
  [ -n "${want}" ] || die "SHA256SUMS 中找不到 ${base} 的校验值（拒绝安装未校验制品）"
  got="$(sha256_of "${file}")"
  if [ "${want}" != "${got}" ]; then
    die "校验失败：${base} 期望 ${want} 实际 ${got}（已中止，未修改任何已安装文件）"
  fi
  ok "SHA256 校验通过：${base}"
}

has_systemd() { [ -d /run/systemd/system ] && have systemctl; }

detect_os() {
  if [ -r /etc/os-release ]; then
    # shellcheck disable=SC1091
    . /etc/os-release
    OS_ID="${ID:-unknown}"
    OS_LIKE="${ID_LIKE:-}"
    OS_VERSION="${VERSION_ID:-}"
  fi
  case "${OS_ID} ${OS_LIKE}" in
    *debian*|*ubuntu*|*linuxmint*|*pop*) DISTRO_FAMILY="deb" ;;
    *rhel*|*centos*|*fedora*|*rocky*|*almalinux*|*ol*) DISTRO_FAMILY="rpm" ;;
    *alpine*) DISTRO_FAMILY="apk" ;;
    *arch*)   DISTRO_FAMILY="pac" ;;
    *)        DISTRO_FAMILY="unknown" ;;
  esac
  case "$(uname -m)" in
    x86_64|amd64)  ARCH="amd64" ;;
    aarch64|arm64) ARCH="arm64" ;;
    *) die "不支持的 CPU 架构：$(uname -m)（仅 amd64 / arm64）" ;;
  esac
}

detect_pkg_manager() {
  local pm
  PKG_MANAGER=""
  for pm in apt-get dnf yum apk pacman; do
    if have "${pm}"; then PKG_MANAGER="${pm}"; return 0; fi
  done
  return 0
}

# 读取上次安装状态（--upgrade / --rollback 时恢复形态与端口）
load_state() {
  [ -f "${INSTALL_STATE}" ] || return 0
  local k v
  while IFS='=' read -r k v; do
    case "${k}" in
      mode)      if [ -n "${v}" ]; then MODE="${v}"; fi ;;
      no_tls)    NO_TLS="${v:-0}" ;;
      port)      PORT="${v:-}" ;;
      domain)    if [ -n "${v}" ]; then DOMAIN="${v}"; fi ;;
      *)         : ;;
    esac
  done < "${INSTALL_STATE}"
  if [ "${MODE}" = "lite" ] && [ "${NO_TLS}" = "0" ]; then
    LITE_LISTEN=":${PORT:-443}"
  elif [ "${MODE}" = "lite" ]; then
    LITE_LISTEN=":${PORT:-8420}"
  fi
  return 0
}

# =========================== 步骤 1：环境检测 ===========================
step_env_check() {
  step "环境检测"
  detect_os
  detect_pkg_manager
  log "  发行版：${OS_ID} ${OS_VERSION}（family=${DISTRO_FAMILY}）  架构：${ARCH}"
  log "  包管理器：${PKG_MANAGER:-未找到}"

  case "${DISTRO_FAMILY}" in
    deb|rpm|apk|pac) ;;
    *) warn "未识别的发行版：${OS_ID}；静态二进制仍可运行，但依赖需手工安装（或用 --mysql-remote）" ;;
  esac

  local missing=() bin
  for bin in curl tar openssl; do
    if ! have "${bin}"; then missing+=("${bin}"); fi
  done
  if [ "${#missing[@]}" -gt 0 ]; then
    warn "缺少基础工具：${missing[*]}"
    if [ "${DEPS}" = "no" ]; then
      die "请先安装：${missing[*]}（例如 apt-get install -y ${missing[*]}）后重跑"
    fi
  fi
  have openssl || warn "缺 openssl：密钥改用 /dev/urandom 生成（同样 32 字节随机）"

  if [ "${MODE}" = "lite" ]; then
    log "  形态：lite（单进程：网关 + worker + 预渲染站点 + 内置 ACME）"
  else
    log "  形态：full（gateway + worker + Nuxt SSR + Caddy）"
  fi
  log "  目录：${OPT_DIR} / 配置 ${ETC_DIR} / 数据 ${DATA_DIR} / 日志 ${LOG_DIR}"
  ok "环境检测完成"
}

# =========================== 步骤 2：doctor 预检 ===========================
step_doctor() {
  step "依赖预检（gatehubctl doctor）"
  if [ "${DEPS}" = "yes" ]; then
    log "  --with-deps：跳过预检阻断（安装完成后统一复检）"
    return 0
  fi
  if [ ! -x "${BIN_DIR}/gatehubctl" ]; then
    warn "尚未安装 gatehubctl：预检推迟到二进制落地后（步骤 12 会做 /readyz 在线探测）"
    return 0
  fi
  if [ "${DRY_RUN}" = "1" ]; then
    printf '   %s[dry-run] %s/gatehubctl -config %s/config.yaml doctor%s\n' \
      "${C_DIM}" "${BIN_DIR}" "${ETC_DIR}" "${C_RESET}"
    return 0
  fi
  local out
  if out="$("${BIN_DIR}/gatehubctl" -config "${ETC_DIR}/config.yaml" doctor 2>&1)"; then
    printf '%s\n' "${out}"
    ok "doctor 预检通过"
  else
    printf '%s\n' "${out}"
    warn "doctor 有未通过项：按上面「修复」建议处理后重跑本脚本（幂等，不破坏现有数据）"
  fi
}

# =========================== 步骤 3：用户与目录 ===========================
step_user_dirs() {
  step "创建系统用户与目录"
  if id -u "${GATEHUB_USER}" >/dev/null 2>&1; then
    ok "用户 ${GATEHUB_USER} 已存在"
  else
    run useradd --system --home-dir "${DATA_DIR}" --shell /usr/sbin/nologin --user-group "${GATEHUB_USER}" \
      || run useradd --system --home-dir "${DATA_DIR}" --shell /sbin/nologin "${GATEHUB_USER}"
    ok "已创建系统用户 ${GATEHUB_USER}（nologin）"
  fi

  local d
  for d in "${OPT_DIR}" "${BIN_DIR}" "${WEB_DIR}" "${DATA_DIR}" "${LOG_DIR}" "${BACKUP_DIR}" "${ETC_DIR}"; do
    run install -d -o "${GATEHUB_USER}" -g "${GATEHUB_USER}" -m 0750 "${d}"
  done
  # 配置目录含密钥：0700 且属主为运行用户（root 仍可访问；服务以非 root 身份读取）
  if [ "${DRY_RUN}" != "1" ]; then
    chown "${GATEHUB_USER}:${GATEHUB_USER}" "${ETC_DIR}"
    chmod 0700 "${ETC_DIR}"
  fi
  ok "目录就绪：${OPT_DIR} ${DATA_DIR} ${LOG_DIR} ${BACKUP_DIR} ${ETC_DIR}(0700)"
}

# =========================== 步骤 4：依赖安装 ===========================
mirror_cn_sources() {
  [ "${MIRROR}" = "cn" ] || return 0
  case "${DISTRO_FAMILY}" in
    deb)
      if [ -f /etc/apt/sources.list ] && ! grep -q 'mirrors.aliyun.com' /etc/apt/sources.list; then
        run cp -a /etc/apt/sources.list /etc/apt/sources.list.gatehub.bak
        run sed -i -e 's|deb.debian.org|mirrors.aliyun.com|g' \
                     -e 's|archive.ubuntu.com|mirrors.aliyun.com|g' \
                     -e 's|security.ubuntu.com|mirrors.aliyun.com|g' /etc/apt/sources.list
      fi
      sh_run "if [ -d /etc/apt/sources.list.d ]; then grep -rlE 'deb.debian.org|archive.ubuntu.com' /etc/apt/sources.list.d 2>/dev/null | xargs -r sed -i -e 's|deb.debian.org|mirrors.aliyun.com|g' -e 's|archive.ubuntu.com|mirrors.aliyun.com|g' || true; fi"
      ;;
    rpm)
      warn "--mirror cn：RHEL 系请确认 /etc/yum.repos.d 已指向国内镜像（脚本不自动改写）"
      ;;
    apk)
      if [ -f /etc/apk/repositories ] && ! grep -q 'mirrors.aliyun.com' /etc/apk/repositories; then
        run cp -a /etc/apk/repositories /etc/apk/repositories.gatehub.bak
        run sed -i 's|dl-cdn.alpinelinux.org|mirrors.aliyun.com|g' /etc/apk/repositories
      fi
      ;;
    *) : ;;
  esac
  return 0
}

install_packages() {
  [ "${DEPS}" = "yes" ] || return 0
  mirror_cn_sources
  case "${PKG_MANAGER}" in
    apt-get)
      run env DEBIAN_FRONTEND=noninteractive apt-get update -y
      run env DEBIAN_FRONTEND=noninteractive apt-get install -y ca-certificates curl tar openssl jq
      if [ "${OS_ID}" = "debian" ]; then
        run env DEBIAN_FRONTEND=noninteractive apt-get install -y mariadb-server redis-server \
          || warn "MariaDB/Redis 安装失败：检查源，或改用 --mysql-remote"
      else
        run env DEBIAN_FRONTEND=noninteractive apt-get install -y mysql-server redis-server \
          || run env DEBIAN_FRONTEND=noninteractive apt-get install -y mariadb-server redis-server \
          || warn "MySQL/MariaDB 安装失败：检查源，或改用 --mysql-remote"
      fi
      ;;
    dnf|yum)
      run "${PKG_MANAGER}" install -y ca-certificates curl tar openssl jq
      run "${PKG_MANAGER}" install -y mysql-server \
        || run "${PKG_MANAGER}" install -y mariadb-server \
        || warn "MySQL/MariaDB 安装失败"
      run "${PKG_MANAGER}" install -y redis || warn "Redis 安装失败"
      ;;
    apk)
      run apk add --no-cache ca-certificates curl tar openssl jq
      run apk add --no-cache mariadb mariadb-client redis || warn "MariaDB/Redis 安装失败"
      ;;
    pacman)
      run pacman -Sy --noconfirm --needed ca-certificates curl tar openssl jq
      run pacman -S --noconfirm --needed mariadb redis || warn "MariaDB/Redis 安装失败"
      ;;
    *)
      warn "无可用包管理器：请手工安装 MySQL/MariaDB + Redis，或用 --mysql-remote 指向外部库"
      ;;
  esac
  return 0
}

step_deps() {
  step "安装依赖（MySQL/MariaDB + Redis）"
  if [ "${DEPS}" = "no" ]; then
    log "  --no-deps：只探测不安装"
    if [ -z "${MYSQL_REMOTE}" ]; then
      if ! have mysqld && ! have mariadbd && ! have mysql; then
        warn "本机未发现 MySQL/MariaDB，且未给 --mysql-remote：建库步骤会失败"
      fi
    fi
    have redis-server || warn "本机未发现 Redis（单机可用内存实现降级；多机必须 Redis）"
    if [ "${MODE}" = "full" ]; then
      have caddy || warn "未发现 caddy：full 形态需要 Caddy 终止 TLS 并反代"
    fi
    ok "依赖探测完成"
    return 0
  fi

  install_packages

  if has_systemd; then
    sh_run "systemctl enable --now redis-server 2>/dev/null || systemctl enable --now redis 2>/dev/null || true"
    sh_run "systemctl enable --now mariadb 2>/dev/null || systemctl enable --now mysql 2>/dev/null || systemctl enable --now mysqld 2>/dev/null || true"
  fi

  # Caddy 只在 --with-deps + full 形态时自动安装；未指定依赖开关时只提示
  if [ "${MODE}" = "full" ] && ! have caddy; then
    if [ "${DEPS}" = "yes" ]; then
      case "${DISTRO_FAMILY}" in
        deb)
          log "  安装 Caddy 官方仓库……"
          run bash -c "curl -1sLf 'https://dl.cloudsmith.io/public/caddy/stable/gpg.key' | gpg --dearmor -o /usr/share/keyrings/caddy-stable-archive-keyring.gpg"
          run bash -c "curl -1sLf 'https://dl.cloudsmith.io/public/caddy/stable/debian.deb.txt' > /etc/apt/sources.list.d/caddy-stable.list"
          run env DEBIAN_FRONTEND=noninteractive apt-get update -y
          run env DEBIAN_FRONTEND=noninteractive apt-get install -y caddy || warn "Caddy 安装失败：请手工安装后重跑"
          ;;
        rpm)
          run bash -c "dnf install -y 'dnf-command(copr)' && dnf copr enable -y @caddy/caddy && dnf install -y caddy" \
            || warn "Caddy 安装失败：请手工安装后重跑"
          ;;
        apk)
          run apk add --no-cache caddy || warn "Caddy 安装失败：请手工安装后重跑"
          ;;
        *)
          warn "请手工安装 Caddy 2（full 形态必需）"
          ;;
      esac
    else
      warn "未安装 caddy 且未指定 --with-deps：full 形态需要 Caddy 终止 TLS，请手工安装（或改用 --lite）"
    fi
  fi
  ok "依赖处理完成"
}

# =========================== 步骤 5：建库 + 配置与密钥 ===========================
mysql_root_exec() { # $1 = SQL 文本
  local sql="$1"
  if [ "${DRY_RUN}" = "1" ]; then
    printf '   %s[dry-run] mysql -uroot --protocol=socket <<< "%s..."%s\n' \
      "${C_DIM}" "$(printf '%s' "${sql}" | head -c 120 | tr '\n' ' ')" "${C_RESET}"
    return 0
  fi
  if mysql -uroot --protocol=socket -e 'SELECT 1' >/dev/null 2>&1; then
    mysql -uroot --protocol=socket <<<"${sql}"
  elif mysql --protocol=socket -e 'SELECT 1' >/dev/null 2>&1; then
    mysql --protocol=socket <<<"${sql}"
  elif have sudo; then
    sudo mysql -uroot --protocol=socket <<<"${sql}"
  else
    die "无法以 root 连接 MySQL（已尝试 mysql -uroot / sudo mysql）；请手工建库或用 --mysql-remote"
  fi
}

wait_for_mysql() {
  if [ "${DRY_RUN}" = "1" ]; then return 0; fi
  local i=0
  while [ "${i}" -lt 30 ]; do
    if mysqladmin --protocol=socket ping >/dev/null 2>&1 \
      || mysql --protocol=socket -e 'SELECT 1' >/dev/null 2>&1; then
      return 0
    fi
    i=$((i + 1))
    sleep 1
  done
  die "MySQL/MariaDB 30s 内未就绪：systemctl status mariadb；日志 /var/log/mysql/error.log"
}

detect_mysql_socket() {
  local s
  for s in /run/mysqld/mysqld.sock /var/run/mysqld/mysqld.sock /run/mysql/mysql.sock /tmp/mysql.sock; do
    if [ -S "${s}" ]; then printf '%s' "${s}"; return 0; fi
  done
  printf '%s' "/run/mysqld/mysqld.sock"
}

# 已装过则从现有 config.yaml 复用口令，保证幂等
reuse_db_password() {
  [ -f "${ETC_DIR}/config.yaml" ] || return 1
  local dsn pw
  dsn="$(awk '/^[[:space:]]*dsn:/{sub(/^[[:space:]]*dsn:[[:space:]]*"?/,""); sub(/"?[[:space:]]*$/,""); print; exit}' "${ETC_DIR}/config.yaml")"
  [ -n "${dsn}" ] || return 1
  pw="$(printf '%s' "${dsn}" | sed -n 's/^[^:]*:\([^@]*\)@.*/\1/p')"
  [ -n "${pw}" ] || return 1
  DB_PASS="${pw}"
  return 0
}

provision_db() {
  if [ -n "${MYSQL_REMOTE}" ]; then
    DB_DSN="${MYSQL_REMOTE}"
    ok "使用外部 MySQL：${DB_DSN%%@*}@***"
    return 0
  fi
  if [ "${DRY_RUN}" = "1" ]; then
    log "  [dry-run] 建库 ${DB_NAME} / 用户 ${DB_USER}（随机 32 位口令）"
    DB_DSN="${DB_USER}:***@unix($(detect_mysql_socket))/${DB_NAME}?parseTime=true&loc=UTC&interpolateParams=true"
    return 0
  fi

  wait_for_mysql
  DB_SOCKET="$(detect_mysql_socket)"
  if [ -z "${DB_PASS}" ]; then DB_PASS="$(gen_password)"; fi
  mysql_root_exec "CREATE DATABASE IF NOT EXISTS \`${DB_NAME}\` CHARACTER SET utf8mb4 COLLATE utf8mb4_general_ci;
CREATE USER IF NOT EXISTS '${DB_USER}'@'localhost' IDENTIFIED BY '${DB_PASS}';
CREATE USER IF NOT EXISTS '${DB_USER}'@'127.0.0.1' IDENTIFIED BY '${DB_PASS}';
ALTER USER '${DB_USER}'@'localhost' IDENTIFIED BY '${DB_PASS}';
ALTER USER '${DB_USER}'@'127.0.0.1' IDENTIFIED BY '${DB_PASS}';
GRANT ALL PRIVILEGES ON \`${DB_NAME}\`.* TO '${DB_USER}'@'localhost';
GRANT ALL PRIVILEGES ON \`${DB_NAME}\`.* TO '${DB_USER}'@'127.0.0.1';
FLUSH PRIVILEGES;"
  DB_DSN="${DB_USER}:${DB_PASS}@unix(${DB_SOCKET})/${DB_NAME}?parseTime=true&loc=UTC&interpolateParams=true"
  ok "数据库就绪：${DB_NAME}（用户 ${DB_USER}，口令随机 32 位，仅写入 config.yaml）"
}

# 幂等生成密钥：已存在且非空则保留
ensure_secret_file() {
  local path="$1" kind="$2"
  if [ -s "${path}" ]; then
    run chmod 0600 "${path}"
    run chown "${GATEHUB_USER}:${GATEHUB_USER}" "${path}"
    ok "保留已有密钥：${path}"
    return 0
  fi
  if [ "${DRY_RUN}" = "1" ]; then
    printf '   %s[dry-run] 生成 32 字节随机 %s → %s（0600）%s\n' "${C_DIM}" "${kind}" "${path}" "${C_RESET}"
    return 0
  fi
  case "${kind}" in
    hex)   gen_secret_hex > "${path}" ;;
    token) gen_secret_b64 > "${path}" ;;
    *)     die "未知密钥类型：${kind}" ;;
  esac
  chmod 0600 "${path}"
  chown "${GATEHUB_USER}:${GATEHUB_USER}" "${path}"
  ok "已生成 32 字节随机密钥：${path}（0600）"
}

gen_config() {
  local scheme="https" listen_addr web_scheme api_host console_host admin_host
  if [ "${NO_TLS}" = "1" ]; then scheme="http"; fi
  if [ "${MODE}" = "lite" ]; then
    listen_addr="${LITE_LISTEN}"
  else
    listen_addr="${GATEWAY_ADDR}"
  fi
  if [ "${GATEHUB_SPLIT_DOMAINS:-0}" = "1" ]; then
    api_host="api.${DOMAIN}"; console_host="console.${DOMAIN}"; admin_host="admin.${DOMAIN}"
    web_scheme="${scheme}://www.${DOMAIN}"
  else
    api_host="${DOMAIN}"; console_host="${DOMAIN}"; admin_host="${DOMAIN}"
    web_scheme="${scheme}://${DOMAIN}"
  fi

  write_file "${ETC_DIR}/config.yaml" <<YAML
# GateHub 生产配置（由 deploy/install.sh 生成于 ${INSTALL_STARTED_TS}）
# 权限 0600，属主 ${GATEHUB_USER}:${GATEHUB_USER}
# 分层优先级：内置默认值 < 本文件 < 环境变量（GATEHUB_ 前缀，_ 转 .）< 命令行
# 改价格/渠道后：systemctl reload gatehub-gateway（SIGHUP 热加载）；改端口/DB 需 restart
site:
  domain: ${DOMAIN}
  admin_email: ${ADMIN_EMAIL:-admin@${DOMAIN}}
  www: ${web_scheme}
  api: ${scheme}://${api_host}
  console: ${scheme}://${console_host}
  admin: ${scheme}://${admin_host}
  origin: ${scheme}://origin-$(printf '%s' "${ORIGIN_TOKEN_RAND}" | tr -dc 'a-z0-9' | cut -c1-8).${DOMAIN}
  api_direct: ${scheme}://api-direct.${DOMAIN}

server:
  addr: "${listen_addr}"
  mode: ${MODE}
  read_header_timeout: 10s
  idle_timeout: 90s
  max_inflight: 8000
  origin_token_file: ${ETC_DIR}/origin.token
  trusted_proxies: ["127.0.0.1/32", "::1/128"]
  trust_cdn_segments: false
  static_dir: "${WEB_DIR}/public"
  auto_tls: ${AUTO_TLS}
  auto_tls_domain: "${DOMAIN}"
  acme_cache_dir: "${DATA_DIR}/acme"

store:
  driver: mysql

db:
  dsn: "${DB_DSN}"
  max_open: 64
  max_idle: 32
  conn_max_lifetime: 30m
  reader_dsn: ""

redis:
  driver: redis
  addr: "127.0.0.1:6379"
  db: 0
  pool_size: 128

auth:
  jwt_secret_file: ${ETC_DIR}/master.key
  key_pepper_file: ${ETC_DIR}/pepper.key
  access_ttl: 15m
  refresh_ttl: 168h
  token_max_age_days: 90
  require_2fa_admin: true
  step_up_ttl: 5m

crypto:
  master_key_file: ${ETC_DIR}/master.key

billing:
  currency: CNY
  micro_per_yuan: 1000000
  default_ratio: 1.0
  safety_margin: 0.03
  charge_on_client_error: false
  charge_on_upstream_error: false

pricing:
  cache_ttl: 60s
  hot_reload: true
  default_max_tokens: 4096

routing:
  retry_max: 2
  retry_budget: 3s
  circuit_error_rate: 0.5
  circuit_min_samples: 20
  circuit_open_sec: 60s
  circuit_max_open_sec: 600s
  affinity_ttl: 30m
  health_probe_interval: 60s

ratelimit:
  local_bucket: true
  redis_bucket: true
  global: false
  local_fallback_on_redis_down: true
  local_fallback_factor: 2.0
  default_token_qps: 20
  default_user_qps: 50

payment:
  epay:
    enabled: false            # 向导或手工填写商户信息后置 true
    gateway: "https://pay.example.com"
    pid: "1000"
    key_file: ${ETC_DIR}/epay.key
    sign_type: MD5
    methods: ["alipay", "wxpay", "qqpay"]
    notify_url: "${scheme}://${api_host}/api/v1/pay/epay/notify"
    return_url: "${scheme}://${console_host}/console/recharge"
    order_ttl: 15m

affiliate:
  level1_ratio_bps: 800
  level2_ratio_bps: 200
  settle_cooling_days: 7
  min_withdraw_micro: 10000000

usage:
  stream_maxlen: 1000000
  batch_size: 500
  flush_interval: 200ms
  sample_when_lag_over: 50000
  hold_ttl: 5m
  shards: 8

seo:
  site_url: "${web_scheme}"
  default_title: "GateHub - 统一 AI API 网关"
  revalidate_token: ""

runtime:
  mode: single
  instance_id: auto
  worker_embedded: $([ "${MODE}" = "lite" ] && printf 'true' || printf 'false')
  config_version: "2026-12-15.1"
  config_hash_check: true
  region: cn-east
  ntp_check: true

cache:
  local_ttl: 30s
  invalidate_via_pubsub: true
  cdn:
    enabled: false            # 接入 CDN 后置 true（缓存规则见 plan 16.7）
    provider: aliyun
    secondary_provider: cloudflare
    purge_api_token_file: ${ETC_DIR}/cdn.token
    purge_on_pricing_change: true
    purge_paths: ["/", "/pricing", "/models/*", "/sitemap-models.xml"]
    sse_direct_fallback: true
    edge_rate_limit_hint: true

queue:
  mode: redis_streams
  consumer_group: gatehub
  consumers_per_instance: 2
  shard_by: user_id_mod_8
  spill_dir: ${DATA_DIR}/spill
  spill_max_mb: 2048

observability:
  metrics_addr: ${GATEWAY_ADDR}
  otel_endpoint: ""
  log_level: info
  log_format: json
  log_prompt: false
YAML

  if [ "${DRY_RUN}" != "1" ]; then
    chmod 0600 "${ETC_DIR}/config.yaml"
    chown "${GATEHUB_USER}:${GATEHUB_USER}" "${ETC_DIR}/config.yaml"
    install -d -o "${GATEHUB_USER}" -g "${GATEHUB_USER}" -m 0750 "${DATA_DIR}/spill"
  fi
  ok "已写入 ${ETC_DIR}/config.yaml（0600）"
}

step_config_secrets() {
  step "建库建用户 / 生成配置与密钥"
  ORIGIN_TOKEN_RAND="$(gen_secret_b64)"

  if [ -f "${ETC_DIR}/config.yaml" ]; then
    ok "配置文件已存在，保留不覆盖：${ETC_DIR}/config.yaml"
    if reuse_db_password; then ok "复用已有数据库口令（幂等重跑）"; fi
    if [ "${DOMAIN_GIVEN}" = "1" ] && [ "${DRY_RUN}" != "1" ]; then
      cp -a "${ETC_DIR}/config.yaml" "${ETC_DIR}/config.yaml.bak.$(date +%Y%m%d%H%M%S)"
      sed -i -E "s|^([[:space:]]*domain:[[:space:]]*).*|\1${DOMAIN}|" "${ETC_DIR}/config.yaml"
      if [ -n "${ADMIN_EMAIL}" ]; then
        sed -i -E "s|^([[:space:]]*admin_email:[[:space:]]*).*|\1${ADMIN_EMAIL}|" "${ETC_DIR}/config.yaml"
      fi
      ok "已更新 site.domain → ${DOMAIN}（原文件已备份）"
    fi
  else
    provision_db
    gen_config
  fi

  ensure_secret_file "${ETC_DIR}/master.key"   hex    # 32B：JWT 签名 + AES-GCM 主密钥
  ensure_secret_file "${ETC_DIR}/pepper.key"   hex    # 32B：API Key 哈希 pepper
  ensure_secret_file "${ETC_DIR}/origin.token" token  # 32B：回源共享头 X-Origin-Token
  ensure_secret_file "${ETC_DIR}/cdn.token"    token  # 32B：CDN purge 令牌占位（接入后替换）
  if [ ! -s "${ETC_DIR}/epay.key" ] && [ "${DRY_RUN}" != "1" ]; then
    : > "${ETC_DIR}/epay.key"
    chmod 0600 "${ETC_DIR}/epay.key"
    chown "${GATEHUB_USER}:${GATEHUB_USER}" "${ETC_DIR}/epay.key"
  fi
  ok "密钥就绪（master.key / pepper.key / origin.token 均为 32 字节随机，0600）"
}

# =========================== 步骤 6：二进制安装 + 校验 ===========================
fetch_artifacts() { # $1 = 目标目录
  local dest="$1" tarball="gatehub-${VERSION}-linux-${ARCH}.tar.gz" b
  run mkdir -p "${dest}"

  if [ -n "${GATEHUB_BIN_SRC:-}" ]; then
    log "  使用本地已编译二进制：${GATEHUB_BIN_SRC}"
    for b in gatehub gatehub-worker gatehubctl; do
      [ -f "${GATEHUB_BIN_SRC}/${b}" ] || die "缺少二进制 ${GATEHUB_BIN_SRC}/${b}"
      run cp -f "${GATEHUB_BIN_SRC}/${b}" "${dest}/${b}"
    done
    if [ -f "${GATEHUB_BIN_SRC}/SHA256SUMS" ]; then
      run cp -f "${GATEHUB_BIN_SRC}/SHA256SUMS" "${dest}/SHA256SUMS"
    else
      run bash -c "cd '${dest}' && { sha256sum ${b} gatehub gatehub-worker gatehubctl 2>/dev/null | awk '!seen[\$2]++'; } > SHA256SUMS"
    fi
    return 0
  fi

  if [ -n "${OFFLINE_DIR}" ]; then
    [ -d "${OFFLINE_DIR}" ] || die "离线目录不存在：${OFFLINE_DIR}"
    log "  离线安装：${OFFLINE_DIR}"
    if [ -f "${OFFLINE_DIR}/${tarball}" ]; then
      run cp -f "${OFFLINE_DIR}/${tarball}" "${dest}/"
    else
      for b in gatehub gatehub-worker gatehubctl; do
        [ -f "${OFFLINE_DIR}/${b}" ] || die "离线包缺少 ${b}（也没有 ${tarball}）"
        run cp -f "${OFFLINE_DIR}/${b}" "${dest}/${b}"
      done
    fi
    [ -f "${OFFLINE_DIR}/SHA256SUMS" ] || die "离线包缺少 SHA256SUMS（拒绝安装未校验制品）"
    run cp -f "${OFFLINE_DIR}/SHA256SUMS" "${dest}/SHA256SUMS"
  else
    log "  下载：${RELEASE_BASE}/v${VERSION}/${tarball}"
    run curl -fsSL --retry 3 --connect-timeout 10 -o "${dest}/${tarball}" "${RELEASE_BASE}/v${VERSION}/${tarball}"
    run curl -fsSL --retry 3 --connect-timeout 10 -o "${dest}/SHA256SUMS" "${RELEASE_BASE}/v${VERSION}/SHA256SUMS"
  fi

  if [ -f "${dest}/${tarball}" ]; then
    run tar -xzf "${dest}/${tarball}" -C "${dest}"
  fi
  return 0
}

step_binary() {
  step "安装二进制并校验 SHA256"
  STAGING_DIR="${OPT_DIR}/.staging"
  if [ "${DRY_RUN}" = "1" ]; then
    printf '   %s[dry-run] 下载/复制制品到 %s，逐个核对 SHA256SUMS，失败即中止%s\n' "${C_DIM}" "${STAGING_DIR}" "${C_RESET}"
    printf '   %s[dry-run] install -m 0755 %s/{gatehub,gatehub-worker,gatehubctl} -> %s/%s\n' \
      "${C_DIM}" "${STAGING_DIR}" "${BIN_DIR}" "${C_RESET}"
    # 预演不落盘，但可以拿「已有的二进制 / GATEHUB_BIN_SRC」判定站点来源，避免摘要卡误导
    if gateway_has_embedded_web "${GATEHUB_BIN_SRC:-${BIN_DIR}}/gatehub"; then
      WEB_EMBEDDED=1
    fi
    return 0
  fi

  run rm -rf "${STAGING_DIR}"
  run mkdir -p "${STAGING_DIR}"
  fetch_artifacts "${STAGING_DIR}"

  local sums="${STAGING_DIR}/SHA256SUMS" b
  if [ -f "${STAGING_DIR}/gatehub-${VERSION}-linux-${ARCH}.tar.gz" ]; then
    verify_sha256 "${STAGING_DIR}/gatehub-${VERSION}-linux-${ARCH}.tar.gz" "${sums}"
  fi
  for b in gatehub gatehub-worker gatehubctl; do
    [ -f "${STAGING_DIR}/${b}" ] || die "制品中缺少 ${b}"
    verify_sha256 "${STAGING_DIR}/${b}" "${sums}"
  done

  # 全部校验通过后才落地：失败时旧版本保持原状
  for b in gatehub gatehub-worker gatehubctl; do
    install -o root -g "${GATEHUB_USER}" -m 0755 "${STAGING_DIR}/${b}" "${BIN_DIR}/${b}"
  done
  run rm -rf "${STAGING_DIR}"
  BINARY_INSTALLED=1
  ok "已安装 ${BIN_DIR}/{gatehub,gatehub-worker,gatehubctl}"
  if ! "${BIN_DIR}/gatehubctl" version; then
    warn "二进制自检失败：${BIN_DIR}/gatehubctl version"
  fi

  # 单二进制不分离形态：发行制品默认把前端产物编进 gatehub，
  # 此时站点由网关自身同源托管，不需要 ${WEB_DIR}，也不需要 Node 运行时。
  if gateway_has_embedded_web "${BIN_DIR}/gatehub"; then
    WEB_EMBEDDED=1
    ok "前端产物已内嵌进 gatehub（web_embedded=true），站点由网关自身托管"
  fi
  # 让 static_dir 与「当前生效二进制」的站点来源一致（内嵌置空 / 非内嵌指回外部目录）
  reconcile_static_dir

  step_web_assets
}

# gateway_has_embedded_web：探测二进制是否内嵌前端产物（`gatehub -version` 输出 web_embedded=true）。
# 发行制品默认内嵌；源码直编（未跑 scripts/web-embed.sh）时为 false，需外部 static_dir。
gateway_has_embedded_web() { # $1 = gatehub 二进制路径
  local bin="${1:-}" out
  [ -n "${bin}" ] && [ -x "${bin}" ] || return 1
  out="$("${bin}" -version 2>/dev/null || true)"
  case "${out}" in
    *web_embedded=true*) return 0 ;;
  esac
  return 1
}

# reconcile_static_dir：让 server.static_dir 与当前二进制实际携带的站点来源保持一致。
#
#   - 二进制内嵌站点（且未显式 --web-src）→ static_dir 置空：否则升级后旧的外部
#     目录会遮蔽新站点，出现「升了版但页面没变」；
#   - 二进制未内嵌 → 若外部目录存在则指回它（回滚到旧版时恢复外部目录形态）。
#
# 安装 / 升级 / 回滚三处共用，保证任何路径下配置与二进制都不会互相打架。
reconcile_static_dir() {
  local cfg="${ETC_DIR}/config.yaml"
  [ -f "${cfg}" ] || return 0
  if gateway_has_embedded_web "${BIN_DIR}/gatehub"; then
    if [ -z "${GATEHUB_WEB_SRC:-}" ]; then
      run sed -i 's|^  static_dir: .*$|  static_dir: ""|' "${cfg}"
      log "  站点来源：二进制内嵌，static_dir 已置空"
    fi
  elif [ -d "${WEB_DIR}/public" ]; then
    run sed -i "s|^  static_dir: .*\$|  static_dir: \"${WEB_DIR}/public\"|" "${cfg}"
    log "  站点来源：外部目录 ${WEB_DIR}/public（static_dir 已指回）"
  fi
}

# 前端产物：二进制已内嵌时不需要外部目录（默认发行形态，单进程单端口）；
# 未内嵌时按旧逻辑取 --web-src / 离线包 / Release 里的 web 产物，交给 server.static_dir。
fetch_web_bundle() { # $1 = 目标目录
  local dest="$1" tarball="gatehub-web-${VERSION}.tar.gz"

  if [ -n "${GATEHUB_WEB_SRC:-}" ]; then
    [ -d "${GATEHUB_WEB_SRC}" ] || die "前端产物目录不存在：${GATEHUB_WEB_SRC}"
    log "  使用本地前端产物：${GATEHUB_WEB_SRC}"
    run bash -c "cp -a '${GATEHUB_WEB_SRC}/.' '${dest}/'"
    return 0
  fi

  if [ -n "${OFFLINE_DIR}" ]; then
    if [ -f "${OFFLINE_DIR}/${tarball}" ]; then
      run cp -f "${OFFLINE_DIR}/${tarball}" "${dest}/"
    elif [ -d "${OFFLINE_DIR}/web" ]; then
      log "  离线安装：${OFFLINE_DIR}/web"
      run bash -c "cp -a '${OFFLINE_DIR}/web/.' '${dest}/'"
      return 0
    else
      warn "离线包不含前端产物：lite 形态仅提供 API（可用 --web-src 补齐）"
      return 0
    fi
  else
    log "  下载：${RELEASE_BASE}/v${VERSION}/${tarball}"
    if ! run curl -fsSL --retry 2 --connect-timeout 10 -o "${dest}/${tarball}" "${RELEASE_BASE}/v${VERSION}/${tarball}"; then
      warn "未获取前端产物（${tarball}）：lite 形态将只提供 API，可稍后用 --web-src 补齐"
      return 0
    fi
    if [ -f "${dest}/SHA256SUMS" ] && grep -q "${tarball}" "${dest}/SHA256SUMS"; then
      verify_sha256 "${dest}/${tarball}" "${dest}/SHA256SUMS"
    else
      warn "SHA256SUMS 未登记 ${tarball}，拒绝安装未校验的前端产物"
      run rm -f "${dest}/${tarball}"
      return 0
    fi
  fi

  [ -f "${dest}/${tarball}" ] && run tar -xzf "${dest}/${tarball}" -C "${dest}" && run rm -f "${dest}/${tarball}"
  return 0
}

step_web_assets() {
  if [ "${WEB_EMBEDDED}" = "1" ] && [ -z "${GATEHUB_WEB_SRC:-}" ]; then
    ok "站点已内嵌在 ${BIN_DIR}/gatehub 中，跳过外部前端产物（无需 ${WEB_DIR}）"
    return 0
  fi
  if [ "${DRY_RUN}" = "1" ]; then
    printf '   %s[dry-run] 获取前端产物到 %s，命中 public/index.html 才落地为 %s%s\n' \
      "${C_DIM}" "${WEB_DIR}.staging" "${WEB_DIR}" "${C_RESET}"
    return 0
  fi
  local staging="${WEB_DIR}.staging"
  run rm -rf "${staging}"
  run mkdir -p "${staging}"
  fetch_web_bundle "${staging}"
  if [ -f "${staging}/public/index.html" ]; then
    run rm -rf "${WEB_DIR}"
    run mv "${staging}" "${WEB_DIR}"
    run chown -R "${GATEHUB_USER}:${GATEHUB_USER}" "${WEB_DIR}"
    ok "已安装前端产物：${WEB_DIR}/public（lite 形态由网关同源托管）"
    # 显式 --web-src 覆盖内嵌产物时，static_dir 必须指回外部目录
    if [ -f "${ETC_DIR}/config.yaml" ]; then
      run sed -i "s|^  static_dir: .*\$|  static_dir: \"${WEB_DIR}/public\"|" "${ETC_DIR}/config.yaml"
    fi
  else
    run rm -rf "${staging}"
    if [ "${WEB_EMBEDDED}" = "1" ]; then
      warn "外部前端产物不可用，继续使用二进制内嵌站点"
    else
      warn "未获取到前端产物：站点需由外部 CDN/Nginx 承载，或用 --web-src 指向构建产物同源目录"
    fi
  fi
}

# =========================== 步骤 7：迁移 ===========================
migrate_status() {
  local v
  v="$("${BIN_DIR}/gatehubctl" -config "${ETC_DIR}/config.yaml" migrate status 2>/dev/null \
       | sed -n 's/.*版本:[[:space:]]*\([0-9][0-9]*\).*/\1/p' | head -1)"
  printf '%s' "${v:-0}"
}

step_migrate() {
  step "执行数据库迁移（gatehubctl migrate up）"
  local migrate_log="${LOG_DIR}/migrate.log"
  if [ "${DRY_RUN}" = "1" ]; then
    printf '   %s[dry-run] %s/gatehubctl -config %s/config.yaml migrate up | tee %s%s\n' \
      "${C_DIM}" "${BIN_DIR}" "${ETC_DIR}" "${migrate_log}" "${C_RESET}"
    return 0
  fi
  MIGRATION_BEFORE="$(migrate_status)"
  if ! "${BIN_DIR}/gatehubctl" -config "${ETC_DIR}/config.yaml" migrate up 2>&1 | tee "${migrate_log}"; then
    warn "迁移失败（退出码 2）。常见修复："
    warn "  1) 确认 db.dsn 可连：mysql -u${DB_USER} -h 127.0.0.1 -e 'SELECT 1'"
    warn "  2) MySQL 版本 ≥ 8.0 且用户具备 DDL 权限（GRANT ALL ON \`${DB_NAME}\`.*）"
    warn "  3) 处理后重跑本脚本（幂等）；或 sudo bash deploy/install.sh --upgrade"
    exit 2
  fi
  MIGRATION_AFTER="$(migrate_status)"
  ok "迁移完成：版本 ${MIGRATION_BEFORE} → ${MIGRATION_AFTER}"
}

# =========================== 步骤 8：管理员 ===========================
step_admin() {
  step "创建 root 管理员（gatehubctl create-admin）"
  local pass="${ADMIN_PASS}" email="${ADMIN_EMAIL:-admin@${DOMAIN}}" generated=0
  if [ -z "${pass}" ]; then
    pass="Gh@$(gen_secret_b64 | tr -dc 'A-Za-z0-9' | cut -c1-12)"
    generated=1
  fi
  if [ "${DRY_RUN}" = "1" ]; then
    printf '   %s[dry-run] %s/gatehubctl -config %s/config.yaml create-admin -username root -password *** -email %s%s\n' \
      "${C_DIM}" "${BIN_DIR}" "${ETC_DIR}" "${email}" "${C_RESET}"
    ADMIN_PASS_SHOWN="${pass}"
    return 0
  fi

  local out rc=0
  out="$("${BIN_DIR}/gatehubctl" -config "${ETC_DIR}/config.yaml" create-admin \
        -username root -password "${pass}" -email "${email}" 2>&1)" || rc=$?
  if [ "${rc}" -ne 0 ]; then
    if printf '%s' "${out}" | grep -q '已存在'; then
      ok "root 管理员已存在，跳过（幂等）"
      ADMIN_PASS_SHOWN="（沿用原口令，如需重置见 docs/runbook.md）"
      return 0
    fi
    printf '%s\n' "${out}" >&2
    die "创建管理员失败（退出码 ${rc}）"
  fi
  ok "root 管理员就绪：root <${email}>"
  ADMIN_PASS_SHOWN="${pass}"
  if [ "${generated}" = "1" ]; then
    warn "已生成管理员口令（只显示这一次，请立即保存）：root / ${pass}"
  fi
}

# =========================== 步骤 9：systemd ===========================
render_unit() { # $1 = 模板文件名，$2 = 目标 unit 名，$3 = lite|full
  local tpl="${SCRIPT_DIR}/systemd/$1" target="${UNIT_DIR}/$2" mode="$3"
  local mode_args mem_limit gomemlimit
  [ -f "${tpl}" ] || die "缺少 unit 模板：${tpl}"
  if [ "${DRY_RUN}" = "1" ]; then
    printf '   %s[dry-run] 渲染 %s → %s（mode=%s）%s\n' "${C_DIM}" "${tpl}" "${target}" "${mode}" "${C_RESET}"
    return 0
  fi
  if [ "${mode}" = "lite" ]; then
    # lite：单进程内嵌 worker + 站点，直接监听 443（内置 ACME）
    mode_args=" --mode lite --listen ${LITE_LISTEN}"
    mem_limit="2G"
    gomemlimit="1536MiB"
  else
    mode_args=""
    mem_limit="8G"
    gomemlimit="6GiB"
  fi
  if [ "${mode}" = "lite" ]; then
    # 解开 # [LITE_ONLY]# 标记的加固行（AmbientCapabilities / CapabilityBoundingSet）
    sed -e 's|^#[[:space:]]*\[LITE_ONLY\]#[[:space:]]*||' \
        -e "s|@GATEHUB_BIN@|${BIN_DIR}|g" \
        -e "s|@GATEHUB_ETC@|${ETC_DIR}|g" \
        -e "s|@GATEHUB_DATA@|${DATA_DIR}|g" \
        -e "s|@GATEHUB_LOG@|${LOG_DIR}|g" \
        -e "s|@GATEHUB_USER@|${GATEHUB_USER}|g" \
        -e "s|@GATEHUB_LISTEN@|${LITE_LISTEN}|g" \
        -e "s|@GATEHUB_MODE_ARGS@|${mode_args}|g" \
        -e "s|@GATEHUB_GOMEMLIMIT@|${gomemlimit}|g" \
        -e "s|@GATEHUB_MEMORY_MAX@|${mem_limit}|g" \
        "${tpl}" > "${target}"
  else
    sed -e '/^#[[:space:]]*\[LITE_ONLY\]#/d' \
        -e "s|@GATEHUB_BIN@|${BIN_DIR}|g" \
        -e "s|@GATEHUB_ETC@|${ETC_DIR}|g" \
        -e "s|@GATEHUB_DATA@|${DATA_DIR}|g" \
        -e "s|@GATEHUB_LOG@|${LOG_DIR}|g" \
        -e "s|@GATEHUB_USER@|${GATEHUB_USER}|g" \
        -e "s|@GATEHUB_LISTEN@|${GATEWAY_ADDR}|g" \
        -e "s|@GATEHUB_MODE_ARGS@|${mode_args}|g" \
        -e "s|@GATEHUB_GOMEMLIMIT@|${gomemlimit}|g" \
        -e "s|@GATEHUB_MEMORY_MAX@|${mem_limit}|g" \
        "${tpl}" > "${target}"
  fi
  chmod 0644 "${target}"
}

start_unit() {
  local unit="$1"
  if [ "${SKIP_SYSTEMD}" = "1" ] || ! has_systemd; then
    warn "跳过 systemd 启动：${unit}（容器环境？手工执行 ${BIN_DIR}/gatehub serve --config ${ETC_DIR}/config.yaml）"
    return 0
  fi
  run systemctl enable "${unit}"
  if systemctl is-active --quiet "${unit}"; then
    run systemctl restart "${unit}"
  else
    run systemctl start "${unit}"
  fi
  return 0
}

step_units() {
  step "安装 systemd unit 并启用"
  if [ "${NO_TLS}" = "1" ]; then
    LITE_LISTEN=":${PORT:-8420}"
  else
    LITE_LISTEN=":${PORT:-443}"
  fi

  render_unit "gatehub-gateway.service" "gatehub-gateway.service" "${MODE}"
  if [ "${MODE}" = "full" ]; then
    render_unit "gatehub-worker.service" "gatehub-worker.service" "full"
    render_unit "gatehub-web.service"    "gatehub-web.service"    "full"
  else
    # lite：worker 与静态站点内嵌在同一进程，清掉多余 unit 防止误启动
    if [ "${DRY_RUN}" != "1" ]; then
      rm -f "${UNIT_DIR}/gatehub-worker.service" "${UNIT_DIR}/gatehub-web.service"
    fi
    ok "lite 形态只安装 1 个 unit：gatehub-gateway.service（内嵌 worker + 站点 + ACME）"
  fi
  if has_systemd; then run systemctl daemon-reload; fi

  start_unit gatehub-gateway.service
  if [ "${MODE}" = "full" ]; then
    start_unit gatehub-worker.service
    start_unit gatehub-web.service
  fi
  ok "systemd unit 就绪"
}

# =========================== 步骤 10：Caddy ===========================
step_caddy() {
  step "配置反向代理（Caddy）"
  if [ "${MODE}" = "lite" ]; then
    log "  lite：由二进制内置 ACME 直接监听 ${LITE_LISTEN}，Caddy 不参与（跳过）"
    ok "无需 Caddy"
    return 0
  fi
  if ! have caddy; then
    warn "未安装 caddy：先 apt-get install -y caddy 再重跑本步；跳过校验与 reload"
  fi

  local src="${SCRIPT_DIR}/caddy/Caddyfile"
  [ -f "${src}" ] || die "缺少 Caddy 模板：${src}"

  if [ "${DRY_RUN}" = "1" ]; then
    printf '   %s[dry-run] sed 域名占位（example.com → %s）→ install -m 0644 %s%s\n' \
      "${C_DIM}" "${DOMAIN}" "${CADDYFILE}" "${C_RESET}"
    printf '   %s[dry-run] caddy validate --config %s --adapter caddyfile && systemctl reload caddy%s\n' \
      "${C_DIM}" "${CADDYFILE}" "${C_RESET}"
    return 0
  fi

  local rendered="${TMP_DIR}/Caddyfile"
  sed -e "s|example\.com|${DOMAIN}|g" \
      -e "s|ops@example\.com|${ADMIN_EMAIL:-admin@${DOMAIN}}|g" "${src}" > "${rendered}"
  if [ "${GATEHUB_SPLIT_DOMAINS:-0}" = "1" ]; then
    sed -i '/^# >>> OPTIONAL-子域块/d; /^# <<< OPTIONAL-子域块/d' "${rendered}"
  else
    # 单域模式：删除可选五域分离块（只保留主域，避免 ACME 为不存在的子域签证书）
    sed -i '/^# >>> OPTIONAL-子域块/,/^# <<< OPTIONAL-子域块/d' "${rendered}"
  fi
  if [ "${NO_TLS}" = "1" ]; then
    sed -i -E "s|^((www|api|console|admin|origin-)[^ \t]*) \\{|http://\1 {|" "${rendered}"
    sed -i -E "s|^${DOMAIN} \\{|http://${DOMAIN} {|" "${rendered}"
    sed -i -E '/^[[:space:]]*Strict-Transport-Security/d' "${rendered}"
  fi

  run install -d -m 0755 /etc/caddy
  if [ -f "${CADDYFILE}" ] && ! grep -q 'GATEHUB-MANAGED' "${CADDYFILE}"; then
    cp -a "${CADDYFILE}" "${CADDYFILE}.bak.$(date +%Y%m%d%H%M%S)"
    warn "原 Caddyfile 已备份为 ${CADDYFILE}.bak.*"
  fi
  install -m 0644 "${rendered}" "${CADDYFILE}"
  ok "已写入 ${CADDYFILE}"

  if have caddy; then
    if ! caddy validate --config "${CADDYFILE}" --adapter caddyfile; then
      die "Caddyfile 校验失败（未 reload，线上仍使用旧配置）；修正后可重跑本脚本"
    fi
    ok "caddy validate 通过"
    if has_systemd && systemctl is-active --quiet caddy 2>/dev/null; then
      run systemctl reload caddy
      ok "已 reload caddy（零中断）"
    elif has_systemd; then
      run systemctl enable --now caddy
      ok "已启动 caddy"
    else
      warn "未检测到运行中的 caddy：手工 systemctl enable --now caddy"
    fi
  fi
}

# =========================== 步骤 11：防火墙 / SELinux ===========================
step_firewall_hints() {
  step "防火墙与 SELinux 提示"
  local ports="80,443"
  if [ "${MODE}" = "lite" ] && [ "${NO_TLS}" = "1" ]; then ports="${PORT:-8420}"; fi

  if have ufw && ufw status 2>/dev/null | grep -q "Status: active"; then
    log "  ufw 已启用，放行 ${ports}/tcp"
    if [ "${DRY_RUN}" = "1" ]; then
      printf '   %s[dry-run] ufw allow 80/tcp && ufw allow 443/tcp%s\n' "${C_DIM}" "${C_RESET}"
    else
      ufw allow 80/tcp >/dev/null 2>&1 || true
      ufw allow 443/tcp >/dev/null 2>&1 || true
      ok "已放行 80/443（ufw）"
    fi
  elif have firewall-cmd && firewall-cmd --state >/dev/null 2>&1; then
    log "  firewalld 已启用，放行 80/443"
    if [ "${DRY_RUN}" = "1" ]; then
      printf '   %s[dry-run] firewall-cmd --permanent --add-service=http --add-service=https && firewall-cmd --reload%s\n' \
        "${C_DIM}" "${C_RESET}"
    else
      firewall-cmd --permanent --add-service=http --add-service=https >/dev/null 2>&1 || true
      firewall-cmd --reload >/dev/null 2>&1 || true
      ok "已放行 80/443（firewalld）"
    fi
  else
    log "  未检测到启用的 ufw/firewalld；请在云安全组只放行 80,443，其余端口一律关闭"
    log "  命令参考：ufw allow 80,443/tcp  或  firewall-cmd --permanent --add-service={http,https}"
  fi

  log "  端口收敛（plan 14.5）：MySQL 3306 / Redis 6379 仅 127.0.0.1 或内网；"
  log "  full 形态 gateway 听 127.0.0.1:8420、web 听 127.0.0.1:8421，公网只开 443（80 仅用于 ACME 与跳转）。"

  if [ -d /sys/fs/selinux ] && have getenforce && [ "$(getenforce 2>/dev/null)" != "Disabled" ]; then
    warn "SELinux 处于 $(getenforce) 状态，lite 监听 443 需要端口标签与文件上下文："
    warn "  semanage port -a -t http_port_t -p tcp 443     # 已存在时改用 -m 修改"
    warn "  restorecon -Rv /etc/gatehub /opt/gatehub /var/lib/gatehub"
  fi
  ok "网络加固提示输出完成"
}

# =========================== 步骤 12：健康检查 ===========================
health_probe_once() { # $1 = 基址
  curl -fsS -k --max-time 3 "$1/healthz" >/dev/null 2>&1 || return 1
  curl -fsS -k --max-time 3 "$1/readyz"  >/dev/null 2>&1 || return 1
  return 0
}

journal_summary() {
  warn "健康检查失败，最近日志摘要："
  if has_systemd; then
    journalctl -u gatehub-gateway -u gatehub-web -u gatehub-worker -n 40 --no-pager 2>/dev/null | sed 's/^/    /' || true
  elif [ -f "${LOG_DIR}/gateway.log" ]; then
    tail -n 40 "${LOG_DIR}/gateway.log" | sed 's/^/    /' || true
  fi
  warn "诊断：sudo ${BIN_DIR}/gatehubctl -config ${ETC_DIR}/config.yaml doctor"
  warn "支持包：sudo ${BIN_DIR}/gatehubctl support-bundle（脱敏日志 + 指标快照）"
}

step_health() {
  step "健康检查（/healthz + /readyz，≤ ${HEALTH_TIMEOUT}s）"
  if [ "${MODE}" = "lite" ] && [ "${NO_TLS}" = "0" ]; then
    HEALTH_BASE="https://127.0.0.1:${PORT:-443}"
  elif [ "${MODE}" = "lite" ]; then
    HEALTH_BASE="http://127.0.0.1:${PORT:-8420}"
  else
    HEALTH_BASE="http://${GATEWAY_ADDR}"
  fi
  log "  探测：${HEALTH_BASE}/healthz 与 ${HEALTH_BASE}/readyz"

  if [ "${DRY_RUN}" = "1" ] || [ "${SKIP_SYSTEMD}" = "1" ] || ! has_systemd; then
    log "  [跳过] dry-run 或容器/非 systemd 环境不做在线探测"
    return 0
  fi

  local waited=0
  while [ "${waited}" -lt "${HEALTH_TIMEOUT}" ]; do
    if health_probe_once "${HEALTH_BASE}"; then
      ok "健康检查通过（${waited}s）"
      log "  readyz: $(curl -fsS -k --max-time 3 "${HEALTH_BASE}/readyz" 2>/dev/null | head -c 400)"
      if [ "${MODE}" = "full" ]; then
        if curl -fsS -k --max-time 3 "http://${WEB_ADDR}/" >/dev/null 2>&1; then
          ok "web（Nuxt node-server）就绪：${WEB_ADDR}"
        else
          warn "web 未就绪：检查 systemctl status gatehub-web"
        fi
      fi
      return 0
    fi
    sleep 2
    waited=$((waited + 2))
  done
  journal_summary
  die "健康检查 ${HEALTH_TIMEOUT}s 未通过（看上方日志：端口占用/迁移未完成/DB 连接）"
}

# =========================== 步骤 13：摘要卡 ===========================
step_summary() {
  step "输出摘要并写入 ${INSTALL_NOTE}"
  local scheme="https" url
  if [ "${NO_TLS}" = "1" ]; then scheme="http"; fi
  url="${scheme}://${DOMAIN}"

  local card
  card="$(cat <<CARD
============================================================
 GateHub 安装完成（${INSTALL_STARTED_TS}）
============================================================
 形态         : ${MODE}$([ "${MODE}" = "lite" ] && echo '（单进程：网关 + worker + 预渲染站点 + ACME）' || echo '（gateway + worker + Nuxt SSR + Caddy）')
 访问地址     : ${url}
 管理员       : root   口令：${ADMIN_PASS_SHOWN}
 站点来源     : $(if [ "${WEB_EMBEDDED}" = "1" ]; then echo "内嵌于 ${BIN_DIR}/gatehub（单二进制，无需 web 目录）"; else echo "${WEB_DIR}/public（外部静态目录）"; fi)
 配置文件     : ${ETC_DIR}/config.yaml（0600）
 密钥目录     : ${ETC_DIR}（0700；master.key / pepper.key / origin.token / cdn.token）
 二进制       : ${BIN_DIR}/{gatehub,gatehubctl}$([ "${MODE}" = "full" ] && echo ',gatehub-worker')
 数据/日志    : ${DATA_DIR}  ${LOG_DIR}
 健康检查     : ${HEALTH_BASE}/healthz  ${HEALTH_BASE}/readyz
 指标         : ${GATEWAY_ADDR}/metrics（仅本机/内网，公网不放行）

 常用命令（5 条）：
   systemctl status gatehub-gateway
   sudo ${BIN_DIR}/gatehubctl -config ${ETC_DIR}/config.yaml doctor
   sudo ${BIN_DIR}/gatehubctl -config ${ETC_DIR}/config.yaml backup --to ${BACKUP_DIR}/
   sudo bash deploy/install.sh --upgrade
   journalctl -u gatehub-gateway -f

 下一步：
   1) 打开 ${url} 登录后台，配置支付渠道与上游渠道密钥；
   2) 首调验收：
      curl -sS ${url}/v1/chat/completions -H "Authorization: Bearer <令牌>" \\
        -H 'Content-Type: application/json' \\
        -d '{"model":"gpt-4o-mini","messages":[{"role":"user","content":"ping"}]}' | head -20
   3) 上线前：ICP 备案（内地）、证书续期监控、备份定时器、CDN 缓存规则（plan 16.7）。
      CDN 路径必须 bypass 缓存：/v1/* /api/* /console/* /admin/* /healthz /metrics
============================================================
CARD
)"
  printf '%s\n' "${card}"
  write_file "${INSTALL_NOTE}" <<<"${card}"
  if [ "${DRY_RUN}" != "1" ]; then
    chmod 0600 "${INSTALL_NOTE}"          # 含一次性管理员口令：仅 root 可读
    chown root:root "${INSTALL_NOTE}"
  fi

  if [ "${WITH_MONITORING}" = "1" ]; then
    write_file "${ETC_DIR}/monitoring/prometheus.yml" <<PROM
# GateHub 观测栈骨架（--with-monitoring）：抓取网关自身指标
global:
  scrape_interval: 15s
  evaluation_interval: 15s
scrape_configs:
  - job_name: gatehub
    metrics_path: /metrics
    static_configs:
      - targets: ["${GATEWAY_ADDR}"]
PROM
    ok "已写入 Prometheus 抓取骨架：${ETC_DIR}/monitoring/prometheus.yml"
    log "  看板指标见 plan 第 15 节（gatehub_inflight / queue lag / 上游错误率 / cdn_sse_first_block_ms）。"
  fi

  ok "安装结束。重跑本脚本是安全的（幂等），可随时修复配置或补齐依赖。"
}

# =========================== 升级 / 回滚 / 卸载 ===========================
unit_list() {
  if [ -f "${UNIT_DIR}/gatehub-web.service" ]; then
    printf '%s' "gatehub-gateway gatehub-worker gatehub-web"
  else
    printf '%s' "gatehub-gateway"
  fi
}

restart_units() {
  if ! has_systemd || [ "${SKIP_SYSTEMD}" = "1" ]; then
    warn "非 systemd 环境：跳过重启（手工重启进程）"
    return 0
  fi
  local u
  for u in $(unit_list); do
    run systemctl restart "${u}"
  done
  return 0
}

health_base_for_mode() {
  if [ "${MODE}" = "lite" ] && [ "${NO_TLS}" = "0" ]; then
    printf 'https://127.0.0.1:%s' "${PORT:-443}"
  elif [ "${MODE}" = "lite" ]; then
    printf 'http://127.0.0.1:%s' "${PORT:-8420}"
  else
    printf 'http://%s' "${GATEWAY_ADDR}"
  fi
}

do_upgrade() {
  STEP_TOTAL=7
  STEP_CURRENT=0
  log "GateHub 升级：目标版本 ${VERSION}（当前形态 ${MODE}）"

  step "下载新版本到 .new"
  STAGING_DIR="${OPT_DIR}/.staging.upgrade"
  if [ "${DRY_RUN}" = "1" ]; then
    printf '   %s[dry-run] 下载 %s/v%s/gatehub-%s-linux-%s.tar.gz -> %s%s\n' \
      "${C_DIM}" "${RELEASE_BASE}" "${VERSION}" "${VERSION}" "${ARCH}" "${STAGING_DIR}" "${C_RESET}"
  else
    rm -rf "${STAGING_DIR}"
    mkdir -p "${STAGING_DIR}"
    fetch_artifacts "${STAGING_DIR}"
  fi
  ok "已下载并解包到 ${STAGING_DIR}"

  step "SHA256 校验（失败即中止，旧版本不受影响）"
  if [ "${DRY_RUN}" = "1" ]; then
    printf '   %s[dry-run] sha256sum -c SHA256SUMS（gatehub / gatehub-worker / gatehubctl）%s\n' "${C_DIM}" "${C_RESET}"
  else
    local b
    for b in gatehub gatehub-worker gatehubctl; do
      [ -f "${STAGING_DIR}/${b}" ] || die "新版本缺少 ${b}"
      verify_sha256 "${STAGING_DIR}/${b}" "${STAGING_DIR}/SHA256SUMS"
    done
  fi
  ok "校验通过"

  step "备份当前二进制为 *.prev"
  if [ "${DRY_RUN}" != "1" ]; then
    local b
    for b in gatehub gatehub-worker gatehubctl; do
      if [ -x "${BIN_DIR}/${b}" ]; then cp -a "${BIN_DIR}/${b}" "${BIN_DIR}/${b}.prev"; fi
    done
  fi
  ok "已备份（gatehub.prev 等）"

  step "执行迁移（expand，向前兼容；禁止同版本内改列类型）"
  MIGRATION_BEFORE="$(migrate_status)"
  if [ "${DRY_RUN}" = "1" ]; then
    printf '   %s[dry-run] %s/gatehubctl -config %s/config.yaml migrate up%s\n' \
      "${C_DIM}" "${BIN_DIR}" "${ETC_DIR}" "${C_RESET}"
  else
    if ! "${BIN_DIR}/gatehubctl" -config "${ETC_DIR}/config.yaml" migrate up; then
      die "迁移失败，已中止升级（旧二进制仍在运行，未切流量）"
    fi
  fi
  MIGRATION_AFTER="$(migrate_status)"
  if [ "$(printf '%s' "${MIGRATION_AFTER}")" -gt "$(printf '%s' "${MIGRATION_BEFORE:-0}")" ] 2>/dev/null; then
    MIGRATION_APPLIED=1
  fi
  ok "迁移版本 ${MIGRATION_BEFORE} → ${MIGRATION_AFTER}（本次有迁移=${MIGRATION_APPLIED}）"

  step "原子切换二进制（install 到 .new 后 mv -f rename）"
  if [ "${DRY_RUN}" = "1" ]; then
    printf '   %s[dry-run] install -m 0755 %s/gatehub -> %s/gatehub.new && mv -f %s/gatehub.new %s/gatehub%s\n' \
      "${C_DIM}" "${STAGING_DIR}" "${BIN_DIR}" "${BIN_DIR}" "${BIN_DIR}" "${C_RESET}"
  else
    local b
    for b in gatehub gatehub-worker gatehubctl; do
      if [ -f "${STAGING_DIR}/${b}" ]; then
        install -o root -g "${GATEHUB_USER}" -m 0755 "${STAGING_DIR}/${b}" "${BIN_DIR}/${b}.new"
        mv -f "${BIN_DIR}/${b}.new" "${BIN_DIR}/${b}"
      fi
    done
    rm -rf "${STAGING_DIR}"
  fi
  ok "二进制已切换（rename 原子生效，新进程由 restart 拉起）"
  # 新版本可能把站点内嵌进二进制：同步 static_dir，避免旧外部目录遮蔽新站点
  reconcile_static_dir

  step "重启服务"
  restart_units
  ok "已重启：$(unit_list)"

  step "健康检查（${HEALTH_TIMEOUT}s，失败自动回滚）"
  if [ "${DRY_RUN}" = "1" ] || [ "${SKIP_SYSTEMD}" = "1" ] || ! has_systemd; then
    log "  [跳过] 非 systemd 环境不做在线探测"
    return 0
  fi
  local base waited=0
  base="$(health_base_for_mode)"
  while [ "${waited}" -lt "${HEALTH_TIMEOUT}" ]; do
    if health_probe_once "${base}"; then
      ok "升级完成，健康检查通过（${waited}s）"
      return 0
    fi
    sleep 2
    waited=$((waited + 2))
  done
  warn "新版本 ${HEALTH_TIMEOUT}s 内未通过健康检查，开始自动回滚"
  do_rollback_internal
}

do_rollback_internal() {
  [ -x "${BIN_DIR}/gatehub.prev" ] || die "无可回滚二进制（${BIN_DIR}/gatehub.prev 不存在）"
  if [ "${DRY_RUN}" != "1" ]; then
    mv -f "${BIN_DIR}/gatehub" "${BIN_DIR}/gatehub.failed" 2>/dev/null || true
    mv -f "${BIN_DIR}/gatehub.prev" "${BIN_DIR}/gatehub"
    if [ -x "${BIN_DIR}/gatehub-worker.prev" ]; then mv -f "${BIN_DIR}/gatehub-worker.prev" "${BIN_DIR}/gatehub-worker"; fi
    if [ -x "${BIN_DIR}/gatehubctl.prev" ]; then mv -f "${BIN_DIR}/gatehubctl.prev" "${BIN_DIR}/gatehubctl"; fi
  fi
  if [ "${MIGRATION_APPLIED}" = "1" ]; then
    warn "回滚本次迁移：gatehubctl migrate down 1"
    if [ "${DRY_RUN}" = "1" ]; then
      printf '   %s[dry-run] %s/gatehubctl -config %s/config.yaml migrate down 1%s\n' \
        "${C_DIM}" "${BIN_DIR}" "${ETC_DIR}" "${C_RESET}"
    else
      "${BIN_DIR}/gatehubctl" -config "${ETC_DIR}/config.yaml" migrate down 1 \
        || warn "迁移回滚失败：人工核对（备份目录 ${BACKUP_DIR}）"
    fi
  fi
  # 回滚可能切回未内嵌的旧二进制：把 static_dir 指回外部目录（存在时），避免站点 404
  reconcile_static_dir
  restart_units
  local base waited=0
  base="$(health_base_for_mode)"
  while [ "${waited}" -lt "${HEALTH_TIMEOUT}" ]; do
    if health_probe_once "${base}"; then
      ok "已回滚到旧版本并通过健康检查（${waited}s）"
      log "  失败版本保留在 ${BIN_DIR}/gatehub.failed（便于取证）"
      return 0
    fi
    sleep 2
    waited=$((waited + 2))
  done
  journal_summary
  die "回滚后健康检查仍失败：进入人工处置（见 docs/runbook.md「发布与回滚」）"
}

do_rollback() {
  STEP_TOTAL=3
  STEP_CURRENT=0
  step "检查可回滚版本"
  [ -x "${BIN_DIR}/gatehub.prev" ] || die "没有上一版本（${BIN_DIR}/gatehub.prev），无法回滚"
  ok "存在 ${BIN_DIR}/gatehub.prev"
  step "切换回旧版本"
  do_rollback_internal
  step "完成"
  ok "回滚完成；确认迁移版本：${BIN_DIR}/gatehubctl migrate status"
}

do_uninstall() {
  local script="${SCRIPT_DIR}/uninstall.sh"
  [ -f "${script}" ] || die "缺少卸载脚本：${script}"
  if [ "${KEEP_DATA}" = "1" ]; then
    exec bash "${script}" --keep-data
  fi
  exec bash "${script}"
}

# =========================== 主流程 ===========================
cleanup() {
  local rc=$?
  if [ -n "${TMP_DIR:-}" ] && [ -d "${TMP_DIR}" ] && [ "${DRY_RUN}" != "1" ]; then
    rm -rf "${TMP_DIR}"
  fi
  # 未完成安装时清掉暂存区，保持「不留半装」
  if [ "${rc}" -ne 0 ] && [ "${BINARY_INSTALLED}" = "0" ] && [ -n "${STAGING_DIR:-}" ] && [ -d "${STAGING_DIR}" ]; then
    rm -rf "${STAGING_DIR}"
  fi
  exit "${rc}"
}

main() {
  parse_args "$@"
  require_root
  INSTALL_STARTED_TS="$(date '+%Y-%m-%d %H:%M:%S')"
  TMP_DIR="$(mktemp -d "${TMPDIR:-/tmp}/gatehub-install.XXXXXX")"
  trap cleanup EXIT
  trap 'exit 130' INT
  trap 'exit 143' TERM

  # lite 形态直接对公网监听 443，由网关内置 ACME 申请证书；
  # full 形态由 Caddy 终止 TLS，网关只监听 127.0.0.1 明文端口。
  if [ "${MODE}" = "lite" ] && [ "${NO_TLS}" = "0" ]; then
    AUTO_TLS=1
  else
    AUTO_TLS=0
  fi

  if [ "${DRY_RUN}" = "1" ]; then
    warn "--dry-run：仅打印将要执行的命令，不修改系统"
  fi

  case "${ACTION}" in
    upgrade)
      detect_os; detect_pkg_manager; load_state; do_upgrade; exit 0
      ;;
    rollback)
      detect_os; load_state; do_rollback; exit 0
      ;;
    uninstall)
      do_uninstall
      ;;
    install)
      : ;;
  esac

  log "============================================================"
  log " GateHub 安装器 v${VERSION}（形态 ${MODE}，依赖 ${DEPS}，镜像 ${MIRROR}）"
  log " 域名：${DOMAIN}   管理员邮箱：${ADMIN_EMAIL:-（未指定，走向导）}"
  log "============================================================"

  step_env_check        # 1  环境检测
  step_doctor           # 2  依赖预检
  step_user_dirs        # 3  用户与目录
  step_deps             # 4  依赖安装
  step_config_secrets   # 5  建库 + 配置 + 密钥
  step_binary           # 6  二进制 + SHA256
  step_migrate          # 7  migrate up
  step_admin            # 8  create-admin
  step_units            # 9  systemd
  step_caddy            # 10 Caddy
  step_firewall_hints   # 11 防火墙/SELinux
  step_health           # 12 健康检查
  step_summary          # 13 摘要卡

  write_file "${INSTALL_STATE}" <<STATE
action=install
mode=${MODE}
domain=${DOMAIN}
no_tls=${NO_TLS}
port=${PORT}
version=${VERSION}
installed_at=${INSTALL_STARTED_TS}
bin_dir=${BIN_DIR}
etc_dir=${ETC_DIR}
data_dir=${DATA_DIR}
STATE
}

main "$@"