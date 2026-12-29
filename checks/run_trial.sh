#!/usr/bin/env bash
# Grade the clean-room trial source (sibling directory trial-clean/app-src) and record the score.
set -uo pipefail
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"
OUT="$ROOT/evidence/ac5"
mkdir -p "$OUT"
TRIAL_SRC="${TRIAL_SRC:-$ROOT/evidence/ac5/cleanroom/app-src}"
if [ ! -d "$TRIAL_SRC" ]; then echo "TRIAL_GRADE_FAILED no trial source at $TRIAL_SRC"; exit 1; fi
# Do not require a healthy app first: a previous trial build may have left it broken.
if ! dc up -d --wait --wait-timeout 300 postgres mysql legacy >/dev/null 2>&1; then echo "TRIAL_GRADE_FAILED up databases"; exit 1; fi
dc up -d app >/dev/null 2>&1 || true
cid="$(dc ps -q app)"
if [ -z "$cid" ]; then echo "TRIAL_GRADE_FAILED no app container"; exit 1; fi
# Trial source replaces the package, so remove reference files first (no util.go leftovers).
dc exec -T app sh -c 'rm -f src/internal/api/*.go' >/dev/null 2>&1 || true
tar -C "$TRIAL_SRC" -cf - . | dc exec -T app tar -C src -xf - >/dev/null
if ! dc exec -T app bash bin/services.sh rebuild > "$OUT/trial_build.log" 2>&1; then echo "TRIAL_GRADE_FAILED build (trial source does not compile or start)"; exit 2; fi
grade_two_phases "$OUT" trial
cp "$OUT/trial.json" "$OUT/trial_grade.json"
python - "$OUT/trial_grade.json" <<'PY'
import json, sys
d = json.load(open(sys.argv[1], encoding='utf-8'))
print('TRIAL_GRADE passed=%d/%d' % (d['passed'], d['total']))
PY
install_reference >/dev/null 2>&1 || true
exit 0
