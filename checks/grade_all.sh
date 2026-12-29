#!/usr/bin/env bash
# AC2 gate: reference solution must pass 12/12, the empty starter must fail 0/12.
set -uo pipefail
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"
OUT="$ROOT/evidence/ac2"
mkdir -p "$OUT"

if ! build_images; then echo "GRADE_FAILED build"; exit 1; fi

# ---- reference run on a clean volume ----
stop_stack
if ! start_stack; then echo "GRADE_FAILED up"; exit 1; fi
if ! install_reference; then echo "GRADE_FAILED reference install"; exit 1; fi
grade_two_phases "$OUT" ref

# ---- empty submission: fresh container from the unpatched image ----
stop_stack
if ! start_stack; then echo "GRADE_FAILED empty up"; exit 1; fi
grade_two_phases "$OUT" empty

python - "$OUT" <<'PY'
import json, sys, pathlib
out = pathlib.Path(sys.argv[1])
ref = json.loads((out / "ref.json").read_text(encoding="utf-8"))
empty = json.loads((out / "empty.json").read_text(encoding="utf-8"))
summary = {"ref": {"passed": ref["passed"], "total": ref["total"]}, "empty": {"passed": empty["passed"], "total": empty["total"]},
           "groups": {"ref": ref["groups"], "empty": empty["groups"]}}
(out / "grades.json").write_text(json.dumps(summary, indent=2, ensure_ascii=False) + "\n", encoding="utf-8")
print("GRADE ref=%d/%d empty=%d/%d" % (ref["passed"], ref["total"], empty["passed"], empty["total"]))
ok = ref["passed"] == 12 and ref["total"] == 12 and empty["passed"] == 0 and empty["total"] == 12
sys.exit(0 if ok else 1)
PY
rc=$?
if [ $rc -ne 0 ]; then echo "GRADE_FAILED"; fi
exit $rc
