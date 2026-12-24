// Package ws handles player WebSocket connections (github.com/coder/websocket)
// and defines the JSON protocol. Every message has a "type" field.
//
// Client to server: hello, create_game, join_game, move.
// Server to client: welcome, created, matched, state, moved, game_over, error.
//
// create_game and join_game start a game from a shared link. Matchmaking
// (find_game, cancel_find) and resign arrive in week 2.
//
// The client never decides legality or time.
package ws
