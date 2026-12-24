// Package ws handles player WebSocket connections (github.com/coder/websocket)
// and defines the JSON protocol. Every message has a "type" field.
//
// Client to server: hello, find_game, cancel_find, create_game, join_game,
// move, resign.
// Server to client: welcome, searching, search_cancelled, created, matched,
// state, moved, game_over, error.
//
// find_game matches players by rating; create_game and join_game start a game
// from a shared link. Both kinds are rated.
//
// The client never decides legality or time.
package ws
