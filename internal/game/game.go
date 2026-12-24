package game

import (
	"context"
	"errors"
	"time"

	"github.com/notnil/chess"

	"github.com/chamithkaveesha/Chess/internal/clock"
)

// Errors a move can be rejected with.
var (
	ErrGameOver    = errors.New("the game is over")
	ErrNotAPlayer  = errors.New("you are not playing in this game")
	ErrNotYourTurn = errors.New("it is not your turn")
	ErrWrongPly    = errors.New("the move is for a later ply than the current position")
	ErrIllegalMove = errors.New("illegal move")
)

// Reasons a game can end.
const (
	ReasonCheckmate            = "checkmate"
	ReasonTimeout              = "timeout"
	ReasonStalemate            = "stalemate"
	ReasonInsufficientMaterial = "insufficient_material"
	ReasonThreefoldRepetition  = "threefold_repetition"
	ReasonFiftyMoveRule        = "fifty_move_rule"
)

// Player is one side of a game.
type Player struct {
	ID   string
	Name string
}

// Config describes a new game.
type Config struct {
	ID          string
	White       Player
	Black       Player
	TimeControl string        // as shown to players, e.g. "5+0"
	Initial     time.Duration // starting time for each side
}

// State is a full snapshot of a game.
type State struct {
	FEN   string
	Moves []string // UCI, e.g. "e2e4"
	Ply   int      // half-moves played so far
	Turn  clock.Side
	White time.Duration // time left
	Black time.Duration
}

// Result describes a finished game.
type Result struct {
	Score     string // "1-0", "0-1" or "1/2-1/2"
	Reason    string
	PGN       string
	StartedAt time.Time
	EndedAt   time.Time
}

// Listener receives what happens in a game. The calls come from the actor's
// goroutine in the order things happened, so they must not block and must not
// call back into the actor.
type Listener interface {
	Moved(uci string, s State)
	GameOver(s State, r Result)
}

// Actor owns one game. All state is touched only by the goroutine in Run, so
// moves, timeouts and snapshots can never race.
type Actor struct {
	cfg      Config
	listener Listener
	cmds     chan func()
	done     chan struct{}

	board     *chess.Game
	clock     clock.Clock
	startedAt time.Time
	result    *Result
}

// New prepares a game. Nothing happens until Run is called.
func New(cfg Config, l Listener) *Actor {
	return &Actor{
		cfg:      cfg,
		listener: l,
		cmds:     make(chan func()),
		done:     make(chan struct{}),
	}
}

// Run starts White's clock and plays the game until it ends or ctx is
// cancelled. The result is nil if the game did not finish.
func (a *Actor) Run(ctx context.Context) *Result {
	defer close(a.done)

	a.startedAt = time.Now()
	a.board = chess.NewGame()
	a.clock = clock.New(a.cfg.Initial, a.startedAt)

	flag := time.NewTimer(a.cfg.Initial)
	defer flag.Stop()

	for a.result == nil {
		select {
		case <-ctx.Done():
			return nil
		case cmd := <-a.cmds:
			cmd()
		case <-flag.C:
			if now := time.Now(); a.clock.Flagged(now) {
				a.timeout(now)
			}
		}
		flag.Reset(a.clock.Left(a.turn(), time.Now()))
	}
	return a.result
}

// Move plays a move for a player. ply is the number of the half-move being
// made, starting at 1. A move for a ply that was already played is ignored, so
// a client can safely send the same move twice.
func (a *Actor) Move(ctx context.Context, playerID string, ply int, uci string) error {
	var moveErr error
	if err := a.do(ctx, func() { moveErr = a.move(playerID, ply, uci) }); err != nil {
		return err
	}
	return moveErr
}

// Sync calls f with a snapshot from the actor's goroutine, so f is ordered
// with the Listener calls and follows the same rules.
func (a *Actor) Sync(ctx context.Context, f func(State)) error {
	return a.do(ctx, func() { f(a.state(time.Now())) })
}

// do runs f in the actor's goroutine and waits for it.
func (a *Actor) do(ctx context.Context, f func()) error {
	ran := make(chan struct{})
	select {
	case a.cmds <- func() { f(); close(ran) }:
		<-ran
		return nil
	case <-a.done:
		return ErrGameOver
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (a *Actor) move(playerID string, ply int, uci string) error {
	now := time.Now()

	var side clock.Side
	switch playerID {
	case a.cfg.White.ID:
		side = clock.White
	case a.cfg.Black.ID:
		side = clock.Black
	default:
		return ErrNotAPlayer
	}

	played := len(a.board.Moves())
	switch {
	case ply <= played:
		return nil
	case side != a.turn():
		return ErrNotYourTurn
	case ply != played+1:
		return ErrWrongPly
	}

	// The timer may be about to fire: a move after the flag fell never counts.
	if a.clock.Flagged(now) {
		a.timeout(now)
		return nil
	}

	m, err := chess.UCINotation{}.Decode(a.board.Position(), uci)
	if err != nil {
		return ErrIllegalMove
	}
	if err := a.board.Move(m); err != nil {
		return ErrIllegalMove
	}
	a.clock.Press(now)
	a.claimDraw()

	a.listener.Moved(m.String(), a.state(now))
	if a.board.Outcome() != chess.NoOutcome {
		a.finish(now, reasons[a.board.Method()])
	}
	return nil
}

// claimDraw ends the game on threefold repetition and the fifty-move rule.
// Over the board a player has to claim these; here the server always does.
func (a *Actor) claimDraw() {
	if a.board.Outcome() != chess.NoOutcome {
		return
	}
	for _, method := range a.board.EligibleDraws() {
		if method == chess.ThreefoldRepetition || method == chess.FiftyMoveRule {
			_ = a.board.Draw(method) // eligible, so it cannot fail
			return
		}
	}
}

// timeout ends the game because the side to move ran out of time. It is a
// draw if the opponent has only a king left and so could never give mate.
func (a *Actor) timeout(now time.Time) {
	loser := a.board.Position().Turn()
	if onlyKing(a.board.Position().Board(), loser.Other()) {
		_ = a.board.Draw(chess.DrawOffer) // sets the score; the reason is ours
	} else {
		a.board.Resign(loser)
	}
	a.finish(now, ReasonTimeout)
}

func (a *Actor) finish(now time.Time, reason string) {
	score := a.board.Outcome().String()
	for _, tag := range [][2]string{
		{"Event", "Casual game"},
		{"Date", a.startedAt.UTC().Format("2006.01.02")},
		{"White", a.cfg.White.Name},
		{"Black", a.cfg.Black.Name},
		{"Result", score},
		{"TimeControl", a.cfg.TimeControl},
		{"Termination", reason},
	} {
		a.board.AddTagPair(tag[0], tag[1])
	}
	a.result = &Result{
		Score:     score,
		Reason:    reason,
		PGN:       a.board.String(),
		StartedAt: a.startedAt,
		EndedAt:   now,
	}
	a.listener.GameOver(a.state(now), *a.result)
}

func (a *Actor) state(now time.Time) State {
	moves := a.board.Moves()
	uci := make([]string, len(moves))
	for i, m := range moves {
		uci[i] = m.String()
	}
	return State{
		FEN:   a.board.FEN(),
		Moves: uci,
		Ply:   len(moves),
		Turn:  a.turn(),
		White: a.clock.Left(clock.White, now),
		Black: a.clock.Left(clock.Black, now),
	}
}

func (a *Actor) turn() clock.Side {
	if a.board.Position().Turn() == chess.Black {
		return clock.Black
	}
	return clock.White
}

func onlyKing(b *chess.Board, c chess.Color) bool {
	for _, p := range b.SquareMap() {
		if p.Color() == c && p.Type() != chess.King {
			return false
		}
	}
	return true
}

var reasons = map[chess.Method]string{
	chess.Checkmate:            ReasonCheckmate,
	chess.Stalemate:            ReasonStalemate,
	chess.InsufficientMaterial: ReasonInsufficientMaterial,
	chess.ThreefoldRepetition:  ReasonThreefoldRepetition,
	chess.FiftyMoveRule:        ReasonFiftyMoveRule,
}
