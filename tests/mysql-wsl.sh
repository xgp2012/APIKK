#!/usr/bin/env bash
# GateHub 本地真实 MySQL（WSL2 用，可选工具）
#
# 目的：在没有 Docker、没有 sudo、也不想动系统包的前提下，起一个一次性的 MySQL 8.0，
#       用来跑 tests/mysql-integration.ps1 与 `go test -tags=integration ./internal/store/mysql`。
#
# 安全边界（默认就是这几条）：
#   * 只绑 127.0.0.1 的 3307 端口，不对外网/局域网开放；
#   * 数据目录在 $HOME/mysqltest 下，删目录即彻底清理，不碰 /etc、/var；
#   * libaio/libnuma 用 `apt-get download` + `dpkg -x` 解包到本地前缀，不 install；
#   * root 用 --initialize-insecure（无密码，仅本机回环），业务账号是 gatehub。
#
# 用法（WSL 里执行，脚本本身可放在 /mnt/d 下）：
#   bash tests/mysql-wsl.sh prepare     # 首次：下载 + 初始化（约 55MB，幂等）
#   bash tests/mysql-wsl.sh run         # 前台常驻 mysqld；打印 DSN 后保持进程存活
#   bash tests/mysql-wsl.sh status      # 看是否在跑
#   bash tests/mysql-wsl.sh stop        # 停实例（数据保留）
#   bash tests/mysql-wsl.sh nuke        # 停实例并删数据目录
#
# 然后在 Windows 侧（另开终端）：
#   powershell -File tests/mysql-integration.ps1 -Dsn "gatehub:Gatehub_Test_1@tcp(127.0.0.1:3307)/gatehub_test?parseTime=true&loc=UTC&multiStatements=true"
set -u

BASE="${GATEHUB_MYSQL_BASE:-$HOME/mysqltest}"
VER="8.0.28"
DIST="mysql-$VER-linux-glibc2.17-x86_64-minimal"
URL="https://mirrors.aliyun.com/mysql/MySQL-8.0/$DIST.tar.xz"
MYSQL_HOME="$BASE/$DIST"
LIBDIR="$BASE/deps/usr/lib/x86_64-linux-gnu"
PORT="${GATEHUB_MYSQL_PORT:-3307}"
DB_NAME="${GATEHUB_MYSQL_DB:-gatehub_test}"
DB_USER="gatehub"
DB_PASS="Gatehub_Test_1"
SOCK="$BASE/run/mysql.sock"

log() { printf '%s\n' "$*"; }

# lib_deps 把运行期缺的共享库解包到本地前缀（不装系统包）。
lib_deps() {
  mkdir -p "$BASE/deps"
  local pkg path
  for pkg in libaio1t64 libnuma1; do
    case "$pkg" in
      libaio1t64) path="libaio" ;;
      libnuma1)   path="libnuma" ;;
    esac
    if ! ls "$LIBDIR"/$path.so.* >/dev/null 2>&1; then
      ( cd /tmp && apt-get download "$pkg" >/dev/null 2>&1 ) || true
    fi
  done
  local deb
  for deb in /tmp/libaio1t64_*.deb /tmp/libnuma1_*.deb; do
    [ -f "$deb" ] && dpkg -x "$deb" "$BASE/deps"
  done
  # Debian trixie 把 libaio 改名为 libaio.so.1t64；mysqld 仍按 SONAME libaio.so.1 找
  if [ -e "$LIBDIR/libaio.so.1t64" ] && [ ! -e "$LIBDIR/libaio.so.1" ]; then
    ln -sf "$LIBDIR/libaio.so.1t64" "$LIBDIR/libaio.so.1"
  fi
}

cmd_prepare() {
  if [ ! -x "$MYSQL_HOME/bin/mysqld" ]; then
    log "== 下载 MySQL $VER（约 55MB）"
    curl -fsS --retry 2 -o "$BASE/$DIST.tar.xz" "$URL" || { log "下载失败：$URL"; exit 1; }
    tar -xJf "$BASE/$DIST.tar.xz" -C "$BASE"
  fi
  lib_deps
  LD_LIBRARY_PATH="$LIBDIR" ldd "$MYSQL_HOME/bin/mysqld" | grep -q 'not found' && {
    log "还有缺失的共享库，检查 $LIBDIR"; exit 1; }

  if [ ! -d "$BASE/data/mysql" ]; then
    log "== 初始化数据目录（root 无密码，仅 127.0.0.1）"
    rm -rf "$BASE/data"
    LD_LIBRARY_PATH="$LIBDIR" "$MYSQL_HOME/bin/mysqld" --no-defaults --initialize-insecure \
      --basedir="$MYSQL_HOME" --datadir="$BASE/data" --log-error="$BASE/run/init.err" || {
        tail -5 "$BASE/run/init.err" 2>/dev/null; exit 1; }
  fi
  log "✅ 就绪：$MYSQL_HOME"
  log "   下一步：bash $0 run"
}

cmd_run() {
  [ -x "$MYSQL_HOME/bin/mysqld" ] || { log "先跑：bash $0 prepare"; exit 1; }
  export LD_LIBRARY_PATH="$LIBDIR"
  mkdir -p "$BASE/run"
  if [ -f "$BASE/run/mysql.pid" ] && kill -0 "$(cat "$BASE/run/mysql.pid")" 2>/dev/null; then
    log "mysqld 已在运行（pid $(cat "$BASE/run/mysql.pid")）"
  else
    "$MYSQL_HOME/bin/mysqld" --no-defaults \
      --basedir="$MYSQL_HOME" --datadir="$BASE/data" \
      --port="$PORT" --bind-address=127.0.0.1 \
      --socket="$SOCK" --pid-file="$BASE/run/mysql.pid" \
      --mysqlx=OFF --skip-log-bin \
      --innodb-buffer-pool-size=256M --innodb-flush-log-at-trx-commit=2 \
      --log-error="$BASE/run/err.log" &
  fi

  local i
  for i in $(seq 1 60); do
    if "$MYSQL_HOME/bin/mysqladmin" --protocol=socket --socket="$SOCK" -uroot ping >/dev/null 2>&1; then
      break
    fi
    sleep 1
  done

  # 建库与业务账号（幂等）
  if "$MYSQL_HOME/bin/mysql" --socket="$SOCK" -uroot -e 'SELECT 1' >/dev/null 2>&1; then
    "$MYSQL_HOME/bin/mysql" --socket="$SOCK" -uroot -e "
      CREATE DATABASE IF NOT EXISTS \`$DB_NAME\` CHARACTER SET utf8mb4 COLLATE utf8mb4_0900_ai_ci;
      CREATE USER IF NOT EXISTS '$DB_USER'@'%' IDENTIFIED WITH mysql_native_password BY '$DB_PASS';
      GRANT ALL PRIVILEGES ON \`$DB_NAME\`.* TO '$DB_USER'@'%';
      FLUSH PRIVILEGES;" >/dev/null 2>&1 || log "（建库/建号失败，可忽略：用 root 或先手工建）"
  else
    log "（提示：8.0.28 自带 mysql 客户端依赖旧版 ncurses，缺失时用 --initialize 后手工建库）"
  fi

  log "✅ mysqld 就绪：127.0.0.1:$PORT（socket $SOCK）"
  log "   DSN: $DB_USER:$DB_PASS@tcp(127.0.0.1:$PORT)/$DB_NAME?parseTime=true&loc=UTC&multiStatements=true"
  log "   保持该终端不关；Ctrl-C 结束。WSL 实例被回收时 mysqld 也会跟着退出（数据不丢）。"
  # 常驻：wsl 实例的最后进程退出后会整体停掉，这里显式保活
  exec sleep infinity
}

cmd_status() {
  if [ -f "$BASE/run/mysql.pid" ] && kill -0 "$(cat "$BASE/run/mysql.pid")" 2>/dev/null; then
    log "running pid=$(cat "$BASE/run/mysql.pid") port=$PORT datadir=$BASE/data"
  else
    log "not running"
    exit 1
  fi
}

cmd_stop() {
  local pidf="$BASE/run/mysql.pid" pid=""
  [ -f "$pidf" ] && pid="$(cat "$pidf" 2>/dev/null)"
  if [ -n "$pid" ] && kill -0 "$pid" 2>/dev/null; then
    kill "$pid" 2>/dev/null || true
    local i
    for i in $(seq 1 20); do
      kill -0 "$pid" 2>/dev/null || break
      sleep 1
    done
    log "已停止"
  else
    log "未在运行"
  fi
}

cmd_nuke() {
  cmd_stop
  rm -rf "$BASE/data" "$BASE/run"
  log "数据目录已删除（保留下载的二进制；彻底清理可直接 rm -rf $BASE）"
}

case "${1:-}" in
  prepare) cmd_prepare ;;
  run)     cmd_run ;;
  status)  cmd_status ;;
  stop)    cmd_stop ;;
  nuke)    cmd_nuke ;;
  *)
    sed -n '2,20p' "$0" | sed 's/^# \{0,1\}//'
    exit 1 ;;
esac