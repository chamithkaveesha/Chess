package engine

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/notnil/chess"

	"github.com/chamithkaveesha/Chess/internal/bot"
)

// TestMain doubles as a fake engine, see fake.
func TestMain(m *testing.M) {
	if mode := os.Getenv("TEST_AS_ENGINE"); mode != "" {
		fakeEngine(mode)
		return
	}
	os.Exit(m.Run())
}

// fakeEngine answers with the commands it got as the "move".
func fakeEngine(mode string) {
	var got []string
	in := bufio.NewScanner(os.Stdin)
	for in.Scan() {
		switch line := in.Text(); {
		case line == "uci":
			if mode == "silent" {
				continue
			}
			fmt.Println("id name Fake\nuciok")
		case line == "isready":
			fmt.Println("readyok")
			got = nil
		case strings.HasPrefix(line, "go "):
			got = append(got, line)
			switch mode {
			case "hang":
			case "exit":
				return
			case "none":
				fmt.Println("bestmove (none)")
			default:
				fmt.Printf("info depth 1\nbestmove %s ponder e7e5\n", strings.ReplaceAll(strings.Join(got, "|"), " ", "_"))
			}
		default:
			got = append(got, line)
		}
	}
}

func fake(t *testing.T, mode string) *Engine {
	t.Helper()
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), "TEST_AS_ENGINE="+mode)
	e, err := start(cmd)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.Close)
	return e
}

func TestCommands(t *testing.T) {
	e := fake(t, "ok")
	got, err := e.BestMove(t.Context(), []string{"e2e4", "e7e5"},
		bot.Level{Skill: 3, Depth: 4, MoveTime: 50 * time.Millisecond})
	want := "setoption_name_Skill_Level_value_3|position_startpos_moves_e2e4_e7e5|go_movetime_50_depth_4"
	if err != nil || got != want {
		t.Errorf("got %s, %v; want %s", got, err, want)
	}
}

func TestFailures(t *testing.T) {
	for _, mode := range []string{"exit", "none"} {
		if move, err := fake(t, mode).BestMove(t.Context(), nil, bot.Level{}); err == nil {
			t.Errorf("%s: got move %s, want an error", mode, move)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if move, err := fake(t, "hang").BestMove(ctx, nil, bot.Level{}); err == nil {
		t.Errorf("hang: got move %s, want an error", move)
	}
	if _, err := Start("no-such-engine"); err == nil {
		t.Error("a missing engine was started")
	}
}

// The real Stockfish must accept our commands and play legal moves.
func TestStockfish(t *testing.T) {
	path, err := exec.LookPath("stockfish")
	if err != nil {
		t.Skip("Stockfish is not installed")
	}
	e, err := Start(path)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()

	g := chess.NewGame(chess.UseNotation(chess.UCINotation{}))
	var moves []string
	for i := 0; i < 20 && g.Outcome() == chess.NoOutcome; i++ {
		level, _ := bot.ByName([]string{"easy", "medium", "hard"}[i%3])
		move, err := e.BestMove(t.Context(), moves, level)
		if err != nil {
			t.Fatal(err)
		}
		if err := g.MoveStr(move); err != nil {
			t.Fatalf("after %v: %v", moves, err)
		}
		moves = append(moves, move)
	}

	hard, _ := bot.ByName("hard")
	move, err := e.BestMove(t.Context(), []string{"f2f3", "e7e5", "g2g4"}, hard)
	if err != nil || move != "d8h4" {
		t.Errorf("the hard level played %s, %v; want the checkmate d8h4", move, err)
	}
}
