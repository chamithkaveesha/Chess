package store

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
)

var (
	// ErrPlaying means a player already has a running game.
	ErrPlaying = errors.New("player is already in a game")
	// ErrNotQueued means a player left the queue before being matched.
	ErrNotQueued = errors.New("player is not in the queue")
)

const (
	keyActive = "games:active" // set of running game ids
	keyJoined = "mm:joined"    // hash: player id -> join time in ms
)

func keyGame(id string) string         { return "game:" + id }
func keyUserGame(userID string) string { return "user:" + userID + ":game" }
func keyQueue(tc string) string        { return "mm:queue:" + tc }

// LiveGame is a running game as stored in Redis.
type LiveGame struct {
	ID          string
	TimeControl string
	White       User // ratings are from the start of the game
	Black       User
	StartedAt   time.Time
	Position    LivePosition
}

// LivePosition is the part of a game that changes with every move.
type LivePosition struct {
	FEN   string
	Moves []string // UCI
	White time.Duration
	Black time.Duration
	At    time.Time // when the clocks showed these times
}

// Waiting is a player in the matchmaking queue.
type Waiting struct {
	UserID string
	Rating int
	Joined time.Time
}

// Live holds what is happening right now: running games and the queue.
type Live struct {
	rdb *redis.Client
}

func NewLive(rdb *redis.Client) *Live { return &Live{rdb: rdb} }

// startGame records a game, claims both players for it and takes them out of
// the queue. It does all of that or nothing, so no one is matched twice.
//
// KEYS: game, games:active, both players' game keys, queue, mm:joined
// ARGV: game id, both player ids, "1" if both must be queued, then the fields
// and values of the game hash
var startGame = redis.NewScript(`
if redis.call('EXISTS', KEYS[3], KEYS[4]) > 0 then
	return 'playing'
end
if ARGV[4] == '1' and not (redis.call('ZSCORE', KEYS[5], ARGV[2]) and redis.call('ZSCORE', KEYS[5], ARGV[3])) then
	return 'not_queued'
end
redis.call('ZREM', KEYS[5], ARGV[2], ARGV[3])
redis.call('HDEL', KEYS[6], ARGV[2], ARGV[3])
redis.call('HSET', KEYS[1], unpack(ARGV, 5))
redis.call('SADD', KEYS[2], ARGV[1])
redis.call('SET', KEYS[3], ARGV[1])
redis.call('SET', KEYS[4], ARGV[1])
return 'ok'
`)

// StartGame returns ErrPlaying if a player already has a game, and, for a
// matched pair, ErrNotQueued if one of them has left the queue.
func (l *Live) StartGame(ctx context.Context, g LiveGame, matched bool) error {
	args := []any{g.ID, g.White.ID, g.Black.ID, matched}
	args = append(args,
		"tc", g.TimeControl,
		"started_at", g.StartedAt.UnixMilli(),
		"white_id", g.White.ID, "white_name", g.White.Name, "white_rating", g.White.Rating,
		"black_id", g.Black.ID, "black_name", g.Black.Name, "black_rating", g.Black.Rating,
	)
	args = append(args, positionFields(g.Position)...)
	res, err := startGame.Run(ctx, l.rdb, []string{
		keyGame(g.ID), keyActive, keyUserGame(g.White.ID), keyUserGame(g.Black.ID),
		keyQueue(g.TimeControl), keyJoined,
	}, args...).Text()
	switch {
	case err != nil:
		return fmt.Errorf("start game: %w", err)
	case res == "playing":
		return ErrPlaying
	case res == "not_queued":
		return ErrNotQueued
	}
	return nil
}

// SavePosition stores the position after a move.
func (l *Live) SavePosition(ctx context.Context, gameID string, p LivePosition) error {
	if err := l.rdb.HSet(ctx, keyGame(gameID), positionFields(p)...).Err(); err != nil {
		return fmt.Errorf("save position: %w", err)
	}
	return nil
}

func positionFields(p LivePosition) []any {
	return []any{
		"fen", p.FEN,
		"moves", strings.Join(p.Moves, " "),
		"ply", len(p.Moves),
		"white_ms", p.White.Milliseconds(),
		"black_ms", p.Black.Milliseconds(),
		"turn_started_at", p.At.UnixMilli(),
	}
}

// endGame removes a game. It frees a player only if they are still in this
// game, so a late retry cannot free them from their next one.
var endGame = redis.NewScript(`
for i = 3, 4 do
	if redis.call('GET', KEYS[i]) == ARGV[1] then
		redis.call('DEL', KEYS[i])
	end
end
redis.call('SREM', KEYS[2], ARGV[1])
redis.call('DEL', KEYS[1])
return 'ok'
`)

// EndGame removes a finished game and frees its players.
func (l *Live) EndGame(ctx context.Context, gameID, whiteID, blackID string) error {
	err := endGame.Run(ctx, l.rdb, []string{
		keyGame(gameID), keyActive, keyUserGame(whiteID), keyUserGame(blackID),
	}, gameID).Err()
	if err != nil {
		return fmt.Errorf("end game: %w", err)
	}
	return nil
}

// UserGame returns the id of the user's running game, or "".
func (l *Live) UserGame(ctx context.Context, userID string) (string, error) {
	id, err := l.rdb.Get(ctx, keyUserGame(userID)).Result()
	if err != nil && !errors.Is(err, redis.Nil) {
		return "", fmt.Errorf("user's game: %w", err)
	}
	return id, nil
}

// ActiveGames returns the ids of all running games.
func (l *Live) ActiveGames(ctx context.Context) ([]string, error) {
	ids, err := l.rdb.SMembers(ctx, keyActive).Result()
	if err != nil {
		return nil, fmt.Errorf("active games: %w", err)
	}
	return ids, nil
}

// LoadGame returns ErrNotFound if there is no such game.
func (l *Live) LoadGame(ctx context.Context, id string) (LiveGame, error) {
	h, err := l.rdb.HGetAll(ctx, keyGame(id)).Result()
	if err != nil {
		return LiveGame{}, fmt.Errorf("load game: %w", err)
	}
	if len(h) == 0 {
		return LiveGame{}, ErrNotFound
	}
	var bad error
	number := func(field string) int64 {
		n, err := strconv.ParseInt(h[field], 10, 64)
		if err != nil {
			bad = errors.Join(bad, fmt.Errorf("load game %s: field %s: %w", id, field, err))
		}
		return n
	}
	ms := func(field string) time.Duration { return time.Duration(number(field)) * time.Millisecond }
	g := LiveGame{
		ID:          id,
		TimeControl: h["tc"],
		White:       User{ID: h["white_id"], Name: h["white_name"], Rating: int(number("white_rating"))},
		Black:       User{ID: h["black_id"], Name: h["black_name"], Rating: int(number("black_rating"))},
		StartedAt:   time.UnixMilli(number("started_at")),
		Position: LivePosition{
			FEN:   h["fen"],
			Moves: strings.Fields(h["moves"]),
			White: ms("white_ms"),
			Black: ms("black_ms"),
			At:    time.UnixMilli(number("turn_started_at")),
		},
	}
	return g, bad
}

// joinQueue adds a player to the queue. Joining again keeps their place.
var joinQueue = redis.NewScript(`
if redis.call('EXISTS', KEYS[1]) == 1 then
	return 'playing'
end
redis.call('ZADD', KEYS[2], ARGV[2], ARGV[1])
redis.call('HSETNX', KEYS[3], ARGV[1], ARGV[3])
return 'ok'
`)

// JoinQueue returns ErrPlaying if the player has a running game.
func (l *Live) JoinQueue(ctx context.Context, tc string, w Waiting) error {
	res, err := joinQueue.Run(ctx, l.rdb,
		[]string{keyUserGame(w.UserID), keyQueue(tc), keyJoined},
		w.UserID, w.Rating, w.Joined.UnixMilli(),
	).Text()
	if err != nil {
		return fmt.Errorf("join queue: %w", err)
	}
	if res == "playing" {
		return ErrPlaying
	}
	return nil
}

// LeaveQueue does nothing if the player is not in the queue.
func (l *Live) LeaveQueue(ctx context.Context, tc, userID string) error {
	_, err := l.rdb.TxPipelined(ctx, func(p redis.Pipeliner) error {
		p.ZRem(ctx, keyQueue(tc), userID)
		p.HDel(ctx, keyJoined, userID)
		return nil
	})
	if err != nil {
		return fmt.Errorf("leave queue: %w", err)
	}
	return nil
}

// Queue returns everyone waiting for this time control.
func (l *Live) Queue(ctx context.Context, tc string) ([]Waiting, error) {
	members, err := l.rdb.ZRangeWithScores(ctx, keyQueue(tc), 0, -1).Result()
	if err != nil {
		return nil, fmt.Errorf("read queue: %w", err)
	}
	if len(members) == 0 {
		return nil, nil
	}
	ids := make([]string, len(members))
	for i, m := range members {
		ids[i] = m.Member.(string)
	}
	joined, err := l.rdb.HMGet(ctx, keyJoined, ids...).Result()
	if err != nil {
		return nil, fmt.Errorf("read queue: %w", err)
	}
	var waiting []Waiting
	for i, m := range members {
		s, ok := joined[i].(string)
		if !ok {
			continue // left the queue between the two reads
		}
		at, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("read queue: join time of %s: %w", ids[i], err)
		}
		waiting = append(waiting, Waiting{UserID: ids[i], Rating: int(m.Score), Joined: time.UnixMilli(at)})
	}
	return waiting, nil
}
