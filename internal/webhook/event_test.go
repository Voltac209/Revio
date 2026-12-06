package webhook

import (
	"errors"
	"testing"
	"time"
)

// prBody is a trimmed-down GitHub pull_request webhook body.
func prBody(action string) string {
	return `{
		"action": "` + action + `",
		"installation": {"id": 42},
		"repository": {"id": 7, "full_name": "octo/hello"},
		"pull_request": {"number": 3, "head": {"sha": "abc123"}}
	}`
}

func TestParseReviewableActions(t *testing.T) {
	for _, action := range []string{"opened", "reopened", "synchronize"} {
		t.Run(action, func(t *testing.T) {
			p, err := Parse("pull_request", []byte(prBody(action)))
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}
			want := ReviewRequest{InstallationID: 42, RepoID: 7, RepoFullName: "octo/hello", PRNumber: 3, HeadSHA: "abc123"}
			if p.Review == nil || *p.Review != want {
				t.Fatalf("Review = %+v, want %+v", p.Review, want)
			}
			if p.Action != action {
				t.Errorf("Action = %q, want %q", p.Action, action)
			}
		})
	}
}

func TestParseNoReviewNeeded(t *testing.T) {
	tests := []struct {
		name, eventType, body, wantAction string
	}{
		{"closed PR", "pull_request", prBody("closed"), "closed"},
		{"edited PR", "pull_request", prBody("edited"), "edited"},
		{"issue event", "issues", `{"action":"opened"}`, "opened"},
		{"ping without action", "ping", `{"zen":"Keep it simple."}`, ""},
		{"closed PR with missing fields is fine", "pull_request", `{"action":"closed"}`, "closed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, err := Parse(tt.eventType, []byte(tt.body))
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}
			if p.Review != nil {
				t.Errorf("Review = %+v, want nil", p.Review)
			}
			if p.Action != tt.wantAction {
				t.Errorf("Action = %q, want %q", p.Action, tt.wantAction)
			}
		})
	}
}

func TestParseErrors(t *testing.T) {
	tests := []struct {
		name, eventType, body string
	}{
		{"not JSON", "pull_request", `not json`},
		{"empty body", "ping", ``},
		{"opened PR without installation", "pull_request", `{"action":"opened","repository":{"id":7,"full_name":"o/r"},"pull_request":{"number":3,"head":{"sha":"a"}}}`},
		{"opened PR without repository", "pull_request", `{"action":"opened","installation":{"id":1},"pull_request":{"number":3,"head":{"sha":"a"}}}`},
		{"opened PR without head sha", "pull_request", `{"action":"opened","installation":{"id":1},"repository":{"id":7,"full_name":"o/r"},"pull_request":{"number":3}}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Parse(tt.eventType, []byte(tt.body))
			if !errors.Is(err, ErrInvalidPayload) {
				t.Fatalf("want ErrInvalidPayload, got %v", err)
			}
		})
	}
}

func TestParseReadsUpdatedAt(t *testing.T) {
	body := `{"action":"synchronize","installation":{"id":1},"repository":{"id":2,"full_name":"o/r"},
		"pull_request":{"number":3,"updated_at":"2026-12-06T10:00:00Z","head":{"sha":"abc"}}}`
	p, err := Parse("pull_request", []byte(body))
	if err != nil || p.Review == nil {
		t.Fatalf("Parse = %+v, %v", p, err)
	}
	if want := "2026-12-06T10:00:00Z"; p.Review.UpdatedAt.UTC().Format(time.RFC3339) != want {
		t.Errorf("UpdatedAt = %s, want %s", p.Review.UpdatedAt, want)
	}
}
