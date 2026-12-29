package api

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgconn"
)

// ---------- HTTP helpers ----------

type apiError struct {
	Status  int
	Code    string
	Message string
	Details any
}

func (e *apiError) Error() string { return e.Message }

type errorBody struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Details any    `json:"details,omitempty"`
}

type errorEnvelope struct {
	Error errorBody `json:"error"`
}

func newErr(status int, code, message string) *apiError {
	return &apiError{Status: status, Code: code, Message: message}
}

func badBody() *apiError { return newErr(400, "BAD_BODY", "malformed JSON body") }

func writeJSON(w http.ResponseWriter, status int, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		http.Error(w, "encoding error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(b)
}

func writeRaw(w http.ResponseWriter, status int, body []byte) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

func writeErr(w http.ResponseWriter, e *apiError) {
	if e == nil {
		e = newErr(500, "INTERNAL", "internal error")
	}
	writeJSON(w, e.Status, errorEnvelope{Error: errorBody{Code: e.Code, Message: e.Message, Details: e.Details}})
}

func decodeJSONBody(r *http.Request, dst any) *apiError {
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(dst); err != nil {
		return badBody()
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return badBody()
	}
	return nil
}

func idemKeyFrom(r *http.Request) (string, *apiError) {
	k := r.Header.Get("Idempotency-Key")
	if k == "" {
		return "", newErr(400, "IDEMPOTENCY_KEY_REQUIRED", "Idempotency-Key header is required")
	}
	if utf8.RuneCountInString(k) > 128 {
		return "", newErr(400, "IDEMPOTENCY_KEY_INVALID", "Idempotency-Key is too long")
	}
	return k, nil
}

func fmtTS(t time.Time) string {
	return t.UTC().Format("2006-01-02T15:04:05Z")
}

func parseTS(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, false
	}
	layouts := []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02 15:04:05.999999999-07",
		"2006-01-02 15:04:05.999999999Z07:00",
		"2006-01-02 15:04:05.999999999",
		"2006-01-02 15:04:05",
	}
	for _, l := range layouts {
		if t, err := time.Parse(l, s); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

func sha256Hex(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

func qi(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

// ---------- schema introspection ----------

type colMeta struct {
	Name     string
	DataType string
}

type tableInfo struct {
	Name string
	Cols map[string]colMeta // lower-case column name -> meta
}

type schemaInfo struct {
	Tables map[string]tableInfo // lower-case table name -> info
}

var tableAliases = map[string][]string{
	"clock":               {"clock", "clocks"},
	"flights":             {"flights", "flight"},
	"bookings":            {"bookings", "booking"},
	"receipts":            {"receipts", "receipt"},
	"flight_snapshots":    {"flight_snapshots", "flight_snapshot", "flightsnapshots"},
	"uld_types":           {"uld_types", "uld_type"},
	"ulds":                {"ulds", "uld"},
	"aircraft_types":      {"aircraft_types", "aircraft_type", "aircraft", "aircrafts"},
	"positions":           {"positions", "aircraft_positions", "position_defs", "position_configs", "aircraft_position"},
	"position_neighbours": {"position_neighbours", "position_neighbors", "position_adjacency", "position_adjacencies", "neighbour_positions", "neighbor_positions", "neighbours", "neighbors"},
	"plan_items":          {"load_plan_items", "plan_items", "load_plan_item", "plan_item", "load_items", "items"},
	"releases":            {"releases", "release"},
	"release_lines":       {"release_lines", "release_line", "release_items"},
	"outbox":              {"outbox", "outbox_events", "outbox_messages", "outbox_event"},
	"idempotency":         {"idempotency", "idempotency_keys", "idempotency_records", "idempotency_record"},
	"fault_injection":     {"fault_injection", "faults", "fault_points", "fault_point"},
	"ledger_entries":      {"ledger_entries", "ledger_entry", "ledger"},
	"replay_snapshots":    {"replay_snapshots", "replay_snapshot", "snapshots", "replay"},
	"replay_events":       {"ledger_events", "ledger_event", "replay_events", "replay_event", "snapshot_events", "events"},
	"cutover_state":       {"cutover_state", "cutover"},
}

func loadSchema(ctx context.Context, q querier) (*schemaInfo, error) {
	const qry = `SELECT table_name, column_name, data_type FROM information_schema.columns WHERE table_schema = 'public'`
	rows, err := q.QueryContext(ctx, qry)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	s := &schemaInfo{Tables: map[string]tableInfo{}}
	for rows.Next() {
		var tn, cn, dt sql.NullString
		if err := rows.Scan(&tn, &cn, &dt); err != nil {
			return nil, err
		}
		if !tn.Valid || !cn.Valid {
			continue
		}
		key := strings.ToLower(tn.String)
		ti, ok := s.Tables[key]
		if !ok {
			ti = tableInfo{Name: tn.String, Cols: map[string]colMeta{}}
		}
		ti.Cols[strings.ToLower(cn.String)] = colMeta{Name: cn.String, DataType: dt.String}
		s.Tables[key] = ti
	}
	return s, rows.Err()
}

func (s *schemaInfo) FindT(alias string) string {
	for _, cand := range tableAliases[alias] {
		if ti, ok := s.Tables[strings.ToLower(cand)]; ok {
			return ti.Name
		}
	}
	return ""
}

func (s *schemaInfo) T(alias string) string {
	if t := s.FindT(alias); t != "" {
		return t
	}
	if cands := tableAliases[alias]; len(cands) > 0 {
		return cands[0]
	}
	return alias
}

func (s *schemaInfo) C(alias string, candidates ...string) string {
	ti, ok := s.Tables[strings.ToLower(s.T(alias))]
	if !ok {
		return ""
	}
	for _, c := range candidates {
		if cm, ok := ti.Cols[strings.ToLower(c)]; ok {
			return cm.Name
		}
	}
	return ""
}

// ---------- generic row scanning ----------

type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

type row map[string]any

func queryMaps(ctx context.Context, q querier, query string, args ...any) ([]row, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	var out []row
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, err
		}
		m := row{}
		for i, c := range cols {
			m[strings.ToLower(c)] = vals[i]
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func oneRow(ctx context.Context, q querier, query string, args ...any) (row, bool, error) {
	rs, err := queryMaps(ctx, q, query, args...)
	if err != nil {
		return nil, false, err
	}
	if len(rs) == 0 {
		return nil, false, nil
	}
	return rs[0], true, nil
}

func anyToString(v any) (string, bool) {
	switch x := v.(type) {
	case nil:
		return "", false
	case string:
		return x, true
	case []byte:
		return string(x), true
	case time.Time:
		return fmtTS(x), true
	case int64:
		return strconv.FormatInt(x, 10), true
	case int32:
		return strconv.FormatInt(int64(x), 10), true
	case int:
		return strconv.Itoa(x), true
	case int16:
		return strconv.FormatInt(int64(x), 10), true
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64), true
	case float32:
		return strconv.FormatFloat(float64(x), 'f', -1, 32), true
	case bool:
		return strconv.FormatBool(x), true
	case json.Number:
		return x.String(), true
	default:
		return fmt.Sprintf("%v", x), true
	}
}

func anyToInt(v any) (int64, bool) {
	switch x := v.(type) {
	case nil:
		return 0, false
	case int64:
		return x, true
	case int32:
		return int64(x), true
	case int:
		return int64(x), true
	case int16:
		return int64(x), true
	case float64:
		return int64(x), true
	case float32:
		return int64(x), true
	case bool:
		if x {
			return 1, true
		}
		return 0, true
	case json.Number:
		n, err := x.Int64()
		return n, err == nil
	case []byte:
		n, err := strconv.ParseInt(strings.TrimSpace(string(x)), 10, 64)
		return n, err == nil
	case string:
		n, err := strconv.ParseInt(strings.TrimSpace(x), 10, 64)
		return n, err == nil
	default:
		return 0, false
	}
}

func (r row) raw(col string) any {
	if col == "" {
		return nil
	}
	return r[strings.ToLower(col)]
}

func (r row) Str(col string) string {
	s, _ := anyToString(r.raw(col))
	return s
}

func (r row) OptStr(col string) *string {
	v := r.raw(col)
	if v == nil {
		return nil
	}
	s, ok := anyToString(v)
	if !ok {
		return nil
	}
	return &s
}

func (r row) Int(col string) int64 {
	n, _ := anyToInt(r.raw(col))
	return n
}

func (r row) Bool(col string) bool {
	v := r.raw(col)
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case int64:
		return x != 0
	case int32:
		return x != 0
	case string:
		b, _ := strconv.ParseBool(strings.ToLower(x))
		return b
	case []byte:
		b, _ := strconv.ParseBool(strings.ToLower(string(x)))
		return b
	default:
		return false
	}
}

func (r row) Time(col string) time.Time {
	if t, ok := r.raw(col).(time.Time); ok {
		return t
	}
	s := r.Str(col)
	if t, ok := parseTS(s); ok {
		return t
	}
	return time.Time{}
}

func (r row) OptTime(col string) *time.Time {
	v := r.raw(col)
	if v == nil {
		return nil
	}
	t := r.Time(col)
	if t.IsZero() {
		return nil
	}
	return &t
}

// insertRow builds an INSERT from logical column specs, skipping optional
// columns that do not exist in the actual schema. It returns the value of the
// first available returning column (e.g. id) when one is requested.
type insCol struct {
	Name     string
	Cands    []string
	Val      any
	Required bool
}

func insertRow(ctx context.Context, q querier, s *schemaInfo, alias string, cols []insCol, returning ...string) (int64, error) {
	var names []string
	var args []any
	for _, c := range cols {
		cands := append([]string{c.Name}, c.Cands...)
		actual := s.C(alias, cands...)
		if actual == "" {
			if c.Required {
				return 0, fmt.Errorf("required column %s.%s not found", alias, c.Name)
			}
			continue
		}
		names = append(names, actual)
		args = append(args, c.Val)
	}
	if len(names) == 0 {
		return 0, fmt.Errorf("no insertable columns for %s", alias)
	}
	ph := make([]string, len(names))
	for i := range names {
		ph[i] = "$" + strconv.Itoa(i+1)
	}
	qry := "INSERT INTO " + qi(s.T(alias)) + " ("
	for i, n := range names {
		if i > 0 {
			qry += ", "
		}
		qry += qi(n)
	}
	qry += ") VALUES (" + strings.Join(ph, ", ") + ")"
	retCol := s.C(alias, returning...)
	if retCol != "" {
		qry += " RETURNING " + qi(retCol)
		var id int64
		if err := q.QueryRowContext(ctx, qry, args...).Scan(&id); err != nil {
			return 0, err
		}
		return id, nil
	}
	if _, err := q.ExecContext(ctx, qry, args...); err != nil {
		return 0, err
	}
	return 0, nil
}

// json helper types
func jsonString(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// standard candidate lists used in several places
func colFlightID() []string { return []string{"flight_id", "flight"} }
func colULDID() []string    { return []string{"uld_id", "uld"} }
func colAWB() []string      { return []string{"awb", "airwaybill"} }
func colPosition() []string { return []string{"position", "pos"} }
func colPieces() []string   { return []string{"pieces", "piece_count"} }
func colWeight() []string   { return []string{"weight_kg", "weight"} }
func colVolume() []string   { return []string{"volume_dm3", "volume"} }

func sortedStrings(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func sortedInt64s(xs []int64) []int64 {
	sort.Slice(xs, func(i, j int) bool { return xs[i] < xs[j] })
	return xs
}
