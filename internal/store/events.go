package store

import (
	"context"
	"errors"
	"fmt"
	"time"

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
	UpdatedAt      time.Time // when GitHub last updated the PR (zero means "now")
}

// SaveEvent saves a webhook event and, if job isn't nil, queues a review job
// for it. Both happen together or not at all.
//
// It returns saved=false (and no error) if this delivery was already saved
// before; then nothing is written. See queueJob for how the review job is
// queued when webhooks arrive late or out of order.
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

// queueJob queues a review for one commit of a PR, inside the caller's transaction.
//
// Webhooks can arrive out of order, so GitHub's own "updated at" time decides
// which commit is newest:
//   - If the PR already has a job from a newer update, this event is stale and
//     nothing is queued.
//   - Otherwise this commit's job is queued (or queued again, if an earlier job
//     for the same commit already finished, e.g. the PR was closed and reopened).
//   - Unfinished jobs for older updates of the PR are marked SUPERSEDED. A
//     worker running one notices when it next renews its claim, and stops.
//
// Queuing a commit again is safe: the reviewer skips commits it already reviewed.
func (s *Store) queueJob(ctx context.Context, tx pgx.Tx, eventID int64, job *NewJob) error {
	updatedAt := job.UpdatedAt
	if updatedAt.IsZero() {
		updatedAt = time.Now()
	}

	var stale bool
	err := tx.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM review_jobs
			WHERE repo_id = $1 AND pr_number = $2 AND head_sha <> $3 AND pr_updated_at > $4)`,
		job.RepoID, job.PRNumber, job.HeadSHA, updatedAt).Scan(&stale)
	if err != nil {
		return fmt.Errorf("check for newer jobs: %w", err)
	}
	if stale {
		return nil // a newer commit is already known; this event arrived late
	}

	// Insert the job. If this commit already has one that finished, reset it
	// to QUEUED. If it already has one waiting or running, leave it alone.
	var jobID int64
	err = tx.QueryRow(ctx, `
		INSERT INTO review_jobs (event_id, installation_id, repo_id, repo_full_name, pr_number, head_sha, pr_updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		ON CONFLICT (repo_id, pr_number, head_sha) DO UPDATE
		SET state = 'QUEUED', attempts = 0, run_after = now(), last_error = NULL,
		    locked_by = NULL, locked_until = NULL, finished_at = NULL, updated_at = now(),
		    event_id = EXCLUDED.event_id, pr_updated_at = EXCLUDED.pr_updated_at
		WHERE review_jobs.state NOT IN ('QUEUED', 'RUNNING')
		RETURNING id`,
		eventID, job.InstallationID, job.RepoID, job.RepoFullName, job.PRNumber, job.HeadSHA, updatedAt,
	).Scan(&jobID)
	queued := true
	if errors.Is(err, pgx.ErrNoRows) {
		// This commit's job is already waiting or running: just find its ID.
		queued = false
		err = tx.QueryRow(ctx, `
			SELECT id FROM review_jobs WHERE repo_id = $1 AND pr_number = $2 AND head_sha = $3`,
			job.RepoID, job.PRNumber, job.HeadSHA).Scan(&jobID)
	}
	if err != nil {
		return fmt.Errorf("queue job: %w", err)
	}

	_, err = tx.Exec(ctx, `
		UPDATE review_jobs
		SET state = 'SUPERSEDED', locked_by = NULL, locked_until = NULL,
		    updated_at = now(), finished_at = now()
		WHERE repo_id = $1 AND pr_number = $2 AND id <> $3
		  AND state IN ('QUEUED', 'RUNNING') AND pr_updated_at <= $4`,
		job.RepoID, job.PRNumber, jobID, updatedAt)
	if err != nil {
		return fmt.Errorf("supersede old jobs: %w", err)
	}

	if queued && s.outbox {
		if _, err := tx.Exec(ctx, `INSERT INTO outbox (job_id) VALUES ($1)`, jobID); err != nil {
			return fmt.Errorf("insert outbox row: %w", err)
		}
	}
	return nil
}
