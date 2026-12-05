-- +goose Up

-- Every genuine webhook GitHub sends us, saved exactly once.
CREATE TABLE webhook_events (
    id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    delivery_id text        NOT NULL UNIQUE, -- GitHub's X-GitHub-Delivery; blocks duplicates
    event_type  text        NOT NULL,        -- X-GitHub-Event, e.g. "pull_request"
    action      text        NOT NULL DEFAULT '',
    payload     jsonb       NOT NULL,        -- the full body, for debugging and replay
    received_at timestamptz NOT NULL DEFAULT now()
);

-- One review to do: a specific commit (head_sha) of a pull request.
CREATE TABLE review_jobs (
    id              bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    event_id        bigint      NOT NULL REFERENCES webhook_events (id),
    installation_id bigint      NOT NULL,
    repo_id         bigint      NOT NULL,
    repo_full_name  text        NOT NULL,
    pr_number       int         NOT NULL,
    head_sha        text        NOT NULL,
    state           text        NOT NULL DEFAULT 'QUEUED' CHECK (state IN ('QUEUED')),
    created_at      timestamptz NOT NULL DEFAULT now(),
    -- The same commit of the same PR never gets two jobs.
    UNIQUE (repo_id, pr_number, head_sha)
);

-- +goose Down
DROP TABLE review_jobs;
DROP TABLE webhook_events;
