// Package bot defines the computer's levels. Each level has an account of its
// own in the users table (see migrations), which can play any number of games
// at once.
package bot

import "time"

// Level is how well the computer plays.
type Level struct {
	Name   string // as clients send it
	UserID string

	// Limits for Stockfish.
	Skill    int // its "Skill Level", 0 to 20
	Depth    int // in half-moves; 0 means no limit
	MoveTime time.Duration
}

var levels = []Level{
	{Name: "easy", UserID: "00000000-0000-4000-8000-00000000b001", Skill: 0, Depth: 1, MoveTime: 100 * time.Millisecond},
	{Name: "medium", UserID: "00000000-0000-4000-8000-00000000b002", Skill: 5, Depth: 5, MoveTime: 200 * time.Millisecond},
	{Name: "hard", UserID: "00000000-0000-4000-8000-00000000b003", Skill: 20, MoveTime: 500 * time.Millisecond},
}

// ByName finds the level a client asks for.
func ByName(name string) (Level, bool) {
	return find(func(l Level) bool { return l.Name == name })
}

// ByUserID finds the level that plays as this user. For people it reports false.
func ByUserID(id string) (Level, bool) {
	return find(func(l Level) bool { return l.UserID == id })
}

func find(match func(Level) bool) (Level, bool) {
	for _, l := range levels {
		if match(l) {
			return l, true
		}
	}
	return Level{}, false
}
