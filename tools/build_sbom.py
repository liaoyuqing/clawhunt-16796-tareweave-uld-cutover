#!/usr/bin/env python3
"""Build sbom/sbom.json (SPDX 2.3 style) from the real dependency inventories."""
import hashlib
import json
import re
from datetime import datetime, timezone
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
LIC = ROOT / "sbom" / "licenses"


def sha(p):
    return hashlib.sha256(p.read_bytes()).hexdigest()


def texts_for(folder, base):
    d = LIC / folder / base
    out = []
    if d.is_dir():
        for f in sorted(d.rglob("*")):
            if f.is_file():
                out.append({"path": str(f.relative_to(ROOT)).replace("\\", "/"), "sha256": sha(f), "bytes": f.stat().st_size})
    return out


def spdxid(prefix, name, version=""):
    raw = prefix + "-" + name + ("-" + version if version else "")
    return "SPDXRef-" + re.sub(r"[^A-Za-z0-9.-]", "-", raw)


def main():
    pkgs = []
    # ---- container base images (digest-pinned) ----
    images = [
        ("golang:1.23-bookworm", "go1.23.12", "sha256:167053a2bb901972bf2c1611f8f52c44d5fe7e762e5cab213708d82c421614db"),
        ("ruby:3.2-bookworm", "ruby3.2.11", "sha256:bf13a46a498fb4055d0e52495c351a2648c8bc8d41b473ee3f734041a74c7f56"),
        ("python:3.11-slim", "python3.11.18", "sha256:460ebf263e489b10d56154d7e3f4380623a3dbbb28c1c71d49a0a9766864801d"),
        ("postgres:16", "16.16", "sha256:8c56a5f8982cf54400049fdfa1887ac6c3894f9a3c2e1c96646a69a7b9751084"),
        ("mysql:8.0", "8.0.46", "sha256:7dcddc01f13bab2f15cde676d44d01f61fc9f99fe7785e86196dfc07d358ae2b"),
    ]
    for name, version, digest in images:
        repo = name.split(":")[0]
        pkgs.append({"type": "container", "name": name, "versionInfo": version,
                     "downloadLocation": "https://hub.docker.com/_/%s" % repo,
                     "source": "docker.io/library/%s@%s" % (name, digest),
                     "licenseConcluded": "NOASSERTION", "licenseDeclared": "NOASSERTION",
                     "licenseNote": "official base image; aggregate distribution/userland licenses apply (see image package metadata); primary runtime license recorded in the toolchain component",
                     "filesAnalyzed": False, "licenseTexts": []})
    # ---- toolchains and upstream runtimes ----
    toolchains = [
        ("go-toolchain", "1.23.12", "BSD-3-Clause", "https://go.dev/dl/", "go-toolchain-LICENSE.txt"),
        ("ruby", "3.2.11", "Ruby OR BSD-2-Clause", "https://www.ruby-lang.org/", "ruby-license.txt"),
        ("python", "3.11.18", "PSF-2.0", "https://www.python.org/", "python-LICENSE.txt"),
        ("postgresql", "16.16", "PostgreSQL", "https://www.postgresql.org/", "postgresql-copyright.txt"),
        ("mysql-server", "8.0.46", "GPL-2.0-only", "https://dev.mysql.com/", "mysql-GPL-2.0.txt"),
    ]
    for name, version, lic, src, fname in toolchains:
        f = LIC / "upstream" / fname
        pkgs.append({"type": "runtime", "name": name, "versionInfo": version, "downloadLocation": src, "source": src,
                     "licenseConcluded": lic, "licenseDeclared": lic, "filesAnalyzed": False,
                     "licenseTexts": [{"path": str(f.relative_to(ROOT)).replace("\\", "/"), "sha256": sha(f), "bytes": f.stat().st_size}]})
    # ---- Go modules (vendored) ----
    gomods = [
        ("github.com/jackc/pgx/v5", "v5.7.2", "MIT", "github.com_jackc_pgx_v5.txt", "https://github.com/jackc/pgx"),
        ("github.com/go-sql-driver/mysql", "v1.8.1", "MPL-2.0", "github.com_go-sql-driver_mysql.txt", "https://github.com/go-sql-driver/mysql"),
        ("filippo.io/edwards25519", "v1.1.0", "BSD-3-Clause", "filippo.io_edwards25519.txt", "https://github.com/FiloSottile/edwards25519"),
        ("github.com/jackc/pgpassfile", "v1.0.0", "MIT", "github.com_jackc_pgpassfile.txt", "https://github.com/jackc/pgpassfile"),
        ("github.com/jackc/pgservicefile", "v0.0.0-20240606120523-5a60cdf6a761", "MIT", "github.com_jackc_pgservicefile.txt", "https://github.com/jackc/pgservicefile"),
        ("github.com/jackc/puddle/v2", "v2.2.2", "MIT", "github.com_jackc_puddle_v2.txt", "https://github.com/jackc/puddle"),
        ("golang.org/x/crypto", "v0.31.0", "BSD-3-Clause", "golang.org_x_crypto.txt", "https://cs.opensource.google/go/x/crypto"),
        ("golang.org/x/sync", "v0.10.0", "BSD-3-Clause", "golang.org_x_sync.txt", "https://cs.opensource.google/go/x/sync"),
        ("golang.org/x/text", "v0.21.0", "BSD-3-Clause", "golang.org_x_text.txt", "https://cs.opensource.google/go/x/text"),
    ]
    for name, version, lic, fname, src in gomods:
        f = LIC / "go" / fname
        pkgs.append({"type": "library", "language": "go", "name": name, "versionInfo": version, "downloadLocation": src, "source": src,
                     "licenseConcluded": lic, "licenseDeclared": lic, "filesAnalyzed": False,
                     "licenseTexts": [{"path": str(f.relative_to(ROOT)).replace("\\", "/"), "sha256": sha(f), "bytes": f.stat().st_size}] if f.exists() else []})
    # ---- Ruby gems (installed in the legacy image) ----
    label_map = {"BSDL": "BSD-3-Clause", "PSFL": "PSF-2.0"}
    inv = ROOT / "tools" / "gems_inventory.txt"
    if inv.exists():
        for line in inv.read_text(encoding="utf-8-sig").splitlines():
            parts = line.split("|")
            if len(parts) < 5:
                continue
            name, version, raw, home, gempath = parts[:5]
            lic = " OR ".join(label_map.get(x.strip(), x.strip()) for x in raw.split(";") if x.strip())
            dirname = Path(gempath).name
            src = home.strip() or ("https://rubygems.org/gems/" + name)
            texts = texts_for("ruby", dirname)
            rec = {"type": "library", "language": "ruby", "name": name, "versionInfo": version, "downloadLocation": src, "source": src,
                   "licenseConcluded": lic, "licenseDeclared": lic, "licenseRaw": raw, "filesAnalyzed": False, "licenseTexts": texts}
            if not texts:
                rec["licenseNote"] = "no standalone license file present in the installed gem; SPDX label taken from gemspec metadata"
            pkgs.append(rec)
    # ---- Python distributions (grader image) ----
    pydeps = [
        ("psycopg", "3.2.3", "LGPL-3.0-only", "psycopg-3.2.3", "https://psycopg.org/psycopg3/"),
        ("psycopg-binary", "3.2.3", "LGPL-3.0-only", "psycopg_binary-3.2.3", "https://psycopg.org/psycopg3/"),
        ("PyMySQL", "1.1.1", "MIT", "PyMySQL-1.1.1", "https://github.com/PyMySQL/PyMySQL"),
        ("typing_extensions", "4.16.0", "PSF-2.0", "typing_extensions-4.16.0", "https://github.com/python/typing_extensions"),
        ("packaging", "26.4", "Apache-2.0 OR BSD-2-Clause", "packaging-26.4", "https://github.com/pypa/packaging"),
        ("pip", "24.0", "MIT", "pip-24.0", "https://pip.pypa.io/"),
        ("setuptools", "79.0.1", "MIT", "setuptools-79.0.1", "https://github.com/pypa/setuptools"),
        ("wheel", "0.46.3", "MIT", "wheel-0.46.3", "https://github.com/pypa/wheel"),
    ]
    for name, version, lic, folder, src in pydeps:
        pkgs.append({"type": "library", "language": "python", "name": name, "versionInfo": version, "downloadLocation": src, "source": src,
                     "licenseConcluded": lic, "licenseDeclared": lic, "filesAnalyzed": False, "licenseTexts": texts_for("python", folder)})
    # ---- first-party task and synthetic dataset ----
    licfile = ROOT / "LICENSE"
    pkgs.append({"type": "application", "name": "tareweave-harbor", "versionInfo": "1.0.0",
                 "downloadLocation": "self-authored submission (repository URL recorded in delivery assets)",
                 "source": "self-authored: instruction, environment, solution, tests, mutants, checks, tools, plan",
                 "licenseConcluded": "Apache-2.0", "licenseDeclared": "Apache-2.0", "filesAnalyzed": False,
                 "licenseTexts": [{"path": "LICENSE", "sha256": sha(licfile), "bytes": licfile.stat().st_size}]})
    manifest = json.loads((ROOT / "environment" / "fixtures" / "seed_manifest.json").read_text(encoding="utf-8"))
    pkgs.append({"type": "dataset", "name": "tareweave-synthetic-seed", "versionInfo": manifest["locked_digest"][:12],
                 "downloadLocation": "self-authored: tools/gen_seed.py", "source": "self-authored locked fixtures",
                 "licenseConcluded": "Apache-2.0", "licenseDeclared": "Apache-2.0", "filesAnalyzed": False,
                 "synthetic": True, "locked_digest": manifest["locked_digest"], "files": manifest["files"], "licenseTexts": []})
    for i, p in enumerate(pkgs, 1):
        p["SPDXID"] = spdxid("Pkg", p["name"], p.get("versionInfo", ""))
    now = datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
    doc = {"spdxVersion": "SPDX-2.3", "dataLicense": "CC0-1.0", "SPDXID": "SPDXRef-DOCUMENT",
           "name": "tareweave-harbor-sbom", "documentNamespace": "https://spdx.example.invalid/tareweave-harbor",
           "creationInfo": {"created": now, "creators": ["Tool: tools/build_sbom.py", "Organization: AlpineForge"]},
           "comment": "Synthetic task. SPDX identifiers for Ruby gems are normalized from gemspec license labels (BSDL->BSD-3-Clause, PSFL->PSF-2.0). Base images are marked NOASSERTION because they aggregate many OS packages; primary toolchain licenses are separate components.",
           "synthetic": True, "packages": pkgs}
    (ROOT / "sbom").mkdir(exist_ok=True)
    (ROOT / "sbom" / "sbom.json").write_text(json.dumps(doc, indent=2, ensure_ascii=False) + "\n", encoding="utf-8")
    counts = {}
    for p in pkgs:
        counts[p["type"]] = counts.get(p["type"], 0) + 1
    print("SBOM_WRITTEN components=%d counts=%s" % (len(pkgs), counts))
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
