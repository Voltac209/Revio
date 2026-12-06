package worker

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/Voltac209/Revio/internal/store"
)

// fakeStore is an in-memory job queue that records what the worker did.
type fakeStore struct {
	mu        sync.Mutex
	queue     []store.Job
	notOurs   bool // ExtendLease and the finish calls report the job was taken away
	completed []int64
	retried   map[int64]time.Duration
	killed    []int64
	extends   int
	reaps     int
}

func newFakeStore(jobs ...store.Job) *fakeStore {
	return &fakeStore{queue: jobs, retried: map[int64]time.Duration{}}
}

func (f *fakeStore) ClaimJobs(_ context.Context, _ string, n int, _ time.Duration) ([]store.Job, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.queue) == 0 {
		return nil, nil
	}
	j := f.queue[0]
	f.queue = f.queue[1:]
	return []store.Job{j}, nil
}

func (f *fakeStore) ExtendLease(context.Context, int64, string, time.Duration) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.extends++
	return !f.notOurs, nil
}

func (f *fakeStore) CompleteJob(_ context.Context, id int64, _ string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.notOurs {
		return false, nil
	}
	f.completed = append(f.completed, id)
	return true, nil
}

func (f *fakeStore) RetryJob(_ context.Context, id int64, _ string, delay time.Duration, _ string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.notOurs {
		return false, nil
	}
	f.retried[id] = delay
	return true, nil
}

func (f *fakeStore) KillJob(_ context.Context, id int64, _ string, _ string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.notOurs {
		return false, nil
	}
	f.killed = append(f.killed, id)
	return true, nil
}

func (f *fakeStore) RequeueExpired(context.Context, int) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reaps++
	return 0, nil
}

// counts returns how many jobs were completed, retried and killed.
func (f *fakeStore) counts() (completed, retried, killed int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.completed), len(f.retried), len(f.killed)
}

// testConfig keeps timings short so tests run fast.
func testConfig() Config {
	return Config{
		Workers:      2,
		MaxAttempts:  3,
		Lease:        60 * time.Millisecond,
		ReapInterval: 10 * time.Millisecond,
		Backoff:      func(attempt int) time.Duration { return time.Duration(attempt) * time.Second },
	}
}

var quietLog = slog.New(slog.NewTextHandler(io.Discard, nil))

// newTestPool makes a pool that polls the fake store for jobs.
func newTestPool(st *fakeStore, h Handler, cfg Config) *Pool {
	return New(st, &PollSource{Store: st, Interval: 5 * time.Millisecond, Log: quietLog}, h, cfg, quietLog)
}

// runPool runs the pool until done() is true (or 2s pass), then stops it.
func runPool(t *testing.T, st *fakeStore, h Handler, cfg Config, done func() bool) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		newTestPool(st, h, cfg).Run(ctx)
		close(stopped)
	}()
	deadline := time.Now().Add(2 * time.Second)
	for !done() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	select {
	case <-stopped:
	case <-time.After(2 * time.Second):
		t.Fatal("pool did not stop after cancel")
	}
	if !done() {
		t.Fatal("timed out waiting for the expected result")
	}
}

func TestPoolCompletesJobs(t *testing.T) {
	st := newFakeStore(store.Job{ID: 1, Attempts: 1}, store.Job{ID: 2, Attempts: 1}, store.Job{ID: 3, Attempts: 1})
	ok := func(context.Context, store.Job) error { return nil }

	runPool(t, st, ok, testConfig(), func() bool { c, _, _ := st.counts(); return c == 3 })

	if _, r, k := st.counts(); r != 0 || k != 0 {
		t.Errorf("retried %d, killed %d; want 0, 0", r, k)
	}
}

func TestPoolRetriesWithBackoff(t *testing.T) {
	st := newFakeStore(store.Job{ID: 7, Attempts: 2})
	fail := func(context.Context, store.Job) error { return errors.New("boom") }

	runPool(t, st, fail, testConfig(), func() bool { _, r, _ := st.counts(); return r == 1 })

	if got := st.retried[7]; got != 2*time.Second {
		t.Errorf("retry delay = %s, want 2s (Backoff(2))", got)
	}
}

func TestPoolKillsAfterMaxAttempts(t *testing.T) {
	st := newFakeStore(store.Job{ID: 9, Attempts: 3}) // MaxAttempts is 3
	fail := func(context.Context, store.Job) error { return errors.New("boom") }

	runPool(t, st, fail, testConfig(), func() bool { _, _, k := st.counts(); return k == 1 })

	if _, r, _ := st.counts(); r != 0 {
		t.Errorf("retried %d; want 0 (job was on its last try)", r)
	}
}

func TestPoolKillsPermanentFailureAtOnce(t *testing.T) {
	st := newFakeStore(store.Job{ID: 11, Attempts: 1})
	gone := func(context.Context, store.Job) error { return Permanent(errors.New("PR deleted")) }

	runPool(t, st, gone, testConfig(), func() bool { _, _, k := st.counts(); return k == 1 })

	if _, r, _ := st.counts(); r != 0 {
		t.Errorf("retried %d; want 0 (retrying won't help)", r)
	}
}

func TestPoolTurnsPanicIntoFailure(t *testing.T) {
	st := newFakeStore(store.Job{ID: 4, Attempts: 1})
	crash := func(context.Context, store.Job) error { panic("bad job") }

	runPool(t, st, crash, testConfig(), func() bool { _, r, _ := st.counts(); return r == 1 })
}

// TestPoolStopsJobThatIsNoLongerOurs checks that when the claim is lost
// (e.g. a newer commit superseded the job), the running handler is stopped
// and its result isn't saved.
func TestPoolStopsJobThatIsNoLongerOurs(t *testing.T) {
	st := newFakeStore(store.Job{ID: 5, Attempts: 1})
	st.notOurs = true
	stopped := make(chan struct{})
	slow := func(ctx context.Context, _ store.Job) error {
		<-ctx.Done() // runs until told to stop
		close(stopped)
		return ctx.Err()
	}

	runPool(t, st, slow, testConfig(), func() bool {
		select {
		case <-stopped:
			return true
		default:
			return false
		}
	})

	if c, r, k := st.counts(); c+r+k != 0 {
		t.Errorf("saved a result (completed %d, retried %d, killed %d); want none", c, r, k)
	}
}

// TestPoolRenewsLongJobs checks a job running longer than its lease keeps
// renewing its claim, and still finishes.
func TestPoolRenewsLongJobs(t *testing.T) {
	st := newFakeStore(store.Job{ID: 6, Attempts: 1})
	long := func(ctx context.Context, _ store.Job) error {
		time.Sleep(150 * time.Millisecond) // 2.5 leases
		return nil
	}

	runPool(t, st, long, testConfig(), func() bool { c, _, _ := st.counts(); return c == 1 })

	st.mu.Lock()
	defer st.mu.Unlock()
	if st.extends < 2 {
		t.Errorf("lease renewed %d times; want at least 2", st.extends)
	}
}

// TestPoolFinishesRunningJobOnShutdown checks that stopping the pool lets
// a job already running finish and record its result.
func TestPoolFinishesRunningJobOnShutdown(t *testing.T) {
	st := newFakeStore(store.Job{ID: 8, Attempts: 1})
	started := make(chan struct{})
	h := func(ctx context.Context, _ store.Job) error {
		close(started)
		time.Sleep(50 * time.Millisecond)
		return ctx.Err() // nil unless the job was wrongly cancelled
	}

	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		newTestPool(st, h, testConfig()).Run(ctx)
		close(stopped)
	}()
	<-started
	cancel() // shut down while the job is running
	<-stopped

	if c, _, _ := st.counts(); c != 1 {
		t.Errorf("completed %d; want 1 (job should finish during shutdown)", c)
	}
}

func TestPoolRunsReaper(t *testing.T) {
	st := newFakeStore()
	runPool(t, st, nil, testConfig(), func() bool {
		st.mu.Lock()
		defer st.mu.Unlock()
		return st.reaps >= 2
	})
}
