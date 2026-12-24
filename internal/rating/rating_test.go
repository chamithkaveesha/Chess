package rating

import "testing"

func TestUpdate(t *testing.T) {
	tests := []struct {
		name         string
		a, b         int
		score        float64
		wantA, wantB int
	}{
		{"equal, win", 1200, 1200, Win, 1216, 1184},
		{"equal, draw", 1200, 1200, Draw, 1200, 1200},
		{"equal, loss", 1200, 1200, Loss, 1184, 1216},
		{"favourite wins", 1400, 1200, Win, 1408, 1192}, // expected 0.76
		{"favourite draws", 1400, 1200, Draw, 1392, 1208},
		{"favourite loses", 1400, 1200, Loss, 1376, 1224},
		{"huge gap, expected win", 2400, 1000, Win, 2400, 1000},
		{"huge gap, upset", 2400, 1000, Loss, 2368, 1032},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a, b := Update(tt.a, tt.b, tt.score)
			if a != tt.wantA || b != tt.wantB {
				t.Errorf("got %d and %d, want %d and %d", a, b, tt.wantA, tt.wantB)
			}
			// The result must not depend on who is listed first.
			if b2, a2 := Update(tt.b, tt.a, 1-tt.score); a2 != a || b2 != b {
				t.Errorf("swapped players: got %d and %d, want %d and %d", a2, b2, a, b)
			}
		})
	}
}
