package ws

import (
	"context"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/chamithkaveesha/Chess/internal/auth"
	"github.com/chamithkaveesha/Chess/internal/store"
)

type fakeStore struct {
	mu    sync.Mutex
	saved []store.FinishedGame
}

func (f *fakeStore) GetUser(_ context.Context, id string) (store.User, error) {
	if id == "deleted" {
		return store.User{}, store.ErrNotFound
	}
	return store.User{ID: id, Name: "Name-" + id, Rating: 1200}, nil
}

func (f *fakeStore) SaveGame(_ context.Context, g store.FinishedGame) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.saved = append(f.saved, g)
	return nil
}

type env struct {
	t      *testing.T
	hub    *Hub
	store  *fakeStore
	signer *auth.Signer
	url    string
}

func newEnv(t *testing.T) *env {
	t.Helper()
	signer, err := auth.NewSigner(strings.Repeat("s", 32))
	if err != nil {
		t.Fatal(err)
	}
	st := &fakeStore{}
	hub := NewHub(st, signer)
	srv := httptest.NewServer(hub)
	t.Cleanup(func() {
		hub.Close()
		srv.Close()
	})
	return &env{t: t, hub: hub, store: st, signer: signer, url: srv.URL}
}

type msg = map[string]any

type client struct {
	t    *testing.T
	conn *websocket.Conn
}

func (e *env) dial() *client {
	e.t.Helper()
	conn, _, err := websocket.Dial(e.t.Context(), e.url, nil)
	if err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(func() { _ = conn.CloseNow() })
	return &client{t: e.t, conn: conn}
}

// login connects as a user and returns the welcome message.
func (e *env) login(user string) (*client, msg) {
	e.t.Helper()
	c := e.dial()
	c.send(msg{"type": "hello", "token": e.signer.Sign(user)})
	return c, c.want("welcome")
}

func (c *client) send(m msg) {
	c.t.Helper()
	if err := wsjson.Write(c.t.Context(), c.conn, m); err != nil {
		c.t.Fatal(err)
	}
}

// want reads the next message and fails unless it has the given type.
func (c *client) want(typ string) msg {
	c.t.Helper()
	ctx, cancel := context.WithTimeout(c.t.Context(), 5*time.Second)
	defer cancel()
	var m msg
	if err := wsjson.Read(ctx, c.conn, &m); err != nil {
		c.t.Fatalf("waiting for %s: %v", typ, err)
	}
	if m["type"] != typ {
		c.t.Fatalf("got %v, want type %s", m, typ)
	}
	return m
}

func (c *client) wantError(code string) {
	c.t.Helper()
	if m := c.want("error"); m["code"] != code {
		c.t.Fatalf("got error %v, want %s", m["code"], code)
	}
}

// startGame has alice invite bob, and returns the players by colour.
func (e *env) startGame() (white, black *client, id string) {
	e.t.Helper()
	alice, _ := e.login("alice")
	bob, _ := e.login("bob")
	alice.send(msg{"type": "create_game", "tc": "5+0"})
	id = alice.want("created")["game_id"].(string)
	bob.send(msg{"type": "join_game", "game_id": id})

	a, b := alice.want("matched"), bob.want("matched")
	if a["color"] == b["color"] {
		e.t.Fatalf("both players are %v", a["color"])
	}
	if opp := a["opponent"].(msg)["name"]; opp != "Name-bob" {
		e.t.Errorf("alice's opponent is %v", opp)
	}
	alice.want("state")
	bob.want("state")
	if a["color"] == "white" {
		return alice, bob, id
	}
	return bob, alice, id
}

func TestFullGame(t *testing.T) {
	e := newEnv(t)
	white, black, id := e.startGame()

	for i, uci := range []string{"f2f3", "e7e5", "g2g4", "d8h4"} {
		mover := white
		if i%2 == 1 {
			mover = black
		}
		mover.send(msg{"type": "move", "game_id": id, "ply": i + 1, "uci": uci})
		for _, c := range []*client{white, black} {
			if m := c.want("moved"); m["uci"] != uci || m["ply"] != float64(i+1) {
				t.Fatalf("got %v, want ply %d %s", m, i+1, uci)
			}
		}
	}
	for _, c := range []*client{white, black} {
		if m := c.want("game_over"); m["result"] != "0-1" || m["reason"] != "checkmate" {
			t.Fatalf("got %v, want 0-1 by checkmate", m)
		}
	}

	// Both players are free again.
	white.send(msg{"type": "create_game", "tc": "5+0"})
	white.want("created")

	e.hub.Close() // waits for the save
	if len(e.store.saved) != 1 {
		t.Fatalf("%d games saved, want 1", len(e.store.saved))
	}
	if g := e.store.saved[0]; g.ID != id || g.Result != "0-1" || !strings.Contains(g.PGN, "Qh4#") {
		t.Errorf("unexpected saved game %+v", g)
	}
}

func TestRejectedMovesReachOnlyTheSender(t *testing.T) {
	e := newEnv(t)
	white, black, id := e.startGame()

	white.send(msg{"type": "move", "game_id": id, "ply": 1, "uci": "e2e5"})
	white.wantError("illegal_move")
	black.send(msg{"type": "move", "game_id": id, "ply": 1, "uci": "e7e5"})
	black.wantError("not_your_turn")
	white.send(msg{"type": "move", "game_id": "other", "ply": 1, "uci": "e2e4"})
	white.wantError("game_over")

	white.send(msg{"type": "move", "game_id": id, "ply": 1, "uci": "e2e4"})
	white.want("moved")
	black.want("moved")
}

func TestTimeout(t *testing.T) {
	e := newEnv(t)
	e.hub.timeControls["5+0"] = 200 * time.Millisecond
	white, black, _ := e.startGame()
	for _, c := range []*client{white, black} {
		m := c.want("game_over")
		if m["result"] != "0-1" || m["reason"] != "timeout" || m["white_ms"] != float64(0) {
			t.Errorf("got %v, want 0-1 by timeout with no time left for White", m)
		}
	}
}

func TestReturningPlayerGetsTheGameBack(t *testing.T) {
	e := newEnv(t)
	white, black, id := e.startGame()
	white.send(msg{"type": "move", "game_id": id, "ply": 1, "uci": "e2e4"})
	white.want("moved")
	black.want("moved")

	_ = white.conn.CloseNow()
	again, welcome := e.login("alice")
	if welcome["game_id"] != id {
		t.Fatalf("welcome has game %v, want %s", welcome["game_id"], id)
	}
	again.want("matched")
	if m := again.want("state"); m["ply"] != float64(1) || m["moves"].([]any)[0] != "e2e4" {
		t.Errorf("unexpected state %v", m)
	}
}

func TestInvites(t *testing.T) {
	e := newEnv(t)
	alice, _ := e.login("alice")
	bob, _ := e.login("bob")

	alice.send(msg{"type": "create_game", "tc": "1+0"})
	alice.wantError("bad_message")

	alice.send(msg{"type": "create_game", "tc": "5+0"})
	first := alice.want("created")["game_id"]
	alice.send(msg{"type": "create_game", "tc": "5+0"})
	second := alice.want("created")["game_id"]

	bob.send(msg{"type": "join_game", "game_id": first})
	bob.wantError("game_not_found") // replaced by the second

	alice.send(msg{"type": "join_game", "game_id": second})
	if m := alice.want("created"); m["game_id"] != second { // still waiting
		t.Errorf("host got %v, want %v", m["game_id"], second)
	}

	_ = alice.conn.Close(websocket.StatusNormalClosure, "")
	e.waitOffline("alice")
	bob.send(msg{"type": "join_game", "game_id": second})
	bob.wantError("opponent_away")

	e.login("alice")
	bob.send(msg{"type": "join_game", "game_id": second})
	bob.want("matched")
	bob.want("state")
	bob.send(msg{"type": "create_game", "tc": "5+0"})
	bob.wantError("already_playing")
}

func (e *env) waitOffline(user string) {
	e.t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		e.hub.mu.Lock()
		n := len(e.hub.sessions[user])
		e.hub.mu.Unlock()
		if n == 0 {
			return
		}
	}
	e.t.Fatalf("%s is still connected", user)
}

func TestHelloIsRequired(t *testing.T) {
	e := newEnv(t)
	tests := []struct {
		name  string
		first msg
		code  string
	}{
		{"no hello", msg{"type": "create_game", "tc": "5+0"}, "bad_message"},
		{"forged token", msg{"type": "hello", "token": "alice.AAAA"}, "bad_token"},
		{"deleted user", msg{"type": "hello", "token": e.signer.Sign("deleted")}, "bad_token"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := e.dial()
			c.send(tt.first)
			c.wantError(tt.code)
			if _, _, err := c.conn.Read(t.Context()); websocket.CloseStatus(err) != websocket.StatusPolicyViolation {
				t.Errorf("connection was not closed: %v", err)
			}
		})
	}
}

func TestMalformedMessageKeepsTheConnection(t *testing.T) {
	e := newEnv(t)
	c, _ := e.login("alice")
	if err := c.conn.Write(t.Context(), websocket.MessageText, []byte("{oops")); err != nil {
		t.Fatal(err)
	}
	c.wantError("bad_message")
	c.send(msg{"type": "dance"})
	c.wantError("bad_message")
	c.send(msg{"type": "create_game", "tc": "5+0"})
	c.want("created")
}

// A player may think for longer than the write timeout. Messages sent after
// the pause must still arrive.
func TestQuietConnectionStaysUsable(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	c, _ := e.login("alice")
	time.Sleep(writeTimeout + 500*time.Millisecond)
	c.send(msg{"type": "create_game", "tc": "5+0"})
	c.want("created")
}
