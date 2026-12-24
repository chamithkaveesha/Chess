package engine

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"time"

	"github.com/chamithkaveesha/Chess/internal/bot"
)

const (
	startTimeout = 10 * time.Second
	overtime     = 2 * time.Second // on top of the time for a move
)

// Engine is a running chess engine. It works on one move at a time. After an
// error it is in an unknown state: close it and start another.
type Engine struct {
	cmd   *exec.Cmd
	in    io.WriteCloser
	lines chan string   // what the engine prints; closed when it exits
	quit  chan struct{} // closed by Close
}

// Start runs the engine at path and waits until it is ready.
func Start(path string) (*Engine, error) {
	return start(exec.Command(path))
}

func start(cmd *exec.Cmd) (*Engine, error) {
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("start engine: %w", err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("start engine: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start engine: %w", err)
	}
	e := &Engine{cmd: cmd, in: in, lines: make(chan string), quit: make(chan struct{})}
	go e.read(out)

	ctx, cancel := context.WithTimeout(context.Background(), startTimeout)
	defer cancel()
	if _, err := e.ask(ctx, "uciok", "uci"); err != nil {
		e.Close()
		return nil, fmt.Errorf("start engine: %w", err)
	}
	if _, err := e.ask(ctx, "readyok", "setoption name Threads value 1", "isready"); err != nil {
		e.Close()
		return nil, fmt.Errorf("start engine: %w", err)
	}
	return e, nil
}

func (e *Engine) read(out io.Reader) {
	defer close(e.lines)
	scanner := bufio.NewScanner(out)
	for scanner.Scan() {
		select {
		case e.lines <- scanner.Text():
		case <-e.quit:
			return
		}
	}
}

// Close ends the engine. It must be called once.
func (e *Engine) Close() {
	close(e.quit)
	_ = e.cmd.Process.Kill()
	_ = e.cmd.Wait()
}

// BestMove returns the engine's move, in UCI notation, after the given moves
// from the start of the game.
func (e *Engine) BestMove(ctx context.Context, moves []string, level bot.Level) (string, error) {
	position := "position startpos"
	if len(moves) > 0 {
		// All moves, not only the position: the engine must see repetitions.
		position += " moves " + strings.Join(moves, " ")
	}
	search := fmt.Sprintf("go movetime %d", level.MoveTime.Milliseconds())
	if level.Depth > 0 {
		search += fmt.Sprintf(" depth %d", level.Depth)
	}

	ctx, cancel := context.WithTimeout(ctx, level.MoveTime+overtime)
	defer cancel()
	answer, err := e.ask(ctx, "bestmove",
		fmt.Sprintf("setoption name Skill Level value %d", level.Skill), position, search)
	if err != nil {
		return "", fmt.Errorf("best move: %w", err)
	}
	fields := strings.Fields(answer) // "bestmove e2e4 ponder e7e5"
	if len(fields) < 2 || fields[1] == "(none)" {
		return "", fmt.Errorf("best move: the engine answered %q", answer)
	}
	return fields[1], nil
}

// ask sends commands and returns the first line that starts with the given word.
func (e *Engine) ask(ctx context.Context, word string, commands ...string) (string, error) {
	if _, err := io.WriteString(e.in, strings.Join(commands, "\n")+"\n"); err != nil {
		return "", err
	}
	for {
		select {
		case line, ok := <-e.lines:
			if !ok {
				return "", errors.New("the engine has exited")
			}
			if first, _, _ := strings.Cut(line, " "); first == word {
				return line, nil
			}
		case <-ctx.Done():
			return "", fmt.Errorf("waiting for %s: %w", word, ctx.Err())
		}
	}
}
