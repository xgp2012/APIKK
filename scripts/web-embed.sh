#!/usr/bin/env bash
# ---------------------------------------------------------------------------
# GateHub 前端产物内嵌脚本（Linux/macOS，等价于 scripts/web-embed.ps1）
#
#   ./scripts/web-embed.sh              把 web/.output/public 同步进 internal/webui/assets
#   ./scripts/web-embed.sh --check      只检查当前内嵌状态（已内嵌退出 0，未内嵌退出 2）
#   ./scripts/web-embed.sh --clean      清空内嵌产物（保留 .gitkeep）
#
# 原理：internal/webui 用 //go:embed all:assets 把目录编进二进制，
# 因此 go build 之前必须先把前端构建产物落到 internal/webui/assets/。
# 该目录属于构建产物（已 gitignore），仓库里只有 .gitkeep 占位。
#
# 环境变量：
#   GATEHUB_WEB_SRC   前端产物目录（默认 web/.output/public）
# ---------------------------------------------------------------------------
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
DEST="${REPO_ROOT}/internal/webui/assets"
SRC="${GATEHUB_WEB_SRC:-${REPO_ROOT}/web/.output/public}"

MODE="sync"
case "${1:-}" in
  --check) MODE="check" ;;
  --clean) MODE="clean" ;;
  --sync|"") MODE="sync" ;;
  -h|--help)
    sed -n '2,18p' "${BASH_SOURCE[0]}" | sed 's/^# \{0,1\}//'
    exit 0
    ;;
  *)
    echo "未知参数：$1（可用：--check / --clean）" >&2
    exit 1
    ;;
esac

log()  { printf '==> %s\n' "$*"; }
ok()   { printf '✔ %s\n' "$*"; }
warn() { printf '⚠ %s\n' "$*" >&2; }
die()  { printf '✘ %s\n' "$*" >&2; exit 1; }

human_size() {
  awk -v b="$1" 'BEGIN {
    if (b >= 1048576) printf "%.2f MB", b/1048576;
    else if (b >= 1024) printf "%.1f KB", b/1024;
    else printf "%d B", b;
  }'
}

count_files() {
  find "${DEST}" -type f ! -name '.gitkeep' 2>/dev/null | wc -l | tr -d ' '
}

if [ "${MODE}" = "check" ]; then
  n="$(count_files)"
  if [ -f "${DEST}/index.html" ] && [ "${n}" -gt 0 ]; then
    ok "已内嵌前端产物：${n} 个文件（含 index.html）"
    exit 0
  fi
  warn "未内嵌前端产物（${n} 个文件）：当前构建只会提供 API"
  exit 2
fi

mkdir -p "${DEST}"

if [ "${MODE}" = "clean" ]; then
  log "清理内嵌前端产物：${DEST}"
  find "${DEST}" -mindepth 1 -maxdepth 1 ! -name '.gitkeep' -exec rm -rf {} +
  ok "已清空（保留 .gitkeep）"
  exit 0
fi

[ -d "${SRC}" ] || die "前端产物目录不存在：${SRC}
   先执行：cd web && pnpm install && pnpm build"
[ -f "${SRC}/index.html" ] || die "前端产物缺少 index.html：${SRC}/index.html
   这不是有效的 Nuxt .output/public 目录"

total="$(find "${SRC}" -type f | wc -l | tr -d ' ')"
[ "${total}" -gt 0 ] || die "前端产物目录为空：${SRC}"
bytes="$(find "${SRC}" -type f -printf '%s\n' 2>/dev/null | awk '{s+=$1} END {printf "%d", s+0}')"
[ -n "${bytes}" ] || bytes=0

log "同步前端产物：${SRC} → ${DEST}"
find "${DEST}" -mindepth 1 -maxdepth 1 ! -name '.gitkeep' -exec rm -rf {} +
cp -a "${SRC}/." "${DEST}/"

[ -f "${DEST}/index.html" ] || die "同步后缺少 index.html，内嵌站点将不可用：${DEST}"

ok "已同步 ${total} 个文件 / $(human_size "${bytes}") 到 internal/webui/assets"
echo "   下一步：go build -trimpath -o bin/gatehub ./cmd/gateway → 网关同源托管站点（无需 static_dir）"