// Package config reads the app's settings from environment variables.
package config

import (
	"errors"
	"fmt"
	"strconv"
	"time"
)

// Config holds all the app's settings.
type Config struct {
	Port            int           // PORT: port the web server listens on (default 8080)
	DatabaseURL     string        // DATABASE_URL: where to find Postgres (required)
	ShutdownTimeout time.Duration // SHUTDOWN_TIMEOUT: how long to wait for requests when stopping (default 10s)
	WebhookSecret   string        // GITHUB_WEBHOOK_SECRET: shared secret GitHub signs webhooks with (required)
}

// ErrPortOutOfRange means PORT is a number but not a valid port (1–65535).
var ErrPortOutOfRange = errors.New("port out of range")

// Load builds the settings, filling in defaults and rejecting bad values.
// lookup is how it reads a variable: os.LookupEnv normally, a fake map in tests.
func Load(lookup func(string) (string, bool)) (Config, error) {
	cfg := Config{
		Port:            8080,
		ShutdownTimeout: 10 * time.Second,
	}

	if v, ok := lookup("PORT"); ok {
		p, err := parsePort(v)
		if err != nil {
			return Config{}, fmt.Errorf("PORT: %w", err)
		}
		cfg.Port = p
	}

	v, ok := lookup("DATABASE_URL")
	if !ok || v == "" {
		return Config{}, errors.New("DATABASE_URL is required")
	}
	cfg.DatabaseURL = v

	v, ok = lookup("GITHUB_WEBHOOK_SECRET")
	if !ok || v == "" {
		return Config{}, errors.New("GITHUB_WEBHOOK_SECRET is required")
	}
	cfg.WebhookSecret = v

	if v, ok := lookup("SHUTDOWN_TIMEOUT"); ok {
		d, err := time.ParseDuration(v)
		if err != nil {
			return Config{}, fmt.Errorf("SHUTDOWN_TIMEOUT: %w", err)
		}
		if d <= 0 {
			return Config{}, fmt.Errorf("SHUTDOWN_TIMEOUT: must be positive, got %s", d)
		}
		cfg.ShutdownTimeout = d
	}

	return cfg, nil
}

// parsePort turns text like "8080" into a port number, checking it's valid.
func parsePort(s string) (int, error) {
	p, err := strconv.Atoi(s)
	if err != nil {
		return 0, fmt.Errorf("%q is not a number", s)
	}
	if p < 1 || p > 65535 {
		return 0, fmt.Errorf("port %d: %w", p, ErrPortOutOfRange)
	}
	return p, nil
}
