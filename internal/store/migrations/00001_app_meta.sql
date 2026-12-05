-- +goose Up
-- A small key/value table with one test row, used by /ping to check the database works.
-- The real tables come in Week 1.
CREATE TABLE app_meta (
    key   text PRIMARY KEY,
    value text NOT NULL
);

INSERT INTO app_meta (key, value) VALUES ('ping', 'pong');

-- +goose Down
DROP TABLE app_meta;
