package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strings"
	"time"
)

type envPoint struct {
	WeightKg int `json:"weight_kg"`
	LoCm     int `json:"lo_cm"`
	HiCm     int `json:"hi_cm"`
}

type flightInfo struct {
	FlightID     string
	AircraftType string
	DowKg        int
	DowArmCm     int
	MtowKg       int
	MaxPayloadKg int
	Envelope     []envPoint
}

type positionInfo struct {
	Position    string
	ArmCm       int
	MaxWeightKg int
	Reefer      bool
}

type planItem struct {
	ID        int64  `json:"-"`
	AWB       string `json:"awb"`
	UldID     string `json:"uld_id"`
	Position  string `json:"position"`
	Pieces    int    `json:"pieces"`
	WeightKg  int    `json:"weight_kg"`
	VolumeDm3 int    `json:"volume_dm3"`
	DGClass   string `json:"dg_class"`
	TempClass string `json:"temp_class"`
}

type uldReport struct {
	UldID         string `json:"uld_id"`
	UldType       string `json:"uld_type"`
	Position      string `json:"position"`
	TareKg        int    `json:"tare_kg"`
	ItemsWeightKg int    `json:"items_weight_kg"`
	GrossKg       int    `json:"gross_kg"`
	VolumeDm3     int    `json:"volume_dm3"`
	AwbCount      int    `json:"awb_count"`
}

type planReport struct {
	OK             bool        `json:"ok"`
	Errors         []string    `json:"errors"`
	FlightID       string      `json:"flight_id"`
	SnapshotSHA256 string      `json:"snapshot_sha256"`
	TotalWeightKg  int         `json:"total_weight_kg"`
	PayloadKg      int         `json:"payload_kg"`
	MomentKgCm     int64       `json:"moment_kg_cm"`
	CGCentiCm      int         `json:"cg_centi_cm"`
	LoCentiCm      int         `json:"lo_centi_cm"`
	HiCentiCm      int         `json:"hi_centi_cm"`
	Ulds           []uldReport `json:"ulds"`
}

var errNoSnapshot = errors.New("no frozen snapshot")

type planServer struct {
	pg *sql.DB
}

func RegisterPlan(mux *http.ServeMux, pg *sql.DB, _ *sql.DB) {
	s := &planServer{pg: pg}
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]any{"ok": true, "service": "plannerd"})
	})
	mux.HandleFunc("POST /ulds", func(w http.ResponseWriter, r *http.Request) {
		if err := s.handleCreateULD(w, r); err != nil {
			writeErr(w, err)
		}
	})
	mux.HandleFunc("POST /load-plan/items", func(w http.ResponseWriter, r *http.Request) {
		if err := s.handleAddItem(w, r); err != nil {
			writeErr(w, err)
		}
	})
	mux.HandleFunc("GET /flights/{flight_id}/plan", func(w http.ResponseWriter, r *http.Request) {
		if err := s.handleGetPlan(w, r); err != nil {
			writeErr(w, err)
		}
	})
	mux.HandleFunc("POST /flights/{flight_id}/validate", func(w http.ResponseWriter, r *http.Request) {
		if err := s.handleValidate(w, r); err != nil {
			writeErr(w, err)
		}
	})
	mux.HandleFunc("POST /flights/{flight_id}/release", func(w http.ResponseWriter, r *http.Request) {
		if err := s.handleRelease(w, r); err != nil {
			writeErr(w, err)
		}
	})
	mux.HandleFunc("GET /flights/{flight_id}/release", func(w http.ResponseWriter, r *http.Request) {
		if err := s.handleGetRelease(w, r); err != nil {
			writeErr(w, err)
		}
	})
	mux.HandleFunc("PUT /admin/fault", func(w http.ResponseWriter, r *http.Request) {
		if err := s.handleFault(w, r); err != nil {
			writeErr(w, err)
		}
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeErr(w, newErr(404, "NOT_FOUND", nil, "unknown route"))
	})
}

var dgIncompat = map[string][]string{
	"NONE": {},
	"RX":   {"RX", "CA", "CO", "ID"},
	"CA":   {"RX", "CA", "CO"},
	"CO":   {"RX", "CA", "CO"},
	"ID":   {"RX", "ID"},
}

func dgConflict(a, b string) bool {
	for _, x := range dgIncompat[a] {
		if x == b {
			return true
		}
	}
	return false
}

func lockFlight(ctx context.Context, tx *sql.Tx, flightID string) error {
	_, err := tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(hashtext($1))", flightID)
	return err
}

func loadFlight(ctx context.Context, q queryer, flightID string) (*flightInfo, error) {
	fi := &flightInfo{FlightID: flightID}
	var envRaw []byte
	err := q.QueryRowContext(ctx, "SELECT aircraft_type, dow_kg, dow_arm_cm, mtow_kg, max_payload_kg, envelope::text FROM flights WHERE flight_id = $1", flightID).Scan(&fi.AircraftType, &fi.DowKg, &fi.DowArmCm, &fi.MtowKg, &fi.MaxPayloadKg, &envRaw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, newErr(404, "FLIGHT_NOT_FOUND", map[string]any{"flight_id": flightID}, "flight does not exist")
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(envRaw, &fi.Envelope); err != nil {
		return nil, err
	}
	return fi, nil
}

func loadPositions(ctx context.Context, q queryer, aircraftType string) (map[string]positionInfo, map[string][]string, error) {
	positions := map[string]positionInfo{}
	rows, err := q.QueryContext(ctx, "SELECT position, arm_cm, max_weight_kg, reefer FROM aircraft_positions WHERE aircraft_type = $1", aircraftType)
	if err != nil {
		return nil, nil, err
	}
	for rows.Next() {
		var p positionInfo
		if err := rows.Scan(&p.Position, &p.ArmCm, &p.MaxWeightKg, &p.Reefer); err != nil {
			rows.Close()
			return nil, nil, err
		}
		positions[p.Position] = p
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, nil, err
	}
	rows.Close()
	neighbors := map[string][]string{}
	nrows, err := q.QueryContext(ctx, "SELECT position, neighbor FROM position_neighbors WHERE aircraft_type = $1", aircraftType)
	if err != nil {
		return nil, nil, err
	}
	for nrows.Next() {
		var a, b string
		if err := nrows.Scan(&a, &b); err != nil {
			nrows.Close()
			return nil, nil, err
		}
		neighbors[a] = append(neighbors[a], b)
		neighbors[b] = append(neighbors[b], a)
	}
	if err := nrows.Err(); err != nil {
		nrows.Close()
		return nil, nil, err
	}
	nrows.Close()
	return positions, neighbors, nil
}

func (s *planServer) handleFault(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		Point string `json:"point"`
	}
	if err := decodeJSON(r, &req); err != nil {
		return err
	}
	point := strings.TrimSpace(req.Point)
	if point == "" {
		if _, err := s.pg.ExecContext(r.Context(), "DELETE FROM fault_injection"); err != nil {
			return err
		}
	} else {
		if _, err := s.pg.ExecContext(r.Context(), "INSERT INTO fault_injection(point) VALUES ($1) ON CONFLICT (point) DO NOTHING", point); err != nil {
			return err
		}
	}
	rows, err := s.pg.QueryContext(r.Context(), "SELECT point FROM fault_injection ORDER BY point")
	if err != nil {
		return err
	}
	defer rows.Close()
	points := make([]string, 0)
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return err
		}
		points = append(points, p)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	writeJSON(w, 200, map[string]any{"faults": points})
	return nil
}

func (s *planServer) handleCreateULD(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		UldID    string `json:"uld_id"`
		FlightID string `json:"flight_id"`
		UldType  string `json:"uld_type"`
	}
	if err := decodeJSON(r, &req); err != nil {
		return err
	}
	req.UldID = strings.TrimSpace(req.UldID)
	if req.UldID == "" || len(req.UldID) > 32 {
		return newErr(422, "VALIDATION", map[string]any{"field": "uld_id"}, "uld_id must be 1..32 characters")
	}
	ctx := r.Context()
	now, err := readClock(ctx, s.pg)
	if err != nil {
		return err
	}
	var tare, maxGross, maxVol int
	err = s.pg.QueryRowContext(ctx, "SELECT tare_kg, max_gross_kg, max_volume_dm3 FROM uld_types WHERE uld_type = $1", req.UldType).Scan(&tare, &maxGross, &maxVol)
	if errors.Is(err, sql.ErrNoRows) {
		return newErr(422, "UNKNOWN_ULD_TYPE", map[string]any{"uld_type": req.UldType}, "uld_type does not exist")
	}
	if err != nil {
		return err
	}
	var one int
	err = s.pg.QueryRowContext(ctx, "SELECT 1 FROM flights WHERE flight_id = $1", req.FlightID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return newErr(404, "FLIGHT_NOT_FOUND", map[string]any{"flight_id": req.FlightID}, "flight does not exist")
	}
	if err != nil {
		return err
	}
	_, err = s.pg.ExecContext(ctx, "INSERT INTO ulds(uld_id, flight_id, uld_type, tare_kg, max_gross_kg, max_volume_dm3, position, created_at) VALUES ($1,$2,$3,$4,$5,$6,NULL,$7)", req.UldID, req.FlightID, req.UldType, tare, maxGross, maxVol, now)
	if isUniqueViolation(err) {
		return newErr(409, "ULD_EXISTS", map[string]any{"uld_id": req.UldID}, "uld already exists")
	}
	if err != nil {
		return err
	}
	writeJSON(w, 201, map[string]any{"uld_id": req.UldID, "flight_id": req.FlightID, "uld_type": req.UldType, "tare_kg": tare, "max_gross_kg": maxGross, "max_volume_dm3": maxVol, "position": nil})
	return nil
}

func (s *planServer) handleAddItem(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		AWB      string `json:"awb"`
		UldID    string `json:"uld_id"`
		Position string `json:"position"`
	}
	if err := decodeJSON(r, &req); err != nil {
		return err
	}
	if req.AWB == "" || req.UldID == "" || req.Position == "" {
		return newErr(422, "VALIDATION", nil, "awb, uld_id and position are required")
	}
	ctx := r.Context()
	tx, err := s.pg.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var flightID string
	var tare, maxGross, maxVol int
	var uldPos sql.NullString
	err = tx.QueryRowContext(ctx, "SELECT flight_id, tare_kg, max_gross_kg, max_volume_dm3, position FROM ulds WHERE uld_id = $1 FOR UPDATE", req.UldID).Scan(&flightID, &tare, &maxGross, &maxVol, &uldPos)
	if errors.Is(err, sql.ErrNoRows) {
		return newErr(404, "ULD_NOT_FOUND", map[string]any{"uld_id": req.UldID}, "uld does not exist")
	}
	if err != nil {
		return err
	}
	if err := lockFlight(ctx, tx, flightID); err != nil {
		return err
	}
	var sealed bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM releases WHERE flight_id = $1)", flightID).Scan(&sealed); err != nil {
		return err
	}
	if sealed {
		return newErr(409, "RELEASE_SEALED", map[string]any{"flight_id": flightID}, "manifest is already sealed")
	}
	var snapVersion int
	var linesRaw []byte
	err = tx.QueryRowContext(ctx, "SELECT version, lines::text FROM flight_snapshots WHERE flight_id = $1 ORDER BY version DESC LIMIT 1", flightID).Scan(&snapVersion, &linesRaw)
	if errors.Is(err, sql.ErrNoRows) {
		return newErr(409, "NOT_FROZEN", map[string]any{"flight_id": flightID}, "flight must be frozen before planning")
	}
	if err != nil {
		return err
	}
	var lines []snapLine
	if err := json.Unmarshal(linesRaw, &lines); err != nil {
		return err
	}
	var line *snapLine
	for i := range lines {
		if lines[i].AWB == req.AWB {
			line = &lines[i]
			break
		}
	}
	if line == nil {
		return newErr(422, "AWB_NOT_IN_SNAPSHOT", map[string]any{"awb": req.AWB, "flight_id": flightID}, "awb is not part of the frozen snapshot")
	}
	var already bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM load_plan_items WHERE flight_id = $1 AND awb = $2)", flightID, req.AWB).Scan(&already); err != nil {
		return err
	}
	if already {
		return newErr(409, "ALREADY_ASSIGNED", map[string]any{"awb": req.AWB}, "awb is already assigned")
	}
	fi, err := loadFlight(ctx, tx, flightID)
	if err != nil {
		return err
	}
	positions, neighbors, err := loadPositions(ctx, tx, fi.AircraftType)
	if err != nil {
		return err
	}
	pos, ok := positions[req.Position]
	if !ok {
		return newErr(422, "UNKNOWN_POSITION", map[string]any{"position": req.Position, "aircraft_type": fi.AircraftType}, "position does not exist on this aircraft")
	}
	var temp, dg string
	if err := tx.QueryRowContext(ctx, "SELECT temp_class, dg_class FROM bookings WHERE awb = $1", req.AWB).Scan(&temp, &dg); err != nil {
		return err
	}
	if (temp == "CRT" || temp == "FRZ") && !pos.Reefer {
		return newErr(422, "TEMP_INCOMPATIBLE", map[string]any{"awb": req.AWB, "temp_class": temp, "position": req.Position}, "temperature class requires a reefer position")
	}
	if uldPos.Valid && uldPos.String != req.Position {
		return newErr(409, "ULD_POSITION_CONFLICT", map[string]any{"uld_id": req.UldID, "bound_position": uldPos.String, "requested_position": req.Position}, "uld is bound to another position")
	}
	if !uldPos.Valid {
		var used bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM ulds WHERE flight_id = $1 AND position = $2 AND uld_id <> $3)", flightID, req.Position, req.UldID).Scan(&used); err != nil {
			return err
		}
		if used {
			return newErr(409, "POSITION_OCCUPIED", map[string]any{"position": req.Position}, "position is already occupied by another uld")
		}
	}
	sameRows, err := tx.QueryContext(ctx, "SELECT DISTINCT b.dg_class FROM load_plan_items i JOIN bookings b ON b.awb = i.awb WHERE i.uld_id = $1", req.UldID)
	if err != nil {
		return err
	}
	sameClasses := make([]string, 0)
	for sameRows.Next() {
		var c string
		if err := sameRows.Scan(&c); err != nil {
			sameRows.Close()
			return err
		}
		sameClasses = append(sameClasses, c)
	}
	if err := sameRows.Err(); err != nil {
		sameRows.Close()
		return err
	}
	sameRows.Close()
	for _, c := range sameClasses {
		if dgConflict(dg, c) {
			return newErr(422, "DG_ISOLATION", map[string]any{"scope": "same_uld", "uld_id": req.UldID, "dg_class": dg, "other_class": c}, "dangerous goods classes must be isolated")
		}
	}
	for _, npos := range neighbors[req.Position] {
		nrows, err := tx.QueryContext(ctx, "SELECT DISTINCT b.dg_class FROM ulds u JOIN load_plan_items i ON i.uld_id = u.uld_id JOIN bookings b ON b.awb = i.awb WHERE u.flight_id = $1 AND u.position = $2", flightID, npos)
		if err != nil {
			return err
		}
		nclasses := make([]string, 0)
		for nrows.Next() {
			var c string
			if err := nrows.Scan(&c); err != nil {
				nrows.Close()
				return err
			}
			nclasses = append(nclasses, c)
		}
		if err := nrows.Err(); err != nil {
			nrows.Close()
			return err
		}
		nrows.Close()
		for _, c := range nclasses {
			if dgConflict(dg, c) {
				return newErr(422, "DG_ISOLATION", map[string]any{"scope": "adjacent_position", "position": req.Position, "neighbor": npos, "dg_class": dg, "other_class": c}, "dangerous goods classes must be isolated from adjacent positions")
			}
		}
	}
	var curWeight, curVolume, curCount int
	if err := tx.QueryRowContext(ctx, "SELECT COALESCE(SUM(weight_kg),0), COALESCE(SUM(volume_dm3),0), COUNT(*) FROM load_plan_items WHERE uld_id = $1", req.UldID).Scan(&curWeight, &curVolume, &curCount); err != nil {
		return err
	}
	if tare+curWeight+line.WeightKg > maxGross {
		return newErr(422, "ULD_OVERWEIGHT", map[string]any{"uld_id": req.UldID, "gross_kg": tare + curWeight + line.WeightKg, "max_gross_kg": maxGross}, "uld gross weight exceeds its limit")
	}
	if curVolume+line.VolumeDm3 > maxVol {
		return newErr(422, "ULD_OVER_VOLUME", map[string]any{"uld_id": req.UldID, "volume_dm3": curVolume + line.VolumeDm3, "max_volume_dm3": maxVol}, "uld volume exceeds its limit")
	}
	if tare+curWeight+line.WeightKg > pos.MaxWeightKg {
		return newErr(422, "POSITION_OVERWEIGHT", map[string]any{"position": req.Position, "gross_kg": tare + curWeight + line.WeightKg, "max_weight_kg": pos.MaxWeightKg}, "position max weight exceeded")
	}
	if !uldPos.Valid {
		if _, err := tx.ExecContext(ctx, "UPDATE ulds SET position = $1 WHERE uld_id = $2", req.Position, req.UldID); err != nil {
			return err
		}
	}
	var placedPayload int
	if err := tx.QueryRowContext(ctx, "SELECT COALESCE(SUM(u.tare_kg + COALESCE((SELECT SUM(i.weight_kg) FROM load_plan_items i WHERE i.uld_id = u.uld_id), 0)), 0) FROM ulds u WHERE u.flight_id = $1 AND u.position IS NOT NULL", flightID).Scan(&placedPayload); err != nil {
		return err
	}
	payloadAfter := placedPayload + line.WeightKg
	if fi.DowKg+payloadAfter > fi.MtowKg {
		return newErr(422, "MTOW_EXCEEDED", map[string]any{"total_weight_kg": fi.DowKg + payloadAfter, "mtow_kg": fi.MtowKg}, "maximum takeoff weight exceeded")
	}
	if payloadAfter > fi.MaxPayloadKg {
		return newErr(422, "PAYLOAD_EXCEEDED", map[string]any{"payload_kg": payloadAfter, "max_payload_kg": fi.MaxPayloadKg}, "maximum payload exceeded")
	}
	now, err := readClock(ctx, tx)
	if err != nil {
		return err
	}
	var itemID int64
	if err := tx.QueryRowContext(ctx, "INSERT INTO load_plan_items(flight_id, awb, uld_id, position, pieces, weight_kg, volume_dm3, dg_class, created_at) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9) RETURNING id", flightID, req.AWB, req.UldID, req.Position, line.Pieces, line.WeightKg, line.VolumeDm3, dg, now).Scan(&itemID); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	writeJSON(w, 201, planItem{ID: itemID, AWB: req.AWB, UldID: req.UldID, Position: req.Position, Pieces: line.Pieces, WeightKg: line.WeightKg, VolumeDm3: line.VolumeDm3, DGClass: dg, TempClass: temp})
	return nil
}

func floorDiv(a, b int64) int64 {
	if a >= 0 {
		return a / b
	}
	return -((-a + b - 1) / b)
}

func envelopeBounds(env []envPoint, weight int) (int64, int64) {
	pts := make([]envPoint, len(env))
	copy(pts, env)
	sort.Slice(pts, func(i, j int) bool { return pts[i].WeightKg < pts[j].WeightKg })
	if len(pts) == 0 {
		return 0, 0
	}
	if weight <= pts[0].WeightKg {
		return int64(pts[0].LoCm) * 100, int64(pts[0].HiCm) * 100
	}
	last := pts[len(pts)-1]
	if weight >= last.WeightKg {
		return int64(last.LoCm) * 100, int64(last.HiCm) * 100
	}
	for i := 0; i+1 < len(pts); i++ {
		a, b := pts[i], pts[i+1]
		if weight >= a.WeightKg && weight <= b.WeightKg {
			dw := int64(b.WeightKg - a.WeightKg)
			lo := int64(a.LoCm)*100 + floorDiv(int64(b.LoCm-a.LoCm)*100*int64(weight-a.WeightKg), dw)
			hi := int64(a.HiCm)*100 + floorDiv(int64(b.HiCm-a.HiCm)*100*int64(weight-a.WeightKg), dw)
			return lo, hi
		}
	}
	return int64(last.LoCm) * 100, int64(last.HiCm) * 100
}

func computePlan(ctx context.Context, q queryer, flightID string) (*planReport, []planItem, error) {
	fi, err := loadFlight(ctx, q, flightID)
	if err != nil {
		return nil, nil, err
	}
	positions, neighbors, err := loadPositions(ctx, q, fi.AircraftType)
	if err != nil {
		return nil, nil, err
	}
	var snapVersion int
	var snapSHA string
	var linesRaw []byte
	err = q.QueryRowContext(ctx, "SELECT version, sha256, lines::text FROM flight_snapshots WHERE flight_id = $1 ORDER BY version DESC LIMIT 1", flightID).Scan(&snapVersion, &snapSHA, &linesRaw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, errNoSnapshot
	}
	if err != nil {
		return nil, nil, err
	}
	var lines []snapLine
	if err := json.Unmarshal(linesRaw, &lines); err != nil {
		return nil, nil, err
	}
	items := make([]planItem, 0)
	irows, err := q.QueryContext(ctx, "SELECT i.id, i.awb, i.uld_id, i.position, i.pieces, i.weight_kg, i.volume_dm3, b.dg_class, b.temp_class FROM load_plan_items i JOIN bookings b ON b.awb = i.awb WHERE i.flight_id = $1 ORDER BY i.awb, i.uld_id", flightID)
	if err != nil {
		return nil, nil, err
	}
	for irows.Next() {
		var it planItem
		if err := irows.Scan(&it.ID, &it.AWB, &it.UldID, &it.Position, &it.Pieces, &it.WeightKg, &it.VolumeDm3, &it.DGClass, &it.TempClass); err != nil {
			irows.Close()
			return nil, nil, err
		}
		items = append(items, it)
	}
	if err := irows.Err(); err != nil {
		irows.Close()
		return nil, nil, err
	}
	irows.Close()

	type uldAgg struct {
		info         uldReport
		maxGrossKg   int
		maxVolumeDm3 int
		classes      map[string]bool
	}
	aggs := map[string]*uldAgg{}
	order := make([]string, 0)
	urows, err := q.QueryContext(ctx, "SELECT uld_id, uld_type, COALESCE(position, ''), tare_kg, max_gross_kg, max_volume_dm3 FROM ulds WHERE flight_id = $1 ORDER BY uld_id", flightID)
	if err != nil {
		return nil, nil, err
	}
	for urows.Next() {
		var ag uldAgg
		if err := urows.Scan(&ag.info.UldID, &ag.info.UldType, &ag.info.Position, &ag.info.TareKg, &ag.maxGrossKg, &ag.maxVolumeDm3); err != nil {
			urows.Close()
			return nil, nil, err
		}
		ag.info.GrossKg = ag.info.TareKg
		ag.classes = map[string]bool{}
		aggs[ag.info.UldID] = &ag
		order = append(order, ag.info.UldID)
	}
	if err := urows.Err(); err != nil {
		urows.Close()
		return nil, nil, err
	}
	urows.Close()

	errs := map[string]bool{}
	byAWB := map[string][]planItem{}
	for _, it := range items {
		byAWB[it.AWB] = append(byAWB[it.AWB], it)
		ag := aggs[it.UldID]
		if ag == nil {
			errs["UNKNOWN_ULD"] = true
			continue
		}
		ag.info.ItemsWeightKg += it.WeightKg
		ag.info.GrossKg += it.WeightKg
		ag.info.VolumeDm3 += it.VolumeDm3
		ag.info.AwbCount++
		ag.classes[it.DGClass] = true
		if it.Position == "" {
			errs["MISSING_POSITION"] = true
		}
	}
	snapSet := map[string]bool{}
	for _, l := range lines {
		snapSet[l.AWB] = true
		pi := byAWB[l.AWB]
		if len(pi) == 0 {
			errs["PIECE_CONSERVATION"] = true
			continue
		}
		if len(pi) > 1 {
			errs["DUPLICATE_ASSIGNMENT"] = true
		}
		sp, sw, sv := 0, 0, 0
		for _, p := range pi {
			sp += p.Pieces
			sw += p.WeightKg
			sv += p.VolumeDm3
		}
		if sp != l.Pieces || sw != l.WeightKg || sv != l.VolumeDm3 {
			errs["PIECE_CONSERVATION"] = true
		}
	}
	for awb := range byAWB {
		if !snapSet[awb] {
			errs["UNKNOWN_AWB"] = true
		}
	}
	posCount := map[string]int{}
	posClasses := map[string]map[string]bool{}
	for _, id := range order {
		ag := aggs[id]
		if ag.info.Position == "" {
			if ag.info.AwbCount > 0 {
				errs["MISSING_POSITION"] = true
			}
			continue
		}
		pos, ok := positions[ag.info.Position]
		if !ok {
			errs["UNKNOWN_POSITION"] = true
			continue
		}
		posCount[ag.info.Position]++
		if ag.info.GrossKg > ag.maxGrossKg {
			errs["ULD_OVERWEIGHT"] = true
		}
		if ag.info.VolumeDm3 > ag.maxVolumeDm3 {
			errs["ULD_OVER_VOLUME"] = true
		}
		if ag.info.GrossKg > pos.MaxWeightKg {
			errs["POSITION_OVERWEIGHT"] = true
		}
		if posClasses[ag.info.Position] == nil {
			posClasses[ag.info.Position] = map[string]bool{}
		}
		for c := range ag.classes {
			posClasses[ag.info.Position][c] = true
		}
		for _, it := range items {
			if it.UldID != id {
				continue
			}
			if (it.TempClass == "CRT" || it.TempClass == "FRZ") && !pos.Reefer {
				errs["TEMP_INCOMPATIBLE"] = true
			}
		}
	}
	for _, n := range posCount {
		if n > 1 {
			errs["POSITION_CONFLICT"] = true
		}
	}
	for _, id := range order {
		ag := aggs[id]
		for a := range ag.classes {
			for b := range ag.classes {
				if dgConflict(a, b) {
					errs["DG_ISOLATION"] = true
				}
			}
		}
	}
	for pos, classes := range posClasses {
		for _, nb := range neighbors[pos] {
			other := posClasses[nb]
			if other == nil {
				continue
			}
			for a := range classes {
				for b := range other {
					if dgConflict(a, b) {
						errs["DG_ISOLATION"] = true
					}
				}
			}
		}
	}
	payload := 0
	moment := int64(fi.DowKg) * int64(fi.DowArmCm)
	for _, id := range order {
		ag := aggs[id]
		if ag.info.Position == "" {
			continue
		}
		payload += ag.info.GrossKg
		if pos, ok := positions[ag.info.Position]; ok {
			moment += int64(ag.info.GrossKg) * int64(pos.ArmCm)
		}
	}
	total := fi.DowKg + payload
	if total > fi.MtowKg {
		errs["MTOW_EXCEEDED"] = true
	}
	if payload > fi.MaxPayloadKg {
		errs["PAYLOAD_EXCEEDED"] = true
	}
	lo, hi := envelopeBounds(fi.Envelope, total)
	lhs := moment * 100
	if lhs < lo*int64(total) || lhs > hi*int64(total) {
		errs["CG_OUT_OF_ENVELOPE"] = true
	}
	errList := make([]string, 0, len(errs))
	for k := range errs {
		errList = append(errList, k)
	}
	sort.Strings(errList)
	uldReports := make([]uldReport, 0, len(order))
	for _, id := range order {
		uldReports = append(uldReports, aggs[id].info)
	}
	cgCenti := 0
	if total > 0 {
		cgCenti = int(floorDiv(lhs, int64(total)))
	}
	report := &planReport{OK: len(errList) == 0, Errors: errList, FlightID: flightID, SnapshotSHA256: snapSHA, TotalWeightKg: total, PayloadKg: payload, MomentKgCm: moment, CGCentiCm: cgCenti, LoCentiCm: int(lo), HiCentiCm: int(hi), Ulds: uldReports}
	return report, items, nil
}

func (s *planServer) handleGetPlan(w http.ResponseWriter, r *http.Request) error {
	flightID := r.PathValue("flight_id")
	report, items, err := computePlan(r.Context(), s.pg, flightID)
	if errors.Is(err, errNoSnapshot) {
		return newErr(409, "NOT_FROZEN", map[string]any{"flight_id": flightID}, "flight has no frozen snapshot")
	}
	if err != nil {
		return err
	}
	writeJSON(w, 200, map[string]any{"flight_id": flightID, "items": items, "report": report})
	return nil
}

func (s *planServer) handleValidate(w http.ResponseWriter, r *http.Request) error {
	flightID := r.PathValue("flight_id")
	report, _, err := computePlan(r.Context(), s.pg, flightID)
	if errors.Is(err, errNoSnapshot) {
		return newErr(409, "NOT_FROZEN", map[string]any{"flight_id": flightID}, "flight has no frozen snapshot")
	}
	if err != nil {
		return err
	}
	if report.OK {
		writeJSON(w, 200, report)
	} else {
		writeJSON(w, 422, report)
	}
	return nil
}

type releaseLine struct {
	AWB       string `json:"awb"`
	UldID     string `json:"uld_id"`
	Position  string `json:"position"`
	Pieces    int    `json:"pieces"`
	WeightKg  int    `json:"weight_kg"`
	VolumeDm3 int    `json:"volume_dm3"`
	DGClass   string `json:"dg_class"`
}

type manifestDoc struct {
	FlightID       string        `json:"flight_id"`
	Version        int           `json:"version"`
	SnapshotSHA256 string        `json:"snapshot_sha256"`
	SealedAt       string        `json:"sealed_at"`
	Lines          []releaseLine `json:"lines"`
}

type releaseView struct {
	FlightID       string        `json:"flight_id"`
	Version        int           `json:"version"`
	ManifestSHA256 string        `json:"manifest_sha256"`
	SnapshotSHA256 string        `json:"snapshot_sha256"`
	SealedAt       string        `json:"sealed_at"`
	Lines          []releaseLine `json:"lines"`
	IntegrityOK    bool          `json:"integrity_ok"`
}

func faultHit(ctx context.Context, q queryer, point string) (bool, error) {
	var n int
	if err := q.QueryRowContext(ctx, "SELECT COUNT(*) FROM fault_injection WHERE point = $1", point).Scan(&n); err != nil {
		return false, err
	}
	return n > 0, nil
}

func (s *planServer) handleRelease(w http.ResponseWriter, r *http.Request) error {
	flightID := r.PathValue("flight_id")
	key, err := requireIdemKey(r)
	if err != nil {
		return err
	}
	ctx := r.Context()
	tx, err := s.pg.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var one int
	err = tx.QueryRowContext(ctx, "SELECT 1 FROM flights WHERE flight_id = $1", flightID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return newErr(404, "FLIGHT_NOT_FOUND", map[string]any{"flight_id": flightID}, "flight does not exist")
	}
	if err != nil {
		return err
	}
	if err := lockFlight(ctx, tx, flightID); err != nil {
		return err
	}
	if status, body, found, err := idemGet(ctx, tx, "release", key); err != nil {
		return err
	} else if found {
		if err := tx.Commit(); err != nil {
			return err
		}
		writeRawJSON(w, status, body)
		return nil
	}
	var existing bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM releases WHERE flight_id = $1)", flightID).Scan(&existing); err != nil {
		return err
	}
	if existing {
		return newErr(409, "ALREADY_SEALED", map[string]any{"flight_id": flightID}, "flight manifest is already sealed")
	}
	report, items, err := computePlan(ctx, tx, flightID)
	if errors.Is(err, errNoSnapshot) {
		return newErr(409, "NOT_FROZEN", map[string]any{"flight_id": flightID}, "flight has no frozen snapshot")
	}
	if err != nil {
		return err
	}
	if !report.OK {
		return newErr(422, "PLAN_INVALID", map[string]any{"errors": report.Errors, "report": report}, "load plan is not valid")
	}
	now, err := readClock(ctx, tx)
	if err != nil {
		return err
	}
	lines := make([]releaseLine, 0, len(items))
	for _, it := range items {
		lines = append(lines, releaseLine{AWB: it.AWB, UldID: it.UldID, Position: it.Position, Pieces: it.Pieces, WeightKg: it.WeightKg, VolumeDm3: it.VolumeDm3, DGClass: it.DGClass})
	}
	manifest := manifestDoc{FlightID: flightID, Version: 1, SnapshotSHA256: report.SnapshotSHA256, SealedAt: utcStamp(now), Lines: lines}
	manBytes, err := json.Marshal(manifest)
	if err != nil {
		return err
	}
	manifestSHA := sha256Hex(manBytes)
	var releaseID int64
	// pgx does not implement Result.LastInsertId; RETURNING id is the portable path.
	err = tx.QueryRowContext(ctx, "INSERT INTO releases(flight_id, version, manifest_sha256, snapshot_sha256, sealed_at, idem_key, created_at) VALUES ($1,$2,$3,$4,$5,$6,$5) RETURNING id", flightID, 1, manifestSHA, report.SnapshotSHA256, now, key).Scan(&releaseID)
	if isUniqueViolation(err) {
		return newErr(409, "ALREADY_SEALED", map[string]any{"flight_id": flightID}, "flight manifest is already sealed")
	}
	if err != nil {
		return err
	}
	if hit, err := faultHit(ctx, tx, "after_release_insert"); err != nil {
		return err
	} else if hit {
		return newErr(500, "FAULT_INJECTED", map[string]any{"point": "after_release_insert"}, "fault injected after release insert")
	}
	for _, l := range lines {
		if _, err := tx.ExecContext(ctx, "INSERT INTO release_lines(release_id, awb, uld_id, position, pieces, weight_kg, volume_dm3, dg_class) VALUES ($1,$2,$3,$4,$5,$6,$7,$8)", releaseID, l.AWB, l.UldID, l.Position, l.Pieces, l.WeightKg, l.VolumeDm3, l.DGClass); err != nil {
			return err
		}
	}
	if hit, err := faultHit(ctx, tx, "after_release_lines"); err != nil {
		return err
	} else if hit {
		return newErr(500, "FAULT_INJECTED", map[string]any{"point": "after_release_lines"}, "fault injected after release lines")
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO outbox(event_type, aggregate, payload, created_at) VALUES ('ReleaseSealed', $1, $2::jsonb, $3)", flightID, string(manBytes), now); err != nil {
		return err
	}
	if hit, err := faultHit(ctx, tx, "after_outbox_insert"); err != nil {
		return err
	} else if hit {
		return newErr(500, "FAULT_INJECTED", map[string]any{"point": "after_outbox_insert"}, "fault injected after outbox insert")
	}
	view := releaseView{FlightID: flightID, Version: 1, ManifestSHA256: manifestSHA, SnapshotSHA256: report.SnapshotSHA256, SealedAt: utcStamp(now), Lines: lines, IntegrityOK: true}
	body, err := json.Marshal(view)
	if err != nil {
		return err
	}
	if err := idemPut(ctx, tx, "release", key, 200, body, now); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	writeRawJSON(w, 200, body)
	return nil
}

func (s *planServer) handleGetRelease(w http.ResponseWriter, r *http.Request) error {
	flightID := r.PathValue("flight_id")
	ctx := r.Context()
	var releaseID int64
	var version int
	var manifestSHA, snapshotSHA string
	var sealedAt time.Time
	err := s.pg.QueryRowContext(ctx, "SELECT id, version, manifest_sha256, snapshot_sha256, sealed_at FROM releases WHERE flight_id = $1", flightID).Scan(&releaseID, &version, &manifestSHA, &snapshotSHA, &sealedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return newErr(404, "NO_RELEASE", map[string]any{"flight_id": flightID}, "flight has no sealed release")
	}
	if err != nil {
		return err
	}
	rows, err := s.pg.QueryContext(ctx, "SELECT awb, uld_id, position, pieces, weight_kg, volume_dm3, dg_class FROM release_lines WHERE release_id = $1 ORDER BY awb", releaseID)
	if err != nil {
		return err
	}
	defer rows.Close()
	lines := make([]releaseLine, 0)
	for rows.Next() {
		var l releaseLine
		if err := rows.Scan(&l.AWB, &l.UldID, &l.Position, &l.Pieces, &l.WeightKg, &l.VolumeDm3, &l.DGClass); err != nil {
			return err
		}
		lines = append(lines, l)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	sealedStamp := utcStamp(sealedAt)
	doc := manifestDoc{FlightID: flightID, Version: version, SnapshotSHA256: snapshotSHA, SealedAt: sealedStamp, Lines: lines}
	docBytes, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	integrity := sha256Hex(docBytes) == manifestSHA
	writeJSON(w, 200, releaseView{FlightID: flightID, Version: version, ManifestSHA256: manifestSHA, SnapshotSHA256: snapshotSHA, SealedAt: sealedStamp, Lines: lines, IntegrityOK: integrity})
	return nil
}
