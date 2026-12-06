package worker

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"

	"github.com/Voltac209/Revio/internal/store"
)

// fakeAcker records how each message was answered.
type fakeAcker struct {
	mu      sync.Mutex
	answers []string
}

func (a *fakeAcker) record(s string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.answers = append(a.answers, s)
	return nil
}
func (a *fakeAcker) Ack(uint64, bool) error { return a.record("ack") }
func (a *fakeAcker) Nack(_ uint64, _ bool, requeue bool) error {
	if requeue {
		return a.record("nack-requeue")
	}
	return a.record("nack-dead")
}
func (a *fakeAcker) Reject(uint64, bool) error { return a.record("reject") }

func (a *fakeAcker) got() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.answers...)
}

// fakeRabbitStore says which job IDs can be claimed.
type fakeRabbitStore struct {
	claimable map[int64]bool
	claimErr  error
}

func (f *fakeRabbitStore) ClaimJob(_ context.Context, id int64, _ string, _ time.Duration) (store.Job, bool, error) {
	if f.claimErr != nil {
		return store.Job{}, false, f.claimErr
	}
	return store.Job{ID: id, Attempts: 1}, f.claimable[id], nil
}
func (f *fakeRabbitStore) RelayOutbox(context.Context, int, func(context.Context, []int64) error) (int, error) {
	return 0, nil
}
func (f *fakeRabbitStore) BackfillOutbox(context.Context) (int64, error) { return 0, nil }

// feed sends message bodies to the source, as Run would.
func feed(r *RabbitSource, acker *fakeAcker, bodies ...string) {
	r.init()
	go func() {
		for _, b := range bodies {
			r.deliveries <- amqp.Delivery{Acknowledger: acker, Body: []byte(b)}
		}
	}()
}

func TestRabbitSourceSkipsAndRejects(t *testing.T) {
	st := &fakeRabbitStore{claimable: map[int64]bool{3: true}}
	r := &RabbitSource{Store: st, Log: quietLog}
	acker := &fakeAcker{}
	// unreadable → dead-letter queue; job 2 already done → skipped; job 3 → returned.
	feed(r, acker, `garbage`, `{"job_id":2}`, `{"job_id":3}`)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	job, done, ok := r.Next(ctx, "w1", time.Minute)
	if !ok || job.ID != 3 {
		t.Fatalf("Next = job %d, ok %v; want job 3", job.ID, ok)
	}
	if got := acker.got(); len(got) != 2 || got[0] != "nack-dead" || got[1] != "ack" {
		t.Errorf("answers before done = %v, want [nack-dead ack]", got)
	}
	done()
	if got := acker.got(); len(got) != 3 || got[2] != "ack" {
		t.Errorf("answers after done = %v, want a final ack", got)
	}
}

func TestRabbitSourceReturnsMessageOnDatabaseError(t *testing.T) {
	st := &fakeRabbitStore{claimErr: errors.New("db down")}
	r := &RabbitSource{Store: st, Log: quietLog}
	acker := &fakeAcker{}
	feed(r, acker, `{"job_id":5}`)

	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if _, _, ok := r.Next(ctx, "w1", time.Minute); ok {
		t.Fatal("Next returned a job while the database is down")
	}
	if got := acker.got(); len(got) != 1 || got[0] != "nack-requeue" {
		t.Errorf("answers = %v, want [nack-requeue]", got)
	}
}

func TestRabbitSourceStopsOnCancel(t *testing.T) {
	r := &RabbitSource{Store: &fakeRabbitStore{}, Log: quietLog}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, ok := r.Next(ctx, "w1", time.Minute); ok {
		t.Error("Next = ok after cancel, want false")
	}
}
