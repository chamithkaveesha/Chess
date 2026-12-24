// Command server runs the chess game server: HTTP API, player WebSockets,
// game owners, the matchmaker and the failover sweeper.
package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"github.com/chamithkaveesha/Chess/internal/auth"
	"github.com/chamithkaveesha/Chess/internal/config"
	"github.com/chamithkaveesha/Chess/internal/metrics"
	"github.com/chamithkaveesha/Chess/internal/store"
	"github.com/chamithkaveesha/Chess/internal/ws"
)

func main() {
	if err := run(); err != nil {
		slog.Error("server stopped", "err", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}

	log := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: cfg.LogLevel})).
		With("service", "server", "instance", cfg.InstanceID)
	slog.SetDefault(log)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	connectCtx, cancelConnect := context.WithTimeout(ctx, 10*time.Second)
	defer cancelConnect()

	db, err := store.OpenPostgres(connectCtx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer db.Close()

	rdb, err := store.OpenRedis(connectCtx, cfg.RedisURL)
	if err != nil {
		return err
	}
	defer func() { _ = rdb.Close() }()

	secret := cfg.AuthSecret
	if secret == "" {
		log.Warn("AUTH_SECRET is not set: guest accounts will stop working when the server restarts")
		secret = rand.Text() + rand.Text()
	}
	signer, err := auth.NewSigner(secret)
	if err != nil {
		return fmt.Errorf("AUTH_SECRET: %w", err)
	}

	users := store.NewDB(db)
	hub := ws.NewHub(users, store.NewLive(rdb), signer)
	defer hub.Close() // before db and rdb close: it still saves games
	if err := hub.Start(ctx); err != nil {
		return err
	}

	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/guest", auth.GuestHandler(users, signer))
	mux.Handle("GET /ws", hub)
	mux.HandleFunc("GET /healthz", healthz(db, rdb))
	mux.Handle("GET /metrics", metrics.Handler())

	srv := &http.Server{
		Addr:              cfg.HTTPAddr,
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
	}

	serveErr := make(chan error, 1)
	go func() {
		log.Info("listening", "addr", cfg.HTTPAddr)
		serveErr <- srv.ListenAndServe()
	}()

	select {
	case err := <-serveErr:
		return err
	case <-ctx.Done():
	}

	log.Info("shutting down")
	shutdownCtx, cancelShutdown := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancelShutdown()
	if err := srv.Shutdown(shutdownCtx); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// healthz is the Kubernetes readiness probe: the pod only takes traffic
// while it can reach both PostgreSQL and Redis.
func healthz(db *pgxpool.Pool, rdb *redis.Client) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()

		if err := db.Ping(ctx); err != nil {
			slog.Warn("healthz: postgres unreachable", "err", err)
			http.Error(w, "postgres unavailable", http.StatusServiceUnavailable)
			return
		}
		if err := rdb.Ping(ctx).Err(); err != nil {
			slog.Warn("healthz: redis unreachable", "err", err)
			http.Error(w, "redis unavailable", http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte("ok\n"))
	}
}
