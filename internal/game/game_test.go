package game

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/notnil/chess"

	"github.com/chamithkaveesha/Chess/internal/clock"
)

type recorder struct {
	moves []string
	last  State
	over  *Result
}

func (r *recorder) Moved(uci string, s State) {
	r.moves = append(r.moves, uci)
	r.last = s
}

func (r *recorder) GameOver(s State, res Result) {
	r.last = s
	r.over = &res
}

// play runs f against a new 5-minute game on a fake clock.
func play(t *testing.T, f func(t *testing.T, a *Actor, r *recorder)) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		r := &recorder{}
		a := New(Config{
			ID:          "g",
			White:       Player{"w", "Alice"},
			Black:       Player{"b", "Bob"},
			TimeControl: "5+0",
			Initial:     5 * time.Minute,
		}, r)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go a.Run(ctx)
		synctest.Wait()
		f(t, a, r)
		synctest.Wait()
	})
}

// moves plays a space-separated list of UCI moves, starting after ply played.
func moves(t *testing.T, a *Actor, played int, list string) {
	t.Helper()
	for i, uci := range strings.Fields(list) {
		ply := played + i + 1
		player := "w"
		if ply%2 == 0 {
			player = "b"
		}
		if err := a.Move(t.Context(), player, ply, uci); err != nil {
			t.Fatalf("ply %d %s: %v", ply, uci, err)
		}
	}
}

func wantOver(t *testing.T, r *recorder, score, reason string) {
	t.Helper()
	synctest.Wait()
	if r.over == nil {
		t.Fatalf("game is still running, want %s by %s", score, reason)
	}
	if r.over.Score != score || r.over.Reason != reason {
		t.Fatalf("got %s by %s, want %s by %s", r.over.Score, r.over.Reason, score, reason)
	}
	if !strings.HasSuffix(r.over.PGN, score) {
		t.Errorf("PGN does not end with %s:\n%s", score, r.over.PGN)
	}
}

func TestResultsOnTheBoard(t *testing.T) {
	tests := []struct {
		name, moves, score, reason string
	}{
		{"checkmate", "f2f3 e7e5 g2g4 d8h4", "0-1", ReasonCheckmate},
		{
			"stalemate",
			"e2e3 a7a5 d1h5 a8a6 h5a5 h7h5 h2h4 a6h6 a5c7 f7f6 c7d7 e8f7 d7b7 d8d3 b7b8 d3h7 b8c8 f7g6 c8e6",
			"1/2-1/2", ReasonStalemate,
		},
		{"threefold repetition", "g1f3 g8f6 f3g1 f6g8 g1f3 g8f6 f3g1 f6g8", "1/2-1/2", ReasonThreefoldRepetition},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			play(t, func(t *testing.T, a *Actor, r *recorder) {
				moves(t, a, 0, tt.moves)
				wantOver(t, r, tt.score, tt.reason)
				if err := a.Move(t.Context(), "w", 99, "e2e4"); !errors.Is(err, ErrGameOver) {
					t.Errorf("move after the end: got %v, want ErrGameOver", err)
				}
			})
		})
	}
}

func TestDrawRulesFromPosition(t *testing.T) {
	tests := []struct {
		name, fen, uci, reason string
	}{
		{"fifty-move rule", "4k3/8/8/8/8/8/8/R3K3 w - - 99 80", "a1a2", ReasonFiftyMoveRule},
		{"insufficient material", "4k3/8/8/8/8/8/4p3/4K3 w - - 0 1", "e1e2", ReasonInsufficientMaterial},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			play(t, func(t *testing.T, a *Actor, r *recorder) {
				setPosition(t, a, tt.fen)
				moves(t, a, 0, tt.uci)
				wantOver(t, r, "1/2-1/2", tt.reason)
			})
		})
	}
}

func setPosition(t *testing.T, a *Actor, fen string) {
	t.Helper()
	pos, err := chess.FEN(fen)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.do(t.Context(), func() { a.board = chess.NewGame(pos) }); err != nil {
		t.Fatal(err)
	}
}

func TestRejectedMoves(t *testing.T) {
	tests := []struct {
		name   string
		player string
		ply    int
		uci    string
		want   error
	}{
		{"illegal move", "b", 2, "e7e4", ErrIllegalMove},
		{"opponent's piece", "b", 2, "d2d4", ErrIllegalMove},
		{"not a move", "b", 2, "hello", ErrIllegalMove},
		{"empty", "b", 2, "", ErrIllegalMove},
		{"out of turn", "w", 2, "d2d4", ErrNotYourTurn},
		{"future ply", "b", 4, "e7e5", ErrWrongPly},
		{"stranger", "x", 2, "e7e5", ErrNotAPlayer},
		{"repeat of a played move", "w", 1, "e2e4", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			play(t, func(t *testing.T, a *Actor, r *recorder) {
				moves(t, a, 0, "e2e4")
				if err := a.Move(t.Context(), tt.player, tt.ply, tt.uci); !errors.Is(err, tt.want) {
					t.Errorf("got %v, want %v", err, tt.want)
				}
				if len(r.moves) != 1 {
					t.Errorf("moves played: %v, want only e2e4", r.moves)
				}
			})
		})
	}
}

func TestSpecialMoves(t *testing.T) {
	play(t, func(t *testing.T, a *Actor, r *recorder) {
		// Castling, en passant and promotion to a knight.
		moves(t, a, 0, "g1f3 a7a6 g2g3 a6a5 f1g2 a5a4 e1g1 h7h6 b2b4 a4b3 h2h4 b3c2 h4h5 g7g5 h5g6 h6h5 g6f7 e8f7 f3g5 f7f6 d2d4 c2b1n")
		if want := "rnbq1bnr/1pppp3/5k2/6Np/3P4/6P1/P3PPB1/RnBQ1RK1 w - - 0 12"; r.last.FEN != want {
			t.Errorf("position is\n%s, want\n%s", r.last.FEN, want)
		}
	})
}

func TestClockChargesTheMover(t *testing.T) {
	play(t, func(t *testing.T, a *Actor, r *recorder) {
		time.Sleep(10 * time.Second)
		moves(t, a, 0, "e2e4")
		time.Sleep(30 * time.Second)
		moves(t, a, 1, "e7e5")
		if r.last.White != 290*time.Second || r.last.Black != 270*time.Second {
			t.Errorf("clocks are %v and %v, want 4m50s and 4m30s", r.last.White, r.last.Black)
		}
		if r.last.Turn != clock.White || r.last.Ply != 2 {
			t.Errorf("turn %v ply %d, want White to move after 2 plies", r.last.Turn, r.last.Ply)
		}
	})
}

func TestTimeoutWithoutAnyMessage(t *testing.T) {
	play(t, func(t *testing.T, a *Actor, r *recorder) {
		time.Sleep(time.Minute)
		moves(t, a, 0, "e2e4")

		time.Sleep(5*time.Minute - time.Millisecond)
		if err := a.Sync(t.Context(), func(State) {}); err != nil {
			t.Fatalf("Black's flag fell early: %v", err)
		}
		time.Sleep(time.Millisecond)
		wantOver(t, r, "1-0", ReasonTimeout)
		if r.last.Black != 0 || r.last.White != 4*time.Minute {
			t.Errorf("clocks are %v and %v, want 4m0s and 0s", r.last.White, r.last.Black)
		}
		if got := r.over.EndedAt.Sub(r.over.StartedAt); got != 6*time.Minute {
			t.Errorf("game lasted %v, want 6m0s", got)
		}
	})
}

func TestTimeoutAgainstLoneKingIsADraw(t *testing.T) {
	play(t, func(t *testing.T, a *Actor, r *recorder) {
		setPosition(t, a, "4k3/8/8/8/8/8/8/R3K3 w - - 0 1")
		time.Sleep(5 * time.Minute)
		wantOver(t, r, "1/2-1/2", ReasonTimeout)
	})
}

func TestCancelStopsWithoutAResult(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := &recorder{}
		a := New(Config{Initial: time.Minute}, r)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if res := a.Run(ctx); res != nil || r.over != nil {
			t.Errorf("got a result from a cancelled game: %+v", res)
		}
		if err := a.Sync(t.Context(), func(State) {}); !errors.Is(err, ErrGameOver) {
			t.Errorf("Sync after the end: got %v, want ErrGameOver", err)
		}
	})
}
