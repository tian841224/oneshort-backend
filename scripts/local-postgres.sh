#!/usr/bin/env bash
# 用途：沒有 Docker 時，用本機 PostgreSQL 執行檔在 .tmp/pg 啟動一台開發／測試用資料庫。
# 有 Docker 時可改用：docker compose -f deploy/compose.local.yaml up -d
#
# 用法：scripts/local-postgres.sh start|stop|status
# 連線：postgres://oneshort:oneshort@localhost:54329/oneshort?sslmode=disable
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
DATA="$ROOT/.tmp/pg/data"
LOG="$ROOT/.tmp/pg/postgres.log"
PORT="${ONESHORT_PG_PORT:-54329}"

# 找出 PostgreSQL 執行檔所在目錄
find_bin() {
  if command -v pg_ctl >/dev/null 2>&1; then
    dirname "$(command -v pg_ctl)"
    return
  fi
  for d in /usr/lib/postgresql/*/bin; do
    if [ -x "$d/pg_ctl" ]; then
      echo "$d"
      return
    fi
  done
  echo "找不到 pg_ctl，請安裝 PostgreSQL 16 以上或改用 Docker" >&2
  exit 1
}

BIN="$(find_bin)"

as_pg() {
  # PostgreSQL 不允許以 root 執行；root 時改用 postgres 使用者
  if [ "$(id -u)" = "0" ]; then
    su postgres -s /bin/bash -c "$*"
  else
    bash -c "$*"
  fi
}

# 第一次執行會初始化資料目錄，之後啟動資料庫並確保 oneshort 資料庫存在
start() {
  mkdir -p "$(dirname "$DATA")"
  if [ "$(id -u)" = "0" ]; then chown -R postgres "$ROOT/.tmp/pg"; fi
  if [ ! -s "$DATA/PG_VERSION" ]; then
    as_pg "'$BIN/initdb' -D '$DATA' -U oneshort --auth=trust --encoding=UTF8 --locale=C.UTF-8 >/dev/null"
  fi
  if as_pg "'$BIN/pg_ctl' -D '$DATA' status" >/dev/null 2>&1; then
    echo "PostgreSQL 已在執行（port $PORT）"
    return
  fi
  as_pg "'$BIN/pg_ctl' -D '$DATA' -l '$LOG' -o '-p $PORT -k /tmp -c listen_addresses=localhost' -w start" >/dev/null
  as_pg "'$BIN/psql' -h localhost -p $PORT -U oneshort -d postgres -tAc \"SELECT 1 FROM pg_database WHERE datname='oneshort'\"" | grep -q 1 \
    || as_pg "'$BIN/createdb' -h localhost -p $PORT -U oneshort oneshort"
  echo "PostgreSQL 已啟動：postgres://oneshort:oneshort@localhost:$PORT/oneshort?sslmode=disable"
}

stop() {
  as_pg "'$BIN/pg_ctl' -D '$DATA' -m fast stop" >/dev/null 2>&1 || true
  echo "PostgreSQL 已停止"
}

case "${1:-}" in
  start) start ;;
  stop) stop ;;
  status) as_pg "'$BIN/pg_ctl' -D '$DATA' status" || true ;;
  *) echo "用法：$0 start|stop|status" >&2; exit 2 ;;
esac
