package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

type bridgeServer struct {
	pg     *sql.DB
	legacy *sql.DB
}

type legacyRow struct {
	ID       int64
	Ref      string
	FlightID string
	Kind     string
	AmountKg int
	Checksum string
}

func RegisterBridge(mux *http.ServeMux, pg *sql.DB, legacy *sql.DB) {
	s := &bridgeServer{pg: pg, legacy: legacy}
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]any{"ok": true, "service": "bridged"})
	})
	mux.HandleFunc("POST /sync", func(w http.ResponseWriter, r *http.Request) {
		if err := s.handleSync(w, r); err != nil {
			writeErr(w, err)
		}
	})
	mux.HandleFunc("POST /replay", func(w http.ResponseWriter, r *http.Request) {
		if err := s.handleReplay(w, r); err != nil {
			writeErr(w, err)
		}
	})
	mux.HandleFunc("GET /replay/{snapshot_id}", func(w http.ResponseWriter, r *http.Request) {
		if err := s.handleGetReplay(w, r); err != nil {
			writeErr(w, err)
		}
	})
	mux.HandleFunc("POST /cutover", func(w http.ResponseWriter, r *http.Request) {
		if err := s.handleCutover(w, r); err != nil {
			writeErr(w, err)
		}
	})
	mux.HandleFunc("GET /cutover", func(w http.ResponseWriter, r *http.Request) {
		if err := s.handleGetCutover(w, r); err != nil {
			writeErr(w, err)
		}
	})
	mux.HandleFunc("POST /reconcile", func(w http.ResponseWriter, r *http.Request) {
		if err := s.handleReconcile(w, r); err != nil {
			writeErr(w, err)
		}
	})
	mux.HandleFunc("GET /legacy/{id}", func(w http.ResponseWriter, r *http.Request) {
		if err := s.handleGetLegacy(w, r); err != nil {
			writeErr(w, err)
		}
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeErr(w, newErr(404, "NOT_FOUND", nil, "unknown route"))
	})
}

func legacyChecksum(row legacyRow) string {
	raw := fmt.Sprintf("%d|%s|%s|%s|%d", row.ID, row.Ref, row.FlightID, row.Kind, row.AmountKg)
	return sha256Hex([]byte(raw))
}

func legacyHash(rows []legacyRow) string {
	var sb strings.Builder
	for _, row := range rows {
		sb.WriteString(fmt.Sprintf("%d|%s|%s|%s|%d|%s\n", row.ID, row.Ref, row.FlightID, row.Kind, row.AmountKg, row.Checksum))
	}
	return sha256Hex([]byte(sb.String()))
}

func (s *bridgeServer) loadLegacy(ctx context.Context) ([]legacyRow, error) {
	if s.legacy == nil {
		return nil, newErr(503, "LEGACY_UNAVAILABLE", nil, "legacy database is not configured")
	}
	rows, err := s.legacy.QueryContext(ctx, "SELECT id, ref, flight_id, kind, amount_kg, checksum FROM legacy_ledger ORDER BY id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]legacyRow, 0)
	for rows.Next() {
		var r legacyRow
		if err := rows.Scan(&r.ID, &r.Ref, &r.FlightID, &r.Kind, &r.AmountKg, &r.Checksum); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *bridgeServer) handleSync(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	rows, err := s.loadLegacy(ctx)
	if err != nil {
		return err
	}
	for _, row := range rows {
		computed := legacyChecksum(row)
		if computed != row.Checksum {
			return newErr(409, "LEGACY_CHECKSUM_MISMATCH", map[string]any{"legacy_id": row.ID, "expected": row.Checksum, "computed": computed}, "legacy row checksum does not match its content")
		}
	}
	tx, err := s.pg.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var status string
	if err := tx.QueryRowContext(ctx, "SELECT status FROM cutover_state WHERE id = 1 FOR UPDATE").Scan(&status); err != nil {
		return err
	}
	if status == "COMPLETE" {
		return newErr(409, "CUTOVER_COMPLETE", nil, "cutover is complete; legacy sync is closed")
	}
	now, err := readClock(ctx, tx)
	if err != nil {
		return err
	}
	imported, skipped := 0, 0
	for _, row := range rows {
		res, err := tx.ExecContext(ctx, "INSERT INTO ledger_entries(source, legacy_id, ref, flight_id, kind, amount_kg, checksum, applied_at) VALUES ('legacy',$1,$2,$3,$4,$5,$6,$7) ON CONFLICT (legacy_id) DO NOTHING", row.ID, row.Ref, row.FlightID, row.Kind, row.AmountKg, row.Checksum, now)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 1 {
			imported++
		} else {
			skipped++
		}
	}
	var pgCount int
	if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM ledger_entries").Scan(&pgCount); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	writeJSON(w, 200, map[string]any{"scanned": len(rows), "imported": imported, "skipped": skipped, "legacy_count": len(rows), "pg_count": pgCount, "legacy_hash": legacyHash(rows)})
	return nil
}

type replayEvent struct {
	EventID string `json:"event_id"`
	Delta   int    `json:"delta"`
}

type replayReq struct {
	SnapshotID string        `json:"snapshot_id"`
	Kind       string        `json:"kind"`
	BaseAmount int           `json:"base_amount"`
	Events     []replayEvent `json:"events"`
}

type replayResp struct {
	SnapshotID  string `json:"snapshot_id"`
	Applied     int    `json:"applied"`
	Skipped     int    `json:"skipped"`
	TotalEvents int    `json:"total_events"`
	Balance     int    `json:"balance"`
}

func snapshotDigest(snapshotID, kind string, base int) string {
	raw, _ := json.Marshal(struct {
		SnapshotID string `json:"snapshot_id"`
		Kind       string `json:"kind"`
		BaseAmount int    `json:"base_amount"`
	}{snapshotID, kind, base})
	return sha256Hex(raw)
}

func (s *bridgeServer) handleReplay(w http.ResponseWriter, r *http.Request) error {
	var req replayReq
	if err := decodeJSON(r, &req); err != nil {
		return err
	}
	req.SnapshotID = strings.TrimSpace(req.SnapshotID)
	if req.SnapshotID == "" || strings.TrimSpace(req.Kind) == "" {
		return newErr(422, "VALIDATION", nil, "snapshot_id and kind are required")
	}
	seen := map[string]bool{}
	for _, ev := range req.Events {
		if strings.TrimSpace(ev.EventID) == "" {
			return newErr(422, "VALIDATION", nil, "event_id is required")
		}
		if seen[ev.EventID] {
			return newErr(422, "DUPLICATE_EVENT_IN_REQUEST", map[string]any{"event_id": ev.EventID}, "event appears more than once in the same request")
		}
		seen[ev.EventID] = true
	}
	ctx := r.Context()
	tx, err := s.pg.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	now, err := readClock(ctx, tx)
	if err != nil {
		return err
	}
	digest := snapshotDigest(req.SnapshotID, req.Kind, req.BaseAmount)
	var existingBase int
	var existingDigest string
	snapshotExisted := false
	err = tx.QueryRowContext(ctx, "SELECT base_amount, sha256 FROM snapshots WHERE snapshot_id = $1 FOR UPDATE", req.SnapshotID).Scan(&existingBase, &existingDigest)
	if err == nil {
		snapshotExisted = true
		if existingDigest != digest {
			return newErr(409, "SNAPSHOT_CONFLICT", map[string]any{"snapshot_id": req.SnapshotID}, "snapshot already exists with different content")
		}
	} else if errors.Is(err, sql.ErrNoRows) {
		if _, err := tx.ExecContext(ctx, "INSERT INTO snapshots(snapshot_id, kind, base_amount, sha256, applied_at) VALUES ($1,$2,$3,$4,$5)", req.SnapshotID, req.Kind, req.BaseAmount, digest, now); err != nil {
			return err
		}
	} else {
		return err
	}
	applied, skipped := 0, 0
	for _, ev := range req.Events {
		var exSnap string
		var exDelta int
		err := tx.QueryRowContext(ctx, "SELECT snapshot_id, delta FROM ledger_events WHERE event_id = $1 FOR UPDATE", ev.EventID).Scan(&exSnap, &exDelta)
		if err == nil {
			if exSnap != req.SnapshotID || exDelta != ev.Delta {
				return newErr(409, "EVENT_CONFLICT", map[string]any{"event_id": ev.EventID, "snapshot_id": exSnap, "delta": exDelta}, "event already exists with different snapshot or delta")
			}
			skipped++
			continue
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO ledger_events(event_id, snapshot_id, delta, applied_at) VALUES ($1,$2,$3,$4)", ev.EventID, req.SnapshotID, ev.Delta, now); err != nil {
			return err
		}
		applied++
	}
	var totalEvents, sumDelta int
	if err := tx.QueryRowContext(ctx, "SELECT COUNT(*), COALESCE(SUM(delta),0) FROM ledger_events WHERE snapshot_id = $1", req.SnapshotID).Scan(&totalEvents, &sumDelta); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	base := req.BaseAmount
	if snapshotExisted {
		base = existingBase
	}
	writeJSON(w, 200, replayResp{SnapshotID: req.SnapshotID, Applied: applied, Skipped: skipped, TotalEvents: totalEvents, Balance: base + sumDelta})
	return nil
}

func (s *bridgeServer) replayState(ctx context.Context, q queryer, snapshotID string) (*replayResp, error) {
	var base int
	err := q.QueryRowContext(ctx, "SELECT base_amount FROM snapshots WHERE snapshot_id = $1", snapshotID).Scan(&base)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, newErr(404, "SNAPSHOT_NOT_FOUND", map[string]any{"snapshot_id": snapshotID}, "snapshot does not exist")
	}
	if err != nil {
		return nil, err
	}
	var totalEvents, sumDelta int
	if err := q.QueryRowContext(ctx, "SELECT COUNT(*), COALESCE(SUM(delta),0) FROM ledger_events WHERE snapshot_id = $1", snapshotID).Scan(&totalEvents, &sumDelta); err != nil {
		return nil, err
	}
	return &replayResp{SnapshotID: snapshotID, TotalEvents: totalEvents, Balance: base + sumDelta}, nil
}

func (s *bridgeServer) handleGetReplay(w http.ResponseWriter, r *http.Request) error {
	st, err := s.replayState(r.Context(), s.pg, r.PathValue("snapshot_id"))
	if err != nil {
		return err
	}
	writeJSON(w, 200, st)
	return nil
}

func (s *bridgeServer) handleCutover(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		ExpectedHash string `json:"expected_hash"`
	}
	if err := decodeJSON(r, &req); err != nil {
		return err
	}
	req.ExpectedHash = strings.TrimSpace(req.ExpectedHash)
	if req.ExpectedHash == "" {
		return newErr(422, "VALIDATION", nil, "expected_hash is required")
	}
	ctx := r.Context()
	rows, err := s.loadLegacy(ctx)
	if err != nil {
		return err
	}
	for _, row := range rows {
		computed := legacyChecksum(row)
		if computed != row.Checksum {
			return newErr(409, "LEGACY_CHECKSUM_MISMATCH", map[string]any{"legacy_id": row.ID, "expected": row.Checksum, "computed": computed}, "legacy row checksum does not match its content")
		}
	}
	computed := legacyHash(rows)
	if req.ExpectedHash != computed {
		return newErr(409, "HASH_MISMATCH", map[string]any{"expected_hash": req.ExpectedHash, "computed_hash": computed}, "expected hash does not match the legacy ledger")
	}
	tx, err := s.pg.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var status string
	if err := tx.QueryRowContext(ctx, "SELECT status FROM cutover_state WHERE id = 1 FOR UPDATE").Scan(&status); err != nil {
		return err
	}
	if status == "COMPLETE" {
		return newErr(409, "ALREADY_CUTOVER", nil, "cutover is already complete")
	}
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
	now, err := readClock(ctx, tx)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE cutover_state SET status = 'COMPLETE', expected_hash = $1, computed_hash = $2, cutover_at = $3, legacy_count = $4 WHERE id = 1", req.ExpectedHash, computed, now, len(rows)); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	writeJSON(w, 200, map[string]any{"status": "COMPLETE", "expected_hash": req.ExpectedHash, "computed_hash": computed, "cutover_at": utcStamp(now), "legacy_count": len(rows)})
	return nil
}

func (s *bridgeServer) handleGetCutover(w http.ResponseWriter, r *http.Request) error {
	var status string
	var expected, computed sql.NullString
	var cutoverAt sql.NullTime
	var legacyCount sql.NullInt64
	err := s.pg.QueryRowContext(r.Context(), "SELECT status, expected_hash, computed_hash, cutover_at, legacy_count FROM cutover_state WHERE id = 1").Scan(&status, &expected, &computed, &cutoverAt, &legacyCount)
	if err != nil {
		return err
	}
	out := map[string]any{"status": status, "expected_hash": nil, "computed_hash": nil, "cutover_at": nil, "legacy_count": nil}
	if expected.Valid {
		out["expected_hash"] = expected.String
	}
	if computed.Valid {
		out["computed_hash"] = computed.String
	}
	if cutoverAt.Valid {
		out["cutover_at"] = utcStamp(cutoverAt.Time)
	}
	if legacyCount.Valid {
		out["legacy_count"] = legacyCount.Int64
	}
	writeJSON(w, 200, out)
	return nil
}

func (s *bridgeServer) handleReconcile(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	rows, err := s.loadLegacy(ctx)
	if err != nil {
		return err
	}
	pgRows, err := s.pg.QueryContext(ctx, "SELECT legacy_id, checksum FROM ledger_entries ORDER BY legacy_id")
	if err != nil {
		return err
	}
	defer pgRows.Close()
	pgChecksums := map[int64]string{}
	pgOrder := make([]int64, 0)
	for pgRows.Next() {
		var id int64
		var sum string
		if err := pgRows.Scan(&id, &sum); err != nil {
			return err
		}
		pgChecksums[id] = sum
		pgOrder = append(pgOrder, id)
	}
	if err := pgRows.Err(); err != nil {
		return err
	}
	legacyIDs := map[int64]bool{}
	missing := make([]int64, 0)
	mismatch := make([]int64, 0)
	for _, row := range rows {
		legacyIDs[row.ID] = true
		pgSum, ok := pgChecksums[row.ID]
		if !ok {
			missing = append(missing, row.ID)
			continue
		}
		if pgSum != row.Checksum || legacyChecksum(row) != row.Checksum {
			mismatch = append(mismatch, row.ID)
		}
	}
	extra := make([]int64, 0)
	for _, id := range pgOrder {
		if !legacyIDs[id] {
			extra = append(extra, id)
		}
	}
	differences := len(missing) + len(mismatch) + len(extra)
	writeJSON(w, 200, map[string]any{"balanced": differences == 0, "differences": differences, "legacy_total": len(rows), "pg_total": len(pgOrder), "missing": missing, "checksum_mismatch": mismatch, "extra": extra})
	return nil
}

func (s *bridgeServer) handleGetLegacy(w http.ResponseWriter, r *http.Request) error {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		return newErr(400, "BAD_ID", nil, "legacy id must be an integer")
	}
	ctx := r.Context()
	var pgID, legacyID int64
	var source, ref, flightID, kind, checksum string
	var amount int
	var appliedAt time.Time
	err = s.pg.QueryRowContext(ctx, "SELECT id, source, legacy_id, ref, flight_id, kind, amount_kg, checksum, applied_at FROM ledger_entries WHERE legacy_id = $1", id).Scan(&pgID, &source, &legacyID, &ref, &flightID, &kind, &amount, &checksum, &appliedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return newErr(404, "NOT_FOUND", map[string]any{"legacy_id": id}, "legacy row has not been imported")
	}
	if err != nil {
		return err
	}
	var status string
	var cutoverAt sql.NullTime
	if err := s.pg.QueryRowContext(ctx, "SELECT status, cutover_at FROM cutover_state WHERE id = 1").Scan(&status, &cutoverAt); err != nil {
		return err
	}
	out := map[string]any{"pg_id": pgID, "legacy_id": legacyID, "source": source, "ref": ref, "flight_id": flightID, "kind": kind, "amount_kg": amount, "checksum": checksum, "applied_at": utcStamp(appliedAt), "cutover_complete": status == "COMPLETE", "cutover_at": nil}
	if cutoverAt.Valid {
		out["cutover_at"] = utcStamp(cutoverAt.Time)
	}
	writeJSON(w, 200, out)
	return nil
}
