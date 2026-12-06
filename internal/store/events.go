package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// Event is one webhook delivery from GitHub, ready to save.
type Event struct {
	DeliveryID string // X-GitHub-Delivery header; unique per delivery
	Type       string // X-GitHub-Event header, e.g. "pull_request"
	Action     string // e.g. "opened"; may be empty
	Payload    []byte // the raw JSON body
}

// NewJob describes a review to queue: one commit of one pull request.
type NewJob struct {
	InstallationID int64
	RepoID         int64
	RepoFullName   string
	PRNumber       int
	HeadSHA        string
}

// SaveEvent saves a webhook event and, if job isn't nil, queues a review job
// for it. Both happen together or not at all.
//
// It returns saved=false (and no error) if this delivery was already saved
// before; then nothing is written. A job for a commit that already has one
// is skipped too. A new job replaces any unfinished job for an older commit
// of the same PR (see queueJob).
func (s *Store) SaveEvent(ctx context.Context, e Event, job *NewJob) (saved bool, err error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("begin: %w", err)
	}
	// Undo everything if we return early. Does nothing after a successful Commit.
	defer tx.Rollback(ctx)

	// ON CONFLICT DO NOTHING: if this delivery_id exists, insert nothing and
	// return no row. The unique constraint makes this safe even when two
	// copies of the same delivery arrive at the same moment.
	var eventID int64
	err = tx.QueryRow(ctx, `
		INSERT INTO webhook_events (delivery_id, event_type, action, payload)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (delivery_id) DO NOTHING
		RETURNING id`,
		e.DeliveryID, e.Type, e.Action, e.Payload,
	).Scan(&eventID)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil // duplicate delivery
	}
	if err != nil {
		return false, fmt.Errorf("insert event: %w", err)
	}

	if job != nil {
		if err := s.queueJob(ctx, tx, eventID, job); err != nil {
			return false, err
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("commit: %w", err)
	}
	return true, nil
}

// queueJob adds a review job for one commit. If it's a new commit, any
// unfinished jobs for older commits of the same PR are marked SUPERSEDED:
// reviewing old code is wasted work. A worker running one of them notices
// when it next renews its claim, and stops.
func (s *Store) queueJob(ctx context.Context, tx pgx.Tx, eventID int64, job *NewJob) error {
	var jobID int64
	err := tx.QueryRow(ctx, `
		INSERT INTO review_jobs (event_id, installation_id, repo_id, repo_full_name, pr_number, head_sha)
		VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (repo_id, pr_number, head_sha) DO NOTHING
		RETURNING id`,
		eventID, job.InstallationID, job.RepoID, job.RepoFullName, job.PRNumber, job.HeadSHA,
	).Scan(&jobID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil // this commit already has a job
	}
	if err != nil {
		return fmt.Errorf("insert job: %w", err)
	}

	_, err = tx.Exec(ctx, `
		UPDATE review_jobs
		SET state = 'SUPERSEDED', locked_by = NULL, locked_until = NULL,
		    updated_at = now(), finished_at = now()
		WHERE repo_id = $1 AND pr_number = $2 AND id <> $3 AND state IN ('QUEUED', 'RUNNING')`,
		job.RepoID, job.PRNumber, jobID)
	if err != nil {
		return fmt.Errorf("supersede old jobs: %w", err)
	}

	if s.outbox {
		if _, err := tx.Exec(ctx, `INSERT INTO outbox (job_id) VALUES ($1)`, jobID); err != nil {
			return fmt.Errorf("insert outbox row: %w", err)
		}
	}
	return nil
}
