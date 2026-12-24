package main

import (
	"context"
	"fmt"
	"io"
	"maps"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/notnil/chess"
	"github.com/redis/go-redis/v9"

	"github.com/chamithkaveesha/Chess/internal/auth"
	"github.com/chamithkaveesha/Chess/internal/store"
	"github.com/chamithkaveesha/Chess/internal/testenv"
)

const (
	testSecret = "a-secret-that-is-only-used-in-tests"

	// What the servers promise: see store.NewLive and package ws.
	heartbeat = 10 * time.Second / 3
	maxOutage = 12 * time.Second // the lease, then the sweep

	slack     = 1500 * time.Millisecond // for a busy machine
	fastThink = 500 * time.Millisecond
	slowThink = 8 * time.Second // spans the crash, so that its time must be charged
)

// TestMain doubles as the server: the test starts its own binary again, to get
// processes that it can kill.
func TestMain(m *testing.M) {
	if os.Getenv("TEST_AS_SERVER") != "" {
		main()
		return
	}
	os.Exit(testenv.Main(m))
}

// Servers are killed in the middle of 24 games, without any chance to clean up:
// first one of three, then two at once. Every game must go on without losing a
// move, and nobody may lose time to the outage.
func TestGamesSurviveKilledServers(t *testing.T) {
	db, rdb := testenv.Open(t)
	signer, err := auth.NewSigner(testSecret)
	if err != nil {
		t.Fatal(err)
	}
	var servers []*process
	for i := range 3 {
		servers = append(servers, newProcess(t, fmt.Sprintf("s%d", i+1)))
	}
	for _, s := range servers {
		s.waitReady(t)
	}

	ctx, cancel := context.WithCancel(t.Context())
	var playing sync.WaitGroup
	defer playing.Wait()
	defer cancel()
	line := longLine(t, 160)
	var games []*testGame
	for i := range 24 {
		g := &testGame{t: t, line: line, think: fastThink, created: make(chan struct{})}
		if i%2 == 0 {
			g.think = slowThink
		}
		for j := range g.players {
			u, err := db.CreateUser(ctx, fmt.Sprintf("crash-%d-%d", i, j))
			if err != nil {
				t.Fatal(err)
			}
			p := &player{game: g, user: u, token: signer.Sign(u.ID), host: j == 0, server: i + j}
			g.players[j] = p
			playing.Go(func() { p.play(ctx, servers) })
		}
		games = append(games, g)
	}
	for _, g := range games {
		waitFor(t, "a game to start", 10*time.Second, func() bool { return len(g.log()) > 0 })
	}

	wantEven(t, rdb, games, 3)
	time.Sleep(6 * time.Second)
	first := mostSlowGames(owners(t, rdb, games))
	killServers(t, rdb, games, servers, first)
	wantEven(t, rdb, games, 2)

	i := slices.IndexFunc(servers, func(s *process) bool { return s.name == first })
	servers[i].start(t)
	servers[i].waitReady(t)
	time.Sleep(5 * time.Second)
	var others []string
	for _, s := range servers {
		if s.name != first {
			others = append(others, s.name)
		}
	}
	killServers(t, rdb, games, servers, others...)

	for _, g := range games {
		g.resign(ctx)
	}
	done := make(chan struct{})
	go func() { playing.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("some games did not finish")
	}
	for i, g := range games {
		// Each result was saved exactly once.
		for _, p := range g.players {
			want := 1216
			if p.color == 0 { // White resigned
				want = 1184
			}
			if u, err := db.GetUser(ctx, p.user.ID); err != nil || u.Rating != want {
				t.Errorf("game %d: rating %d, %v; want %d", i, u.Rating, err, want)
			}
		}
	}
	if n := rdb.SCard(ctx, "games:active").Val(); n != 0 {
		t.Errorf("%d games are still running", n)
	}
}

// killServers kills servers at the same moment and checks all of their games.
func killServers(t *testing.T, rdb *redis.Client, games []*testGame, servers []*process, names ...string) {
	t.Helper()
	owned := owners(t, rdb, games)
	killed := time.Now()
	var orphans []*testGame
	for _, s := range servers {
		if slices.Contains(names, s.name) {
			s.kill()
			orphans = append(orphans, owned[s.name]...)
		}
	}

	var outages []time.Duration
	for _, g := range orphans {
		var before, after event
		waitFor(t, "a new owner", maxOutage+slack-time.Since(killed), func() (ok bool) {
			before, after, ok = g.takeover(killed)
			return ok
		})
		outages = append(outages, after.at.Sub(killed))

		thought := max(0, killed.Sub(before.at))
		charged := before.left - after.left
		if charged < thought-heartbeat-slack || charged > thought+slack {
			t.Errorf("the player thought for %v before the crash and was charged %v; the outage took %v",
				thought, charged, after.at.Sub(killed))
		}
		// The move may be one that was sent during the outage.
		waitFor(t, "the next move", slowThink+slack, func() bool {
			events := g.log()
			return events[len(events)-1].ply > after.ply
		})
	}

	// No game was taken over twice.
	taken, active := 0, 0
	for _, s := range servers {
		if s.cmd != nil {
			taken += s.metric(t, "chess_failovers_total")
			active += s.metric(t, "chess_active_games")
		}
	}
	if taken != len(orphans) {
		t.Errorf("chess_failovers_total adds up to %d, want %d", taken, len(orphans))
	}
	if active != len(games) {
		t.Errorf("chess_active_games adds up to %d, want %d", active, len(games))
	}
	slices.Sort(outages)
	t.Logf("killed %v with %d games; the games were back after %.1f s to %.1f s, median %.1f s",
		names, len(orphans), outages[0].Seconds(), outages[len(outages)-1].Seconds(), outages[len(outages)/2].Seconds())
}

// owners returns the games by the name of the server that runs them.
func owners(t *testing.T, rdb *redis.Client, games []*testGame) map[string][]*testGame {
	t.Helper()
	owned := map[string][]*testGame{}
	for _, g := range games {
		lease, err := rdb.Get(t.Context(), "game:"+g.id+":owner").Result()
		if err != nil {
			t.Fatalf("owner of a game: %v", err)
		}
		name, _, _ := strings.Cut(lease, "/")
		owned[name] = append(owned[name], g)
	}
	return owned
}

// wantEven checks that all servers have about the same number of games.
func wantEven(t *testing.T, rdb *redis.Client, games []*testGame, servers int) {
	t.Helper()
	share := len(games) / servers
	for name, owned := range owners(t, rdb, games) {
		t.Logf("%s runs %d games", name, len(owned))
		if len(owned) > share+2 {
			t.Errorf("%s runs %d games, want about %d", name, len(owned), share)
		}
	}
}

func mostSlowGames(owned map[string][]*testGame) string {
	slow := func(name string) (n int) {
		for _, g := range owned[name] {
			if g.think == slowThink {
				n++
			}
		}
		return n
	}
	return slices.MaxFunc(slices.Collect(maps.Keys(owned)), func(a, b string) int { return slow(a) - slow(b) })
}

func waitFor(t *testing.T, what string, limit time.Duration, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(limit); !ok(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("waited too long for %s", what)
		}
	}
}

// longLine returns random legal moves that do not end the game.
func longLine(t *testing.T, plies int) []string {
	t.Helper()
	for range 1000 {
		g := chess.NewGame()
		var line []string
		for g.Outcome() == chess.NoOutcome && len(g.EligibleDraws()) == 1 { // only by agreement
			if len(line) == plies {
				return line
			}
			moves := g.ValidMoves()
			m := moves[rand.IntN(len(moves))]
			line = append(line, m.String())
			if err := g.Move(m); err != nil {
				t.Fatal(err)
			}
		}
	}
	t.Fatal("found no long game")
	return nil
}

// process is a game server that can be killed.
type process struct {
	name, addr string
	cmd        *exec.Cmd // nil while it is down
}

func newProcess(t *testing.T, name string) *process {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0") // finds a free port
	if err != nil {
		t.Fatal(err)
	}
	s := &process{name: name, addr: l.Addr().String()}
	_ = l.Close()
	s.start(t)
	t.Cleanup(s.kill)
	return s
}

func (s *process) start(t *testing.T) {
	t.Helper()
	database, redisURL := testenv.URLs()
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), "TEST_AS_SERVER=1", "INSTANCE_ID="+s.name, "HTTP_ADDR="+s.addr,
		"DATABASE_URL="+database, "REDIS_URL="+redisURL, "AUTH_SECRET="+testSecret, "LOG_LEVEL=warn")
	cmd.Stdout, cmd.Stderr = t.Output(), t.Output()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	s.cmd = cmd
}

func (s *process) kill() {
	if s.cmd != nil {
		_ = s.cmd.Process.Kill() // SIGKILL: no shutdown code runs
		_ = s.cmd.Wait()
		s.cmd = nil
	}
}

func (s *process) get(path string) (string, error) {
	res, err := http.Get("http://" + s.addr + path)
	if err != nil {
		return "", err
	}
	defer func() { _ = res.Body.Close() }()
	body, err := io.ReadAll(res.Body)
	if err == nil && res.StatusCode != http.StatusOK {
		err = fmt.Errorf("%s: %s", path, res.Status)
	}
	return string(body), err
}

func (s *process) waitReady(t *testing.T) {
	t.Helper()
	waitFor(t, s.name+" to start", 15*time.Second, func() bool { _, err := s.get("/healthz"); return err == nil })
}

// metric returns the value of a metric that has no labels.
func (s *process) metric(t *testing.T, name string) int {
	t.Helper()
	body, err := s.get("/metrics")
	if err != nil {
		t.Fatal(err)
	}
	for l := range strings.Lines(body) {
		if v, ok := strings.CutPrefix(l, name+" "); ok {
			n, err := strconv.Atoi(strings.TrimSpace(v))
			if err != nil {
				t.Fatal(err)
			}
			return n
		}
	}
	t.Fatalf("no %s in /metrics", name)
	return 0
}

// event is a position that one of the players received.
type event struct {
	at   time.Time
	typ  string
	ply  int
	left time.Duration // both clocks together
}

type testGame struct {
	t       *testing.T
	line    []string // the moves to play
	think   time.Duration
	players [2]*player
	created chan struct{} // closed once id is set
	id      string

	mu       sync.Mutex
	events   []event
	resigned bool
}

func (g *testGame) log() []event {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.events)
}

// takeover returns the last position before a crash and the first one that the
// new owner sent. Only a new owner sends a state after its game's owner died.
func (g *testGame) takeover(killed time.Time) (before, after event, ok bool) {
	events := g.log()
	for i, e := range events {
		if e.typ == "state" && e.at.After(killed) && i > 0 {
			return events[i-1], e, true
		}
	}
	return event{}, event{}, false
}

// resign ends the game: White gives up.
func (g *testGame) resign(ctx context.Context) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.resigned = true
	for _, p := range g.players {
		if p.color == 0 {
			if err := wsjson.Write(ctx, p.conn, message{Type: "resign", GameID: g.id}); err != nil {
				g.t.Errorf("resign: %v", err)
			}
		}
	}
}

// message has the fields of all messages, in both directions, that matter here.
type message struct {
	Type    string   `json:"type"`
	Token   string   `json:"token,omitempty"`
	TC      string   `json:"tc,omitempty"`
	GameID  string   `json:"game_id,omitempty"`
	Color   string   `json:"color,omitempty"`
	Ply     int      `json:"ply,omitempty"`
	UCI     string   `json:"uci,omitempty"`
	Moves   []string `json:"moves,omitempty"`
	WhiteMS int64    `json:"white_ms,omitempty"`
	BlackMS int64    `json:"black_ms,omitempty"`
	Code    string   `json:"code,omitempty"`
}

// player plays like the web client: it connects again whenever the connection
// is lost, and sends each move once per connection.
type player struct {
	game   *testGame
	user   store.User
	token  string
	host   bool // creates the game; the other one joins
	server int  // which one to try next

	// Guarded by game.mu.
	conn  *websocket.Conn
	color int // 0 is White

	seen int       // the latest ply
	turn int       // the ply this player is thinking about
	due  time.Time // when to send it
}

func (p *player) play(ctx context.Context, servers []*process) {
	for ctx.Err() == nil {
		s := servers[p.server%len(servers)]
		p.server++
		conn, _, err := websocket.Dial(ctx, "ws://"+s.addr+"/ws", nil)
		if err != nil {
			time.Sleep(50 * time.Millisecond)
			continue
		}
		over := p.session(ctx, conn)
		_ = conn.CloseNow()
		if over {
			return
		}
	}
}

// session plays until the game is over or the connection is lost.
func (p *player) session(ctx context.Context, conn *websocket.Conn) (over bool) {
	g := p.game
	send := func(m message) { _ = wsjson.Write(ctx, conn, m) } // a failure shows up when reading
	g.mu.Lock()
	p.conn = conn
	g.mu.Unlock()
	send(message{Type: "hello", Token: p.token})
	scheduled := 0
	for {
		var m message
		if err := wsjson.Read(ctx, conn, &m); err != nil {
			return false
		}
		now := time.Now()
		switch m.Type {
		case "welcome":
			switch {
			case m.GameID != "":
			case p.host:
				send(message{Type: "create_game", TC: "5+0"})
			default:
				select {
				case <-g.created:
					send(message{Type: "join_game", GameID: g.id})
				case <-ctx.Done():
				}
			}
		case "created":
			g.id = m.GameID
			close(g.created)
		case "matched":
			g.mu.Lock()
			if m.Color == "black" {
				p.color = 1
			}
			g.mu.Unlock()
		case "state", "moved":
			p.check(m)
			g.mu.Lock()
			g.events = append(g.events, event{
				at: now, typ: m.Type, ply: m.Ply,
				left: time.Duration(m.WhiteMS+m.BlackMS) * time.Millisecond,
			})
			g.mu.Unlock()
			next := m.Ply + 1
			if m.Ply%2 != p.color || next > len(g.line) || scheduled == next {
				continue
			}
			if p.turn != next {
				p.turn, p.due = next, now.Add(g.think)
			}
			scheduled = next
			time.AfterFunc(time.Until(p.due), func() {
				send(message{Type: "move", GameID: g.id, Ply: next, UCI: g.line[next-1]})
			})
		case "game_over":
			p.check(m)
			return true
		case "error":
			g.mu.Lock()
			if !g.resigned {
				g.t.Errorf("got error %s", m.Code)
			}
			g.mu.Unlock()
		}
	}
}

// check fails the test if a move that this player has seen was lost or changed.
func (p *player) check(m message) {
	line := p.game.line
	if m.Ply < p.seen {
		p.game.t.Errorf("the game went back from ply %d to %d", p.seen, m.Ply)
	}
	p.seen = m.Ply
	if m.Type == "state" && !slices.Equal(m.Moves, line[:m.Ply]) {
		p.game.t.Errorf("at ply %d the moves are %v", m.Ply, m.Moves)
	}
	if m.Type == "moved" && m.UCI != line[m.Ply-1] {
		p.game.t.Errorf("ply %d is %s, want %s", m.Ply, m.UCI, line[m.Ply-1])
	}
}
