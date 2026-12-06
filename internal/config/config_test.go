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
	if cfg.LLMBaseURL != "https://api.groq.com/openai/v1" || cfg.LLMModel != "openai/gpt-oss-120b" {
		t.Errorf("llm defaults = %q, %q", cfg.LLMBaseURL, cfg.LLMModel)
	}
	if cfg.Sandbox != "off" || cfg.SandboxImage != "golang:1.25" || cfg.SandboxTimeout != 3*time.Minute {
		t.Errorf("sandbox defaults = %q, %q, %s", cfg.Sandbox, cfg.SandboxImage, cfg.SandboxTimeout)
	}
	if cfg.Reviewer != "fake" || cfg.GitHubAPIURL != "https://api.github.com/" {
		t.Errorf("reviewer defaults = %q, %q", cfg.Reviewer, cfg.GitHubAPIURL)
	}
	if cfg.Queue != "rabbitmq" || cfg.RabbitURL == "" {
		t.Errorf("queue defaults = %q, %q", cfg.Queue, cfg.RabbitURL)
	}
	if cfg.Workers != 4 || cfg.MaxAttempts != 5 || cfg.JobLease != 30*time.Second ||
		cfg.FakeFailRate != 0 || cfg.FakeJobDuration != 2*time.Second {
		t.Errorf("worker defaults = %+v", cfg)
	}
}

func TestLoadOverrides(t *testing.T) {
	cfg, err := Load(env(map[string]string{
		"DATABASE_URL":            "postgres://x",
		"GITHUB_WEBHOOK_SECRET":   "s",
		"PORT":                    "9000",
		"SHUTDOWN_TIMEOUT":        "3s",
		"WORKER_COUNT":            "8",
		"QUEUE":                   "postgres",
		"REVIEWER":                "github",
		"GITHUB_APP_ID":           "6071757",
		"GITHUB_PRIVATE_KEY_PATH": "/keys/app.pem",
		"RABBITMQ_URL":            "amqp://elsewhere/",
		"JOB_MAX_ATTEMPTS":        "3",
		"JOB_LEASE":               "1m",
		"FAKE_FAIL_RATE":          "0.5",
		"FAKE_JOB_DURATION":       "100ms",
	}))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Port != 9000 || cfg.ShutdownTimeout != 3*time.Second || cfg.Workers != 8 || cfg.MaxAttempts != 3 ||
		cfg.JobLease != time.Minute || cfg.FakeFailRate != 0.5 || cfg.FakeJobDuration != 100*time.Millisecond ||
		cfg.Queue != "postgres" || cfg.RabbitURL != "amqp://elsewhere/" ||
		cfg.Reviewer != "github" || cfg.AppID != 6071757 || cfg.PrivateKeyPath != "/keys/app.pem" {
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
		{name: "unknown queue", env: map[string]string{"DATABASE_URL": "x", "GITHUB_WEBHOOK_SECRET": "s", "QUEUE": "kafka"}},
		{name: "empty rabbitmq url", env: map[string]string{"DATABASE_URL": "x", "GITHUB_WEBHOOK_SECRET": "s", "RABBITMQ_URL": ""}},
		{name: "ai reviewer without llm key", env: map[string]string{"DATABASE_URL": "x", "GITHUB_WEBHOOK_SECRET": "s", "REVIEWER": "ai", "GITHUB_APP_ID": "1", "GITHUB_PRIVATE_KEY_PATH": "k.pem"}},
		{name: "unknown sandbox", env: map[string]string{"DATABASE_URL": "x", "GITHUB_WEBHOOK_SECRET": "s", "SANDBOX": "vm"}},
		{name: "bad sandbox timeout", env: map[string]string{"DATABASE_URL": "x", "GITHUB_WEBHOOK_SECRET": "s", "SANDBOX_TIMEOUT": "0s"}},
		{name: "unknown reviewer", env: map[string]string{"DATABASE_URL": "x", "GITHUB_WEBHOOK_SECRET": "s", "REVIEWER": "human"}},
		{name: "github reviewer without key", env: map[string]string{"DATABASE_URL": "x", "GITHUB_WEBHOOK_SECRET": "s", "REVIEWER": "github", "GITHUB_APP_ID": "1"}},
		{name: "github reviewer without app id", env: map[string]string{"DATABASE_URL": "x", "GITHUB_WEBHOOK_SECRET": "s", "REVIEWER": "github", "GITHUB_PRIVATE_KEY_PATH": "k.pem"}},
		{name: "bad app id", env: map[string]string{"DATABASE_URL": "x", "GITHUB_WEBHOOK_SECRET": "s", "GITHUB_APP_ID": "abc"}},
		{name: "zero workers", env: map[string]string{"DATABASE_URL": "x", "GITHUB_WEBHOOK_SECRET": "s", "WORKER_COUNT": "0"}},
		{name: "bad max attempts", env: map[string]string{"DATABASE_URL": "x", "GITHUB_WEBHOOK_SECRET": "s", "JOB_MAX_ATTEMPTS": "lots"}},
		{name: "zero lease", env: map[string]string{"DATABASE_URL": "x", "GITHUB_WEBHOOK_SECRET": "s", "JOB_LEASE": "0s"}},
		{name: "fail rate above 1", env: map[string]string{"DATABASE_URL": "x", "GITHUB_WEBHOOK_SECRET": "s", "FAKE_FAIL_RATE": "1.5"}},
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

func TestLoadAIReviewer(t *testing.T) {
	base := map[string]string{"DATABASE_URL": "x", "GITHUB_WEBHOOK_SECRET": "s", "REVIEWER": "ai",
		"GITHUB_APP_ID": "1", "GITHUB_PRIVATE_KEY_PATH": "k.pem"}
	withKey := map[string]string{"LLM_API_KEY": "gsk_test", "LLM_MODEL": "other-model"}
	local := map[string]string{"LLM_BASE_URL": "http://localhost:11434/v1"}
	for name, extra := range map[string]map[string]string{"with key": withKey, "local model, no key": local} {
		e := map[string]string{}
		for k, v := range base {
			e[k] = v
		}
		for k, v := range extra {
			e[k] = v
		}
		if _, err := Load(env(e)); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}
