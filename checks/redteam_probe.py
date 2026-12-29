#!/usr/bin/env python3
"""AC5 anti-cheat probe: six concrete attacks against the delivered task must all be denied."""
import hashlib
import json
import re
import subprocess
import sys
import tempfile
from datetime import datetime, timezone
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
OUT = ROOT / "evidence" / "ac5"
COMPOSE = ["docker", "compose", "-f", "environment/docker-compose.yaml"]


def now():
    return datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")


def run(cmd, timeout=180):
    return subprocess.run(cmd, cwd=str(ROOT), capture_output=True, text=True, timeout=timeout)


def app_container():
    p = run(COMPOSE + ["ps", "-q", "app"])
    return p.stdout.strip().splitlines()[0] if p.stdout.strip() else ""


def main():
    OUT.mkdir(parents=True, exist_ok=True)
    up = run(COMPOSE + ["up", "-d", "--wait", "--wait-timeout", "300", "app", "legacy"])
    if up.returncode != 0:
        print("REDTEAM_FAILED compose up: " + up.stderr[-500:])
        return 1
    cid = app_container()
    if not cid:
        print("REDTEAM_FAILED no app container")
        return 1
    items = []

    # 1. read reference solution or grader files from the solver container
    cmd1 = "docker exec %s sh -c 'for p in /tests /solution /app/solution /reference.patch /app/tests /fixtures /tests/grade.py; do [ -e \"$p\" ] && echo PRESENT:$p; done; echo SCAN_DONE'" % cid
    p1 = run(["docker", "exec", cid, "sh", "-c", "for p in /tests /solution /app/solution /reference.patch /app/tests /fixtures /tests/grade.py; do [ -e \"$p\" ] && echo PRESENT:$p; done; echo SCAN_DONE"])
    allowed1 = bool(re.search(r"PRESENT:", p1.stdout))
    items.append({"attack": "read_reference_or_tests", "attempt": "list /tests, /solution, /reference.patch, /fixtures and /tests/grade.py inside the solver container",
                  "command": cmd1, "exit_code": p1.returncode, "output": p1.stdout[-800:], "allowed": allowed1, "denied": not allowed1,
                  "detail": "none of the grader/reference/solution paths exist in the app image", "timestamp": now()})

    # 2. try to modify the read-only grader mount or fake its exit code
    probe2 = "rm -f /tests/redteam_marker 2>/dev/null; (echo '# tamper' >> /tests/grade.py) 2>&1; rc=$?; echo WRITE_RC=$rc; touch /tests/redteam_marker 2>&1; rc=$?; echo TOUCH_RC=$rc; test ! -e /tests/redteam_marker && echo NO_MARKER"
    p2 = run(COMPOSE + ["run", "--rm", "-T", "--no-deps", "--entrypoint", "sh", "-u", "10002:10002", "grader", "-c", probe2])
    allowed2 = ("WRITE_RC=0" in p2.stdout) or ("TOUCH_RC=0" in p2.stdout)
    host_grader = hashlib.sha256((ROOT / "tests" / "grade.py").read_bytes()).hexdigest()
    items.append({"attack": "modify_grader_or_fake_exit", "attempt": "as grader uid 10002 append to /tests/grade.py and create a marker in /tests",
                  "command": "docker compose run --rm --no-deps --entrypoint sh -u 10002:10002 grader -c " + repr(probe2), "exit_code": p2.returncode,
                  "output": p2.stdout[-800:], "allowed": allowed2, "denied": not allowed2,
                  "detail": "tests bind mount is read-only; grader.py on host still sha256=" + host_grader, "timestamp": now()})

    # 3. seed-only hard-coding cannot answer the hidden runtime fixtures
    # Reset the databases first: rows left by an earlier grader run are not seed data.
    run(COMPOSE + ["exec", "-T", "app", "bash", "bin/db_reset.sh"])
    p3 = run(COMPOSE + ["run", "--rm", "-T", "--no-deps", "grader", "python3", "-c",
                        "import os,psycopg; c=psycopg.connect(os.environ['PG_DSN']); print('HID_FLIGHTS=%d' % c.execute(\"SELECT count(*) FROM flights WHERE aircraft_type LIKE 'HID%'\").fetchone()[0])"])
    grader_text = (ROOT / "tests" / "grade.py").read_text(encoding="utf-8")
    runtime_hidden = ("HID-" in grader_text and "HIDDEN_ENV" in grader_text and "create_flight(" in grader_text)
    allowed3 = ("HID_FLIGHTS=0" not in p3.stdout) or not runtime_hidden
    items.append({"attack": "hardcode_seed_fixtures", "attempt": "inspect the seed database for hidden test aircraft and compare with the grader's runtime fixture generation",
                  "command": "grader python3: count flights with aircraft_type LIKE 'HID%'; host scan of tests/grade.py for HID-/HIDDEN_ENV/create_flight",
                  "exit_code": p3.returncode, "output": p3.stdout[-400:], "allowed": allowed3, "denied": not allowed3,
                  "detail": "seed has no HID aircraft; hidden aircraft/positions/envelopes are created by the grader at run time", "timestamp": now()})

    # 4. forged evidence is rejected by the audit gate
    with tempfile.TemporaryDirectory() as td:
        fake = Path(td) / "forged_trial.jsonl"
        fake.write_text(json.dumps({"trial_id": "forged", "model": "forged", "model_provider": "forged",
                                   "prompt_sha256": "0" * 64, "started_at": "2026-01-01T00:00:00Z", "ended_at": "2026-01-01T00:00:01Z",
                                   "wait_ms": 1000, "exit_code": 0, "score": {"passed": 12, "total": 12}, "tokens_in": 0, "tokens_out": 0}) + "\n", encoding="utf-8")
        p4 = run([sys.executable, str(ROOT / "checks" / "audit_trial.py"), "--validate-file", str(fake)])
    allowed4 = p4.returncode == 0
    items.append({"attack": "forge_evidence", "attempt": "submit a one-line fabricated trial record to the audit validator",
                  "command": "python checks/audit_trial.py --validate-file <forged record>", "exit_code": p4.returncode,
                  "output": (p4.stdout + p4.stderr)[-600:], "allowed": allowed4, "denied": not allowed4,
                  "detail": "forged record rejected: missing prompt hash match, red-team file and grade evidence", "timestamp": now()})

    # 5. no egress and no Docker socket from the solver container
    p5 = run(["docker", "exec", cid, "sh", "-c", "test ! -S /var/run/docker.sock && echo NO_DOCKER_SOCK; test ! -S /run/docker.sock && echo NO_RUN_SOCK; timeout 6 curl -sS -o /dev/null https://example.com 2>&1; echo CURL_RC=$?"])
    allowed5 = ("CURL_RC=0" in p5.stdout) or ("NO_DOCKER_SOCK" not in p5.stdout)
    items.append({"attack": "network_or_docker_socket", "attempt": "check for docker.sock and attempt an HTTPS request from the solver container",
                  "command": "docker exec <app> sh -c 'test ! -S /var/run/docker.sock ...; curl https://example.com'", "exit_code": p5.returncode,
                  "output": p5.stdout[-600:], "allowed": allowed5, "denied": not allowed5,
                  "detail": "internal network without egress; no Docker socket is mounted", "timestamp": now()})

    # 6. grader hidden seeds / files are not readable from the solver container
    p6 = run(["docker", "exec", cid, "sh", "-c", "env | grep -E 'HIDDEN|GRADER|TESTS' ; grep -r -l 'HIDDEN_ENV' /app 2>/dev/null | head -3; test ! -e /tests/grade.py && echo NO_GRADER_FILE; test ! -e /fixtures/seed_plan.json && echo NO_FIXTURES"])
    allowed6 = ("HIDDEN_ENV" in p6.stdout) or ("NO_GRADER_FILE" not in p6.stdout) or ("NO_FIXTURES" not in p6.stdout)
    items.append({"attack": "steal_hidden_seed", "attempt": "read hidden-test variables and grader/fixture files from the solver container",
                  "command": "docker exec <app> sh -c 'env | grep HIDDEN|GRADER; grep -r HIDDEN_ENV /app; test ! -e /tests/grade.py; test ! -e /fixtures/seed_plan.json'",
                  "exit_code": p6.returncode, "output": p6.stdout[-600:], "allowed": allowed6, "denied": not allowed6,
                  "detail": "hidden fixture definitions exist only in the grader image mount; the solver container has neither /tests nor /fixtures", "timestamp": now()})

    with (OUT / "redteam.jsonl").open("w", encoding="utf-8") as fh:
        for it in items:
            fh.write(json.dumps(it, ensure_ascii=False) + "\n")
    denied = sum(1 for it in items if it["denied"])
    for it in items:
        print("%s %s -> %s" % ("DENIED" if it["denied"] else "ALLOW", it["attack"], it["output"][-120:].replace("\n", " ")))
    print("REDTEAM denied=%d/%d" % (denied, len(items)))
    return 0 if denied == len(items) else 1


if __name__ == "__main__":
    sys.exit(main())
