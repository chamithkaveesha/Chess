// Package rating implements Elo with K = 32:
//
//	E_A  = 1 / (1 + 10^((R_B - R_A) / 400))
//	R_A' = R_A + K * (S_A - E_A)
//
// where S is 1 for a win, 0.5 for a draw and 0 for a loss.
//
// Rule: pure functions only, no Redis or network code.
package rating
