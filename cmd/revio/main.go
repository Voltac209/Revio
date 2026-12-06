// Command revio starts Revio.
//
//	revio api       run the web server (default)
//	revio worker    run review jobs from the queue
//	revio migrate   update the database tables, then exit
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/Voltac209/Revio/internal/config"
	"github.com/Voltac209/Revio/internal/githubapp"
	"github.com/Voltac209/Revio/internal/llm"
	"github.com/Voltac209/Revio/internal/queue"
	"github.com/Voltac209/Revio/internal/review"
	"github.com/Voltac209/Revio/internal/sandbox"
	"github.com/Voltac209/Revio/internal/server"
	"github.com/Voltac209/Revio/internal/store"
	"github.com/Voltac209/Revio/internal/worker"
)

// main runs Revio in the mode named by its first argument: api, worker or migrate.
func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))

	// ctx gets cancelled when the app is told to stop (Ctrl+C, or a stop from Docker).
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := run(ctx, os.Args[1:], log); err != nil {
		log.Error("fatal", "err", err)
		os.Exit(1)
	}
}

// run does the real startup work. It returns errors instead of exiting,
// so cleanup (like closing the database) still happens.
func run(ctx context.Context, args []string, log *slog.Logger) error {
	mode := "api"
	if len(args) > 0 {
		mode = args[0]
	}

	cfg, err := config.Load(os.LookupEnv)
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}

	// Give up if the database can't be reached within 10 seconds.
	startCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	db, err := store.Open(startCtx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer db.Close()

	// With RabbitMQ, every job that becomes ready also gets an outbox row,
	// which the worker's relay sends on. Both api and worker need this.
	if cfg.Queue == "rabbitmq" {
		db.EnableOutbox()
	}

	switch mode {
	case "migrate":
		if err := db.Migrate(ctx); err != nil {
			return err
		}
		log.Info("migrations applied")
		return nil
	case "api":
		return serve(ctx, cfg, server.New(db, cfg.WebhookSecret, log), log)
	case "worker":
		return work(ctx, cfg, db, log)
	default:
		return fmt.Errorf("unknown mode %q (want api, worker or migrate)", mode)
	}
}

// work runs the worker pool until the app is told to stop. Running jobs get
// up to ShutdownTimeout to finish; any still running after that are picked
// up again by another worker once their claim runs out.
func work(ctx context.Context, cfg config.Config, db *store.Store, log *slog.Logger) error {
	// The RabbitMQ connection outlives ctx, so running jobs can still
	// acknowledge their messages while we shut down.
	sourceCtx, stopSource := context.WithCancel(context.WithoutCancel(ctx))
	defer stopSource()

	var source worker.Source
	if cfg.Queue == "rabbitmq" {
		rs := &worker.RabbitSource{
			URL:      cfg.RabbitURL,
			Names:    queue.DefaultNames,
			Store:    db,
			Prefetch: cfg.Workers,
			Log:      log,
		}
		go rs.Run(sourceCtx)
		source = rs
	} else {
		source = &worker.PollSource{Store: db, Log: log}
	}
	log.Info("worker starting", "queue", cfg.Queue, "reviewer", cfg.Reviewer)

	handler, err := reviewHandler(ctx, cfg, log)
	if err != nil {
		return err
	}
	pool := worker.New(db, source, handler, worker.Config{
		Workers:     cfg.Workers,
		MaxAttempts: cfg.MaxAttempts,
		Lease:       cfg.JobLease,
	}, log)

	done := make(chan struct{})
	go func() {
		pool.Run(ctx)
		close(done)
	}()

	<-ctx.Done()
	log.Info("shutdown signal received, finishing running jobs", "timeout", cfg.ShutdownTimeout.String())
	select {
	case <-done:
	case <-time.After(cfg.ShutdownTimeout):
		log.Warn("jobs still running at shutdown; they'll be retried after their claim runs out")
	}
	return nil
}

// serve runs the web server until the app is told to stop. Then it lets
// requests already in progress finish before shutting down.
func serve(ctx context.Context, cfg config.Config, h http.Handler, log *slog.Logger) error {
	srv := &http.Server{
		Addr:    net.JoinHostPort("", strconv.Itoa(cfg.Port)),
		Handler: h,
		// Time limits so a slow or stuck client can't tie up the server forever.
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	// Start the server in the background; it reports back on errc when it stops.
	errc := make(chan error, 1)
	go func() {
		log.Info("http server listening", "addr", srv.Addr)
		errc <- srv.ListenAndServe()
	}()

	// Wait until either the server fails or we're told to stop.
	select {
	case err := <-errc:
		return fmt.Errorf("http server: %w", err)
	case <-ctx.Done():
		log.Info("shutdown signal received, draining requests", "timeout", cfg.ShutdownTimeout.String())
	}

	// Give running requests up to ShutdownTimeout to finish.
	// ctx is already cancelled, so the deadline needs a fresh context.
	shutdownCtx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("graceful shutdown: %w", err)
	}
	// ErrServerClosed just means we stopped it on purpose.
	if err := <-errc; !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("http server: %w", err)
	}
	log.Info("server stopped cleanly")
	return nil
}

// reviewHandler picks what a worker does with each job: the stand-in
// (REVIEWER=fake), a fixed test review (github), or an AI review (ai).
func reviewHandler(ctx context.Context, cfg config.Config, log *slog.Logger) (worker.Handler, error) {
	if cfg.Reviewer == "fake" {
		return worker.FakeHandler(cfg.FakeFailRate, cfg.FakeJobDuration, log), nil
	}
	pem, err := os.ReadFile(cfg.PrivateKeyPath)
	if err != nil {
		return nil, fmt.Errorf("read GitHub App private key: %w", err)
	}
	key, err := githubapp.ParsePrivateKey(pem)
	if err != nil {
		return nil, err
	}
	gh, err := githubapp.New(githubapp.Config{AppID: cfg.AppID, Key: key, BaseURL: cfg.GitHubAPIURL})
	if err != nil {
		return nil, err
	}
	r := &review.Reviewer{GitHub: gh, Log: log}
	if cfg.Reviewer == "ai" {
		r.LLM = &llm.Client{BaseURL: cfg.LLMBaseURL, APIKey: cfg.LLMAPIKey, Model: cfg.LLMModel}
		r.ModelName = cfg.LLMModel
	}
	if cfg.Sandbox == "docker" {
		sb := sandbox.New(sandbox.Config{Image: cfg.SandboxImage, Timeout: cfg.SandboxTimeout}, log)
		go sweepSandbox(ctx, sb, log)
		r.Sandbox = sb
	}
	return r.Handle, nil
}

// sweepSandbox removes containers and code folders left behind by a crashed
// worker: once at startup, then every 5 minutes until ctx ends.
func sweepSandbox(ctx context.Context, sb *sandbox.Runner, log *slog.Logger) {
	t := time.NewTicker(5 * time.Minute)
	defer t.Stop()
	for {
		n, err := sb.Sweep(ctx)
		if err != nil {
			log.Warn("sandbox sweep failed", "err", err)
		}
		if dirs := sandbox.SweepWorkDirs(time.Hour); n+dirs > 0 {
			log.Info("removed leftover sandbox runs", "containers", n, "folders", dirs)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
