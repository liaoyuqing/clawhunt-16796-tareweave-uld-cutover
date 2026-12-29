#!/usr/bin/env python3
"""Apply reference and mutant patches to scratch copies for compile validation."""
import json
import pathlib
import shutil
import subprocess
import sys

ROOT = pathlib.Path(__file__).resolve().parent.parent
PATCH = r"E:\Git\usr\bin\patch.exe"
SCRATCH = ROOT.parent / "_patchcheck"
SKEL = ROOT / "environment" / "app" / "src"
REF = ROOT / "solution" / "reference" / "src"


def apply_patch(cwd, patch_file):
    r = subprocess.run([PATCH, "-p1", "--batch", "--forward", "-i", str(patch_file)], cwd=str(cwd), capture_output=True, text=True)
    if r.returncode != 0:
        sys.exit("patch failed in %s: %s %s" % (cwd, r.stdout, r.stderr))


if SCRATCH.exists():
    shutil.rmtree(SCRATCH)
SCRATCH.mkdir(parents=True)
ref_dir = SCRATCH / "00-ref"
shutil.copytree(SKEL, ref_dir)
apply_patch(ref_dir, ROOT / "solution" / "reference.patch")

# reference tree produced by the patch must equal solution/reference/src
for p in REF.rglob("*"):
    if p.is_dir() or "vendor" in p.parts:
        continue
    rel = p.relative_to(REF)
    q = ref_dir / rel
    if not q.exists() or q.read_bytes() != p.read_bytes():
        sys.exit("reference.patch mismatch at " + str(rel))

specs = json.loads((ROOT / "mutants" / "specs.json").read_text(encoding="utf-8"))
dirs = ["00-ref"]
for m in specs["mutants"]:
    d = SCRATCH / m["id"]
    shutil.copytree(REF, d)
    apply_patch(d, ROOT / m["patch"])
    dirs.append(m["id"])
print("APPLY_OK reference=ok mutants=%d" % (len(dirs) - 1))
(SCRATCH / "dirs.txt").write_text("\n".join(dirs) + "\n", encoding="utf-8")
