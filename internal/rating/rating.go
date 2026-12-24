package rating

import "math"

const k = 32

// Scores for the first player.
const (
	Win  = 1.0
	Draw = 0.5
	Loss = 0.0
)

// Update returns both players' new ratings after a game in which a scored
// score. What one player gains, the other loses.
func Update(a, b int, score float64) (newA, newB int) {
	expected := 1 / (1 + math.Pow(10, float64(b-a)/400))
	delta := int(math.Round(k * (score - expected)))
	return a + delta, b - delta
}
