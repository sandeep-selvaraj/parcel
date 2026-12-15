// Command parceld is the Parcel daemon: API, builder, deployer and router.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/parcelhq/parcel/internal/api"
	"github.com/parcelhq/parcel/internal/config"
	"github.com/parcelhq/parcel/internal/runtime"
	"github.com/parcelhq/parcel/internal/store"
	"github.com/parcelhq/parcel/internal/version"
)

// appNetwork is the bridge network app and service containers share.
const appNetwork = "parcel"

func main() {
	if len(os.Args) > 1 && (os.Args[1] == "version" || os.Args[1] == "--version") {
		fmt.Printf("parceld %s (%s)\n", version.Version, version.Commit)
		return
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: logLevel()}))
	if err := run(log); err != nil {
		log.Error("parceld exited", "err", err)
		os.Exit(1)
	}
}

func logLevel() slog.Level {
	if os.Getenv("PARCEL_DEBUG") != "" {
		return slog.LevelDebug
	}
	return slog.LevelInfo
}

func run(log *slog.Logger) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	cfg, err := config.Load()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(cfg.DataDir, 0o750); err != nil {
		return fmt.Errorf("create data dir: %w", err)
	}

	st, err := store.Open(ctx, cfg.DBPath())
	if err != nil {
		return err
	}
	defer st.Close()
	schema, _ := st.SchemaVersion(ctx)

	docker, err := runtime.NewDocker(cfg.DockerHost)
	if err != nil {
		return err
	}
	// Docker may still be starting at boot; keep running and let /healthz
	// report it rather than crash-looping under systemd.
	if err := docker.EnsureNetwork(ctx, appNetwork); err != nil {
		log.Warn("docker not ready; app deploys will fail until it is", "err", err)
	}

	srv := &http.Server{
		Addr: cfg.Listen,
		Handler: api.New(map[string]api.Pinger{
			"database": st,
			"docker":   docker,
		}, log).Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		log.Info("parceld listening",
			"addr", cfg.Listen, "data_dir", cfg.DataDir,
			"version", version.Version, "schema", schema)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
	}

	log.Info("shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	return srv.Shutdown(shutdownCtx)
}
