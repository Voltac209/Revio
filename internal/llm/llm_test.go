package llm

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// newTestClient points a client at a fake provider and records waits instead of sleeping.
func newTestClient(t *testing.T, h http.HandlerFunc) (*Client, *[]time.Duration) {
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	var waits []time.Duration
	c := &Client{BaseURL: srv.URL + "/v1/", APIKey: "key", Model: "m"}
	c.sleep = func(_ context.Context, d time.Duration) error { waits = append(waits, d); return nil }
	return c, &waits
}

func TestChatSendsRequestAndReadsToolCalls(t *testing.T) {
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" || r.Header.Get("Authorization") != "Bearer key" {
			t.Errorf("path %s, auth %q", r.URL.Path, r.Header.Get("Authorization"))
		}
		body, _ := io.ReadAll(r.Body)
		var req map[string]any
		json.Unmarshal(body, &req)
		tool := req["tools"].([]any)[0].(map[string]any)
		if req["model"] != "m" || tool["type"] != "function" || tool["function"].(map[string]any)["name"] != "read_file" {
			t.Errorf("request = %s", body)
		}
		w.Write([]byte(`{"choices":[{"finish_reason":"tool_calls","message":{"role":"assistant","content":"",
			"tool_calls":[{"id":"c1","type":"function","function":{"name":"read_file","arguments":"{\"path\":\"a.go\"}"}}]}}],
			"usage":{"prompt_tokens":100,"completion_tokens":20,"total_tokens":120}}`))
	})
	reply, err := c.Chat(context.Background(),
		[]Message{{Role: "user", Content: "hi"}},
		[]Tool{{Name: "read_file", Description: "read", Parameters: json.RawMessage(`{"type":"object"}`)}})
	if err != nil {
		t.Fatalf("Chat: %v", err)
	}
	if len(reply.Message.ToolCalls) != 1 || reply.Message.ToolCalls[0].Function.Name != "read_file" ||
		reply.Usage.TotalTokens != 120 || reply.FinishReason != "tool_calls" {
		t.Errorf("reply = %+v", reply)
	}
}

func TestChatWaitsWhenRateLimited(t *testing.T) {
	var calls atomic.Int32
	c, waits := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.Header().Set("Retry-After", "7")
			http.Error(w, `{"error":"slow down"}`, http.StatusTooManyRequests)
			return
		}
		w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"ok"}}]}`))
	})
	reply, err := c.Chat(context.Background(), []Message{{Role: "user", Content: "hi"}}, nil)
	if err != nil || reply.Message.Content != "ok" {
		t.Fatalf("Chat = %+v, %v", reply, err)
	}
	if len(*waits) != 1 || (*waits)[0] != 7*time.Second {
		t.Errorf("waits = %v, want [7s]", *waits)
	}
}

func TestChatGivesUpOnLongWaits(t *testing.T) {
	c, waits := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "600") // daily limit: don't sit and wait 10 minutes
		http.Error(w, `{}`, http.StatusTooManyRequests)
	})
	if _, err := c.Chat(context.Background(), []Message{{Role: "user", Content: "hi"}}, nil); err == nil {
		t.Fatal("want error")
	}
	if len(*waits) != 0 {
		t.Errorf("waited %v; want to give up straight away", *waits)
	}
}

func TestChatErrors(t *testing.T) {
	bad, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":"invalid api key"}`, http.StatusUnauthorized)
	})
	if _, err := bad.Chat(context.Background(), nil, nil); !errors.Is(err, ErrRejected) {
		t.Errorf("401: got %v, want ErrRejected", err)
	}
	glitch, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":{"code":"tool_use_failed"}}`, http.StatusBadRequest)
	})
	if _, err := glitch.Chat(context.Background(), nil, nil); err == nil || errors.Is(err, ErrRejected) {
		t.Errorf("400 tool_use_failed: got %v, want a retryable error", err)
	}
	down, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{}`, http.StatusServiceUnavailable)
	})
	if _, err := down.Chat(context.Background(), nil, nil); err == nil || errors.Is(err, ErrRejected) {
		t.Errorf("503: got %v, want a retryable error", err)
	}
}
