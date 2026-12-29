#!/usr/bin/env python3
"""Generate deterministic synthetic seed SQL and fixture manifest for TareWeave.

All identifiers, flights, bookings and ledger rows are synthetic and produced by
this script. No real carrier, AWB, person or production data is used.
"""
import hashlib
import json
import pathlib

ROOT = pathlib.Path(__file__).resolve().parent.parent
FIX = ROOT / "environment" / "fixtures"
PG_INIT = ROOT / "environment" / "pg" / "init"
MY_INIT = ROOT / "environment" / "mysql-init"
FIX.mkdir(parents=True, exist_ok=True)
PG_INIT.mkdir(parents=True, exist_ok=True)
MY_INIT.mkdir(parents=True, exist_ok=True)

CLOCK = "2026-03-01T09:00:00Z"
FLIGHTS = [
    {
        "flight_id": "TW101", "cutoff_at": "2026-03-01T10:00:00Z", "depart_at": "2026-03-01T12:00:00Z",
        "aircraft_type": "TW-200", "dow_kg": 24000, "dow_arm_cm": 300, "mtow_kg": 36000,
        "max_payload_kg": 12000,
        "envelope": [{"weight_kg": 24000, "lo_cm": 250, "hi_cm": 350},
                     {"weight_kg": 30000, "lo_cm": 260, "hi_cm": 340},
                     {"weight_kg": 36000, "lo_cm": 270, "hi_cm": 330}],
    },
    {
        "flight_id": "TW102", "cutoff_at": "2026-03-02T10:00:00Z", "depart_at": "2026-03-02T12:00:00Z",
        "aircraft_type": "TW-200", "dow_kg": 24000, "dow_arm_cm": 300, "mtow_kg": 36000,
        "max_payload_kg": 12000,
        "envelope": [{"weight_kg": 24000, "lo_cm": 250, "hi_cm": 350},
                     {"weight_kg": 30000, "lo_cm": 260, "hi_cm": 340},
                     {"weight_kg": 36000, "lo_cm": 270, "hi_cm": 330}],
    },
]
POSITIONS = [
    {"aircraft_type": "TW-200", "position": "P1", "arm_cm": 200, "max_weight_kg": 2500, "reefer": True},
    {"aircraft_type": "TW-200", "position": "P2", "arm_cm": 280, "max_weight_kg": 1800, "reefer": False},
    {"aircraft_type": "TW-200", "position": "P3", "arm_cm": 320, "max_weight_kg": 1800, "reefer": False},
    {"aircraft_type": "TW-200", "position": "P4", "arm_cm": 400, "max_weight_kg": 2500, "reefer": True},
]
NEIGHBORS = [("P1", "P2"), ("P2", "P1"), ("P2", "P3"), ("P3", "P2"), ("P3", "P4"), ("P4", "P3")]
ULD_TYPES = [
    {"uld_type": "AKE", "tare_kg": 60, "max_gross_kg": 1500, "max_volume_dm3": 3500},
    {"uld_type": "PMC", "tare_kg": 100, "max_gross_kg": 2500, "max_volume_dm3": 6000},
]
BOOKINGS = [
    {"awb": "TWS-0001", "flight_id": "TW101", "pieces": 2, "weight_kg": 600, "volume_dm3": 1800, "temp_class": "AMB", "dg_class": "NONE"},
    {"awb": "TWS-0002", "flight_id": "TW101", "pieces": 1, "weight_kg": 400, "volume_dm3": 900, "temp_class": "CRT", "dg_class": "NONE"},
    {"awb": "TWS-0003", "flight_id": "TW101", "pieces": 1, "weight_kg": 300, "volume_dm3": 800, "temp_class": "AMB", "dg_class": "RX"},
    {"awb": "TWS-0004", "flight_id": "TW101", "pieces": 2, "weight_kg": 500, "volume_dm3": 1400, "temp_class": "AMB", "dg_class": "CA"},
    {"awb": "TWS-0005", "flight_id": "TW101", "pieces": 1, "weight_kg": 250, "volume_dm3": 700, "temp_class": "AMB", "dg_class": "NONE"},
    {"awb": "TWS-0006", "flight_id": "TW101", "pieces": 1, "weight_kg": 200, "volume_dm3": 500, "temp_class": "AMB", "dg_class": "NONE"},
    {"awb": "TWS-0007", "flight_id": "TW101", "pieces": 3, "weight_kg": 900, "volume_dm3": 2400, "temp_class": "AMB", "dg_class": "NONE"},
]
LEDGER = [
    {"id": 1, "ref": "LEG-0001", "flight_id": "TW101", "kind": "accept_fee", "amount_kg": 12},
    {"id": 2, "ref": "LEG-0002", "flight_id": "TW101", "kind": "storage_fee", "amount_kg": 7},
    {"id": 3, "ref": "LEG-0003", "flight_id": "TW101", "kind": "release_fee", "amount_kg": 15},
    {"id": 4, "ref": "LEG-0004", "flight_id": "TW102", "kind": "accept_fee", "amount_kg": 9},
    {"id": 5, "ref": "LEG-0005", "flight_id": "TW102", "kind": "uld_fee", "amount_kg": 21},
    {"id": 6, "ref": "LEG-0006", "flight_id": "TW102", "kind": "storage_fee", "amount_kg": 4},
    {"id": 7, "ref": "LEG-0007", "flight_id": "TW102", "kind": "release_fee", "amount_kg": 11},
]
ISO = {
    "description": "Synthetic dangerous-goods isolation matrix for TareWeave. Same ULD and adjacent positions must not carry incompatible classes.",
    "classes": ["NONE", "RX", "CA", "CO", "ID"],
    "incompatible": {
        "NONE": [],
        "RX": ["RX", "CA", "CO", "ID"],
        "CA": ["RX", "CA", "CO"],
        "CO": ["RX", "CA", "CO"],
        "ID": ["RX", "ID"],
    },
}


def q(s):
    return "'" + str(s).replace("'", "''") + "'"


def ledger_checksum(row):
    raw = "%d|%s|%s|%s|%d" % (row["id"], row["ref"], row["flight_id"], row["kind"], row["amount_kg"])
    return hashlib.sha256(raw.encode("utf-8")).hexdigest()


def legacy_hash(rows):
    lines = []
    for r in rows:
        lines.append("%d|%s|%s|%s|%d|%s\n" % (r["id"], r["ref"], r["flight_id"], r["kind"], r["amount_kg"], r["checksum"]))
    return hashlib.sha256("".join(lines).encode("utf-8")).hexdigest()


for row in LEDGER:
    row["checksum"] = ledger_checksum(row)

# isolation matrix is embedded into the Go binary via a fixture copy; keep both in sync.
(FIX / "isolation_matrix.json").write_text(json.dumps(ISO, indent=2, sort_keys=True) + "\n", encoding="utf-8", newline="\n")
(FIX / "legacy_ledger.json").write_text(json.dumps(LEDGER, indent=2, sort_keys=True) + "\n", encoding="utf-8", newline="\n")
plan = {
    "synthetic": True, "clock": CLOCK, "flights": FLIGHTS, "positions": POSITIONS,
    "neighbors": NEIGHBORS, "uld_types": ULD_TYPES, "bookings": BOOKINGS, "ledger": LEDGER,
    "legacy_hash": legacy_hash(LEDGER),
}
(FIX / "seed_plan.json").write_text(json.dumps(plan, indent=2, sort_keys=True) + "\n", encoding="utf-8", newline="\n")

# ---------------- PostgreSQL seed ----------------
pg = []
pg.append("-- generated by tools/gen_seed.py; synthetic seed data only")
pg.append("INSERT INTO clock(id, now_ts) VALUES (1, %s);" % q(CLOCK))
for f in FLIGHTS:
    pg.append(
        "INSERT INTO flights(flight_id, cutoff_at, depart_at, aircraft_type, dow_kg, dow_arm_cm, mtow_kg, max_payload_kg, envelope) VALUES (%s, %s, %s, %s, %d, %d, %d, %d, %s::jsonb);"
        % (q(f["flight_id"]), q(f["cutoff_at"]), q(f["depart_at"]), q(f["aircraft_type"]), f["dow_kg"], f["dow_arm_cm"], f["mtow_kg"], f["max_payload_kg"], q(json.dumps(f["envelope"], separators=(",", ":"))))
    )
for p in POSITIONS:
    pg.append("INSERT INTO aircraft_positions(aircraft_type, position, arm_cm, max_weight_kg, reefer) VALUES (%s, %s, %d, %d, %s);" % (q(p["aircraft_type"]), q(p["position"]), p["arm_cm"], p["max_weight_kg"], "true" if p["reefer"] else "false"))
for a, b in NEIGHBORS:
    pg.append("INSERT INTO position_neighbors(aircraft_type, position, neighbor) VALUES ('TW-200', %s, %s);" % (q(a), q(b)))
for u in ULD_TYPES:
    pg.append("INSERT INTO uld_types(uld_type, tare_kg, max_gross_kg, max_volume_dm3) VALUES (%s, %d, %d, %d);" % (q(u["uld_type"]), u["tare_kg"], u["max_gross_kg"], u["max_volume_dm3"]))
for b in BOOKINGS:
    pg.append(
        "INSERT INTO bookings(awb, flight_id, pieces, weight_kg, volume_dm3, temp_class, dg_class, status, created_at) VALUES (%s, %s, %d, %d, %d, %s, %s, 'BOOKED', '2026-03-01T08:00:00Z');"
        % (q(b["awb"]), q(b["flight_id"]), b["pieces"], b["weight_kg"], b["volume_dm3"], q(b["temp_class"]), q(b["dg_class"]))
    )
(PG_INIT / "002_seed.sql").write_text("\n".join(pg) + "\n", encoding="utf-8", newline="\n")

# ---------------- MySQL legacy seed ----------------
my = []
my.append("-- generated by tools/gen_seed.py; synthetic legacy ledger data only")
for f in FLIGHTS:
    my.append("INSERT INTO legacy_flights(flight_id, cutoff_at, depart_at) VALUES (%s, %s, %s);" % (q(f["flight_id"]), q(f["cutoff_at"].replace("T", " ").replace("Z", "")), q(f["depart_at"].replace("T", " ").replace("Z", ""))))
for b in BOOKINGS:
    f = [x for x in FLIGHTS if x["flight_id"] == b["flight_id"]][0]
    my.append(
        "INSERT INTO legacy_bookings(awb, flight_id, pieces, weight_kg, volume_dm3, temp_class, dg_class, cutoff_at, received_pieces) VALUES (%s, %s, %d, %d, %d, %s, %s, %s, 0);"
        % (q(b["awb"]), q(b["flight_id"]), b["pieces"], b["weight_kg"], b["volume_dm3"], q(b["temp_class"]), q(b["dg_class"]), q(f["cutoff_at"].replace("T", " ").replace("Z", "")))
    )
for r in LEDGER:
    my.append(
        "INSERT INTO legacy_ledger(id, ref, flight_id, kind, amount_kg, checksum) VALUES (%d, %s, %s, %s, %d, %s);"
        % (r["id"], q(r["ref"]), q(r["flight_id"]), q(r["kind"]), r["amount_kg"], q(r["checksum"]))
    )
(MY_INIT / "002_seed.sql").write_text("\n".join(my) + "\n", encoding="utf-8", newline="\n")

# ---------------- fixture manifest ----------------
def file_sha(p):
    return hashlib.sha256(p.read_bytes()).hexdigest()


manifest = {"synthetic": True, "algorithm": "sha256", "files": {}, "locked_digest": ""}
for p in sorted(FIX.glob("*.json")):
    if p.name == "seed_manifest.json":
        continue
    manifest["files"][p.name] = file_sha(p)
for p in [PG_INIT / "001_schema.sql", PG_INIT / "002_seed.sql", PG_INIT / "000_reset.sql",
          MY_INIT / "001_schema.sql", MY_INIT / "002_seed.sql"]:
    if p.exists():
        manifest["files"]["environment/" + p.relative_to(ROOT / "environment").as_posix()] = file_sha(p)
digest_input = "".join("%s:%s\n" % (k, manifest["files"][k]) for k in sorted(manifest["files"]))
manifest["locked_digest"] = hashlib.sha256(digest_input.encode("utf-8")).hexdigest()
(FIX / "seed_manifest.json").write_text(json.dumps(manifest, indent=2, sort_keys=True) + "\n", encoding="utf-8", newline="\n")
print("SEED_GENERATED files=%d legacy_hash=%s" % (len(manifest["files"]), legacy_hash(LEDGER)))
