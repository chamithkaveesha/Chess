package game

import (
	"context"
	"errors"
	"fmt"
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
	// ErrAlreadyPlayed means the move is for an earlier ply. This is normal when
	// a move is sent again because the answer got lost.
	ErrAlreadyPlayed = errors.New("that move was already played")
)

// Reasons a game can end.
const (
	ReasonCheckmate            = "checkmate"
	ReasonResign               = "resign"
	ReasonTimeout              = "timeout"
	ReasonStalemate            = "stalemate"
	ReasonInsufficientMaterial = "insufficient_material"
	ReasonThreefoldRepetition  = "threefold_repetition"
	ReasonFiftyMoveRule        = "fifty_move_rule"
)

// StartFEN is the position every game starts from.
const StartFEN = "rnbqkbnr/pppppppp/8/8/8/8/PPPPPPPP/RNBQKBNR w KQkq - 0 1"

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
	StartedAt   time.Time
	Unrated     bool // only for the PGN
}

// Saved is what it takes to continue a game: see Restore.
type Saved struct {
	Moves []string // UCI
	White time.Duration
	Black time.Duration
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
	Score   string // "1-0", "0-1" or "1/2-1/2"
	Reason  string
	PGN     string
	EndedAt time.Time
}

// Actor owns one game. All state is touched only by the goroutine in Run, so
// moves, timeouts and snapshots can never race.
type Actor struct {
	cfg    Config
	onMove func(uci string, s State)
	cmds   chan func()
	done   chan struct{}

	board        *chess.Game
	clock        clock.Clock
	white, black time.Duration // time left when Run starts
	result       *Result
}

// New prepares a game. Nothing happens until Run is called.
//
// onMove is called after every accepted move, from the actor's goroutine and in
// order. The game waits for it, so it must be quick, and it must not call back
// into the actor.
func New(cfg Config, onMove func(uci string, s State)) *Actor {
	return &Actor{
		cfg:    cfg,
		onMove: onMove,
		cmds:   make(chan func()),
		done:   make(chan struct{}),
		board:  chess.NewGame(),
		white:  cfg.Initial,
		black:  cfg.Initial,
	}
}

// Restore prepares a saved game. The clocks do not run until Run is called, so
// nobody is charged for the time in between.
func Restore(cfg Config, saved Saved, onMove func(uci string, s State)) (*Actor, error) {
	a := New(cfg, onMove)
	a.white, a.black = saved.White, saved.Black
	for i, uci := range saved.Moves {
		if err := a.play(uci); err != nil {
			return nil, fmt.Errorf("restore game %s: move %d (%s): %w", cfg.ID, i+1, uci, err)
		}
	}
	return a, nil
}

// Run starts the clock of the side to move and plays the game until it ends or
// ctx is cancelled. It returns the last position; the result is nil if the game
// did not finish.
func (a *Actor) Run(ctx context.Context) (State, *Result) {
	defer close(a.done)

	now := time.Now()
	a.clock = clock.Resume(a.white, a.black, a.turn(), now)
	a.finishIfDecided(now) // a restored game may already be over

	flag := time.NewTimer(a.clock.Left(a.turn(), now))
	defer flag.Stop()

	for a.result == nil {
		select {
		case <-ctx.Done():
			return a.state(time.Now()), nil
		case cmd := <-a.cmds:
			cmd()
		case <-flag.C:
			if now := time.Now(); a.clock.Flagged(now) {
				a.timeout(now)
			}
		}
		flag.Reset(a.clock.Left(a.turn(), time.Now()))
	}
	return a.state(a.result.EndedAt), a.result
}

// Move plays a move for a player. ply is the number of the half-move being
// made, starting at 1. A move for a ply that was already played changes nothing
// and gives ErrAlreadyPlayed, so it is safe to send a move twice.
func (a *Actor) Move(ctx context.Context, playerID string, ply int, uci string) error {
	var moveErr error
	if err := a.do(ctx, func() { moveErr = a.move(playerID, ply, uci) }); err != nil {
		return err
	}
	return moveErr
}

// Resign ends the game: the player loses.
func (a *Actor) Resign(ctx context.Context, playerID string) error {
	var resignErr error
	if err := a.do(ctx, func() { resignErr = a.resign(playerID) }); err != nil {
		return err
	}
	return resignErr
}

// Sync calls f with a snapshot from the actor's goroutine, so f is ordered
// with the onMove calls and follows the same rules.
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
	side, err := a.side(playerID)
	if err != nil {
		return err
	}

	played := len(a.board.Moves())
	switch {
	case ply <= played:
		return ErrAlreadyPlayed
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

	if err := a.play(uci); err != nil {
		return err
	}
	a.clock.Press(now)
	a.onMove(uci, a.state(now))
	a.finishIfDecided(now)
	return nil
}

// play makes a move on the board and applies the draw rules.
func (a *Actor) play(uci string) error {
	m, err := chess.UCINotation{}.Decode(a.board.Position(), uci)
	if err != nil {
		return ErrIllegalMove
	}
	if err := a.board.Move(m); err != nil {
		return ErrIllegalMove
	}
	a.claimDraw()
	return nil
}

func (a *Actor) resign(playerID string) error {
	now := time.Now()
	side, err := a.side(playerID)
	if err != nil {
		return err
	}
	if a.clock.Flagged(now) {
		a.timeout(now)
		return nil
	}
	loser := chess.White
	if side == clock.Black {
		loser = chess.Black
	}
	a.board.Resign(loser)
	a.finish(now, ReasonResign)
	return nil
}

func (a *Actor) side(playerID string) (clock.Side, error) {
	switch playerID {
	case a.cfg.White.ID:
		return clock.White, nil
	case a.cfg.Black.ID:
		return clock.Black, nil
	}
	return 0, ErrNotAPlayer
}

func (a *Actor) finishIfDecided(now time.Time) {
	if a.board.Outcome() != chess.NoOutcome {
		a.finish(now, reasons[a.board.Method()])
	}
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
	event := "Rated game"
	if a.cfg.Unrated {
		event = "Casual game"
	}
	for _, tag := range [][2]string{
		{"Event", event},
		{"Date", a.cfg.StartedAt.UTC().Format("2006.01.02")},
		{"White", a.cfg.White.Name},
		{"Black", a.cfg.Black.Name},
		{"Result", score},
		{"TimeControl", a.cfg.TimeControl},
		{"Termination", reason},
	} {
		a.board.AddTagPair(tag[0], tag[1])
	}
	a.result = &Result{
		Score:   score,
		Reason:  reason,
		PGN:     a.board.String(),
		EndedAt: now,
	}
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
