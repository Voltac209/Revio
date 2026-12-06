package store

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"
)

// pendingOutbox counts unsent outbox rows for a job, and how many are ready now.
func pendingOutbox(t *testing.T, s *Store, jobID int64) (pending, ready int) {
	t.Helper()
	err := s.pool.QueryRow(context.Background(), `
		SELECT count(*), count(*) FILTER (WHERE publish_after <= now())
		FROM outbox WHERE job_id = $1 AND sent_at IS NULL`, jobID).Scan(&pending, &ready)
	if err != nil {
		t.Fatalf("count outbox: %v", err)
	}
	return pending, ready
}

// outboxStore opens the test store with the outbox turned on and an empty queue.
func outboxStore(t *testing.T) *Store {
	s := openTestStore(t)
	emptyQueue(t, s)
	s.EnableOutbox()
	return s
}

func TestOutboxRowForNewJob(t *testing.T) {
	s := outboxStore(t)
	queueTestJob(t, s)
	j := claimOne(t, s, "w1", time.Minute)
	if pending, _ := pendingOutbox(t, s, j.ID); pending != 1 {
		t.Errorf("outbox rows = %d, want 1", pending)
	}
}

func TestNoOutboxRowWhenOff(t *testing.T) {
	s := openTestStore(t)
	emptyQueue(t, s)
	queueTestJob(t, s)
	j := claimOne(t, s, "w1", time.Minute)
	if pending, _ := pendingOutbox(t, s, j.ID); pending != 0 {
		t.Errorf("outbox rows = %d, want 0 (outbox off)", pending)
	}
}

// TestRetryAddsDelayedOutboxRow checks a retry schedules a new message for
// when the retry delay is over, not before.
func TestRetryAddsDelayedOutboxRow(t *testing.T) {
	s := outboxStore(t)
	ctx := context.Background()
	queueTestJob(t, s)
	j := claimOne(t, s, "w1", time.Minute)
	if _, err := s.pool.Exec(ctx, `UPDATE outbox SET sent_at = now()`); err != nil {
		t.Fatal(err)
	}

	if ok, err := s.RetryJob(ctx, j.ID, "w1", time.Hour, "boom"); err != nil || !ok {
		t.Fatalf("RetryJob = %v, %v", ok, err)
	}
	if pending, ready := pendingOutbox(t, s, j.ID); pending != 1 || ready != 0 {
		t.Errorf("pending %d, ready %d; want 1 waiting row, 0 ready", pending, ready)
	}
	// Not ours any more: no second row.
	if ok, _ := s.RetryJob(ctx, j.ID, "w1", time.Hour, "boom"); ok {
		t.Error("second RetryJob = true, want false")
	}
	if pending, _ := pendingOutbox(t, s, j.ID); pending != 1 {
		t.Errorf("pending = %d after a refused retry, want 1", pending)
	}
}

func TestRequeueExpiredAddsOutboxRow(t *testing.T) {
	s := outboxStore(t)
	ctx := context.Background()
	queueTestJob(t, s)
	j := claimOne(t, s, "crashed", time.Millisecond)
	if _, err := s.pool.Exec(ctx, `UPDATE outbox SET sent_at = now()`); err != nil {
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond)

	if n, err := s.RequeueExpired(ctx, 5); err != nil || n != 1 {
		t.Fatalf("RequeueExpired = %d, %v; want 1", n, err)
	}
	if _, ready := pendingOutbox(t, s, j.ID); ready != 1 {
		t.Errorf("ready outbox rows = %d, want 1", ready)
	}
}

func TestRelayOutbox(t *testing.T) {
	s := outboxStore(t)
	ctx := context.Background()
	queueTestJob(t, s)
	queueTestJob(t, s)

	// A failed publish marks nothing, so the rows are tried again.
	_, err := s.RelayOutbox(ctx, 10, func(context.Context, []int64) error { return errors.New("rabbitmq down") })
	if err == nil {
		t.Fatal("want error from failed publish")
	}

	var sent []int64
	n, err := s.RelayOutbox(ctx, 10, func(ctx context.Context, ids []int64) error {
		sent = append(sent, ids...)
		// While these rows are being sent, another relay must not get them.
		other, err := s.RelayOutbox(ctx, 10, func(context.Context, []int64) error {
			t.Error("second relay got rows that are already being sent")
			return nil
		})
		if err != nil || other != 0 {
			t.Errorf("second relay = %d, %v; want 0, nil", other, err)
		}
		return nil
	})
	if err != nil || n != 2 || len(sent) != 2 {
		t.Fatalf("RelayOutbox = %d, %v, sent %v; want 2 jobs", n, err, sent)
	}
	// Everything is marked sent now.
	n, err = s.RelayOutbox(ctx, 10, func(context.Context, []int64) error { return nil })
	if err != nil || n != 0 {
		t.Errorf("relay after sending = %d, %v; want 0", n, err)
	}
}

func TestClaimJobByID(t *testing.T) {
	s := outboxStore(t)
	ctx := context.Background()
	queueTestJob(t, s)
	var id int64
	if err := s.pool.QueryRow(ctx, `SELECT id FROM review_jobs`).Scan(&id); err != nil {
		t.Fatal(err)
	}

	j, ok, err := s.ClaimJob(ctx, id, "w1", time.Minute)
	if err != nil || !ok || j.ID != id || j.Attempts != 1 {
		t.Fatalf("ClaimJob = %+v, %v, %v; want job %d, attempt 1", j, ok, err, id)
	}
	// A second copy of the message finds it already running.
	if _, ok, err := s.ClaimJob(ctx, id, "w2", time.Minute); err != nil || ok {
		t.Errorf("second ClaimJob = %v, %v; want false", ok, err)
	}
	if _, ok, err := s.ClaimJob(ctx, -1, "w2", time.Minute); err != nil || ok {
		t.Errorf("ClaimJob unknown id = %v, %v; want false", ok, err)
	}
}

func TestBackfillOutbox(t *testing.T) {
	s := openTestStore(t)
	emptyQueue(t, s)
	ctx := context.Background()
	// Jobs queued while the outbox was off have no rows.
	queueTestJob(t, s)
	queueTestJob(t, s)

	if n, err := s.BackfillOutbox(ctx); err != nil || n != 2 {
		t.Fatalf("BackfillOutbox = %d, %v; want 2", n, err)
	}
	if n, err := s.BackfillOutbox(ctx); err != nil || n != 0 {
		t.Errorf("second BackfillOutbox = %d, %v; want 0", n, err)
	}
	var got []int64
	if _, err := s.RelayOutbox(ctx, 10, func(_ context.Context, ids []int64) error { got = ids; return nil }); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || slices.Contains(got, 0) {
		t.Errorf("relayed %v, want 2 job IDs", got)
	}
}
