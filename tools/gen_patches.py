#!/usr/bin/env python3
"""Generate solution/reference.patch and mutants/Mxx.patch from the reference source.

Each mutant is one semantic change applied to the reference tree. The generator
asserts that every old snippet occurs exactly once so a patch cannot silently
degrade into a no-op.
"""
import difflib
import json
import pathlib

ROOT = pathlib.Path(__file__).resolve().parent.parent
REF = ROOT / "solution" / "reference" / "src"
SKEL = ROOT / "environment" / "app" / "src"
MUT = ROOT / "mutants"
MUT.mkdir(exist_ok=True)


def to_tabs(s):
    out = []
    for line in s.split("\n"):
        stripped = line.lstrip(" ")
        n = len(line) - len(stripped)
        out.append("\t" * (n // 4) + " " * (n % 4) + stripped)
    return "\n".join(out)


def unified(path, old_text, new_text, is_new=False):
    old_lines = old_text.splitlines(keepends=True)
    new_lines = new_text.splitlines(keepends=True)
    fromfile = "/dev/null" if is_new else "a/" + path
    tofile = "b/" + path
    diff = list(difflib.unified_diff(old_lines, new_lines, fromfile=fromfile, tofile=tofile, n=3))
    if not diff:
        return ""
    header = "diff --git a/%s b/%s\n" % (path, path)
    if is_new:
        header += "new file mode 100644\n"
    return header + "".join(diff)


# ---------------- reference.patch (skeleton -> reference) ----------------
patch_parts = []
for name in ["accept.go", "plan.go", "bridge.go"]:
    rel = "internal/api/" + name
    old = (SKEL / rel).read_text(encoding="utf-8")
    new = (REF / rel).read_text(encoding="utf-8")
    patch_parts.append(unified(rel, old, new))
rel = "internal/api/util.go"
patch_parts.append(unified(rel, "", (REF / rel).read_text(encoding="utf-8"), is_new=True))
(ROOT / "solution" / "reference.patch").write_text("".join(patch_parts), encoding="utf-8", newline="\n")

# ---------------- mutants ----------------
A = "internal/api/accept.go"
P = "internal/api/plan.go"
B = "internal/api/bridge.go"

MUTANTS = [
    {
        "id": "M01", "group": "G1", "file": A, "title": "cutoff accepts a receipt at the exact cutoff instant",
        "old": """
	if !now.Before(cutoff) {
		return newErr(409, "CUTOFF_CLOSED", map[string]any{"now": utcStamp(now), "cutoff_at": utcStamp(cutoff)}, "receipt cutoff has passed")
	}
""",
        "new": """
	if now.After(cutoff) {
		return newErr(409, "CUTOFF_CLOSED", map[string]any{"now": utcStamp(now), "cutoff_at": utcStamp(cutoff)}, "receipt cutoff has passed")
	}
""",
    },
    {
        "id": "M02", "group": "G2", "file": A, "title": "over-receipt tolerance raised so cumulative receipt can exceed the booking",
        "old": """
	if curPieces+req.Pieces > bookedPieces || curWeight+req.WeightKg > bookedWeight || curVolume+req.VolumeDm3 > bookedVolume {
""",
        "new": """
	if curPieces+req.Pieces > bookedPieces+1000 || curWeight+req.WeightKg > bookedWeight+1000 || curVolume+req.VolumeDm3 > bookedVolume+1000 {
""",
    },
    {
        "id": "M03", "group": "G2", "file": A, "title": "freeze snapshot also includes bookings with zero receipts",
        "old": """
	rows, err := tx.QueryContext(ctx, `SELECT b.awb, COALESCE(SUM(x.pieces),0), COALESCE(SUM(x.weight_kg),0), COALESCE(SUM(x.volume_dm3),0)
		FROM bookings b JOIN receipts x ON x.awb = b.awb
		WHERE b.flight_id = $1
		GROUP BY b.awb HAVING COALESCE(SUM(x.pieces),0) > 0
		ORDER BY b.awb`, flightID)
""",
        "new": """
	rows, err := tx.QueryContext(ctx, `SELECT b.awb, COALESCE(SUM(x.pieces),0), COALESCE(SUM(x.weight_kg),0), COALESCE(SUM(x.volume_dm3),0)
		FROM bookings b LEFT JOIN receipts x ON x.awb = b.awb
		WHERE b.flight_id = $1
		GROUP BY b.awb HAVING COALESCE(SUM(x.pieces),0) >= 0
		ORDER BY b.awb`, flightID)
""",
    },
    {
        "id": "M04", "group": "G2", "file": A, "title": "freeze snapshot records booked quantities instead of received quantities",
        "old": """
	rows, err := tx.QueryContext(ctx, `SELECT b.awb, COALESCE(SUM(x.pieces),0), COALESCE(SUM(x.weight_kg),0), COALESCE(SUM(x.volume_dm3),0)
		FROM bookings b JOIN receipts x ON x.awb = b.awb
""",
        "new": """
	rows, err := tx.QueryContext(ctx, `SELECT b.awb, b.pieces, b.weight_kg, b.volume_dm3
		FROM bookings b JOIN receipts x ON x.awb = b.awb
""",
    },
    {
        "id": "M05", "group": "G2", "file": A, "title": "receipt idempotency replay lookup disabled",
        "old": """
	if status, body, found, err := idemGet(ctx, tx, "receipt", key); err != nil {
		return err
	} else if found {
		if err := tx.Commit(); err != nil {
			return err
		}
		writeRawJSON(w, status, body)
		return nil
	}
""",
        "new": """
	// mutated: receipt idempotency replay disabled
""",
    },
    {
        "id": "M06", "group": "G2", "file": A, "title": "second freeze overwrites the existing snapshot",
        "old": """
	if err == nil {
		return newErr(409, "ALREADY_FROZEN", map[string]any{"flight_id": flightID, "version": existingVersion}, "flight is already frozen")
	}
""",
        "new": """
	if err == nil {
		if _, derr := tx.ExecContext(ctx, "DELETE FROM flight_snapshots WHERE flight_id = $1", flightID); derr != nil {
			return derr
		}
	}
""",
    },
    {
        "id": "M07", "group": "G3", "file": P, "title": "duplicate AWB assignment check disabled",
        "old": """
	if already {
		return newErr(409, "ALREADY_ASSIGNED", map[string]any{"awb": req.AWB}, "awb is already assigned")
	}
""",
        "new": """
	if false && already {
		return newErr(409, "ALREADY_ASSIGNED", map[string]any{"awb": req.AWB}, "awb is already assigned")
	}
""",
    },
    {
        "id": "M08", "group": "G3", "file": P, "title": "plan validation does not flag unplanned snapshot lines",
        "old": """
		if len(pi) == 0 {
			errs["PIECE_CONSERVATION"] = true
			continue
		}
""",
        "new": """
		if len(pi) == 0 {
			continue
		}
""",
    },
    {
        "id": "M09", "group": "G4", "file": P, "title": "ULD gross weight check omits the container tare",
        "old": """
	if tare+curWeight+line.WeightKg > maxGross {
""",
        "new": """
	if curWeight+line.WeightKg > maxGross {
""",
    },
    {
        "id": "M10", "group": "G4", "file": P, "title": "position max weight check effectively disabled",
        "old": """
	if tare+curWeight+line.WeightKg > pos.MaxWeightKg {
""",
        "new": """
	if tare+curWeight+line.WeightKg > pos.MaxWeightKg+1000000 {
""",
    },
    {
        "id": "M11", "group": "G5", "file": P, "title": "position occupancy check disabled so two ULDs share a position",
        "old": """
		if used {
			return newErr(409, "POSITION_OCCUPIED", map[string]any{"position": req.Position}, "position is already occupied by another uld")
		}
""",
        "new": """
		if false && used {
			return newErr(409, "POSITION_OCCUPIED", map[string]any{"position": req.Position}, "position is already occupied by another uld")
		}
""",
    },
    {
        "id": "M12", "group": "G5", "file": P, "title": "same-ULD dangerous goods isolation check removed",
        "old": """
	for _, c := range sameClasses {
		if dgConflict(dg, c) {
			return newErr(422, "DG_ISOLATION", map[string]any{"scope": "same_uld", "uld_id": req.UldID, "dg_class": dg, "other_class": c}, "dangerous goods classes must be isolated")
		}
	}
""",
        "new": """
	_ = sameClasses
""",
    },
    {
        "id": "M13", "group": "G5", "file": P, "title": "adjacent-position dangerous goods isolation check removed",
        "old": """
		for _, c := range nclasses {
			if dgConflict(dg, c) {
				return newErr(422, "DG_ISOLATION", map[string]any{"scope": "adjacent_position", "position": req.Position, "neighbor": npos, "dg_class": dg, "other_class": c}, "dangerous goods classes must be isolated from adjacent positions")
			}
		}
""",
        "new": """
		_ = nclasses
""",
    },
    {
        "id": "M14", "group": "G6", "file": P, "title": "CG moment excludes dry operating weight",
        "old": """
	moment := int64(fi.DowKg) * int64(fi.DowArmCm)
""",
        "new": """
	moment := int64(0)
""",
    },
    {
        "id": "M15", "group": "G6", "file": P, "title": "CG envelope bounds are treated as open intervals",
        "old": """
	if lhs < lo*int64(total) || lhs > hi*int64(total) {
""",
        "new": """
	if lhs <= lo*int64(total) || lhs >= hi*int64(total) {
""",
    },
    {
        "id": "M16", "group": "G6", "file": P, "title": "envelope interpolation replaced by the next envelope knot",
        "old": """
			dw := int64(b.WeightKg - a.WeightKg)
			lo := int64(a.LoCm)*100 + floorDiv(int64(b.LoCm-a.LoCm)*100*int64(weight-a.WeightKg), dw)
			hi := int64(a.HiCm)*100 + floorDiv(int64(b.HiCm-a.HiCm)*100*int64(weight-a.WeightKg), dw)
			return lo, hi
""",
        "new": """
			return int64(b.LoCm) * 100, int64(b.HiCm) * 100
""",
    },
    {
        "id": "M17", "group": "G6", "file": P, "title": "CG rounded to the nearest whole centimetre before envelope comparison",
        "old": """
	if lhs < lo*int64(total) || lhs > hi*int64(total) {
		errs["CG_OUT_OF_ENVELOPE"] = true
	}
""",
        "new": """
	cgRounded := (lhs + int64(total)*50) / (int64(total) * 100)
	if cgRounded < lo/100 || cgRounded > hi/100 {
		errs["CG_OUT_OF_ENVELOPE"] = true
	}
""",
    },
    {
        "id": "M18", "group": "G7", "file": P, "title": "maximum takeoff weight check effectively disabled",
        "old": """
	if fi.DowKg+payloadAfter > fi.MtowKg {
""",
        "new": """
	if fi.DowKg+payloadAfter > fi.MtowKg+1000000 {
""",
    },
    {
        "id": "M19", "group": "G8", "file": P, "title": "release skips load plan validation",
        "old": """
	if !report.OK {
		return newErr(422, "PLAN_INVALID", map[string]any{"errors": report.Errors, "report": report}, "load plan is not valid")
	}
""",
        "new": """
	if false && !report.OK {
		return newErr(422, "PLAN_INVALID", map[string]any{"errors": report.Errors, "report": report}, "load plan is not valid")
	}
""",
    },
    {
        "id": "M20", "group": "G8", "file": P, "title": "release idempotency replay lookup disabled",
        "old": """
	if status, body, found, err := idemGet(ctx, tx, "release", key); err != nil {
		return err
	} else if found {
		if err := tx.Commit(); err != nil {
			return err
		}
		writeRawJSON(w, status, body)
		return nil
	}
""",
        "new": """
	// mutated: release idempotency replay disabled
""",
    },
    {
        "id": "M21", "group": "G8", "file": P, "title": "manifest document claims version 2 while the stored release is version 1",
        "old": """
	manifest := manifestDoc{FlightID: flightID, Version: 1, SnapshotSHA256: report.SnapshotSHA256, SealedAt: utcStamp(now), Lines: lines}
""",
        "new": """
	manifest := manifestDoc{FlightID: flightID, Version: 2, SnapshotSHA256: report.SnapshotSHA256, SealedAt: utcStamp(now), Lines: lines}
""",
    },
    {
        "id": "M22", "group": "G9", "file": P, "title": "fault injection is never reported",
        "old": """
	return n > 0, nil
}
""",
        "new": """
	return false, nil
}
""",
    },
    {
        "id": "M23", "group": "G8", "file": P, "title": "manifest digest hashes only the flight id",
        "old": """
	manifestSHA := sha256Hex(manBytes)
""",
        "new": """
	manifestSHA := sha256Hex([]byte(flightID))
""",
    },
    {
        "id": "M24", "group": "G8", "file": P, "title": "release does not write the outbox event",
        "old": """
	if _, err := tx.ExecContext(ctx, "INSERT INTO outbox(event_type, aggregate, payload, created_at) VALUES ('ReleaseSealed', $1, $2::jsonb, $3)", flightID, string(manBytes), now); err != nil {
		return err
	}
""",
        "new": """
	// mutated: outbox event omitted
""",
    },
    {
        "id": "M25", "group": "G9", "file": P, "title": "outbox event is written outside the sealing transaction",
        "old": """
	if _, err := tx.ExecContext(ctx, "INSERT INTO outbox(event_type, aggregate, payload, created_at) VALUES ('ReleaseSealed', $1, $2::jsonb, $3)", flightID, string(manBytes), now); err != nil {
		return err
	}
""",
        "new": """
	if _, err := s.pg.ExecContext(ctx, "INSERT INTO outbox(event_type, aggregate, payload, created_at) VALUES ('ReleaseSealed', $1, $2::jsonb, $3)", flightID, string(manBytes), now); err != nil {
		return err
	}
""",
    },
    {
        "id": "M26", "group": "G10", "file": B, "title": "legacy sync imports rows without verifying their checksums",
        "old": """
	for _, row := range rows {
		computed := legacyChecksum(row)
		if computed != row.Checksum {
			return newErr(409, "LEGACY_CHECKSUM_MISMATCH", map[string]any{"legacy_id": row.ID, "expected": row.Checksum, "computed": computed}, "legacy row checksum does not match its content")
		}
	}
	tx, err := s.pg.BeginTx(ctx, nil)
""",
        "new": """
	tx, err := s.pg.BeginTx(ctx, nil)
""",
    },
    {
        "id": "M27", "group": "G10", "file": B, "title": "replaying an existing event adds its delta again",
        "old": """
			skipped++
			continue
		}
		if !errors.Is(err, sql.ErrNoRows) {
""",
        "new": """
			if _, uerr := tx.ExecContext(ctx, "UPDATE ledger_events SET delta = delta + $2 WHERE event_id = $1", ev.EventID, ev.Delta); uerr != nil {
				return uerr
			}
			skipped++
			continue
		}
		if !errors.Is(err, sql.ErrNoRows) {
""",
    },
    {
        "id": "M28", "group": "G10", "file": B, "title": "reconciliation always reports a balanced ledger",
        "old": """
	differences := len(missing) + len(mismatch) + len(extra)
	writeJSON(w, 200, map[string]any{"balanced": differences == 0, "differences": differences, "legacy_total": len(rows), "pg_total": len(pgOrder), "missing": missing, "checksum_mismatch": mismatch, "extra": extra})
""",
        "new": """
	differences := 0
	missing = []int64{}
	mismatch = []int64{}
	extra = []int64{}
	writeJSON(w, 200, map[string]any{"balanced": true, "differences": differences, "legacy_total": len(rows), "pg_total": len(pgOrder), "missing": missing, "checksum_mismatch": mismatch, "extra": extra})
""",
    },
    {
        "id": "M29", "group": "G11", "file": B, "title": "cutover ignores the caller supplied expected hash",
        "old": """
	computed := legacyHash(rows)
	if req.ExpectedHash != computed {
		return newErr(409, "HASH_MISMATCH", map[string]any{"expected_hash": req.ExpectedHash, "computed_hash": computed}, "expected hash does not match the legacy ledger")
	}
""",
        "new": """
	computed := legacyHash(rows)
""",
    },
    {
        "id": "M30", "group": "G11", "file": B, "title": "cutover completes without verifying that every legacy row was imported",
        "old": """
	for _, row := range rows {
		var pgChecksum string
		err := tx.QueryRowContext(ctx, "SELECT checksum FROM ledger_entries WHERE legacy_id = $1", row.ID).Scan(&pgChecksum)
		if errors.Is(err, sql.ErrNoRows) {
			return newErr(409, "SYNC_INCOMPLETE", map[string]any{"legacy_id": row.ID}, "legacy row has not been imported")
		}
		if err != nil {
			return err
		}
		if pgChecksum != row.Checksum {
			return newErr(409, "RECONCILE_MISMATCH", map[string]any{"legacy_id": row.ID}, "imported row differs from the legacy row")
		}
	}
""",
        "new": """
	// mutated: cutover does not verify imported rows
""",
    },
    {
        "id": "M31", "group": "G11", "file": B, "title": "legacy back-reference omits the legacy id",
        "old": """
	out := map[string]any{"pg_id": pgID, "legacy_id": legacyID, "source": source, "ref": ref, "flight_id": flightID, "kind": kind, "amount_kg": amount, "checksum": checksum, "applied_at": utcStamp(appliedAt), "cutover_complete": status == "COMPLETE", "cutover_at": nil}
""",
        "new": """
	_ = legacyID
	out := map[string]any{"pg_id": pgID, "legacy_id": int64(0), "source": source, "ref": ref, "flight_id": flightID, "kind": kind, "amount_kg": amount, "checksum": checksum, "applied_at": utcStamp(appliedAt), "cutover_complete": status == "COMPLETE", "cutover_at": nil}
""",
    },
    {
        "id": "M32", "group": "G12", "file": P, "title": "sealed manifest lines are read back in descending AWB order",
        "old": """
	rows, err := s.pg.QueryContext(ctx, "SELECT awb, uld_id, position, pieces, weight_kg, volume_dm3, dg_class FROM release_lines WHERE release_id = $1 ORDER BY awb", releaseID)
""",
        "new": """
	rows, err := s.pg.QueryContext(ctx, "SELECT awb, uld_id, position, pieces, weight_kg, volume_dm3, dg_class FROM release_lines WHERE release_id = $1 ORDER BY awb DESC", releaseID)
""",
    },
]

specs = []
for m in MUTANTS:
    src_path = REF / m["file"]
    src = src_path.read_text(encoding="utf-8")
    old = to_tabs(m["old"].strip("\n"))
    new = to_tabs(m["new"].strip("\n"))
    occurrences = src.count(old)
    if occurrences != 1:
        raise SystemExit("mutant %s: old snippet occurs %d times in %s" % (m["id"], occurrences, m["file"]))
    mutated = src.replace(old, new)
    patch = unified(m["file"], src, mutated)
    if not patch:
        raise SystemExit("mutant %s produced an empty patch" % m["id"])
    (MUT / (m["id"] + ".patch")).write_text(patch, encoding="utf-8", newline="\n")
    specs.append({"id": m["id"], "group": m["group"], "file": m["file"], "title": m["title"], "patch": "mutants/%s.patch" % m["id"]})

(MUT / "specs.json").write_text(json.dumps({"count": len(specs), "mutants": specs}, indent=2) + "\n", encoding="utf-8", newline="\n")
print("PATCHES_GENERATED ref_files=4 mutants=%d" % len(specs))