package api

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"
)

type acceptServer struct {
	pg *sql.DB
}

func RegisterAccept(mux *http.ServeMux, pg *sql.DB, _ *sql.DB) {
	s := &acceptServer{pg: pg}
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]any{"ok": true, "service": "acceptd"})
	})
	wrap := func(h func(http.ResponseWriter, *http.Request) error) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if err := h(w, r); err != nil {
				writeErr(w, err)
			}
		}
	}
	mux.HandleFunc("PUT /admin/clock", wrap(s.handleClock))
	mux.HandleFunc("POST /bookings", wrap(s.handleCreateBooking))
	mux.HandleFunc("GET /bookings/{awb}", wrap(s.handleGetBooking))
	mux.HandleFunc("POST /receipts", wrap(s.handleReceipt))
	mux.HandleFunc("POST /flights/{flight_id}/freeze", wrap(s.handleFreeze))
	mux.HandleFunc("GET /flights/{flight_id}/snapshot", wrap(s.handleGetSnapshot))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeErr(w, newErr(404, "NOT_FOUND", nil, "unknown route"))
	})
}

func utcStamp(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func (s *acceptServer) handleClock(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		Now string `json:"now"`
	}
	if err := decodeJSON(r, &req); err != nil {
		return err
	}
	t, err := time.Parse(time.RFC3339, req.Now)
	if err != nil {
		return newErr(400, "BAD_CLOCK", nil, "now must be RFC3339")
	}
	if _, err := s.pg.ExecContext(r.Context(), "UPDATE clock SET now_ts = $1 WHERE id = 1", t.UTC()); err != nil {
		return err
	}
	writeJSON(w, 200, map[string]any{"now": utcStamp(t)})
	return nil
}

type bookingReq struct {
	AWB       string `json:"awb"`
	FlightID  string `json:"flight_id"`
	Pieces    int    `json:"pieces"`
	WeightKg  int    `json:"weight_kg"`
	VolumeDm3 int    `json:"volume_dm3"`
	TempClass string `json:"temp_class"`
	DGClass   string `json:"dg_class"`
}

type bookingView struct {
	AWB               string `json:"awb"`
	FlightID          string `json:"flight_id"`
	Pieces            int    `json:"pieces"`
	WeightKg          int    `json:"weight_kg"`
	VolumeDm3         int    `json:"volume_dm3"`
	TempClass         string `json:"temp_class"`
	DGClass           string `json:"dg_class"`
	Status            string `json:"status"`
	ReceivedPieces    int    `json:"received_pieces"`
	ReceivedWeightKg  int    `json:"received_weight_kg"`
	ReceivedVolumeDm3 int    `json:"received_volume_dm3"`
}

func validTemp(v string) bool { return v == "AMB" || v == "CRT" || v == "FRZ" }

func validDG(v string) bool {
	switch v {
	case "NONE", "RX", "CA", "CO", "ID":
		return true
	}
	return false
}

func (s *acceptServer) handleCreateBooking(w http.ResponseWriter, r *http.Request) error {
	var req bookingReq
	if err := decodeJSON(r, &req); err != nil {
		return err
	}
	req.AWB = strings.TrimSpace(req.AWB)
	if req.AWB == "" || len(req.AWB) > 32 {
		return newErr(422, "VALIDATION", map[string]any{"field": "awb"}, "awb must be 1..32 characters")
	}
	if req.Pieces <= 0 || req.WeightKg <= 0 || req.VolumeDm3 <= 0 {
		return newErr(422, "VALIDATION", map[string]any{"field": "pieces|weight_kg|volume_dm3"}, "pieces, weight_kg and volume_dm3 must be positive")
	}
	if !validTemp(req.TempClass) {
		return newErr(422, "VALIDATION", map[string]any{"field": "temp_class"}, "temp_class must be AMB, CRT or FRZ")
	}
	if !validDG(req.DGClass) {
		return newErr(422, "VALIDATION", map[string]any{"field": "dg_class"}, "dg_class must be NONE, RX, CA, CO or ID")
	}
	ctx := r.Context()
	var one int
	err := s.pg.QueryRowContext(ctx, "SELECT 1 FROM flights WHERE flight_id = $1", req.FlightID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return newErr(404, "FLIGHT_NOT_FOUND", map[string]any{"flight_id": req.FlightID}, "flight does not exist")
	}
	if err != nil {
		return err
	}
	now, err := readClock(ctx, s.pg)
	if err != nil {
		return err
	}
	_, err = s.pg.ExecContext(ctx, "INSERT INTO bookings(awb, flight_id, pieces, weight_kg, volume_dm3, temp_class, dg_class, status, created_at) VALUES ($1,$2,$3,$4,$5,$6,$7,'BOOKED',$8)",
		req.AWB, req.FlightID, req.Pieces, req.WeightKg, req.VolumeDm3, req.TempClass, req.DGClass, now)
	if isUniqueViolation(err) {
		return newErr(409, "AWB_EXISTS", map[string]any{"awb": req.AWB}, "booking already exists")
	}
	if err != nil {
		return err
	}
	writeJSON(w, 201, bookingView{AWB: req.AWB, FlightID: req.FlightID, Pieces: req.Pieces, WeightKg: req.WeightKg, VolumeDm3: req.VolumeDm3, TempClass: req.TempClass, DGClass: req.DGClass, Status: "BOOKED"})
	return nil
}

func (s *acceptServer) handleGetBooking(w http.ResponseWriter, r *http.Request) error {
	awb := r.PathValue("awb")
	var v bookingView
	err := s.pg.QueryRowContext(r.Context(), `SELECT b.awb, b.flight_id, b.pieces, b.weight_kg, b.volume_dm3, b.temp_class, b.dg_class, b.status,
		COALESCE((SELECT SUM(x.pieces) FROM receipts x WHERE x.awb = b.awb), 0),
		COALESCE((SELECT SUM(x.weight_kg) FROM receipts x WHERE x.awb = b.awb), 0),
		COALESCE((SELECT SUM(x.volume_dm3) FROM receipts x WHERE x.awb = b.awb), 0)
		FROM bookings b WHERE b.awb = $1`, awb).Scan(&v.AWB, &v.FlightID, &v.Pieces, &v.WeightKg, &v.VolumeDm3, &v.TempClass, &v.DGClass, &v.Status, &v.ReceivedPieces, &v.ReceivedWeightKg, &v.ReceivedVolumeDm3)
	if errors.Is(err, sql.ErrNoRows) {
		return newErr(404, "BOOKING_NOT_FOUND", map[string]any{"awb": awb}, "booking does not exist")
	}
	if err != nil {
		return err
	}
	writeJSON(w, 200, v)
	return nil
}

type receiptView struct {
	ReceiptID         int64  `json:"receipt_id"`
	AWB               string `json:"awb"`
	Pieces            int    `json:"pieces"`
	WeightKg          int    `json:"weight_kg"`
	VolumeDm3         int    `json:"volume_dm3"`
	ReceivedPieces    int    `json:"received_pieces"`
	ReceivedWeightKg  int    `json:"received_weight_kg"`
	ReceivedVolumeDm3 int    `json:"received_volume_dm3"`
	Status            string `json:"status"`
	ReceivedAt        string `json:"received_at"`
}

func (s *acceptServer) handleReceipt(w http.ResponseWriter, r *http.Request) error {
	key, err := requireIdemKey(r)
	if err != nil {
		return err
	}
	var req struct {
		AWB       string `json:"awb"`
		Pieces    int    `json:"pieces"`
		WeightKg  int    `json:"weight_kg"`
		VolumeDm3 int    `json:"volume_dm3"`
	}
	if err := decodeJSON(r, &req); err != nil {
		return err
	}
	ctx := r.Context()
	tx, err := s.pg.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if status, body, found, err := idemGet(ctx, tx, "receipt", key); err != nil {
		return err
	} else if found {
		if err := tx.Commit(); err != nil {
			return err
		}
		writeRawJSON(w, status, body)
		return nil
	}
	if req.AWB == "" || req.Pieces <= 0 || req.WeightKg < 0 || req.VolumeDm3 < 0 {
		return newErr(422, "VALIDATION", nil, "awb, pieces > 0, weight_kg >= 0 and volume_dm3 >= 0 are required")
	}
	var flightID string
	var bookedPieces, bookedWeight, bookedVolume int
	err = tx.QueryRowContext(ctx, "SELECT flight_id, pieces, weight_kg, volume_dm3 FROM bookings WHERE awb = $1 FOR UPDATE", req.AWB).Scan(&flightID, &bookedPieces, &bookedWeight, &bookedVolume)
	if errors.Is(err, sql.ErrNoRows) {
		return newErr(404, "BOOKING_NOT_FOUND", map[string]any{"awb": req.AWB}, "booking does not exist")
	}
	if err != nil {
		return err
	}
	var frozen bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM flight_snapshots WHERE flight_id = $1)", flightID).Scan(&frozen); err != nil {
		return err
	}
	if frozen {
		return newErr(409, "FLIGHT_FROZEN", map[string]any{"awb": req.AWB, "flight_id": flightID}, "flight is already frozen")
	}
	var cutoff time.Time
	if err := tx.QueryRowContext(ctx, "SELECT cutoff_at FROM flights WHERE flight_id = $1", flightID).Scan(&cutoff); err != nil {
		return err
	}
	now, err := readClock(ctx, tx)
	if err != nil {
		return err
	}
	if !now.Before(cutoff) {
		return newErr(409, "CUTOFF_CLOSED", map[string]any{"now": utcStamp(now), "cutoff_at": utcStamp(cutoff)}, "receipt cutoff has passed")
	}
	var curPieces, curWeight, curVolume int
	if err := tx.QueryRowContext(ctx, "SELECT COALESCE(SUM(pieces),0), COALESCE(SUM(weight_kg),0), COALESCE(SUM(volume_dm3),0) FROM receipts WHERE awb = $1", req.AWB).Scan(&curPieces, &curWeight, &curVolume); err != nil {
		return err
	}
	if curPieces+req.Pieces > bookedPieces || curWeight+req.WeightKg > bookedWeight || curVolume+req.VolumeDm3 > bookedVolume {
		return newErr(422, "OVER_RECEIPT", map[string]any{"booked_pieces": bookedPieces, "received_pieces": curPieces + req.Pieces, "booked_weight_kg": bookedWeight, "received_weight_kg": curWeight + req.WeightKg, "booked_volume_dm3": bookedVolume, "received_volume_dm3": curVolume + req.VolumeDm3}, "receipt exceeds booked quantity")
	}
	var receiptID int64
	if err := tx.QueryRowContext(ctx, "INSERT INTO receipts(awb, idem_key, pieces, weight_kg, volume_dm3, received_at) VALUES ($1,$2,$3,$4,$5,$6) RETURNING id", req.AWB, key, req.Pieces, req.WeightKg, req.VolumeDm3, now).Scan(&receiptID); err != nil {
		return err
	}
	newPieces := curPieces + req.Pieces
	newWeight := curWeight + req.WeightKg
	newVolume := curVolume + req.VolumeDm3
	status := "PARTIAL"
	if newPieces == bookedPieces && newWeight == bookedWeight && newVolume == bookedVolume {
		status = "RECEIVED"
	}
	if _, err := tx.ExecContext(ctx, "UPDATE bookings SET status = $1 WHERE awb = $2", status, req.AWB); err != nil {
		return err
	}
	view := receiptView{ReceiptID: receiptID, AWB: req.AWB, Pieces: req.Pieces, WeightKg: req.WeightKg, VolumeDm3: req.VolumeDm3, ReceivedPieces: newPieces, ReceivedWeightKg: newWeight, ReceivedVolumeDm3: newVolume, Status: status, ReceivedAt: utcStamp(now)}
	body, err := json.Marshal(view)
	if err != nil {
		return err
	}
	if err := idemPut(ctx, tx, "receipt", key, 201, body, now); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	writeRawJSON(w, 201, body)
	return nil
}

type snapLine struct {
	AWB       string `json:"awb"`
	Pieces    int    `json:"pieces"`
	WeightKg  int    `json:"weight_kg"`
	VolumeDm3 int    `json:"volume_dm3"`
}

type snapshotDoc struct {
	FlightID string     `json:"flight_id"`
	Lines    []snapLine `json:"lines"`
}

type snapshotView struct {
	FlightID string     `json:"flight_id"`
	Version  int        `json:"version"`
	FrozenAt string     `json:"frozen_at"`
	SHA256   string     `json:"sha256"`
	Lines    []snapLine `json:"lines"`
}

func (s *acceptServer) handleFreeze(w http.ResponseWriter, r *http.Request) error {
	flightID := r.PathValue("flight_id")
	ctx := r.Context()
	tx, err := s.pg.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var one int
	err = tx.QueryRowContext(ctx, "SELECT 1 FROM flights WHERE flight_id = $1 FOR UPDATE", flightID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return newErr(404, "FLIGHT_NOT_FOUND", map[string]any{"flight_id": flightID}, "flight does not exist")
	}
	if err != nil {
		return err
	}
	var existingVersion int
	err = tx.QueryRowContext(ctx, "SELECT version FROM flight_snapshots WHERE flight_id = $1 ORDER BY version DESC LIMIT 1", flightID).Scan(&existingVersion)
	if err == nil {
		return newErr(409, "ALREADY_FROZEN", map[string]any{"flight_id": flightID, "version": existingVersion}, "flight is already frozen")
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT b.awb, COALESCE(SUM(x.pieces),0), COALESCE(SUM(x.weight_kg),0), COALESCE(SUM(x.volume_dm3),0)
		FROM bookings b JOIN receipts x ON x.awb = b.awb
		WHERE b.flight_id = $1
		GROUP BY b.awb HAVING COALESCE(SUM(x.pieces),0) > 0
		ORDER BY b.awb`, flightID)
	if err != nil {
		return err
	}
	lines := make([]snapLine, 0)
	for rows.Next() {
		var l snapLine
		if err := rows.Scan(&l.AWB, &l.Pieces, &l.WeightKg, &l.VolumeDm3); err != nil {
			rows.Close()
			return err
		}
		lines = append(lines, l)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	docBytes, err := json.Marshal(snapshotDoc{FlightID: flightID, Lines: lines})
	if err != nil {
		return err
	}
	sha := sha256Hex(docBytes)
	linesBytes, err := json.Marshal(lines)
	if err != nil {
		return err
	}
	now, err := readClock(ctx, tx)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO flight_snapshots(flight_id, version, frozen_at, sha256, lines) VALUES ($1, 1, $2, $3, $4::jsonb)", flightID, now, sha, string(linesBytes)); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE bookings SET status = 'FROZEN' WHERE flight_id = $1 AND EXISTS (SELECT 1 FROM receipts x WHERE x.awb = bookings.awb)", flightID); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	writeJSON(w, 201, snapshotView{FlightID: flightID, Version: 1, FrozenAt: utcStamp(now), SHA256: sha, Lines: lines})
	return nil
}

func (s *acceptServer) handleGetSnapshot(w http.ResponseWriter, r *http.Request) error {
	flightID := r.PathValue("flight_id")
	var version int
	var frozenAt time.Time
	var sha string
	var raw []byte
	err := s.pg.QueryRowContext(r.Context(), "SELECT version, frozen_at, sha256, lines::text FROM flight_snapshots WHERE flight_id = $1 ORDER BY version DESC LIMIT 1", flightID).Scan(&version, &frozenAt, &sha, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return newErr(404, "NOT_FROZEN", map[string]any{"flight_id": flightID}, "flight has no frozen snapshot")
	}
	if err != nil {
		return err
	}
	var lines []snapLine
	if err := json.Unmarshal(raw, &lines); err != nil {
		return err
	}
	if lines == nil {
		lines = make([]snapLine, 0)
	}
	writeJSON(w, 200, snapshotView{FlightID: flightID, Version: version, FrozenAt: utcStamp(frozenAt), SHA256: sha, Lines: lines})
	return nil
}
