// Package engine is the UCI client for Stockfish, used by cmd/engine-worker.
//
// Per job: setoption name Skill Level value N, position fen ..., go movetime N,
// then read bestmove. Each worker keeps one Stockfish process alive.
package engine
