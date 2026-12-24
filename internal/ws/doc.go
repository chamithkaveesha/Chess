// Package ws handles player WebSocket connections (github.com/coder/websocket)
// and defines the JSON protocol. Every message has a "type" field.
//
// Client to server: hello, find_game, cancel_find, create_game, join_game,
// play_computer, move, resign.
// Server to client: welcome, searching, search_cancelled, created, matched,
// state, moved, game_over, error.
//
// find_game matches players by rating; create_game and join_game start a game
// from a shared link. Both kinds are rated. play_computer starts an unrated game
// against Stockfish.
//
// The client never decides legality or time.
//
// Any number of servers can share one Redis. A player may be connected to any
// of them, and each game is run by one, its owner:
//
//   - The player's server publishes a command on game:{id}:in and repeats it
//     every 2 s until there is an answer. Moves carry their ply, so repeating
//     them is safe.
//   - The owner applies it, saves the position and publishes the news on the
//     channel user:{id} of both players. Every server a player is connected to
//     subscribes to that channel. It carries everything meant for the player,
//     so messages about matching and about the game stay in order.
//   - A new game is announced on games:unowned. The server with the fewest games
//     takes its lease and becomes the owner. If that one does not react within
//     150 ms, any other may. All servers also look for games without an owner
//     every 2 s and announce them again, which spreads those of a server that is
//     gone over the others.
//   - The owner renews its lease and stamps a heartbeat in the game about every
//     3 s. After a crash, the side to move is charged up to the last heartbeat
//     and nobody for the outage. So a crash can give a player back up to 3 s,
//     but never cost them any time.
//   - When it is the computer's turn, the owner puts a job on the list
//     engine:jobs. An engine worker answers with a move command. Without an
//     answer the owner asks again after 3 s.
package ws
