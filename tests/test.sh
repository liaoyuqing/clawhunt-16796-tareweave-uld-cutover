#!/usr/bin/env bash
# Harbor verifier entrypoint: run the black-box grader against the current app image.
# It resets the databases, runs the main and restart phases and returns non-zero unless
# all twelve groups pass. Writes only to a temporary directory unless TW_GRADE_OUT is set.
set -uo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
source "$ROOT/checks/lib.sh"
OUT="${TW_GRADE_OUT:-$(mktemp -d)}"
mkdir -p "$OUT"
if ! dc build grader >/dev/null 2>&1; then echo "VERIFY_FAILED grader build"; exit 1; fi
if ! dc up -d --wait --wait-timeout 300 app legacy >/dev/null 2>&1; then echo "VERIFY_FAILED up"; exit 1; fi
reset_db || { echo "VERIFY_FAILED db reset"; exit 1; }
reset_legacy
wait_services || { echo "VERIFY_FAILED services"; exit 1; }
grade_two_phases "$OUT" harbor
python - "$OUT/harbor.json" <<'PY'
import json, sys
d = json.load(open(sys.argv[1], encoding="utf-8"))
print("VERIFY %d/%d" % (d["passed"], d["total"]))
sys.exit(0 if d["passed"] == d["total"] and d["total"] == 12 else 1)
PY
