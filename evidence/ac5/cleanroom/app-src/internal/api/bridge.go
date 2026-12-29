package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
)

type legacyRow struct {
	ID         int64
	Ref        string
	FlightID   string
	Kind       string
	Amount     string
	AmountInt  int64
	Checksum   string
	ChecksumOK bool
}

func readLegacy(ctx context.Context, legacy *sql.DB) ([]legacyRow, error) {
	if legacy == nil {
		return nil, fmt.Errorf("legacy database is not configured")
	}
	rows, err := legacy.QueryContext(ctx, "SELECT id, ref, flight_id, kind, amount_kg, checksum FROM legacy_ledger ORDER BY id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []legacyRow
	for rows.Next() {
		var id sql.NullInt64
		var ref, fid, kind, amount, checksum sql.NullString
		if err := rows.Scan(&id, &ref, &fid, &kind, &amount, &checksum); err != nil {
			return nil, err
		}
		lr := legacyRow{
			ID: id.Int64, Ref: ref.String, FlightID: fid.String, Kind: kind.String,
			Amount: amount.String, Checksum: checksum.String,
		}
		if lr.Amount == "" && amount.Valid {
			lr.Amount = "0"
		}
		lr.AmountInt, _ = strconv.ParseInt(strings.TrimSpace(lr.Amount), 10, 64)
		computed := sha256Hex([]byte(legacyRowString(lr)))
		lr.ChecksumOK = computed == lr.Checksum
		out = append(out, lr)
	}
	return out, rows.Err()
}

func legacyRowString(lr legacyRow) string {
	return fmt.Sprintf("%d|%s|%s|%s|%s", lr.ID, lr.Ref, lr.FlightID, lr.Kind, lr.Amount)
}

func ledgerHash(rows []legacyRow) string {
	var b strings.Builder
	for _, lr := range rows {
		b.WriteString(fmt.Sprintf("%d|%s|%s|%s|%s|%s\n", lr.ID, lr.Ref, lr.FlightID, lr.Kind, lr.Amount, lr.Checksum))
	}
	return sha256Hex([]byte(b.String()))
}

func (r row) OptInt(col string) *int64 {
	if col == "" {
		return nil
	}
	v := r.raw(col)
	if v == nil {
		return nil
	}
	n, ok := anyToInt(v)
	if !ok {
		return nil
	}
	return &n
}

type cutoverState struct {
	Found        bool
	Status       string
	ExpectedHash *string
	ComputedHash *string
	CutoverAt    *time.Time
	LegacyCount  *int64
}

func getCutoverState(ctx context.Context, q querier, s *schemaInfo, forUpdate bool) (*cutoverState, error) {
	st := &cutoverState{Status: "NOT_STARTED"}
	tbl := s.FindT("cutover_state")
	if tbl == "" {
		return st, nil
	}
	qry := "SELECT * FROM " + qi(tbl)
	if forUpdate {
		qry += " FOR UPDATE"
	}
	rows, err := queryMaps(ctx, q, qry)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return st, nil
	}
	idCol := s.C("cutover_state", "id")
	chosen := rows[0]
	if idCol != "" {
		for _, r := range rows {
			if r.Int(idCol) == 1 {
				chosen = r
				break
			}
		}
	}
	st.Found = true
	st.Status = chosen.Str(s.C("cutover_state", "status"))
	if st.Status == "" {
		st.Status = "NOT_STARTED"
	}
	st.ExpectedHash = chosen.OptStr(s.C("cutover_state", "expected_hash", "expected"))
	st.ComputedHash = chosen.OptStr(s.C("cutover_state", "computed_hash", "computed"))
	st.CutoverAt = chosen.OptTime(s.C("cutover_state", "cutover_at", "cutover"))
	st.LegacyCount = chosen.OptInt(s.C("cutover_state", "legacy_count", "count"))
	return st, nil
}

type cutoverView struct {
	Status       string  "json:\"status\""
	ExpectedHash *string "json:\"expected_hash\""
	ComputedHash *string "json:\"computed_hash\""
	CutoverAt    *string "json:\"cutover_at\""
	LegacyCount  *int64  "json:\"legacy_count\""
}

func stateView(st *cutoverState) cutoverView {
	v := cutoverView{Status: st.Status, ExpectedHash: st.ExpectedHash, ComputedHash: st.ComputedHash, LegacyCount: st.LegacyCount}
	if st.CutoverAt != nil {
		ts := fmtTS(*st.CutoverAt)
		v.CutoverAt = &ts
	}
	return v
}

func RegisterBridge(mux *http.ServeMux, pg *sql.DB, legacy *sql.DB) {
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]any{"ok": true, "service": "bridged", "implemented": true})
	})
	mux.HandleFunc("POST /sync", handleSync(pg, legacy))
	mux.HandleFunc("POST /replay", handleReplay(pg))
	mux.HandleFunc("GET /replay/{snapshot_id}", handleGetReplay(pg))
	mux.HandleFunc("POST /reconcile", handleReconcile(pg, legacy))
	mux.HandleFunc("POST /cutover", handleCutover(pg, legacy))
	mux.HandleFunc("GET /cutover", handleGetCutover(pg))
	mux.HandleFunc("GET /legacy/{id}", handleGetLegacy(pg))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeErr(w, newErr(404, "NOT_FOUND", "not found"))
	})
}

func handleSync(pg *sql.DB, legacy *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		rows, err := readLegacy(ctx, legacy)
		if err != nil {
			writeInternal(w, err)
			return
		}
		for _, lr := range rows {
			if !lr.ChecksumOK {
				writeErr(w, newErr(409, "LEGACY_CHECKSUM_MISMATCH", "legacy row checksum does not match its content"))
				return
			}
		}
		s, err := loadSchema(ctx, pg)
		if err != nil {
			writeInternal(w, err)
			return
		}
		tx, err := pg.BeginTx(ctx, nil)
		if err != nil {
			writeInternal(w, err)
			return
		}
		defer tx.Rollback()
		st, err := getCutoverState(ctx, tx, s, false)
		if err != nil {
			writeInternal(w, err)
			return
		}
		if st.Status == "COMPLETE" {
			writeErr(w, newErr(409, "CUTOVER_COMPLETE", "cutover is already complete"))
			return
		}
		now, err := getClock(ctx, tx, s)
		if err != nil {
			writeInternal(w, err)
			return
		}
		tbl := s.FindT("ledger_entries")
		if tbl == "" {
			writeInternal(w, fmt.Errorf("ledger_entries table not found"))
			return
		}
		sourceCol := s.C("ledger_entries", "source")
		legacyIDCol := s.C("ledger_entries", "legacy_id", "legacy")
		refCol := s.C("ledger_entries", "ref", "reference")
		fidCol := s.C("ledger_entries", "flight_id", "flight")
		kindCol := s.C("ledger_entries", "kind", "type")
		amountCol := s.C("ledger_entries", "amount_kg", "amount")
		checksumCol := s.C("ledger_entries", "checksum", "hash")
		appliedCol := s.C("ledger_entries", "applied_at", "applied")
		if legacyIDCol == "" {
			legacyIDCol = "legacy_id"
		}
		if sourceCol == "" {
			sourceCol = "source"
		}
		if refCol == "" {
			refCol = "ref"
		}
		if fidCol == "" {
			fidCol = "flight_id"
		}
		if kindCol == "" {
			kindCol = "kind"
		}
		if amountCol == "" {
			amountCol = "amount_kg"
		}
		if checksumCol == "" {
			checksumCol = "checksum"
		}
		if appliedCol == "" {
			appliedCol = "applied_at"
		}
		qry := "INSERT INTO " + qi(tbl) + " (" + qi(sourceCol) + ", " + qi(legacyIDCol) + ", " + qi(refCol) + ", " + qi(fidCol) + ", " + qi(kindCol) + ", " + qi(amountCol) + ", " + qi(checksumCol) + ", " + qi(appliedCol) + ") VALUES ('legacy', $1, $2, $3, $4, $5, $6, $7) ON CONFLICT (" + qi(legacyIDCol) + ") DO NOTHING"
		imported := 0
		for _, lr := range rows {
			res, err := tx.ExecContext(ctx, qry, lr.ID, lr.Ref, lr.FlightID, lr.Kind, lr.AmountInt, lr.Checksum, now)
			if err != nil {
				writeInternal(w, err)
				return
			}
			if n, err := res.RowsAffected(); err == nil && n > 0 {
				imported++
			}
		}
		var pgCount int64
		if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+qi(tbl)).Scan(&pgCount); err != nil {
			writeInternal(w, err)
			return
		}
		if err := tx.Commit(); err != nil {
			writeInternal(w, err)
			return
		}
		writeJSON(w, 200, struct {
			Scanned     int    "json:\"scanned\""
			Imported    int    "json:\"imported\""
			Skipped     int    "json:\"skipped\""
			LegacyCount int    "json:\"legacy_count\""
			PGCount     int64  "json:\"pg_count\""
			LegacyHash  string "json:\"legacy_hash\""
		}{len(rows), imported, len(rows) - imported, len(rows), pgCount, ledgerHash(rows)})
	}
}

func handleReplay(pg *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			SnapshotID string `json:"snapshot_id"`
			Kind       string `json:"kind"`
			BaseAmount int64  `json:"base_amount"`
			Events     []struct {
				EventID string `json:"event_id"`
				Delta   int64  `json:"delta"`
			} `json:"events"`
		}
		if e := decodeJSONBody(r, &req); e != nil {
			writeErr(w, e)
			return
		}
		if strings.TrimSpace(req.SnapshotID) == "" || strings.TrimSpace(req.Kind) == "" {
			writeErr(w, newErr(422, "VALIDATION", "snapshot_id and kind are required"))
			return
		}
		for _, ev := range req.Events {
			if strings.TrimSpace(ev.EventID) == "" {
				writeErr(w, newErr(422, "VALIDATION", "event_id is required"))
				return
			}
		}
		seen := map[string]bool{}
		for _, ev := range req.Events {
			if seen[ev.EventID] {
				writeErr(w, newErr(422, "DUPLICATE_EVENT_IN_REQUEST", "an event id is repeated in the request"))
				return
			}
			seen[ev.EventID] = true
		}
		digestDoc := struct {
			SnapshotID string `json:"snapshot_id"`
			Kind       string `json:"kind"`
			BaseAmount int64  `json:"base_amount"`
		}{req.SnapshotID, req.Kind, req.BaseAmount}
		db, _ := json.Marshal(digestDoc)
		digest := sha256Hex(db)
		ctx := r.Context()
		s, err := loadSchema(ctx, pg)
		if err != nil {
			writeInternal(w, err)
			return
		}
		tx, err := pg.BeginTx(ctx, nil)
		if err != nil {
			writeInternal(w, err)
			return
		}
		defer tx.Rollback()
		if err := advisoryLock(ctx, tx, "replay:"+req.SnapshotID); err != nil {
			writeInternal(w, err)
			return
		}
		sTbl := s.FindT("replay_snapshots")
		if sTbl == "" {
			writeInternal(w, fmt.Errorf("replay_snapshots table not found"))
			return
		}
		sidCol := s.C("replay_snapshots", "snapshot_id", "id")
		if sidCol == "" {
			sidCol = "snapshot_id"
		}
		digestCol := s.C("replay_snapshots", "digest", "snapshot_digest", "snapshot_hash", "hash", "sha256")
		baseCol := s.C("replay_snapshots", "base_amount", "base")
		if baseCol == "" {
			baseCol = "base_amount"
		}
		kindCol := s.C("replay_snapshots", "kind", "type")
		if kindCol == "" {
			kindCol = "kind"
		}
		existing, ok, err := oneRow(ctx, tx, "SELECT * FROM "+qi(sTbl)+" WHERE "+qi(sidCol)+" = $1 LIMIT 1", req.SnapshotID)
		if err != nil {
			writeInternal(w, err)
			return
		}
		now, err := getClock(ctx, tx, s)
		if err != nil {
			writeInternal(w, err)
			return
		}
		base := req.BaseAmount
		if ok {
			if existing.Str(digestCol) != digest {
				writeErr(w, newErr(409, "SNAPSHOT_CONFLICT", "snapshot already exists with a different digest"))
				return
			}
			base = existing.Int(baseCol)
		} else {
			if _, err := insertRow(ctx, tx, s, "replay_snapshots", []insCol{
				{Name: "snapshot_id", Cands: []string{"id"}, Val: req.SnapshotID, Required: true},
				{Name: "kind", Cands: []string{"type"}, Val: req.Kind, Required: true},
				{Name: "base_amount", Cands: []string{"base"}, Val: req.BaseAmount, Required: true},
				{Name: "digest", Cands: []string{"snapshot_digest", "snapshot_hash", "hash", "sha256"}, Val: digest, Required: true},
				{Name: "applied_at", Cands: []string{"applied"}, Val: now, Required: true},
			}); err != nil {
				writeInternal(w, err)
				return
			}
		}
		eTbl := s.FindT("replay_events")
		if eTbl == "" {
			writeInternal(w, fmt.Errorf("replay_events table not found"))
			return
		}
		eidCol := s.C("replay_events", "event_id", "id")
		if eidCol == "" {
			eidCol = "event_id"
		}
		esidCol := s.C("replay_events", "snapshot_id", "snapshot")
		if esidCol == "" {
			esidCol = "snapshot_id"
		}
		deltaCol := s.C("replay_events", "delta", "amount")
		if deltaCol == "" {
			deltaCol = "delta"
		}
		applied, skipped := 0, 0
		for _, ev := range req.Events {
			er, exists, err := oneRow(ctx, tx, "SELECT * FROM "+qi(eTbl)+" WHERE "+qi(eidCol)+" = $1 LIMIT 1", ev.EventID)
			if err != nil {
				writeInternal(w, err)
				return
			}
			if exists {
				if er.Str(esidCol) != req.SnapshotID || er.Int(deltaCol) != ev.Delta {
					writeErr(w, newErr(409, "EVENT_CONFLICT", "event already exists with a different snapshot or delta"))
					return
				}
				skipped++
				continue
			}
			if _, err := insertRow(ctx, tx, s, "replay_events", []insCol{
				{Name: "event_id", Cands: []string{"id"}, Val: ev.EventID, Required: true},
				{Name: "snapshot_id", Cands: []string{"snapshot"}, Val: req.SnapshotID, Required: true},
				{Name: "delta", Cands: []string{"amount"}, Val: ev.Delta, Required: true},
				{Name: "applied_at", Cands: []string{"applied"}, Val: now, Required: true},
			}); err != nil {
				if isUniqueViolation(err) {
					writeErr(w, newErr(409, "EVENT_CONFLICT", "event already exists with a different snapshot or delta"))
					return
				}
				writeInternal(w, err)
				return
			}
			applied++
		}
		var totalEvents, sumDelta int64
		qry := "SELECT COUNT(*) AS total_events, COALESCE(SUM(" + qi(deltaCol) + "),0) AS sum_delta FROM " + qi(eTbl) + " WHERE " + qi(esidCol) + " = $1"
		agg, _, err := oneRow(ctx, tx, qry, req.SnapshotID)
		if err != nil {
			writeInternal(w, err)
			return
		}
		if agg != nil {
			totalEvents = agg.Int("total_events")
			sumDelta = agg.Int("sum_delta")
		}
		if err := tx.Commit(); err != nil {
			writeInternal(w, err)
			return
		}
		writeJSON(w, 200, struct {
			SnapshotID  string `json:"snapshot_id"`
			Applied     int    `json:"applied"`
			Skipped     int    `json:"skipped"`
			TotalEvents int64  `json:"total_events"`
			Balance     int64  `json:"balance"`
		}{req.SnapshotID, applied, skipped, totalEvents, base + sumDelta})
	}
}

func handleGetReplay(pg *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		snapshotID := r.PathValue("snapshot_id")
		s, err := loadSchema(ctx, pg)
		if err != nil {
			writeInternal(w, err)
			return
		}
		sTbl := s.FindT("replay_snapshots")
		if sTbl == "" {
			writeErr(w, newErr(404, "SNAPSHOT_NOT_FOUND", "snapshot not found"))
			return
		}
		sidCol := s.C("replay_snapshots", "snapshot_id", "id")
		baseCol := s.C("replay_snapshots", "base_amount", "base")
		sr, ok, err := oneRow(ctx, pg, "SELECT * FROM "+qi(sTbl)+" WHERE "+qi(sidCol)+" = $1 LIMIT 1", snapshotID)
		if err != nil {
			writeInternal(w, err)
			return
		}
		if !ok {
			writeErr(w, newErr(404, "SNAPSHOT_NOT_FOUND", "snapshot not found"))
			return
		}
		base := sr.Int(baseCol)
		eTbl := s.FindT("replay_events")
		var totalEvents, sumDelta int64
		if eTbl != "" {
			esidCol := s.C("replay_events", "snapshot_id", "snapshot")
			deltaCol := s.C("replay_events", "delta", "amount")
			agg, _, err := oneRow(ctx, pg, "SELECT COUNT(*) AS total_events, COALESCE(SUM("+qi(deltaCol)+"),0) AS sum_delta FROM "+qi(eTbl)+" WHERE "+qi(esidCol)+" = $1", snapshotID)
			if err != nil {
				writeInternal(w, err)
				return
			}
			if agg != nil {
				totalEvents = agg.Int("total_events")
				sumDelta = agg.Int("sum_delta")
			}
		}
		writeJSON(w, 200, struct {
			SnapshotID  string `json:"snapshot_id"`
			Applied     int    `json:"applied"`
			Skipped     int    `json:"skipped"`
			TotalEvents int64  `json:"total_events"`
			Balance     int64  `json:"balance"`
		}{snapshotID, 0, 0, totalEvents, base + sumDelta})
	}
}

type pgLedgerRow struct {
	ID        int64
	LegacyID  int64
	HasLegacy bool
	Checksum  string
}

func readPGLedger(ctx context.Context, q querier, s *schemaInfo) ([]pgLedgerRow, error) {
	tbl := s.FindT("ledger_entries")
	if tbl == "" {
		return nil, nil
	}
	rows, err := queryMaps(ctx, q, "SELECT * FROM "+qi(tbl))
	if err != nil {
		return nil, err
	}
	idCol := s.C("ledger_entries", "id", "pg_id")
	lidCol := s.C("ledger_entries", "legacy_id", "legacy")
	chkCol := s.C("ledger_entries", "checksum", "hash")
	out := make([]pgLedgerRow, 0, len(rows))
	for _, r := range rows {
		lid := r.OptInt(lidCol)
		pr := pgLedgerRow{ID: r.Int(idCol), Checksum: r.Str(chkCol)}
		if lid != nil {
			pr.LegacyID = *lid
			pr.HasLegacy = true
		}
		out = append(out, pr)
	}
	return out, nil
}

func handleReconcile(pg *sql.DB, legacy *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		rows, err := readLegacy(ctx, legacy)
		if err != nil {
			writeInternal(w, err)
			return
		}
		s, err := loadSchema(ctx, pg)
		if err != nil {
			writeInternal(w, err)
			return
		}
		pgRows, err := readPGLedger(ctx, pg, s)
		if err != nil {
			writeInternal(w, err)
			return
		}
		legacyByID := map[int64]legacyRow{}
		for _, lr := range rows {
			legacyByID[lr.ID] = lr
		}
		pgByLegacy := map[int64]pgLedgerRow{}
		for _, pr := range pgRows {
			if pr.HasLegacy {
				pgByLegacy[pr.LegacyID] = pr
			}
		}
		missing := make([]int64, 0)
		mismatch := make([]int64, 0)
		for _, lr := range rows {
			pr, ok := pgByLegacy[lr.ID]
			if !ok {
				missing = append(missing, lr.ID)
				continue
			}
			if !lr.ChecksumOK || pr.Checksum != lr.Checksum {
				mismatch = append(mismatch, lr.ID)
			}
		}
		extra := make([]int64, 0)
		for _, pr := range pgRows {
			if !pr.HasLegacy {
				continue
			}
			if _, ok := legacyByID[pr.LegacyID]; !ok {
				extra = append(extra, pr.LegacyID)
			}
		}
		sort.Slice(missing, func(i, j int) bool { return missing[i] < missing[j] })
		sort.Slice(mismatch, func(i, j int) bool { return mismatch[i] < mismatch[j] })
		sort.Slice(extra, func(i, j int) bool { return extra[i] < extra[j] })
		diff := len(missing) + len(mismatch) + len(extra)
		writeJSON(w, 200, struct {
			Balanced         bool    `json:"balanced"`
			Differences      int     `json:"differences"`
			LegacyTotal      int     `json:"legacy_total"`
			PGTotal          int     `json:"pg_total"`
			Missing          []int64 `json:"missing"`
			ChecksumMismatch []int64 `json:"checksum_mismatch"`
			Extra            []int64 `json:"extra"`
		}{diff == 0, diff, len(rows), len(pgRows), missing, mismatch, extra})
	}
}

func handleCutover(pg *sql.DB, legacy *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ExpectedHash string `json:"expected_hash"`
		}
		if e := decodeJSONBody(r, &req); e != nil {
			writeErr(w, e)
			return
		}
		if strings.TrimSpace(req.ExpectedHash) == "" {
			writeErr(w, newErr(422, "VALIDATION", "expected_hash is required"))
			return
		}
		ctx := r.Context()
		rows, err := readLegacy(ctx, legacy)
		if err != nil {
			writeInternal(w, err)
			return
		}
		for _, lr := range rows {
			if !lr.ChecksumOK {
				writeErr(w, newErr(409, "LEGACY_CHECKSUM_MISMATCH", "legacy row checksum does not match its content"))
				return
			}
		}
		computed := ledgerHash(rows)
		if computed != req.ExpectedHash {
			writeErr(w, newErr(409, "HASH_MISMATCH", "expected_hash does not match the legacy ledger hash"))
			return
		}
		s, err := loadSchema(ctx, pg)
		if err != nil {
			writeInternal(w, err)
			return
		}
		tx, err := pg.BeginTx(ctx, nil)
		if err != nil {
			writeInternal(w, err)
			return
		}
		defer tx.Rollback()
		st, err := getCutoverState(ctx, tx, s, true)
		if err != nil {
			writeInternal(w, err)
			return
		}
		if st.Status == "COMPLETE" {
			writeErr(w, newErr(409, "ALREADY_CUTOVER", "cutover is already complete"))
			return
		}
		pgRows, err := readPGLedger(ctx, tx, s)
		if err != nil {
			writeInternal(w, err)
			return
		}
		pgByLegacy := map[int64]pgLedgerRow{}
		for _, pr := range pgRows {
			if pr.HasLegacy {
				pgByLegacy[pr.LegacyID] = pr
			}
		}
		for _, lr := range rows {
			pr, ok := pgByLegacy[lr.ID]
			if !ok {
				writeErr(w, newErr(409, "SYNC_INCOMPLETE", "a legacy row has not been imported"))
				return
			}
			if pr.Checksum != lr.Checksum {
				writeErr(w, newErr(409, "RECONCILE_MISMATCH", "imported checksum differs from the legacy row"))
				return
			}
		}
		now, err := getClock(ctx, tx, s)
		if err != nil {
			writeInternal(w, err)
			return
		}
		cTbl := s.FindT("cutover_state")
		if cTbl == "" {
			writeInternal(w, fmt.Errorf("cutover_state table not found"))
			return
		}
		upd := "UPDATE " + qi(cTbl) + " SET " +
			qi(s.C("cutover_state", "status")) + " = 'COMPLETE', " +
			qi(s.C("cutover_state", "expected_hash", "expected")) + " = $1, " +
			qi(s.C("cutover_state", "computed_hash", "computed")) + " = $2, " +
			qi(s.C("cutover_state", "cutover_at", "cutover")) + " = $3, " +
			qi(s.C("cutover_state", "legacy_count", "count")) + " = $4"
		idCol := s.C("cutover_state", "id")
		if idCol != "" {
			upd += " WHERE " + qi(idCol) + " = 1"
		}
		if _, err := tx.ExecContext(ctx, upd, req.ExpectedHash, computed, now, len(rows)); err != nil {
			writeInternal(w, err)
			return
		}
		if err := tx.Commit(); err != nil {
			writeInternal(w, err)
			return
		}
		ts := fmtTS(now)
		cnt := int64(len(rows))
		writeJSON(w, 200, cutoverView{Status: "COMPLETE", ExpectedHash: &req.ExpectedHash, ComputedHash: &computed, CutoverAt: &ts, LegacyCount: &cnt})
	}
}

func handleGetCutover(pg *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		s, err := loadSchema(ctx, pg)
		if err != nil {
			writeInternal(w, err)
			return
		}
		st, err := getCutoverState(ctx, pg, s, false)
		if err != nil {
			writeInternal(w, err)
			return
		}
		writeJSON(w, 200, stateView(st))
	}
}

func handleGetLegacy(pg *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		idStr := r.PathValue("id")
		id, err := strconv.ParseInt(idStr, 10, 64)
		if err != nil {
			writeErr(w, newErr(400, "BAD_ID", "id must be an integer"))
			return
		}
		s, err := loadSchema(ctx, pg)
		if err != nil {
			writeInternal(w, err)
			return
		}
		tbl := s.FindT("ledger_entries")
		lidCol := s.C("ledger_entries", "legacy_id", "legacy")
		rw, ok, err := oneRow(ctx, pg, "SELECT * FROM "+qi(tbl)+" WHERE "+qi(lidCol)+" = $1 LIMIT 1", id)
		if err != nil {
			writeInternal(w, err)
			return
		}
		if !ok {
			writeErr(w, newErr(404, "NOT_FOUND", "legacy row has not been imported"))
			return
		}
		st, err := getCutoverState(ctx, pg, s, false)
		if err != nil {
			writeInternal(w, err)
			return
		}
		var cutoverAt *string
		if st.CutoverAt != nil {
			ts := fmtTS(*st.CutoverAt)
			cutoverAt = &ts
		}
		writeJSON(w, 200, struct {
			PGID            int64   `json:"pg_id"`
			LegacyID        int64   `json:"legacy_id"`
			Source          string  `json:"source"`
			Ref             string  `json:"ref"`
			FlightID        string  `json:"flight_id"`
			Kind            string  `json:"kind"`
			AmountKg        int64   `json:"amount_kg"`
			Checksum        string  `json:"checksum"`
			AppliedAt       string  `json:"applied_at"`
			CutoverComplete bool    `json:"cutover_complete"`
			CutoverAt       *string `json:"cutover_at"`
		}{
			PGID:            rw.Int(s.C("ledger_entries", "id", "pg_id")),
			LegacyID:        rw.Int(lidCol),
			Source:          rw.Str(s.C("ledger_entries", "source")),
			Ref:             rw.Str(s.C("ledger_entries", "ref", "reference")),
			FlightID:        rw.Str(s.C("ledger_entries", "flight_id", "flight")),
			Kind:            rw.Str(s.C("ledger_entries", "kind", "type")),
			AmountKg:        rw.Int(s.C("ledger_entries", "amount_kg", "amount")),
			Checksum:        rw.Str(s.C("ledger_entries", "checksum", "hash")),
			AppliedAt:       fmtTS(rw.Time(s.C("ledger_entries", "applied_at", "applied"))),
			CutoverComplete: st.Status == "COMPLETE",
			CutoverAt:       cutoverAt,
		})
	}
}
