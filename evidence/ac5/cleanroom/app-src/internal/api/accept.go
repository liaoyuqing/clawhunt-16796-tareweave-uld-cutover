package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"
)

func writeInternal(w http.ResponseWriter, err error) {
	writeErr(w, newErr(500, "INTERNAL", fmt.Sprintf("internal error: %v", err)))
}

type bookingView struct {
	AWB               string `json:"awb"`
	FlightID          string `json:"flight_id"`
	Pieces            int64  `json:"pieces"`
	WeightKg          int64  `json:"weight_kg"`
	VolumeDm3         int64  `json:"volume_dm3"`
	TempClass         string `json:"temp_class"`
	DGClass           string `json:"dg_class"`
	Status            string `json:"status"`
	ReceivedPieces    int64  `json:"received_pieces"`
	ReceivedWeightKg  int64  `json:"received_weight_kg"`
	ReceivedVolumeDm3 int64  `json:"received_volume_dm3"`
	CreatedAt         string `json:"created_at,omitempty"`
}

type snapshotView struct {
	FlightID string         `json:"flight_id"`
	Version  int64          `json:"version"`
	FrozenAt string         `json:"frozen_at"`
	SHA256   string         `json:"sha256"`
	Lines    []snapshotLine `json:"lines"`
}

func RegisterAccept(mux *http.ServeMux, db *sql.DB, _ *sql.DB) {
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]any{"ok": true, "service": "acceptd", "implemented": true})
	})
	mux.HandleFunc("PUT /admin/clock", handlePutClock(db))
	mux.HandleFunc("POST /bookings", handleCreateBooking(db))
	mux.HandleFunc("GET /bookings/{awb}", handleGetBooking(db))
	mux.HandleFunc("POST /receipts", handleCreateReceipt(db))
	mux.HandleFunc("POST /flights/{flight_id}/freeze", handleFreeze(db))
	mux.HandleFunc("GET /flights/{flight_id}/snapshot", handleGetSnapshot(db))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeErr(w, newErr(404, "NOT_FOUND", "not found"))
	})
}

func handlePutClock(db *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Now string `json:"now"`
		}
		if e := decodeJSONBody(r, &req); e != nil {
			writeErr(w, e)
			return
		}
		t, ok := parseTS(req.Now)
		if !ok {
			writeErr(w, newErr(400, "BAD_CLOCK", "now must be an RFC3339 timestamp"))
			return
		}
		s, err := loadSchema(r.Context(), db)
		if err != nil {
			writeInternal(w, err)
			return
		}
		tbl := s.FindT("clock")
		if tbl == "" {
			writeInternal(w, fmt.Errorf("clock table not found"))
			return
		}
		col := s.C("clock", "now_ts", "now", "value", "ts", "current_time", "clock")
		if col == "" {
			col = "now"
		}
		if _, err := db.ExecContext(r.Context(), "UPDATE "+qi(tbl)+" SET "+qi(col)+" = $1", t); err != nil {
			writeInternal(w, err)
			return
		}
		writeJSON(w, 200, map[string]any{"now": fmtTS(t)})
	}
}

func validTemp(t string) bool {
	switch t {
	case "AMB", "CRT", "FRZ":
		return true
	}
	return false
}

func validDG(t string) bool {
	switch t {
	case "NONE", "RX", "CA", "CO", "ID":
		return true
	}
	return false
}

func handleCreateBooking(db *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			AWB       string `json:"awb"`
			FlightID  string `json:"flight_id"`
			Pieces    *int64 `json:"pieces"`
			WeightKg  *int64 `json:"weight_kg"`
			VolumeDm3 *int64 `json:"volume_dm3"`
			TempClass string `json:"temp_class"`
			DGClass   string `json:"dg_class"`
		}
		if e := decodeJSONBody(r, &req); e != nil {
			writeErr(w, e)
			return
		}
		awb := strings.TrimSpace(req.AWB)
		if utf8.RuneCountInString(awb) < 1 || utf8.RuneCountInString(awb) > 32 ||
			req.FlightID == "" ||
			req.Pieces == nil || *req.Pieces <= 0 ||
			req.WeightKg == nil || *req.WeightKg <= 0 ||
			req.VolumeDm3 == nil || *req.VolumeDm3 <= 0 ||
			!validTemp(req.TempClass) || !validDG(req.DGClass) {
			writeErr(w, newErr(422, "VALIDATION", "invalid booking fields"))
			return
		}
		ctx := r.Context()
		s, err := loadSchema(ctx, db)
		if err != nil {
			writeInternal(w, err)
			return
		}
		if f, err := getFlight(ctx, db, s, req.FlightID, false); err != nil {
			writeInternal(w, err)
			return
		} else if f == nil {
			writeErr(w, newErr(404, "FLIGHT_NOT_FOUND", "flight not found"))
			return
		}
		now, err := getClock(ctx, db, s)
		if err != nil {
			writeInternal(w, err)
			return
		}
		cols := []insCol{
			{Name: "awb", Cands: colAWB(), Val: awb, Required: true},
			{Name: "flight_id", Cands: colFlightID(), Val: req.FlightID, Required: true},
			{Name: "pieces", Cands: colPieces(), Val: *req.Pieces, Required: true},
			{Name: "weight_kg", Cands: colWeight(), Val: *req.WeightKg, Required: true},
			{Name: "volume_dm3", Cands: colVolume(), Val: *req.VolumeDm3, Required: true},
			{Name: "temp_class", Cands: []string{"temp"}, Val: req.TempClass, Required: true},
			{Name: "dg_class", Cands: []string{"dangerous_goods_class", "dg"}, Val: req.DGClass, Required: true},
			{Name: "status", Val: "BOOKED", Required: true},
			{Name: "created_at", Cands: []string{"created"}, Val: now, Required: false},
		}
		if _, err := insertRow(ctx, db, s, "bookings", cols); err != nil {
			if isUniqueViolation(err) {
				writeErr(w, newErr(409, "AWB_EXISTS", "booking for this AWB already exists"))
				return
			}
			writeInternal(w, err)
			return
		}
		writeJSON(w, 201, bookingView{
			AWB: awb, FlightID: req.FlightID, Pieces: *req.Pieces, WeightKg: *req.WeightKg,
			VolumeDm3: *req.VolumeDm3, TempClass: req.TempClass, DGClass: req.DGClass,
			Status: "BOOKED", CreatedAt: fmtTS(now),
		})
	}
}

func receiptSums(ctx context.Context, q querier, s *schemaInfo, awb string) (int64, int64, int64, error) {
	tbl := s.T("receipts")
	awbCol := s.C("receipts", "awb", "airwaybill")
	pc := s.C("receipts", "pieces", "piece_count")
	wc := s.C("receipts", "weight_kg", "weight")
	vc := s.C("receipts", "volume_dm3", "volume")
	qry := "SELECT COALESCE(SUM(" + qi(pc) + "),0) AS pieces, COALESCE(SUM(" + qi(wc) + "),0) AS weight_kg, COALESCE(SUM(" + qi(vc) + "),0) AS volume_dm3 FROM " + qi(tbl) + " WHERE " + qi(awbCol) + " = $1"
	r, ok, err := oneRow(ctx, q, qry, awb)
	if err != nil {
		return 0, 0, 0, err
	}
	if !ok {
		return 0, 0, 0, nil
	}
	return r.Int("pieces"), r.Int("weight_kg"), r.Int("volume_dm3"), nil
}

func handleGetBooking(db *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		awb := strings.TrimSpace(r.PathValue("awb"))
		s, err := loadSchema(ctx, db)
		if err != nil {
			writeInternal(w, err)
			return
		}
		tbl := s.FindT("bookings")
		awbCol := s.C("bookings", "awb", "airwaybill")
		rw, ok, err := oneRow(ctx, db, "SELECT * FROM "+qi(tbl)+" WHERE "+qi(awbCol)+" = $1 LIMIT 1", awb)
		if err != nil {
			writeInternal(w, err)
			return
		}
		if !ok {
			writeErr(w, newErr(404, "BOOKING_NOT_FOUND", "booking not found"))
			return
		}
		rp, rwgt, rvol, err := receiptSums(ctx, db, s, awb)
		if err != nil {
			writeInternal(w, err)
			return
		}
		writeJSON(w, 200, bookingView{
			AWB:               rw.Str(awbCol),
			FlightID:          rw.Str(s.C("bookings", "flight_id", "flight")),
			Pieces:            rw.Int(s.C("bookings", "pieces", "piece_count")),
			WeightKg:          rw.Int(s.C("bookings", "weight_kg", "weight")),
			VolumeDm3:         rw.Int(s.C("bookings", "volume_dm3", "volume")),
			TempClass:         rw.Str(s.C("bookings", "temp_class", "temp")),
			DGClass:           rw.Str(s.C("bookings", "dg_class", "dangerous_goods_class", "dg")),
			Status:            rw.Str(s.C("bookings", "status")),
			ReceivedPieces:    rp,
			ReceivedWeightKg:  rwgt,
			ReceivedVolumeDm3: rvol,
		})
	}
}

func handleCreateReceipt(db *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		key, ke := idemKeyFrom(r)
		if ke != nil {
			writeErr(w, ke)
			return
		}
		ctx := r.Context()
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
		if err := advisoryLock(ctx, tx, "receipt:"+key); err != nil {
			writeInternal(w, err)
			return
		}
		if stored, ok, err := getIdem(ctx, tx, s, "receipt", key); err != nil {
			writeInternal(w, err)
			return
		} else if ok {
			_ = tx.Commit()
			writeRaw(w, stored.Status, stored.Body)
			return
		}
		var req struct {
			AWB       string `json:"awb"`
			Pieces    *int64 `json:"pieces"`
			WeightKg  *int64 `json:"weight_kg"`
			VolumeDm3 *int64 `json:"volume_dm3"`
		}
		if e := decodeJSONBody(r, &req); e != nil {
			writeErr(w, e)
			return
		}
		awb := strings.TrimSpace(req.AWB)
		if awb == "" || req.Pieces == nil || *req.Pieces <= 0 ||
			req.WeightKg == nil || *req.WeightKg < 0 ||
			req.VolumeDm3 == nil || *req.VolumeDm3 < 0 {
			writeErr(w, newErr(422, "VALIDATION", "invalid receipt fields"))
			return
		}
		bTbl := s.FindT("bookings")
		awbCol := s.C("bookings", "awb", "airwaybill")
		fidCol := s.C("bookings", "flight_id", "flight")
		pieceCol := s.C("bookings", "pieces", "piece_count")
		weightCol := s.C("bookings", "weight_kg", "weight")
		volCol := s.C("bookings", "volume_dm3", "volume")
		statusCol := s.C("bookings", "status")
		brow, ok, err := oneRow(ctx, tx, "SELECT * FROM "+qi(bTbl)+" WHERE "+qi(awbCol)+" = $1 LIMIT 1", awb)
		if err != nil {
			writeInternal(w, err)
			return
		}
		if !ok {
			writeErr(w, newErr(404, "BOOKING_NOT_FOUND", "booking not found"))
			return
		}
		flightID := brow.Str(fidCol)
		if f, err := getFlight(ctx, tx, s, flightID, true); err != nil {
			writeInternal(w, err)
			return
		} else if f == nil {
			writeErr(w, newErr(404, "FLIGHT_NOT_FOUND", "flight not found"))
			return
		}
		// Re-read with row lock after the flight lock.
		brow, ok, err = oneRow(ctx, tx, "SELECT * FROM "+qi(bTbl)+" WHERE "+qi(awbCol)+" = $1 FOR UPDATE", awb)
		if err != nil {
			writeInternal(w, err)
			return
		}
		if !ok {
			writeErr(w, newErr(404, "BOOKING_NOT_FOUND", "booking not found"))
			return
		}
		snap, err := getSnapshot(ctx, tx, s, flightID)
		if err != nil {
			writeInternal(w, err)
			return
		}
		if snap != nil {
			writeErr(w, newErr(409, "FLIGHT_FROZEN", "flight is already frozen"))
			return
		}
		f, err := getFlight(ctx, tx, s, flightID, false)
		if err != nil {
			writeInternal(w, err)
			return
		}
		if f == nil {
			writeErr(w, newErr(404, "FLIGHT_NOT_FOUND", "flight not found"))
			return
		}
		now, err := getClock(ctx, tx, s)
		if err != nil {
			writeInternal(w, err)
			return
		}
		if !f.CutoffAt.IsZero() && !now.Before(f.CutoffAt) {
			writeErr(w, newErr(409, "CUTOFF_CLOSED", "receipt cutoff has passed"))
			return
		}
		sumP, sumW, sumV, err := receiptSums(ctx, tx, s, awb)
		if err != nil {
			writeInternal(w, err)
			return
		}
		bookedP, bookedW, bookedV := brow.Int(pieceCol), brow.Int(weightCol), brow.Int(volCol)
		newP, newW, newV := sumP+*req.Pieces, sumW+*req.WeightKg, sumV+*req.VolumeDm3
		if newP > bookedP || newW > bookedW || newV > bookedV {
			writeErr(w, newErr(422, "OVER_RECEIPT", "receipt would exceed the booked amount"))
			return
		}
		status := "PARTIAL"
		if newP == bookedP && newW == bookedW && newV == bookedV {
			status = "RECEIVED"
		}
		rTbl := s.T("receipts")
		rid, err := insertRow(ctx, tx, s, "receipts", []insCol{
			{Name: "awb", Cands: []string{"airwaybill"}, Val: awb, Required: true},
			{Name: "pieces", Cands: []string{"piece_count"}, Val: *req.Pieces, Required: true},
			{Name: "weight_kg", Cands: []string{"weight"}, Val: *req.WeightKg, Required: true},
			{Name: "volume_dm3", Cands: []string{"volume"}, Val: *req.VolumeDm3, Required: true},
			{Name: "received_at", Cands: []string{"created_at", "received"}, Val: now, Required: true},
			{Name: "idem_key", Cands: []string{"idempotency_key", "idem_key"}, Val: key, Required: false},
		}, "id")
		if err != nil {
			if isUniqueViolation(err) {
				// An existing receipt consumed this key without a stored response.
				writeErr(w, newErr(409, "IDEMPOTENCY_KEY_REUSED", "idempotency key was already used"))
				return
			}
			writeInternal(w, err)
			return
		}
		if _, err := tx.ExecContext(ctx, "UPDATE "+qi(bTbl)+" SET "+qi(statusCol)+" = $1 WHERE "+qi(awbCol)+" = $2", status, awb); err != nil {
			writeInternal(w, err)
			return
		}
		resp := struct {
			ReceiptID         int64  `json:"receipt_id"`
			AWB               string `json:"awb"`
			Pieces            int64  `json:"pieces"`
			WeightKg          int64  `json:"weight_kg"`
			VolumeDm3         int64  `json:"volume_dm3"`
			ReceivedPieces    int64  `json:"received_pieces"`
			ReceivedWeightKg  int64  `json:"received_weight_kg"`
			ReceivedVolumeDm3 int64  `json:"received_volume_dm3"`
			Status            string `json:"status"`
			ReceivedAt        string `json:"received_at"`
		}{
			ReceiptID: rid, AWB: awb, Pieces: *req.Pieces, WeightKg: *req.WeightKg, VolumeDm3: *req.VolumeDm3,
			ReceivedPieces: newP, ReceivedWeightKg: newW, ReceivedVolumeDm3: newV,
			Status: status, ReceivedAt: fmtTS(now),
		}
		body, _ := json.Marshal(resp)
		if err := putIdem(ctx, tx, s, "receipt", key, 201, body, now); err != nil {
			writeInternal(w, err)
			return
		}
		if err := tx.Commit(); err != nil {
			writeInternal(w, err)
			return
		}
		_ = rTbl
		writeRaw(w, 201, body)
	}
}

func handleFreeze(db *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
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
		f, err := getFlight(ctx, tx, s, flightID, true)
		if err != nil {
			writeInternal(w, err)
			return
		}
		if f == nil {
			writeErr(w, newErr(404, "FLIGHT_NOT_FOUND", "flight not found"))
			return
		}
		snap, err := getSnapshot(ctx, tx, s, flightID)
		if err != nil {
			writeInternal(w, err)
			return
		}
		if snap != nil {
			writeErr(w, newErr(409, "ALREADY_FROZEN", "flight is already frozen"))
			return
		}
		now, err := getClock(ctx, tx, s)
		if err != nil {
			writeInternal(w, err)
			return
		}
		bTbl, rTbl := s.T("bookings"), s.T("receipts")
		awbB := s.C("bookings", "awb", "airwaybill")
		fidB := s.C("bookings", "flight_id", "flight")
		awbR := s.C("receipts", "awb", "airwaybill")
		qry := "SELECT b." + qi(awbB) + " AS awb, COALESCE(SUM(r." + qi(s.C("receipts", "pieces", "piece_count")) + "),0) AS pieces, " +
			"COALESCE(SUM(r." + qi(s.C("receipts", "weight_kg", "weight")) + "),0) AS weight_kg, " +
			"COALESCE(SUM(r." + qi(s.C("receipts", "volume_dm3", "volume")) + "),0) AS volume_dm3 " +
			"FROM " + qi(bTbl) + " b JOIN " + qi(rTbl) + " r ON r." + qi(awbR) + " = b." + qi(awbB) +
			" WHERE b." + qi(fidB) + " = $1 GROUP BY b." + qi(awbB) + " HAVING SUM(r." + qi(s.C("receipts", "pieces", "piece_count")) + ") > 0 ORDER BY b." + qi(awbB)
		rows, err := queryMaps(ctx, tx, qry, flightID)
		if err != nil {
			writeInternal(w, err)
			return
		}
		lines := make([]snapshotLine, 0, len(rows))
		for _, rr := range rows {
			lines = append(lines, snapshotLine{AWB: rr.Str("awb"), Pieces: rr.Int("pieces"), WeightKg: rr.Int("weight_kg"), VolumeDm3: rr.Int("volume_dm3")})
		}
		doc := makeSnapshotDoc(flightID, lines)
		sha := sha256Hex(doc)
		if _, err := insertRow(ctx, tx, s, "flight_snapshots", []insCol{
			{Name: "flight_id", Cands: colFlightID(), Val: flightID, Required: true},
			{Name: "version", Val: 1, Required: true},
			{Name: "frozen_at", Cands: []string{"created_at", "frozen"}, Val: now, Required: true},
			{Name: "sha256", Cands: []string{"snapshot_sha256", "hash", "digest"}, Val: sha, Required: true},
			{Name: "lines", Cands: []string{"lines_json", "payload", "document"}, Val: string(jsonSlice(lines)), Required: true},
		}); err != nil {
			if isUniqueViolation(err) {
				writeErr(w, newErr(409, "ALREADY_FROZEN", "flight is already frozen"))
				return
			}
			writeInternal(w, err)
			return
		}
		statusCol := s.C("bookings", "status")
		if _, err := tx.ExecContext(ctx, "UPDATE "+qi(bTbl)+" b SET "+qi(statusCol)+" = 'FROZEN' WHERE b."+qi(fidB)+" = $1 AND EXISTS (SELECT 1 FROM "+qi(rTbl)+" r WHERE r."+qi(awbR)+" = b."+qi(awbB)+")", flightID); err != nil {
			writeInternal(w, err)
			return
		}
		if err := tx.Commit(); err != nil {
			writeInternal(w, err)
			return
		}
		writeJSON(w, 201, snapshotView{FlightID: flightID, Version: 1, FrozenAt: fmtTS(now), SHA256: sha, Lines: lines})
	}
}

func jsonSlice(lines []snapshotLine) []byte {
	if lines == nil {
		lines = []snapshotLine{}
	}
	b, _ := json.Marshal(lines)
	return b
}

func handleGetSnapshot(db *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		flightID := r.PathValue("flight_id")
		s, err := loadSchema(ctx, db)
		if err != nil {
			writeInternal(w, err)
			return
		}
		snap, err := getSnapshot(ctx, db, s, flightID)
		if err != nil {
			writeInternal(w, err)
			return
		}
		if snap == nil {
			writeErr(w, newErr(404, "NOT_FROZEN", "flight has no snapshot"))
			return
		}
		lines := snap.Lines
		if lines == nil {
			lines = []snapshotLine{}
		}
		writeJSON(w, 200, snapshotView{FlightID: snap.FlightID, Version: snap.Version, FrozenAt: fmtTS(snap.FrozenAt), SHA256: snap.SHA256, Lines: lines})
	}
}

var _ = context.Background
var _ = time.Now
