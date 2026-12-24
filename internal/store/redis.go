package store

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/chamithkaveesha/Chess/internal/bot"
)

var (
	// ErrPlaying means a player already has a running game.
	ErrPlaying = errors.New("player is already in a game")
	// ErrNotQueued means a player left the queue before being matched.
	ErrNotQueued = errors.New("player is not in the queue")
	// ErrNoInvite means an invite was used, replaced or has expired.
	ErrNoInvite = errors.New("invite does not exist")
	// ErrNotOwner means another server runs the game now, or it has ended.
	ErrNotOwner = errors.New("this server does not own the game")
	// ErrTooBusy means another server has fewer games and should take this one.
	ErrTooBusy = errors.New("another server has fewer games")
)

const (
	keyActive = "games:active" // set of running game ids
	keyJoined = "mm:joined"    // hash: player id -> join time in ms
	keyLeader = "mm:leader"    // the server that runs the matchmaker
	// keyServers is a sorted set of the servers that take games, by the time they
	// were last heard of. The games of each are in the set server:{name}:games.
	keyServers = "servers"

	inviteTTL = time.Hour
	aliveFor  = 3 * time.Second // after the last Beat
)

func keyGame(id string) string           { return "game:" + id }
func keyOwner(gameID string) string      { return "game:" + gameID + ":owner" }
func keyUserGame(userID string) string   { return "user:" + userID + ":game" }
func keyUserInvite(userID string) string { return "user:" + userID + ":invite" }
func keyInvite(id string) string         { return "invite:" + id }
func keyQueue(tc string) string          { return "mm:queue:" + tc }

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
	Moves []string      // UCI
	White time.Duration // time left, as of when the position is stored
	Black time.Duration
}

// Crash describes the owner that a game was taken over from.
type Crash struct {
	Server string
	Silent time.Duration // since its last heartbeat
}

// Waiting is a player in the matchmaking queue.
type Waiting struct {
	UserID string
	Rating int
	Joined time.Time
}

// Invite is a game waiting for the second player to open a link.
type Invite struct {
	ID          string
	HostID      string
	TimeControl string
}

// Live holds what is happening right now, for all servers: running games, who
// owns them, invites and the queue.
//
// Scripts that change several keys build some key names themselves, so this
// needs a single Redis, not a Redis Cluster.
type Live struct {
	rdb *redis.Client
	me  string // this process, as the owner of leases

	// How long leases last unless renewed.
	OwnerTTL  time.Duration
	LeaderTTL time.Duration
}

// NewLive returns the store for one server. The name is for people reading the
// leases: a random part keeps a restarted server from taking itself for its
// former self.
func NewLive(rdb *redis.Client, server string) *Live {
	return &Live{
		rdb:       rdb,
		me:        server + "/" + rand.Text(),
		OwnerTTL:  10 * time.Second,
		LeaderTTL: 3 * time.Second,
	}
}

// StartFrom says what must hold for a game to start.
type StartFrom string

const (
	FromQueue  StartFrom = "queue"  // both players are in the queue
	FromInvite StartFrom = "invite" // there is an invite with the game's id
	// FromComputer means one of the players is the computer. It can play many
	// games at once.
	FromComputer StartFrom = "computer"
)

// luaNow sets now to the time in ms. Clocks are only ever compared with Redis'
// own time, as the servers' clocks may differ.
const luaNow = `
local t = redis.call('TIME')
local now = t[1] * 1000 + math.floor(t[2] / 1000)
`

// startGame records a game and claims both players for it. It takes them out
// of the queue and removes their invites. It does all of that or nothing, so
// no one is matched twice.
//
// KEYS: game, games:active, both players' game keys, queue, mm:joined, invite,
// both players' invite keys
// ARGV: game id, both player ids, StartFrom, the computer's id or ”, then the
// fields and values of the game hash
var startGame = redis.NewScript(luaNow + `
for i = 2, 3 do
	if ARGV[i] ~= ARGV[5] and redis.call('EXISTS', KEYS[i + 1]) == 1 then
		return 'playing'
	end
end
if ARGV[4] == 'queue' and not (redis.call('ZSCORE', KEYS[5], ARGV[2]) and redis.call('ZSCORE', KEYS[5], ARGV[3])) then
	return 'not_queued'
end
if ARGV[4] == 'invite' and redis.call('EXISTS', KEYS[7]) == 0 then
	return 'no_invite'
end
redis.call('ZREM', KEYS[5], ARGV[2], ARGV[3])
redis.call('HDEL', KEYS[6], ARGV[2], ARGV[3])
for i = 8, 9 do
	local invite = redis.call('GET', KEYS[i])
	if invite then
		redis.call('DEL', KEYS[i], 'invite:' .. invite)
	end
end
redis.call('HSET', KEYS[1], 'turn_started_at', now, 'heartbeat_at', now, unpack(ARGV, 6))
redis.call('SADD', KEYS[2], ARGV[1])
for i = 2, 3 do
	if ARGV[i] ~= ARGV[5] then
		redis.call('SET', KEYS[i + 1], ARGV[1])
	end
end
return 'ok'
`)

// StartGame records a new game, which then needs an owner: see ClaimGame. It
// returns ErrPlaying, ErrNotQueued or ErrNoInvite if the game cannot start.
func (l *Live) StartGame(ctx context.Context, g LiveGame, from StartFrom) error {
	computer := ""
	for _, id := range []string{g.White.ID, g.Black.ID} {
		if _, ok := bot.ByUserID(id); ok {
			computer = id
		}
	}
	args := []any{
		g.ID, g.White.ID, g.Black.ID, string(from), computer,
		"tc", g.TimeControl,
		"started_at", g.StartedAt.UnixMilli(),
		"white_id", g.White.ID, "white_name", g.White.Name, "white_rating", g.White.Rating,
		"black_id", g.Black.ID, "black_name", g.Black.Name, "black_rating", g.Black.Rating,
	}
	args = append(args, positionFields(g.Position)...)
	res, err := startGame.Run(ctx, l.rdb, []string{
		keyGame(g.ID), keyActive, keyUserGame(g.White.ID), keyUserGame(g.Black.ID),
		keyQueue(g.TimeControl), keyJoined,
		keyInvite(g.ID), keyUserInvite(g.White.ID), keyUserInvite(g.Black.ID),
	}, args...).Text()
	switch {
	case err != nil:
		return fmt.Errorf("start game: %w", err)
	case res == "playing":
		return ErrPlaying
	case res == "not_queued":
		return ErrNotQueued
	case res == "no_invite":
		return ErrNoInvite
	}
	return nil
}

// claimGame takes the lease of a running game that has no owner.
//
// It charges the side to move for the time until the last heartbeat, and
// nobody for the time without an owner. The turn starts again now, so that the
// next claim does not charge for the same time, or for this outage.
//
// It returns nothing if there is nothing to claim. Otherwise it returns the
// former owner, or ” if the game is new or was released, and the time since
// the last heartbeat.
//
// If asked to, it leaves the game to a live server that has fewer games. Then it
// returns only 'busy'.
//
// KEYS: games:active, lease, game, servers
// ARGV: game id, this server, TTL in ms, 1 to leave it to a less busy server,
// how long a server counts as alive in ms
var claimGame = redis.NewScript(luaNow + `
if redis.call('SISMEMBER', KEYS[1], ARGV[1]) == 0 then
	return {}
end
if redis.call('EXISTS', KEYS[2]) == 1 then
	return {}
end
if ARGV[4] == '1' then
	redis.call('ZREMRANGEBYSCORE', KEYS[4], '-inf', now - ARGV[5])
	local mine = redis.call('SCARD', 'server:' .. ARGV[2] .. ':games')
	for _, server in ipairs(redis.call('ZRANGE', KEYS[4], 0, -1)) do
		if redis.call('SCARD', 'server:' .. server .. ':games') < mine then
			return {'busy'}
		end
	end
end
redis.call('SET', KEYS[2], ARGV[2], 'PX', ARGV[3])
local g = redis.call('HMGET', KEYS[3], 'ply', 'turn_started_at', 'heartbeat_at', 'owner')
local ply, started, beat = tonumber(g[1]), tonumber(g[2]), tonumber(g[3])
local silent = 0
if ply and started and beat then
	local clock = ply % 2 == 0 and 'white_ms' or 'black_ms'
	local left = tonumber(redis.call('HGET', KEYS[3], clock))
	if left then
		redis.call('HSET', KEYS[3], clock, math.max(0, left - math.max(0, beat - started)))
	end
	silent = math.max(0, now - beat)
end
redis.call('HSET', KEYS[3], 'turn_started_at', now, 'heartbeat_at', now, 'owner', ARGV[2])
if g[4] then
	redis.call('SREM', 'server:' .. g[4] .. ':games', ARGV[1])
end
redis.call('SADD', 'server:' .. ARGV[2] .. ':games', ARGV[1])
return {g[4] or '', tostring(silent)}
`)

// ClaimGame makes this server the owner of a game. For each game only one
// server can succeed; the others get ErrNotOwner. If the former owner did not
// release the game, crash says who it was.
func (l *Live) ClaimGame(ctx context.Context, id string) (g LiveGame, crash *Crash, err error) {
	return l.claim(ctx, id, false)
}

// ClaimGameIfLeastBusy is like ClaimGame, but returns ErrTooBusy if a live
// server has fewer games. If all servers use it, the games are spread evenly.
func (l *Live) ClaimGameIfLeastBusy(ctx context.Context, id string) (g LiveGame, crash *Crash, err error) {
	return l.claim(ctx, id, true)
}

func (l *Live) claim(ctx context.Context, id string, ifLeastBusy bool) (g LiveGame, crash *Crash, err error) {
	res, err := claimGame.Run(ctx, l.rdb, []string{keyActive, keyOwner(id), keyGame(id), keyServers},
		id, l.me, l.OwnerTTL.Milliseconds(), ifLeastBusy, aliveFor.Milliseconds()).StringSlice()
	if err != nil {
		return LiveGame{}, nil, fmt.Errorf("claim game: %w", err)
	}
	switch len(res) {
	case 0:
		return LiveGame{}, nil, ErrNotOwner
	case 1:
		return LiveGame{}, nil, ErrTooBusy
	}
	if res[0] != "" {
		ms, err := strconv.ParseInt(res[1], 10, 64)
		if err != nil {
			return LiveGame{}, nil, fmt.Errorf("claim game: %w", err)
		}
		server, _, _ := strings.Cut(res[0], "/")
		crash = &Crash{Server: server, Silent: time.Duration(ms) * time.Millisecond}
	}
	g, err = l.loadGame(ctx, id)
	return g, crash, err
}

var beat = redis.NewScript(luaNow + `
redis.call('ZADD', KEYS[1], now, ARGV[1])
return 'ok'
`)

// Beat tells the other servers that this one is alive and takes games.
func (l *Live) Beat(ctx context.Context) error {
	if err := beat.Run(ctx, l.rdb, []string{keyServers}, l.me).Err(); err != nil {
		return fmt.Errorf("beat: %w", err)
	}
	return nil
}

// Leave tells the other servers that this one takes no more games.
func (l *Live) Leave(ctx context.Context) error {
	if err := l.rdb.ZRem(ctx, keyServers, l.me).Err(); err != nil {
		return fmt.Errorf("leave: %w", err)
	}
	return nil
}

// renewGames extends the leases that ARGV[1] still holds, stamps the
// heartbeats of those games and returns the positions of the others.
//
// KEYS: all leases, then the games in the same order
// ARGV: this server, TTL in ms
var renewGames = redis.NewScript(luaNow + `
local lost = {}
local n = #KEYS / 2
for i = 1, n do
	if redis.call('GET', KEYS[i]) == ARGV[1] then
		redis.call('PEXPIRE', KEYS[i], ARGV[2])
		redis.call('HSET', KEYS[n + i], 'heartbeat_at', now)
	else
		lost[#lost + 1] = i
	end
end
return lost
`)

// RenewGames extends this server's leases and records that it is alive. It
// returns the games that this server does not own any more.
func (l *Live) RenewGames(ctx context.Context, ids ...string) (lost []string, err error) {
	if len(ids) == 0 {
		return nil, nil
	}
	keys := make([]string, 2*len(ids))
	for i, id := range ids {
		keys[i], keys[len(ids)+i] = keyOwner(id), keyGame(id)
	}
	res, err := renewGames.Run(ctx, l.rdb, keys, l.me, l.OwnerTTL.Milliseconds()).Int64Slice()
	if err != nil {
		return nil, fmt.Errorf("renew leases: %w", err)
	}
	for _, i := range res {
		lost = append(lost, ids[i-1])
	}
	return lost, nil
}

var release = redis.NewScript(`
if redis.call('GET', KEYS[1]) == ARGV[1] then
	redis.call('DEL', KEYS[1])
end
return 'ok'
`)

// releaseGame also forgets the owner: the next one is not taking over from a
// crash.
var releaseGame = redis.NewScript(`
if redis.call('GET', KEYS[1]) == ARGV[1] then
	redis.call('DEL', KEYS[1])
	redis.call('HDEL', KEYS[2], 'owner')
	redis.call('SREM', 'server:' .. ARGV[1] .. ':games', ARGV[2])
end
return 'ok'
`)

// ReleaseGame gives up this server's lease, so that another can claim the game
// right away.
func (l *Live) ReleaseGame(ctx context.Context, id string) error {
	if err := releaseGame.Run(ctx, l.rdb, []string{keyOwner(id), keyGame(id)}, l.me, id).Err(); err != nil {
		return fmt.Errorf("release game: %w", err)
	}
	return nil
}

var unownedGames = redis.NewScript(`
local unowned = {}
for _, id in ipairs(redis.call('SMEMBERS', KEYS[1])) do
	if redis.call('EXISTS', 'game:' .. id .. ':owner') == 0 then
		unowned[#unowned + 1] = id
	end
end
return unowned
`)

// UnownedGames returns the running games that no server owns.
func (l *Live) UnownedGames(ctx context.Context) ([]string, error) {
	ids, err := unownedGames.Run(ctx, l.rdb, []string{keyActive}).StringSlice()
	if err != nil {
		return nil, fmt.Errorf("unowned games: %w", err)
	}
	return ids, nil
}

// savePosition writes only for the owner. This is the fence: a server that was
// paused, lost its lease and wakes up cannot overwrite the new owner's state.
var savePosition = redis.NewScript(luaNow + `
if redis.call('GET', KEYS[2]) ~= ARGV[1] then
	return 0
end
redis.call('HSET', KEYS[1], 'turn_started_at', now, 'heartbeat_at', now, unpack(ARGV, 2))
return 1
`)

// SavePosition stores the position, with the clocks as they are now. It returns ErrNotOwner, and
// changes nothing, if this server does not own the game.
func (l *Live) SavePosition(ctx context.Context, gameID string, p LivePosition) error {
	ok, err := savePosition.Run(ctx, l.rdb, []string{keyGame(gameID), keyOwner(gameID)},
		append([]any{l.me}, positionFields(p)...)...).Bool()
	if err != nil {
		return fmt.Errorf("save position: %w", err)
	}
	if !ok {
		return ErrNotOwner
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
	}
}

// endGame removes a game. It frees a player only if they are still in this
// game, so a late retry cannot free them from their next one.
var endGame = redis.NewScript(`
for i = 4, 5 do
	if redis.call('GET', KEYS[i]) == ARGV[1] then
		redis.call('DEL', KEYS[i])
	end
end
local owner = redis.call('HGET', KEYS[1], 'owner')
if owner then
	redis.call('SREM', 'server:' .. owner .. ':games', ARGV[1])
end
redis.call('SREM', KEYS[3], ARGV[1])
redis.call('DEL', KEYS[1], KEYS[2])
return 'ok'
`)

// EndGame removes a finished game and frees its players.
func (l *Live) EndGame(ctx context.Context, gameID, whiteID, blackID string) error {
	err := endGame.Run(ctx, l.rdb, []string{
		keyGame(gameID), keyOwner(gameID), keyActive, keyUserGame(whiteID), keyUserGame(blackID),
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

func (l *Live) loadGame(ctx context.Context, id string) (LiveGame, error) {
	h, err := l.rdb.HGetAll(ctx, keyGame(id)).Result()
	if err != nil {
		return LiveGame{}, fmt.Errorf("load game: %w", err)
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
		},
	}
	return g, bad
}

// createInvite replaces the host's invite and takes them out of the queues.
//
// KEYS: host's game key, host's invite key, new invite, mm:joined, queues
// ARGV: invite id, host id, time control, TTL in ms, channel, message
var createInvite = redis.NewScript(`
if redis.call('EXISTS', KEYS[1]) == 1 then
	return 'playing'
end
local old = redis.call('GET', KEYS[2])
if old then
	redis.call('DEL', 'invite:' .. old)
end
redis.call('HDEL', KEYS[4], ARGV[2])
for i = 5, #KEYS do
	redis.call('ZREM', KEYS[i], ARGV[2])
end
redis.call('HSET', KEYS[3], 'host', ARGV[2], 'tc', ARGV[3])
redis.call('PEXPIRE', KEYS[3], ARGV[4])
redis.call('SET', KEYS[2], ARGV[1], 'PX', ARGV[4])
redis.call('PUBLISH', ARGV[5], ARGV[6])
return 'ok'
`)

// CreateInvite stores an invite and publishes msg in the same step, so msg
// cannot arrive after the news of a game that starts from the invite. It
// returns ErrPlaying if the host has a running game.
func (l *Live) CreateInvite(ctx context.Context, inv Invite, queues []string, msg Message) error {
	keys := []string{keyUserGame(inv.HostID), keyUserInvite(inv.HostID), keyInvite(inv.ID), keyJoined}
	for _, tc := range queues {
		keys = append(keys, keyQueue(tc))
	}
	res, err := createInvite.Run(ctx, l.rdb, keys,
		inv.ID, inv.HostID, inv.TimeControl, inviteTTL.Milliseconds(), msg.Channel, msg.Payload).Text()
	if err != nil {
		return fmt.Errorf("create invite: %w", err)
	}
	if res == "playing" {
		return ErrPlaying
	}
	return nil
}

// GetInvite returns ErrNoInvite if there is no such invite.
func (l *Live) GetInvite(ctx context.Context, id string) (Invite, error) {
	h, err := l.rdb.HGetAll(ctx, keyInvite(id)).Result()
	if err != nil {
		return Invite{}, fmt.Errorf("get invite: %w", err)
	}
	if len(h) == 0 {
		return Invite{}, ErrNoInvite
	}
	return Invite{ID: id, HostID: h["host"], TimeControl: h["tc"]}, nil
}

// joinQueue adds a player to the queue and removes their invite. Joining again
// keeps their place.
//
// KEYS: player's game key, queue, mm:joined, player's invite key
// ARGV: player id, rating, time, channel, message
var joinQueue = redis.NewScript(`
if redis.call('EXISTS', KEYS[1]) == 1 then
	return 'playing'
end
local invite = redis.call('GET', KEYS[4])
if invite then
	redis.call('DEL', KEYS[4], 'invite:' .. invite)
end
redis.call('ZADD', KEYS[2], ARGV[2], ARGV[1])
redis.call('HSETNX', KEYS[3], ARGV[1], ARGV[3])
redis.call('PUBLISH', ARGV[4], ARGV[5])
return 'ok'
`)

// JoinQueue adds a player to the queue and publishes msg in the same step, so
// msg cannot arrive after the news of a match. It returns ErrPlaying if the
// player has a running game.
func (l *Live) JoinQueue(ctx context.Context, tc string, w Waiting, msg Message) error {
	res, err := joinQueue.Run(ctx, l.rdb,
		[]string{keyUserGame(w.UserID), keyQueue(tc), keyJoined, keyUserInvite(w.UserID)},
		w.UserID, w.Rating, w.Joined.UnixMilli(), msg.Channel, msg.Payload,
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

// readQueue drops the players who are not connected to any server and returns
// id, rating and join time of the others.
//
// KEYS: queue, mm:joined
// ARGV: prefix of the players' channels
var readQueue = redis.NewScript(`
local out = {}
local queue = redis.call('ZRANGE', KEYS[1], 0, -1, 'WITHSCORES')
for i = 1, #queue, 2 do
	local id = queue[i]
	if redis.call('PUBSUB', 'NUMSUB', ARGV[1] .. id)[2] == 0 then
		redis.call('ZREM', KEYS[1], id)
		redis.call('HDEL', KEYS[2], id)
	else
		out[#out + 1] = id
		out[#out + 1] = queue[i + 1]
		out[#out + 1] = redis.call('HGET', KEYS[2], id)
	end
end
return out
`)

// Queue returns everyone waiting for this time control. Players who have
// disconnected lose their place.
func (l *Live) Queue(ctx context.Context, tc string) ([]Waiting, error) {
	res, err := readQueue.Run(ctx, l.rdb, []string{keyQueue(tc), keyJoined}, userChannelPrefix).StringSlice()
	if err != nil {
		return nil, fmt.Errorf("read queue: %w", err)
	}
	var waiting []Waiting
	for i := 0; i+2 < len(res); i += 3 {
		rating, err1 := strconv.Atoi(res[i+1])
		joined, err2 := strconv.ParseInt(res[i+2], 10, 64)
		if err := errors.Join(err1, err2); err != nil {
			return nil, fmt.Errorf("read queue: player %s: %w", res[i], err)
		}
		waiting = append(waiting, Waiting{UserID: res[i], Rating: rating, Joined: time.UnixMilli(joined)})
	}
	return waiting, nil
}

var lead = redis.NewScript(`
if redis.call('GET', KEYS[1]) == ARGV[1] then
	redis.call('PEXPIRE', KEYS[1], ARGV[2])
	return 1
end
if redis.call('SET', KEYS[1], ARGV[1], 'NX', 'PX', ARGV[2]) then
	return 1
end
return 0
`)

// Lead takes or renews the lease of the matchmaker and reports whether this
// server holds it.
func (l *Live) Lead(ctx context.Context) (bool, error) {
	ok, err := lead.Run(ctx, l.rdb, []string{keyLeader}, l.me, l.LeaderTTL.Milliseconds()).Bool()
	if err != nil {
		return false, fmt.Errorf("matchmaker lease: %w", err)
	}
	return ok, nil
}

// StopLeading lets another server take over the matchmaker right away.
func (l *Live) StopLeading(ctx context.Context) error {
	if err := release.Run(ctx, l.rdb, []string{keyLeader}, l.me).Err(); err != nil {
		return fmt.Errorf("matchmaker lease: %w", err)
	}
	return nil
}
