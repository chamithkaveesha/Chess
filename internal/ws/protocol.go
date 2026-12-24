package ws

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/chamithkaveesha/Chess/internal/bot"
	"github.com/chamithkaveesha/Chess/internal/clock"
	"github.com/chamithkaveesha/Chess/internal/game"
	"github.com/chamithkaveesha/Chess/internal/store"
)

// clientMessage holds the fields of every client message; Type says which
// ones are set.
type clientMessage struct {
	Type   string `json:"type"`
	Token  string `json:"token"`   // hello
	TC     string `json:"tc"`      // find_game, cancel_find, create_game, play_computer; e.g. "5+0"
	Level  string `json:"level"`   // play_computer: easy, medium or hard
	GameID string `json:"game_id"` // join_game, move, resign
	Ply    int    `json:"ply"`     // move: number of the half-move, from 1
	UCI    string `json:"uci"`     // move, e.g. "e2e4" or "e7e8q"
}

// Error codes sent to clients.
const (
	codeBadMessage     = "bad_message"
	codeBadToken       = "bad_token"
	codeInternal       = "internal"
	codeAlreadyPlaying = "already_playing"
	codeGameNotFound   = "game_not_found"
	codeOpponentAway   = "opponent_away"
	codeComputerAway   = "computer_away"
	codeIllegalMove    = "illegal_move"
	codeNotYourTurn    = "not_your_turn"
	codeWrongPly       = "wrong_ply"
	codeGameOver       = "game_over"
)

type errorMessage struct {
	Type    string `json:"type"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

// clientError is an error whose text the player may see.
type clientError struct{ code, message string }

func (e clientError) Error() string { return e.message }

// toClientError hides the details of errors that are not the player's doing.
func toClientError(err error) clientError {
	if ce, ok := errors.AsType[clientError](err); ok {
		return ce
	}
	switch {
	case errors.Is(err, store.ErrPlaying):
		return clientError{codeAlreadyPlaying, "one of the players is already in a game"}
	case errors.Is(err, store.ErrNoInvite):
		return clientError{codeGameNotFound, "this game has already started or no longer exists"}
	case errors.Is(err, game.ErrIllegalMove):
		return clientError{codeIllegalMove, err.Error()}
	case errors.Is(err, game.ErrNotYourTurn):
		return clientError{codeNotYourTurn, err.Error()}
	case errors.Is(err, game.ErrWrongPly):
		return clientError{codeWrongPly, err.Error()}
	case errors.Is(err, game.ErrGameOver), errors.Is(err, game.ErrNotAPlayer):
		return clientError{codeGameOver, "you are not playing this game, or it is over"}
	}
	return clientError{codeInternal, "something went wrong, try again"}
}

func newErrorMessage(e clientError) errorMessage {
	return errorMessage{Type: "error", Code: e.code, Message: e.message}
}

type userInfo struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Rating int    `json:"rating"`
	// Computer means the rating says nothing, and that the game is unrated.
	Computer bool `json:"computer,omitempty"`
}

func newUserInfo(u store.User) userInfo {
	_, computer := bot.ByUserID(u.ID)
	return userInfo{ID: u.ID, Name: u.Name, Rating: u.Rating, Computer: computer}
}

// welcome answers hello. If GameID is set, matched and state follow.
type welcome struct {
	Type   string   `json:"type"`
	User   userInfo `json:"user"`
	GameID string   `json:"game_id,omitempty"`
}

// created tells a player their game is waiting for an opponent.
type created struct {
	Type   string `json:"type"`
	GameID string `json:"game_id"`
	TC     string `json:"tc"`
}

// searching confirms find_game; matched follows when there is an opponent.
type searching struct {
	Type string `json:"type"`
	TC   string `json:"tc"`
}

type searchCancelled struct {
	Type string `json:"type"`
}

type matched struct {
	Type     string   `json:"type"`
	GameID   string   `json:"game_id"`
	TC       string   `json:"tc"`
	Color    string   `json:"color"` // the receiving player's: "white" or "black"
	Opponent userInfo `json:"opponent"`
}

// position is the part that state, moved and game_over share. The clocks are
// correct at the moment the server sent them.
type position struct {
	GameID  string `json:"game_id"`
	FEN     string `json:"fen"`
	Ply     int    `json:"ply"`
	Turn    string `json:"turn"` // side to move
	WhiteMS int64  `json:"white_ms"`
	BlackMS int64  `json:"black_ms"`
}

func newPosition(gameID string, s game.State) position {
	return position{
		GameID:  gameID,
		FEN:     s.FEN,
		Ply:     s.Ply,
		Turn:    colorName(s.Turn),
		WhiteMS: s.White.Milliseconds(),
		BlackMS: s.Black.Milliseconds(),
	}
}

type state struct {
	Type string `json:"type"`
	position
	Moves []string `json:"moves"`
}

type moved struct {
	Type string `json:"type"`
	position
	UCI string `json:"uci"`
}

type gameOver struct {
	Type string `json:"type"`
	position
	Result  string         `json:"result"` // "1-0", "0-1" or "1/2-1/2"
	Reason  string         `json:"reason"`
	Ratings *ratingChanges `json:"ratings,omitempty"` // not for unrated games
}

type ratingChanges struct {
	White ratingChange `json:"white"`
	Black ratingChange `json:"black"`
}

type ratingChange struct {
	Before int `json:"before"`
	After  int `json:"after"`
}

func colorName(s clock.Side) string {
	if s == clock.Black {
		return "black"
	}
	return "white"
}

// command is what a player's server sends to the owner of the game.
type command struct {
	Kind    string `json:"kind"` // sync, move or resign
	GameID  string `json:"game_id"`
	UserID  string `json:"user_id"`
	Session string `json:"session"`
	Seq     int    `json:"seq"` // tells the commands of a session apart
	Ply     int    `json:"ply,omitempty"`
	UCI     string `json:"uci,omitempty"`
}

// ComputerMove is an engine worker's answer to a job. The owner of the game
// treats it like any other player's move.
func ComputerMove(j store.EngineJob, uci string) store.Message {
	return store.Message{Channel: store.ChannelGame(j.GameID), Payload: encode(command{
		Kind: "move", GameID: j.GameID, UserID: j.UserID, Ply: len(j.Moves) + 1, UCI: uci,
	})}
}

// envelope is what travels to a player's servers on the player's channel.
type envelope struct {
	Messages []json.RawMessage `json:"messages"` // for the client, in order

	// Set if this answers one session's command; only that session gets it.
	Session string `json:"session,omitempty"`
	Seq     int    `json:"seq,omitempty"`

	// Set for news about a game: they answer a move up to this ply, and
	// everything if the game is over.
	GameID string `json:"game_id,omitempty"`
	Ply    int    `json:"ply,omitempty"`
	Over   bool   `json:"over,omitempty"`

	// Set when a server has started to run the game. Commands that the former
	// owner did not answer must be sent again.
	NewOwner bool `json:"new_owner,omitempty"`
}

// answers reports whether the envelope means that c needs no retry.
func (e envelope) answers(c command) bool {
	if e.Session != "" {
		return e.Seq == c.Seq
	}
	return e.GameID == c.GameID && (e.Over || c.Kind == "move" && e.Ply >= c.Ply)
}

func newEnvelope(msgs ...any) envelope {
	var e envelope
	for _, m := range msgs {
		e.Messages = append(e.Messages, encode(m))
	}
	return e
}

// to addresses the envelope to a player.
func (e envelope) to(userID string) store.Message {
	return store.Message{Channel: store.ChannelUser(userID), Payload: encode(e)}
}

func encode(msg any) []byte {
	b, err := json.Marshal(msg)
	if err != nil {
		panic(fmt.Sprintf("ws: encode %T: %v", msg, err)) // only our own types get here
	}
	return b
}
