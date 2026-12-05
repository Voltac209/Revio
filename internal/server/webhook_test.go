package server

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Voltac209/Revio/internal/store"
)

const openedPR = `{
	"action": "opened",
	"installation": {"id": 42},
	"repository": {"id": 7, "full_name": "octo/hello"},
	"pull_request": {"number": 3, "head": {"sha": "abc123"}}
}`

// signBody makes the signature header GitHub would send.
func signBody(secret, body string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(body))
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

// webhookRequest builds a correctly signed webhook request.
func webhookRequest(event, delivery, body string) *http.Request {
	req := httptest.NewRequest("POST", "/webhooks/github", strings.NewReader(body))
	req.Header.Set("X-GitHub-Event", event)
	req.Header.Set("X-GitHub-Delivery", delivery)
	req.Header.Set("X-Hub-Signature-256", signBody(testSecret, body))
	return req
}

// send runs a request through the server and decodes the JSON reply.
func send(t *testing.T, st *fakeStore, req *http.Request) (int, map[string]any) {
	t.Helper()
	rec := httptest.NewRecorder()
	newTestServer(st).ServeHTTP(rec, req)
	var body map[string]any
	if err := json.NewDecoder(rec.Body).Decode(&body); err != nil {
		t.Fatalf("decode reply (status %d): %v", rec.Code, err)
	}
	return rec.Code, body
}

func TestWebhookNewPullRequest(t *testing.T) {
	st := &fakeStore{}
	code, body := send(t, st, webhookRequest("pull_request", "d-1", openedPR))

	if code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202 (body %v)", code, body)
	}
	if body["review_requested"] != true {
		t.Errorf("review_requested = %v, want true", body["review_requested"])
	}
	wantEvent := store.Event{DeliveryID: "d-1", Type: "pull_request", Action: "opened", Payload: []byte(openedPR)}
	if st.gotEvent.DeliveryID != wantEvent.DeliveryID || st.gotEvent.Type != wantEvent.Type ||
		st.gotEvent.Action != wantEvent.Action || !bytes.Equal(st.gotEvent.Payload, wantEvent.Payload) {
		t.Errorf("saved event = %+v, want %+v", st.gotEvent, wantEvent)
	}
	wantJob := store.NewJob{InstallationID: 42, RepoID: 7, RepoFullName: "octo/hello", PRNumber: 3, HeadSHA: "abc123"}
	if st.gotJob == nil || *st.gotJob != wantJob {
		t.Errorf("saved job = %+v, want %+v", st.gotJob, wantJob)
	}
}

func TestWebhookEventWithoutReview(t *testing.T) {
	st := &fakeStore{}
	code, body := send(t, st, webhookRequest("issues", "d-2", `{"action":"opened"}`))

	if code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202", code)
	}
	if body["review_requested"] != false {
		t.Errorf("review_requested = %v, want false", body["review_requested"])
	}
	if st.saveCalls != 1 || st.gotJob != nil {
		t.Errorf("saveCalls = %d, job = %+v; want 1 call, no job", st.saveCalls, st.gotJob)
	}
}

func TestWebhookDuplicate(t *testing.T) {
	st := &fakeStore{duplicate: true}
	code, body := send(t, st, webhookRequest("pull_request", "d-1", openedPR))

	if code != http.StatusOK || body["status"] != "duplicate" {
		t.Fatalf("got %d %v, want 200 duplicate", code, body)
	}
}

func TestWebhookRejected(t *testing.T) {
	tests := []struct {
		name       string
		req        func() *http.Request
		store      *fakeStore
		wantStatus int
	}{
		{
			name: "missing signature",
			req: func() *http.Request {
				r := webhookRequest("pull_request", "d-1", openedPR)
				r.Header.Del("X-Hub-Signature-256")
				return r
			},
			wantStatus: http.StatusUnauthorized,
		},
		{
			name: "signed with wrong secret",
			req: func() *http.Request {
				r := webhookRequest("pull_request", "d-1", openedPR)
				r.Header.Set("X-Hub-Signature-256", signBody("wrong", openedPR))
				return r
			},
			wantStatus: http.StatusUnauthorized,
		},
		{
			name: "missing delivery header",
			req: func() *http.Request {
				r := webhookRequest("pull_request", "d-1", openedPR)
				r.Header.Del("X-GitHub-Delivery")
				return r
			},
			wantStatus: http.StatusBadRequest,
		},
		{
			name: "missing event header",
			req: func() *http.Request {
				r := webhookRequest("pull_request", "d-1", openedPR)
				r.Header.Del("X-GitHub-Event")
				return r
			},
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "signed but not JSON",
			req:        func() *http.Request { return webhookRequest("pull_request", "d-1", "not json") },
			wantStatus: http.StatusBadRequest,
		},
		{
			name: "body too large",
			req: func() *http.Request {
				return webhookRequest("pull_request", "d-1", strings.Repeat("x", maxWebhookBody+1))
			},
			wantStatus: http.StatusRequestEntityTooLarge,
		},
		{
			name:       "database error",
			req:        func() *http.Request { return webhookRequest("pull_request", "d-1", openedPR) },
			store:      &fakeStore{saveErr: errors.New("connection refused")},
			wantStatus: http.StatusInternalServerError,
		},
		{
			name: "GET not allowed",
			req: func() *http.Request {
				return httptest.NewRequest("GET", "/webhooks/github", nil)
			},
			wantStatus: http.StatusMethodNotAllowed,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			st := tt.store
			if st == nil {
				st = &fakeStore{}
			}
			rec := httptest.NewRecorder()
			newTestServer(st).ServeHTTP(rec, tt.req())

			if rec.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d (body %q)", rec.Code, tt.wantStatus, rec.Body.String())
			}
			// Nothing should be saved unless the request got as far as the database.
			if tt.store == nil && st.saveCalls != 0 {
				t.Errorf("SaveEvent called %d times, want 0", st.saveCalls)
			}
			if strings.Contains(rec.Body.String(), "connection refused") {
				t.Errorf("reply leaks the database error: %q", rec.Body.String())
			}
		})
	}
}
