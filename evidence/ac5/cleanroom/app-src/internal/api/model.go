package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

type snapshotLine struct {
	AWB       string `json:"awb"`
	Pieces    int64  `json:"pieces"`
	WeightKg  int64  `json:"weight_kg"`
	VolumeDm3 int64  `json:"volume_dm3"`
}

type snapshotDoc struct {
	FlightID string         `json:"flight_id"`
	Lines    []snapshotLine `json:"lines"`
}

type snapshot struct {
	FlightID string
	Version  int64
	FrozenAt time.Time
	SHA256   string
	Lines    []snapshotLine
}

func parseEnvelope(raw string) []envKnot {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	var knots []envKnot
	if err := json.Unmarshal([]byte(raw), &knots); err != nil {
		var wrapper struct {
			Knots    []envKnot `json:"knots"`
			Points   []envKnot `json:"points"`
			Envelope []envKnot `json:"envelope"`
		}
		if err2 := json.Unmarshal([]byte(raw), &wrapper); err2 != nil {
			return nil
		}
		knots = wrapper.Knots
		if len(knots) == 0 {
			knots = wrapper.Points
		}
		if len(knots) == 0 {
			knots = wrapper.Envelope
		}
	}
	sort.Slice(knots, func(i, j int) bool { return knots[i].WeightKg < knots[j].WeightKg })
	return knots
}

func parseSnapshotLines(raw string) []snapshotLine {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "null" {
		return nil
	}
	var lines []snapshotLine
	if strings.HasPrefix(raw, "[") {
		if err := json.Unmarshal([]byte(raw), &lines); err == nil {
			return lines
		}
	}
	var doc snapshotDoc
	if err := json.Unmarshal([]byte(raw), &doc); err == nil && doc.Lines != nil {
		return doc.Lines
	}
	var wrapper struct {
		Lines []snapshotLine `json:"lines"`
	}
	if err := json.Unmarshal([]byte(raw), &wrapper); err == nil {
		return wrapper.Lines
	}
	return nil
}

func getSnapshot(ctx context.Context, q querier, s *schemaInfo, flightID string) (*snapshot, error) {
	tbl := s.FindT("flight_snapshots")
	if tbl == "" {
		return nil, nil
	}
	fidCol := s.C("flight_snapshots", "flight_id", "flight")
	if fidCol == "" {
		fidCol = "flight_id"
	}
	r, ok, err := oneRow(ctx, q, "SELECT * FROM "+qi(tbl)+" WHERE "+qi(fidCol)+" = $1 LIMIT 1", flightID)
	if err != nil || !ok {
		return nil, err
	}
	verCol := s.C("flight_snapshots", "version", "snapshot_version")
	shaCol := s.C("flight_snapshots", "sha256", "snapshot_sha256", "hash", "digest")
	frozenCol := s.C("flight_snapshots", "frozen_at", "created_at", "frozen")
	linesCol := s.C("flight_snapshots", "lines", "lines_json", "payload", "document", "data")
	snap := &snapshot{
		FlightID: flightID,
		Version:  1,
		SHA256:   r.Str(shaCol),
		Lines:    parseSnapshotLines(r.Str(linesCol)),
	}
	if verCol != "" {
		snap.Version = r.Int(verCol)
	}
	if frozenCol != "" {
		snap.FrozenAt = r.Time(frozenCol)
	}
	return snap, nil
}

func makeSnapshotDoc(flightID string, lines []snapshotLine) []byte {
	if lines == nil {
		lines = []snapshotLine{}
	}
	doc := snapshotDoc{FlightID: flightID, Lines: lines}
	b, _ := json.Marshal(doc)
	return b
}

func getClock(ctx context.Context, q querier, s *schemaInfo) (time.Time, error) {
	tbl := s.FindT("clock")
	if tbl == "" {
		return time.Time{}, errors.New("clock table not found")
	}
	r, ok, err := oneRow(ctx, q, "SELECT * FROM "+qi(tbl)+" LIMIT 1")
	if err != nil {
		return time.Time{}, err
	}
	if !ok {
		return time.Time{}, errors.New("clock row not found")
	}
	col := s.C("clock", "now_ts", "now", "value", "ts", "current_time", "clock")
	if col == "" {
		col = "now"
	}
	t := r.Time(col)
	if t.IsZero() {
		return time.Time{}, errors.New("clock value is empty")
	}
	return t, nil
}

type envKnot struct {
	WeightKg int64 `json:"weight_kg"`
	LoCm     int64 `json:"lo_cm"`
	HiCm     int64 `json:"hi_cm"`
}

type flightInfo struct {
	FlightID     string
	AircraftType string
	CutoffAt     time.Time
	Envelope     []envKnot
	MTOWKg       int64
	MaxPayloadKg int64
	DowKg        int64
	DowArmCm     int64
}

var (
	mtowCands    = []string{"mtow_kg", "mtow", "max_takeoff_weight_kg", "max_takeoff_kg", "mtow_weight_kg"}
	payloadCands = []string{"max_payload_kg", "max_payload", "max_payload_weight_kg", "payload_kg"}
	dowCands     = []string{"dow_kg", "dow", "dry_operating_weight_kg", "dry_operating_weight"}
	dowArmCands  = []string{"dow_arm_cm", "dow_arm", "dry_operating_arm_cm", "dry_operating_arm"}
)

func firstIntFrom(rows []row, cands []string) (int64, bool) {
	for _, r := range rows {
		for _, c := range cands {
			if v, ok := r[strings.ToLower(c)]; ok && v != nil {
				if n, ok2 := anyToInt(v); ok2 {
					return n, true
				}
			}
		}
	}
	return 0, false
}

func getFlight(ctx context.Context, q querier, s *schemaInfo, flightID string, forUpdate bool) (*flightInfo, error) {
	tbl := s.FindT("flights")
	if tbl == "" {
		return nil, nil
	}
	idCol := s.C("flights", "flight_id", "id", "flight")
	if idCol == "" {
		idCol = "flight_id"
	}
	qry := "SELECT * FROM " + qi(tbl) + " WHERE " + qi(idCol) + " = $1"
	if forUpdate {
		qry += " FOR UPDATE"
	}
	r, ok, err := oneRow(ctx, q, qry, flightID)
	if err != nil || !ok {
		return nil, err
	}
	f := &flightInfo{FlightID: flightID}
	acCol := s.C("flights", "aircraft_type", "aircraft", "aircraft_type_id", "type_id", "type", "ac_type")
	f.AircraftType = r.Str(acCol)
	cutCol := s.C("flights", "cutoff_at", "cutoff")
	f.CutoffAt = r.Time(cutCol)
	envCol := s.C("flights", "envelope", "cg_envelope", "weight_envelope")
	f.Envelope = parseEnvelope(r.Str(envCol))

	var acRow []row
	if acTbl := s.FindT("aircraft_types"); acTbl != "" && f.AircraftType != "" {
		all, err := queryMaps(ctx, q, "SELECT * FROM "+qi(acTbl))
		if err != nil {
			return nil, err
		}
		for _, ar := range all {
			matched := false
			for _, kc := range []string{"id", "aircraft_type", "aircraft_type_id", "aircraft", "type", "type_id", "code", "name"} {
				if v, ok := ar[kc]; ok && v != nil && ar.Str(kc) == f.AircraftType {
					matched = true
					break
				}
			}
			if matched {
				acRow = []row{ar}
				break
			}
		}
	}
	f.MTOWKg = 0
	if n, ok := firstIntFrom(acRow, mtowCands); ok {
		f.MTOWKg = n
	} else if n, ok := firstIntFrom([]row{r}, mtowCands); ok {
		f.MTOWKg = n
	}
	if n, ok := firstIntFrom(acRow, payloadCands); ok {
		f.MaxPayloadKg = n
	} else if n, ok := firstIntFrom([]row{r}, payloadCands); ok {
		f.MaxPayloadKg = n
	}
	if n, ok := firstIntFrom(acRow, dowCands); ok {
		f.DowKg = n
	} else if n, ok := firstIntFrom([]row{r}, dowCands); ok {
		f.DowKg = n
	}
	if n, ok := firstIntFrom(acRow, dowArmCands); ok {
		f.DowArmCm = n
	} else if n, ok := firstIntFrom([]row{r}, dowArmCands); ok {
		f.DowArmCm = n
	}
	return f, nil
}

type positionInfo struct {
	Name        string
	ArmCm       int64
	MaxWeightKg int64
	Reefer      bool
}

var aircraftColCands = []string{"aircraft_type", "aircraft_type_id", "aircraft", "aircraft_id", "type_id", "type", "ac_type"}

func getPositions(ctx context.Context, q querier, s *schemaInfo, aircraftType string) (map[string]positionInfo, error) {
	out := map[string]positionInfo{}
	tbl := s.FindT("positions")
	if tbl == "" {
		return out, nil
	}
	rows, err := queryMaps(ctx, q, "SELECT * FROM "+qi(tbl))
	if err != nil {
		return nil, err
	}
	acCol := s.C("positions", aircraftColCands...)
	posCol := s.C("positions", "position", "position_code", "pos", "code", "name", "id")
	armCol := s.C("positions", "arm_cm", "arm", "moment_arm_cm", "moment_arm", "station_arm_cm")
	maxCol := s.C("positions", "max_weight_kg", "max_weight", "max_kg", "weight_limit_kg", "max_weight_limit_kg")
	reeferCol := s.C("positions", "reefer", "is_reefer", "has_reefer", "temp_controlled", "temperature_controlled", "reefer_capable")
	for _, r := range rows {
		if acCol != "" && aircraftType != "" && r.Str(acCol) != aircraftType {
			continue
		}
		name := r.Str(posCol)
		if name == "" {
			continue
		}
		out[name] = positionInfo{
			Name:        name,
			ArmCm:       r.Int(armCol),
			MaxWeightKg: r.Int(maxCol),
			Reefer:      r.Bool(reeferCol),
		}
	}
	return out, nil
}

func getNeighbours(ctx context.Context, q querier, s *schemaInfo, aircraftType string) (map[string]map[string]bool, error) {
	out := map[string]map[string]bool{}
	tbl := s.FindT("position_neighbours")
	if tbl == "" {
		return out, nil
	}
	rows, err := queryMaps(ctx, q, "SELECT * FROM "+qi(tbl))
	if err != nil {
		return nil, err
	}
	acCol := s.C("position_neighbours", aircraftColCands...)
	aCol := s.C("position_neighbours", "position", "position_a", "pos_a", "from_position", "station", "a", "source")
	bCol := s.C("position_neighbours", "neighbour", "neighbor", "neighbour_position", "neighbor_position", "position_b", "pos_b", "to_position", "adjacent", "b", "target")
	if aCol == "" || bCol == "" {
		return out, nil
	}
	add := func(a, b string) {
		if a == "" || b == "" {
			return
		}
		if out[a] == nil {
			out[a] = map[string]bool{}
		}
		out[a][b] = true
	}
	for _, r := range rows {
		if acCol != "" && aircraftType != "" && r.Str(acCol) != aircraftType {
			continue
		}
		a, b := r.Str(aCol), r.Str(bCol)
		add(a, b)
		add(b, a)
	}
	return out, nil
}

type uldTypeInfo struct {
	TareKg       int64
	MaxGrossKg   int64
	MaxVolumeDm3 int64
}

func getUldType(ctx context.Context, q querier, s *schemaInfo, uldType string) (*uldTypeInfo, bool, error) {
	tbl := s.FindT("uld_types")
	if tbl == "" {
		return nil, false, nil
	}
	keyCol := s.C("uld_types", "uld_type", "type", "code", "uld_code", "name", "id")
	if keyCol == "" {
		keyCol = "uld_type"
	}
	r, ok, err := oneRow(ctx, q, "SELECT * FROM "+qi(tbl)+" WHERE "+qi(keyCol)+" = $1 LIMIT 1", uldType)
	if err != nil || !ok {
		return nil, false, err
	}
	info := &uldTypeInfo{
		TareKg:       r.Int(s.C("uld_types", "tare_kg", "tare", "empty_kg")),
		MaxGrossKg:   r.Int(s.C("uld_types", "max_gross_kg", "max_gross", "max_gross_weight_kg", "gross_limit_kg")),
		MaxVolumeDm3: r.Int(s.C("uld_types", "max_volume_dm3", "max_volume", "volume_limit_dm3")),
	}
	return info, true, nil
}

// ---------- idempotency ----------

type idemStored struct {
	Status int
	Body   []byte
}

func getIdem(ctx context.Context, q querier, s *schemaInfo, scope, key string) (*idemStored, bool, error) {
	tbl := s.FindT("idempotency")
	if tbl == "" {
		return nil, false, nil
	}
	scopeCol := s.C("idempotency", "scope", "namespace", "kind")
	keyCol := s.C("idempotency", "idem_key", "idempotency_key", "key")
	statusCol := s.C("idempotency", "status", "http_status", "status_code", "response_status")
	bodyCol := s.C("idempotency", "body", "response_body", "response_json", "json_body")
	if scopeCol == "" {
		scopeCol = "scope"
	}
	if keyCol == "" {
		keyCol = "idem_key"
	}
	if statusCol == "" {
		statusCol = "status"
	}
	if bodyCol == "" {
		bodyCol = "body"
	}
	r, ok, err := oneRow(ctx, q, "SELECT * FROM "+qi(tbl)+" WHERE "+qi(scopeCol)+" = $1 AND "+qi(keyCol)+" = $2 LIMIT 1", scope, key)
	if err != nil || !ok {
		return nil, false, err
	}
	return &idemStored{Status: int(r.Int(statusCol)), Body: []byte(r.Str(bodyCol))}, true, nil
}

func putIdem(ctx context.Context, q querier, s *schemaInfo, scope, key string, status int, body []byte, now time.Time) error {
	cols := []insCol{
		{Name: "scope", Val: scope, Required: true},
		{Name: "idem_key", Cands: []string{"idempotency_key", "key"}, Val: key, Required: true},
		{Name: "status", Cands: []string{"http_status", "status_code", "response_status"}, Val: status, Required: true},
		{Name: "body", Cands: []string{"response_body", "response_json", "json_body"}, Val: string(body), Required: true},
		{Name: "created_at", Cands: []string{"created"}, Val: now, Required: false},
	}
	_, err := insertRow(ctx, q, s, "idempotency", cols)
	if isUniqueViolation(err) {
		tbl := s.T("idempotency")
		scopeCol := s.C("idempotency", "scope", "namespace", "kind")
		keyCol := s.C("idempotency", "idem_key", "idempotency_key", "key")
		statusCol := s.C("idempotency", "status", "http_status", "status_code", "response_status")
		bodyCol := s.C("idempotency", "body", "response_body", "response_json", "json_body")
		_, err = q.ExecContext(ctx, "UPDATE "+qi(tbl)+" SET "+qi(statusCol)+" = $1, "+qi(bodyCol)+" = $2 WHERE "+qi(scopeCol)+" = $3 AND "+qi(keyCol)+" = $4", status, string(body), scope, key)
	}
	return err
}

func releaseExists(ctx context.Context, q querier, s *schemaInfo, flightID string) (bool, error) {
	tbl := s.FindT("releases")
	if tbl == "" {
		return false, nil
	}
	fidCol := s.C("releases", "flight_id", "flight")
	if fidCol == "" {
		fidCol = "flight_id"
	}
	rows, err := queryMaps(ctx, q, "SELECT * FROM "+qi(tbl)+" WHERE "+qi(fidCol)+" = $1 LIMIT 1", flightID)
	if err != nil {
		return false, err
	}
	return len(rows) > 0, nil
}

func advisoryLock(ctx context.Context, q querier, tag string) error {
	_, err := q.ExecContext(ctx, "SELECT pg_advisory_xact_lock(hashtext($1)::bigint)", tag)
	return err
}

// helper for logging-style errors without importing log everywhere
func errf(format string, args ...any) error { return fmt.Errorf(format, args...) }
