// Command moodlemark is the attendance service: an email+password API over
// a SQLite store, with warm Moodle sessions and streamed attendance marking.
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

	client := moodle.NewClient()
	mgr := sessions.NewManager(client, cfg.SessionFreshness)
	svc := att.New(cfg, st, key, mgr, client)

	pingCtx, stopPing := context.WithCancel(context.Background())
	defer stopPing()
	go pinger(pingCtx, client, mgr, cfg.PingInterval)

	api := httpapi.New(cfg, st, key, svc)
	srv := &http.Server{
		Addr:              cfg.Addr,
		Handler:           api,
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		slog.Info("moodlemark listening", "addr", cfg.Addr)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("server error", "err", err)
			os.Exit(1)
		}
	}()

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	<-stop
	slog.Info("shutting down")
	stopPing()
	shctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = srv.Shutdown(shctx)
}

// pinger keeps one hot connection per active Moodle host so the critical
// link-open never pays TCP setup cost.
func pinger(ctx context.Context, client *moodle.Client, mgr *sessions.Manager, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			for _, host := range mgr.Hosts() {
				_ = client.Ping(ctx, host)
			}
		}
	}
}
