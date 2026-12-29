#!/usr/bin/env python3
"""TareWeave black-box grader.

Twelve groups drive the three new services over HTTP, then read PostgreSQL and
the legacy MySQL tables directly and recompute the expected values. Nothing the
services print is trusted as evidence by itself.
"""
import argparse
import hashlib
import json
import os
import re
import secrets
import sys
import threading
import time
import urllib.error
import urllib.request

import psycopg
from psycopg.rows import dict_row
import pymysql

ACCEPTD = os.environ.get("ACCEPTD_URL", "http://app:8081")
PLANNERD = os.environ.get("PLANNERD_URL", "http://app:8082")
BRIDGED = os.environ.get("BRIDGED_URL", "http://app:8083")
LEGACY_URL = os.environ.get("LEGACY_URL", "http://legacy:8000")
PG_DSN = os.environ.get("PG_DSN", "postgres://tareweave@postgres:5432/tareweave?sslmode=disable")
LEGACY_DSN = os.environ.get("LEGACY_DSN", "root@tcp(mysql:3306)/legacy_cargo?parseTime=true")

FLIGHT_ENV = [
    {"weight_kg": 24000, "lo_cm": 250, "hi_cm": 350},
    {"weight_kg": 30000, "lo_cm": 260, "hi_cm": 340},
    {"weight_kg": 36000, "lo_cm": 270, "hi_cm": 330},
]
WIDE_ENV = [{"weight_kg": 0, "lo_cm": 0, "hi_cm": 1000}, {"weight_kg": 60000, "lo_cm": 0, "hi_cm": 1000}]
HIDDEN_ENV = [
    {"weight_kg": 12000, "lo_cm": 95, "hi_cm": 105},
    {"weight_kg": 15000, "lo_cm": 100, "hi_cm": 100},
    {"weight_kg": 18000, "lo_cm": 100, "hi_cm": 104},
]


def compact(obj):
    return json.dumps(obj, separators=(",", ":"), ensure_ascii=False)


def sha256_text(text):
    return hashlib.sha256(text.encode("utf-8")).hexdigest()


def new_id(prefix):
    return "%s-%s" % (prefix, secrets.token_hex(3))


def check(cond, msg):
    if not cond:
        raise AssertionError(msg)


def http(method, url, body=None, headers=None, timeout=20):
    data = json.dumps(body).encode("utf-8") if body is not None else None
    hdrs = {"Content-Type": "application/json"}
    if headers:
        hdrs.update(headers)
    req = urllib.request.Request(url, data=data, method=method, headers=hdrs)
    try:
        with urllib.request.urlopen(req, timeout=timeout) as resp:
            raw = resp.read().decode("utf-8")
            return resp.status, (json.loads(raw) if raw else None)
    except urllib.error.HTTPError as exc:
        raw = exc.read().decode("utf-8")
        try:
            payload = json.loads(raw) if raw else None
        except ValueError:
            payload = {"raw": raw}
        return exc.code, payload


def err_code(body):
    if isinstance(body, dict) and isinstance(body.get("error"), dict):
        return body["error"].get("code")
    return None


class Grader:
    def __init__(self):
        m = re.search(r"tcp\(([^:]+):(\d+)\)/([^?]+)", LEGACY_DSN)
        self.my_host, self.my_port, self.my_db = m.group(1), int(m.group(2)), m.group(3)

    # ---------- infrastructure helpers ----------
    def pg(self, sql, params=None):
        with psycopg.connect(PG_DSN, autocommit=True, row_factory=dict_row) as conn:
            cur = conn.execute(sql, params or ())
            if cur.description is None:
                return []
            return cur.fetchall()

    def pg_scalar(self, sql, params=None):
        rows = self.pg(sql, params)
        if not rows:
            return None
        return list(rows[0].values())[0]

    def my(self, sql, params=None):
        conn = pymysql.connect(host=self.my_host, port=self.my_port, user="root", password="",
                               database=self.my_db, autocommit=True, charset="utf8mb4")
        try:
            with conn.cursor() as cur:
                cur.execute(sql, params or ())
                return cur.fetchall()
        finally:
            conn.close()

    def create_flight(self, fid, cutoff="2026-03-01T10:00:00Z", aircraft="TW-200", dow=24000, dow_arm=300,
                      mtow=36000, max_payload=12000, envelope=None):
        env = envelope if envelope is not None else FLIGHT_ENV
        self.pg("INSERT INTO flights(flight_id, cutoff_at, depart_at, aircraft_type, dow_kg, dow_arm_cm, mtow_kg, max_payload_kg, envelope) VALUES (%s,%s,%s,%s,%s,%s,%s,%s,%s::jsonb)",
                (fid, cutoff, "2026-03-01T12:00:00Z", aircraft, dow, dow_arm, mtow, max_payload, compact(env)))

    def set_clock(self, ts):
        st, body = http("PUT", ACCEPTD + "/admin/clock", {"now": ts})
        check(st == 200, "set clock %s -> %s %s" % (ts, st, body))

    def booking(self, awb, fid, pieces, weight, volume, temp="AMB", dg="NONE"):
        st, body = http("POST", ACCEPTD + "/bookings", {"awb": awb, "flight_id": fid, "pieces": pieces, "weight_kg": weight,
                                                         "volume_dm3": volume, "temp_class": temp, "dg_class": dg})
        check(st == 201, "create booking %s -> %s %s" % (awb, st, body))
        return body

    def receipt(self, awb, pieces, weight, volume, key):
        return http("POST", ACCEPTD + "/receipts", {"awb": awb, "pieces": pieces, "weight_kg": weight, "volume_dm3": volume},
                    {"Idempotency-Key": key})

    def freeze(self, fid):
        return http("POST", ACCEPTD + "/flights/%s/freeze" % fid, {})

    def uld(self, uid, fid, utype="AKE"):
        st, body = http("POST", PLANNERD + "/ulds", {"uld_id": uid, "flight_id": fid, "uld_type": utype})
        check(st == 201, "create uld %s -> %s %s" % (uid, st, body))
        return body

    def assign(self, fid, awb, uid, pos):
        return http("POST", PLANNERD + "/load-plan/items", {"awb": awb, "uld_id": uid, "position": pos})

    def validate(self, fid):
        return http("POST", PLANNERD + "/flights/%s/validate" % fid, {})

    def release(self, fid, key):
        return http("POST", PLANNERD + "/flights/%s/release" % fid, {}, {"Idempotency-Key": key})

    def get_release(self, fid):
        return http("GET", PLANNERD + "/flights/%s/release" % fid)

    def fault(self, point):
        st, body = http("PUT", PLANNERD + "/admin/fault", {"point": point})
        check(st == 200, "set fault %s -> %s %s" % (point, st, body))

    def prepare_release_flight(self, fid, awbs, assign_count=None, envelope=None, uld_positions=None):
        """Create a wide-envelope flight with fully received bookings, freeze and assign."""
        self.create_flight(fid, aircraft="TW-200", dow=24000, dow_arm=300, mtow=36000, max_payload=12000,
                           envelope=envelope or WIDE_ENV)
        self.set_clock("2026-03-01T09:00:00Z")
        for awb in awbs:
            self.booking(awb, fid, 1, 100, 100)
            st, body = self.receipt(awb, 1, 100, 100, new_id("KR"))
            check(st == 201, "receipt %s -> %s %s" % (awb, st, body))
        st, snap = self.freeze(fid)
        check(st == 201, "freeze %s -> %s %s" % (fid, st, snap))
        positions = uld_positions or ["P2", "P3", "P4", "P1"]
        limit = len(awbs) if assign_count is None else assign_count
        for i, awb in enumerate(sorted(awbs)[:limit]):
            uid = new_id("U")
            self.uld(uid, fid, "AKE")
            st, body = self.assign(fid, awb, uid, positions[i])
            check(st == 201, "assign %s -> %s %s" % (awb, st, body))
        return snap

    # ---------- groups ----------
    def g1_cutoff(self):
        fid = new_id("G1")
        self.create_flight(fid, cutoff="2026-03-01T10:00:00Z")
        a1, a2 = fid + "-A", fid + "-B"
        self.set_clock("2026-03-01T09:59:59Z")
        self.booking(a1, fid, 1, 100, 100)
        st, b = self.receipt(a1, 1, 100, 100, new_id("K"))
        check(st == 201, "receipt one second before cutoff -> %s %s" % (st, b))
        self.booking(a2, fid, 1, 100, 100)
        self.set_clock("2026-03-01T10:00:00Z")
        st, b = self.receipt(a2, 1, 100, 100, new_id("K"))
        check(st == 409 and err_code(b) == "CUTOFF_CLOSED", "receipt at exact cutoff -> %s %s" % (st, b))
        self.set_clock("2026-03-01T10:00:01Z")
        st, b = self.receipt(a2, 1, 100, 100, new_id("K"))
        check(st == 409 and err_code(b) == "CUTOFF_CLOSED", "receipt after cutoff -> %s %s" % (st, b))
        n = self.pg_scalar("SELECT COUNT(*) FROM receipts WHERE awb = %s", (a2,))
        check(n == 0, "rejected receipts must not be stored, found %s" % n)
        return "cutoff closed at equality and after"

    def g2_receipt_freeze(self):
        fid = new_id("G2")
        self.create_flight(fid, cutoff="2026-03-01T10:00:00Z")
        a1, a2, a3 = fid + "-A", fid + "-B", fid + "-C"
        self.set_clock("2026-03-01T09:00:00Z")
        self.booking(a1, fid, 3, 900, 2400)
        self.booking(a2, fid, 2, 600, 1600)
        self.booking(a3, fid, 1, 200, 500)
        k1 = new_id("K")
        st, r1 = self.receipt(a1, 1, 300, 800, k1)
        check(st == 201 and r1["status"] == "PARTIAL" and r1["received_pieces"] == 1 and r1["received_weight_kg"] == 300 and r1["received_volume_dm3"] == 800,
              "partial receipt -> %s %s" % (st, r1))
        st, r1b = self.receipt(a1, 1, 300, 800, k1)
        check(st == 201 and r1b == r1, "idempotent receipt replay must return the stored body -> %s %s" % (st, r1b))
        n = self.pg_scalar("SELECT COUNT(*) FROM receipts WHERE awb = %s", (a1,))
        check(n == 1, "idempotent replay must not insert a second receipt, found %s" % n)
        st, b = self.receipt(a1, 3, 900, 2400, new_id("K"))
        check(st == 422 and err_code(b) == "OVER_RECEIPT", "over receipt -> %s %s" % (st, b))
        st, r2 = self.receipt(a1, 2, 600, 1600, new_id("K"))
        check(st == 201 and r2["status"] == "RECEIVED" and r2["received_pieces"] == 3, "completing receipt -> %s %s" % (st, r2))
        st, r3 = self.receipt(a2, 1, 250, 700, new_id("K"))
        check(st == 201 and r3["status"] == "PARTIAL", "partial receipt for second booking -> %s %s" % (st, r3))
        st, snap = self.freeze(fid)
        check(st == 201 and snap["version"] == 1, "freeze -> %s %s" % (st, snap))
        lines = snap["lines"]
        check(len(lines) == 2, "snapshot must contain only bookings with receipts: %s" % lines)
        check([l["awb"] for l in lines] == sorted([a1, a2]), "snapshot lines must be sorted by awb: %s" % lines)
        l1 = [l for l in lines if l["awb"] == a1][0]
        l2 = [l for l in lines if l["awb"] == a2][0]
        check((l1["pieces"], l1["weight_kg"], l1["volume_dm3"]) == (3, 900, 2400), "full receipt line wrong: %s" % l1)
        check((l2["pieces"], l2["weight_kg"], l2["volume_dm3"]) == (1, 250, 700), "partial received quantities must win over booked quantities: %s" % l2)
        doc = {"flight_id": fid, "lines": [{"awb": l["awb"], "pieces": l["pieces"], "weight_kg": l["weight_kg"], "volume_dm3": l["volume_dm3"]} for l in lines]}
        want = sha256_text(compact(doc))
        check(snap["sha256"] == want, "snapshot sha256 mismatch: got %s want %s" % (snap["sha256"], want))
        st, b = self.freeze(fid)
        check(st == 409 and err_code(b) == "ALREADY_FROZEN", "second freeze -> %s %s" % (st, b))
        st, b = self.receipt(a3, 1, 200, 500, new_id("K"))
        check(st == 409 and err_code(b) == "FLIGHT_FROZEN", "receipt after freeze -> %s %s" % (st, b))
        st, sg = http("GET", ACCEPTD + "/flights/%s/snapshot" % fid)
        check(st == 200 and sg["sha256"] == want, "snapshot readback -> %s %s" % (st, sg))
        return "partial receipt, idempotency, over-receipt and frozen snapshot checks"

    def g3_conservation(self):
        fid = new_id("G3")
        self.create_flight(fid)
        a1, a2, a3 = fid + "-A", fid + "-B", fid + "-X"
        self.set_clock("2026-03-01T09:00:00Z")
        for awb, pieces, weight, volume in [(a1, 2, 600, 1800), (a2, 1, 400, 900), (a3, 1, 100, 100)]:
            self.booking(awb, fid, pieces, weight, volume)
        for awb, pieces, weight, volume in [(a1, 2, 600, 1800), (a2, 1, 400, 900)]:
            st, body = self.receipt(awb, pieces, weight, volume, new_id("K"))
            check(st == 201 and body["status"] == "RECEIVED", "receipt %s -> %s %s" % (awb, st, body))
        st, snap = self.freeze(fid)
        check(st == 201, "freeze -> %s %s" % (st, snap))
        u1, u2, u3 = new_id("U"), new_id("U"), new_id("U")
        for uid in (u1, u2, u3):
            self.uld(uid, fid, "AKE")
        st, b = self.assign(fid, a1, u1, "P1")
        check(st == 201, "assign a1 -> %s %s" % (st, b))
        st, b = self.assign(fid, a1, u1, "P1")
        check(st == 409 and err_code(b) == "ALREADY_ASSIGNED", "duplicate assignment -> %s %s" % (st, b))
        n = self.pg_scalar("SELECT COUNT(*) FROM load_plan_items WHERE awb = %s", (a1,))
        check(n == 1, "duplicate assignment stored %s rows" % n)
        st, b = self.assign(fid, a3, u3, "P3")
        check(st == 422 and err_code(b) == "AWB_NOT_IN_SNAPSHOT", "awb outside snapshot -> %s %s" % (st, b))
        st, b = self.validate(fid)
        check(st == 422 and "PIECE_CONSERVATION" in b.get("errors", []), "incomplete plan must fail validation -> %s %s" % (st, b))
        st, b = self.assign(fid, a2, u2, "P2")
        check(st == 201, "assign a2 -> %s %s" % (st, b))
        st, b = self.validate(fid)
        check(st == 200 and b.get("ok") is True, "complete plan must validate -> %s %s" % (st, b))
        n = self.pg_scalar("SELECT COUNT(*) FROM load_plan_items WHERE flight_id = %s", (fid,))
        check(n == 2, "expected 2 plan items, found %s" % n)
        return "piece conservation and duplicate assignment checks"

    def g4_weights_volume(self):
        fid = new_id("G4")
        self.create_flight(fid)
        self.set_clock("2026-03-01T09:00:00Z")
        bookings = [("A", 1, 1440, 100), ("B", 1, 1441, 100), ("C", 1, 1701, 100), ("D", 1, 100, 3600), ("E", 1, 100, 3500)]
        awbs = {}
        for tag, pieces, weight, volume in bookings:
            awb = fid + "-" + tag
            awbs[tag] = awb
            self.booking(awb, fid, pieces, weight, volume)
            st, body = self.receipt(awb, pieces, weight, volume, new_id("K"))
            check(st == 201, "receipt %s -> %s %s" % (tag, st, body))
        st, snap = self.freeze(fid)
        check(st == 201, "freeze -> %s %s" % (st, snap))
        u1, u2, u3, u4, u5 = (new_id("U") for _ in range(5))
        self.uld(u1, fid, "AKE")
        st, b = self.assign(fid, awbs["A"], u1, "P4")
        check(st == 201, "AKE with 1440kg plus 60kg tare equals 1500kg -> %s %s" % (st, b))
        self.uld(u2, fid, "AKE")
        st, b = self.assign(fid, awbs["B"], u2, "P1")
        check(st == 422 and err_code(b) == "ULD_OVERWEIGHT", "tare must count toward ULD gross weight -> %s %s" % (st, b))
        self.uld(u3, fid, "PMC")
        st, b = self.assign(fid, awbs["C"], u3, "P2")
        check(st == 422 and err_code(b) == "POSITION_OVERWEIGHT", "position max weight must count ULD gross -> %s %s" % (st, b))
        self.uld(u4, fid, "AKE")
        st, b = self.assign(fid, awbs["D"], u4, "P2")
        check(st == 422 and err_code(b) == "ULD_OVER_VOLUME", "ULD volume limit -> %s %s" % (st, b))
        self.uld(u5, fid, "AKE")
        st, b = self.assign(fid, awbs["E"], u5, "P3")
        check(st == 201, "volume exactly at limit -> %s %s" % (st, b))
        return "tare-aware gross weight, position weight and volume boundaries"

    def g5_positions_isolation(self):
        fid = new_id("G5")
        self.create_flight(fid)
        self.set_clock("2026-03-01T09:00:00Z")
        awbs = {}
        spec = [("RX1", 100, "AMB", "RX"), ("CA1", 100, "AMB", "CA"), ("NONE1", 100, "AMB", "NONE"), ("CRT1", 100, "CRT", "NONE"), ("RX2", 100, "AMB", "RX")]
        for tag, weight, temp, dg in spec:
            awb = fid + "-" + tag
            awbs[tag] = awb
            self.booking(awb, fid, 1, weight, 100, temp=temp, dg=dg)
            st, body = self.receipt(awb, 1, weight, 100, new_id("K"))
            check(st == 201, "receipt %s -> %s %s" % (tag, st, body))
        st, snap = self.freeze(fid)
        check(st == 201, "freeze -> %s %s" % (st, snap))
        u = {}
        for key in ["u1", "u2", "u3", "u4", "u5"]:
            u[key] = new_id("U")
            self.uld(u[key], fid, "AKE")
        st, b = self.assign(fid, awbs["RX1"], u["u1"], "P1")
        check(st == 201, "RX in reefer P1 -> %s %s" % (st, b))
        st, b = self.assign(fid, awbs["CA1"], u["u1"], "P1")
        check(st == 422 and err_code(b) == "DG_ISOLATION", "CA with RX in same ULD -> %s %s" % (st, b))
        st, b = self.assign(fid, awbs["CA1"], u["u2"], "P2")
        check(st == 422 and err_code(b) == "DG_ISOLATION", "CA adjacent to RX -> %s %s" % (st, b))
        st, b = self.assign(fid, awbs["CA1"], u["u3"], "P4")
        check(st == 201, "CA at a non adjacent position -> %s %s" % (st, b))
        st, b = self.assign(fid, awbs["NONE1"], u["u4"], "P1")
        check(st == 409 and err_code(b) == "POSITION_OCCUPIED", "two ULDs at one position -> %s %s" % (st, b))
        st, b = self.assign(fid, awbs["NONE1"], u["u1"], "P2")
        check(st == 409 and err_code(b) == "ULD_POSITION_CONFLICT", "ULD rebound to another position -> %s %s" % (st, b))
        st, b = self.assign(fid, awbs["CRT1"], u["u5"], "P2")
        check(st == 422 and err_code(b) == "TEMP_INCOMPATIBLE", "CRT in non-reefer position -> %s %s" % (st, b))
        st, b = self.assign(fid, awbs["RX2"], u["u1"], "P1")
        check(st == 422 and err_code(b) == "DG_ISOLATION", "RX with RX in same ULD -> %s %s" % (st, b))
        return "position uniqueness and DG/temperature isolation checks"

    def g6_cg_envelope(self):
        suffix = secrets.token_hex(2)
        aircraft = "HID-" + suffix
        for pos, arm, maxw in [("H1", 100, 5000), ("H2", 98, 5000), ("H3", 99, 5000), ("H4", 20, 5000), ("H5", 300, 5000)]:
            self.pg("INSERT INTO aircraft_positions(aircraft_type, position, arm_cm, max_weight_kg, reefer) VALUES (%s,%s,%s,%s,false)", (aircraft, pos, arm, maxw))
        self.pg("INSERT INTO uld_types(uld_type, tare_kg, max_gross_kg, max_volume_dm3) VALUES ('HUL', 60, 5000, 50000) ON CONFLICT (uld_type) DO NOTHING")
        self.set_clock("2026-03-01T09:00:00Z")

        def case(tag, weight, position):
            fid = new_id("G6" + tag)
            self.create_flight(fid, aircraft=aircraft, dow=12000, dow_arm=100, mtow=20000, max_payload=8000, envelope=HIDDEN_ENV)
            awb = fid + "-A"
            self.booking(awb, fid, 1, weight, 100)
            st, body = self.receipt(awb, 1, weight, 100, new_id("K"))
            check(st == 201, "receipt %s -> %s %s" % (tag, st, body))
            st, snap = self.freeze(fid)
            check(st == 201, "freeze %s -> %s %s" % (tag, st, snap))
            uid = new_id("U")
            self.uld(uid, fid, "HUL")
            st, body = self.assign(fid, awb, uid, position)
            check(st == 201, "assign %s -> %s %s" % (tag, st, body))
            return fid

        f6a = case("A", 2940, "H1")   # W=15000, CG=100.00 cm, exactly on the closed envelope corner
        st, b = self.validate(f6a)
        check(st == 200 and b.get("ok") is True, "CG equal to closed envelope limit must pass -> %s %s" % (st, b))
        check(b.get("cg_centi_cm") == 10000 and b.get("lo_centi_cm") == 10000 and b.get("hi_centi_cm") == 10000,
              "CG report at corner wrong: %s" % b)
        f6b = case("B", 2940, "H2")   # W=15000, CG=99.60 cm, below the limit
        st, b = self.validate(f6b)
        check(st == 422 and "CG_OUT_OF_ENVELOPE" in b.get("errors", []), "CG below the envelope must fail -> %s %s" % (st, b))
        f6c = case("C", 540, "H4")    # W=12600, CG=96.19 cm, interpolated lower bound is 96.00 cm
        st, b = self.validate(f6c)
        check(st == 200 and b.get("ok") is True, "interpolated lower bound must accept CG 96.19 at 12600 kg -> %s %s" % (st, b))
        f6d = case("D", 540, "H5")    # W=12600, CG=109.52 cm, above the interpolated upper bound 104.00 cm
        st, b = self.validate(f6d)
        check(st == 422 and "CG_OUT_OF_ENVELOPE" in b.get("errors", []), "CG above the interpolated upper bound must fail -> %s %s" % (st, b))
        return "integer moment, closed bounds and piecewise-linear envelope interpolation"

    def g7_mtow(self):
        self.pg("INSERT INTO aircraft_positions(aircraft_type, position, arm_cm, max_weight_kg, reefer) VALUES ('HID7','Q1',100,5000,false),('HID7','Q2',200,5000,false) ON CONFLICT DO NOTHING")
        self.pg("INSERT INTO uld_types(uld_type, tare_kg, max_gross_kg, max_volume_dm3) VALUES ('HUL7', 100, 5000, 50000) ON CONFLICT (uld_type) DO NOTHING")
        self.set_clock("2026-03-01T09:00:00Z")
        fid = new_id("G7")
        self.create_flight(fid, aircraft="HID7", dow=12000, dow_arm=300, mtow=15000, max_payload=6000, envelope=WIDE_ENV)
        a1, a2, a3 = fid + "-A", fid + "-B", fid + "-C"
        for awb, weight in [(a1, 2899), (a2, 1), (a3, 1)]:
            self.booking(awb, fid, 1, weight, 100)
            st, body = self.receipt(awb, 1, weight, 100, new_id("K"))
            check(st == 201, "receipt %s -> %s %s" % (awb, st, body))
        st, snap = self.freeze(fid)
        check(st == 201, "freeze -> %s %s" % (st, snap))
        u1, u2 = new_id("U"), new_id("U")
        self.uld(u1, fid, "HUL7")
        self.uld(u2, fid, "HUL7")
        st, b = self.assign(fid, a1, u1, "Q1")
        check(st == 201, "payload below limit -> %s %s" % (st, b))
        st, b = self.assign(fid, a2, u1, "Q1")
        check(st == 201, "total weight exactly at MTOW -> %s %s" % (st, b))
        st, b = self.assign(fid, a3, u2, "Q2")
        check(st == 422 and err_code(b) == "MTOW_EXCEEDED", "total weight above MTOW -> %s %s" % (st, b))

        fid2 = new_id("G7P")
        self.create_flight(fid2, aircraft="HID7", dow=12000, dow_arm=300, mtow=20000, max_payload=2500, envelope=WIDE_ENV)
        b1, b2, b3 = fid2 + "-A", fid2 + "-B", fid2 + "-C"
        for awb, weight in [(b1, 2399), (b2, 1), (b3, 1)]:
            self.booking(awb, fid2, 1, weight, 100)
            st, body = self.receipt(awb, 1, weight, 100, new_id("K"))
            check(st == 201, "receipt %s -> %s %s" % (awb, st, body))
        st, snap = self.freeze(fid2)
        check(st == 201, "freeze -> %s %s" % (st, snap))
        v1, v2 = new_id("U"), new_id("U")
        self.uld(v1, fid2, "HUL7")
        self.uld(v2, fid2, "HUL7")
        st, b = self.assign(fid2, b1, v1, "Q1")
        check(st == 201, "payload below max payload -> %s %s" % (st, b))
        st, b = self.assign(fid2, b2, v1, "Q1")
        check(st == 201, "payload exactly at max payload -> %s %s" % (st, b))
        st, b = self.assign(fid2, b3, v2, "Q2")
        check(st == 422 and err_code(b) == "PAYLOAD_EXCEEDED", "payload above max payload -> %s %s" % (st, b))
        return "MTOW and maximum payload checks including exact boundaries"

    def g8_release(self):
        fid = new_id("G8")
        awbs = [fid + "-A", fid + "-B"]
        snap = self.prepare_release_flight(fid, awbs)
        self.set_clock("2026-03-01T09:30:00Z")
        key = new_id("R")
        st, rel = self.release(fid, key)
        check(st == 200, "release -> %s %s" % (st, rel))
        lines = rel["lines"]
        check([l["awb"] for l in lines] == sorted(awbs), "release lines must be sorted by awb")
        check(rel["sealed_at"] == "2026-03-01T09:30:00Z", "sealed_at must come from the injected clock: %s" % rel["sealed_at"])
        check(rel["snapshot_sha256"] == snap["sha256"], "release must reference the frozen snapshot hash")
        doc = {"flight_id": fid, "version": 1, "snapshot_sha256": rel["snapshot_sha256"], "sealed_at": rel["sealed_at"],
               "lines": [{"awb": l["awb"], "uld_id": l["uld_id"], "position": l["position"], "pieces": l["pieces"],
                          "weight_kg": l["weight_kg"], "volume_dm3": l["volume_dm3"], "dg_class": l["dg_class"]} for l in lines]}
        want = sha256_text(compact(doc))
        check(rel["manifest_sha256"] == want, "manifest sha mismatch: got %s want %s" % (rel["manifest_sha256"], want))
        check(rel.get("integrity_ok") is True, "integrity flag must be true")
        check(self.pg_scalar("SELECT COUNT(*) FROM releases WHERE flight_id = %s", (fid,)) == 1, "one release row expected")
        check(self.pg_scalar("SELECT COUNT(*) FROM release_lines rl JOIN releases r ON r.id = rl.release_id WHERE r.flight_id = %s", (fid,)) == 2, "two release lines expected")
        check(self.pg_scalar("SELECT COUNT(*) FROM outbox WHERE aggregate = %s AND event_type = 'ReleaseSealed'", (fid,)) == 1, "one outbox event expected")
        st, b = self.release(fid, key)
        check(st == 200 and b["manifest_sha256"] == rel["manifest_sha256"], "idempotent release replay -> %s %s" % (st, b))
        check(self.pg_scalar("SELECT COUNT(*) FROM releases WHERE flight_id = %s", (fid,)) == 1, "replay must not create a second release")
        st, b = self.release(fid, new_id("R"))
        check(st == 409 and err_code(b) == "ALREADY_SEALED", "new key on sealed flight -> %s %s" % (st, b))

        fid_inc = new_id("G8I")
        self.prepare_release_flight(fid_inc, [fid_inc + "-A", fid_inc + "-B"], assign_count=1)
        st, b = self.release(fid_inc, new_id("R"))
        check(st == 422 and err_code(b) == "PLAN_INVALID", "release of an incomplete plan -> %s %s" % (st, b))
        check(self.pg_scalar("SELECT COUNT(*) FROM releases WHERE flight_id = %s", (fid_inc,)) == 0, "invalid plan must not be sealed")

        fid_c = new_id("G8C")
        self.prepare_release_flight(fid_c, [fid_c + "-A", fid_c + "-B"])
        results = []
        barrier = threading.Barrier(2)

        def worker():
            barrier.wait()
            results.append(self.release(fid_c, new_id("R")))

        threads = [threading.Thread(target=worker) for _ in range(2)]
        for t in threads:
            t.start()
        for t in threads:
            t.join(timeout=40)
        codes = sorted(r[0] for r in results)
        check(codes == [200, 409], "concurrent release must yield exactly one 200 and one 409: %s" % results)
        check(self.pg_scalar("SELECT COUNT(*) FROM releases WHERE flight_id = %s", (fid_c,)) == 1, "concurrent release must store one row")
        check(self.pg_scalar("SELECT COUNT(*) FROM outbox WHERE aggregate = %s", (fid_c,)) == 1, "concurrent release must emit one outbox event")
        return "manifest integrity, idempotency, concurrency and plan validation on release"

    def g9_fault_atomicity(self):
        for point in ["after_release_insert", "after_release_lines", "after_outbox_insert"]:
            fid = new_id("G9")
            awbs = [fid + "-A", fid + "-B"]
            self.prepare_release_flight(fid, awbs)
            self.fault(point)
            key = new_id("R")
            st, b = self.release(fid, key)
            check(st == 500 and err_code(b) == "FAULT_INJECTED", "fault %s -> %s %s" % (point, st, b))
            self.fault("")
            check(self.pg_scalar("SELECT COUNT(*) FROM releases WHERE flight_id = %s", (fid,)) == 0, "fault %s left a release row" % point)
            check(self.pg_scalar("SELECT COUNT(*) FROM release_lines rl JOIN releases r ON r.id = rl.release_id WHERE r.flight_id = %s", (fid,)) == 0, "fault %s left release lines" % point)
            check(self.pg_scalar("SELECT COUNT(*) FROM outbox WHERE aggregate = %s", (fid,)) == 0, "fault %s left an outbox row" % point)
            st, b = self.release(fid, key)
            check(st == 200, "retry after clearing fault %s -> %s %s" % (point, st, b))
            check(self.pg_scalar("SELECT COUNT(*) FROM outbox WHERE aggregate = %s", (fid,)) == 1, "retry after fault must emit exactly one outbox event")
        return "release, release lines and outbox roll back together on injected faults"

    def g10_bridge_replay(self):
        st, b = http("POST", BRIDGED + "/sync", {})
        check(st == 200 and b["scanned"] == 7 and b["imported"] == 7 and b["skipped"] == 0 and b["pg_count"] == 7, "first sync -> %s %s" % (st, b))
        st, b = http("POST", BRIDGED + "/sync", {})
        check(st == 200 and b["imported"] == 0 and b["skipped"] == 7 and b["pg_count"] == 7, "second sync must be idempotent -> %s %s" % (st, b))
        sid = new_id("S1")
        e1, e2 = new_id("E"), new_id("E")
        req = {"snapshot_id": sid, "kind": "opening", "base_amount": 1000, "events": [{"event_id": e1, "delta": 50}, {"event_id": e2, "delta": -20}]}
        st, b = http("POST", BRIDGED + "/replay", req)
        check(st == 200 and b["applied"] == 2 and b["skipped"] == 0 and b["total_events"] == 2 and b["balance"] == 1030, "first replay -> %s %s" % (st, b))
        st, b = http("POST", BRIDGED + "/replay", req)
        check(st == 200 and b["applied"] == 0 and b["skipped"] == 2 and b["total_events"] == 2 and b["balance"] == 1030, "second replay must not apply deltas again -> %s %s" % (st, b))
        check(self.pg_scalar("SELECT COUNT(*) FROM ledger_events WHERE snapshot_id = %s", (sid,)) == 2, "ledger event rows changed on replay")
        st, b = http("POST", BRIDGED + "/replay", {"snapshot_id": sid, "kind": "opening", "base_amount": 1000, "events": [{"event_id": e1, "delta": 51}]})
        check(st == 409 and err_code(b) == "EVENT_CONFLICT", "event id reuse with a different delta -> %s %s" % (st, b))
        st, b = http("POST", BRIDGED + "/replay", {"snapshot_id": sid, "kind": "opening", "base_amount": 2000, "events": []})
        check(st == 409 and err_code(b) == "SNAPSHOT_CONFLICT", "snapshot id reuse with different base -> %s %s" % (st, b))
        st, b = http("GET", BRIDGED + "/replay/%s" % sid)
        check(st == 200 and b["balance"] == 1030 and b["total_events"] == 2, "replay state readback -> %s %s" % (st, b))
        st, b = http("POST", BRIDGED + "/reconcile", {})
        check(st == 200 and b["balanced"] is True and b["differences"] == 0 and b["legacy_total"] == 7 and b["pg_total"] == 7, "clean reconcile -> %s %s" % (st, b))
        self.my("INSERT INTO legacy_ledger(id, ref, flight_id, kind, amount_kg, checksum) VALUES (%s,%s,%s,%s,%s,%s)",
                (900, "LEG-0900", "TW102", "adjustment", 3, sha256_text("900|LEG-0900|TW102|adjustment|3")))
        st, b = http("POST", BRIDGED + "/reconcile", {})
        check(st == 200 and b["balanced"] is False and b["differences"] == 1 and b["missing"] == [900], "reconcile must surface a missing legacy row -> %s %s" % (st, b))
        st, b = http("POST", BRIDGED + "/sync", {})
        check(st == 200 and b["imported"] == 1 and b["scanned"] == 8, "sync with one new row -> %s %s" % (st, b))
        st, b = http("POST", BRIDGED + "/reconcile", {})
        check(st == 200 and b["balanced"] is True and b["differences"] == 0, "reconcile after sync -> %s %s" % (st, b))
        self.my("INSERT INTO legacy_ledger(id, ref, flight_id, kind, amount_kg, checksum) VALUES (%s,%s,%s,%s,%s,%s)",
                (901, "LEG-0901", "TW102", "adjustment", 4, "0" * 64))
        st, b = http("POST", BRIDGED + "/sync", {})
        check(st == 409 and err_code(b) == "LEGACY_CHECKSUM_MISMATCH", "sync must reject a corrupted legacy checksum -> %s %s" % (st, b))
        check(self.pg_scalar("SELECT COUNT(*) FROM ledger_entries WHERE legacy_id = 901") == 0, "corrupted legacy row must not be imported")
        st, b = http("POST", BRIDGED + "/reconcile", {})
        bad = 901 in b.get("missing", []) or 901 in b.get("checksum_mismatch", [])
        check(st == 200 and b["balanced"] is False and bad, "reconcile must surface the corrupted row -> %s %s" % (st, b))
        self.my("DELETE FROM legacy_ledger WHERE id IN (900, 901)")
        self.pg("DELETE FROM ledger_entries WHERE legacy_id IN (900, 901)")
        return "legacy sync, snapshot/event replay dedupe and reconciliation checks"

    def g11_cutover(self):
        row = self.my("INSERT INTO legacy_ledger(id, ref, flight_id, kind, amount_kg, checksum) VALUES (%s,%s,%s,%s,%s,%s)", (902, "LEG-0902", "TW102", "adjustment", 6, sha256_text("902|LEG-0902|TW102|adjustment|6")))
        rows = self.my("SELECT id, ref, flight_id, kind, amount_kg, checksum FROM legacy_ledger ORDER BY id")
        correct = sha256_text("".join("%d|%s|%s|%s|%d|%s\n" % (r[0], r[1], r[2], r[3], r[4], r[5]) for r in rows))
        st, b = http("POST", BRIDGED + "/cutover", {"expected_hash": "0" * 64})
        check(st == 409 and err_code(b) == "HASH_MISMATCH", "cutover with wrong hash -> %s %s" % (st, b))
        st, b = http("GET", BRIDGED + "/cutover")
        check(st == 200 and b["status"] != "COMPLETE", "wrong hash must not complete cutover -> %s %s" % (st, b))
        st, b = http("POST", BRIDGED + "/cutover", {"expected_hash": correct})
        check(st == 409 and err_code(b) == "SYNC_INCOMPLETE", "cutover before syncing row 902 -> %s %s" % (st, b))
        st, b = http("POST", BRIDGED + "/sync", {})
        check(st == 200 and b["imported"] == 1 and b["scanned"] == 8, "sync before cutover -> %s %s" % (st, b))
        st, b = http("POST", BRIDGED + "/cutover", {"expected_hash": correct})
        check(st == 200 and b["status"] == "COMPLETE" and b["computed_hash"] == correct and b["expected_hash"] == correct, "cutover -> %s %s" % (st, b))
        st, b = http("GET", BRIDGED + "/cutover")
        check(st == 200 and b["status"] == "COMPLETE" and b["computed_hash"] == correct and b["legacy_count"] == 8, "cutover state -> %s %s" % (st, b))
        st, b = http("GET", BRIDGED + "/legacy/3")
        pg_id = self.pg_scalar("SELECT id FROM ledger_entries WHERE legacy_id = 3")
        check(st == 200 and b["legacy_id"] == 3 and b["pg_id"] == pg_id and b["cutover_complete"] is True, "legacy back reference -> %s %s" % (st, b))
        st, b = http("GET", BRIDGED + "/legacy/9999")
        check(st == 404, "unknown legacy row -> %s %s" % (st, b))
        st, b = http("POST", BRIDGED + "/cutover", {"expected_hash": correct})
        check(st == 409 and err_code(b) == "ALREADY_CUTOVER", "second cutover -> %s %s" % (st, b))
        st, b = http("POST", BRIDGED + "/sync", {})
        check(st == 409 and err_code(b) == "CUTOVER_COMPLETE", "sync after cutover -> %s %s" % (st, b))
        return "hash mismatch refusal, sync completeness and legacy back references"

    def g12_restart_immutability(self):
        releases = self.pg("SELECT flight_id, manifest_sha256, sealed_at, idem_key FROM releases ORDER BY id")
        check(len(releases) >= 1, "no released flight found for restart check")
        checked = 0
        for rel in releases:
            fid = rel["flight_id"]
            st, b = self.get_release(fid)
            check(st == 200, "release readback after restart %s -> %s %s" % (fid, st, b))
            check(b["manifest_sha256"] == rel["manifest_sha256"], "manifest hash changed after restart for %s" % fid)
            doc = {"flight_id": fid, "version": b["version"], "snapshot_sha256": b["snapshot_sha256"], "sealed_at": b["sealed_at"],
                   "lines": [{"awb": l["awb"], "uld_id": l["uld_id"], "position": l["position"], "pieces": l["pieces"],
                              "weight_kg": l["weight_kg"], "volume_dm3": l["volume_dm3"], "dg_class": l["dg_class"]} for l in b["lines"]]}
            check(sha256_text(compact(doc)) == b["manifest_sha256"], "recomputed manifest differs from sealed hash for %s" % fid)
            check(b.get("integrity_ok") is True, "integrity flag false after restart for %s" % fid)
            check(b["sealed_at"] == rel["sealed_at"].strftime("%Y-%m-%dT%H:%M:%SZ"), "sealed_at changed after restart for %s" % fid)
            db_lines = self.pg("SELECT awb FROM release_lines rl JOIN releases r ON r.id = rl.release_id WHERE r.flight_id = %s ORDER BY awb", (fid,))
            check([l["awb"] for l in b["lines"]] == [x["awb"] for x in db_lines], "release line order mismatch for %s" % fid)
            st, replay = self.release(fid, rel["idem_key"])
            check(st == 200 and replay["manifest_sha256"] == rel["manifest_sha256"], "idempotent release replay after restart -> %s %s" % (st, replay))
            st, b2 = self.release(fid, new_id("R"))
            check(st == 409 and err_code(b2) == "ALREADY_SEALED", "new key after restart -> %s %s" % (st, b2))
            outbox = self.pg_scalar("SELECT COUNT(*) FROM outbox WHERE aggregate = %s AND event_type = 'ReleaseSealed'", (fid,))
            check(outbox == 1, "outbox changed after restart for %s: %s" % (fid, outbox))
            checked += 1
        self.set_clock("2026-03-01T11:00:00Z")
        for rel in releases:
            st, b = self.get_release(rel["flight_id"])
            check(st == 200 and b["sealed_at"] == rel["sealed_at"].strftime("%Y-%m-%dT%H:%M:%SZ"), "sealed_at must not follow the clock after sealing")
        return "sealed manifests unchanged after restart for %d flights" % checked


GROUPS_MAIN = [
    ("G1", "cutoff equality", "g1_cutoff"),
    ("G2", "partial receipt and frozen snapshot", "g2_receipt_freeze"),
    ("G3", "piece conservation and duplicate assignment", "g3_conservation"),
    ("G4", "tare, gross weight and volume", "g4_weights_volume"),
    ("G5", "positions and DG isolation", "g5_positions_isolation"),
    ("G6", "integer moment and envelope", "g6_cg_envelope"),
    ("G7", "MTOW and payload", "g7_mtow"),
    ("G8", "concurrent release and idempotency", "g8_release"),
    ("G9", "fault injection and outbox atomicity", "g9_fault_atomicity"),
    ("G10", "replay dedupe and reconciliation", "g10_bridge_replay"),
    ("G11", "hash refusal and legacy back reference", "g11_cutover"),
]
GROUPS_RESTART = [("G12", "sealed immutability after restart", "g12_restart_immutability")]


def plan():
    return GROUPS_MAIN + GROUPS_RESTART


def run_group(g, gid, title, method):
    started = time.time()
    try:
        detail = getattr(g, method)()
        return {"id": gid, "title": title, "ok": True, "detail": detail, "elapsed_ms": int((time.time() - started) * 1000)}
    except AssertionError as exc:
        return {"id": gid, "title": title, "ok": False, "detail": str(exc), "elapsed_ms": int((time.time() - started) * 1000)}
    except Exception as exc:  # noqa: BLE001
        return {"id": gid, "title": title, "ok": False, "detail": "%s: %s" % (type(exc).__name__, exc), "elapsed_ms": int((time.time() - started) * 1000)}


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--phase", choices=["main", "restart", "all"], default="all")
    parser.add_argument("--json-out", default="")
    args = parser.parse_args()
    g = Grader()
    selected = GROUPS_MAIN if args.phase == "main" else GROUPS_RESTART if args.phase == "restart" else plan()
    results = [run_group(g, gid, title, method) for gid, title, method in selected]
    passed = sum(1 for r in results if r["ok"])
    report = {"phase": args.phase, "passed": passed, "total": len(results), "groups": results}
    text = json.dumps(report, indent=2, ensure_ascii=False)
    if args.json_out:
        with open(args.json_out, "w", encoding="utf-8") as fh:
            fh.write(text + "\n")
    print(text)
    for r in results:
        sys.stderr.write("%s %s: %s\n" % ("PASS" if r["ok"] else "FAIL", r["id"], r["title"]))
        if not r["ok"]:
            sys.stderr.write("  %s\n" % r["detail"][:400])
    sys.exit(0 if passed == len(results) else 1)


if __name__ == "__main__":
    main()
