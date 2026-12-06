package store

import (
	"context"
	"fmt"
)

// RelayOutbox sends up to limit ready outbox rows using publish, then marks
// them sent. publish must only return nil once RabbitMQ has confirmed it
// stored every message. If publish fails, nothing is marked and the rows
// are tried again next time.
//
// The rows stay locked while publish runs, so two relays never send the same
// rows at once. If we crash after publishing but before marking them sent,
// they're sent again later; workers skip jobs that aren't QUEUED, so that's
// harmless. It returns how many rows were sent.
func (s *Store) RelayOutbox(ctx context.Context, limit int, publish func(ctx context.Context, jobIDs []int64) error) (int, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("relay outbox: %w", err)
	}
	defer tx.Rollback(ctx)

	rows, err := tx.Query(ctx, `
		SELECT id, job_id FROM outbox
		WHERE sent_at IS NULL AND publish_after <= now()
		ORDER BY publish_after, id
		LIMIT $1
		FOR UPDATE SKIP LOCKED`, limit)
	if err != nil {
		return 0, fmt.Errorf("relay outbox: %w", err)
	}
	var ids, jobIDs []int64
	for rows.Next() {
		var id, jobID int64
		if err := rows.Scan(&id, &jobID); err != nil {
			rows.Close()
			return 0, fmt.Errorf("relay outbox: %w", err)
		}
		ids = append(ids, id)
		jobIDs = append(jobIDs, jobID)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("relay outbox: %w", err)
	}
	if len(ids) == 0 {
		return 0, nil
	}

	if err := publish(ctx, jobIDs); err != nil {
		return 0, fmt.Errorf("publish: %w", err)
	}

	if _, err := tx.Exec(ctx, `UPDATE outbox SET sent_at = now() WHERE id = ANY($1)`, ids); err != nil {
		return 0, fmt.Errorf("mark outbox sent: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("mark outbox sent: %w", err)
	}
	return len(ids), nil
}

// BackfillOutbox gives every QUEUED job that has no unsent outbox row a new
// one. The worker runs it at startup, so jobs queued while Postgres polling
// was in use, or whose messages RabbitMQ lost, still get run. An extra
// message for a job is harmless. It returns how many rows it added.
func (s *Store) BackfillOutbox(ctx context.Context) (int64, error) {
	tag, err := s.pool.Exec(ctx, `
		INSERT INTO outbox (job_id, publish_after)
		SELECT j.id, j.run_after FROM review_jobs j
		WHERE j.state = 'QUEUED'
		  AND NOT EXISTS (SELECT 1 FROM outbox o WHERE o.job_id = j.id AND o.sent_at IS NULL)`)
	if err != nil {
		return 0, fmt.Errorf("backfill outbox: %w", err)
	}
	return tag.RowsAffected(), nil
}
