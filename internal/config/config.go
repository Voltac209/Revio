// Package config reads the app's settings from environment variables.
package config

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Config holds all the app's settings.
type Config struct {
	Port            int           // PORT: port the web server listens on (default 8080)
	DatabaseURL     string        // DATABASE_URL: where to find Postgres (required)
	ShutdownTimeout time.Duration // SHUTDOWN_TIMEOUT: how long to wait for requests when stopping (default 10s)
	WebhookSecret   string        // GITHUB_WEBHOOK_SECRET: shared secret GitHub signs webhooks with (required)

	Queue       string        // QUEUE: how workers get jobs: "rabbitmq" (default) or "postgres" (polling)
	RabbitURL   string        // RABBITMQ_URL: where to find RabbitMQ (default: the local dev one)
	Workers     int           // WORKER_COUNT: jobs the worker runs at once (default 4)
	MaxAttempts int           // JOB_MAX_ATTEMPTS: tries before a job is marked DEAD (default 5)
	JobLease    time.Duration // JOB_LEASE: how long a worker's claim on a job lasts before renewal (default 30s)

	Reviewer       string // REVIEWER: "fake" (default; no GitHub calls), "github" (test review) or "ai" (AI review)
	AppID          int64  // GITHUB_APP_ID: the GitHub App's ID (required for REVIEWER=github)
	PrivateKeyPath string // GITHUB_PRIVATE_KEY_PATH: the app's .pem key file (required for REVIEWER=github)
	GitHubAPIURL   string // GITHUB_API_URL: GitHub's API address (default https://api.github.com/)

	LLMBaseURL string // LLM_BASE_URL: OpenAI-style chat API address (default Groq)
	LLMAPIKey  string // LLM_API_KEY: the provider's API key (required for REVIEWER=ai, except a local model)
	LLMModel   string // LLM_MODEL: which model (default openai/gpt-oss-120b)

	Sandbox        string        // SANDBOX: "off" (default) or "docker" (run the repo's checks in a container)
	SandboxImage   string        // SANDBOX_IMAGE: container image with Go (default golang:1.25)
	SandboxTimeout time.Duration // SANDBOX_TIMEOUT: most time for the checks (default 3m)

	FakeFailRate    float64       // FAKE_FAIL_RATE: chance (0–1) the stand-in review fails (default 0)
	FakeJobDuration time.Duration // FAKE_JOB_DURATION: how long the stand-in review takes (default 2s)
}

// ErrPortOutOfRange means PORT is a number but not a valid port (1–65535).
var ErrPortOutOfRange = errors.New("port out of range")

// Load builds the settings, filling in defaults and rejecting bad values.
// lookup is how it reads a variable: os.LookupEnv normally, a fake map in tests.
func Load(lookup func(string) (string, bool)) (Config, error) {
	cfg := Config{
		Port:            8080,
		ShutdownTimeout: 10 * time.Second,
		Queue:           "rabbitmq",
		RabbitURL:       "amqp://revio:revio@localhost:5672/",
		Workers:         4,
		MaxAttempts:     5,
		JobLease:        30 * time.Second,
		FakeJobDuration: 2 * time.Second,
		Reviewer:        "fake",
		GitHubAPIURL:    "https://api.github.com/",
		LLMBaseURL:      "https://api.groq.com/openai/v1",
		LLMModel:        "openai/gpt-oss-120b",
		Sandbox:         "off",
		SandboxImage:    "golang:1.25",
		SandboxTimeout:  3 * time.Minute,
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

	// Optional settings: each is read only if set, and must be valid.
	optional := []struct {
		name  string
		parse func(string) error
	}{
		{"SHUTDOWN_TIMEOUT", positiveDuration(&cfg.ShutdownTimeout)},
		{"QUEUE", oneOf(&cfg.Queue, "rabbitmq", "postgres")},
		{"RABBITMQ_URL", nonEmpty(&cfg.RabbitURL)},
		{"WORKER_COUNT", positiveInt(&cfg.Workers)},
		{"JOB_MAX_ATTEMPTS", positiveInt(&cfg.MaxAttempts)},
		{"JOB_LEASE", positiveDuration(&cfg.JobLease)},
		{"FAKE_FAIL_RATE", fraction(&cfg.FakeFailRate)},
		{"REVIEWER", oneOf(&cfg.Reviewer, "fake", "github", "ai")},
		{"LLM_BASE_URL", nonEmpty(&cfg.LLMBaseURL)},
		{"LLM_API_KEY", nonEmpty(&cfg.LLMAPIKey)},
		{"LLM_MODEL", nonEmpty(&cfg.LLMModel)},
		{"SANDBOX", oneOf(&cfg.Sandbox, "off", "docker")},
		{"SANDBOX_IMAGE", nonEmpty(&cfg.SandboxImage)},
		{"SANDBOX_TIMEOUT", positiveDuration(&cfg.SandboxTimeout)},
		{"GITHUB_APP_ID", positiveInt64(&cfg.AppID)},
		{"GITHUB_PRIVATE_KEY_PATH", nonEmpty(&cfg.PrivateKeyPath)},
		{"GITHUB_API_URL", nonEmpty(&cfg.GitHubAPIURL)},
		{"FAKE_JOB_DURATION", positiveDuration(&cfg.FakeJobDuration)},
	}
	for _, o := range optional {
		if v, ok := lookup(o.name); ok {
			if err := o.parse(v); err != nil {
				return Config{}, fmt.Errorf("%s: %w", o.name, err)
			}
		}
	}

	// Posting real reviews needs the app's ID and key.
	if cfg.Reviewer != "fake" && (cfg.AppID == 0 || cfg.PrivateKeyPath == "") {
		return Config{}, fmt.Errorf("REVIEWER=%s needs GITHUB_APP_ID and GITHUB_PRIVATE_KEY_PATH", cfg.Reviewer)
	}
	// AI reviews need an API key, unless the model runs on this machine (e.g. Ollama).
	local := strings.HasPrefix(cfg.LLMBaseURL, "http://localhost") || strings.HasPrefix(cfg.LLMBaseURL, "http://127.0.0.1")
	if cfg.Reviewer == "ai" && cfg.LLMAPIKey == "" && !local {
		return Config{}, errors.New("REVIEWER=ai needs LLM_API_KEY")
	}

	return cfg, nil
}

// positiveInt64 reads a whole number above zero into *dst.
func positiveInt64(dst *int64) func(string) error {
	return func(s string) error {
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			return fmt.Errorf("%q is not a number", s)
		}
		if n <= 0 {
			return fmt.Errorf("must be positive, got %d", n)
		}
		*dst = n
		return nil
	}
}

// oneOf accepts only one of the allowed words.
func oneOf(dst *string, allowed ...string) func(string) error {
	return func(s string) error {
		for _, a := range allowed {
			if s == a {
				*dst = s
				return nil
			}
		}
		return fmt.Errorf("%q is not one of %v", s, allowed)
	}
}

// nonEmpty accepts any text except an empty string.
func nonEmpty(dst *string) func(string) error {
	return func(s string) error {
		if s == "" {
			return errors.New("must not be empty")
		}
		*dst = s
		return nil
	}
}

// positiveDuration reads text like "30s" into *dst; it must be above zero.
func positiveDuration(dst *time.Duration) func(string) error {
	return func(s string) error {
		d, err := time.ParseDuration(s)
		if err != nil {
			return err
		}
		if d <= 0 {
			return fmt.Errorf("must be positive, got %s", d)
		}
		*dst = d
		return nil
	}
}

// positiveInt reads a whole number above zero into *dst.
func positiveInt(dst *int) func(string) error {
	return func(s string) error {
		n, err := strconv.Atoi(s)
		if err != nil {
			return fmt.Errorf("%q is not a number", s)
		}
		if n <= 0 {
			return fmt.Errorf("must be positive, got %d", n)
		}
		*dst = n
		return nil
	}
}

// fraction reads a number from 0 to 1 into *dst.
func fraction(dst *float64) func(string) error {
	return func(s string) error {
		f, err := strconv.ParseFloat(s, 64)
		if err != nil {
			return fmt.Errorf("%q is not a number", s)
		}
		if f < 0 || f > 1 {
			return fmt.Errorf("must be between 0 and 1, got %v", f)
		}
		*dst = f
		return nil
	}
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
