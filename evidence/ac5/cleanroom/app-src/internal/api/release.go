package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
)

type releaseLine struct {
	AWB       string "json:\"awb\""
	UldID     string "json:\"uld_id\""
	Position  string "json:\"position\""
	Pieces    int64  "json:\"pieces\""
	WeightKg  int64  "json:\"weight_kg\""
	VolumeDm3 int64  "json:\"volume_dm3\""
	DGClass   string "json:\"dg_class\""
}

type manifestDoc struct {
	FlightID       string        "json:\"flight_id\""
	Version        int64         "json:\"version\""
	SnapshotSHA256 string        "json:\"snapshot_sha256\""
	SealedAt       string        "json:\"sealed_at\""
	Lines          []releaseLine "json:\"lines\""
}

type releaseView struct {
	FlightID       string        "json:\"flight_id\""
	Version        int64         "json:\"version\""
	ManifestSHA256 string        "json:\"manifest_sha256\""
	SnapshotSHA256 string        "json:\"snapshot_sha256\""
	SealedAt       string        "json:\"sealed_at\""
	Lines          []releaseLine "json:\"lines\""
	IntegrityOK    bool          "json:\"integrity_ok\""
}

func buildReleaseLines(ctx context.Context, q querier, s *schemaInfo, f *flightInfo, snap *snapshot, bookings map[string]bookingInfo) ([]releaseLine, error) {
	ulds, err := loadUlds(ctx, q, s, f.FlightID)
	if err != nil {
		return nil, err
	}
	items, err := loadFlightItems(ctx, q, s, f.FlightID, ulds, bookings)
	if err != nil {
		return nil, err
	}
	posByUld := map[string]*string{}
	for _, u := range ulds {
		posByUld[u.UldID] = u.Position
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].AWB != items[j].AWB {
			return items[i].AWB < items[j].AWB
		}
		return items[i].UldID < items[j].UldID
	})
	lines := make([]releaseLine, 0, len(items))
	for _, it := range items {
		pos := it.Position
		if pos == "" {
			if p := posByUld[it.UldID]; p != nil {
				pos = *p
			}
		}
		lines = append(lines, releaseLine{
			AWB: it.AWB, UldID: it.UldID, Position: pos, Pieces: it.Pieces,
			WeightKg: it.WeightKg, VolumeDm3: it.VolumeDm3, DGClass: bookings[it.AWB].DGClass,
		})
	}
	return lines, nil
}

func handleRelease(db *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		key, ke := idemKeyFrom(r)
		if ke != nil {
			writeErr(w, ke)
			return
		}
		ctx := r.Context()
		flightID := r.PathValue("flight_id")
		s, err := loadSchema(ctx, db)
		if err != nil {
			writeInternal(w, err)
			return
		}
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			writeInternal(w, err)
			return
		}
		defer tx.Rollback()
		if err := advisoryLock(ctx, tx, "release:"+key); err != nil {
			writeInternal(w, err)
			return
		}
		f, err := getFlight(ctx, tx, s, flightID, true)
		if err != nil {
			writeInternal(w, err)
			return
		}
		if f == nil {
			writeErr(w, newErr(404, "FLIGHT_NOT_FOUND", "flight not found"))
			return
		}
		if stored, ok, err := getIdem(ctx, tx, s, "release", key); err != nil {
			writeInternal(w, err)
			return
		} else if ok {
			_ = tx.Commit()
			writeRaw(w, stored.Status, stored.Body)
			return
		}
		released, err := releaseExists(ctx, tx, s, flightID)
		if err != nil {
			writeInternal(w, err)
			return
		}
		if released {
			writeErr(w, newErr(409, "ALREADY_SEALED", "flight is already sealed"))
			return
		}
		snap, err := getSnapshot(ctx, tx, s, flightID)
		if err != nil {
			writeInternal(w, err)
			return
		}
		if snap == nil {
			writeErr(w, newErr(409, "NOT_FROZEN", "flight has no snapshot"))
			return
		}
		report, err := buildReport(ctx, tx, s, f, snap)
		if err != nil {
			writeInternal(w, err)
			return
		}
		if !report.OK {
			writeErr(w, &apiError{Status: 422, Code: "PLAN_INVALID", Message: "plan is not valid", Details: struct {
				Errors []string    "json:\"errors\""
				Report *planReport "json:\"report\""
			}{report.Errors, report}})
			return
		}
		now, err := getClock(ctx, tx, s)
		if err != nil {
			writeInternal(w, err)
			return
		}
		bookings, err := loadBookings(ctx, tx, s)
		if err != nil {
			writeInternal(w, err)
			return
		}
		lines, err := buildReleaseLines(ctx, tx, s, f, snap, bookings)
		if err != nil {
			writeInternal(w, err)
			return
		}
		if lines == nil {
			lines = []releaseLine{}
		}
		sealedAt := fmtTS(now)
		doc := manifestDoc{FlightID: flightID, Version: 1, SnapshotSHA256: snap.SHA256, SealedAt: sealedAt, Lines: lines}
		docBytes, _ := json.Marshal(doc)
		manifestSHA := sha256Hex(docBytes)
		relID, err := insertRow(ctx, tx, s, "releases", []insCol{
			{Name: "flight_id", Cands: colFlightID(), Val: flightID, Required: true},
			{Name: "version", Val: 1, Required: true},
			{Name: "manifest_sha256", Cands: []string{"manifest_hash", "sha256"}, Val: manifestSHA, Required: true},
			{Name: "snapshot_sha256", Cands: []string{"snapshot_hash", "snapshot_sha"}, Val: snap.SHA256, Required: true},
			{Name: "sealed_at", Cands: []string{"sealed"}, Val: now, Required: true},
			{Name: "idem_key", Cands: []string{"idempotency_key"}, Val: key, Required: true},
			{Name: "manifest", Cands: []string{"manifest_json", "document"}, Val: string(docBytes), Required: false},
			{Name: "created_at", Cands: []string{"created"}, Val: now, Required: false},
		}, "id")
		if err != nil {
			writeInternal(w, err)
			return
		}
		if faulted, err := hasFault(ctx, tx, s, "after_release_insert"); err != nil {
			writeInternal(w, err)
			return
		} else if faulted {
			writeErr(w, newErr(500, "FAULT_INJECTED", "fault injected after release insert"))
			return
		}
		for _, ln := range lines {
			_, err := insertRow(ctx, tx, s, "release_lines", []insCol{
				{Name: "release_id", Cands: []string{"release"}, Val: relID, Required: false},
				{Name: "flight_id", Cands: []string{"flight"}, Val: flightID, Required: false},
				{Name: "awb", Cands: []string{"airwaybill"}, Val: ln.AWB, Required: true},
				{Name: "uld_id", Cands: []string{"uld"}, Val: ln.UldID, Required: true},
				{Name: "position", Cands: []string{"pos"}, Val: ln.Position, Required: true},
				{Name: "pieces", Cands: []string{"piece_count"}, Val: ln.Pieces, Required: true},
				{Name: "weight_kg", Cands: []string{"weight"}, Val: ln.WeightKg, Required: true},
				{Name: "volume_dm3", Cands: []string{"volume"}, Val: ln.VolumeDm3, Required: true},
				{Name: "dg_class", Cands: []string{"dangerous_goods_class"}, Val: ln.DGClass, Required: true},
			})
			if err != nil {
				writeInternal(w, err)
				return
			}
		}
		if faulted, err := hasFault(ctx, tx, s, "after_release_lines"); err != nil {
			writeInternal(w, err)
			return
		} else if faulted {
			writeErr(w, newErr(500, "FAULT_INJECTED", "fault injected after release lines"))
			return
		}
		if _, err := insertRow(ctx, tx, s, "outbox", []insCol{
			{Name: "event_type", Cands: []string{"type", "event"}, Val: "ReleaseSealed", Required: true},
			{Name: "aggregate", Cands: []string{"aggregate_id", "aggregate_key", "stream"}, Val: flightID, Required: true},
			{Name: "payload", Cands: []string{"body", "data"}, Val: string(docBytes), Required: true},
			{Name: "created_at", Cands: []string{"created"}, Val: now, Required: true},
		}); err != nil {
			writeInternal(w, err)
			return
		}
		if faulted, err := hasFault(ctx, tx, s, "after_outbox_insert"); err != nil {
			writeInternal(w, err)
			return
		} else if faulted {
			writeErr(w, newErr(500, "FAULT_INJECTED", "fault injected after outbox insert"))
			return
		}
		resp := releaseView{
			FlightID: flightID, Version: 1, ManifestSHA256: manifestSHA, SnapshotSHA256: snap.SHA256,
			SealedAt: sealedAt, Lines: lines, IntegrityOK: true,
		}
		body, _ := json.Marshal(resp)
		if err := putIdem(ctx, tx, s, "release", key, 200, body, now); err != nil {
			writeInternal(w, err)
			return
		}
		if err := tx.Commit(); err != nil {
			writeInternal(w, err)
			return
		}
		writeRaw(w, 200, body)
	}
}

func hasFault(ctx context.Context, q querier, s *schemaInfo, point string) (bool, error) {
	tbl := s.FindT("fault_injection")
	if tbl == "" {
		return false, nil
	}
	ptCol := s.C("fault_injection", "point", "name")
	if ptCol == "" {
		ptCol = "point"
	}
	rows, err := queryMaps(ctx, q, "SELECT * FROM "+qi(tbl)+" WHERE "+qi(ptCol)+" = $1 LIMIT 1", point)
	if err != nil {
		return false, err
	}
	return len(rows) > 0, nil
}

func handleGetRelease(db *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		flightID := r.PathValue("flight_id")
		s, err := loadSchema(ctx, db)
		if err != nil {
			writeInternal(w, err)
			return
		}
		tbl := s.FindT("releases")
		if tbl == "" {
			writeErr(w, newErr(404, "NO_RELEASE", "flight has not been released"))
			return
		}
		fidCol := s.C("releases", "flight_id", "flight")
		rel, ok, err := oneRow(ctx, db, "SELECT * FROM "+qi(tbl)+" WHERE "+qi(fidCol)+" = $1 LIMIT 1", flightID)
		if err != nil {
			writeInternal(w, err)
			return
		}
		if !ok {
			writeErr(w, newErr(404, "NO_RELEASE", "flight has not been released"))
			return
		}
		verCol := s.C("releases", "version")
		ver := int64(1)
		if verCol != "" {
			ver = rel.Int(verCol)
		}
		relIDCol := s.C("releases", "id")
		relID := rel.Int(relIDCol)
		manifestSHA := rel.Str(s.C("releases", "manifest_sha256", "manifest_hash", "sha256"))
		snapshotSHA := rel.Str(s.C("releases", "snapshot_sha256", "snapshot_hash", "snapshot_sha"))
		sealedAt := rel.Time(s.C("releases", "sealed_at", "sealed"))
		lTbl := s.FindT("release_lines")
		var lines []releaseLine
		if lTbl != "" {
			lFID := s.C("release_lines", "flight_id", "flight")
			lRID := s.C("release_lines", "release_id", "release")
			var rows []row
			if lFID != "" {
				rows, err = queryMaps(ctx, db, "SELECT * FROM "+qi(lTbl)+" WHERE "+qi(lFID)+" = $1", flightID)
			} else if lRID != "" && relIDCol != "" {
				rows, err = queryMaps(ctx, db, "SELECT * FROM "+qi(lTbl)+" WHERE "+qi(lRID)+" = $1", relID)
			} else {
				rows, err = queryMaps(ctx, db, "SELECT * FROM "+qi(lTbl))
			}
			if err != nil {
				writeInternal(w, err)
				return
			}
			for _, rr := range rows {
				lines = append(lines, releaseLine{
					AWB:       rr.Str(s.C("release_lines", "awb", "airwaybill")),
					UldID:     rr.Str(s.C("release_lines", "uld_id", "uld")),
					Position:  rr.Str(s.C("release_lines", "position", "pos")),
					Pieces:    rr.Int(s.C("release_lines", "pieces", "piece_count")),
					WeightKg:  rr.Int(s.C("release_lines", "weight_kg", "weight")),
					VolumeDm3: rr.Int(s.C("release_lines", "volume_dm3", "volume")),
					DGClass:   rr.Str(s.C("release_lines", "dg_class", "dangerous_goods_class")),
				})
			}
		}
		sort.Slice(lines, func(i, j int) bool { return lines[i].AWB < lines[j].AWB })
		if lines == nil {
			lines = []releaseLine{}
		}
		doc := manifestDoc{FlightID: flightID, Version: ver, SnapshotSHA256: snapshotSHA, SealedAt: fmtTS(sealedAt), Lines: lines}
		docBytes, _ := json.Marshal(doc)
		computed := sha256Hex(docBytes)
		writeJSON(w, 200, releaseView{
			FlightID: flightID, Version: ver, ManifestSHA256: manifestSHA, SnapshotSHA256: snapshotSHA,
			SealedAt: fmtTS(sealedAt), Lines: lines, IntegrityOK: computed == manifestSHA,
		})
	}
}

func handlePutFault(db *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Point string "json:\"point\""
		}
		if e := decodeJSONBody(r, &req); e != nil {
			writeErr(w, e)
			return
		}
		ctx := r.Context()
		s, err := loadSchema(ctx, db)
		if err != nil {
			writeInternal(w, err)
			return
		}
		tbl := s.FindT("fault_injection")
		if tbl == "" {
			writeJSON(w, 200, map[string]any{"faults": []string{}})
			return
		}
		ptCol := s.C("fault_injection", "point", "name")
		if ptCol == "" {
			ptCol = "point"
		}
		if req.Point == "" {
			if _, err := db.ExecContext(ctx, "DELETE FROM "+qi(tbl)); err != nil {
				writeInternal(w, err)
				return
			}
		} else {
			_, exists, err := oneRow(ctx, db, "SELECT * FROM "+qi(tbl)+" WHERE "+qi(ptCol)+" = $1 LIMIT 1", req.Point)
			if err != nil {
				writeInternal(w, err)
				return
			}
			if !exists {
				if _, err := db.ExecContext(ctx, "INSERT INTO "+qi(tbl)+" ("+qi(ptCol)+") VALUES ($1)", req.Point); err != nil {
					writeInternal(w, err)
					return
				}
			}
		}
		rows, err := queryMaps(ctx, db, "SELECT * FROM "+qi(tbl))
		if err != nil {
			writeInternal(w, err)
			return
		}
		faults := make([]string, 0, len(rows))
		for _, rr := range rows {
			faults = append(faults, rr.Str(ptCol))
		}
		sort.Strings(faults)
		writeJSON(w, 200, map[string]any{"faults": faults})
	}
}

var _ = fmt.Sprintf
