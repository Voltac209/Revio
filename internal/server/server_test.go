package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Voltac209/Revio/internal/store"
)

// fakeStore pretends to be the database and returns whatever we tell it to.
// It also records the last event saved, so tests can check it.
type fakeStore struct {
	msg string
	err error

	duplicate bool        // SaveEvent reports the delivery as already seen
	saveErr   error       // SaveEvent fails with this error
	gotEvent  store.Event // last event passed to SaveEvent
	gotJob    *store.NewJob
	saveCalls int
}

func (f *fakeStore) Ping(ctx context.Context) (string, error) { return f.msg, f.err }

func (f *fakeStore) SaveEvent(ctx context.Context, e store.Event, job *store.NewJob) (bool, error) {
	f.saveCalls++
	f.gotEvent, f.gotJob = e, job
	if f.saveErr != nil {
		return false, f.saveErr
	}
	return !f.duplicate, nil
}

const testSecret = "test-secret"

// newTestServer makes a Server that throws its logs away.
func newTestServer(st Store) *Server {
	return New(st, testSecret, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

// TestRoutes sends requests to each URL and checks the answers.
func TestRoutes(t *testing.T) {
	tests := []struct {
		name       string
		store      Store
		method     string
		path       string
		wantStatus int
		wantBody   map[string]string // nil = don't check
	}{
		{
			name: "healthz ok", store: &fakeStore{},
			method: "GET", path: "/healthz",
			wantStatus: 200, wantBody: map[string]string{"status": "ok"},
		},
		{
			name: "healthz ignores database errors", store: &fakeStore{err: errors.New("db down")},
			method: "GET", path: "/healthz",
			wantStatus: 200,
		},
		{
			name: "ping returns message", store: &fakeStore{msg: "pong"},
			method: "GET", path: "/ping",
			wantStatus: 200, wantBody: map[string]string{"message": "pong"},
		},
		{
			name: "ping hides database error", store: &fakeStore{err: errors.New("password=secret refused")},
			method: "GET", path: "/ping",
			wantStatus: 503, wantBody: map[string]string{"error": "database unavailable"},
		},
		{
			name: "wrong method", store: &fakeStore{},
			method: "POST", path: "/healthz",
			wantStatus: 405,
		},
		{
			name: "unknown path", store: &fakeStore{},
			method: "GET", path: "/nope",
			wantStatus: 404,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(tt.method, tt.path, nil)

			newTestServer(tt.store).ServeHTTP(rec, req)

			if rec.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d (body %q)", rec.Code, tt.wantStatus, rec.Body.String())
			}
			if tt.wantBody == nil {
				return
			}
			if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
				t.Errorf("Content-Type = %q, want application/json", ct)
			}
			var got map[string]string
			if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
				t.Fatalf("decode body: %v", err)
			}
			for k, want := range tt.wantBody {
				if got[k] != want {
					t.Errorf("body[%q] = %q, want %q", k, got[k], want)
				}
			}
			if len(got) != len(tt.wantBody) {
				t.Errorf("body = %v, want exactly %v", got, tt.wantBody)
			}
		})
	}
}

// Fails to build if Server stops working as a web request handler.
var _ http.Handler = (*Server)(nil)
