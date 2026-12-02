// Package ws handles player WebSocket connections (github.com/coder/websocket)
// and defines the JSON protocol. Every message has a "type" field.
//
// Client to server: hello, find_game, cancel_find, move, resign, ping.
// Server to client: welcome, matched, state, moved, game_over, error.
//
// The client never decides legality or time.
package ws
