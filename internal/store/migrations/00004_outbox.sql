-- +goose Up

-- Jobs waiting to be sent to RabbitMQ. A row is written in the same
-- transaction as the job change it announces, so the two can't get out of
-- step; a relay then sends it and fills in sent_at.
CREATE TABLE outbox (
    id            bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    job_id        bigint      NOT NULL REFERENCES review_jobs (id),
    publish_after timestamptz NOT NULL DEFAULT now(), -- for retries: don't send before this
    created_at    timestamptz NOT NULL DEFAULT now(),
    sent_at       timestamptz                         -- empty until RabbitMQ confirms it has the message
);

-- Lets the relay quickly find rows that are ready to send.
CREATE INDEX outbox_pending_idx ON outbox (publish_after, id) WHERE sent_at IS NULL;

-- +goose Down
DROP TABLE outbox;
