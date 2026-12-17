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
	if err := st.EncryptLegacyWebhookURLs(context.Background()); err != nil {
		return nil, fmt.Errorf("encrypt legacy webhook URLs: %w", err)
	}
	notificationService := notify.New(st, cipher, catalogs, logger)
	monitorScheduler := scheduler.NewWithDependencies(st, checker.NewRegistry(), cipher, notificationService, logger)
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
