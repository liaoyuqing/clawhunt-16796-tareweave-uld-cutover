#!/usr/bin/env python3
"""Build plan/checkpoints.jsonl from finished artifacts and real gate exit codes."""
import hashlib
import json
import os
import sys
from datetime import datetime, timezone
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent

# Artifact per milestone. Timestamps come from the file system (creation time -> last
# write time); wait_ms is that wall-clock span and includes build/tool waits.
NODES = [
    ("M0", "Contract and locked seed", [], "environment/fixtures/seed_manifest.json"),
    ("M1", "Legacy defect baseline", ["M0"], "evidence/ac6/legacy_baseline.json"),
    ("M2A", "Accept and plan core", ["M1"], "solution/reference/src/internal/api/plan.go"),
    ("M2B", "Legacy bridge and cutover", ["M1"], "solution/reference/src/internal/api/bridge.go"),
    ("M3A", "Black-box grader", ["M2A", "M2B"], "evidence/ac2/grades.json"),
    ("M3B", "Mutation gate", ["M2A", "M2B"], "evidence/ac3/summary.json"),
    ("M4", "Model trial and anti-cheat audit", ["M3A", "M3B"], "evidence/ac5/summary.json"),
    ("M5", "Cold start, licence and package", ["M3B", "M4"], "evidence/ac1/repro.json"),
]


def utc(ts):
    return datetime.fromtimestamp(ts, tz=timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")


def canonical_bytes(data):
    """Hash text artefacts in their repository (LF) form; keep binary files as-is.

    A Windows checkout has CRLF on disk while a fresh clone (core.autocrlf=false)
    has LF. Both must produce the same checkpoint digest, so UTF-8 text is
    normalised CRLF -> LF before hashing. Files containing NUL or invalid UTF-8
    are treated as binary and hashed unchanged.
    """
    if b"\x00" in data:
        return data
    try:
        data.decode("utf-8")
    except UnicodeDecodeError:
        return data
    return data.replace(b"\r\n", b"\n")


def main():
    results = {}
    rp = ROOT / "plan" / "node_results.json"
    if rp.exists():
        results = json.loads(rp.read_text(encoding="utf-8"))
    out = []
    for node, title, deps, rel in NODES:
        p = ROOT / rel
        if not p.exists():
            print("MISSING_ARTIFACT %s %s" % (node, rel))
            return 1
        raw = p.read_bytes()
        st = p.stat()
        started, ended = st.st_ctime, st.st_mtime
        if ended < started:
            started, ended = ended, started
        exit_code = results.get(node, {}).get("exit_code")
        if exit_code is None:
            print("MISSING_EXIT_CODE %s (write plan/node_results.json)" % node)
            return 1
        out.append({
            "node": node, "title": title, "deps": deps, "artifact": rel,
            "sha256": hashlib.sha256(canonical_bytes(raw)).hexdigest(),
            "started_at": utc(started), "ended_at": utc(ended),
            "wait_ms": max(0, int((ended - started) * 1000)),
            "tokens_in": None, "tokens_out": None,
            "token_note": "runtime did not surface per-milestone token counts; recorded as null rather than estimated",
            "exit_code": exit_code,
        })
    dest = ROOT / "plan" / "checkpoints.jsonl"
    dest.write_text("\n".join(json.dumps(x, ensure_ascii=False) for x in out) + "\n", encoding="utf-8")
    print("CHECKPOINTS_WRITTEN %d" % len(out))
    return 0


if __name__ == "__main__":
    sys.exit(main())
