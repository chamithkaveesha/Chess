// Command engine-worker plays the computer's moves. It takes jobs from the
// Redis list engine:jobs, asks a long-running Stockfish process for a move and
// sends it to the owner of the game like any other player's move.
//
// If a worker dies with a job, the owner queues the job again.
package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/chamithkaveesha/Chess/internal/bot"
	"github.com/chamithkaveesha/Chess/internal/config"
	"github.com/chamithkaveesha/Chess/internal/engine"
	"github.com/chamithkaveesha/Chess/internal/store"
	"github.com/chamithkaveesha/Chess/internal/ws"
)

const (
	beatEvery      = 2 * time.Second
	pauseOnError   = time.Second
	publishTimeout = 2 * time.Second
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
	live := store.NewLive(rdb, cfg.InstanceID)

	// Fail at once if Stockfish is missing.
	e, err := engine.Start(cfg.EnginePath)
	if err != nil {
		return err
	}
	log.Info("engine worker ready")

	var beating sync.WaitGroup
	beating.Go(func() { beat(ctx, live) })
	defer beating.Wait()

	for ctx.Err() == nil {
		if e == nil {
			if e, err = engine.Start(cfg.EnginePath); err != nil {
				return err // whoever runs us starts us again
			}
		}
		if err := work(ctx, live, e); err != nil && ctx.Err() == nil {
			log.Error("engine job", "err", err)
			e.Close() // it may be the cause
			e = nil
			time.Sleep(pauseOnError)
		}
	}
	if e != nil {
		e.Close()
	}
	log.Info("shutting down")
	return nil
}

// work waits a moment for a job and does it. It finishes a job it has taken,
// even during a shutdown.
func work(ctx context.Context, live *store.Live, e *engine.Engine) error {
	job, ok, err := live.NextJob(ctx)
	if err != nil || !ok {
		return err
	}
	level, ok := bot.ByUserID(job.UserID)
	if !ok {
		slog.Error("job for an unknown level", "game_id", job.GameID, "user_id", job.UserID)
		return nil
	}
	start := time.Now()
	move, err := e.BestMove(context.Background(), job.Moves, level)
	if err != nil {
		return err
	}
	slog.Debug("computer move", "game_id", job.GameID, "ply", len(job.Moves)+1, "uci", move,
		"level", level.Name, "took_ms", time.Since(start).Milliseconds())

	pubCtx, cancel := context.WithTimeout(context.Background(), publishTimeout)
	defer cancel()
	return live.Publish(pubCtx, ws.ComputerMove(job, move))
}

func beat(ctx context.Context, live *store.Live) {
	tick := time.NewTicker(beatEvery)
	defer tick.Stop()
	for {
		if err := live.EngineBeat(ctx); err != nil && ctx.Err() == nil {
			slog.Warn("beat", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}
