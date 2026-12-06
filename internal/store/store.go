// Package store reads and writes Revio's data in Postgres.
package store

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
)

// migrations holds the SQL files that create the tables. They're built into
// the app, so it can set up its own database wherever it runs.
//
//go:embed migrations/*.sql
var migrations embed.FS

// Store talks to Postgres. It keeps a few connections open and reuses them,
// which is much faster than connecting fresh for every query.
type Store struct {
	pool   *pgxpool.Pool
	outbox bool // also write an outbox row whenever a job becomes ready to run
}

// EnableOutbox makes every job that becomes ready (new, retried or rescued)
// also get an outbox row, so the relay can send it to RabbitMQ.
// Leave it off when workers take jobs straight from Postgres.
func (s *Store) EnableOutbox() { s.outbox = true }

// Open connects to Postgres and checks that it answers.
func Open(ctx context.Context, databaseURL string) (*Store, error) {
	pool, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		return nil, fmt.Errorf("create pool: %w", err)
	}
	// Check now, so a wrong address fails at startup, not on the first request.
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping database: %w", err)
	}
	return &Store{pool: pool}, nil
}

// Close shuts all database connections.
func (s *Store) Close() { s.pool.Close() }

// Migrate creates or updates tables by running any SQL files not run before.
// It's safe to run more than once.
func (s *Store) Migrate(ctx context.Context) error {
	// The migration tool needs Go's standard database type, so wrap our connections in it.
	db := stdlib.OpenDBFromPool(s.pool)
	defer db.Close()
	return migrate(ctx, db)
}

// migrate runs the SQL files in the migrations folder, in order.
func migrate(ctx context.Context, db *sql.DB) error {
	dir, err := fs.Sub(migrations, "migrations")
	if err != nil {
		return fmt.Errorf("migrations dir: %w", err)
	}
	provider, err := goose.NewProvider(goose.DialectPostgres, db, dir)
	if err != nil {
		return fmt.Errorf("load migrations: %w", err)
	}
	if _, err := provider.Up(ctx); err != nil {
		return fmt.Errorf("apply migrations: %w", err)
	}
	return nil
}

// ErrNotFound means the row we looked for doesn't exist.
var ErrNotFound = errors.New("not found")

// Ping reads the test message ("pong") saved in the app_meta table.
func (s *Store) Ping(ctx context.Context) (string, error) {
	var msg string
	err := s.pool.QueryRow(ctx, `SELECT value FROM app_meta WHERE key = 'ping'`).Scan(&msg)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("ping row: %w", ErrNotFound)
	}
	if err != nil {
		return "", fmt.Errorf("ping query: %w", err)
	}
	return msg, nil
}
