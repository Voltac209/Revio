package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// Job states. A job moves QUEUED → RUNNING → SUCCEEDED, or back to QUEUED to
// retry, or to DEAD when it runs out of tries. SUPERSEDED means a newer commit
// on the same PR replaced it. Every change below checks the current state in
// SQL, so two workers can never both move the same job.
const (
	StateQueued     = "QUEUED"
	StateRunning    = "RUNNING"
	StateSucceeded  = "SUCCEEDED"
	StateDead       = "DEAD"
	StateSuperseded = "SUPERSEDED"
)

// Job is a review job a worker has claimed.
type Job struct {
	ID             int64
	InstallationID int64
	RepoID         int64
	RepoFullName   string
	PRNumber       int
	HeadSHA        string
	Attempts       int // includes the current attempt
}

// ClaimJobs takes up to n ready jobs for workerID and marks them RUNNING.
// The claim lasts for lease; the worker must finish or extend it by then.
// SKIP LOCKED makes workers skip jobs another worker is claiming right now,
// so the same job is never handed out twice.
func (s *Store) ClaimJobs(ctx context.Context, workerID string, n int, lease time.Duration) ([]Job, error) {
	rows, err := s.pool.Query(ctx, `
		UPDATE review_jobs
		SET state = 'RUNNING', attempts = attempts + 1,
		    locked_by = $1, locked_until = now() + $2 * interval '1 second', updated_at = now()
		WHERE id IN (
			SELECT id FROM review_jobs
			WHERE state = 'QUEUED' AND run_after <= now()
			ORDER BY run_after, id
			LIMIT $3
			FOR UPDATE SKIP LOCKED
		)
		RETURNING id, installation_id, repo_id, repo_full_name, pr_number, head_sha, attempts`,
		workerID, lease.Seconds(), n)
	if err != nil {
		return nil, fmt.Errorf("claim jobs: %w", err)
	}
	defer rows.Close()

	var jobs []Job
	for rows.Next() {
		var j Job
		if err := rows.Scan(&j.ID, &j.InstallationID, &j.RepoID, &j.RepoFullName, &j.PRNumber, &j.HeadSHA, &j.Attempts); err != nil {
			return nil, fmt.Errorf("claim jobs: %w", err)
		}
		jobs = append(jobs, j)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("claim jobs: %w", err)
	}
	return jobs, nil
}

// ClaimJob takes one specific job (named in a RabbitMQ message) for workerID
// and marks it RUNNING. It returns ok=false if the job isn't QUEUED: it's
// already done, superseded, or being run by someone else. That happens when
// a message arrives twice, and the caller should just skip it.
func (s *Store) ClaimJob(ctx context.Context, jobID int64, workerID string, lease time.Duration) (job Job, ok bool, err error) {
	err = s.pool.QueryRow(ctx, `
		UPDATE review_jobs
		SET state = 'RUNNING', attempts = attempts + 1,
		    locked_by = $2, locked_until = now() + $3 * interval '1 second', updated_at = now()
		WHERE id = $1 AND state = 'QUEUED'
		RETURNING id, installation_id, repo_id, repo_full_name, pr_number, head_sha, attempts`,
		jobID, workerID, lease.Seconds(),
	).Scan(&job.ID, &job.InstallationID, &job.RepoID, &job.RepoFullName, &job.PRNumber, &job.HeadSHA, &job.Attempts)
	if errors.Is(err, pgx.ErrNoRows) {
		return Job{}, false, nil
	}
	if err != nil {
		return Job{}, false, fmt.Errorf("claim job %d: %w", jobID, err)
	}
	return job, true, nil
}

// ExtendLease gives workerID more time on a running job.
// It returns false if the job is no longer ours (superseded, or our claim ran
// out and someone else took it); the worker should then stop working on it.
func (s *Store) ExtendLease(ctx context.Context, jobID int64, workerID string, lease time.Duration) (bool, error) {
	return s.updateOwnJob(ctx, "extend lease", `
		UPDATE review_jobs SET locked_until = now() + $3 * interval '1 second', updated_at = now()
		WHERE id = $1 AND state = 'RUNNING' AND locked_by = $2`,
		jobID, workerID, lease.Seconds())
}

// CompleteJob marks a job SUCCEEDED. It returns false if the job is no longer ours.
func (s *Store) CompleteJob(ctx context.Context, jobID int64, workerID string) (bool, error) {
	return s.updateOwnJob(ctx, "complete job", `
		UPDATE review_jobs
		SET state = 'SUCCEEDED', locked_by = NULL, locked_until = NULL, last_error = NULL,
		    updated_at = now(), finished_at = now()
		WHERE id = $1 AND state = 'RUNNING' AND locked_by = $2`,
		jobID, workerID)
}

// RetryJob puts a failed job back in the queue, to start again after delay.
// With the outbox on, it also schedules the job's message for that time.
// It returns false if the job is no longer ours.
func (s *Store) RetryJob(ctx context.Context, jobID int64, workerID string, delay time.Duration, reason string) (bool, error) {
	// Both changes run as one statement, so they happen together or not at all.
	var n int
	err := s.pool.QueryRow(ctx, `
		WITH retried AS (
			UPDATE review_jobs
			SET state = 'QUEUED', locked_by = NULL, locked_until = NULL, last_error = $3,
			    run_after = now() + $4 * interval '1 second', updated_at = now()
			WHERE id = $1 AND state = 'RUNNING' AND locked_by = $2
			RETURNING id, run_after
		), announced AS (
			INSERT INTO outbox (job_id, publish_after)
			SELECT id, run_after FROM retried WHERE $5
		)
		SELECT count(*) FROM retried`,
		jobID, workerID, reason, delay.Seconds(), s.outbox).Scan(&n)
	if err != nil {
		return false, fmt.Errorf("retry job: %w", err)
	}
	return n == 1, nil
}

// KillJob marks a failed job DEAD: it won't be tried again.
// It returns false if the job is no longer ours.
func (s *Store) KillJob(ctx context.Context, jobID int64, workerID string, reason string) (bool, error) {
	return s.updateOwnJob(ctx, "kill job", `
		UPDATE review_jobs
		SET state = 'DEAD', locked_by = NULL, locked_until = NULL, last_error = $3,
		    updated_at = now(), finished_at = now()
		WHERE id = $1 AND state = 'RUNNING' AND locked_by = $2`,
		jobID, workerID, reason)
}

// updateOwnJob runs an update on one job and reports whether it changed a row.
func (s *Store) updateOwnJob(ctx context.Context, what, sql string, args ...any) (bool, error) {
	tag, err := s.pool.Exec(ctx, sql, args...)
	if err != nil {
		return false, fmt.Errorf("%s: %w", what, err)
	}
	return tag.RowsAffected() == 1, nil
}

// RequeueExpired finds running jobs whose claim ran out (their worker
// probably crashed) and puts them back in the queue, or marks them DEAD if
// they've used up maxAttempts. It returns how many jobs it moved.
func (s *Store) RequeueExpired(ctx context.Context, maxAttempts int) (int64, error) {
	// With the outbox on, re-queued jobs also get a message so a worker hears about them.
	var n int64
	err := s.pool.QueryRow(ctx, `
		WITH moved AS (
			UPDATE review_jobs
			SET state = CASE WHEN attempts >= $1 THEN 'DEAD' ELSE 'QUEUED' END,
			    finished_at = CASE WHEN attempts >= $1 THEN now() END,
			    locked_by = NULL, locked_until = NULL, last_error = 'worker stopped responding',
			    run_after = now(), updated_at = now()
			WHERE state = 'RUNNING' AND locked_until < now()
			RETURNING id, state
		), announced AS (
			INSERT INTO outbox (job_id)
			SELECT id FROM moved WHERE state = 'QUEUED' AND $2
		)
		SELECT count(*) FROM moved`,
		maxAttempts, s.outbox).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("requeue expired jobs: %w", err)
	}
	return n, nil
}
