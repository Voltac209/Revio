package worker

import (
	"context"
	"log/slog"
	"math/rand/v2"
	"time"

	"github.com/Voltac209/Revio/internal/store"
)

// PollSource gets jobs by asking Postgres for ready jobs every so often.
// It needs nothing but the database.
type PollSource struct {
	Store interface {
		ClaimJobs(ctx context.Context, workerID string, n int, lease time.Duration) ([]store.Job, error)
	}
	Interval time.Duration // how often an idle worker checks (default 1s)
	Log      *slog.Logger
}

// Next keeps checking Postgres until it claims a job or ctx is cancelled.
func (s *PollSource) Next(ctx context.Context, workerID string, lease time.Duration) (store.Job, func(), bool) {
	interval := s.Interval
	if interval <= 0 {
		interval = time.Second
	}
	for ctx.Err() == nil {
		jobs, err := s.Store.ClaimJobs(ctx, workerID, 1, lease)
		if err != nil && ctx.Err() == nil {
			s.Log.Error("claiming jobs failed", "worker", workerID, "err", err)
		}
		if len(jobs) == 1 {
			return jobs[0], func() {}, true
		}
		// The small random extra keeps idle workers from all checking at once.
		sleep(ctx, interval+rand.N(interval/4+1))
	}
	return store.Job{}, nil, false
}

// sleep waits for d, or less if ctx is cancelled.
func sleep(ctx context.Context, d time.Duration) {
	select {
	case <-time.After(d):
	case <-ctx.Done():
	}
}
