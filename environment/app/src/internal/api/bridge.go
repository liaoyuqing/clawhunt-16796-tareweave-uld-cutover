package api

import (
	"database/sql"
	"net/http"
)

// RegisterBridge wires the bridged HTTP routes. This starter build exposes only
// a health probe and rejects every workflow route with 501 Not Implemented.
// Implement the full contract described in instruction.md.
func RegisterBridge(mux *http.ServeMux, _ *sql.DB, _ *sql.DB) {
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(200)
		_, _ = w.Write([]byte("{\"ok\":true,\"service\":\"bridged\",\"implemented\":false}"))
	})
	mux.HandleFunc("/", bridgeNotImplemented)
}

func bridgeNotImplemented(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(501)
	_, _ = w.Write([]byte("{\"error\":{\"code\":\"NOT_IMPLEMENTED\",\"message\":\"bridged workflow is not implemented\"}}"))
}
