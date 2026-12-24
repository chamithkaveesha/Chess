package clock

import (
	"testing"
	"time"
)

var start = time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

func at(d time.Duration) time.Time { return start.Add(d) }

func TestOnlySideToMoveIsCharged(t *testing.T) {
	c := New(5*time.Minute, start)

	if !c.Press(at(10 * time.Second)) { // White thinks for 10 s
		t.Fatal("White's press was refused")
	}
	if !c.Press(at(40 * time.Second)) { // Black thinks for 30 s
		t.Fatal("Black's press was refused")
	}

	now := at(45 * time.Second) // White is 5 s into the next turn
	if got, want := c.Left(White, now), 4*time.Minute+45*time.Second; got != want {
		t.Errorf("White has %v, want %v", got, want)
	}
	if got, want := c.Left(Black, now), 4*time.Minute+30*time.Second; got != want {
		t.Errorf("Black has %v, want %v", got, want)
	}
}

func TestFlag(t *testing.T) {
	tests := []struct {
		name    string
		elapsed time.Duration
		flagged bool
	}{
		{"just before", time.Minute - time.Millisecond, false},
		{"exactly at zero", time.Minute, true},
		{"after", time.Minute + time.Second, true},
		{"time went backwards", -time.Second, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := New(time.Minute, start)
			now := at(tt.elapsed)
			if got := c.Flagged(now); got != tt.flagged {
				t.Errorf("Flagged = %v, want %v", got, tt.flagged)
			}
			if got := c.Press(now); got == tt.flagged {
				t.Errorf("Press = %v, want %v", got, !tt.flagged)
			}
			if left := c.Left(White, now); left < 0 || left > time.Minute {
				t.Errorf("White has %v, outside 0 to 1m", left)
			}
		})
	}
}
