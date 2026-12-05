package store

import (
	"context"
	"os"
	"testing"
	"time"
)

// openTestStore connects to the test database and sets up its tables.
// If TEST_DATABASE_URL isn't set, the test is skipped instead of failing.
func openTestStore(t *testing.T) *Store {
	t.Helper()
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set; skipping database test (run `docker compose up -d`)")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	s, err := Open(ctx, url)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(s.Close)

	if err := s.Migrate(ctx); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	return s
}

// TestPing checks we can read the test message from the database.
func TestPing(t *testing.T) {
	s := openTestStore(t)

	got, err := s.Ping(context.Background())
	if err != nil {
		t.Fatalf("Ping: %v", err)
	}
	if got != "pong" {
		t.Errorf("Ping() = %q, want %q", got, "pong")
	}
}

// TestMigrateIsIdempotent checks that running migrations twice is harmless.
func TestMigrateIsIdempotent(t *testing.T) {
	s := openTestStore(t) // runs migrations once

	if err := s.Migrate(context.Background()); err != nil {
		t.Fatalf("second Migrate: %v", err)
	}
	// The database connections must still work after migrating.
	if _, err := s.Ping(context.Background()); err != nil {
		t.Fatalf("Ping after Migrate: %v", err)
	}
}
