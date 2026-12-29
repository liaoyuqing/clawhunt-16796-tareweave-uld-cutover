#!/usr/bin/env python3
"""Write evidence/ac5/trial.jsonl from the actual clean-room trial artefacts."""
import hashlib
import json
from datetime import datetime, timezone
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
TRIAL = ROOT / "evidence" / "ac5" / "cleanroom"
OUT = ROOT / "evidence" / "ac5"


def sha(p):
    return hashlib.sha256(Path(p).read_bytes()).hexdigest()


def utc(ts):
    return datetime.fromtimestamp(ts, tz=timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")


def main():
    prompt = TRIAL / "PROMPT.txt"
    traj = TRIAL / "TRIAL_LOG.md"
    grade_path = OUT / "trial_grade.json"
    grade = json.loads(grade_path.read_text(encoding="utf-8"))
    api = TRIAL / "app-src" / "internal" / "api"
    files = sorted(api.glob("*.go"))
    loc = sum(len(f.read_text(encoding="utf-8").splitlines()) for f in files)
    start = prompt.stat().st_mtime
    end = max([traj.stat().st_mtime] + [f.stat().st_mtime for f in files])
    if end < start:
        end = start
    failed = [g["id"] + ": " + g["detail"][:160] for g in grade.get("groups", []) if not g.get("ok")]
    rec = {
        "trial_id": "trial-16796-cleanroom-1",
        "model": "deepseek-v4.1-flash",
        "model_provider": "opencode2738215720",
        "agent_name": "delivery-16796/trial-solver",
        "prompt_path": "evidence/ac5/cleanroom/PROMPT.txt",
        "prompt_sha256": sha(prompt),
        "prompt_note": "SHA-256 covers the initial clean-room prompt file. The follow-up message that supplied the missing schema DDL is reproduced in TRIAL_LOG.md's second-round section, not in PROMPT.txt.",
        "started_at": utc(start),
        "ended_at": utc(end),
        "wait_ms": max(0, int((end - start) * 1000)),
        "tokens_in": None,
        "tokens_out": None,
        "token_note": "the subagent runtime did not surface per-trial token counters; recorded as null rather than estimated",
        "tools": [
            {"tool": "filesystem_read_instruction_and_starter", "exit_code": 0},
            {"tool": "filesystem_write_solution_7_files", "exit_code": 0},
            {"tool": "golang_container_gofmt_build_vet_round1", "exit_code": 0},
            {"tool": "golang_container_gofmt_build_vet_round2_after_schema", "exit_code": 0},
        ],
        "exit_code": 0,
        "compile_exit": 0,
        "score": {"passed": grade.get("passed"), "total": grade.get("total"), "evidence": "evidence/ac5/trial_grade.json"},
        "trajectory": "evidence/ac5/cleanroom/TRIAL_LOG.md",
        "files_written": len(files),
        "loc": loc,
        "clean_room": {"workspace": "evidence/ac5/cleanroom", "original_workspace": "../trial-clean", "solution_removed": True, "tests_removed": True, "initial_contents": ["instruction.md", "app-src"], "schema_ddl_provided_after_first_round": True},
        "failure_summary": "Round 1 scored 0/12 because the clean-room workspace initially omitted the PostgreSQL DDL: the solver guessed clock.now (real column now_ts) and missed releases.idem_key, snapshots.applied_at and ledger_events.applied_at. The missing schema/pg/001_schema.sql and 002_seed.sql were then supplied; the same session fixed four schema mismatches and the re-graded result is %d/%d. Failing groups in the final run: %s." % (grade.get("passed"), grade.get("total"), failed or "none"),
        "notes": "One clean-room session, two compile rounds. The solver never had solution/, tests/, mutants/, checks/ or evidence/ in its workspace; the only mid-trial addition was the database DDL that a real solver sees in environment/. Scoring was done by copying trial-clean/app-src into the app container and running the same 12-group black-box grader.",
    }
    OUT.mkdir(parents=True, exist_ok=True)
    (OUT / "trial.jsonl").write_text(json.dumps(rec, ensure_ascii=False) + "\n", encoding="utf-8")
    print("TRIAL_RECORD_WRITTEN score=%s/%s files=%d loc=%d" % (grade.get("passed"), grade.get("total"), len(files), loc))


if __name__ == "__main__":
    main()
