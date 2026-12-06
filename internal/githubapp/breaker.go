package githubapp

import (
	"errors"
	"sync"
	"time"
)

// ErrCircuitOpen means GitHub has been failing, so we're not sending
// requests for a while. The job will be retried later.
var ErrCircuitOpen = errors.New("github circuit breaker is open: GitHub has been failing, not calling it for now")

// breaker stops calling GitHub after it fails several times in a row, so we
// don't pile requests onto a service that's down. After a cool-down it lets
// one test request through: if that works, normal calls resume; if not, it
// waits another cool-down.
type breaker struct {
	threshold int           // failures in a row before stopping
	cooldown  time.Duration // how long to stop for
	now       func() time.Time

	mu       sync.Mutex
	failures int
	openedAt time.Time // zero while calls are allowed
	trial    bool      // a test request is in progress
}

// newBreaker makes a breaker that stops after threshold failures in a row, for cooldown.
func newBreaker(threshold int, cooldown time.Duration) *breaker {
	return &breaker{threshold: threshold, cooldown: cooldown, now: time.Now}
}

// Allow says whether a request may go out now.
func (b *breaker) Allow() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.openedAt.IsZero() {
		return true
	}
	if b.now().Sub(b.openedAt) < b.cooldown || b.trial {
		return false
	}
	b.trial = true // cool-down over: let exactly one request test the water
	return true
}

// Release is called when an allowed request ended without telling us
// anything about GitHub (e.g. the job was cancelled). If it was the test
// request, another request may take its place.
func (b *breaker) Release() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.trial = false
}

// Record notes whether an allowed request worked.
func (b *breaker) Record(ok bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if ok {
		b.failures, b.openedAt, b.trial = 0, time.Time{}, false
		return
	}
	b.failures++
	if b.trial || b.failures >= b.threshold {
		b.openedAt, b.trial = b.now(), false
	}
}
