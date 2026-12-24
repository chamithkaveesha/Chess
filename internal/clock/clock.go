package clock

import "time"

// Side is the player a clock belongs to.
type Side int

const (
	White Side = iota
	Black
)

// Other returns the opponent's side.
func (s Side) Other() Side { return 1 - s }

// Clock is a chess clock. One side's time runs at a time, starting with
// White's. It never reads the time itself: every method takes now.
type Clock struct {
	left    [2]time.Duration // as of started
	turn    Side
	started time.Time // when the side to move began its turn
}

// New returns a clock with White's time already running.
func New(initial time.Duration, now time.Time) Clock {
	return Resume(initial, initial, White, now)
}

// Resume returns a clock with the given times left and turn's time running.
func Resume(white, black time.Duration, turn Side, now time.Time) Clock {
	return Clock{left: [2]time.Duration{white, black}, turn: turn, started: now}
}

// Left returns the side's remaining time, never below zero.
func (c Clock) Left(s Side, now time.Time) time.Duration {
	left := c.left[s]
	if s == c.turn {
		left -= max(0, now.Sub(c.started))
	}
	return max(0, left)
}

// Flagged reports whether the side to move has run out of time.
func (c Clock) Flagged(now time.Time) bool {
	return c.Left(c.turn, now) == 0
}

// Press ends the current turn: it charges the side to move for its elapsed
// time and starts the opponent's. If the side to move is already out of time,
// Press changes nothing and returns false.
func (c *Clock) Press(now time.Time) bool {
	if c.Flagged(now) {
		return false
	}
	c.left[c.turn] = c.Left(c.turn, now)
	c.turn = c.turn.Other()
	c.started = now
	return true
}
