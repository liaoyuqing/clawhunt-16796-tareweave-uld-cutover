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
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

type apiError struct {
	Status  int
	Code    string
	Message string
	Details map[string]any
}

func (e *apiError) Error() string { return e.Code + ": " + e.Message }

func newErr(status int, code string, details map[string]any, format string, args ...any) *apiError {
	return &apiError{Status: status, Code: code, Message: fmt.Sprintf(format, args...), Details: details}
}

type queryer interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	body, err := json.Marshal(v)
	if err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(500)
		_, _ = w.Write([]byte("{\"error\":{\"code\":\"ENCODE_FAILED\",\"message\":\"response encoding failed\"}}"))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

func writeRawJSON(w http.ResponseWriter, status int, body []byte) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

func writeErr(w http.ResponseWriter, err error) {
	var ae *apiError
	if errors.As(err, &ae) {
		inner := map[string]any{"code": ae.Code, "message": ae.Message}
		if ae.Details != nil {
			inner["details"] = ae.Details
		}
		writeJSON(w, ae.Status, map[string]any{"error": inner})
		return
	}
	log.Printf("internal error: %v", err)
	writeJSON(w, 500, map[string]any{"error": map[string]any{"code": "INTERNAL", "message": "internal error"}})
}

func decodeJSON(r *http.Request, v any) error {
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		return newErr(400, "BAD_BODY", nil, "cannot read request body")
	}
	if len(strings.TrimSpace(string(body))) == 0 {
		return newErr(400, "BAD_BODY", nil, "empty request body")
	}
	dec := json.NewDecoder(strings.NewReader(string(body)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return newErr(400, "BAD_BODY", nil, "invalid json body: %v", err)
	}
	if dec.More() {
		return newErr(400, "BAD_BODY", nil, "trailing data after json body")
	}
	return nil
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func readClock(ctx context.Context, q queryer) (time.Time, error) {
	var t time.Time
	if err := q.QueryRowContext(ctx, "SELECT now_ts FROM clock WHERE id = 1").Scan(&t); err != nil {
		return time.Time{}, err
	}
	return t.UTC(), nil
}

func idemGet(ctx context.Context, q queryer, scope, key string) (int, []byte, bool, error) {
	var status int
	var body []byte
	err := q.QueryRowContext(ctx, "SELECT status, body::text FROM idempotency WHERE scope = $1 AND idem_key = $2", scope, key).Scan(&status, &body)
	if err == sql.ErrNoRows {
		return 0, nil, false, nil
	}
	if err != nil {
		return 0, nil, false, err
	}
	return status, body, true, nil
}

func idemPut(ctx context.Context, q queryer, scope, key string, status int, body []byte, now time.Time) error {
	_, err := q.ExecContext(ctx, "INSERT INTO idempotency(scope, idem_key, status, body, created_at) VALUES ($1, $2, $3, $4::jsonb, $5)", scope, key, status, string(body), now)
	return err
}

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.Code == "23505"
	}
	return false
}

func requireIdemKey(r *http.Request) (string, error) {
	key := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	if key == "" {
		return "", newErr(400, "IDEMPOTENCY_KEY_REQUIRED", nil, "Idempotency-Key header is required")
	}
	if len(key) > 128 {
		return "", newErr(400, "IDEMPOTENCY_KEY_INVALID", nil, "Idempotency-Key is too long")
	}
	return key, nil
}
