package config

import (
	"errors"
	"testing"
	"time"
)

// env makes a fake environment from a map, so tests don't touch real variables.
func env(m map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) {
		v, ok := m[k]
		return v, ok
	}
}

func TestLoadDefaults(t *testing.T) {
	cfg, err := Load(env(map[string]string{"DATABASE_URL": "postgres://x", "GITHUB_WEBHOOK_SECRET": "s"}))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Port != 8080 {
		t.Errorf("Port = %d, want 8080", cfg.Port)
	}
	if cfg.ShutdownTimeout != 10*time.Second {
		t.Errorf("ShutdownTimeout = %s, want 10s", cfg.ShutdownTimeout)
	}
	if cfg.WebhookSecret != "s" {
		t.Errorf("WebhookSecret = %q, want %q", cfg.WebhookSecret, "s")
	}
}

func TestLoadOverrides(t *testing.T) {
	cfg, err := Load(env(map[string]string{
		"DATABASE_URL":          "postgres://x",
		"GITHUB_WEBHOOK_SECRET": "s",
		"PORT":                  "9000",
		"SHUTDOWN_TIMEOUT":      "3s",
	}))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Port != 9000 || cfg.ShutdownTimeout != 3*time.Second {
		t.Errorf("got %+v", cfg)
	}
}

func TestLoadErrors(t *testing.T) {
	tests := []struct {
		name       string
		env        map[string]string
		outOfRange bool
	}{
		{name: "missing DATABASE_URL", env: map[string]string{}},
		{name: "empty DATABASE_URL", env: map[string]string{"DATABASE_URL": "", "GITHUB_WEBHOOK_SECRET": "s"}},
		{name: "missing webhook secret", env: map[string]string{"DATABASE_URL": "x"}},
		{name: "empty webhook secret", env: map[string]string{"DATABASE_URL": "x", "GITHUB_WEBHOOK_SECRET": ""}},
		{name: "non-numeric port", env: map[string]string{"DATABASE_URL": "x", "GITHUB_WEBHOOK_SECRET": "s", "PORT": "http"}},
		{name: "port zero", env: map[string]string{"DATABASE_URL": "x", "GITHUB_WEBHOOK_SECRET": "s", "PORT": "0"}, outOfRange: true},
		{name: "port too big", env: map[string]string{"DATABASE_URL": "x", "GITHUB_WEBHOOK_SECRET": "s", "PORT": "65536"}, outOfRange: true},
		{name: "bad timeout", env: map[string]string{"DATABASE_URL": "x", "GITHUB_WEBHOOK_SECRET": "s", "SHUTDOWN_TIMEOUT": "soon"}},
		{name: "negative timeout", env: map[string]string{"DATABASE_URL": "x", "GITHUB_WEBHOOK_SECRET": "s", "SHUTDOWN_TIMEOUT": "-1s"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Load(env(tt.env))
			if err == nil {
				t.Fatal("want error, got nil")
			}
			if tt.outOfRange && !errors.Is(err, ErrPortOutOfRange) {
				t.Errorf("error %v does not wrap ErrPortOutOfRange", err)
			}
		})
	}
}
