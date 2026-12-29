#!/usr/bin/env bash
# AC3 gate: inject each of the 32 single-point semantic mutants into the reference,
# rebuild, run the grader and require every mutant to be killed.
set -uo pipefail
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"
OUT="$ROOT/evidence/ac3"
mkdir -p "$OUT"
MATRIX="$OUT/kill-matrix.jsonl"
: > "$MATRIX"
TIMEOUT_MS=${TW_MUTANT_TIMEOUT:-900}

if ! dc up -d --wait --wait-timeout 300 app legacy >/dev/null 2>&1; then echo "MUTATION_FAILED up"; exit 1; fi
if ! install_reference; then echo "MUTATION_FAILED reference install"; exit 1; fi

IDS=$(python - "$ROOT/mutants/specs.json" <<'PY'
import json, sys
d = json.load(open(sys.argv[1], encoding="utf-8"))
print(' '.join(m['id'] for m in d['mutants']))
PY
)

run_one() {
  local mid="$1"
  local group title expected_phase
  IFS=$'\t' read -r group title <<< "$(python - "$ROOT/mutants/specs.json" "$mid" <<'PY'
import json, sys
d = json.load(open(sys.argv[1], encoding='utf-8'))
m = next(x for x in d['mutants'] if x['id'] == sys.argv[2])
print(m['group'] + '\t' + m['title'])
PY
)"
  local started; started=$(date +%s%3N 2>/dev/null || echo 0)
  local tmp; tmp="$(mktemp -d)"
  cp -R "$ROOT/solution/reference/src/." "$tmp/"
  if ! (cd "$tmp" && /usr/bin/patch -p1 --batch --forward -i "$ROOT/mutants/${mid}.patch" > "$OUT/${mid}_patch.log" 2>&1); then
    rm -rf "$tmp"
    python - "$MATRIX" "$mid" "$group" "$title" 1 0 0 0 apply_fail <<'PY'
import json, sys
path, mid, group, title, valid, killed, timeout, build_exit, note = sys.argv[1:]
with open(path, 'a', encoding='utf-8') as fh:
    fh.write(json.dumps({'mutant': mid, 'group': group, 'title': title, 'valid': bool(int(valid)), 'killed': bool(int(killed)), 'timeout': bool(int(timeout)), 'build_exit': int(build_exit), 'failed_groups': [], 'killed_by': [], 'note': note}) + '\n')
PY
    return
  fi
  local cid; cid="$(dc ps -q app)"
  # stream tar: Windows docker cp of "/." would create /app/src/<tmpname> instead of merging
  if ! tar -C "$tmp" -cf - . | dc exec -T app tar -C src -xf - >/dev/null 2>&1; then
    rm -rf "$tmp"; echo "mutant $mid COPY_FAILED"; return
  fi
  rm -rf "$tmp"
  local build_exit=0
  dc exec -T app bash bin/services.sh rebuild > "$OUT/${mid}_build.log" 2>&1 || build_exit=$?
  local valid=1
  if [ $build_exit -ne 0 ]; then valid=0; fi
  local timeout_flag=0 grade_exit=0
  local failed_json='[]' restart_failed='[]'
  if [ $valid -eq 1 ]; then
    reset_db || true
    reset_legacy
    timeout $((TIMEOUT_MS)) docker compose -f "$ROOT/environment/docker-compose.yaml" run --rm -T --no-deps grader python3 grade.py --phase main > "$OUT/${mid}_main.json" 2> "$OUT/${mid}_main.err" || grade_exit=$?
    if [ $grade_exit -eq 124 ]; then timeout_flag=1; fi
    if [ -s "$OUT/${mid}_main.json" ]; then
      failed_json=$(python - "$OUT/${mid}_main.json" <<'PY'
import json, sys
try:
    d = json.load(open(sys.argv[1], encoding='utf-8'))
    print(json.dumps([g['id'] for g in d.get('groups', []) if not g.get('ok')]))
except Exception:
    print('[]')
PY
)
    fi
    if [ "$mid" = "M32" ]; then
      dc restart app >/dev/null 2>&1 || true
      wait_services || true
      timeout $((TIMEOUT_MS)) docker compose -f "$ROOT/environment/docker-compose.yaml" run --rm -T --no-deps grader python3 grade.py --phase restart > "$OUT/${mid}_restart.json" 2> "$OUT/${mid}_restart.err" || true
      if [ -s "$OUT/${mid}_restart.json" ]; then
        restart_failed=$(python - "$OUT/${mid}_restart.json" <<'PY'
import json, sys
try:
    d = json.load(open(sys.argv[1], encoding='utf-8'))
    print(json.dumps([g['id'] for g in d.get('groups', []) if not g.get('ok')]))
except Exception:
    print('[]')
PY
)
      fi
    fi
  fi
  local ended; ended=$(date +%s%3N 2>/dev/null || echo 0)
  python - "$MATRIX" "$mid" "$group" "$title" "$valid" "$grade_exit" "$timeout_flag" "$build_exit" "$failed_json" "$restart_failed" "$started" "$ended" <<'PY'
import json, sys
path, mid, group, title, valid, grade_exit, timeout, build_exit, failed, restart_failed, started, ended = sys.argv[1:]
failed = json.loads(failed) if failed else []
restart_failed = json.loads(restart_failed) if restart_failed else []
all_failed = sorted(set(failed) | set(restart_failed))
killed = bool(int(valid)) and len(all_failed) > 0
note = '' if killed else ('build failed' if not int(valid) else 'no failing group')
rec = {'mutant': mid, 'group': group, 'title': title, 'valid': bool(int(valid)), 'killed': killed,
       'timeout': bool(int(timeout)), 'build_exit': int(build_exit), 'grade_exit': int(grade_exit),
       'failed_groups': failed, 'restart_failed_groups': restart_failed, 'killed_by': all_failed,
       'expected_killed': group in all_failed, 'elapsed_ms': max(0, int(ended or 0) - int(started or 0)), 'note': note}
with open(path, 'a', encoding='utf-8') as fh:
    fh.write(json.dumps(rec, ensure_ascii=False) + '\n')
PY
  echo "mutant $mid target=$group valid=$valid build=$build_exit grade=$grade_exit failed=$failed_json restart=$restart_failed"
}

for mid in $IDS; do
  run_one "$mid"
done

# restore the reference source and binaries for any follow-up run
install_reference >/dev/null 2>&1 || true

python - "$MATRIX" "$OUT/summary.json" <<'PY'
import json, sys
rows = [json.loads(l) for l in open(sys.argv[1], encoding='utf-8') if l.strip()]
valid = sum(1 for r in rows if r['valid'])
killed = sum(1 for r in rows if r['valid'] and r['killed'])
survived = sum(1 for r in rows if r['valid'] and not r['killed'])
timeout = sum(1 for r in rows if r['timeout'])
mapped = sum(1 for r in rows if r.get('expected_killed'))
ok = len(rows) == 32 and valid == 32 and killed == 32 and survived == 0 and timeout == 0
summary = {'ok': ok, 'total': len(rows), 'valid': valid, 'killed': killed, 'survived': survived,
           'timeout': timeout, 'mapped_to_expected_group': mapped, 'exit_code': 0 if ok else 1,
           'mutants': rows}
open(sys.argv[2], 'w', encoding='utf-8').write(json.dumps(summary, indent=2, ensure_ascii=False) + '\n')
print('MUTANTS valid=%d killed=%d survived=%d timeout=%d' % (valid, killed, survived, timeout))
print('MUTANTS mapped=%d/32' % mapped)
sys.exit(0 if ok else 1)
PY
rc=$?
if [ $rc -ne 0 ]; then echo "MUTATION_FAILED"; fi
exit $rc
