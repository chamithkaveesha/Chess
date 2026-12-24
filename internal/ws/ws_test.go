package ws

import (
	"context"
	"fmt"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/redis/go-redis/v9"

	"github.com/chamithkaveesha/Chess/internal/auth"
	"github.com/chamithkaveesha/Chess/internal/store"
	"github.com/chamithkaveesha/Chess/internal/testenv"
)

func TestMain(m *testing.M) { os.Exit(testenv.Main(m)) }

const testServers = 3

// env is three servers that share one PostgreSQL and one Redis. Every new
// connection goes to the next server, so two players are always on different
// ones.
type env struct {
	t       *testing.T
	db      *store.DB
	rdb     *redis.Client
	signer  *auth.Signer
	initial time.Duration
	servers []*server // nil for a stopped one
	next    int
	users   map[string]store.User // by the short name used in the test
}

type server struct {
	hub  *Hub
	rdb  *redis.Client // its own connection, so that it can be cut
	live *store.Live
	http *httptest.Server
}

func newEnv(t *testing.T) *env { return newEnvWith(t, 5*time.Minute) }

func newEnvWith(t *testing.T, initial time.Duration) *env {
	t.Helper()
	db, rdb := testenv.Open(t)
	signer, err := auth.NewSigner(strings.Repeat("s", 32))
	if err != nil {
		t.Fatal(err)
	}
	e := &env{
		t: t, db: db, rdb: rdb, signer: signer, initial: initial,
		servers: make([]*server, testServers), users: map[string]store.User{},
	}
	e.startAll()
	t.Cleanup(e.stopAll)
	return e
}

func (e *env) startAll() {
	for i := range e.servers {
		opts := *e.rdb.Options()
		rdb := redis.NewClient(&opts)
		live := store.NewLive(rdb, fmt.Sprintf("server-%d", i+1))
		live.OwnerTTL = 2 * time.Second
		hub := NewHub(e.db, live, e.signer)
		hub.timeControls["5+0"] = e.initial
		hub.Start()
		e.servers[i] = &server{hub: hub, rdb: rdb, live: live, http: httptest.NewServer(hub)}
	}
}

func (e *env) stopAll() {
	for i := range e.servers {
		e.stop(i)
	}
}

func (e *env) stop(i int) {
	if s := e.servers[i]; s != nil {
		s.hub.Close()
		s.http.Close()
		_ = s.rdb.Close()
		e.servers[i] = nil
	}
}

// crash stops a server that cannot reach Redis any more. So, as in a real
// crash, it neither saves nor releases its games.
func (e *env) crash(i int) {
	_ = e.servers[i].rdb.Close()
	e.stop(i)
}

// owner returns the index of the server that runs the game.
func (e *env) owner(gameID string) int {
	e.t.Helper()
	for range 500 {
		for i, s := range e.servers {
			if s == nil {
				continue
			}
			s.hub.mu.Lock()
			g := s.hub.games[gameID]
			s.hub.mu.Unlock()
			if g != nil {
				return i
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	e.t.Fatal("no server runs the game")
	return 0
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
	t      *testing.T
	conn   *websocket.Conn
	server int
}

func (e *env) dial() *client {
	e.t.Helper()
	for e.servers[e.next%testServers] == nil {
		e.next++
	}
	i := e.next % testServers
	e.next++
	conn, _, err := websocket.Dial(e.t.Context(), e.servers[i].http.URL, nil)
	if err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(func() { _ = conn.CloseNow() })
	return &client{t: e.t, conn: conn, server: i}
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

// until reads messages until one has the given type.
func (c *client) until(typ string) msg {
	c.t.Helper()
	ctx, cancel := context.WithTimeout(c.t.Context(), 15*time.Second)
	defer cancel()
	for {
		var m msg
		if err := wsjson.Read(ctx, c.conn, &m); err != nil {
			c.t.Fatalf("waiting for %s: %v", typ, err)
		}
		if m["type"] == typ {
			return m
		}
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
	live := store.NewLive(e.rdb, "test")
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if on, err := live.Online(e.t.Context(), e.user(user).ID); err == nil && !on {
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

func TestGameSurvivesARestartOfEverything(t *testing.T) {
	e := newEnv(t)
	white, black, id := e.startGame()
	white.send(msg{"type": "move", "game_id": id, "ply": 1, "uci": "e2e4"})
	white.want("moved")
	black.want("moved")

	time.Sleep(300 * time.Millisecond) // Black is thinking
	e.stopAll()
	time.Sleep(500 * time.Millisecond) // nobody pays for the outage
	e.startAll()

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
	players["white"].until("moved") // the new owner may have announced the game as well
}

func TestBrokenRecordDoesNotLockPlayersOut(t *testing.T) {
	e := newEnv(t)
	_, _, id := e.startGame()
	e.stopAll()
	if err := e.rdb.HSet(t.Context(), "game:"+id, "moves", "e2e5").Err(); err != nil {
		t.Fatal(err)
	}
	e.startAll()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if e.rdb.Exists(t.Context(), "game:"+id).Val() == 0 {
			break
		}
	}
	alice, welcome := e.login("alice")
	if welcome["game_id"] != nil {
		t.Errorf("welcome has game %v, want none", welcome["game_id"])
	}
	alice.send(msg{"type": "create_game", "tc": "5+0"})
	alice.want("created")
}

// play plays the moves from a ply on and checks that both players see each of
// them exactly once and in order.
func play(t *testing.T, white, black *client, id string, played int, moves ...string) {
	t.Helper()
	for i, uci := range moves {
		ply := played + i + 1
		mover := white
		if ply%2 == 0 {
			mover = black
		}
		mover.send(msg{"type": "move", "game_id": id, "ply": ply, "uci": uci})
		for _, c := range []*client{white, black} {
			if m := c.want("moved"); m["uci"] != uci || m["ply"] != float64(ply) {
				t.Fatalf("got %v, want ply %d %s", m, ply, uci)
			}
		}
	}
}

// resume waits until the players have the game back from a new owner. Whoever
// was on the stopped server connects again, to another one. It returns the first
// position the new owner sent to Black.
func (e *env) resume(id string, white, black *client, stopped int) (w, b *client, state msg) {
	e.t.Helper()
	name := map[*client]string{white: "alice", black: "bob"}
	if e.user("alice").ID != e.rdb.HGet(e.t.Context(), "game:"+id, "white_id").Val() {
		name = map[*client]string{white: "bob", black: "alice"}
	}
	back := func(c *client) *client {
		if c.server == stopped {
			c, _ = e.login(name[c])
		}
		return c
	}
	w, b = back(white), back(black)
	for _, c := range []*client{w, b} {
		if state = c.until("state"); state["ply"] != float64(1) {
			e.t.Fatalf("unexpected state %v", state)
		}
	}
	return w, b, state
}

// After a crash, the side to move pays for its time until the crash, give or
// take a heartbeat, but not for the outage.
func TestClocksAreFairAfterACrash(t *testing.T) {
	e := newEnv(t)
	white, black, id := e.startGame()
	play(t, white, black, id, 0, "e2e4")
	moved := time.Now()
	time.Sleep(1500 * time.Millisecond) // Black is thinking

	owner := e.owner(id)
	heartbeat := e.servers[owner].live.OwnerTTL / renewsPerTTL
	thought := time.Since(moved)
	e.crash(owner)
	white, black, m := e.resume(id, white, black, owner)
	elapsed := time.Since(moved)

	const slack = 300 * time.Millisecond
	used := 5*time.Minute - time.Duration(m["black_ms"].(float64))*time.Millisecond
	if used < thought-heartbeat-slack || used > thought+slack {
		t.Errorf("Black thought for %v and was charged %v (%v passed in all)", thought, used, elapsed)
	}
	if elapsed < thought+slack+heartbeat {
		t.Errorf("the outage was too short to prove anything: %v", elapsed-thought)
	}

	black.send(msg{"type": "move", "game_id": id, "ply": 2, "uci": "e7e5"})
	for _, c := range []*client{white, black} {
		if m := c.until("moved"); m["uci"] != "e7e5" {
			t.Errorf("got %v, want e7e5", m)
		}
	}
}

func TestAnotherServerTakesOverWhenTheOwnerStops(t *testing.T) {
	e := newEnv(t)
	white, black, id := e.startGame()
	play(t, white, black, id, 0, "e2e4")

	owner := e.owner(id)
	stopped := time.Now()
	e.stop(owner)

	white, black, _ = e.resume(id, white, black, owner)
	if took := time.Since(stopped); took > 5*time.Second {
		t.Errorf("the takeover took %v", took)
	}
	black.send(msg{"type": "move", "game_id": id, "ply": 2, "uci": "e7e5"})
	for _, c := range []*client{white, black} {
		if m := c.until("moved"); m["uci"] != "e7e5" {
			t.Errorf("got %v, want e7e5", m)
		}
	}
}

// The owner loses its lease without noticing, as if it had been paused. It must
// not accept the move; the next owner gets it through the retry.
func TestFormerOwnerCannotPlayOn(t *testing.T) {
	e := newEnv(t)
	white, black, id := e.startGame()
	former := e.servers[e.owner(id)].hub
	former.mu.Lock()
	g := former.games[id]
	former.mu.Unlock()

	if err := e.rdb.Set(t.Context(), "game:"+id+":owner", "ghost", time.Second).Err(); err != nil {
		t.Fatal(err)
	}
	white.send(msg{"type": "move", "game_id": id, "ply": 1, "uci": "e2e4"})
	for _, c := range []*client{white, black} {
		// First the new owner's snapshot, still without the move.
		if m := c.until("state"); m["ply"] != float64(0) {
			t.Errorf("the former owner played on: %v", m)
		}
		if m := c.until("moved"); m["ply"] != float64(1) {
			t.Errorf("got %v, want ply 1", m)
		}
	}
	select {
	case <-g.ctx.Done():
	default:
		t.Error("the former owner is still running the game")
	}
	play(t, white, black, id, 1, "e7e5", "g1f3")
}

// All servers lose their pub/sub connection, and with it possibly messages.
func TestLostPubSubConnection(t *testing.T) {
	e := newEnv(t)
	white, black, id := e.startGame()
	play(t, white, black, id, 0, "e2e4")
	if err := e.rdb.ClientKillByFilter(t.Context(), "TYPE", "pubsub").Err(); err != nil {
		t.Fatal(err)
	}
	for _, c := range []*client{white, black} {
		if m := c.want("welcome"); m["game_id"] != id {
			t.Errorf("welcome has game %v, want %s", m["game_id"], id)
		}
		c.want("matched")
		if m := c.want("state"); m["ply"] != float64(1) {
			t.Errorf("unexpected state %v", m)
		}
	}
	play(t, white, black, id, 1, "e7e5")
}

// A move that was applied but whose answer got lost is sent again. It must not
// be played twice, and the player must learn the position.
func TestRepeatedMoveIsAnsweredWithThePosition(t *testing.T) {
	e := newEnv(t)
	white, black, id := e.startGame()
	play(t, white, black, id, 0, "e2e4")
	white.send(msg{"type": "move", "game_id": id, "ply": 1, "uci": "e2e4"})
	white.want("matched")
	if m := white.want("state"); m["ply"] != float64(1) {
		t.Errorf("unexpected state %v", m)
	}
	play(t, white, black, id, 1, "e7e5") // Black heard nothing of it
}

func TestOnlyOneServerRunsTheMatchmaker(t *testing.T) {
	e := newEnv(t)
	leaders := func() (n int) {
		for _, s := range e.servers {
			if ok, err := s.live.Lead(t.Context()); err == nil && ok {
				n++
			}
		}
		return n
	}
	if n := leaders(); n != 1 {
		t.Errorf("%d servers lead, want 1", n)
	}
}

// readMetrics returns the values of our metrics, and the number of observations
// for histograms. All servers of a test share them.
func readMetrics(t *testing.T) map[string]float64 {
	t.Helper()
	families, err := prometheus.DefaultGatherer.Gather()
	if err != nil {
		t.Fatal(err)
	}
	values := map[string]float64{}
	for _, f := range families {
		for _, m := range f.GetMetric() {
			name := f.GetName()
			for _, l := range m.GetLabel() {
				name += " " + l.GetValue()
			}
			values[name] = m.GetGauge().GetValue() + m.GetCounter().GetValue() + float64(m.GetHistogram().GetSampleCount())
		}
	}
	return values
}

func TestMetrics(t *testing.T) {
	e := newEnv(t)
	before := readMetrics(t)
	want := func(when string, changes map[string]float64) {
		t.Helper()
		var wrong string
		for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
			wrong = ""
			now := readMetrics(t)
			for name, change := range changes {
				if got := now[name] - before[name]; got != change {
					wrong += fmt.Sprintf(" %s changed by %v, want %v;", name, got, change)
				}
			}
			if wrong == "" {
				return
			}
		}
		t.Errorf("%s:%s", when, wrong)
	}

	alice, _ := e.login("alice")
	alice.send(msg{"type": "find_game", "tc": "5+0"})
	alice.want("searching")
	want("one player is waiting", map[string]float64{
		"chess_connected_players": 1, "chess_matchmaking_queue_size 5+0": 1, "chess_active_games": 0,
	})

	bob, _ := e.login("bob")
	bob.send(msg{"type": "find_game", "tc": "5+0"})
	bob.want("searching")
	m := bob.want("matched")
	bob.want("state")
	alice.want("matched")
	alice.want("state")
	white, black, id := alice, bob, m["game_id"].(string)
	if m["color"] == "white" {
		white, black = bob, alice
	}
	play(t, white, black, id, 0, "e2e4", "e7e5")
	white.send(msg{"type": "move", "game_id": id, "ply": 3, "uci": "e4e5"})
	white.wantError("illegal_move")
	want("playing", map[string]float64{
		"chess_connected_players": 2, "chess_matchmaking_queue_size 5+0": 0, "chess_active_games": 1,
		"chess_matchmaking_wait_seconds": 2,
		"chess_move_latency_seconds":     2, // without the illegal one
	})

	white.send(msg{"type": "resign", "game_id": id})
	white.want("game_over")
	_ = white.conn.CloseNow()
	want("after the game", map[string]float64{
		"chess_connected_players": 1, "chess_active_games": 0,
		"chess_move_latency_seconds":        2,
		"chess_games_finished_total resign": 1, "chess_games_finished_total checkmate": 0,
	})
}

func TestPlayComputer(t *testing.T) {
	e := newEnv(t)
	alice, _ := e.login("alice")
	start := msg{"type": "play_computer", "tc": "5+0", "level": "easy"}
	alice.send(start)
	alice.wantError("computer_away") // no engine worker

	worker := store.NewLive(e.rdb, "worker")
	if err := worker.EngineBeat(t.Context()); err != nil {
		t.Fatal(err)
	}
	alice.send(msg{"type": "play_computer", "tc": "5+0", "level": "godlike"})
	alice.wantError("bad_message")
	alice.send(start)
	m := alice.want("matched")
	if opp := m["opponent"].(msg); opp["computer"] != true || opp["name"] != "Computer (easy)" {
		t.Errorf("unexpected opponent %v", opp)
	}
	alice.want("state")

	id := m["game_id"].(string)
	line := []string{"f2f3", "e7e5", "g2g4", "d8h4"}
	lost := false
	for i, uci := range line {
		if (i%2 == 0) == (m["color"] == "white") {
			alice.send(msg{"type": "move", "game_id": id, "ply": i + 1, "uci": uci})
		} else {
			job := nextJob(t, worker)
			if !lost { // the first worker dies; the owner must ask again
				lost = true
				job = nextJob(t, worker)
			}
			if job.GameID != id || !slices.Equal(job.Moves, line[:i]) {
				t.Fatalf("unexpected job %+v at ply %d", job, i+1)
			}
			for range 2 { // two workers may answer the same job
				if err := worker.Publish(t.Context(), ComputerMove(job, uci)); err != nil {
					t.Fatal(err)
				}
			}
		}
		if m := alice.want("moved"); m["uci"] != uci {
			t.Fatalf("got %v, want %s", m, uci)
		}
	}
	if over := alice.want("game_over"); over["result"] != "0-1" || over["ratings"] != nil {
		t.Errorf("got %v, want 0-1 without new ratings", over)
	}
	if u, err := e.db.GetUser(t.Context(), e.user("alice").ID); err != nil || u.Rating != 1200 {
		t.Errorf("alice has rating %d, %v; want 1200", u.Rating, err)
	}
}

func nextJob(t *testing.T, worker *store.Live) store.EngineJob {
	t.Helper()
	for range 6 {
		if job, ok, err := worker.NextJob(t.Context()); err != nil {
			t.Fatal(err)
		} else if ok {
			return job
		}
	}
	t.Fatal("no job for the engine")
	return store.EngineJob{}
}

// A server crashes while the computer is thinking: the next owner asks again.
func TestComputerGameSurvivesACrash(t *testing.T) {
	e := newEnv(t)
	worker := store.NewLive(e.rdb, "worker")
	if err := worker.EngineBeat(t.Context()); err != nil {
		t.Fatal(err)
	}
	alice, _ := e.login("alice")
	alice.send(msg{"type": "play_computer", "tc": "5+0", "level": "hard"})
	m := alice.want("matched")
	alice.want("state")
	id, ply := m["game_id"].(string), 1
	if m["color"] == "white" {
		alice.send(msg{"type": "move", "game_id": id, "ply": 1, "uci": "e2e4"})
		alice.want("moved")
		ply = 2
	}
	nextJob(t, worker) // gets lost
	owner := e.owner(id)
	e.crash(owner)
	if alice.server == owner {
		alice, _ = e.login("alice")
	}
	uci := []string{"e2e4", "e7e5"}[ply-1]
	if err := worker.Publish(t.Context(), ComputerMove(nextJob(t, worker), uci)); err != nil {
		t.Fatal(err)
	}
	if m := alice.until("moved"); m["uci"] != uci || m["ply"] != float64(ply) {
		t.Errorf("got %v, want ply %d %s", m, ply, uci)
	}
}

// wantEven checks that every running server has its share of the games.
func (e *env) wantEven(games int) {
	e.t.Helper()
	var counts []int
	total := 0
	for deadline := time.Now().Add(8 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		counts, total = nil, 0
		for _, s := range e.servers {
			if s != nil {
				s.hub.mu.Lock()
				counts = append(counts, len(s.hub.games))
				total += len(s.hub.games)
				s.hub.mu.Unlock()
			}
		}
		if total == games {
			break
		}
	}
	if total != games || slices.Max(counts)-slices.Min(counts) > 2 {
		e.t.Errorf("the servers run %v games, want %d in even shares", counts, games)
	}
}

func TestGamesAreSpreadEvenly(t *testing.T) {
	e := newEnv(t)
	const games = 15
	for i := range 2 * games {
		c, _ := e.login(fmt.Sprintf("p%d", i))
		c.send(msg{"type": "find_game", "tc": "5+0"})
	}
	e.wantEven(games)
	e.stop(0)
	e.wantEven(games)
	e.crash(1)
	e.wantEven(games) // all on the last server: nothing got lost
}

func TestManyGamesAtOnce(t *testing.T) {
	e := newEnv(t)
	const games = 15
	var players []*client
	for i := range 2 * games {
		c, _ := e.login(fmt.Sprintf("p%d", i))
		players = append(players, c)
	}
	for _, c := range players {
		c.send(msg{"type": "find_game", "tc": "5+0"})
	}
	byGame := map[string][]*client{}
	for _, c := range players {
		c.want("searching")
		m := c.want("matched")
		c.want("state")
		id := m["game_id"].(string)
		if m["color"] == "white" {
			byGame[id] = append([]*client{c}, byGame[id]...)
		} else {
			byGame[id] = append(byGame[id], c)
		}
	}
	if len(byGame) != games {
		t.Fatalf("%d games, want %d", len(byGame), games)
	}
	for id, pair := range byGame {
		if len(pair) != 2 {
			t.Fatalf("game %s has %d players", id, len(pair))
		}
		play(t, pair[0], pair[1], id, 0, "f2f3", "e7e5", "g2g4", "d8h4")
		for _, c := range pair {
			wantRatings(t, c.want("game_over"), 1184, 1216)
		}
	}
}
