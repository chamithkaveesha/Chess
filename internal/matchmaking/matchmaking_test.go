package matchmaking

import (
	"slices"
	"testing"
	"time"
)

func TestGap(t *testing.T) {
	tests := map[time.Duration]int{
		-time.Second:            100, // clocks can disagree
		0:                       100,
		4999 * time.Millisecond: 100,
		5 * time.Second:         150,
		10 * time.Second:        200,
		29 * time.Second:        350,
		30 * time.Second:        400,
		time.Hour:               400,
	}
	for waited, want := range tests {
		if got := Gap(waited); got != want {
			t.Errorf("Gap(%v) = %d, want %d", waited, got, want)
		}
	}
}

func TestPair(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	p := func(id string, rating int, waited time.Duration) Player {
		return Player{ID: id, Rating: rating, Joined: now.Add(-waited)}
	}
	tests := []struct {
		name    string
		players []Player
		want    []string
	}{
		{"nobody", nil, nil},
		{"alone", []Player{p("a", 1200, time.Hour)}, nil},
		{"at the limit", []Player{p("a", 1200, 1), p("b", 1300, 0)}, []string{"ab"}},
		{"just too far", []Player{p("a", 1200, 1), p("b", 1301, 0)}, nil},
		{"both waited", []Player{p("a", 1200, 11*time.Second), p("b", 1400, 10*time.Second)}, []string{"ab"}},
		{"only one waited", []Player{p("a", 1200, time.Minute), p("b", 1400, 0)}, nil},
		{"never beyond 400", []Player{p("a", 1200, time.Hour), p("b", 1601, time.Hour)}, nil},
		{
			"longest wait picks the closest",
			[]Player{p("c", 1210, 1*time.Second), p("b", 1280, 2*time.Second), p("a", 1200, 3*time.Second)},
			[]string{"ac"},
		},
		{
			"two pairs",
			[]Player{p("a", 1200, 4), p("b", 1800, 3), p("c", 1220, 2), p("d", 1790, 1)},
			[]string{"ac", "bd"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got []string
			for _, pair := range Pair(tt.players, now) {
				got = append(got, pair[0].ID+pair[1].ID)
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("got %v, want %v", got, tt.want)
			}
		})
	}
}
