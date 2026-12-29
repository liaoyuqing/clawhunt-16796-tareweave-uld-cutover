#!/usr/bin/env python3
"""AC4 gate: 8 milestones, 8 valid checkpoints, immutable artifact digests, acyclic graph."""
import hashlib
import json
import re
import sys
from collections import defaultdict, deque
from datetime import datetime
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
EXPECTED = ["M0", "M1", "M2A", "M2B", "M3A", "M3B", "M4", "M5"]
REQUIRED = ["node", "title", "deps", "artifact", "sha256", "started_at", "ended_at", "wait_ms",
            "tokens_in", "tokens_out", "token_note", "exit_code"]


def parse_ts(value):
    return datetime.strptime(value, "%Y-%m-%dT%H:%M:%SZ")


def canonical_bytes(data):
    """Repository-form digest: normalise UTF-8 text CRLF -> LF, keep binary raw.

    Checkpoints were generated from a Windows work tree in some cases and are
    verified from a fresh LF clone in others; a filesystem-newline difference
    must not look like an edited artefact.
    """
    if b"\x00" in data:
        return data
    try:
        data.decode("utf-8")
    except UnicodeDecodeError:
        return data
    return data.replace(b"\r\n", b"\n")


def main():
    problems = []
    cp_path = ROOT / "plan" / "checkpoints.jsonl"
    if not cp_path.exists():
        print("PLAN_FAILED missing checkpoints.jsonl")
        return 1
    entries = []
    for lineno, line in enumerate(cp_path.read_text(encoding="utf-8").splitlines(), 1):
        if not line.strip():
            continue
        try:
            entries.append(json.loads(line))
        except ValueError as exc:
            problems.append("line %d is not JSON: %s" % (lineno, exc))
    nodes = [e.get("node") for e in entries]
    if nodes != EXPECTED:
        problems.append("checkpoint nodes are %r, expected %r" % (nodes, EXPECTED))
    checks_ok = 0
    edges = set()
    for e in entries:
        node = e.get("node", "?")
        missing = [k for k in REQUIRED if k not in e]
        if missing:
            problems.append("%s missing fields %r" % (node, missing))
            continue
        art = ROOT / e["artifact"]
        if not art.is_file():
            problems.append("%s artifact missing: %s" % (node, e["artifact"]))
        else:
            actual = hashlib.sha256(canonical_bytes(art.read_bytes())).hexdigest()
            if actual != e["sha256"]:
                problems.append("%s artifact digest changed: %s" % (node, e["artifact"]))
        try:
            start, end = parse_ts(e["started_at"]), parse_ts(e["ended_at"])
            if end < start:
                problems.append("%s ended before it started" % node)
        except Exception as exc:  # noqa: BLE001
            problems.append("%s bad timestamp: %s" % (node, exc))
        if not isinstance(e["wait_ms"], int) or e["wait_ms"] < 0:
            problems.append("%s wait_ms must be a non-negative integer" % node)
        if not isinstance(e["exit_code"], int):
            problems.append("%s exit_code must be an integer" % node)
        for tk in ("tokens_in", "tokens_out"):
            if e[tk] is None and not e.get("token_note"):
                problems.append("%s %s is null without token_note" % (node, tk))
        for dep in e["deps"]:
            if dep not in EXPECTED:
                problems.append("%s depends on unknown node %s" % (node, dep))
            if dep == node:
                problems.append("%s depends on itself" % node)
            edges.add((dep, node))
        if not missing and art.is_file() and actual == e["sha256"]:
            checks_ok += 1

    # parse plan/deps.mmd for nodes and edges
    dep_path = ROOT / "plan" / "deps.mmd"
    mmd_edges = set()
    mmd_nodes = set()
    if dep_path.is_file():
        for line in dep_path.read_text(encoding="utf-8").splitlines():
            m = re.match(r"^\s*([A-Za-z0-9_]+)\s*(?:\[[^\]]*\])?\s*-->\s*([A-Za-z0-9_]+)", line)
            if m:
                mmd_edges.add((m.group(1), m.group(2)))
                mmd_nodes.update([m.group(1), m.group(2)])
    else:
        problems.append("plan/deps.mmd is missing")
    if mmd_nodes != set(EXPECTED):
        problems.append("deps.mmd nodes are %r" % sorted(mmd_nodes))
    if mmd_edges != edges:
        problems.append("deps.mmd edges differ from checkpoint deps: mmd=%r checkpoints=%r" % (sorted(mmd_edges), sorted(edges)))

    # cycle detection (Kahn)
    indeg = {n: 0 for n in EXPECTED}
    adj = defaultdict(list)
    for a, b in edges:
        if a in indeg and b in indeg:
            adj[a].append(b)
            indeg[b] += 1
    q = deque([n for n in EXPECTED if indeg[n] == 0])
    seen = 0
    while q:
        n = q.popleft()
        seen += 1
        for nxt in adj[n]:
            indeg[nxt] -= 1
            if indeg[nxt] == 0:
                q.append(nxt)
    cycles = len(EXPECTED) - seen
    if cycles:
        problems.append("dependency graph has %d node(s) in cycles" % cycles)

    breakdown = ROOT / "plan" / "breakdown.md"
    if breakdown.is_file():
        text = breakdown.read_text(encoding="utf-8")
        for n in EXPECTED:
            if ("| " + n + " |") not in text:
                problems.append("breakdown.md has no row for %s" % n)
    else:
        problems.append("plan/breakdown.md is missing")

    ok = not problems and len(entries) == 8 and checks_ok == 8 and cycles == 0
    record = {"ok": ok, "nodes": len(EXPECTED), "checkpoints": len(entries), "checkpoints_ok": checks_ok,
              "cycles": cycles, "edges": sorted(list(e) for e in edges), "problems": problems}
    out = ROOT / "evidence" / "ac4"
    out.mkdir(parents=True, exist_ok=True)
    (out / "plan.json").write_text(json.dumps(record, indent=2) + "\n", encoding="utf-8")
    for p in problems:
        print("PLAN_PROBLEM " + p)
    if ok:
        print("PLAN_OK nodes=8 checkpoints=8/8 cycles=0")
        return 0
    print("PLAN_FAILED")
    return 1


if __name__ == "__main__":
    sys.exit(main())
