package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"path/filepath"
	"time"

	"github.com/fynhq/windwatch/internal/checker"
	"github.com/fynhq/windwatch/internal/config"
	"github.com/fynhq/windwatch/internal/i18n"
	"github.com/fynhq/windwatch/internal/notify"
	"github.com/fynhq/windwatch/internal/scheduler"
	"github.com/fynhq/windwatch/internal/secret"
	"github.com/fynhq/windwatch/internal/store"
	"github.com/fynhq/windwatch/internal/version"
	"github.com/fynhq/windwatch/internal/web"
)

type App struct {
	cfg       config.Config
	log       *slog.Logger
	store     *store.Store
	scheduler *scheduler.Scheduler
	notifier  *notify.Service
	server    *http.Server
}

func New(cfg config.Config, logger *slog.Logger) (*App, error) {
	if logger == nil {
		logger = slog.Default()
	}

	dbPath := filepath.Join(cfg.DataDir, "windwatch.db")
	st, err := store.Open(dbPath)
	if err != nil {
		return nil, fmt.Errorf("open store: %w", err)
	}
	closeOnError := true
	defer func() {
		if closeOnError {
			_ = st.Close()
		}
	}()

	if err := st.Migrate(context.Background()); err != nil {
		return nil, fmt.Errorf("migrate database: %w", err)
	}
	startupNow := time.Now().UTC()
	if err := st.PrunePublicStatusMonitorIDs(context.Background(), startupNow); err != nil {
		logger.Warn("prune public status monitor ids", "error", err)
	}

	catalogs, err := i18n.Load()
	if err != nil {
		return nil, fmt.Errorf("load translations: %w", err)
	}
	key, keyCreated, err := secret.LoadOrCreateKeyWithStatus(filepath.Join(cfg.DataDir, "secret.key"))
	if err != nil {
		return nil, fmt.Errorf("load secret key: %w", err)
	}
	if keyCreated {
		if hasAdmin, lookupErr := st.HasAdmin(context.Background()); lookupErr != nil {
			logger.Warn("check existing accounts after creating secret key", "error", lookupErr)
		} else if hasAdmin {
			logger.Warn("secret key was missing and has been recreated; encrypted proxy passwords and notification secrets may no longer decrypt")
		}
	}
	cipher, err := secret.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("create secret cipher: %w", err)
	}
	st.SetCipher(cipher)
	if err := prepareSecretStorage(context.Background(), cfg.DataDir, key, st, logger); err != nil {
		return nil, fmt.Errorf("prepare secret storage: %w", err)
	}
	notificationService := notify.New(st, catalogs, logger)
	monitorScheduler := scheduler.NewWithDependencies(st, checker.NewRegistry(), notificationService, logger)
	webServer, err := web.New(st, catalogs, monitorScheduler, notificationService, cipher, cfg.TrustedProxies, logger, version.Version)
	if err != nil {
		return nil, fmt.Errorf("create web server: %w", err)
	}

	application := &App{
		cfg:       cfg,
		log:       logger,
		store:     st,
		scheduler: monitorScheduler,
		notifier:  notificationService,
		server: &http.Server{
			Addr:              cfg.Addr,
			Handler:           webServer.Handler(),
			ReadHeaderTimeout: 5 * time.Second,
			ReadTimeout:       30 * time.Second,
			WriteTimeout:      30 * time.Second,
			IdleTimeout:       60 * time.Second,
			MaxHeaderBytes:    64 << 10,
		},
	}
	closeOnError = false
	return application, nil
}

func prepareSecretStorage(ctx context.Context, dataDir string, key []byte, st *store.Store, logger *slog.Logger) error {
	markerPath := filepath.Join(dataDir, "secret.state")
	status, err := secret.ReadStorageMarker(markerPath, key)
	if err != nil {
		return err
	}
	switch status {
	case secret.StorageMarkerValid:
		return nil
	case secret.StorageMarkerMismatch:
		logger.Warn("secret storage marker does not match the current key; existing encrypted values may require re-entry")
		return secret.WriteStorageMarker(markerPath, key)
	}
	hasV3, err := st.HasV3Secrets(ctx)
	if err != nil {
		return err
	}
	if hasV3 {
		return errors.New("secret storage marker is missing for a database containing v3 secrets")
	}
	result, err := st.MigrateStoredSecrets(ctx, time.Now().UTC())
	if err != nil {
		return err
	}
	for _, warning := range result.Warnings {
		logger.Warn("stored secret was not migrated and must be re-entered", "error", warning)
	}
	if result.Migrated > 0 {
		logger.Info("migrated stored secrets to bound envelopes", "count", result.Migrated)
	}
	return secret.WriteStorageMarker(markerPath, key)
}

func (a *App) Run(ctx context.Context) error {
	defer func() { _ = a.store.Close() }()

	listener, err := net.Listen("tcp", a.cfg.Addr)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", a.cfg.Addr, err)
	}
	defer func() { _ = listener.Close() }()

	cleanupCtx, cancelCleanup := context.WithTimeout(ctx, 5*time.Second)
	if err := a.store.DeleteExpiredSessions(cleanupCtx, time.Now().UTC()); err != nil {
		a.log.Warn("clean expired sessions", "error", err)
	}
	cancelCleanup()

	schedulerCtx, cancelScheduler := context.WithCancel(ctx)
	notifyCtx, cancelNotify := context.WithCancel(ctx)
	a.notifier.Start(notifyCtx)
	if err := a.scheduler.Start(schedulerCtx); err != nil {
		cancelScheduler()
		cancelNotify()
		a.notifier.Wait()
		return fmt.Errorf("start scheduler: %w", err)
	}
	defer func() {
		cancelScheduler()
		a.scheduler.Wait()
		cancelNotify()
		a.notifier.Wait()
	}()

	a.log.Info("windwatch starting",
		"version", version.Version,
		"addr", listener.Addr().String(),
		"data_dir", a.cfg.DataDir,
	)

	serveErr := make(chan error, 1)
	go func() {
		serveErr <- a.server.Serve(listener)
	}()

	select {
	case err := <-serveErr:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return fmt.Errorf("serve http: %w", err)
	case <-ctx.Done():
		a.log.Info("shutting down")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := a.server.Shutdown(shutdownCtx); err != nil {
			a.log.Warn("http shutdown incomplete; forcing close", "error", err)
			_ = a.server.Close()
			if serveErrValue := <-serveErr; serveErrValue != nil {
				a.log.Debug("serve stopped after forced close", "error", serveErrValue)
			}
			return nil
		}
		err := <-serveErr
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			return fmt.Errorf("serve http: %w", err)
		}
		return nil
	}
}
