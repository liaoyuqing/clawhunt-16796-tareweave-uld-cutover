#!/usr/bin/env python3
"""Probe the legacy Rails station and assert its documented defects are reproducible.

This script only talks to http://legacy:8000 and never writes to the new
PostgreSQL schema.
"""
import json
import os
import sys
import urllib.error
import urllib.request

BASE = os.environ.get("LEGACY_URL", "http://legacy:8000")


def http(method, path, body=None):
    data = json.dumps(body).encode("utf-8") if body is not None else None
    req = urllib.request.Request(BASE + path, data=data, method=method, headers={"Content-Type": "application/json"})
    try:
        with urllib.request.urlopen(req, timeout=15) as resp:
            return resp.status, json.loads(resp.read().decode("utf-8"))
    except urllib.error.HTTPError as exc:
        raw = exc.read().decode("utf-8")
        try:
            return exc.code, json.loads(raw)
        except ValueError:
            return exc.code, {"raw": raw}


def main():
    result = {"ok": False, "synthetic": True, "defects": {}, "observed": {}}
    st, booking = http("GET", "/legacy/bookings/TWS-0001")
    if st != 200:
        print(json.dumps({"ok": False, "error": "legacy booking read failed", "status": st}, indent=2))
        sys.exit(1)
    cutoff = booking["cutoff_at"]
    before = booking["received_pieces"]
    st1, r1 = http("POST", "/legacy/receipts", {"awb": "TWS-0001", "pieces": 1, "at": cutoff})
    st2, r2 = http("POST", "/legacy/receipts", {"awb": "TWS-0001", "pieces": 1, "at": cutoff})
    result["observed"]["cutoff_equality"] = {"cutoff_at": cutoff, "status_first": st1, "status_replay": st2, "body_first": r1, "body_replay": r2}
    result["defects"]["cutoff_equality_accepted"] = st1 == 201
    result["defects"]["receipt_not_idempotent"] = st2 == 201 and r2.get("received_pieces", 0) > r1.get("received_pieces", before)
    st, ledger = http("GET", "/legacy/ledger")
    result["observed"]["ledger_count"] = ledger.get("count") if st == 200 else None
    result["defects"]["ledger_has_seven_rows"] = st == 200 and ledger.get("count") == 7
    st, cg = http("POST", "/legacy/cg", {"dow_kg": 12000, "dow_arm_cm": 100, "ulds": [{"weight_kg": 3000, "arm_cm": 100}], "lo_cm": 100, "hi_cm": 100})
    result["observed"]["cg_boundary"] = cg
    result["defects"]["cg_open_interval_rejects_exact_boundary"] = st == 200 and abs(cg.get("cg_cm", 0) - 100.0) < 1e-9 and cg.get("within") is False
    result["ok"] = all(result["defects"].values())
    print(json.dumps(result, indent=2, ensure_ascii=False))
    sys.exit(0 if result["ok"] else 1)


if __name__ == "__main__":
    main()
