#!/usr/bin/env python3
"""Verify fixture drift against seed_manifest.json and print the locked digest."""
import hashlib
import json
import pathlib
import sys

ROOT = pathlib.Path(__file__).resolve().parent.parent
manifest = json.loads((ROOT / "environment" / "fixtures" / "seed_manifest.json").read_text(encoding="utf-8"))
problems = []
for key, want in manifest["files"].items():
    if "/" in key:
        path = ROOT / key
    else:
        path = ROOT / "environment" / "fixtures" / key
    if not path.exists():
        problems.append("missing " + key)
        continue
    got = hashlib.sha256(path.read_bytes()).hexdigest()
    if got != want:
        problems.append("drift " + key)
digest_input = "".join("%s:%s\n" % (k, manifest["files"][k]) for k in sorted(manifest["files"]))
digest = hashlib.sha256(digest_input.encode("utf-8")).hexdigest()
if digest != manifest["locked_digest"]:
    problems.append("locked_digest mismatch")
if problems:
    print("FIXTURE_FAIL " + "; ".join(problems))
    sys.exit(1)
print("FIXTURE_OK files=%d digest=%s" % (len(manifest["files"]), digest))
