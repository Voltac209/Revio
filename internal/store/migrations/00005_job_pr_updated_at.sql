-- +goose Up

-- When GitHub last updated the pull request, as stated in the webhook.
-- Webhooks can arrive out of order, so this (not arrival order) decides
-- which commit is the newest.
ALTER TABLE review_jobs ADD COLUMN pr_updated_at timestamptz NOT NULL DEFAULT now();

-- +goose Down
ALTER TABLE review_jobs DROP COLUMN pr_updated_at;
