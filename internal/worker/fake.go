package worker

import (
	"context"
	"errors"
	"log/slog"
	"math/rand/v2"
	"time"

	"github.com/Voltac209/Revio/internal/store"
)

// FakeHandler pretends to review a PR: it waits for duration, then fails
// with probability failRate (0 = never, 1 = always). It stands in for the
// real review until that's built, and lets us test retries.
func FakeHandler(failRate float64, duration time.Duration, log *slog.Logger) Handler {
	return func(ctx context.Context, job store.Job) error {
		log.InfoContext(ctx, "fake review started", "job_id", job.ID, "pr", job.PRNumber, "attempt", job.Attempts)
		select {
		case <-time.After(duration):
		case <-ctx.Done():
			return ctx.Err()
		}
		if rand.Float64() < failRate {
			return errors.New("fake review failed (FAKE_FAIL_RATE)")
		}
		return nil
	}
}
