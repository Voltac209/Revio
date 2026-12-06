package githubapp

import (
	"testing"
	"time"
)

func TestBreaker(t *testing.T) {
	now := time.Unix(0, 0)
	b := newBreaker(3, 30*time.Second)
	b.now = func() time.Time { return now }

	// Two failures: still allowed. A success resets the count.
	b.Record(false)
	b.Record(false)
	b.Record(true)
	b.Record(false)
	b.Record(false)
	if !b.Allow() {
		t.Fatal("blocked after 2 failures in a row; want allowed until 3")
	}
	b.Record(false) // third in a row: stop
	if b.Allow() {
		t.Fatal("allowed right after 3 failures; want blocked")
	}

	now = now.Add(31 * time.Second) // cool-down over
	if !b.Allow() {
		t.Fatal("test request not allowed after cool-down")
	}
	if b.Allow() {
		t.Fatal("second request allowed while the test request is running")
	}
	b.Record(false) // test failed: wait again
	if b.Allow() {
		t.Fatal("allowed right after a failed test request")
	}

	now = now.Add(31 * time.Second)
	if !b.Allow() {
		t.Fatal("test request not allowed after second cool-down")
	}
	b.Record(true) // test worked: back to normal
	if !b.Allow() || !b.Allow() {
		t.Fatal("blocked after a successful test request")
	}
}
