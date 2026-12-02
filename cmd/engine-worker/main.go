// Command engine-worker takes jobs from the Redis engine:jobs list, asks a
// long-running Stockfish process for a move over UCI, and publishes the move
// on game:{id}:in as the bot player.
//
// For now it only connects to Redis and waits; the job loop arrives in week 5.
package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/chamithkaveesha/Chess/internal/config"
	"github.com/chamithkaveesha/Chess/internal/store"
)

func main() {
	if err := run(); err != nil {
		slog.Error("engine worker stopped", "err", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}

	log := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: cfg.LogLevel})).
		With("service", "engine-worker", "instance", cfg.InstanceID)
	slog.SetDefault(log)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	connectCtx, cancelConnect := context.WithTimeout(ctx, 10*time.Second)
	defer cancelConnect()

	rdb, err := store.OpenRedis(connectCtx, cfg.RedisURL)
	if err != nil {
		return err
	}
	defer func() { _ = rdb.Close() }()

	log.Info("engine worker ready; job loop not implemented yet")
	<-ctx.Done()
	log.Info("shutting down")
	return nil
}
