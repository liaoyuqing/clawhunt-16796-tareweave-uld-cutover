import importlib.metadata as md
for d in sorted(md.distributions(), key=lambda x: (x.metadata.get("Name") or "").lower()):
    name = d.metadata.get("Name") or ""
    lic = d.metadata.get("License-Expression") or d.metadata.get("License") or ""
    lic = " ".join(lic.split())[:120]
    home = d.metadata.get("Home-page") or ""
    files = d.files or []
    licfiles = [str(f) for f in files if "license" in str(f).lower() or "copying" in str(f).lower()]
    print("|".join([name, d.version, lic, home, ";".join(licfiles)]))
