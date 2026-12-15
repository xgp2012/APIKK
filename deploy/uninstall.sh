#!/usr/bin/env bash
# ---------------------------------------------------------------------------
# GateHub 卸载脚本
#
#   默认行为（与 plan 16.4 一致）：停止并 disable 所有 unit → 卸载 unit 文件 →
#   删除二进制与前端产物 → 删除数据目录（/var/lib/gatehub）与配置目录（/etc/gatehub）。
#   --keep-data：保留 /var/lib/gatehub 与 /etc/gatehub（密钥、配置、附件、spill 全部留下），
#                便于重装或迁移；只删除 unit 与二进制。
#
#   用法：
#     sudo bash deploy/uninstall.sh              # 全删（会二次确认）
#     sudo bash deploy/uninstall.sh --keep-data  # 只停服务、删二进制，保留数据与配置
#     sudo bash deploy/uninstall.sh --dry-run    # 预演
# ---------------------------------------------------------------------------
set -euo pipefail

readonly OPT_DIR="/opt/gatehub"
readonly BIN_DIR="${OPT_DIR}/bin"
readonly WEB_DIR="${OPT_DIR}/web"
readonly ETC_DIR="/etc/gatehub"
readonly DATA_DIR="/var/lib/gatehub"
readonly LOG_DIR="/var/log/gatehub"
readonly BACKUP_DIR="/var/backups/gatehub"
readonly UNIT_DIR="/etc/systemd/system"
readonly CADDYFILE="/etc/caddy/Caddyfile"
readonly UNITS="gatehub-gateway.service gatehub-worker.service gatehub-web.service"

KEEP_DATA=0
DRY_RUN=0
ASSUME_YES=0
PURGE_DB=0
PURGE_USER=0

log()  { printf '%s\n' "$*"; }
ok()   { printf '✔ %s\n' "$*"; }
warn() { printf '⚠ %s\n' "$*" >&2; }
die()  { printf '✘ %s\n' "$*" >&2; exit 1; }

run() {
  if [ "${DRY_RUN}" = "1" ]; then
    printf '   [dry-run] %s\n' "$*"
    return 0
  fi
  "$@"
}

usage() {
  cat <<'USAGE'
GateHub 卸载脚本

用法：
  sudo bash deploy/uninstall.sh [选项]

选项：
  --keep-data        保留 /var/lib/gatehub 与 /etc/gatehub（配置 + 密钥 + 数据），只停服务并删二进制
  --purge-db         同时删除 MySQL 库与用户（需 root 可登录本机 MySQL；不可恢复）
  --purge-user       同时删除系统用户 gatehub
  --yes, -y          跳过交互确认
  --dry-run          只打印将要执行的命令
  -h, --help         显示帮助

注意：
  · 卸载前请确认备份已完成：gatehubctl backup --to /var/backups/gatehub/
  · Caddy 站点块（/etc/caddy/Caddyfile 中含 GATEHUB-MANAGED 标记）会被移除并 restore 备份；
    若该 Caddyfile 由本脚本管理且无备份，则整体删除。
USAGE
}

parse_args() {
  while [ $# -gt 0 ]; do
    case "$1" in
      --keep-data)  KEEP_DATA=1; shift ;;
      --purge-db)   PURGE_DB=1; shift ;;
      --purge-user) PURGE_USER=1; shift ;;
      -y|--yes)     ASSUME_YES=1; shift ;;
      --dry-run)    DRY_RUN=1; shift ;;
      -h|--help)    usage; exit 0 ;;
      *)            die "未知参数：$1（用 --help 查看）" ;;
    esac
  done
}

has_systemd() { [ -d /run/systemd/system ] && command -v systemctl >/dev/null 2>&1; }

require_root() {
  if [ "$(id -u)" -ne 0 ]; then
    if [ "${DRY_RUN}" = "1" ]; then
      warn "非 root 运行 --dry-run：仅预演"
    else
      die "需要 root：sudo bash deploy/uninstall.sh"
    fi
  fi
}

confirm() {
  [ "${ASSUME_YES}" = "1" ] && return 0
  [ "${DRY_RUN}" = "1" ] && return 0
  printf '%s [y/N] ' "$1"
  local ans=""
  read -r ans || ans=""
  case "${ans}" in
    y|Y|yes|YES) return 0 ;;
    *) die "已取消（未做任何修改）" ;;
  esac
}

stop_units() {
  log "== 停止并 disable systemd unit =="
  local u
  for u in ${UNITS}; do
    if [ ! -f "${UNIT_DIR}/${u}" ]; then
      log "  - ${u} 未安装，跳过"
      continue
    fi
    if has_systemd; then
      run systemctl stop "${u}" || warn "停止 ${u} 失败（可能已停止）"
      run systemctl disable "${u}" || warn "disable ${u} 失败"
      ok "已停止并 disable：${u}"
    else
      warn "非 systemd 环境：跳过 ${u}"
    fi
  done
}

remove_units() {
  log "== 删除 unit 文件 =="
  local u
  for u in ${UNITS}; do
    if [ -f "${UNIT_DIR}/${u}" ]; then
      run rm -f "${UNIT_DIR}/${u}"
      ok "已删除 ${UNIT_DIR}/${u}"
    fi
  done
  if has_systemd; then
    run systemctl daemon-reload
    run systemctl reset-failed || true
  fi
}

remove_caddy_site() {
  log "== 移除 Caddy 站点配置 =="
  if [ ! -f "${CADDYFILE}" ]; then
    log "  未发现 ${CADDYFILE}，跳过"
    return 0
  fi
  if ! grep -q 'GATEHUB-MANAGED' "${CADDYFILE}" 2>/dev/null; then
    log "  ${CADDYFILE} 不是本脚本管理的文件（无 GATEHUB-MANAGED 标记），不动它"
    return 0
  fi
  local latest_backup
  latest_backup="$(ls -1t "${CADDYFILE}".bak.* 2>/dev/null | head -1 || true)"
  if [ -n "${latest_backup}" ]; then
    run cp -a "${latest_backup}" "${CADDYFILE}"
    ok "已从备份恢复 ${CADDYFILE}（${latest_backup}）"
  else
    run rm -f "${CADDYFILE}"
    ok "已删除 ${CADDYFILE}（无备份可恢复）"
  fi
  if has_systemd && command -v caddy >/dev/null 2>&1; then
    if caddy validate --config "${CADDYFILE}" --adapter caddyfile >/dev/null 2>&1; then
      run systemctl reload caddy || run systemctl restart caddy || true
      ok "已 reload caddy"
    else
      warn "恢复后的 Caddyfile 校验失败：请人工检查（否则 caddy 会继续用内存中旧配置）"
    fi
  fi
}

remove_binaries() {
  log "== 删除二进制与前端产物 =="
  run rm -rf "${OPT_DIR}"
  run rmdir /opt/gatehub 2>/dev/null || true
  ok "已删除 ${OPT_DIR}（gatehub / gatehub-worker / gatehubctl / web 产物）"
}

remove_data() {
  if [ "${KEEP_DATA}" = "1" ]; then
    log "== --keep-data：保留数据与配置 =="
    log "  ${DATA_DIR}（附件 / spill / 上传）"
    log "  ${ETC_DIR}（config.yaml + master.key / pepper.key / origin.token）"
    log "  提示：重装时直接 --offline 或 --upgrade；旧密钥沿用，令牌与订单不会失效"
    return 0
  fi
  log "== 删除数据与配置目录（不可恢复）=="
  confirm "确认删除 ${DATA_DIR} 与 ${ETC_DIR}？请先确认已备份"
  run rm -rf "${DATA_DIR}" "${ETC_DIR}" "${LOG_DIR}"
  ok "已删除 ${DATA_DIR} ${ETC_DIR} ${LOG_DIR}"
}

purge_db() {
  [ "${PURGE_DB}" = "1" ] || return 0
  log "== 删除 MySQL 库与用户 =="
  confirm "确认 DROP DATABASE gatehub 与用户 gatehub（不可恢复）？"
  if command -v mysql >/dev/null 2>&1; then
    run bash -c "mysql -uroot --protocol=socket <<'SQL'
DROP DATABASE IF EXISTS gatehub;
DROP USER IF EXISTS 'gatehub'@'localhost';
DROP USER IF EXISTS 'gatehub'@'127.0.0.1';
FLUSH PRIVILEGES;
SQL"
    ok "已删除数据库 gatehub 与用户 gatehub"
  else
    warn "未找到 mysql 客户端：手工执行 DROP DATABASE gatehub; DROP USER 'gatehub'@'localhost';"
  fi
}

purge_user() {
  [ "${PURGE_USER}" = "1" ] || return 0
  log "== 删除系统用户 =="
  if id -u gatehub >/dev/null 2>&1; then
    run userdel gatehub 2>/dev/null || warn "userdel 失败（可能有进程仍在用该用户）"
    ok "已删除系统用户 gatehub"
  else
    log "  用户 gatehub 不存在，跳过"
  fi
}

main() {
  parse_args "$@"
  require_root
  log "============================================"
  log " GateHub 卸载（keep-data=${KEEP_DATA}, dry-run=${DRY_RUN}）"
  log "============================================"

  if [ "${KEEP_DATA}" != "1" ] && [ "${DRY_RUN}" != "1" ]; then
    warn "将删除数据目录 ${DATA_DIR}。若需保留请改用 --keep-data"
    log  "建议先备份：sudo ${BIN_DIR}/gatehubctl -config ${ETC_DIR}/config.yaml backup --to ${BACKUP_DIR}/"
  fi

  stop_units
  remove_units
  remove_caddy_site
  remove_binaries
  remove_data
  purge_db
  purge_user

  if [ "${KEEP_DATA}" = "1" ]; then
    log "== 卸载完成：配置与数据已保留，可随时重装（幂等）=="
  else
    log "== 卸载完成 ==（备份仍在 ${BACKUP_DIR}/，如需清理请手工删除）"
  fi
  if [ "${DRY_RUN}" = "1" ]; then
    warn "本次为 --dry-run，系统未做任何修改"
  fi
}

main "$@"