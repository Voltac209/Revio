// Package worker runs review jobs from the queue: it claims ready jobs,
// runs them, and records the result, retrying failures.
package worker

import (
	"context"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"os"
	"sync"
	"time"

	"github.com/Voltac209/Revio/internal/store"
)

// Store is what the worker needs from the database.
// Tests pass a fake one.
type Store interface {
	ClaimJobs(ctx context.Context, workerID string, n int, lease time.Duration) ([]store.Job, error)
	ExtendLease(ctx context.Context, jobID int64, workerID string, lease time.Duration) (bool, error)
	CompleteJob(ctx context.Context, jobID int64, workerID string) (bool, error)
	RetryJob(ctx context.Context, jobID int64, workerID string, delay time.Duration, reason string) (bool, error)
	KillJob(ctx context.Context, jobID int64, workerID string, reason string) (bool, error)
	RequeueExpired(ctx context.Context, maxAttempts int) (int64, error)
}

// Handler does the actual work for one job. Returning an error means
// "this attempt failed"; the job is retried until it runs out of tries.
type Handler func(ctx context.Context, job store.Job) error

// Config controls how the pool runs. Zero values get sensible defaults.
type Config struct {
	Workers      int           // how many jobs run at once (default 4)
	MaxAttempts  int           // tries before a job is marked DEAD (default 5)
	Lease        time.Duration // how long a claim lasts before it must be renewed (default 30s)
	PollInterval time.Duration // how often idle workers check for new jobs (default 1s)
	ReapInterval time.Duration // how often to look for jobs whose worker died (default: Lease)
	Backoff      Backoff       // wait before each retry (default 5s doubling, up to 10m)
}

// Pool is a group of workers taking jobs from the same queue.
type Pool struct {
	store  Store
	handle Handler
	cfg    Config
	name   string // identifies this process in the job's locked_by column
	log    *slog.Logger
}

// New creates a Pool, filling in defaults for any unset Config values.
func New(st Store, h Handler, cfg Config, log *slog.Logger) *Pool {
	if cfg.Workers <= 0 {
		cfg.Workers = 4
	}
	if cfg.MaxAttempts <= 0 {
		cfg.MaxAttempts = 5
	}
	if cfg.Lease <= 0 {
		cfg.Lease = 30 * time.Second
	}
	if cfg.PollInterval <= 0 {
		cfg.PollInterval = time.Second
	}
	if cfg.ReapInterval <= 0 {
		cfg.ReapInterval = cfg.Lease
	}
	if cfg.Backoff == nil {
		cfg.Backoff = ExpBackoff(5*time.Second, 10*time.Minute)
	}
	host, _ := os.Hostname()
	return &Pool{store: st, handle: h, cfg: cfg, name: fmt.Sprintf("%s-%d", host, os.Getpid()), log: log}
}

// Run starts the workers and the reaper, and blocks until ctx is cancelled
// and every running job has finished.
func (p *Pool) Run(ctx context.Context) {
	var wg sync.WaitGroup
	for i := range p.cfg.Workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			p.workLoop(ctx, fmt.Sprintf("%s-w%d", p.name, i))
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		p.reapLoop(ctx)
	}()
	p.log.Info("worker pool started", "workers", p.cfg.Workers, "max_attempts", p.cfg.MaxAttempts, "lease", p.cfg.Lease.String())
	wg.Wait()
	p.log.Info("worker pool stopped")
}

// workLoop is one worker: claim a job, run it, repeat. It stops claiming
// once ctx is cancelled.
func (p *Pool) workLoop(ctx context.Context, workerID string) {
	for ctx.Err() == nil {
		jobs, err := p.store.ClaimJobs(ctx, workerID, 1, p.cfg.Lease)
		if err != nil {
			if ctx.Err() == nil {
				p.log.Error("claiming jobs failed", "worker", workerID, "err", err)
			}
			p.sleep(ctx)
			continue
		}
		if len(jobs) == 0 {
			p.sleep(ctx)
			continue
		}
		p.process(ctx, workerID, jobs[0])
	}
}

// sleep waits about one poll interval, or less if ctx is cancelled.
// The small random extra keeps idle workers from all checking at once.
func (p *Pool) sleep(ctx context.Context) {
	wait := p.cfg.PollInterval + rand.N(p.cfg.PollInterval/4+1)
	select {
	case <-time.After(wait):
	case <-ctx.Done():
	}
}

// process runs one claimed job and records how it went.
func (p *Pool) process(ctx context.Context, workerID string, job store.Job) {
	log := p.log.With("worker", workerID, "job_id", job.ID, "attempt", job.Attempts)

	// A job already started is allowed to finish even if we're shutting
	// down. It's only stopped early if we lose our claim on it.
	jobCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	defer cancel()
	stopHeartbeat := p.heartbeat(jobCtx, cancel, workerID, job, log)

	start := time.Now()
	err := p.runHandler(jobCtx, job)
	stopHeartbeat()

	// Record the result even during shutdown, but don't wait forever on the database.
	dbCtx, dbCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer dbCancel()

	var ours bool
	var dbErr error
	switch {
	case err == nil:
		ours, dbErr = p.store.CompleteJob(dbCtx, job.ID, workerID)
		if ours {
			log.Info("job succeeded", "took", time.Since(start).String())
		}
	case job.Attempts >= p.cfg.MaxAttempts:
		ours, dbErr = p.store.KillJob(dbCtx, job.ID, workerID, err.Error())
		if ours {
			log.Error("job failed for the last time; marked DEAD", "err", err)
		}
	default:
		delay := p.cfg.Backoff(job.Attempts)
		ours, dbErr = p.store.RetryJob(dbCtx, job.ID, workerID, delay, err.Error())
		if ours {
			log.Warn("job failed; will retry", "err", err, "retry_in", delay.String())
		}
	}
	if dbErr != nil {
		// The claim will run out and the reaper will put the job back.
		log.Error("saving job result failed", "err", dbErr)
	} else if !ours {
		log.Warn("job was superseded or taken over while running; result dropped")
	}
}

// runHandler calls the handler, turning a crash (panic) into a normal error
// so one bad job can't take the whole worker down.
func (p *Pool) runHandler(ctx context.Context, job store.Job) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("handler panicked: %v", r)
		}
	}()
	return p.handle(ctx, job)
}

// heartbeat renews the job's claim every third of a lease while it runs.
// If the job is no longer ours (e.g. a newer commit superseded it), it calls
// cancel so the handler stops. The returned function stops the heartbeat.
func (p *Pool) heartbeat(ctx context.Context, cancel context.CancelFunc, workerID string, job store.Job, log *slog.Logger) (stop func()) {
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		ticker := time.NewTicker(p.cfg.Lease / 3)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case <-ticker.C:
				ours, err := p.store.ExtendLease(ctx, job.ID, workerID, p.cfg.Lease)
				if err != nil {
					// Try again next tick; the claim still has time left.
					log.Warn("renewing job claim failed", "err", err)
					continue
				}
				if !ours {
					log.Info("job no longer ours (superseded or taken over); stopping it")
					cancel()
					return
				}
			}
		}
	}()
	return func() {
		close(done)
		wg.Wait()
	}
}

// reapLoop regularly puts back jobs whose worker stopped responding
// (crashed, killed, or lost its network) so another worker can pick them up.
func (p *Pool) reapLoop(ctx context.Context) {
	ticker := time.NewTicker(p.cfg.ReapInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			n, err := p.store.RequeueExpired(ctx, p.cfg.MaxAttempts)
			if err != nil {
				if ctx.Err() == nil {
					p.log.Error("reaper failed", "err", err)
				}
				continue
			}
			if n > 0 {
				p.log.Warn("reaper recovered jobs from unresponsive workers", "count", n)
			}
		}
	}
}
