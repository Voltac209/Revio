package worker

import (
	"math/rand/v2"
	"time"
)

// Backoff says how long to wait before retry number attempt (1, 2, 3, …).
type Backoff func(attempt int) time.Duration

// ExpBackoff waits a random time between 0 and base×2^(attempt-1), never more
// than max. The limit doubles each try, so a broken job doesn't hammer
// anything; the randomness spreads retries out so failed jobs don't all
// come back at the same moment.
func ExpBackoff(base, max time.Duration) Backoff {
	return func(attempt int) time.Duration {
		limit := max
		// Stop doubling once we pass max (this also avoids number overflow).
		if attempt >= 1 && attempt <= 32 {
			if d := base << (attempt - 1); d > 0 && d < max {
				limit = d
			}
		}
		return rand.N(limit + 1)
	}
}
