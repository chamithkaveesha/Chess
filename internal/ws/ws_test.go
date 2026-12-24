package ws

import (
	"context"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/redis/go-redis/v9"

	"github.com/chamithkaveesha/Chess/internal/auth"
	"github.com/chamithkaveesha/Chess/internal/store"
	"github.com/chamithkaveesha/Chess/internal/testenv"
)

func TestMain(m *testing.M) { os.Exit(testenv.Main(m)) }

type env struct {
	t      *testing.T
	hub    *Hub
	db     *store.DB
	live   *store.Live
	rdb    *redis.Client
	signer *auth.Signer
	srv    *httptest.Server
	users  map[string]store.User // by the short name used in the test
}

func newEnv(t *testing.T) *env { return newEnvWith(t, 5*time.Minute) }

func newEnvWith(t *testing.T, initial time.Duration) *env {
	t.Helper()
	db, live, rdb := testenv.Open(t)
	signer, err := auth.NewSigner(strings.Repeat("s", 32))
	if err != nil {
		t.Fatal(err)
	}
	e := &env{t: t, db: db, live: live, rdb: rdb, signer: signer, users: map[string]store.User{}}
	e.startServer(initial)
	t.Cleanup(e.stopServer)
	return e
}

func (e *env) startServer(initial time.Duration) {
	e.t.Helper()
	e.hub = NewHub(e.db, e.live, e.signer)
	e.hub.timeControls["5+0"] = initial
	if err := e.hub.Start(e.t.Context()); err != nil {
		e.t.Fatal(err)
	}
	e.srv = httptest.NewServer(e.hub)
}

func (e *env) stopServer() {
	e.hub.Close()
	e.srv.Close()
}

// user returns the user for a short name, creating them on first use.
func (e *env) user(name string) store.User {
	e.t.Helper()
	u, ok := e.users[name]
	if !ok {
		var err error
		if u, err = e.db.CreateUser(e.t.Context(), name+"-"+newUUID()); err != nil {
			e.t.Fatal(err)
		}
		e.users[name] = u
	}
	return u
}

type msg = map[string]any

type client struct {
	t    *testing.T
	conn *websocket.Conn
}

func (e *env) dial() *client {
	e.t.Helper()
	conn, _, err := websocket.Dial(e.t.Context(), e.srv.URL, nil)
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
	c.send(msg{"type": "hello", "token": e.signer.Sign(e.user(user).ID)})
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
	if opp := a["opponent"].(msg)["name"]; opp != e.user("bob").Name {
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
		m := c.want("game_over")
		if m["result"] != "0-1" || m["reason"] != "checkmate" {
			t.Fatalf("got %v, want 0-1 by checkmate", m)
		}
		wantRatings(t, m, 1184, 1216)
	}

	// Both players are free again, and the new ratings are stored.
	total := 0
	for _, name := range []string{"alice", "bob"} {
		_, welcome := e.login(name)
		r := welcome["user"].(msg)["rating"].(float64)
		if r != 1184 && r != 1216 {
			t.Errorf("%s has rating %v", name, r)
		}
		total += int(r)
	}
	if total != 2400 {
		t.Errorf("the ratings add up to %d, want 2400", total)
	}
	white.send(msg{"type": "create_game", "tc": "5+0"})
	white.want("created")

	if n := e.rdb.Exists(t.Context(), "game:"+id).Val(); n != 0 {
		t.Error("the finished game is still in Redis")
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
	e := newEnvWith(t, 200*time.Millisecond)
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
		if !e.hub.connected(e.user(user).ID) {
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
		{"deleted user", msg{"type": "hello", "token": e.signer.Sign(newUUID())}, "bad_token"},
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
	e := newEnv(t)
	c, _ := e.login("alice")
	time.Sleep(writeTimeout + 500*time.Millisecond)
	c.send(msg{"type": "create_game", "tc": "5+0"})
	c.want("created")
}

func wantRatings(t *testing.T, over msg, white, black float64) {
	t.Helper()
	r, ok := over["ratings"].(msg)
	if !ok {
		t.Fatalf("no ratings in %v", over)
	}
	if w, b := r["white"].(msg)["after"], r["black"].(msg)["after"]; w != white || b != black {
		t.Errorf("new ratings are %v and %v, want %v and %v", w, b, white, black)
	}
}

func TestMatchmaking(t *testing.T) {
	e := newEnv(t)
	alice, _ := e.login("alice")
	bob, _ := e.login("bob")

	alice.send(msg{"type": "find_game", "tc": "5+0"})
	alice.want("searching")
	alice.send(msg{"type": "cancel_find", "tc": "5+0"})
	alice.want("search_cancelled")

	// Alice has left, so Bob must wait.
	bob.send(msg{"type": "find_game", "tc": "5+0"})
	bob.want("searching")
	time.Sleep(700 * time.Millisecond) // more than one round of the matcher
	alice.send(msg{"type": "find_game", "tc": "5+0"})
	alice.want("searching")

	a, b := alice.want("matched"), bob.want("matched")
	if a["game_id"] != b["game_id"] || a["color"] == b["color"] {
		t.Fatalf("players were matched differently: %v and %v", a, b)
	}
	alice.want("state")
	bob.want("state")
	alice.send(msg{"type": "find_game", "tc": "5+0"})
	alice.wantError("already_playing")
}

func TestMatchmakingSkipsPlayersWhoLeft(t *testing.T) {
	e := newEnv(t)
	gone, _ := e.login("gone")
	gone.send(msg{"type": "find_game", "tc": "5+0"})
	gone.want("searching")
	_ = gone.conn.Close(websocket.StatusNormalClosure, "")
	e.waitOffline("gone")

	alice, _ := e.login("alice")
	alice.send(msg{"type": "find_game", "tc": "5+0"})
	alice.want("searching")
	time.Sleep(700 * time.Millisecond)
	bob, _ := e.login("bob")
	bob.send(msg{"type": "find_game", "tc": "5+0"})
	bob.want("searching")
	if m := alice.want("matched"); m["opponent"].(msg)["name"] != e.user("bob").Name {
		t.Errorf("alice was matched with %v, want bob", m["opponent"])
	}
}

func TestResign(t *testing.T) {
	e := newEnv(t)
	white, black, id := e.startGame()
	black.send(msg{"type": "resign", "game_id": id}) // out of turn is fine
	for _, c := range []*client{white, black} {
		m := c.want("game_over")
		if m["result"] != "1-0" || m["reason"] != "resign" {
			t.Fatalf("got %v, want 1-0 by resign", m)
		}
		wantRatings(t, m, 1216, 1184)
	}
	black.send(msg{"type": "resign", "game_id": id})
	black.wantError("game_over")
}

func TestStrangersCannotTouchAGame(t *testing.T) {
	e := newEnv(t)
	_, _, id := e.startGame()
	eve, _ := e.login("eve")
	eve.send(msg{"type": "resign", "game_id": id})
	eve.wantError("game_over")
	eve.send(msg{"type": "move", "game_id": id, "ply": 1, "uci": "e2e4"})
	eve.wantError("game_over")
}

func TestGameSurvivesARestart(t *testing.T) {
	e := newEnv(t)
	white, black, id := e.startGame()
	white.send(msg{"type": "move", "game_id": id, "ply": 1, "uci": "e2e4"})
	white.want("moved")
	black.want("moved")

	time.Sleep(300 * time.Millisecond) // Black is thinking
	e.stopServer()
	time.Sleep(500 * time.Millisecond) // nobody pays for the outage
	e.startServer(5 * time.Minute)

	players := map[string]*client{}
	for _, name := range []string{"alice", "bob"} {
		c, welcome := e.login(name)
		if welcome["game_id"] != id {
			t.Fatalf("%s: welcome has game %v, want %s", name, welcome["game_id"], id)
		}
		players[c.want("matched")["color"].(string)] = c
		m := c.want("state")
		if m["ply"] != float64(1) || m["turn"] != "black" {
			t.Errorf("unexpected state %v", m)
		}
		if used := 300_000 - m["black_ms"].(float64); used < 300 || used >= 800 {
			t.Errorf("Black was charged %v ms, want about 300", used)
		}
	}
	players["black"].send(msg{"type": "move", "game_id": id, "ply": 2, "uci": "e7e5"})
	players["white"].want("moved")
}

func TestBrokenRecordDoesNotLockPlayersOut(t *testing.T) {
	e := newEnv(t)
	_, _, id := e.startGame()
	e.stopServer()
	if err := e.rdb.HSet(t.Context(), "game:"+id, "moves", "e2e5").Err(); err != nil {
		t.Fatal(err)
	}
	e.startServer(5 * time.Minute)
	alice, welcome := e.login("alice")
	if welcome["game_id"] != nil {
		t.Errorf("welcome has game %v, want none", welcome["game_id"])
	}
	alice.send(msg{"type": "create_game", "tc": "5+0"})
	alice.want("created")
}
