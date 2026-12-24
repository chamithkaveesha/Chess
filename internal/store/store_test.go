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
	db, _, _ := testenv.Open(t)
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
	db, _, _ := testenv.Open(t)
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

func TestFinishGameChangesNothingOnFailure(t *testing.T) {
	db, _, _ := testenv.Open(t)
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
	db, _, _ := testenv.Open(t)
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
			FEN: "start", Moves: []string{}, White: 5 * time.Minute, Black: 5 * time.Minute, At: at,
		},
	}
}

func join(t *testing.T, live *store.Live, users ...string) {
	t.Helper()
	for _, u := range users {
		if err := live.JoinQueue(t.Context(), "5+0", store.Waiting{UserID: u, Rating: 1200, Joined: time.UnixMilli(1000)}); err != nil {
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
	_, live, rdb := testenv.Open(t)
	ctx := t.Context()
	g := liveGame("w", "b")
	if err := live.StartGame(ctx, g, false); err != nil {
		t.Fatal(err)
	}
	if got, err := live.LoadGame(ctx, g.ID); err != nil || !reflect.DeepEqual(got, g) {
		t.Fatalf("LoadGame = %+v, %v; want %+v", got, err, g)
	}

	g.Position = store.LivePosition{
		FEN: "later", Moves: []string{"e2e4", "e7e5"},
		White: 299 * time.Second, Black: 298 * time.Second, At: g.StartedAt.Add(3 * time.Second),
	}
	if err := live.SavePosition(ctx, g.ID, g.Position); err != nil {
		t.Fatal(err)
	}
	if got, err := live.LoadGame(ctx, g.ID); err != nil || !reflect.DeepEqual(got, g) {
		t.Fatalf("after a move LoadGame = %+v, %v; want %+v", got, err, g)
	}
	if ids, err := live.ActiveGames(ctx); err != nil || !slices.Equal(ids, []string{g.ID}) {
		t.Errorf("ActiveGames = %v, %v", ids, err)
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
	if _, err := live.LoadGame(ctx, g.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("LoadGame after the end: got %v, want ErrNotFound", err)
	}

	// Ending it again must not touch the players' next game.
	next := liveGame("w", "b")
	if err := live.StartGame(ctx, next, false); err != nil {
		t.Fatal(err)
	}
	if err := live.EndGame(ctx, g.ID, "w", "b"); err != nil {
		t.Fatal(err)
	}
	if id, _ := live.UserGame(ctx, "w"); id != next.ID {
		t.Errorf("a late EndGame freed the player from the next game")
	}
}

func TestStartGameTakesBothPlayersOrNeither(t *testing.T) {
	_, live, _ := testenv.Open(t)
	ctx := t.Context()

	join(t, live, "a", "b", "c")
	if err := live.StartGame(ctx, liveGame("a", "gone"), true); !errors.Is(err, store.ErrNotQueued) {
		t.Fatalf("got %v, want ErrNotQueued", err)
	}
	if got := queued(t, live); !slices.Equal(got, []string{"a", "b", "c"}) {
		t.Fatalf("queue is %v after a failed match, want a, b and c", got)
	}

	if err := live.StartGame(ctx, liveGame("a", "b"), true); err != nil {
		t.Fatal(err)
	}
	if got := queued(t, live); !slices.Equal(got, []string{"c"}) {
		t.Errorf("queue is %v, want only c", got)
	}
	if err := live.StartGame(ctx, liveGame("c", "a"), false); !errors.Is(err, store.ErrPlaying) {
		t.Errorf("second game for a: got %v, want ErrPlaying", err)
	}
	if err := live.JoinQueue(ctx, "5+0", store.Waiting{UserID: "a"}); !errors.Is(err, store.ErrPlaying) {
		t.Errorf("queueing while playing: got %v, want ErrPlaying", err)
	}
}

// Many matchers race to pair the same player: exactly one may win.
func TestNoOneIsMatchedTwice(t *testing.T) {
	_, live, _ := testenv.Open(t)
	join(t, live, "popular")
	var started atomic.Int64
	var wg sync.WaitGroup
	for i := range 20 {
		other := fmt.Sprintf("other-%d", i)
		join(t, live, other)
		wg.Go(func() {
			switch err := live.StartGame(t.Context(), liveGame("popular", other), true); {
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
	_, live, rdb := testenv.Open(t)
	ctx := t.Context()
	first := store.Waiting{UserID: "a", Rating: 1234, Joined: time.UnixMilli(5000)}
	again := first
	again.Joined = time.UnixMilli(9000)
	for _, w := range []store.Waiting{first, again} {
		if err := live.JoinQueue(ctx, "5+0", w); err != nil {
			t.Fatal(err)
		}
	}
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
