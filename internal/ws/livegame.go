package ws

import (
	"context"
	"log/slog"
	"time"

	"github.com/chamithkaveesha/Chess/internal/clock"
	"github.com/chamithkaveesha/Chess/internal/game"
	"github.com/chamithkaveesha/Chess/internal/store"
)

const (
	moveSaveTimeout = time.Second     // the game waits for this
	endSaveTimeout  = 2 * time.Second // per attempt
	endSaveAttempts = 3
)

// liveGame is a game running in this process.
type liveGame struct {
	hub   *Hub
	rec   store.LiveGame // as it was when the game was started or resumed
	actor *game.Actor
}

func (h *Hub) newLiveGame(rec store.LiveGame) (*liveGame, error) {
	g := &liveGame{hub: h, rec: rec}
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
	return g, err
}

// run plays the game, saves the result and tells the players.
func (g *liveGame) run() {
	h, id := g.hub, g.rec.ID
	final, res := g.actor.Run(h.ctx)
	if res == nil {
		// Shutting down. Save the clocks as they are now for the next start.
		g.savePosition(final)
		slog.Info("game suspended", "game_id", id)
		return
	}
	slog.Info("game finished", "game_id", id, "result", res.Score, "reason", res.Reason)

	msg := gameOver{Type: "game_over", position: newPosition(id, final), Result: res.Score, Reason: res.Reason}
	saved := g.retry("save the result", func(ctx context.Context) error {
		r, err := h.db.FinishGame(ctx, store.FinishedGame{
			ID: id, WhiteID: g.rec.White.ID, BlackID: g.rec.Black.ID, TimeControl: g.rec.TimeControl,
			Result: res.Score, Reason: res.Reason, PGN: res.PGN,
			StartedAt: g.rec.StartedAt, EndedAt: res.EndedAt,
		})
		if err != nil {
			return err
		}
		msg.Ratings = &ratingChanges{
			White: ratingChange{r.WhiteBefore, r.WhiteAfter},
			Black: ratingChange{r.BlackBefore, r.BlackAfter},
		}
		return nil
	})
	if !saved {
		slog.Error("game result lost", "game_id", id, "result", res.Score, "pgn", res.PGN)
	}
	g.retry("end the game", func(ctx context.Context) error {
		return h.live.EndGame(ctx, id, g.rec.White.ID, g.rec.Black.ID)
	})

	// In one step, so a session that attaches sees either the message or no game.
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.games, id)
	h.sendTo(g.rec.White.ID, msg)
	h.sendTo(g.rec.Black.ID, msg)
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
		if attempt == endSaveAttempts {
			return false
		}
		time.Sleep(time.Duration(attempt) * 500 * time.Millisecond)
	}
}

// moved is called by the actor after every move. It saves first: players only
// see moves that would survive a restart.
func (g *liveGame) moved(uci string, s game.State) {
	slog.Debug("move", "game_id", g.rec.ID, "ply", s.Ply, "uci", uci)
	g.savePosition(s)
	g.broadcast(moved{Type: "moved", position: newPosition(g.rec.ID, s), UCI: uci})
}

// savePosition only logs a failure: the game goes on in memory, and the next
// move saves the full position again.
func (g *liveGame) savePosition(s game.State) {
	ctx, cancel := context.WithTimeout(context.Background(), moveSaveTimeout)
	defer cancel()
	err := g.hub.live.SavePosition(ctx, g.rec.ID, store.LivePosition{
		FEN: s.FEN, Moves: s.Moves, White: s.White, Black: s.Black, At: time.Now(),
	})
	if err != nil {
		slog.Error("could not save the position", "game_id", g.rec.ID, "ply", s.Ply, "err", err)
	}
}

func (g *liveGame) broadcast(msg any) {
	g.hub.mu.Lock()
	defer g.hub.mu.Unlock()
	g.hub.sendTo(g.rec.White.ID, msg)
	g.hub.sendTo(g.rec.Black.ID, msg)
}

func (g *liveGame) matchedFor(userID string) matched {
	side, opponent := clock.White, g.rec.Black
	if userID == g.rec.Black.ID {
		side, opponent = clock.Black, g.rec.White
	}
	return matched{
		Type: "matched", GameID: g.rec.ID, TC: g.rec.TimeControl,
		Color: colorName(side), Opponent: newUserInfo(opponent),
	}
}

func (g *liveGame) state(s game.State) state {
	return state{Type: "state", position: newPosition(g.rec.ID, s), Moves: s.Moves}
}
