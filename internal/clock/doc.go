// Package clock holds the clock maths: each side's remaining milliseconds,
// elapsed = now - turn_started_at, flag detection, and (stretch) capped lag
// compensation.
//
// Rule: no Redis or network code, and no direct calls to time.Now(); take a
// time source so tests can use a fake clock.
package clock
