#!/usr/bin/env python3
"""One-shot environment probe used by tools/env_probe.sh for AC1 cold starts."""
import json
import os
import re
import sys
import urllib.request

import psycopg
from psycopg.rows import dict_row
import pymysql

PG_DSN = os.environ.get("PG_DSN", "postgres://tareweave@postgres:5432/tareweave?sslmode=disable")
LEGACY_DSN = os.environ.get("LEGACY_DSN", "tareweave@tcp(mysql:3306)/legacy_cargo?parseTime=true")
URLS = {
    "acceptd": os.environ.get("ACCEPTD_URL", "http://app:8081"),
    "plannerd": os.environ.get("PLANNERD_URL", "http://app:8082"),
    "bridged": os.environ.get("BRIDGED_URL", "http://app:8083"),
    "legacy": os.environ.get("LEGACY_URL", "http://legacy:8000"),
}


def get_json(url):
    with urllib.request.urlopen(url, timeout=10) as resp:
        return resp.status, json.loads(resp.read().decode("utf-8"))


def main():
    checks = {}
    with psycopg.connect(PG_DSN, row_factory=dict_row) as conn:
        clock = conn.execute("SELECT now_ts FROM clock WHERE id = 1").fetchone()["now_ts"]
        checks["clock"] = clock.strftime("%Y-%m-%dT%H:%M:%SZ")
        for table in ["flights", "aircraft_positions", "position_neighbors", "uld_types", "bookings", "uld_types"]:
            checks["count_" + table] = conn.execute("SELECT COUNT(*) AS n FROM " + table).fetchone()["n"]
        checks["count_receipts"] = conn.execute("SELECT COUNT(*) AS n FROM receipts").fetchone()["n"]
        checks["count_ledger_entries"] = conn.execute("SELECT COUNT(*) AS n FROM ledger_entries").fetchone()["n"]
        checks["cutover_status"] = conn.execute("SELECT status FROM cutover_state WHERE id = 1").fetchone()["status"]
        checks["flight_ids"] = [r["flight_id"] for r in conn.execute("SELECT flight_id FROM flights ORDER BY flight_id").fetchall()]
    m = re.search(r"tcp\(([^:]+):(\d+)\)/([^?]+)", LEGACY_DSN)
    my = pymysql.connect(host=m.group(1), port=int(m.group(2)), user="root", password="", database=m.group(3), charset="utf8mb4")
    try:
        with my.cursor() as cur:
            cur.execute("SELECT COUNT(*) FROM legacy_ledger")
            checks["count_legacy_ledger"] = cur.fetchone()[0]
            cur.execute("SELECT COUNT(*) FROM legacy_bookings")
            checks["count_legacy_bookings"] = cur.fetchone()[0]
    finally:
        my.close()
    for name, url in URLS.items():
        try:
            st, body = get_json(url + "/healthz")
            checks["health_" + name] = {"status": st, "ok": bool(body.get("ok"))}
        except Exception as exc:  # noqa: BLE001
            checks["health_" + name] = {"status": 0, "ok": False, "error": str(exc)}
    expected = {
        "clock": "2026-03-01T09:00:00Z",
        "count_flights": 2, "count_aircraft_positions": 4, "count_position_neighbors": 6,
        "count_uld_types": 2, "count_bookings": 7, "count_receipts": 0, "count_ledger_entries": 0,
        "cutover_status": "NOT_STARTED", "count_legacy_ledger": 7, "count_legacy_bookings": 7,
    }
    mismatches = {k: {"got": checks.get(k), "want": v} for k, v in expected.items() if checks.get(k) != v}
    for name in URLS:
        if not checks["health_" + name].get("ok"):
            mismatches["health_" + name] = checks["health_" + name]
    result = {"ok": not mismatches, "checks": checks, "mismatches": mismatches}
    print(json.dumps(result, indent=2, ensure_ascii=False))
    sys.exit(0 if result["ok"] else 1)


if __name__ == "__main__":
    main()
