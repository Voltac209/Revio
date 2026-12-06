package worker

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"

	"github.com/Voltac209/Revio/internal/queue"
	"github.com/Voltac209/Revio/internal/store"
)

// RabbitStore is what RabbitSource needs from the database.
type RabbitStore interface {
	ClaimJob(ctx context.Context, jobID int64, workerID string, lease time.Duration) (store.Job, bool, error)
	RelayOutbox(ctx context.Context, limit int, publish func(ctx context.Context, jobIDs []int64) error) (int, error)
	BackfillOutbox(ctx context.Context) (int64, error)
}

// RabbitSource gets jobs from RabbitMQ messages. It also runs the outbox
// relay, which sends new messages, and reconnects if RabbitMQ goes away.
// Call Run in the background before using Next.
type RabbitSource struct {
	URL        string
	Names      queue.Names
	Store      RabbitStore
	Prefetch   int           // most unfinished messages at once; set to the number of workers
	RelayEvery time.Duration // how often to send waiting outbox rows (default 500ms)
	Log        *slog.Logger

	once       sync.Once
	deliveries chan amqp.Delivery // messages handed from Run to the workers
}

// init sets up the hand-off channel once.
func (r *RabbitSource) init() {
	r.once.Do(func() { r.deliveries = make(chan amqp.Delivery) })
}

// Next waits for a message, claims its job, and returns it. done acks the
// message. Messages for jobs that aren't QUEUED (finished, superseded,
// or a second copy) are acked and skipped. Unreadable messages are
// rejected, which sends them to the dead-letter queue.
func (r *RabbitSource) Next(ctx context.Context, workerID string, lease time.Duration) (store.Job, func(), bool) {
	r.init()
	for {
		var d amqp.Delivery
		select {
		case <-ctx.Done():
			return store.Job{}, nil, false
		case d = <-r.deliveries:
		}

		jobID, err := queue.ParseJobID(d.Body)
		if err != nil {
			r.Log.Error("unreadable message sent to dead-letter queue", "err", err)
			r.reply(d.Nack(false, false))
			continue
		}

		job, ok, err := r.Store.ClaimJob(ctx, jobID, workerID, lease)
		if err != nil {
			// Database trouble: put the message back and slow down.
			r.Log.Error("claiming job failed; message returned to queue", "job_id", jobID, "err", err)
			r.reply(d.Nack(false, true))
			sleep(ctx, time.Second)
			continue
		}
		if !ok {
			r.Log.Info("job not waiting to run; message skipped", "job_id", jobID)
			r.reply(d.Ack(false))
			continue
		}
		return job, func() { r.reply(d.Ack(false)) }, true
	}
}

// reply logs a failed ack or nack. It fails when the connection has dropped;
// RabbitMQ then hands the message out again, and it gets skipped or rerun.
func (r *RabbitSource) reply(err error) {
	if err != nil {
		r.Log.Warn("could not answer RabbitMQ message", "err", err)
	}
}

// Run connects to RabbitMQ, passes messages to Next, and runs the outbox
// relay, until ctx is cancelled. If the connection drops it reconnects,
// waiting longer after each failure (up to 30s).
func (r *RabbitSource) Run(ctx context.Context) {
	r.init()
	if n, err := r.Store.BackfillOutbox(ctx); err != nil {
		r.Log.Error("backfilling outbox failed", "err", err)
	} else if n > 0 {
		r.Log.Info("queued messages for jobs that had none", "count", n)
	}

	wait := time.Second
	for ctx.Err() == nil {
		start := time.Now()
		err := r.session(ctx)
		if ctx.Err() != nil {
			return
		}
		if time.Since(start) > time.Minute {
			wait = time.Second // it was working for a while; start over
		}
		r.Log.Error("rabbitmq unavailable; reconnecting", "err", err, "in", wait.String())
		sleep(ctx, wait)
		wait = min(wait*2, 30*time.Second)
	}
}

// session runs one connection until it drops or ctx is cancelled.
func (r *RabbitSource) session(ctx context.Context) error {
	conn, err := queue.Dial(r.URL, r.Names)
	if err != nil {
		return err
	}
	defer conn.Close()
	closed := conn.Closed()
	msgs, err := conn.Consume(max(r.Prefetch, 1))
	if err != nil {
		return err
	}
	r.Log.Info("connected to rabbitmq")

	// The relay runs alongside, on this connection, until the session ends.
	sessionCtx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		r.relayLoop(sessionCtx, conn)
	}()
	// Stop the relay first, then wait for it (in that order, or we'd wait forever).
	defer func() {
		cancel()
		wg.Wait()
	}()

	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-closed:
			return errors.New("connection closed: " + errString(err))
		case d, ok := <-msgs:
			if !ok {
				return errors.New("message stream stopped")
			}
			select {
			case r.deliveries <- d:
			case <-ctx.Done():
				return nil
			}
		}
	}
}

// relayLoop sends ready outbox rows to RabbitMQ every RelayEvery.
func (r *RabbitSource) relayLoop(ctx context.Context, conn *queue.Conn) {
	every := r.RelayEvery
	if every <= 0 {
		every = 500 * time.Millisecond
	}
	const batch = 100
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		// Keep going while full batches come back, so a backlog clears quickly.
		for {
			n, err := r.Store.RelayOutbox(ctx, batch, conn.Publish)
			if err != nil {
				if ctx.Err() == nil {
					r.Log.Error("outbox relay failed; will retry", "err", err)
				}
				break
			}
			if n > 0 {
				r.Log.Info("sent job messages", "count", n)
			}
			if n < batch {
				break
			}
		}
	}
}

// errString describes a connection error, which may be nil on a clean close.
func errString(err *amqp.Error) string {
	if err == nil {
		return "closed"
	}
	return err.Error()
}
