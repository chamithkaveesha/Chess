package matchmaking

import (
	"context"
	"log/slog"
	"slices"
	"time"
)

const (
	startGap   = 100
	gapStep    = 50
	stepEvery  = 5 * time.Second
	maxGap     = 400
	matchEvery = 500 * time.Millisecond
)

// Player is someone waiting for a game.
type Player struct {
	ID     string
	Rating int
	Joined time.Time
}

// Gap returns the rating difference a player accepts after waiting this long.
func Gap(waited time.Duration) int {
	steps := int(max(0, waited) / stepEvery)
	return min(maxGap, startGap+gapStep*steps)
}

// Pair matches players who both accept the rating difference. Whoever has
// waited longest chooses first and gets the closest rating available.
func Pair(players []Player, now time.Time) [][2]Player {
	waiting := slices.Clone(players)
	slices.SortStableFunc(waiting, func(a, b Player) int { return a.Joined.Compare(b.Joined) })

	var pairs [][2]Player
	paired := make([]bool, len(waiting))
	for i, p := range waiting {
		if paired[i] {
			continue
		}
		best, bestGap := -1, 0
		for j := i + 1; j < len(waiting); j++ {
			q := waiting[j]
			gap := max(p.Rating-q.Rating, q.Rating-p.Rating)
			// q joined later, so q's gap is never the wider one.
			if paired[j] || gap > Gap(now.Sub(q.Joined)) {
				continue
			}
			if best < 0 || gap < bestGap {
				best, bestGap = j, gap
			}
		}
		if best >= 0 {
			paired[i], paired[best] = true, true
			pairs = append(pairs, [2]Player{p, waiting[best]})
		}
	}
	return pairs
}

// Lobby is where the matcher finds players and starts their games.
type Lobby interface {
	Waiting(ctx context.Context) ([]Player, error)
	Start(ctx context.Context, a, b Player)
}

// Run pairs the lobby's players until ctx is cancelled.
func Run(ctx context.Context, lobby Lobby) {
	tick := time.NewTicker(matchEvery)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		players, err := lobby.Waiting(ctx)
		if err != nil {
			if ctx.Err() == nil {
				slog.Error("matchmaking: read the queue", "err", err)
			}
			continue
		}
		for _, pair := range Pair(players, time.Now()) {
			lobby.Start(ctx, pair[0], pair[1])
		}
	}
}
