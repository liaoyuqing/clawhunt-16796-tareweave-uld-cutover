#!/usr/bin/env bash
# Shared helpers for TareWeave acceptance gates (run from Git Bash on Windows).
set -uo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"
dc() { docker compose -f "$ROOT/environment/docker-compose.yaml" "$@"; }

build_images() {
  dc build app legacy >/dev/null 2>&1 || { echo "BUILD_FAILED app/legacy"; return 1; }
  dc build grader >/dev/null 2>&1 || { echo "BUILD_FAILED grader"; return 1; }
  return 0
}

start_stack() {
  dc up -d --wait --wait-timeout 300 app legacy >/dev/null 2>&1 || { echo "UP_FAILED"; dc ps; return 1; }
  return 0
}

stop_stack() {
  dc down -v --remove-orphans >/dev/null 2>&1 || true
}

reset_db() {
  dc exec -T app bash bin/db_reset.sh >/dev/null 2>&1 || { echo "DB_RESET_FAILED"; return 1; }
  return 0
}

reset_legacy() {
  dc exec -T mysql sh -c 'mysql -uroot legacy_cargo -e "DELETE FROM legacy_ledger WHERE id >= 900; UPDATE legacy_bookings SET received_pieces = 0;"' >/dev/null 2>&1 || true
}

wait_services() {
  dc exec -T app bash bin/services.sh wait >/dev/null 2>&1
}

run_grader() {
  dc run --rm -T --no-deps grader python3 grade.py "$@"
}

install_reference() {
  local tmp
  tmp="$(mktemp -d)"
  cp -R "$ROOT/environment/app/src/." "$tmp/"
  (cd "$tmp" && patch -p1 --batch --forward -i "$ROOT/solution/reference.patch" >/dev/null) || { rm -rf "$tmp"; echo "PATCH_FAILED"; return 1; }
  local cid
  cid="$(dc ps -q app)"
  # Windows Docker CLI copies a directory *into* the destination under its own name when
  # given "/.", so stream a tar archive instead (exec workdir is /app; src = /app/src).
  # Remove prior Go sources first so leftovers from a trial/mutant cannot stay in package api.
  dc exec -T app sh -c 'rm -f src/internal/api/*.go' >/dev/null 2>&1 || true
  tar -C "$tmp" -cf - . | dc exec -T app tar -C src -xf - >/dev/null || { rm -rf "$tmp"; echo "COPY_FAILED"; return 1; }
  rm -rf "$tmp"
  dc exec -T app bash bin/services.sh rebuild >/dev/null 2>&1 || { echo "REBUILD_FAILED"; return 1; }
  return 0
}

grade_two_phases() {
  # $1 = output directory, $2 = label
  local out="$1" label="$2"
  reset_db || return 1
  reset_legacy
  run_grader --phase main > "$out/${label}_main.json" 2> "$out/${label}_main.log"
  local main_exit=$?
  dc restart app >/dev/null 2>&1
  wait_services || { echo "RESTART_FAILED"; return 1; }
  run_grader --phase restart > "$out/${label}_restart.json" 2> "$out/${label}_restart.log"
  local restart_exit=$?
  python "$ROOT/tools/combine_grade.py" "$label" "$out/${label}_main.json" "$out/${label}_restart.json" "$out/${label}.json" >/dev/null
  local comb=$?
  echo "GRADE ${label} passed=$(python -c "import json,sys; d=json.load(open(sys.argv[1])); print('%d/%d' % (d['passed'], d['total']))" "$out/${label}.json" 2>/dev/null || echo '?') main_exit=$main_exit restart_exit=$restart_exit combine_exit=$comb"
  return 0
}
