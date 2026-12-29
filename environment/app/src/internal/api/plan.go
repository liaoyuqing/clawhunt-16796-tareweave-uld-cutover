package api

import (
	"database/sql"
	"net/http"
)

// RegisterPlan wires the plannerd HTTP routes. This starter build exposes only
// a health probe and rejects every workflow route with 501 Not Implemented.
// Implement the full contract described in instruction.md.
func RegisterPlan(mux *http.ServeMux, _ *sql.DB, _ *sql.DB) {
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(200)
		_, _ = w.Write([]byte("{\"ok\":true,\"service\":\"plannerd\",\"implemented\":false}"))
	})
	mux.HandleFunc("/", planNotImplemented)
}

func planNotImplemented(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(501)
	_, _ = w.Write([]byte("{\"error\":{\"code\":\"NOT_IMPLEMENTED\",\"message\":\"plannerd workflow is not implemented\"}}"))
}
