package api

import (
	"database/sql"
	"net/http"
	"sort"
	"strings"
)

func handleCreateUld(db *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			UldID    string "json:\"uld_id\""
			FlightID string "json:\"flight_id\""
			UldType  string "json:\"uld_type\""
		}
		if e := decodeJSONBody(r, &req); e != nil {
			writeErr(w, e)
			return
		}
		req.UldID = strings.TrimSpace(req.UldID)
		if req.UldID == "" {
			writeErr(w, newErr(422, "VALIDATION", "uld_id is required"))
			return
		}
		ctx := r.Context()
		s, err := loadSchema(ctx, db)
		if err != nil {
			writeInternal(w, err)
			return
		}
		f, err := getFlight(ctx, db, s, req.FlightID, false)
		if err != nil {
			writeInternal(w, err)
			return
		}
		if f == nil {
			writeErr(w, newErr(404, "FLIGHT_NOT_FOUND", "flight not found"))
			return
		}
		ut, ok, err := getUldType(ctx, db, s, req.UldType)
		if err != nil {
			writeInternal(w, err)
			return
		}
		if !ok {
			writeErr(w, newErr(422, "UNKNOWN_ULD_TYPE", "unknown ULD type"))
			return
		}
		now, err := getClock(ctx, db, s)
		if err != nil {
			writeInternal(w, err)
			return
		}
		if _, err := insertRow(ctx, db, s, "ulds", []insCol{
			{Name: "uld_id", Cands: []string{"uid", "code"}, Val: req.UldID, Required: true},
			{Name: "flight_id", Cands: colFlightID(), Val: req.FlightID, Required: true},
			{Name: "uld_type", Cands: []string{"type"}, Val: req.UldType, Required: true},
			{Name: "tare_kg", Cands: []string{"tare"}, Val: ut.TareKg, Required: true},
			{Name: "max_gross_kg", Cands: []string{"max_gross", "max_gross_weight_kg"}, Val: ut.MaxGrossKg, Required: true},
			{Name: "max_volume_dm3", Cands: []string{"max_volume"}, Val: ut.MaxVolumeDm3, Required: true},
			{Name: "created_at", Cands: []string{"created"}, Val: now, Required: false},
		}); err != nil {
			if isUniqueViolation(err) {
				writeErr(w, newErr(409, "ULD_EXISTS", "ULD already exists"))
				return
			}
			writeInternal(w, err)
			return
		}
		writeJSON(w, 201, struct {
			UldID        string  "json:\"uld_id\""
			FlightID     string  "json:\"flight_id\""
			UldType      string  "json:\"uld_type\""
			TareKg       int64   "json:\"tare_kg\""
			MaxGrossKg   int64   "json:\"max_gross_kg\""
			MaxVolumeDm3 int64   "json:\"max_volume_dm3\""
			Position     *string "json:\"position\""
		}{req.UldID, req.FlightID, req.UldType, ut.TareKg, ut.MaxGrossKg, ut.MaxVolumeDm3, nil})
	}
}

func handleCreateItem(db *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			AWB      string "json:\"awb\""
			UldID    string "json:\"uld_id\""
			Position string "json:\"position\""
		}
		if e := decodeJSONBody(r, &req); e != nil {
			writeErr(w, e)
			return
		}
		awb := strings.TrimSpace(req.AWB)
		if awb == "" || req.UldID == "" || req.Position == "" {
			writeErr(w, newErr(422, "VALIDATION", "awb, uld_id and position are required"))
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
		u, err := loadOneUld(ctx, tx, s, req.UldID)
		if err != nil {
			writeInternal(w, err)
			return
		}
		if u == nil {
			writeErr(w, newErr(404, "ULD_NOT_FOUND", "ULD not found"))
			return
		}
		f, err := getFlight(ctx, tx, s, u.FlightID, true)
		if err != nil {
			writeInternal(w, err)
			return
		}
		if f == nil {
			writeErr(w, newErr(404, "FLIGHT_NOT_FOUND", "flight not found"))
			return
		}
		released, err := releaseExists(ctx, tx, s, f.FlightID)
		if err != nil {
			writeInternal(w, err)
			return
		}
		if released {
			writeErr(w, newErr(409, "RELEASE_SEALED", "flight is already sealed"))
			return
		}
		snap, err := getSnapshot(ctx, tx, s, f.FlightID)
		if err != nil {
			writeInternal(w, err)
			return
		}
		if snap == nil {
			writeErr(w, newErr(409, "NOT_FROZEN", "flight has no snapshot"))
			return
		}
		var line *snapshotLine
		for i := range snap.Lines {
			if snap.Lines[i].AWB == awb {
				cp := snap.Lines[i]
				line = &cp
				break
			}
		}
		if line == nil {
			writeErr(w, newErr(422, "AWB_NOT_IN_SNAPSHOT", "AWB is not in the frozen snapshot"))
			return
		}
		pTbl := s.FindT("plan_items")
		awbCol := s.C("plan_items", "awb", "airwaybill")
		if pTbl != "" {
			_, ok, err := oneRow(ctx, tx, "SELECT * FROM "+qi(pTbl)+" WHERE "+qi(awbCol)+" = $1 LIMIT 1", awb)
			if err != nil {
				writeInternal(w, err)
				return
			}
			if ok {
				writeErr(w, newErr(409, "ALREADY_ASSIGNED", "AWB is already assigned on a plan"))
				return
			}
		}
		positions, err := getPositions(ctx, tx, s, f.AircraftType)
		if err != nil {
			writeInternal(w, err)
			return
		}
		pinfo, ok := positions[req.Position]
		if !ok {
			writeErr(w, newErr(422, "UNKNOWN_POSITION", "position is not configured for this aircraft type"))
			return
		}
		bookings, err := loadBookings(ctx, tx, s)
		if err != nil {
			writeInternal(w, err)
			return
		}
		b := bookings[awb]
		if (b.TempClass == "CRT" || b.TempClass == "FRZ") && !pinfo.Reefer {
			writeErr(w, newErr(422, "TEMP_INCOMPATIBLE", "cargo requires a reefer position"))
			return
		}
		if u.Position != nil && *u.Position != req.Position {
			writeErr(w, newErr(409, "ULD_POSITION_CONFLICT", "ULD is already bound to a different position"))
			return
		}
		uTbl := s.T("ulds")
		uidCol := s.C("ulds", "uld_id", "uid", "code", "id")
		fidCol := s.C("ulds", "flight_id", "flight")
		posCol := s.C("ulds", "position", "pos")
		_, ok, err = oneRow(ctx, tx, "SELECT * FROM "+qi(uTbl)+" WHERE "+qi(fidCol)+" = $1 AND "+qi(posCol)+" = $2 AND "+qi(uidCol)+" <> $3 LIMIT 1", f.FlightID, req.Position, u.UldID)
		if err != nil {
			writeInternal(w, err)
			return
		}
		if ok {
			writeErr(w, newErr(409, "POSITION_OCCUPIED", "another ULD already holds the position"))
			return
		}
		existing, err := loadUldItems(ctx, tx, s, u.UldID)
		if err != nil {
			writeInternal(w, err)
			return
		}
		for _, it := range existing {
			if dgConflicts(bookings[it.AWB].DGClass, b.DGClass) {
				writeErr(w, newErr(422, "DG_ISOLATION", "dangerous goods conflict inside the ULD"))
				return
			}
		}
		neighbours, err := getNeighbours(ctx, tx, s, f.AircraftType)
		if err != nil {
			writeInternal(w, err)
			return
		}
		flightUlds, err := loadUlds(ctx, tx, s, f.FlightID)
		if err != nil {
			writeInternal(w, err)
			return
		}
		for _, other := range flightUlds {
			if other.UldID == u.UldID || other.Position == nil {
				continue
			}
			if !neighbours[req.Position][*other.Position] {
				continue
			}
			otherItems, err := loadUldItems(ctx, tx, s, other.UldID)
			if err != nil {
				writeInternal(w, err)
				return
			}
			for _, it := range otherItems {
				if dgConflicts(bookings[it.AWB].DGClass, b.DGClass) {
					writeErr(w, newErr(422, "DG_ISOLATION", "dangerous goods conflict with an adjacent position"))
					return
				}
			}
		}
		var sumW, sumV int64
		for _, it := range existing {
			sumW += it.WeightKg
			sumV += it.VolumeDm3
		}
		totalW := u.TareKg + sumW + line.WeightKg
		if totalW > u.MaxGrossKg {
			writeErr(w, newErr(422, "ULD_OVERWEIGHT", "ULD maximum gross weight would be exceeded"))
			return
		}
		if sumV+line.VolumeDm3 > u.MaxVolumeDm3 {
			writeErr(w, newErr(422, "ULD_OVER_VOLUME", "ULD maximum volume would be exceeded"))
			return
		}
		if totalW > pinfo.MaxWeightKg {
			writeErr(w, newErr(422, "POSITION_OVERWEIGHT", "position maximum weight would be exceeded"))
			return
		}
		flightItems, err := loadFlightItems(ctx, tx, s, f.FlightID, flightUlds, bookings)
		if err != nil {
			writeInternal(w, err)
			return
		}
		payloadAfter := payloadOverPlaced(flightUlds, flightItems)
		if u.Position == nil {
			payloadAfter += u.TareKg + sumW + line.WeightKg
		} else {
			payloadAfter += line.WeightKg
		}
		if f.DowKg+payloadAfter > f.MTOWKg {
			writeErr(w, newErr(422, "MTOW_EXCEEDED", "aircraft MTOW would be exceeded"))
			return
		}
		if payloadAfter > f.MaxPayloadKg {
			writeErr(w, newErr(422, "PAYLOAD_EXCEEDED", "aircraft maximum payload would be exceeded"))
			return
		}
		now, err := getClock(ctx, tx, s)
		if err != nil {
			writeInternal(w, err)
			return
		}
		id, err := insertRow(ctx, tx, s, "plan_items", []insCol{
			{Name: "awb", Cands: []string{"airwaybill"}, Val: awb, Required: true},
			{Name: "uld_id", Cands: []string{"uld"}, Val: req.UldID, Required: true},
			{Name: "position", Cands: []string{"pos"}, Val: req.Position, Required: true},
			{Name: "pieces", Cands: []string{"piece_count"}, Val: line.Pieces, Required: true},
			{Name: "weight_kg", Cands: []string{"weight"}, Val: line.WeightKg, Required: true},
			{Name: "volume_dm3", Cands: []string{"volume"}, Val: line.VolumeDm3, Required: true},
			{Name: "flight_id", Cands: []string{"flight"}, Val: f.FlightID, Required: false},
			{Name: "dg_class", Cands: []string{"dangerous_goods_class"}, Val: b.DGClass, Required: false},
			{Name: "temp_class", Val: b.TempClass, Required: false},
			{Name: "created_at", Cands: []string{"created"}, Val: now, Required: false},
		}, "id")
		if err != nil {
			if isUniqueViolation(err) {
				writeErr(w, newErr(409, "ALREADY_ASSIGNED", "AWB is already assigned on a plan"))
				return
			}
			writeInternal(w, err)
			return
		}
		if u.Position == nil {
			if _, err := tx.ExecContext(ctx, "UPDATE "+qi(uTbl)+" SET "+qi(posCol)+" = $1 WHERE "+qi(uidCol)+" = $2", req.Position, u.UldID); err != nil {
				writeInternal(w, err)
				return
			}
		}
		if err := tx.Commit(); err != nil {
			writeInternal(w, err)
			return
		}
		writeJSON(w, 201, planItemView{
			ID: id, AWB: awb, UldID: req.UldID, Position: req.Position,
			Pieces: line.Pieces, WeightKg: line.WeightKg, VolumeDm3: line.VolumeDm3,
			DGClass: b.DGClass, TempClass: b.TempClass,
		})
	}
}

func handleGetPlan(db *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		flightID := r.PathValue("flight_id")
		s, err := loadSchema(ctx, db)
		if err != nil {
			writeInternal(w, err)
			return
		}
		f, err := getFlight(ctx, db, s, flightID, false)
		if err != nil {
			writeInternal(w, err)
			return
		}
		if f == nil {
			writeErr(w, newErr(404, "FLIGHT_NOT_FOUND", "flight not found"))
			return
		}
		snap, err := getSnapshot(ctx, db, s, flightID)
		if err != nil {
			writeInternal(w, err)
			return
		}
		if snap == nil {
			writeErr(w, newErr(409, "NOT_FROZEN", "flight has no snapshot"))
			return
		}
		ulds, err := loadUlds(ctx, db, s, flightID)
		if err != nil {
			writeInternal(w, err)
			return
		}
		bookings, err := loadBookings(ctx, db, s)
		if err != nil {
			writeInternal(w, err)
			return
		}
		items, err := loadFlightItems(ctx, db, s, flightID, ulds, bookings)
		if err != nil {
			writeInternal(w, err)
			return
		}
		sort.Slice(items, func(i, j int) bool {
			if items[i].AWB != items[j].AWB {
				return items[i].AWB < items[j].AWB
			}
			return items[i].UldID < items[j].UldID
		})
		report, err := buildReport(ctx, db, s, f, snap)
		if err != nil {
			writeInternal(w, err)
			return
		}
		writeJSON(w, 200, struct {
			FlightID string         "json:\"flight_id\""
			Items    []planItemView "json:\"items\""
			Report   *planReport    "json:\"report\""
		}{flightID, itemViews(items, bookings), report})
	}
}

func handleValidatePlan(db *sql.DB) http.HandlerFunc {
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
			writeErr(w, newErr(409, "NOT_FROZEN", "flight has no snapshot"))
			return
		}
		f, err := getFlight(ctx, db, s, flightID, false)
		if err != nil {
			writeInternal(w, err)
			return
		}
		if f == nil {
			writeErr(w, newErr(409, "NOT_FROZEN", "flight has no snapshot"))
			return
		}
		report, err := buildReport(ctx, db, s, f, snap)
		if err != nil {
			writeInternal(w, err)
			return
		}
		status := 200
		if !report.OK {
			status = 422
		}
		writeJSON(w, status, report)
	}
}
