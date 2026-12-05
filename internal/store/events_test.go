package store

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// uniq gives each test its own IDs, so tests sharing the database don't collide.
var uniqCounter atomic.Int64

func uniq() int64 {
	return time.Now().UnixNano() + uniqCounter.Add(1)
}

// testEvent makes an event with a fresh delivery ID.
func testEvent() Event {
	return Event{
		DeliveryID: fmt.Sprintf("delivery-%d", uniq()),
		Type:       "pull_request",
		Action:     "opened",
		Payload:    []byte(`{"action":"opened"}`),
	}
}

// testJob makes a job for a fresh repo ID.
func testJob() *NewJob {
	return &NewJob{InstallationID: 1, RepoID: uniq(), RepoFullName: "octo/hello", PRNumber: 3, HeadSHA: "abc123"}
}

// count runs a SELECT count(*) query and returns the number.
func count(t *testing.T, s *Store, query string, args ...any) int {
	t.Helper()
	var n int
	if err := s.pool.QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
		t.Fatalf("count: %v", err)
	}
	return n
}

func TestSaveEventWithJob(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	e, job := testEvent(), testJob()

	saved, err := s.SaveEvent(ctx, e, job)
	if err != nil || !saved {
		t.Fatalf("SaveEvent = %v, %v; want true, nil", saved, err)
	}
	if n := count(t, s, `SELECT count(*) FROM webhook_events WHERE delivery_id = $1`, e.DeliveryID); n != 1 {
		t.Errorf("events = %d, want 1", n)
	}
	var state string
	err = s.pool.QueryRow(ctx, `
		SELECT j.state FROM review_jobs j JOIN webhook_events e ON e.id = j.event_id
		WHERE e.delivery_id = $1`, e.DeliveryID).Scan(&state)
	if err != nil {
		t.Fatalf("find job: %v", err)
	}
	if state != "QUEUED" {
		t.Errorf("job state = %q, want QUEUED", state)
	}
}

func TestSaveEventDuplicateDelivery(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	e, job := testEvent(), testJob()

	if _, err := s.SaveEvent(ctx, e, job); err != nil {
		t.Fatalf("first SaveEvent: %v", err)
	}
	saved, err := s.SaveEvent(ctx, e, job)
	if err != nil || saved {
		t.Fatalf("second SaveEvent = %v, %v; want false, nil", saved, err)
	}
	if n := count(t, s, `SELECT count(*) FROM webhook_events WHERE delivery_id = $1`, e.DeliveryID); n != 1 {
		t.Errorf("events = %d, want 1", n)
	}
	if n := count(t, s, `SELECT count(*) FROM review_jobs WHERE repo_id = $1`, job.RepoID); n != 1 {
		t.Errorf("jobs = %d, want 1", n)
	}
}

func TestSaveEventSameCommitNewDelivery(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	job := testJob()

	// Two different deliveries (e.g. "opened" then "reopened") for the same commit.
	for i := 0; i < 2; i++ {
		saved, err := s.SaveEvent(ctx, testEvent(), job)
		if err != nil || !saved {
			t.Fatalf("SaveEvent #%d = %v, %v; want true, nil", i+1, saved, err)
		}
	}
	if n := count(t, s, `SELECT count(*) FROM review_jobs WHERE repo_id = $1`, job.RepoID); n != 1 {
		t.Errorf("jobs = %d, want 1 (one per commit)", n)
	}
}

func TestSaveEventWithoutJob(t *testing.T) {
	s := openTestStore(t)
	e := testEvent()
	e.Type, e.Action = "issues", "opened"

	saved, err := s.SaveEvent(context.Background(), e, nil)
	if err != nil || !saved {
		t.Fatalf("SaveEvent = %v, %v; want true, nil", saved, err)
	}
	n := count(t, s, `
		SELECT count(*) FROM review_jobs j JOIN webhook_events e ON e.id = j.event_id
		WHERE e.delivery_id = $1`, e.DeliveryID)
	if n != 0 {
		t.Errorf("jobs = %d, want 0", n)
	}
}

// TestSaveEventConcurrentDuplicates sends the same delivery from many
// goroutines at once. Exactly one must be saved.
func TestSaveEventConcurrentDuplicates(t *testing.T) {
	s := openTestStore(t)
	e, job := testEvent(), testJob()

	const n = 10
	var wg sync.WaitGroup
	var savedCount atomic.Int32
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			saved, err := s.SaveEvent(context.Background(), e, job)
			if err != nil {
				errs <- err
				return
			}
			if saved {
				savedCount.Add(1)
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Errorf("SaveEvent: %v", err)
	}
	if got := savedCount.Load(); got != 1 {
		t.Errorf("saved %d times, want exactly 1", got)
	}
	if got := count(t, s, `SELECT count(*) FROM review_jobs WHERE repo_id = $1`, job.RepoID); got != 1 {
		t.Errorf("jobs = %d, want 1", got)
	}
}
