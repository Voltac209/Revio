-- +goose Up

-- Columns the worker needs to claim, retry and recover jobs.
ALTER TABLE review_jobs
    ADD COLUMN attempts     int         NOT NULL DEFAULT 0,     -- how many times a worker has started it
    ADD COLUMN run_after    timestamptz NOT NULL DEFAULT now(), -- don't start before this (used for retry delays)
    ADD COLUMN locked_by    text,                               -- which worker is running it
    ADD COLUMN locked_until timestamptz,                        -- the worker's claim runs out at this time
    ADD COLUMN last_error   text,                               -- why the last attempt failed
    ADD COLUMN updated_at   timestamptz NOT NULL DEFAULT now(),
    ADD COLUMN finished_at  timestamptz;                        -- when it reached a final state

-- All the states a job can be in.
ALTER TABLE review_jobs DROP CONSTRAINT review_jobs_state_check;
ALTER TABLE review_jobs ADD CONSTRAINT review_jobs_state_check
    CHECK (state IN ('QUEUED', 'RUNNING', 'SUCCEEDED', 'DEAD', 'SUPERSEDED'));

-- Lets workers quickly find jobs that are ready to start.
CREATE INDEX review_jobs_ready_idx ON review_jobs (run_after, id) WHERE state = 'QUEUED';

-- Lets the reaper quickly find running jobs whose claim has run out.
CREATE INDEX review_jobs_running_idx ON review_jobs (locked_until) WHERE state = 'RUNNING';

-- Lets a new commit quickly find older open jobs for the same PR.
CREATE INDEX review_jobs_pr_idx ON review_jobs (repo_id, pr_number) WHERE state IN ('QUEUED', 'RUNNING');

-- +goose Down
DROP INDEX review_jobs_pr_idx;
DROP INDEX review_jobs_running_idx;
DROP INDEX review_jobs_ready_idx;
ALTER TABLE review_jobs DROP CONSTRAINT review_jobs_state_check;
UPDATE review_jobs SET state = 'QUEUED';
ALTER TABLE review_jobs ADD CONSTRAINT review_jobs_state_check CHECK (state IN ('QUEUED'));
ALTER TABLE review_jobs
    DROP COLUMN finished_at,
    DROP COLUMN updated_at,
    DROP COLUMN last_error,
    DROP COLUMN locked_until,
    DROP COLUMN locked_by,
    DROP COLUMN run_after,
    DROP COLUMN attempts;
