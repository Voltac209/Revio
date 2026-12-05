// Command revio starts Revio.
//
//	revio api       run the web server (default)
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
	"github.com/Voltac209/Revio/internal/server"
	"github.com/Voltac209/Revio/internal/store"
)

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

	switch mode {
	case "migrate":
		if err := db.Migrate(ctx); err != nil {
			return err
		}
		log.Info("migrations applied")
		return nil
	case "api":
		return serve(ctx, cfg, server.New(db, cfg.WebhookSecret, log), log)
	default:
		return fmt.Errorf("unknown mode %q (want api or migrate)", mode)
	}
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
