package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/fengwk/chrome-hub/internal/auth"
	"github.com/fengwk/chrome-hub/internal/buildinfo"
	"github.com/fengwk/chrome-hub/internal/runtime"
	"github.com/fengwk/chrome-hub/internal/server"
	"github.com/fengwk/chrome-hub/internal/serverconfig"
	"github.com/fengwk/chrome-hub/internal/session"
	"github.com/fengwk/chrome-hub/internal/store"
	"github.com/fengwk/chrome-hub/internal/vnc"
	"github.com/fengwk/chrome-hub/internal/webui"
)

func main() {
	if len(os.Args) > 1 && (os.Args[1] == "--version" || os.Args[1] == "-V") {
		fmt.Println(buildinfo.Current().Format("chrome-hub-server"))
		return
	}

	cfg, err := serverconfig.Load(os.Getenv)
	if err != nil {
		fmt.Fprintf(os.Stderr, "configuration error: %v\n", err)
		os.Exit(2)
	}

	logger := newLogger(cfg.LogLevel)

	dbPath := filepath.Join(cfg.DataDir, "chrome-hub.db")
	db, err := store.Open(dbPath)
	if err != nil {
		logger.Error("failed to open sqlite store", "path", dbPath, "error", err)
		os.Exit(1)
	}
	defer func() {
		if closeErr := db.Close(); closeErr != nil {
			logger.Warn("close sqlite store returned error", "error", closeErr)
		}
	}()

	var sessMgr *session.Manager
	rtMgr := runtime.NewManager(
		cfg.DataDir,
		cfg.SocketDir,
		logger,
		runtime.WithScreenSize(cfg.ScreenWidth, cfg.ScreenHeight),
		runtime.WithProfileLoader(db.GetProfile),
		runtime.WithDefaultProxyResolver(func(ctx context.Context) string {
			val, err := db.GetSetting(ctx, store.SettingDefaultProxy)
			if err == nil {
				return strings.TrimSpace(val)
			}
			if !errors.Is(err, store.ErrNotFound) {
				logger.Warn("failed to read default_proxy setting", "error", err)
			}
			return cfg.DefaultProxy
		}),
		runtime.WithOnProfileReset(func(profileID string) {
			if sessMgr != nil {
				sessMgr.ResetProfile(profileID)
			}
		}),
	)

	sessMgr = session.NewManager(session.Config{
		DataDir:            cfg.DataDir,
		DefaultMaxSessions: cfg.DefaultMaxSessions,
		IdleTTL:            cfg.SessionIdleTTL,
		MaxOutputBytes:     cfg.MaxOutputBytes,
		QuotaBytes:         cfg.SessionQuotaBytes,
		ChromeUseBinary:    cfg.ChromeUseBinaryPath,
	}, rtMgr, db, logger)

	authenticator := auth.New(cfg.AdminKey, db)
	vncMgr := vnc.NewManager(rtMgr, cfg.AllowedOrigins, logger)
	srv := server.New(cfg, server.Deps{
		Auth:     authenticator,
		Store:    db,
		Runtime:  rtMgr,
		Sessions: sessMgr,
		VNC:      vncMgr,
		WebUI:    webui.Handler(),
	}, logger)
	httpServer := srv.NewHTTPServer()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// Auto-start all persisted enabled profiles on boot.
	autoStartProfiles(ctx, db, rtMgr, logger)

	errCh := make(chan error, 1)
	go func() {
		logger.Info("chrome-hub-server listening",
			"addr", cfg.ListenAddr,
			"data_dir", cfg.DataDir,
			"version", buildinfo.Version,
			"commit", buildinfo.Commit,
		)
		if serveErr := httpServer.ListenAndServe(); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			errCh <- serveErr
		}
		close(errCh)
	}()

	select {
	case serveErr := <-errCh:
		if serveErr != nil {
			logger.Error("server exited with error", "error", serveErr)
			shutdownAll(httpServer, sessMgr, rtMgr, logger)
			os.Exit(1)
		}
	case <-ctx.Done():
		logger.Info("shutdown signal received")
		shutdownAll(httpServer, sessMgr, rtMgr, logger)
		logger.Info("server stopped cleanly")
	}
}

func autoStartProfiles(ctx context.Context, db *store.Store, rtMgr *runtime.Manager, logger *slog.Logger) {
	profiles, err := db.ListProfiles(ctx)
	if err != nil {
		logger.Error("failed to list profiles on startup", "error", err)
		return
	}
	for _, p := range profiles {
		if !p.Enabled {
			continue
		}
		startCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		if _, err := rtMgr.Start(startCtx, p); err != nil {
			logger.Error("failed to auto-start profile", "browser", p.ID, "error", err)
		}
		cancel()
	}
}

func shutdownAll(httpServer *http.Server, sessMgr *session.Manager, rtMgr *runtime.Manager, logger *slog.Logger) {
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := httpServer.Shutdown(shutdownCtx); err != nil {
		logger.Warn("http server graceful shutdown error", "error", err)
	}
	sessMgr.Close()
	rtMgr.Shutdown(shutdownCtx)
}

func newLogger(levelStr string) *slog.Logger {
	var level slog.Level
	switch levelStr {
	case "debug":
		level = slog.LevelDebug
	case "warn":
		level = slog.LevelWarn
	case "error":
		level = slog.LevelError
	default:
		level = slog.LevelInfo
	}
	return slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: level}))
}
