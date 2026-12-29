#!/usr/bin/env python3
"""Merge the main and restart grader phases into one grade record."""
import json
import sys


def main():
    label, main_path, restart_path, out_path = sys.argv[1:5]
    groups = []
    for path in (main_path, restart_path):
        with open(path, encoding="utf-8") as fh:
            data = json.load(fh)
        groups.extend(data.get("groups", []))
    passed = sum(1 for g in groups if g.get("ok"))
    record = {"label": label, "passed": passed, "total": len(groups), "groups": groups}
    with open(out_path, "w", encoding="utf-8") as fh:
        fh.write(json.dumps(record, indent=2, ensure_ascii=False) + "\n")
    print("%s %d/%d" % (label, passed, len(groups)))
    sys.exit(0 if passed == len(groups) else 1)


if __name__ == "__main__":
    main()
