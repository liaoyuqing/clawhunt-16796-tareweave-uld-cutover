package api

import (
	"context"
	"database/sql"
	"net/http"
)

// ---------- models ----------

type bookingInfo struct {
	AWB       string
	FlightID  string
	DGClass   string
	TempClass string
}

type uldRow struct {
	ID           int64
	UldID        string
	FlightID     string
	UldType      string
	TareKg       int64
	MaxGrossKg   int64
	MaxVolumeDm3 int64
	Position     *string
}

type itemRow struct {
	ID        int64
	AWB       string
	UldID     string
	Position  string
	Pieces    int64
	WeightKg  int64
	VolumeDm3 int64
}

type planItemView struct {
	ID        int64  "json:\"id\""
	AWB       string "json:\"awb\""
	UldID     string "json:\"uld_id\""
	Position  string "json:\"position\""
	Pieces    int64  "json:\"pieces\""
	WeightKg  int64  "json:\"weight_kg\""
	VolumeDm3 int64  "json:\"volume_dm3\""
	DGClass   string "json:\"dg_class\""
	TempClass string "json:\"temp_class\""
}

type reportUld struct {
	UldID         string  "json:\"uld_id\""
	UldType       string  "json:\"uld_type\""
	Position      *string "json:\"position\""
	TareKg        int64   "json:\"tare_kg\""
	ItemsWeightKg int64   "json:\"items_weight_kg\""
	GrossKg       int64   "json:\"gross_kg\""
	VolumeDm3     int64   "json:\"volume_dm3\""
	AWBCount      int64   "json:\"awb_count\""
}

type planReport struct {
	OK             bool        "json:\"ok\""
	Errors         []string    "json:\"errors\""
	FlightID       string      "json:\"flight_id\""
	SnapshotSHA256 string      "json:\"snapshot_sha256\""
	TotalWeightKg  int64       "json:\"total_weight_kg\""
	PayloadKg      int64       "json:\"payload_kg\""
	MomentKgCm     int64       "json:\"moment_kg_cm\""
	CG             int64       "json:\"cg_centi_cm\""
	LoCentiCm      int64       "json:\"lo_centi_cm\""
	HiCentiCm      int64       "json:\"hi_centi_cm\""
	Ulds           []reportUld "json:\"ulds\""
}

// ---------- loading helpers ----------

func loadBookings(ctx context.Context, q querier, s *schemaInfo) (map[string]bookingInfo, error) {
	out := map[string]bookingInfo{}
	tbl := s.FindT("bookings")
	if tbl == "" {
		return out, nil
	}
	rows, err := queryMaps(ctx, q, "SELECT * FROM "+qi(tbl))
	if err != nil {
		return nil, err
	}
	awbCol := s.C("bookings", "awb", "airwaybill")
	fidCol := s.C("bookings", "flight_id", "flight")
	dgCol := s.C("bookings", "dg_class", "dangerous_goods_class", "dg")
	tempCol := s.C("bookings", "temp_class", "temp")
	for _, r := range rows {
		awb := r.Str(awbCol)
		out[awb] = bookingInfo{AWB: awb, FlightID: r.Str(fidCol), DGClass: r.Str(dgCol), TempClass: r.Str(tempCol)}
	}
	return out, nil
}

func rowToUld(s *schemaInfo, r row) uldRow {
	return uldRow{
		ID:           r.Int(s.C("ulds", "id")),
		UldID:        r.Str(s.C("ulds", "uld_id", "uid", "code", "id")),
		FlightID:     r.Str(s.C("ulds", "flight_id", "flight")),
		UldType:      r.Str(s.C("ulds", "uld_type", "type")),
		TareKg:       r.Int(s.C("ulds", "tare_kg", "tare")),
		MaxGrossKg:   r.Int(s.C("ulds", "max_gross_kg", "max_gross", "max_gross_weight_kg")),
		MaxVolumeDm3: r.Int(s.C("ulds", "max_volume_dm3", "max_volume")),
		Position:     r.OptStr(s.C("ulds", "position", "pos")),
	}
}

func loadUlds(ctx context.Context, q querier, s *schemaInfo, flightID string) ([]uldRow, error) {
	tbl := s.FindT("ulds")
	if tbl == "" {
		return nil, nil
	}
	fidCol := s.C("ulds", "flight_id", "flight")
	orderCol := s.C("ulds", "id")
	if orderCol == "" {
		orderCol = s.C("ulds", "uld_id", "uid", "code", "id")
	}
	rows, err := queryMaps(ctx, q, "SELECT * FROM "+qi(tbl)+" WHERE "+qi(fidCol)+" = $1 ORDER BY "+qi(orderCol), flightID)
	if err != nil {
		return nil, err
	}
	out := make([]uldRow, 0, len(rows))
	for _, r := range rows {
		out = append(out, rowToUld(s, r))
	}
	return out, nil
}

func rowToItem(s *schemaInfo, r row) itemRow {
	return itemRow{
		ID:        r.Int(s.C("plan_items", "id")),
		AWB:       r.Str(s.C("plan_items", "awb", "airwaybill")),
		UldID:     r.Str(s.C("plan_items", "uld_id", "uld")),
		Position:  r.Str(s.C("plan_items", "position", "pos")),
		Pieces:    r.Int(s.C("plan_items", "pieces", "piece_count")),
		WeightKg:  r.Int(s.C("plan_items", "weight_kg", "weight")),
		VolumeDm3: r.Int(s.C("plan_items", "volume_dm3", "volume")),
	}
}

func loadFlightItems(ctx context.Context, q querier, s *schemaInfo, flightID string, ulds []uldRow, bookings map[string]bookingInfo) ([]itemRow, error) {
	tbl := s.FindT("plan_items")
	if tbl == "" {
		return nil, nil
	}
	fidCol := s.C("plan_items", "flight_id", "flight")
	var rows []row
	var err error
	if fidCol != "" {
		rows, err = queryMaps(ctx, q, "SELECT * FROM "+qi(tbl)+" WHERE "+qi(fidCol)+" = $1", flightID)
	} else {
		rows, err = queryMaps(ctx, q, "SELECT * FROM "+qi(tbl))
	}
	if err != nil {
		return nil, err
	}
	uldsSet := map[string]bool{}
	for _, u := range ulds {
		uldsSet[u.UldID] = true
	}
	out := make([]itemRow, 0, len(rows))
	for _, r := range rows {
		it := rowToItem(s, r)
		if fidCol != "" {
			out = append(out, it)
			continue
		}
		if uldsSet[it.UldID] || (bookings != nil && bookings[it.AWB].FlightID == flightID) {
			out = append(out, it)
		}
	}
	return out, nil
}

func loadUldItems(ctx context.Context, q querier, s *schemaInfo, uldID string) ([]itemRow, error) {
	tbl := s.FindT("plan_items")
	if tbl == "" {
		return nil, nil
	}
	uidCol := s.C("plan_items", "uld_id", "uld")
	rows, err := queryMaps(ctx, q, "SELECT * FROM "+qi(tbl)+" WHERE "+qi(uidCol)+" = $1", uldID)
	if err != nil {
		return nil, err
	}
	out := make([]itemRow, 0, len(rows))
	for _, r := range rows {
		out = append(out, rowToItem(s, r))
	}
	return out, nil
}

func loadOneUld(ctx context.Context, q querier, s *schemaInfo, uldID string) (*uldRow, error) {
	tbl := s.FindT("ulds")
	if tbl == "" {
		return nil, nil
	}
	uidCol := s.C("ulds", "uld_id", "uid", "code", "id")
	r, ok, err := oneRow(ctx, q, "SELECT * FROM "+qi(tbl)+" WHERE "+qi(uidCol)+" = $1 LIMIT 1", uldID)
	if err != nil || !ok {
		return nil, err
	}
	u := rowToUld(s, r)
	return &u, nil
}

// ---------- report / envelope ----------

func floorDiv(a, b int64) int64 {
	if b == 0 {
		return 0
	}
	q := a / b
	r := a % b
	if r != 0 && (r < 0) != (b < 0) {
		q--
	}
	return q
}

func envelopeAt(total int64, knots []envKnot) (int64, int64) {
	if len(knots) == 0 {
		return 0, 0
	}
	first := knots[0]
	if total <= first.WeightKg {
		return first.LoCm * 100, first.HiCm * 100
	}
	last := knots[len(knots)-1]
	if total >= last.WeightKg {
		return last.LoCm * 100, last.HiCm * 100
	}
	for i := 0; i+1 < len(knots); i++ {
		a, b := knots[i], knots[i+1]
		if total < a.WeightKg || total > b.WeightKg {
			continue
		}
		dw := b.WeightKg - a.WeightKg
		if dw <= 0 {
			continue
		}
		t := total - a.WeightKg
		lo := a.LoCm*100 + floorDiv((b.LoCm-a.LoCm)*100*t, dw)
		hi := a.HiCm*100 + floorDiv((b.HiCm-a.HiCm)*100*t, dw)
		return lo, hi
	}
	return first.LoCm * 100, first.HiCm * 100
}

func dgConflicts(a, b string) bool {
	if a == "NONE" || b == "NONE" || a == "" || b == "" {
		return false
	}
	switch a {
	case "RX":
		return b == "RX" || b == "CA" || b == "CO" || b == "ID"
	case "CA", "CO":
		return b == "RX" || b == "CA" || b == "CO"
	case "ID":
		return b == "RX" || b == "ID"
	}
	return false
}

func buildReport(ctx context.Context, q querier, s *schemaInfo, f *flightInfo, snap *snapshot) (*planReport, error) {
	ulds, err := loadUlds(ctx, q, s, f.FlightID)
	if err != nil {
		return nil, err
	}
	bookings, err := loadBookings(ctx, q, s)
	if err != nil {
		return nil, err
	}
	items, err := loadFlightItems(ctx, q, s, f.FlightID, ulds, bookings)
	if err != nil {
		return nil, err
	}
	positions, err := getPositions(ctx, q, s, f.AircraftType)
	if err != nil {
		return nil, err
	}
	neighbours, err := getNeighbours(ctx, q, s, f.AircraftType)
	if err != nil {
		return nil, err
	}
	uldMap := map[string]uldRow{}
	for _, u := range ulds {
		uldMap[u.UldID] = u
	}
	snapMap := map[string]snapshotLine{}
	if snap != nil {
		for _, l := range snap.Lines {
			snapMap[l.AWB] = l
		}
	}
	itemsByAWB := map[string][]itemRow{}
	itemsByUld := map[string][]itemRow{}
	for _, it := range items {
		itemsByAWB[it.AWB] = append(itemsByAWB[it.AWB], it)
		itemsByUld[it.UldID] = append(itemsByUld[it.UldID], it)
	}
	errs := map[string]bool{}

	for awb, line := range snapMap {
		its := itemsByAWB[awb]
		if len(its) == 0 {
			errs["PIECE_CONSERVATION"] = true
			continue
		}
		if len(its) > 1 {
			errs["DUPLICATE_ASSIGNMENT"] = true
		}
		var sp, sw, sv int64
		for _, it := range its {
			sp += it.Pieces
			sw += it.WeightKg
			sv += it.VolumeDm3
		}
		if sp != line.Pieces || sw != line.WeightKg || sv != line.VolumeDm3 {
			errs["PIECE_CONSERVATION"] = true
		}
	}
	for _, it := range items {
		if _, ok := snapMap[it.AWB]; !ok {
			errs["UNKNOWN_AWB"] = true
		}
		u, ok := uldMap[it.UldID]
		if !ok {
			errs["UNKNOWN_ULD"] = true
			continue
		}
		if u.Position == nil || *u.Position == "" || it.Position == "" {
			errs["MISSING_POSITION"] = true
		}
	}

	type uldAgg struct {
		itemsWeight int64
		volume      int64
		count       int64
	}
	aggs := map[string]uldAgg{}
	for _, u := range ulds {
		var a uldAgg
		for _, it := range itemsByUld[u.UldID] {
			a.itemsWeight += it.WeightKg
			a.volume += it.VolumeDm3
			a.count++
		}
		aggs[u.UldID] = a
		gross := u.TareKg + a.itemsWeight
		if u.Position == nil {
			gross = u.TareKg
		}
		if gross > u.MaxGrossKg {
			errs["ULD_OVERWEIGHT"] = true
		}
		if a.volume > u.MaxVolumeDm3 {
			errs["ULD_OVER_VOLUME"] = true
		}
		if u.Position != nil {
			if p, ok := positions[*u.Position]; ok {
				if gross > p.MaxWeightKg {
					errs["POSITION_OVERWEIGHT"] = true
				}
			} else {
				errs["UNKNOWN_POSITION"] = true
			}
		}
	}

	posCount := map[string]int{}
	for _, u := range ulds {
		if u.Position != nil {
			posCount[*u.Position]++
		}
	}
	for _, n := range posCount {
		if n > 1 {
			errs["POSITION_CONFLICT"] = true
			break
		}
	}

	for _, it := range items {
		u, ok := uldMap[it.UldID]
		if !ok || u.Position == nil {
			continue
		}
		p, ok := positions[*u.Position]
		if !ok {
			continue
		}
		b := bookings[it.AWB]
		if (b.TempClass == "CRT" || b.TempClass == "FRZ") && !p.Reefer {
			errs["TEMP_INCOMPATIBLE"] = true
		}
	}

	for _, its := range itemsByUld {
		for i := 0; i < len(its); i++ {
			for j := i + 1; j < len(its); j++ {
				if dgConflicts(bookings[its[i].AWB].DGClass, bookings[its[j].AWB].DGClass) {
					errs["DG_ISOLATION"] = true
				}
			}
		}
	}
	for i := 0; i < len(ulds); i++ {
		u1 := ulds[i]
		if u1.Position == nil {
			continue
		}
		for j := i + 1; j < len(ulds); j++ {
			u2 := ulds[j]
			if u2.Position == nil {
				continue
			}
			if !neighbours[*u1.Position][*u2.Position] {
				continue
			}
			for _, a := range itemsByUld[u1.UldID] {
				for _, b := range itemsByUld[u2.UldID] {
					if dgConflicts(bookings[a.AWB].DGClass, bookings[b.AWB].DGClass) {
						errs["DG_ISOLATION"] = true
					}
				}
			}
		}
	}

	var payload, moment int64
	for _, u := range ulds {
		if u.Position == nil {
			continue
		}
		a := aggs[u.UldID]
		gross := u.TareKg + a.itemsWeight
		payload += gross
		arm := int64(0)
		if p, ok := positions[*u.Position]; ok {
			arm = p.ArmCm
		}
		moment += gross * arm
	}
	moment += f.DowKg * f.DowArmCm
	total := f.DowKg + payload

	if total > f.MTOWKg {
		errs["MTOW_EXCEEDED"] = true
	}
	if payload > f.MaxPayloadKg {
		errs["PAYLOAD_EXCEEDED"] = true
	}
	lo, hi := envelopeAt(total, f.Envelope)
	cg := int64(0)
	if total != 0 {
		cg = floorDiv(moment*100, total)
	}
	if len(f.Envelope) == 0 {
		errs["CG_OUT_OF_ENVELOPE"] = true
	} else if moment*100 < lo*total || moment*100 > hi*total {
		errs["CG_OUT_OF_ENVELOPE"] = true
	}

	rulds := make([]reportUld, 0, len(ulds))
	for _, u := range ulds {
		a := aggs[u.UldID]
		gross := u.TareKg + a.itemsWeight
		if u.Position == nil {
			gross = u.TareKg
		}
		pos := u.Position
		if pos != nil {
			cp := *pos
			pos = &cp
		}
		rulds = append(rulds, reportUld{
			UldID: u.UldID, UldType: u.UldType, Position: pos, TareKg: u.TareKg,
			ItemsWeightKg: a.itemsWeight, GrossKg: gross, VolumeDm3: a.volume, AWBCount: a.count,
		})
	}
	out := &planReport{
		OK:             len(errs) == 0,
		Errors:         sortedStrings(errs),
		FlightID:       f.FlightID,
		SnapshotSHA256: "",
		TotalWeightKg:  total,
		PayloadKg:      payload,
		MomentKgCm:     moment,
		CG:             cg,
		LoCentiCm:      lo,
		HiCentiCm:      hi,
		Ulds:           rulds,
	}
	if snap != nil {
		out.SnapshotSHA256 = snap.SHA256
	}
	return out, nil
}

func itemViews(items []itemRow, bookings map[string]bookingInfo) []planItemView {
	out := make([]planItemView, 0, len(items))
	for _, it := range items {
		b := bookings[it.AWB]
		out = append(out, planItemView{
			ID: it.ID, AWB: it.AWB, UldID: it.UldID, Position: it.Position,
			Pieces: it.Pieces, WeightKg: it.WeightKg, VolumeDm3: it.VolumeDm3,
			DGClass: b.DGClass, TempClass: b.TempClass,
		})
	}
	return out
}

func payloadOverPlaced(ulds []uldRow, items []itemRow) int64 {
	sums := map[string]int64{}
	for _, it := range items {
		sums[it.UldID] += it.WeightKg
	}
	var payload int64
	for _, u := range ulds {
		if u.Position == nil {
			continue
		}
		payload += u.TareKg + sums[u.UldID]
	}
	return payload
}

func RegisterPlan(mux *http.ServeMux, db *sql.DB, _ *sql.DB) {
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]any{"ok": true, "service": "plannerd", "implemented": true})
	})
	mux.HandleFunc("POST /ulds", handleCreateUld(db))
	mux.HandleFunc("POST /load-plan/items", handleCreateItem(db))
	mux.HandleFunc("GET /flights/{flight_id}/plan", handleGetPlan(db))
	mux.HandleFunc("POST /flights/{flight_id}/validate", handleValidatePlan(db))
	mux.HandleFunc("POST /flights/{flight_id}/release", handleRelease(db))
	mux.HandleFunc("GET /flights/{flight_id}/release", handleGetRelease(db))
	mux.HandleFunc("PUT /admin/fault", handlePutFault(db))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeErr(w, newErr(404, "NOT_FOUND", "not found"))
	})
}
