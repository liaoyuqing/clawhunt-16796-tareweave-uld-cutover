#!/usr/bin/env bash
# AC1 gate: three full cold starts (volumes removed), non-root uid, internal network, locked fixtures.
set -uo pipefail
source "$(dirname "${BASH_SOURCE[0]}")/../checks/lib.sh"
OUT="$ROOT/evidence/ac1"
mkdir -p "$OUT"
RUNS="$OUT/repro_runs.jsonl"
: > "$RUNS"

if ! build_images; then echo "ENV_FAILED build"; exit 1; fi
FIXTURE_LINE="$(python "$ROOT/tools/fixture_digest.py")"
FIXTURE_RC=$?
echo "$FIXTURE_LINE" > "$OUT/fixture_digest.log"
if [ $FIXTURE_RC -ne 0 ]; then echo "ENV_FAILED fixture"; exit 1; fi
FIXTURE_DIGEST="$(echo "$FIXTURE_LINE" | sed -n 's/.*digest=\([0-9a-f]*\).*/\1/p')"

for i in 1 2 3; do
  stop_stack
  dc up -d --wait --wait-timeout 300 app legacy > "$OUT/compose_up_run${i}.log" 2>&1
  up_exit=$?
  uid="none"
  internal="unknown"
  probe_exit=1
  probe_ok=false
  if [ $up_exit -eq 0 ]; then
    uid="$(dc exec -T app id -u 2>/dev/null | tr -d '\r\n')"
    internal="$(docker network inspect tareweave_cargonet --format '{{.Internal}}' 2>/dev/null || echo unknown)"
    dc run --rm -T --no-deps grader python3 probe_once.py > "$OUT/probe_run${i}.json" 2> "$OUT/probe_run${i}.err"
    probe_exit=$?
    if [ $probe_exit -eq 0 ]; then probe_ok=true; fi
  fi
  printf '{"run": %d, "up_exit": %d, "probe_exit": %d, "uid": "%s", "network_internal": %s, "fixture_digest": "%s", "probe_ok": %s}\n' \
    "$i" "$up_exit" "$probe_exit" "$uid" "$internal" "$FIXTURE_DIGEST" "$probe_ok" >> "$RUNS"
  echo "cold run $i: up_exit=$up_exit probe_exit=$probe_exit uid=$uid internal=$internal"
done

python - "$OUT" <<'PY'
import json, pathlib, sys
out = pathlib.Path(sys.argv[1])
runs = [json.loads(line) for line in (out / "repro_runs.jsonl").read_text(encoding="utf-8").splitlines() if line.strip()]
digests = {r["fixture_digest"] for r in runs}
ok = (len(runs) == 3 and all(r["up_exit"] == 0 and r["probe_exit"] == 0 and r["uid"] == "10001" and r["network_internal"] is True and r["fixture_digest"] for r in runs) and len(digests) == 1)
repro = {"ok": ok, "cold_runs": len(runs), "fixture_digest": runs[0]["fixture_digest"] if runs else "", "runs": runs}
(out / "repro.json").write_text(json.dumps(repro, indent=2) + "\n", encoding="utf-8")
if ok:
    print("ENV_OK cold=3 fixture_sha=locked")
    sys.exit(0)
print("ENV_FAILED")
sys.exit(1)
PY
