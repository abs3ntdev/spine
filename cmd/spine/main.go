package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"

	"github.com/abs3ntdev/spine/internal/acquisition"
	"github.com/abs3ntdev/spine/internal/api"
	"github.com/abs3ntdev/spine/internal/auth"
	"github.com/abs3ntdev/spine/internal/config"
	"github.com/abs3ntdev/spine/internal/crypto"
	"github.com/abs3ntdev/spine/internal/db"
	"github.com/abs3ntdev/spine/internal/epub"
	"github.com/abs3ntdev/spine/internal/hardcover"
	"github.com/abs3ntdev/spine/internal/jobs"
	"github.com/abs3ntdev/spine/internal/kosync"
	"github.com/abs3ntdev/spine/internal/library"
	"github.com/abs3ntdev/spine/internal/model"
	"github.com/abs3ntdev/spine/internal/opds"
)

func main() {
	log := newLogger()
	slog.SetDefault(log)

	if err := run(log); err != nil {
		log.Error("spine exited with error", "error", err)
		os.Exit(1)
	}
}

func run(log *slog.Logger) error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}

	for _, dir := range []string{cfg.LibraryDir, cfg.CoversDir, cfg.CacheDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("create data directory %q: %w", dir, err)
		}
	}

	pool, err := db.Open(ctx, cfg.DatabaseURL, cfg.DatabaseSchema)
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer pool.Close()

	if err := db.Migrate(ctx, pool, cfg.DatabaseSchema); err != nil {
		return fmt.Errorf("migrate database: %w", err)
	}
	log.Info("database ready", "schema", cfg.DatabaseSchema)

	box := crypto.NewBox(cfg.SecretKey)
	hcClient := hardcover.NewClient(cfg.Hardcover.Endpoint, cfg.Hardcover.DefaultToken, log)
	prowlarrClient := acquisition.NewProwlarrClient(cfg.Prowlarr, log)
	qbitClient := acquisition.NewQBitClient(cfg.QBittorrent, log)

	authSvc := auth.NewService(pool, box, cfg.Auth, log)
	if err := authSvc.EnsureBootstrapAdmin(ctx); err != nil {
		return fmt.Errorf("ensure bootstrap admin: %w", err)
	}

	libSvc := library.NewService(pool, cfg, hcClient, log)

	riverClient, err := jobs.NewClient(ctx, pool, jobs.Deps{
		Config:    cfg,
		Pool:      pool,
		Auth:      authSvc,
		Library:   libSvc,
		Hardcover: hcClient,
		QBit:      qbitClient,
		Log:       log,
	})
	if err != nil {
		return fmt.Errorf("create river client: %w", err)
	}
	if err := riverClient.Start(ctx); err != nil {
		return fmt.Errorf("start river client: %w", err)
	}
	log.Info("river background workers started")

	domCache := epub.NewDOMCache(32)
	kosyncHandler := kosync.NewHandler(pool, authSvc, log, func(hookCtx context.Context, user *model.User, bookID uuid.UUID, percentage float64) {
		if user == nil || !user.HardcoverConnected {
			return
		}
		if err := jobs.EnqueuePushHardcoverProgress(hookCtx, riverClient, user.ID, bookID, percentage); err != nil {
			log.Warn("enqueue push_hardcover_progress from kosync failed",
				"user_id", user.ID, "book_id", bookID, "error", err)
		}
	}, domCache)

	opdsHandler := opds.NewHandler(cfg, authSvc, libSvc, log)

	apiServer := api.NewServer(api.ServerParams{
		Config:    cfg,
		Pool:      pool,
		Auth:      authSvc,
		Library:   libSvc,
		Hardcover: hcClient,
		Prowlarr:  prowlarrClient,
		QBit:      qbitClient,
		River:     riverClient,
		KOSync:    kosyncHandler,
		OPDS:      opdsHandler,
		Log:       log,
	})

	httpServer := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           apiServer.Router(),
		ReadHeaderTimeout: 15 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		log.Info("spine HTTP server listening", "addr", cfg.ListenAddr, "public_base_url", cfg.PublicBaseURL)
		if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	var serveErr error
	select {
	case <-ctx.Done():
		log.Info("shutdown signal received")
	case err := <-errCh:
		serveErr = err
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	if err := httpServer.Shutdown(shutdownCtx); err != nil {
		log.Error("http server shutdown error", "error", err)
	}
	if err := riverClient.Stop(shutdownCtx); err != nil {
		log.Error("river client stop error", "error", err)
	}

	return serveErr
}

func newLogger() *slog.Logger {
	level := slog.LevelInfo
	switch strings.ToLower(strings.TrimSpace(os.Getenv("SPINE_LOG_LEVEL"))) {
	case "debug":
		level = slog.LevelDebug
	case "warn", "warning":
		level = slog.LevelWarn
	case "error":
		level = slog.LevelError
	}

	opts := &slog.HandlerOptions{Level: level}
	if strings.EqualFold(strings.TrimSpace(os.Getenv("SPINE_LOG_FORMAT")), "json") {
		return slog.New(slog.NewJSONHandler(os.Stdout, opts))
	}
	return slog.New(slog.NewTextHandler(os.Stdout, opts))
}
