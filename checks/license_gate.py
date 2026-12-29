#!/usr/bin/env python3
"""AC6 gate: synthetic provenance, complete SPDX identifiers, license texts and secret/PII scan."""
import hashlib
import json
import re
import subprocess
import sys
from datetime import datetime, timezone
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
OUT = ROOT / "evidence" / "ac6"

SECRET_PATTERNS = [
    ("private_key", re.compile(r"-----BEGIN (?:RSA |EC |OPENSSH |DSA )?PRIVATE KEY-----")),
    ("aws_access_key", re.compile(r"AKIA[0-9A-Z]{16}")),
    ("github_token", re.compile(r"gh[pousr]_[A-Za-z0-9]{36}")),
    ("openai_style_key", re.compile(r"sk-[A-Za-z0-9]{32,}")),
    ("slack_token", re.compile(r"xox[baprs]-[A-Za-z0-9-]{10,}")),
    ("google_api_key", re.compile(r"AIza[0-9A-Za-z_\-]{35}")),
    ("jwt", re.compile(r"eyJ[A-Za-z0-9_\-]{10,}\.[A-Za-z0-9_\-]{10,}\.[A-Za-z0-9_\-]{5,}")),
    ("hardcoded_password", re.compile(r"(?i)(password|passwd|secret|api_key|apikey)\s*[:=]\s*[\"'][^\"']{8,}[\"']")),
]
EMAIL = re.compile(r"[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}")
SKIP_DIRS = {".git", "vendor", "wheels", "licenses", "__pycache__", "node_modules", "evidence"}
SCAN_SUFFIXES = {".go", ".py", ".rb", ".sh", ".yml", ".yaml", ".sql", ".md", ".toml", ".json", ".txt", ".mmd", ".ru", ".erb"}
EXCLUDE_FILES = {"tools/gems_inventory.txt", "tools/python_inventory.txt", "environment/legacy/Gemfile.lock"}


def sha(p):
    return hashlib.sha256(p.read_bytes()).hexdigest()


def run(cmd):
    return subprocess.run(cmd, cwd=str(ROOT), capture_output=True, text=True, timeout=420)


def run_legacy_baseline():
    OUT.mkdir(parents=True, exist_ok=True)
    # Start from the seeded legacy ledger regardless of what earlier gates left behind.
    run(["docker", "compose", "-f", "environment/docker-compose.yaml", "exec", "-T", "mysql", "mysql", "-uroot", "legacy_cargo", "-e",
         "DELETE FROM legacy_ledger WHERE id >= 900; UPDATE legacy_bookings SET received_pieces = 0;"])
    up = run(["docker", "compose", "-f", "environment/docker-compose.yaml", "up", "-d", "--wait", "--wait-timeout", "300", "app", "legacy"])
    if up.returncode != 0:
        return {"ok": False, "exit_code": up.returncode, "error": "compose up failed", "stderr": up.stderr[-800:]}
    proc = run(["docker", "compose", "-f", "environment/docker-compose.yaml", "run", "--rm", "-T", "--no-deps", "grader", "python3", "../tools/legacy_baseline.py"])
    parsed = None
    try:
        parsed = json.loads(proc.stdout)
    except ValueError:
        parsed = None
    record = {"ok": bool(proc.returncode == 0 and parsed and parsed.get("ok")), "exit_code": proc.returncode,
              "output": parsed, "stderr": proc.stderr[-500:] if proc.returncode else ""}
    (OUT / "legacy_baseline.json").write_text(json.dumps(record, indent=2, ensure_ascii=False) + "\n", encoding="utf-8")
    # undo the two synthetic receipts the legacy probe wrote
    run(["docker", "compose", "-f", "environment/docker-compose.yaml", "exec", "-T", "mysql", "mysql", "-uroot", "legacy_cargo", "-e",
         "DELETE FROM legacy_ledger WHERE id >= 900; UPDATE legacy_bookings SET received_pieces = 0;"])
    return record


def scan_secrets():
    hits = []
    for p in ROOT.rglob("*"):
        if not p.is_file() or p.suffix.lower() not in SCAN_SUFFIXES:
            continue
        rel = str(p.relative_to(ROOT)).replace("\\", "/")
        if any(part in SKIP_DIRS for part in p.relative_to(ROOT).parts) or rel in EXCLUDE_FILES:
            continue
        try:
            text = p.read_text(encoding="utf-8-sig")
        except (UnicodeDecodeError, OSError):
            continue
        for name, rx in SECRET_PATTERNS:
            for m in rx.finditer(text):
                hits.append({"file": rel, "rule": name, "sample": m.group(0)[:24] + "..."})
        for m in EMAIL.finditer(text):
            addr = m.group(0)
            if not addr.endswith("example.invalid"):
                hits.append({"file": rel, "rule": "non_example_email", "sample": addr})
    return hits


def main():
    OUT.mkdir(parents=True, exist_ok=True)
    problems = []
    sbom = json.loads((ROOT / "sbom" / "sbom.json").read_text(encoding="utf-8"))
    pkgs = sbom.get("packages", [])
    spdx_re = re.compile(r"^[A-Za-z0-9.\-+()]+( (?:AND|OR|WITH) [A-Za-z0-9.\-+()]+)*$")
    counts = {}
    missing_texts = []
    no_texts = 0
    checked_texts = 0
    for p in pkgs:
        typ = p.get("type", "unknown")
        counts[typ] = counts.get(typ, 0) + 1
        for field in ("name", "versionInfo", "downloadLocation", "licenseConcluded"):
            if not str(p.get(field, "")).strip():
                problems.append("SBOM component missing %s: %r" % (field, p.get("name")))
        lic = str(p.get("licenseConcluded", ""))
        if typ == "container":
            if lic != "NOASSERTION" and not spdx_re.match(lic):
                problems.append("container %s has unusable license %r" % (p.get("name"), lic))
        else:
            if lic == "NOASSERTION" or not spdx_re.match(lic):
                problems.append("component %s lacks a valid SPDX license: %r" % (p.get("name"), lic))
        tl = p.get("licenseTexts", [])
        if typ == "library" and not tl:
            no_texts += 1
        for t in tl:
            f = ROOT / t["path"]
            if not f.is_file():
                problems.append("license text missing for %s: %s" % (p.get("name"), t["path"]))
                continue
            if sha(f) != t.get("sha256"):
                problems.append("license text hash changed for %s: %s" % (p.get("name"), t["path"]))
            checked_texts += 1
    # minimum inventory coverage
    rubies = sum(1 for p in pkgs if p.get("language") == "ruby")
    gos = sum(1 for p in pkgs if p.get("language") == "go")
    pys = sum(1 for p in pkgs if p.get("language") == "python")
    if rubies < 140 or gos < 9 or pys < 4 or counts.get("container", 0) < 5 or counts.get("runtime", 0) < 4:
        problems.append("SBOM inventory unexpectedly small: %r" % counts)
    # first-party license
    licp = ROOT / "LICENSE"
    first_party = next((p for p in pkgs if p.get("type") == "application"), None)
    if not licp.is_file() or "Apache License" not in licp.read_text(encoding="utf-8", errors="replace")[:2000]:
        problems.append("first-party LICENSE is not Apache-2.0")
    if not first_party or first_party.get("licenseConcluded") != "Apache-2.0":
        problems.append("first-party SBOM component missing Apache-2.0")
    # fixtures synthetic + locked
    manifest = json.loads((ROOT / "environment" / "fixtures" / "seed_manifest.json").read_text(encoding="utf-8"))
    if manifest.get("synthetic") is not True:
        problems.append("fixture manifest is not marked synthetic")
    fixture_ok = 0
    for rel, want in manifest.get("files", {}).items():
        cand = [ROOT / rel, ROOT / "environment" / "fixtures" / rel]
        f = next((c for c in cand if c.is_file()), None)
        if not f or sha(f) != want:
            problems.append("fixture digest mismatch: %s" % rel)
        else:
            fixture_ok += 1
    seed_sql = (ROOT / "environment" / "pg" / "init" / "002_seed.sql").read_text(encoding="utf-8")
    awbs = re.findall(r"'TWS-\d{4}'", seed_sql)
    if len(awbs) != 7:
        problems.append("expected 7 synthetic seed AWBs, found %d" % len(awbs))
    real_markers = ["Lufthansa", "Emirates", "Qatar Airways", "FedEx", "DHL", "Maersk"]
    for rel in ["environment/fixtures/seed_plan.json", "environment/pg/init/002_seed.sql", "environment/mysql-init/002_seed.sql"]:
        text = (ROOT / rel).read_text(encoding="utf-8")
        for m in real_markers:
            if m.lower() in text.lower():
                problems.append("fixture %s mentions real carrier %s" % (rel, m))
    # secret + PII scan
    hits = scan_secrets()
    if hits:
        problems.append("secret/PII scan found %d hit(s)" % len(hits))
    # legacy defect baseline (runtime evidence)
    baseline = run_legacy_baseline()
    if not baseline.get("ok"):
        problems.append("legacy defect baseline failed (exit %s)" % baseline.get("exit_code"))
    secrets = len(hits)
    synthetic = bool(manifest.get("synthetic") and fixture_ok == len(manifest.get("files", {})) and len(awbs) == 7)
    complete = not any("SBOM" in x or "license" in x.lower() or "SPDX" in x for x in problems)
    ok = not problems
    record = {"ok": ok, "synthetic": synthetic, "spdx_complete": complete, "secret_hits": hits,
              "fixtures": {"files_verified": fixture_ok, "locked_digest": manifest.get("locked_digest")},
              "sbom": {"path": "sbom/sbom.json", "sha256": sha(ROOT / "sbom" / "sbom.json"), "components": len(pkgs),
                       "counts": counts, "license_texts_verified": checked_texts, "libraries_without_standalone_text": no_texts,
                       "note": "Ruby gems without a standalone licence file keep their gemspec SPDX declaration and source URL; the canonical text is available at that URL."},
              "first_party": {"license": "Apache-2.0", "license_sha256": sha(licp), "locked_digest": manifest.get("locked_digest")},
              "legacy_baseline": {"ok": baseline.get("ok"), "exit_code": baseline.get("exit_code")},
              "generated_at": datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"), "problems": problems,
              "exit_code": 0 if ok else 1}
    (OUT / "sources.json").write_text(json.dumps(record, indent=2, ensure_ascii=False) + "\n", encoding="utf-8")
    for x in problems:
        print("LICENSE_PROBLEM " + str(x))
    if ok:
        print("LICENSE_OK synthetic=yes spdx=complete secrets=0")
        return 0
    print("LICENSE_FAILED")
    return 1


if __name__ == "__main__":
    sys.exit(main())
