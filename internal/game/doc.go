// Package game is the game actor: it applies moves one at a time, rejects
// illegal ones (rules from github.com/notnil/chess), runs the clocks and the
// timeout timer, and decides results (checkmate, resign, timeout,
// stalemate, draw rules).
//
// Rule: this package must not import Redis, PostgreSQL or network code, so
// the core logic stays easy to unit test. Tests run in testing/synctest
// bubbles, where time.Now and timers use a fake clock.
package game
