// Package server handles the app's web requests.
package server

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"time"
)

// Store is what the web server needs from the database.
// Tests can pass a fake one so they don't need a real database.
type Store interface {
	// Ping reads a test message from the database.
	Ping(ctx context.Context) (string, error)
}

// Server answers web requests.
type Server struct {
	store Store
	log   *slog.Logger
	mux   *http.ServeMux
}

// New creates a Server with all its URLs set up.
func New(store Store, log *slog.Logger) *Server {
	s := &Server{store: store, log: log, mux: http.NewServeMux()}
	s.routes()
	return s
}

// routes connects each URL to the function that handles it.
func (s *Server) routes() {
	s.mux.HandleFunc("GET /healthz", s.handleHealthz)
	s.mux.HandleFunc("GET /ping", s.handlePing)
}

// ServeHTTP passes each request to the matching handler.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mux.ServeHTTP(w, r)
}

// handleHealthz reports that the app is running.
// It skips the database on purpose: restarting the app won't fix a database problem.
func (s *Server) handleHealthz(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// handlePing checks the app can read from the database.
func (s *Server) handlePing(w http.ResponseWriter, r *http.Request) {
	// Don't wait more than 2 seconds for the database.
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()

	msg, err := s.store.Ping(ctx)
	if err != nil {
		// Log the real error, but don't show database details to the caller.
		s.log.ErrorContext(ctx, "ping failed", "err", err)
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "database unavailable"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"message": msg})
}

// writeJSON sends v back to the caller as JSON with the given status code.
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v) // too late to report an error once sending has started
}
