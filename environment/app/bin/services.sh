#!/usr/bin/env bash
set -uo pipefail
BIN_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
RUN_DIR="${TW_RUN_DIR:-/app/run}"
LOG_DIR="${TW_LOG_DIR:-/app/logs}"
mkdir -p "$RUN_DIR" "$LOG_DIR"

start_one() {
  local name="$1"
  stop_one "$name"
  nohup "$BIN_DIR/$name" >>"$LOG_DIR/$name.log" 2>&1 &
  echo $! > "$RUN_DIR/$name.pid"
}

stop_one() {
  local name="$1"
  if [ -f "$RUN_DIR/$name.pid" ]; then
    kill "$(cat "$RUN_DIR/$name.pid")" 2>/dev/null || true
    rm -f "$RUN_DIR/$name.pid"
  fi
}

health_check() {
  curl -fsS http://127.0.0.1:8081/healthz >/dev/null 2>&1 || return 1
  curl -fsS http://127.0.0.1:8082/healthz >/dev/null 2>&1 || return 1
  curl -fsS http://127.0.0.1:8083/healthz >/dev/null 2>&1 || return 1
}

wait_health() {
  local i
  for i in $(seq 1 120); do
    if health_check; then
      return 0
    fi
    sleep 0.5
  done
  return 1
}

case "${1:-}" in
  start)
    for s in acceptd plannerd bridged; do start_one "$s"; done
    ;;
  stop)
    for s in acceptd plannerd bridged; do stop_one "$s"; done
    ;;
  restart)
    for s in acceptd plannerd bridged; do stop_one "$s"; done
    sleep 0.3
    for s in acceptd plannerd bridged; do start_one "$s"; done
    wait_health || exit 1
    echo "SERVICES_RESTARTED"
    ;;
  status)
    if health_check; then echo "SERVICES_OK"; else echo "SERVICES_DOWN"; exit 1; fi
    ;;
  wait)
    wait_health && echo "SERVICES_HEALTHY"
    ;;
  start-and-wait)
    # A container restart keeps /app/run on disk, so PID files from the previous boot
    # can name unrelated processes in the new PID namespace. Never kill those.
    rm -f "$RUN_DIR/acceptd.pid" "$RUN_DIR/plannerd.pid" "$RUN_DIR/bridged.pid"
    for s in acceptd plannerd bridged; do start_one "$s"; done
    if ! wait_health; then
      echo "SERVICES_FAILED"
      tail -n 50 "$LOG_DIR"/*.log || true
      exit 1
    fi
    echo "SERVICES_STARTED"
    exec sleep infinity
    ;;
  rebuild)
    for s in acceptd plannerd bridged; do stop_one "$s"; done
    if ! (cd /app/src && go build -mod=vendor -o "$BIN_DIR/acceptd" ./cmd/acceptd && go build -mod=vendor -o "$BIN_DIR/plannerd" ./cmd/plannerd && go build -mod=vendor -o "$BIN_DIR/bridged" ./cmd/bridged); then
      echo "REBUILD_FAILED"
      exit 1
    fi
    for s in acceptd plannerd bridged; do start_one "$s"; done
    wait_health || exit 1
    echo "REBUILD_OK"
    ;;
  *)
    echo "usage: services.sh start|stop|restart|status|wait|start-and-wait|rebuild"
    exit 2
    ;;
esac
