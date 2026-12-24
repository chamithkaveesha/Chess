package ws

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/chamithkaveesha/Chess/internal/clock"
	"github.com/chamithkaveesha/Chess/internal/game"
	"github.com/chamithkaveesha/Chess/internal/metrics"
	"github.com/chamithkaveesha/Chess/internal/store"
)

const (
	moveTimeout    = time.Second // for saving and publishing a move; the game waits
	endSaveTimeout = 2 * time.Second
	endSaveTries   = 3
	commandBuffer  = 32
)

// liveGame is a game that this server owns.
type liveGame struct {
	hub   *Hub
	rec   store.LiveGame // as it was when we took the game
	actor *game.Actor
	in    chan command

	ctx  context.Context // cancelled when the hub closes or we lose the lease
	stop context.CancelFunc

	// unsaved is set while Redis has an older position than the actor. Used
	// only in the actor's goroutine.
	unsaved bool
}

func (h *Hub) newLiveGame(rec store.LiveGame) (*liveGame, error) {
	g := &liveGame{hub: h, rec: rec, in: make(chan command, commandBuffer)}
	var err error
	g.actor, err = game.Restore(game.Config{
		ID:          rec.ID,
		White:       game.Player{ID: rec.White.ID, Name: rec.White.Name},
		Black:       game.Player{ID: rec.Black.ID, Name: rec.Black.Name},
		TimeControl: rec.TimeControl,
		StartedAt:   rec.StartedAt,
	}, game.Saved{
		Moves: rec.Position.Moves, White: rec.Position.White, Black: rec.Position.Black,
	}, g.moved)
	if err != nil {
		return nil, err
	}
	g.ctx, g.stop = context.WithCancel(h.ctx)
	return g, nil
}

// run plays the game until it ends, the server stops or the lease is lost.
func (g *liveGame) run() {
	h, id := g.hub, g.rec.ID
	defer g.stop()

	channel := store.ChannelGame(id)
	subCtx, cancel := context.WithTimeout(g.ctx, ioTimeout)
	err := h.bus.Subscribe(subCtx, channel)
	cancel()
	if err != nil {
		slog.Error("game", "game_id", id, "err", err)
		// Nobody could play: save the clocks as they were.
		if err := h.savePosition(id, g.rec.Position); err != nil {
			slog.Error("save position", "game_id", id, "err", err)
		}
		g.remove()
		g.release()
		return
	}
	slog.Info("running game", "game_id", id, "ply", len(g.rec.Position.Moves))

	var serving sync.WaitGroup
	serving.Go(g.serve)
	final, res := g.actor.Run(g.ctx)
	g.stop()
	serving.Wait()

	ended := res != nil && g.finish(final, *res)
	if !ended {
		g.suspend(final)
	}
	h.bus.Unsubscribe(channel)
	g.remove()
	if !ended {
		g.release()
	}
}

func (g *liveGame) remove() {
	g.hub.mu.Lock()
	defer g.hub.mu.Unlock()
	delete(g.hub.games, g.rec.ID)
	metrics.ActiveGames.Dec()
}

// serve announces the game to both players and answers their commands.
func (g *liveGame) serve() {
	_ = g.actor.Sync(g.ctx, func(st game.State) {
		white, black := g.snapshot(g.rec.White.ID, st), g.snapshot(g.rec.Black.ID, st)
		white.NewOwner, black.NewOwner = true, true
		g.publish(white.to(g.rec.White.ID), black.to(g.rec.Black.ID))
	})
	for {
		select {
		case <-g.ctx.Done():
			return
		case c := <-g.in:
			g.answer(c)
		}
	}
}

// answer runs a command. An accepted move or resignation needs no answer of
// its own: the news go to both players.
func (g *liveGame) answer(c command) {
	var err error
	switch c.Kind {
	case "sync":
		err = game.ErrAlreadyPlayed // that is, only send the position
	case "move":
		err = g.actor.Move(g.ctx, c.UserID, c.Ply, c.UCI)
	case "resign":
		err = g.actor.Resign(g.ctx, c.UserID)
	}
	switch {
	case err == nil, g.ctx.Err() != nil, errors.Is(err, game.ErrGameOver):
		// If the game is over, game_over is on its way.
	case errors.Is(err, game.ErrAlreadyPlayed):
		// A repeated move: the player has missed the answer to the first one.
		_ = g.actor.Sync(g.ctx, func(st game.State) {
			if g.unsaved && !g.savePosition(st) {
				return // the player will ask again
			}
			g.reply(c, g.snapshot(c.UserID, st))
		})
	default:
		g.reply(c, newEnvelope(newErrorMessage(toClientError(err))))
	}
}

func (g *liveGame) reply(c command, e envelope) {
	e.Session, e.Seq = c.Session, c.Seq
	g.publish(e.to(c.UserID))
}

// moved is called by the actor after every move. It saves first: players only
// see moves that another server would know about.
func (g *liveGame) moved(uci string, s game.State) {
	slog.Debug("move", "game_id", g.rec.ID, "ply", s.Ply, "uci", uci)
	if !g.savePosition(s) {
		return // the player sends the move again, which saves again
	}
	e := newEnvelope(moved{Type: "moved", position: newPosition(g.rec.ID, s), UCI: uci})
	e.GameID, e.Ply = g.rec.ID, s.Ply
	g.publish(e.to(g.rec.White.ID), e.to(g.rec.Black.ID))
}

// savePosition reports whether Redis has the position now. If the game belongs
// to another server, it stops ours.
func (g *liveGame) savePosition(s game.State) bool {
	err := g.hub.savePosition(g.rec.ID, store.LivePosition{
		FEN: s.FEN, Moves: s.Moves, White: s.White, Black: s.Black,
	})
	g.unsaved = err != nil
	if errors.Is(err, store.ErrNotOwner) {
		slog.Warn("lost the game to another server", "game_id", g.rec.ID)
		g.stop()
	} else if err != nil {
		slog.Error("save position", "game_id", g.rec.ID, "ply", s.Ply, "err", err)
	}
	return err == nil
}

func (h *Hub) savePosition(gameID string, p store.LivePosition) error {
	ctx, cancel := context.WithTimeout(context.Background(), moveTimeout)
	defer cancel()
	return h.live.SavePosition(ctx, gameID, p)
}

func (g *liveGame) publish(msgs ...store.Message) {
	ctx, cancel := context.WithTimeout(context.Background(), moveTimeout)
	defer cancel()
	if err := g.hub.live.Publish(ctx, msgs...); err != nil {
		slog.Error("publish", "game_id", g.rec.ID, "err", err)
	}
}

// finish stores the result and tells the players. If it returns false, the
// game is not over yet: see suspend.
func (g *liveGame) finish(final game.State, res game.Result) bool {
	h, id := g.hub, g.rec.ID

	// A new lease period gives us time to finish. Without it, another server
	// may be running the game, and its result counts.
	owned := false
	if !g.retry("confirm the lease", func(ctx context.Context) error {
		lost, err := h.live.RenewGames(ctx, id)
		owned = len(lost) == 0
		return err
	}) || !owned {
		return false
	}

	var r store.Ratings
	if !g.retry("save the result", func(ctx context.Context) (err error) {
		r, err = h.db.FinishGame(ctx, store.FinishedGame{
			ID: id, WhiteID: g.rec.White.ID, BlackID: g.rec.Black.ID, TimeControl: g.rec.TimeControl,
			Result: res.Score, Reason: res.Reason, PGN: res.PGN,
			StartedAt: g.rec.StartedAt, EndedAt: res.EndedAt,
		})
		return err
	}) {
		return false
	}
	slog.Info("game finished", "game_id", id, "result", res.Score, "reason", res.Reason)

	// If this fails, the game comes back once more and FinishGame changes
	// nothing the second time.
	if !g.retry("end the game", func(ctx context.Context) error {
		return h.live.EndGame(ctx, id, g.rec.White.ID, g.rec.Black.ID)
	}) {
		return false
	}

	metrics.GamesFinished.WithLabelValues(res.Reason).Inc()

	e := newEnvelope(gameOver{
		Type: "game_over", position: newPosition(id, final), Result: res.Score, Reason: res.Reason,
		Ratings: ratingChanges{
			White: ratingChange{r.WhiteBefore, r.WhiteAfter},
			Black: ratingChange{r.BlackBefore, r.BlackAfter},
		},
	})
	e.GameID, e.Ply, e.Over = id, final.Ply, true
	g.publish(e.to(g.rec.White.ID), e.to(g.rec.Black.ID))
	return true
}

// suspend saves the game as it is now, clocks included, for whoever runs it
// next. A game that had ended on the board or on time ends there again.
func (g *liveGame) suspend(final game.State) {
	slog.Info("game suspended", "game_id", g.rec.ID, "ply", final.Ply)
	g.savePosition(final)
}

// release lets another server take the game right away.
func (g *liveGame) release() {
	ctx, cancel := context.WithTimeout(context.Background(), ioTimeout)
	defer cancel()
	if err := g.hub.live.ReleaseGame(ctx, g.rec.ID); err != nil {
		slog.Warn("release", "game_id", g.rec.ID, "err", err) // the lease runs out
		return
	}
	g.hub.offer(ctx, g.rec.ID)
}

// retry runs f until it works, a few times at most. It does not stop for a
// shutdown, which must not lose a result.
func (g *liveGame) retry(what string, f func(ctx context.Context) error) bool {
	for attempt := 1; ; attempt++ {
		ctx, cancel := context.WithTimeout(context.Background(), endSaveTimeout)
		err := f(ctx)
		cancel()
		if err == nil {
			return true
		}
		slog.Error("could not "+what, "game_id", g.rec.ID, "attempt", attempt, "err", err)
		if attempt == endSaveTries {
			return false
		}
		time.Sleep(time.Duration(attempt) * 500 * time.Millisecond)
	}
}

// snapshot is everything a player needs to show the game.
func (g *liveGame) snapshot(userID string, s game.State) envelope {
	side, opponent := clock.White, g.rec.Black
	if userID == g.rec.Black.ID {
		side, opponent = clock.Black, g.rec.White
	}
	e := newEnvelope(
		matched{
			Type: "matched", GameID: g.rec.ID, TC: g.rec.TimeControl,
			Color: colorName(side), Opponent: newUserInfo(opponent),
		},
		state{Type: "state", position: newPosition(g.rec.ID, s), Moves: s.Moves},
	)
	e.GameID, e.Ply = g.rec.ID, s.Ply
	return e
}
