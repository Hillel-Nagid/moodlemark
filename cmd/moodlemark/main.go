// Command moodlemark is the attendance service: an email+password API over
// a SQLite store, with user-scoped Moodle connections, bounded session
// keep-alive, streamed attendance marking, and persistent attendance history.
package main

import (
	"context"
	"errors"
	"flag"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"moodlemark/internal/att"
	"moodlemark/internal/config"
	"moodlemark/internal/httpapi"
	"moodlemark/internal/moodle"
	"moodlemark/internal/sessions"
	"moodlemark/internal/store"
)

func main() {
	cfg := config.FromEnv()
	flag.StringVar(&cfg.Addr, "addr", cfg.Addr, "listen address")
	flag.StringVar(&cfg.DBPath, "db", cfg.DBPath, "sqlite database path")
	flag.StringVar(&cfg.KeyFile, "key-file", cfg.KeyFile, "master key file for credential encryption")
	flag.StringVar(&cfg.APKPath, "apk", cfg.APKPath, "path to Android APK file for download")
	flag.BoolVar(&cfg.AllowPrivateMoodles, "allow-private-moodles", cfg.AllowPrivateMoodles, "allow loopback/private Moodle URLs (dev/e2e only)")
	flag.Parse()

	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	slog.SetDefault(logger)

	st, err := store.Open(cfg.DBPath)
	if err != nil {
		slog.Error("open db", "err", err)
		os.Exit(1)
	}
	defer st.Close()

	key, err := store.LoadOrCreateKey(cfg.KeyFile)
	if err != nil {
		slog.Error("load key", "err", err)
		os.Exit(1)
	}

	client := moodle.NewClientWithConfig(moodle.ClientConfig{
		AllowPrivate: cfg.AllowPrivateMoodles,
	})
	mgr := sessions.NewManager(client, cfg.SessionFreshness, cfg.KeepAliveWindow, cfg.LoginTimeout)
	svc := att.New(cfg, st, key, mgr, client)

	bgCtx, stopBG := context.WithCancel(context.Background())
	defer stopBG()
	go mgr.StartKeepAlive(bgCtx)
	go pruneTokensLoop(bgCtx, st)

	api := httpapi.New(cfg, st, key, svc)
	srv := &http.Server{
		Addr:              cfg.Addr,
		Handler:           api,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
	}
	go func() {
		slog.Info("moodlemark listening", "addr", cfg.Addr, "version", cfg.Version)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("server error", "err", err)
			os.Exit(1)
		}
	}()

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	<-stop
	slog.Info("shutting down")
	stopBG()
	shctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = srv.Shutdown(shctx)
}

func pruneTokensLoop(ctx context.Context, st *store.Store) {
	_, _ = st.PruneExpiredTokens()
	_, _ = st.PruneExpiredShareInvites()
	t := time.NewTicker(1 * time.Hour)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if n, err := st.PruneExpiredTokens(); err == nil && n > 0 {
				slog.Info("pruned expired auth tokens", "count", n)
			}
			if n, err := st.PruneExpiredShareInvites(); err == nil && n > 0 {
				slog.Info("pruned expired share invites", "count", n)
			}
		}
	}
}
