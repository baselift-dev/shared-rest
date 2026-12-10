package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/verdent/shared-rest/internal/config"
	"github.com/verdent/shared-rest/internal/db"
	"github.com/verdent/shared-rest/internal/httpapi"
	"github.com/verdent/shared-rest/internal/multiproject"
)

func main() {
	cfg, err := config.Load()
	if err != nil {
		slog.Error("invalid configuration", "error", err)
		os.Exit(1)
	}

	registry, err := multiproject.NewRegistry(cfg)
	if err != nil {
		slog.Error("failed to load project registry", "error", err)
		os.Exit(1)
	}

	runner := db.NewRunner(cfg)
	defer runner.Close()

	app := httpapi.NewServer(cfg, registry, runner)
	rootCtx, rootCancel := context.WithCancel(context.Background())
	defer rootCancel()
	if err := app.StartSchemaCacheListener(rootCtx, registry); err != nil {
		slog.Warn("schema cache db-channel listener not started", "error", err)
	}
	srv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           app,
		ReadHeaderTimeout: cfg.ServerReadHeaderTimeout,
		IdleTimeout:       cfg.ServerIdleTimeout,
	}

	errc := make(chan error, 1)
	go func() {
		slog.Info("shared-rest listening", "addr", cfg.ListenAddr)
		errc <- srv.ListenAndServe()
	}()

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(stop)

	reload := make(chan os.Signal, 1)
	signal.Notify(reload, syscall.SIGUSR1)
	defer signal.Stop(reload)

	for {
		select {
		case err := <-errc:
			if err != nil && !errors.Is(err, http.ErrServerClosed) {
				slog.Error("server exited", "error", err)
				os.Exit(1)
			}
			return
		case sig := <-reload:
			cleared := app.ReloadSchemaCache()
			slog.Info("schema cache reload signal received", "signal", sig.String(), "cleared", cleared)
		case sig := <-stop:
			slog.Info("signal received, draining", "signal", sig.String(), "drain", cfg.DrainSleep.String())
			app.Drain()
			rootCancel()
			time.Sleep(cfg.DrainSleep)
			ctx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
			defer cancel()
			if err := srv.Shutdown(ctx); err != nil {
				slog.Warn("graceful shutdown failed", "error", err)
				_ = srv.Close()
			}
			if err := <-errc; err != nil && !errors.Is(err, http.ErrServerClosed) {
				slog.Warn("server exited after shutdown", "error", err)
			}
			return
		}
	}
}
