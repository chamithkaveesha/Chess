package store_test

import (
	"errors"
	"fmt"
	"os"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/chamithkaveesha/Chess/internal/bot"
	"github.com/chamithkaveesha/Chess/internal/store"
	"github.com/chamithkaveesha/Chess/internal/testenv"
)

func TestMain(m *testing.M) { os.Exit(testenv.Main(m)) }

var serial atomic.Int64

// uuid returns a new id in the format the database expects.
func uuid() string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", serial.Add(1)) }

func newUser(t *testing.T, db *store.DB) store.User {
	t.Helper()
	u, err := db.CreateUser(t.Context(), "user-"+uuid())
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func TestUsers(t *testing.T) {
	db, _ := testenv.Open(t)
	u := newUser(t, db)
	if u.Rating != 1200 {
		t.Errorf("new user has rating %d, want 1200", u.Rating)
	}
	if got, err := db.GetUser(t.Context(), u.ID); err != nil || got != u {
		t.Errorf("GetUser = %+v, %v; want %+v", got, err, u)
	}
	if _, err := db.CreateUser(t.Context(), u.Name); !errors.Is(err, store.ErrNameTaken) {
		t.Errorf("same name again: got %v, want ErrNameTaken", err)
	}
	if _, err := db.GetUser(t.Context(), uuid()); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("unknown user: got %v, want ErrNotFound", err)
	}
}

func finished(white, black store.User, result string) store.FinishedGame {
	return store.FinishedGame{
		ID: uuid(), WhiteID: white.ID, BlackID: black.ID, TimeControl: "5+0",
		Result: result, Reason: "checkmate", PGN: "1. e4 " + result,
		StartedAt: time.Now(), EndedAt: time.Now(),
	}
}

func wantRating(t *testing.T, db *store.DB, u store.User, want int) {
	t.Helper()
	got, err := db.GetUser(t.Context(), u.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Rating != want {
		t.Errorf("%s has rating %d, want %d", u.Name, got.Rating, want)
	}
}

func TestFinishGameUpdatesRatingsOnce(t *testing.T) {
	db, _ := testenv.Open(t)
	white, black := newUser(t, db), newUser(t, db)
	g := finished(white, black, "0-1")
	want := store.Ratings{WhiteBefore: 1200, WhiteAfter: 1184, BlackBefore: 1200, BlackAfter: 1216}

	// Several attempts at once, as after a lost reply.
	var wg sync.WaitGroup
	for range 5 {
		wg.Go(func() {
			if got, err := db.FinishGame(t.Context(), g); err != nil || got != want {
				t.Errorf("FinishGame = %+v, %v; want %+v", got, err, want)
			}
		})
	}
	wg.Wait()
	wantRating(t, db, white, 1184)
	wantRating(t, db, black, 1216)
}

func TestUnratedGameKeepsTheRatings(t *testing.T) {
	db, _ := testenv.Open(t)
	level, _ := bot.ByName("hard")
	computer, err := db.GetUser(t.Context(), level.UserID)
	if err != nil {
		t.Fatalf("the computer has no account: %v", err)
	}
	u := newUser(t, db)
	g := finished(u, computer, "1-0")
	g.Unrated = true
	want := store.Ratings{WhiteBefore: 1200, WhiteAfter: 1200, BlackBefore: 1200, BlackAfter: 1200}
	for range 2 {
		if got, err := db.FinishGame(t.Context(), g); err != nil || got != want {
			t.Errorf("FinishGame = %+v, %v; want %+v", got, err, want)
		}
	}
	wantRating(t, db, u, 1200)
	wantRating(t, db, computer, 1200)
}

func TestFinishGameChangesNothingOnFailure(t *testing.T) {
	db, _ := testenv.Open(t)
	white, black := newUser(t, db), newUser(t, db)

	if _, err := db.FinishGame(t.Context(), finished(white, black, "*")); err == nil {
		t.Error("an unfinished game was accepted")
	}
	stranger := store.User{ID: uuid()}
	if _, err := db.FinishGame(t.Context(), finished(white, stranger, "1-0")); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("unknown player: got %v, want ErrNotFound", err)
	}
	wantRating(t, db, white, 1200)
}

// The same two players finish games in both colours at once: the row locks
// must not deadlock, and no update may be lost.
func TestFinishGamesConcurrently(t *testing.T) {
	db, _ := testenv.Open(t)
	a, b := newUser(t, db), newUser(t, db)
	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() {
			if _, err := db.FinishGame(t.Context(), finished(a, b, "1-0")); err != nil {
				t.Error(err)
			}
		})
		wg.Go(func() {
			if _, err := db.FinishGame(t.Context(), finished(b, a, "0-1")); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	ua, _ := db.GetUser(t.Context(), a.ID)
	ub, _ := db.GetUser(t.Context(), b.ID)
	if ua.Rating+ub.Rating != 2400 || ua.Rating < 1350 {
		t.Errorf("after 20 wins the ratings are %d and %d", ua.Rating, ub.Rating)
	}
}

func liveGame(white, black string) store.LiveGame {
	at := time.UnixMilli(1_800_000_000_123)
	return store.LiveGame{
		ID: uuid(), TimeControl: "5+0", StartedAt: at,
		White: store.User{ID: white, Name: "W", Rating: 1300},
		Black: store.User{ID: black, Name: "B", Rating: 1250},
		Position: store.LivePosition{
			FEN: "start", Moves: []string{}, White: 5 * time.Minute, Black: 5 * time.Minute,
		},
	}
}

// server returns the store of one server, and Redis itself.
func server(t *testing.T) (*store.Live, *redis.Client) {
	t.Helper()
	_, rdb := testenv.Open(t)
	return store.NewLive(rdb, "s1"), rdb
}

// online connects players, as the queue drops everyone who is not.
func online(t *testing.T, live *store.Live, users ...string) *store.Bus {
	t.Helper()
	bus := live.OpenBus(func(store.Message) {}, func(string) {})
	t.Cleanup(bus.Close)
	for _, u := range users {
		if err := bus.Subscribe(t.Context(), store.ChannelUser(u)); err != nil {
			t.Fatal(err)
		}
	}
	return bus
}

var noMessage = store.Message{Channel: "nobody"}

func join(t *testing.T, live *store.Live, users ...string) {
	t.Helper()
	for _, u := range users {
		w := store.Waiting{UserID: u, Rating: 1200, Joined: time.UnixMilli(1000)}
		if err := live.JoinQueue(t.Context(), "5+0", w, noMessage); err != nil {
			t.Fatal(err)
		}
	}
}

func queued(t *testing.T, live *store.Live) []string {
	t.Helper()
	q, err := live.Queue(t.Context(), "5+0")
	if err != nil {
		t.Fatal(err)
	}
	ids := []string{}
	for _, w := range q {
		ids = append(ids, w.UserID)
	}
	slices.Sort(ids)
	return ids
}

func TestLiveGameLifecycle(t *testing.T) {
	live, rdb := server(t)
	ctx := t.Context()
	join(t, live, "w", "b")
	g := liveGame("w", "b")
	if err := live.StartGame(ctx, g, store.FromQueue); err != nil {
		t.Fatal(err)
	}
	if ids, err := live.UnownedGames(ctx); err != nil || !slices.Equal(ids, []string{g.ID}) {
		t.Errorf("UnownedGames = %v, %v", ids, err)
	}
	if got, crash, err := live.ClaimGame(ctx, g.ID); err != nil || crash != nil || !reflect.DeepEqual(got, g) {
		t.Fatalf("ClaimGame = %+v, %v, %v; want %+v", got, crash, err, g)
	}
	if ids, err := live.UnownedGames(ctx); err != nil || len(ids) != 0 {
		t.Errorf("UnownedGames = %v, %v after the claim", ids, err)
	}

	g.Position = store.LivePosition{
		FEN: "later", Moves: []string{"e2e4", "e7e5"},
		White: 299 * time.Second, Black: 298 * time.Second,
	}
	if err := live.SavePosition(ctx, g.ID, g.Position); err != nil {
		t.Fatal(err)
	}
	if err := live.ReleaseGame(ctx, g.ID); err != nil {
		t.Fatal(err)
	}
	if got, crash, err := live.ClaimGame(ctx, g.ID); err != nil || crash != nil || !reflect.DeepEqual(got, g) {
		t.Fatalf("after a move ClaimGame = %+v, %v, %v; want %+v", got, crash, err, g)
	}
	if id, err := live.UserGame(ctx, "b"); err != nil || id != g.ID {
		t.Errorf("UserGame = %q, %v; want %q", id, err, g.ID)
	}

	if err := live.EndGame(ctx, g.ID, "w", "b"); err != nil {
		t.Fatal(err)
	}
	if n := rdb.DBSize(ctx).Val(); n != 0 {
		t.Errorf("%d keys left after the game: %v", n, rdb.Keys(ctx, "*").Val())
	}
	if _, _, err := live.ClaimGame(ctx, g.ID); !errors.Is(err, store.ErrNotOwner) {
		t.Errorf("ClaimGame after the end: got %v, want ErrNotOwner", err)
	}

	// Ending it again must not touch the players' next game.
	join(t, live, "w", "b")
	next := liveGame("w", "b")
	if err := live.StartGame(ctx, next, store.FromQueue); err != nil {
		t.Fatal(err)
	}
	if err := live.EndGame(ctx, g.ID, "w", "b"); err != nil {
		t.Fatal(err)
	}
	if id, _ := live.UserGame(ctx, "w"); id != next.ID {
		t.Errorf("a late EndGame freed the player from the next game")
	}
}

func TestOnlyTheOwnerCanWrite(t *testing.T) {
	first, rdb := server(t)
	first.OwnerTTL = 200 * time.Millisecond
	second := store.NewLive(rdb, "s1") // same name, as after a restart
	ctx := t.Context()
	join(t, first, "w", "b")
	g := liveGame("w", "b")
	if err := first.StartGame(ctx, g, store.FromQueue); err != nil {
		t.Fatal(err)
	}
	if _, _, err := first.ClaimGame(ctx, g.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := second.ClaimGame(ctx, g.ID); !errors.Is(err, store.ErrNotOwner) {
		t.Fatalf("claiming an owned game: got %v, want ErrNotOwner", err)
	}

	// Renewed leases last longer than the TTL.
	for range 4 {
		time.Sleep(100 * time.Millisecond)
		if lost, err := first.RenewGames(ctx, g.ID); err != nil || len(lost) != 0 {
			t.Fatalf("RenewGames = %v, %v", lost, err)
		}
	}

	// The first server stops renewing, as if it was paused.
	time.Sleep(300 * time.Millisecond)
	if _, _, err := second.ClaimGame(ctx, g.ID); err != nil {
		t.Fatal(err)
	}
	stale := g.Position
	stale.FEN = "stale"
	if err := first.SavePosition(ctx, g.ID, stale); !errors.Is(err, store.ErrNotOwner) {
		t.Errorf("former owner saving: got %v, want ErrNotOwner", err)
	}
	if lost, err := first.RenewGames(ctx, "other", g.ID); err != nil || !slices.Equal(lost, []string{"other", g.ID}) {
		t.Errorf("former owner renewing: lost %v, %v", lost, err)
	}
	if err := first.ReleaseGame(ctx, g.ID); err != nil {
		t.Fatal(err)
	}
	if err := second.SavePosition(ctx, g.ID, g.Position); err != nil {
		t.Errorf("the new owner lost the game to the former one: %v", err)
	}
	if fen := rdb.HGet(ctx, "game:"+g.ID, "fen").Val(); fen != "start" {
		t.Errorf("stored position is %q, want start", fen)
	}
}

// After a crash the side to move pays for the time until the last heartbeat,
// nobody pays for the outage, and a second crash charges nothing twice.
func TestClaimAfterACrashChargesUpToTheHeartbeat(t *testing.T) {
	tests := []struct {
		name         string
		moves        []string
		thought      time.Duration // from the start of the turn to the last heartbeat
		white, black time.Duration // left after the claim
	}{
		{"white to move", nil, 20 * time.Second, 280 * time.Second, 300 * time.Second},
		{"black to move", []string{"e2e4"}, 20 * time.Second, 300 * time.Second, 280 * time.Second},
		{"out of time", nil, 400 * time.Second, 0, 300 * time.Second},
		{"crashed right after a move", []string{"e2e4"}, 0, 300 * time.Second, 300 * time.Second},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			live, rdb := server(t)
			ctx := t.Context()
			join(t, live, "w", "b")
			g := liveGame("w", "b")
			g.Position.Moves = tt.moves
			if err := live.StartGame(ctx, g, store.FromQueue); err != nil {
				t.Fatal(err)
			}
			if _, _, err := live.ClaimGame(ctx, g.ID); err != nil {
				t.Fatal(err)
			}

			// The owner dies twice, and each time nobody notices for an hour.
			const outage = time.Hour
			for crashes := range 2 {
				if crashes == 0 {
					beat := rdb.Time(ctx).Val().Add(-outage)
					rdb.HSet(ctx, "game:"+g.ID, "heartbeat_at", beat.UnixMilli(),
						"turn_started_at", beat.Add(-tt.thought).UnixMilli())
				}
				rdb.Del(ctx, "game:"+g.ID+":owner")
				got, crash, err := store.NewLive(rdb, "s2").ClaimGame(ctx, g.ID)
				if err != nil {
					t.Fatal(err)
				}
				if got.Position.White != tt.white || got.Position.Black != tt.black {
					t.Errorf("crash %d: clocks are %v and %v, want %v and %v", crashes+1,
						got.Position.White, got.Position.Black, tt.white, tt.black)
				}
				if crash == nil {
					t.Fatalf("crash %d was not noticed", crashes+1)
				}
				if crashes == 0 && (crash.Server != "s1" || crash.Silent < outage || crash.Silent > outage+time.Minute) {
					t.Errorf("crash = %+v, want s1 silent for %v", crash, outage)
				}
			}
		})
	}
}

func TestGamesGoToTheLeastBusyServer(t *testing.T) {
	a, rdb := server(t)
	b := store.NewLive(rdb, "s2")
	ctx := t.Context()
	n := 0
	newGame := func() string {
		t.Helper()
		n++
		white, black := fmt.Sprintf("w%d", n), fmt.Sprintf("b%d", n)
		join(t, a, white, black)
		g := liveGame(white, black)
		if err := a.StartGame(ctx, g, store.FromQueue); err != nil {
			t.Fatal(err)
		}
		return g.ID
	}
	claim := func(l *store.Live, id string, want error) {
		t.Helper()
		if _, _, err := l.ClaimGameIfLeastBusy(ctx, id); !errors.Is(err, want) {
			t.Fatalf("got %v, want %v", err, want)
		}
	}
	beat := func(l *store.Live) {
		t.Helper()
		if err := l.Beat(ctx); err != nil {
			t.Fatal(err)
		}
	}
	beat(a)
	beat(b)

	first, second, third := newGame(), newGame(), newGame()
	claim(a, first, nil)
	claim(a, second, store.ErrTooBusy)
	claim(b, second, nil)
	claim(b, second, store.ErrNotOwner) // it has an owner already
	claim(a, third, nil)                // both had one

	// A game that ends, is released or changes hands counts no longer.
	fourth := newGame()
	claim(a, fourth, store.ErrTooBusy)
	if err := a.EndGame(ctx, first, "w1", "b1"); err != nil {
		t.Fatal(err)
	}
	if err := a.ReleaseGame(ctx, third); err != nil {
		t.Fatal(err)
	}
	claim(b, fourth, store.ErrTooBusy)
	claim(a, fourth, nil)
	rdb.Del(ctx, "game:"+fourth+":owner") // a is paused, and b takes over
	if _, _, err := b.ClaimGame(ctx, fourth); err != nil {
		t.Fatal(err)
	}
	claim(b, third, store.ErrTooBusy)

	// Nobody waits for a server that has left or is dead.
	if err := a.Leave(ctx); err != nil {
		t.Fatal(err)
	}
	claim(b, third, nil)
	beat(a)
	fifth := newGame()
	claim(b, fifth, store.ErrTooBusy)
	rdb.ZAdd(ctx, "servers", redis.Z{Member: rdb.ZRange(ctx, "servers", 0, -1).Val()[1], Score: 1})
	claim(b, fifth, nil)
}

func TestComputerPlaysManyGamesAtOnce(t *testing.T) {
	live, rdb := server(t)
	ctx := t.Context()
	level, _ := bot.ByName("easy")
	first, second := liveGame("ann", level.UserID), liveGame(level.UserID, "ben")
	for _, g := range []store.LiveGame{first, second} {
		if err := live.StartGame(ctx, g, store.FromComputer); err != nil {
			t.Fatal(err)
		}
	}
	if err := live.StartGame(ctx, liveGame("ann", level.UserID), store.FromComputer); !errors.Is(err, store.ErrPlaying) {
		t.Errorf("second game for ann: got %v, want ErrPlaying", err)
	}
	if err := live.EndGame(ctx, first.ID, "ann", level.UserID); err != nil {
		t.Fatal(err)
	}
	if id, _ := live.UserGame(ctx, "ben"); id != second.ID {
		t.Errorf("ben's game is %q, want %q", id, second.ID)
	}
	if err := live.EndGame(ctx, second.ID, level.UserID, "ben"); err != nil {
		t.Fatal(err)
	}
	if n := rdb.DBSize(ctx).Val(); n != 0 {
		t.Errorf("%d keys left: %v", n, rdb.Keys(ctx, "*").Val())
	}
}

func TestEngineJobs(t *testing.T) {
	live, _ := server(t)
	ctx := t.Context()
	level, _ := bot.ByName("easy")
	g := liveGame("ann", level.UserID)
	g.Position.Moves = []string{"e2e4"}
	if err := live.StartGame(ctx, g, store.FromComputer); err != nil {
		t.Fatal(err)
	}
	old := store.EngineJob{GameID: g.ID, UserID: level.UserID, Moves: []string{}}
	job := store.EngineJob{GameID: g.ID, UserID: level.UserID, Moves: g.Position.Moves}
	over := store.EngineJob{GameID: "over", UserID: level.UserID, Moves: g.Position.Moves}
	for _, j := range []store.EngineJob{old, job, over, job, old} {
		if err := live.PushJob(ctx, j); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := live.PendingJobs(ctx); err != nil || n != 3 {
		t.Errorf("PendingJobs = %d, %v; want 3 without the repeated ones", n, err)
	}
	for _, want := range []struct {
		job store.EngineJob
		ok  bool
	}{{old, false}, {job, true}, {over, false}, {store.EngineJob{}, false}} {
		if got, ok, err := live.NextJob(ctx); err != nil || ok != want.ok || !reflect.DeepEqual(got, want.job) {
			t.Errorf("NextJob = %+v, %v, %v; want %+v, %v", got, ok, err, want.job, want.ok)
		}
	}

	if on, err := live.EngineAlive(ctx); err != nil || on {
		t.Errorf("EngineAlive = %v, %v without a worker", on, err)
	}
	if err := live.EngineBeat(ctx); err != nil {
		t.Fatal(err)
	}
	if on, err := live.EngineAlive(ctx); err != nil || !on {
		t.Errorf("EngineAlive = %v, %v with a worker", on, err)
	}
}

func TestRenewingIsAHeartbeat(t *testing.T) {
	live, rdb := server(t)
	ctx := t.Context()
	join(t, live, "w", "b")
	g := liveGame("w", "b")
	if err := live.StartGame(ctx, g, store.FromQueue); err != nil {
		t.Fatal(err)
	}
	if _, _, err := live.ClaimGame(ctx, g.ID); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	if _, err := live.RenewGames(ctx, g.ID); err != nil {
		t.Fatal(err)
	}
	beat, _ := rdb.HGet(ctx, "game:"+g.ID, "heartbeat_at").Int64()
	started, _ := rdb.HGet(ctx, "game:"+g.ID, "turn_started_at").Int64()
	if d := beat - started; d < 100 || d > 5000 {
		t.Errorf("the heartbeat is %d ms after the start of the turn, want about 100", d)
	}

	other := store.NewLive(rdb, "s2")
	if _, err := other.RenewGames(ctx, g.ID); err != nil {
		t.Fatal(err)
	}
	if now, _ := rdb.HGet(ctx, "game:"+g.ID, "heartbeat_at").Int64(); now != beat {
		t.Error("a server that does not own the game stamped a heartbeat")
	}
}

func TestStartGameTakesBothPlayersOrNeither(t *testing.T) {
	live, _ := server(t)
	ctx := t.Context()
	online(t, live, "a", "b", "c")
	join(t, live, "a", "b", "c")
	if err := live.StartGame(ctx, liveGame("a", "gone"), store.FromQueue); !errors.Is(err, store.ErrNotQueued) {
		t.Fatalf("got %v, want ErrNotQueued", err)
	}
	if got := queued(t, live); !slices.Equal(got, []string{"a", "b", "c"}) {
		t.Fatalf("queue is %v after a failed match, want a, b and c", got)
	}

	if err := live.StartGame(ctx, liveGame("a", "b"), store.FromQueue); err != nil {
		t.Fatal(err)
	}
	if got := queued(t, live); !slices.Equal(got, []string{"c"}) {
		t.Errorf("queue is %v, want only c", got)
	}
	if err := live.StartGame(ctx, liveGame("c", "a"), store.FromInvite); !errors.Is(err, store.ErrPlaying) {
		t.Errorf("second game for a: got %v, want ErrPlaying", err)
	}
	if err := live.JoinQueue(ctx, "5+0", store.Waiting{UserID: "a"}, noMessage); !errors.Is(err, store.ErrPlaying) {
		t.Errorf("queueing while playing: got %v, want ErrPlaying", err)
	}
	if err := live.CreateInvite(ctx, store.Invite{ID: "i", HostID: "a"}, nil, noMessage); !errors.Is(err, store.ErrPlaying) {
		t.Errorf("inviting while playing: got %v, want ErrPlaying", err)
	}
}

// Many matchers race to pair the same player: exactly one may win.
func TestNoOneIsMatchedTwice(t *testing.T) {
	live, _ := server(t)
	players := []string{"popular"}
	for i := range 20 {
		players = append(players, fmt.Sprintf("other-%d", i))
	}
	online(t, live, players...)
	join(t, live, players...)
	var started atomic.Int64
	var wg sync.WaitGroup
	for _, other := range players[1:] {
		g := liveGame("popular", other)
		wg.Go(func() {
			switch err := live.StartGame(t.Context(), g, store.FromQueue); {
			case err == nil:
				started.Add(1)
			case !errors.Is(err, store.ErrPlaying) && !errors.Is(err, store.ErrNotQueued):
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if started.Load() != 1 {
		t.Errorf("%d games started, want 1", started.Load())
	}
	if got := queued(t, live); len(got) != 19 {
		t.Errorf("%d players still wait, want 19", len(got))
	}
}

func TestQueue(t *testing.T) {
	live, rdb := server(t)
	ctx := t.Context()
	bus := online(t, live, "a", "b")
	first := store.Waiting{UserID: "a", Rating: 1234, Joined: time.UnixMilli(5000)}
	again := first
	again.Joined = time.UnixMilli(9000)
	for _, w := range []store.Waiting{first, again, {UserID: "b", Rating: 1300, Joined: time.UnixMilli(1)}} {
		if err := live.JoinQueue(ctx, "5+0", w, noMessage); err != nil {
			t.Fatal(err)
		}
	}
	bus.Unsubscribe(store.ChannelUser("b")) // b disconnects
	waitOffline(t, live, "b")
	if q, err := live.Queue(ctx, "5+0"); err != nil || !slices.Equal(q, []store.Waiting{first}) {
		t.Errorf("Queue = %+v, %v; want %+v", q, err, first)
	}
	if err := live.LeaveQueue(ctx, "5+0", "a"); err != nil {
		t.Fatal(err)
	}
	if n := rdb.DBSize(ctx).Val(); n != 0 {
		t.Errorf("%d keys left after leaving", n)
	}
}

func waitOffline(t *testing.T, live *store.Live, user string) {
	t.Helper()
	for range 500 {
		on, err := live.Online(t.Context(), user)
		if err != nil {
			t.Fatal(err)
		}
		if !on {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("%s is still online", user)
}

// A player waits for one thing at a time: an invite or the queue.
func TestInvites(t *testing.T) {
	live, rdb := server(t)
	ctx := t.Context()
	online(t, live, "host", "guest")
	create := func(id string) store.Invite {
		t.Helper()
		inv := store.Invite{ID: id, HostID: "host", TimeControl: "5+0"}
		if err := live.CreateInvite(ctx, inv, []string{"5+0"}, noMessage); err != nil {
			t.Fatal(err)
		}
		return inv
	}
	gone := func(id string) {
		t.Helper()
		if _, err := live.GetInvite(ctx, id); !errors.Is(err, store.ErrNoInvite) {
			t.Errorf("invite %s: got %v, want ErrNoInvite", id, err)
		}
	}

	join(t, live, "host")
	create("one")
	if got := queued(t, live); len(got) != 0 {
		t.Errorf("queue is %v after inviting, want nobody", got)
	}
	two := create("two")
	gone("one")
	if got, err := live.GetInvite(ctx, "two"); err != nil || got != two {
		t.Errorf("GetInvite = %+v, %v; want %+v", got, err, two)
	}
	join(t, live, "host")
	gone("two")

	g := liveGame("host", "guest")
	if err := live.StartGame(ctx, g, store.FromInvite); !errors.Is(err, store.ErrNoInvite) {
		t.Errorf("starting without an invite: got %v, want ErrNoInvite", err)
	}
	create(g.ID)
	if err := live.StartGame(ctx, g, store.FromInvite); err != nil {
		t.Fatal(err)
	}
	gone(g.ID)
	if err := live.EndGame(ctx, g.ID, "host", "guest"); err != nil {
		t.Fatal(err)
	}
	if n := rdb.DBSize(ctx).Val(); n != 0 {
		t.Errorf("%d keys left: %v", n, rdb.Keys(ctx, "*").Val())
	}
}

func TestOneServerLeads(t *testing.T) {
	a, rdb := server(t)
	b := store.NewLive(rdb, "s2")
	check := func(l *store.Live, want bool) {
		t.Helper()
		if got, err := l.Lead(t.Context()); err != nil || got != want {
			t.Fatalf("Lead = %v, %v; want %v", got, err, want)
		}
	}
	check(a, true)
	check(b, false)
	check(a, true)
	if err := b.StopLeading(t.Context()); err != nil { // not the leader: no effect
		t.Fatal(err)
	}
	check(b, false)
	if err := a.StopLeading(t.Context()); err != nil {
		t.Fatal(err)
	}
	check(b, true)
	check(a, false)
}

func TestBus(t *testing.T) {
	live, rdb := server(t)
	ctx := t.Context()
	got := make(chan string, 10)
	restored := make(chan string, 10)
	bus := live.OpenBus(
		func(m store.Message) { got <- m.Channel + "=" + string(m.Payload) },
		func(channel string) { restored <- channel })
	defer bus.Close()
	want := func(ch chan string, want string) {
		t.Helper()
		select {
		case s := <-ch:
			if s != want {
				t.Fatalf("got %q, want %q", s, want)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("nothing arrived, want %q", want)
		}
	}
	publish := func(channel, payload string) {
		t.Helper()
		if err := live.Publish(ctx, store.Message{Channel: channel, Payload: []byte(payload)}); err != nil {
			t.Fatal(err)
		}
	}

	// Two users of one channel, such as two tabs: it stays until both leave.
	for range 2 {
		if err := bus.Subscribe(ctx, "a"); err != nil {
			t.Fatal(err)
		}
	}
	bus.Unsubscribe("a")
	publish("a", "1")
	want(got, "a=1")

	// After a lost connection the channel comes back and we hear about it.
	if err := rdb.ClientKillByFilter(ctx, "TYPE", "pubsub").Err(); err != nil {
		t.Fatal(err)
	}
	want(restored, "a")
	publish("a", "2")
	want(got, "a=2")
}
