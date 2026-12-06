package worker

import (
	"testing"
	"time"
)

// TestExpBackoffLimits checks each wait stays between 0 and its doubling limit.
func TestExpBackoffLimits(t *testing.T) {
	b := ExpBackoff(time.Second, 10*time.Second)
	tests := []struct {
		attempt int
		limit   time.Duration
	}{
		{1, time.Second},
		{2, 2 * time.Second},
		{3, 4 * time.Second},
		{4, 8 * time.Second},
		{5, 10 * time.Second}, // 16s, capped at max
		{100, 10 * time.Second},
		{0, 10 * time.Second}, // nonsense input still gets a safe answer
	}
	for _, tt := range tests {
		for range 200 {
			if d := b(tt.attempt); d < 0 || d > tt.limit {
				t.Fatalf("attempt %d: got %s, want between 0 and %s", tt.attempt, d, tt.limit)
			}
		}
	}
}

// TestExpBackoffIsRandom checks retries are spread out, not all the same.
func TestExpBackoffIsRandom(t *testing.T) {
	b := ExpBackoff(time.Second, time.Minute)
	seen := map[time.Duration]bool{}
	for range 50 {
		seen[b(5)] = true
	}
	if len(seen) < 10 {
		t.Errorf("only %d different waits in 50 tries; want them spread out", len(seen))
	}
}
