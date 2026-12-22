// Command relay receives webhooks, stores them durably and forwards them to
// downstream services with retries.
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

	"github.com/zmghistas-hue/freelance-builds/webhook-relay/internal/api"
	"github.com/zmghistas-hue/freelance-builds/webhook-relay/internal/config"
	"github.com/zmghistas-hue/freelance-builds/webhook-relay/internal/dispatcher"
	"github.com/zmghistas-hue/freelance-builds/webhook-relay/internal/store"
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: logLevel()}))
	if err := run(log); err != nil {
		log.Error("fatal", "err", err)
		os.Exit(1)
	}
}

func run(log *slog.Logger) error {
	cfg, err := config.FromEnv()
	if err != nil {
		return err
	}
	st, err := store.Open(cfg.DBPath)
	if err != nil {
		return err
	}
	defer st.Close()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	disp := dispatcher.New(st, cfg, log)
	done := make(chan struct{})
	go func() { disp.Run(ctx); close(done) }()

	srv := &http.Server{
		Addr:              cfg.Addr,
		Handler:           (&api.Server{Store: st, Dispatch: disp, Routes: cfg.Routes, AdminToken: cfg.AdminToken, Log: log}).Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      15 * time.Second,
	}
	errc := make(chan error, 1)
	go func() {
		routes := make([]string, 0, len(cfg.Routes))
		for name := range cfg.Routes {
			routes = append(routes, name)
		}
		log.Info("listening", "addr", cfg.Addr, "routes", routes, "workers", cfg.Workers)
		if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
			errc <- err
		}
	}()

	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	log.Info("shutting down")
	shutCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	srv.Shutdown(shutCtx)
	<-done // let in-flight deliveries finish
	log.Info("stopped", "stats", disp.Stats.String())
	return nil
}

func logLevel() slog.Level {
	if os.Getenv("RELAY_DEBUG") != "" {
		return slog.LevelDebug
	}
	return slog.LevelInfo
}
