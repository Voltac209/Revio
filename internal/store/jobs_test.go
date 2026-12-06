package store

import (
	"context"
	"sync"
	"testing"
	"time"
)

// emptyQueue clears all jobs and events so claim tests only see their own jobs.
func emptyQueue(t *testing.T, s *Store) {
	t.Helper()
	if _, err := s.pool.Exec(context.Background(), `TRUNCATE outbox, review_jobs, webhook_events`); err != nil {
		t.Fatalf("empty queue: %v", err)
	}
}

// queueTestJob saves a webhook with a fresh review job and returns the job.
func queueTestJob(t *testing.T, s *Store) *NewJob {
	t.Helper()
	job := testJob()
	if _, err := s.SaveEvent(context.Background(), testEvent(), job); err != nil {
		t.Fatalf("SaveEvent: %v", err)
	}
	return job
}

// claimOne claims exactly one job, failing the test otherwise.
func claimOne(t *testing.T, s *Store, workerID string, lease time.Duration) Job {
	t.Helper()
	jobs, err := s.ClaimJobs(context.Background(), workerID, 1, lease)
	if err != nil {
		t.Fatalf("ClaimJobs: %v", err)
	}
	if len(jobs) != 1 {
		t.Fatalf("claimed %d jobs, want 1", len(jobs))
	}
	return jobs[0]
}

// jobState reads a job's state, attempts and last error.
func jobState(t *testing.T, s *Store, id int64) (state string, attempts int, lastErr *string) {
	t.Helper()
	err := s.pool.QueryRow(context.Background(),
		`SELECT state, attempts, last_error FROM review_jobs WHERE id = $1`, id).Scan(&state, &attempts, &lastErr)
	if err != nil {
		t.Fatalf("read job %d: %v", id, err)
	}
	return state, attempts, lastErr
}

func TestClaimJobs(t *testing.T) {
	s := openTestStore(t)
	emptyQueue(t, s)
	want := queueTestJob(t, s)

	j := claimOne(t, s, "w1", time.Minute)
	if j.RepoID != want.RepoID || j.HeadSHA != want.HeadSHA || j.Attempts != 1 {
		t.Errorf("claimed %+v, want repo %d sha %s attempt 1", j, want.RepoID, want.HeadSHA)
	}
	if state, _, _ := jobState(t, s, j.ID); state != StateRunning {
		t.Errorf("state = %s, want RUNNING", state)
	}
	// It's taken now, so nobody else gets it.
	if jobs, _ := s.ClaimJobs(context.Background(), "w2", 1, time.Minute); len(jobs) != 0 {
		t.Errorf("second claim got %d jobs, want 0", len(jobs))
	}
}

// TestClaimJobsConcurrently has several workers grab jobs at the same time.
// Every job must be handed out exactly once.
func TestClaimJobsConcurrently(t *testing.T) {
	s := openTestStore(t)
	emptyQueue(t, s)
	const jobs, workers = 30, 6
	for range jobs {
		queueTestJob(t, s)
	}

	var mu sync.Mutex
	seen := map[int64]int{}
	var wg sync.WaitGroup
	for w := range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				got, err := s.ClaimJobs(context.Background(), string(rune('a'+w)), 2, time.Minute)
				if err != nil {
					t.Errorf("ClaimJobs: %v", err)
					return
				}
				if len(got) == 0 {
					return
				}
				mu.Lock()
				for _, j := range got {
					seen[j.ID]++
				}
				mu.Unlock()
			}
		}()
	}
	wg.Wait()

	if len(seen) != jobs {
		t.Errorf("claimed %d different jobs, want %d", len(seen), jobs)
	}
	for id, n := range seen {
		if n != 1 {
			t.Errorf("job %d claimed %d times, want 1", id, n)
		}
	}
}

func TestCompleteJobOnlyByOwner(t *testing.T) {
	s := openTestStore(t)
	emptyQueue(t, s)
	queueTestJob(t, s)
	ctx := context.Background()
	j := claimOne(t, s, "w1", time.Minute)

	if ok, err := s.CompleteJob(ctx, j.ID, "someone-else"); err != nil || ok {
		t.Errorf("CompleteJob by another worker = %v, %v; want false", ok, err)
	}
	if ok, err := s.CompleteJob(ctx, j.ID, "w1"); err != nil || !ok {
		t.Fatalf("CompleteJob = %v, %v; want true", ok, err)
	}
	if state, _, _ := jobState(t, s, j.ID); state != StateSucceeded {
		t.Errorf("state = %s, want SUCCEEDED", state)
	}
	// Finishing twice does nothing.
	if ok, _ := s.CompleteJob(ctx, j.ID, "w1"); ok {
		t.Error("second CompleteJob = true, want false")
	}
}

func TestRetryJob(t *testing.T) {
	s := openTestStore(t)
	emptyQueue(t, s)
	queueTestJob(t, s)
	ctx := context.Background()
	j := claimOne(t, s, "w1", time.Minute)

	if ok, err := s.RetryJob(ctx, j.ID, "w1", time.Hour, "boom"); err != nil || !ok {
		t.Fatalf("RetryJob = %v, %v; want true", ok, err)
	}
	state, _, lastErr := jobState(t, s, j.ID)
	if state != StateQueued || lastErr == nil || *lastErr != "boom" {
		t.Errorf("state = %s, last_error = %v; want QUEUED, boom", state, lastErr)
	}
	// Not ready yet: it waits an hour.
	if jobs, _ := s.ClaimJobs(ctx, "w1", 1, time.Minute); len(jobs) != 0 {
		t.Fatalf("claimed a job that should still be waiting")
	}

	// Once the wait is over it can be claimed again, as attempt 2.
	if _, err := s.pool.Exec(ctx, `UPDATE review_jobs SET run_after = now() WHERE id = $1`, j.ID); err != nil {
		t.Fatal(err)
	}
	if again := claimOne(t, s, "w2", time.Minute); again.ID != j.ID || again.Attempts != 2 {
		t.Errorf("claimed %+v, want job %d on attempt 2", again, j.ID)
	}
}

func TestKillJob(t *testing.T) {
	s := openTestStore(t)
	emptyQueue(t, s)
	queueTestJob(t, s)
	j := claimOne(t, s, "w1", time.Minute)

	if ok, err := s.KillJob(context.Background(), j.ID, "w1", "gave up"); err != nil || !ok {
		t.Fatalf("KillJob = %v, %v; want true", ok, err)
	}
	if state, _, _ := jobState(t, s, j.ID); state != StateDead {
		t.Errorf("state = %s, want DEAD", state)
	}
}

// TestRequeueExpired checks the reaper rescues jobs from a dead worker, and
// gives up on jobs that have used all their tries.
func TestRequeueExpired(t *testing.T) {
	s := openTestStore(t)
	emptyQueue(t, s)
	queueTestJob(t, s)
	queueTestJob(t, s)
	ctx := context.Background()

	short := claimOne(t, s, "crashed", time.Millisecond) // claim runs out almost at once
	alive := claimOne(t, s, "alive", time.Hour)
	time.Sleep(20 * time.Millisecond)

	n, err := s.RequeueExpired(ctx, 5)
	if err != nil || n != 1 {
		t.Fatalf("RequeueExpired = %d, %v; want 1", n, err)
	}
	if state, _, _ := jobState(t, s, short.ID); state != StateQueued {
		t.Errorf("expired job state = %s, want QUEUED", state)
	}
	if state, _, _ := jobState(t, s, alive.ID); state != StateRunning {
		t.Errorf("healthy job state = %s, want RUNNING", state)
	}
	// The crashed worker can't save a result any more.
	if ok, _ := s.CompleteJob(ctx, short.ID, "crashed"); ok {
		t.Error("crashed worker completed a job it lost")
	}

	// Out of tries: claimed on attempt 2 with max 2, then expires → DEAD.
	again := claimOne(t, s, "crashed", time.Millisecond)
	time.Sleep(20 * time.Millisecond)
	if _, err := s.RequeueExpired(ctx, 2); err != nil {
		t.Fatal(err)
	}
	if state, attempts, _ := jobState(t, s, again.ID); state != StateDead || attempts != 2 {
		t.Errorf("state = %s after %d attempts, want DEAD after 2", state, attempts)
	}
}

// TestNewCommitSupersedesOldJob checks a push to a PR replaces the
// unfinished review of the previous commit.
func TestNewCommitSupersedesOldJob(t *testing.T) {
	s := openTestStore(t)
	emptyQueue(t, s)
	ctx := context.Background()

	first := testJob()
	if _, err := s.SaveEvent(ctx, testEvent(), first); err != nil {
		t.Fatal(err)
	}
	running := claimOne(t, s, "w1", time.Minute)

	second := *first
	second.HeadSHA = "def456"
	if _, err := s.SaveEvent(ctx, testEvent(), &second); err != nil {
		t.Fatal(err)
	}

	if state, _, _ := jobState(t, s, running.ID); state != StateSuperseded {
		t.Errorf("old job state = %s, want SUPERSEDED", state)
	}
	// The worker finds out on its next lease renewal, and can't save a result.
	if ok, _ := s.ExtendLease(ctx, running.ID, "w1", time.Minute); ok {
		t.Error("ExtendLease on a superseded job = true, want false")
	}
	if ok, _ := s.CompleteJob(ctx, running.ID, "w1"); ok {
		t.Error("CompleteJob on a superseded job = true, want false")
	}
	if next := claimOne(t, s, "w2", time.Minute); next.HeadSHA != "def456" {
		t.Errorf("next job is for %s, want def456", next.HeadSHA)
	}
}

// TestLateWebhookForOlderCommit checks that a webhook for an older commit
// arriving after the newer one doesn't cancel the newer commit's review.
func TestLateWebhookForOlderCommit(t *testing.T) {
	s := openTestStore(t)
	emptyQueue(t, s)
	ctx := context.Background()
	t0 := time.Now().Add(-time.Hour)

	older := testJob()
	older.UpdatedAt = t0
	newer := *older
	newer.HeadSHA, newer.UpdatedAt = "newer", t0.Add(time.Minute)

	// The newer commit's webhook arrives first.
	if _, err := s.SaveEvent(ctx, testEvent(), &newer); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveEvent(ctx, testEvent(), older); err != nil {
		t.Fatal(err)
	}

	if n := count(t, s, `SELECT count(*) FROM review_jobs WHERE repo_id = $1`, older.RepoID); n != 1 {
		t.Errorf("jobs = %d, want 1 (the late, older event queues nothing)", n)
	}
	if next := claimOne(t, s, "w1", time.Minute); next.HeadSHA != "newer" {
		t.Errorf("queued job is for %s, want the newer commit", next.HeadSHA)
	}
}

// TestSameCommitQueuedAgainAfterFinishing checks that a commit whose job
// already finished (e.g. the PR was closed, then reopened) is queued again.
func TestSameCommitQueuedAgainAfterFinishing(t *testing.T) {
	s := openTestStore(t)
	emptyQueue(t, s)
	ctx := context.Background()

	job := testJob()
	if _, err := s.SaveEvent(ctx, testEvent(), job); err != nil {
		t.Fatal(err)
	}
	first := claimOne(t, s, "w1", time.Minute)
	if ok, err := s.CompleteJob(ctx, first.ID, "w1"); !ok || err != nil {
		t.Fatalf("CompleteJob = %v, %v", ok, err)
	}

	// The PR is reopened at the same commit.
	if _, err := s.SaveEvent(ctx, testEvent(), job); err != nil {
		t.Fatal(err)
	}
	again := claimOne(t, s, "w2", time.Minute)
	if again.ID != first.ID || again.Attempts != 1 {
		t.Errorf("claimed job %d (attempts %d), want job %d queued again with a fresh count", again.ID, again.Attempts, first.ID)
	}
}

// TestForcePushBackToEarlierCommit checks A → B → A: the job for A is queued
// again and B's job is cancelled.
func TestForcePushBackToEarlierCommit(t *testing.T) {
	s := openTestStore(t)
	emptyQueue(t, s)
	ctx := context.Background()
	t0 := time.Now().Add(-time.Hour)

	a := testJob()
	a.UpdatedAt = t0
	b := *a
	b.HeadSHA, b.UpdatedAt = "commit-b", t0.Add(time.Minute)
	backToA := *a
	backToA.UpdatedAt = t0.Add(2 * time.Minute)

	for _, j := range []*NewJob{a, &b, &backToA} {
		if _, err := s.SaveEvent(ctx, testEvent(), j); err != nil {
			t.Fatal(err)
		}
	}
	if next := claimOne(t, s, "w1", time.Minute); next.HeadSHA != a.HeadSHA {
		t.Errorf("queued job is for %s, want %s", next.HeadSHA, a.HeadSHA)
	}
	n := count(t, s, `SELECT count(*) FROM review_jobs WHERE repo_id = $1 AND head_sha = 'commit-b' AND state = 'SUPERSEDED'`, a.RepoID)
	if n != 1 {
		t.Errorf("commit B's job not superseded")
	}
}
