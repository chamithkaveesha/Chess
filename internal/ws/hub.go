package ws

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	mathrand "math/rand/v2"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/chamithkaveesha/Chess/internal/auth"
	"github.com/chamithkaveesha/Chess/internal/bot"
	"github.com/chamithkaveesha/Chess/internal/game"
	"github.com/chamithkaveesha/Chess/internal/matchmaking"
	"github.com/chamithkaveesha/Chess/internal/metrics"
	"github.com/chamithkaveesha/Chess/internal/store"
)

const (
	retryAfter   = 2 * time.Second // resend a command that has no answer
	retryLimit   = 10              // long enough for another server to take over a game
	retryCheck   = 500 * time.Millisecond
	sweepEvery   = 2 * time.Second // look for games without an owner
	beatEvery    = time.Second     // tell the other servers that we take games
	yieldTries   = 3               // leave a game to less busy servers this often
	yieldFor     = 50 * time.Millisecond
	renewsPerTTL = 3 // renew leases this often per TTL
	ioTimeout    = 5 * time.Second
)

// Hub is one server's part of the system. It holds the connections of the
// players on this server and runs the games this server owns. Everything the
// servers must agree on is in Redis.
//
// Code holding mu must not do I/O or wait for an actor.
type Hub struct {
	db           *store.DB
	live         *store.Live
	bus          *store.Bus
	signer       *auth.Signer
	timeControls map[string]time.Duration

	ctx    context.Context // cancelled by Close
	cancel context.CancelFunc
	tasks  sync.WaitGroup // everything that Close must wait for

	mu       sync.Mutex
	closed   bool
	sessions map[string]map[*session]struct{} // by user id; one per open tab
	games    map[string]*liveGame             // by game id; the ones owned here
}

func NewHub(db *store.DB, live *store.Live, signer *auth.Signer) *Hub {
	ctx, cancel := context.WithCancel(context.Background())
	return &Hub{
		db:           db,
		live:         live,
		signer:       signer,
		timeControls: map[string]time.Duration{"5+0": 5 * time.Minute},
		ctx:          ctx,
		cancel:       cancel,
		sessions:     map[string]map[*session]struct{}{},
		games:        map[string]*liveGame{},
	}
}

// Start connects the hub to the other servers. Call it before serving
// connections.
func (h *Hub) Start() {
	h.bus = h.live.OpenBus(h.receive, h.resubscribed)
	h.goTask(func() {
		if err := h.bus.Subscribe(h.ctx, store.ChannelNewGames); err != nil && h.ctx.Err() == nil {
			slog.Error("subscribe to new games", "err", err) // sweep finds them, only later
		}
		h.beat()
		h.every(beatEvery, h.beat)
	})
	h.goTask(func() { h.sweep(); h.every(sweepEvery, h.sweep) })
	h.goTask(func() { h.every(h.live.OwnerTTL/renewsPerTTL, h.renew) })
	h.goTask(func() { h.every(retryCheck, h.retryCommands) })
	for tc := range h.timeControls {
		h.goTask(func() {
			l := &lobby{hub: h, tc: tc}
			matchmaking.Run(h.ctx, l)
			l.setLeader(false)
		})
	}
}

// Close disconnects everyone, saves the running games and hands them over to
// the other servers.
func (h *Hub) Close() {
	h.mu.Lock()
	h.closed = true
	h.mu.Unlock()

	// Before the games are up for grabs, or the others would leave them to us.
	leaveCtx, cancelLeave := context.WithTimeout(context.Background(), moveTimeout)
	defer cancelLeave()
	if err := h.live.Leave(leaveCtx); err != nil {
		slog.Warn("shutdown", "err", err) // they notice soon
	}
	h.cancel()
	h.tasks.Wait()

	ctx, cancel := context.WithTimeout(context.Background(), ioTimeout)
	defer cancel()
	if err := h.live.StopLeading(ctx); err != nil {
		slog.Warn("shutdown", "err", err) // the lease runs out by itself
	}
	h.bus.Close()
}

// goTask runs f in the background, unless the hub is closing.
func (h *Hub) goTask(f func()) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.closed {
		h.tasks.Go(f)
	}
}

func (h *Hub) every(d time.Duration, f func()) {
	tick := time.NewTicker(d)
	defer tick.Stop()
	for {
		select {
		case <-h.ctx.Done():
			return
		case <-tick.C:
			f()
		}
	}
}

// receive handles a pub/sub message. It must not block.
func (h *Hub) receive(m store.Message) {
	if m.Channel == store.ChannelNewGames {
		h.goTask(func() { h.take(string(m.Payload)) })
		return
	}

	var c command
	var e envelope
	userID, forUser := userOf(m.Channel)
	var err error
	if forUser {
		err = json.Unmarshal(m.Payload, &e)
	} else {
		err = json.Unmarshal(m.Payload, &c)
	}
	if err != nil {
		slog.Error("bad pub/sub message", "channel", m.Channel, "err", err)
		return
	}
	if forUser {
		h.deliver(userID, e)
		return
	}

	h.mu.Lock()
	g := h.games[c.GameID]
	h.mu.Unlock()
	if g != nil {
		select {
		case g.in <- c:
		default: // overloaded; the sender tries again
		}
	}
}

func userOf(channel string) (string, bool) {
	return strings.CutPrefix(channel, store.ChannelUser(""))
}

// deliver passes an envelope on to the player's sessions on this server.
func (h *Hub) deliver(userID string, e envelope) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for s := range h.sessions[userID] {
		if e.Session != "" && e.Session != s.id {
			continue
		}
		if !s.ready {
			s.missed = true
			continue
		}
		answered := s.pending
		if answered != nil && e.answers(answered.command) {
			s.pending = nil
		}
		for _, m := range e.Messages {
			s.sendRaw(m)
		}
		if s.pending == nil && answered != nil && answered.Kind == "move" && e.Session == "" && !e.Over {
			// The move was accepted: refusals go to one session only.
			metrics.MoveLatency.Observe(time.Since(answered.since).Seconds())
		}
		if p := s.pending; p != nil && e.NewOwner && p.GameID == e.GameID && !h.closed {
			// The former owner did not get to this command. Repeat it at once:
			// the player's clock is running again.
			p.sentAt = time.Now()
			c := p.command
			h.tasks.Go(func() { h.publishCommand(h.ctx, c) })
		}
	}
}

// notify sends messages to a player, on whichever servers they are.
func (h *Hub) notify(ctx context.Context, userID string, msgs ...any) error {
	return h.live.Publish(ctx, newEnvelope(msgs...).to(userID))
}

// attach registers a session and welcomes it. If it returns nil, detach must
// be called later.
func (h *Hub) attach(ctx context.Context, s *session) error {
	h.mu.Lock()
	if h.sessions[s.user.ID] == nil {
		h.sessions[s.user.ID] = map[*session]struct{}{}
		metrics.ConnectedPlayers.Inc()
	}
	h.sessions[s.user.ID][s] = struct{}{}
	h.mu.Unlock()

	subCtx, cancel := context.WithTimeout(ctx, ioTimeout)
	defer cancel()
	if err := h.bus.Subscribe(subCtx, store.ChannelUser(s.user.ID)); err != nil {
		h.forget(s)
		return err
	}
	if err := h.welcome(ctx, s, s.user); err != nil {
		h.detach(s)
		return err
	}
	return nil
}

func (h *Hub) detach(s *session) {
	h.forget(s)
	h.bus.Unsubscribe(store.ChannelUser(s.user.ID))
}

func (h *Hub) forget(s *session) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.sessions[s.user.ID], s)
	if len(h.sessions[s.user.ID]) == 0 {
		delete(h.sessions, s.user.ID)
		metrics.ConnectedPlayers.Dec()
	}
}

// welcome sends the welcome message and, if the player has a game, asks its
// owner for the position. The session must not be ready.
//
// welcome must agree with everything sent after it. So messages that arrive
// before it are dropped, and if there were any, the player's game may have
// changed since we looked it up: look again.
func (h *Hub) welcome(ctx context.Context, s *session, user store.User) error {
	for {
		id, err := h.live.UserGame(ctx, s.user.ID)
		if err != nil {
			return err
		}
		h.mu.Lock()
		if s.missed {
			s.missed = false
			h.mu.Unlock()
			continue
		}
		s.ready = true
		s.pending = nil
		s.send(welcome{Type: "welcome", User: newUserInfo(user), GameID: id})
		h.mu.Unlock()

		if id != "" {
			h.command(ctx, s, command{Kind: "sync", GameID: id}, time.Now())
		}
		return nil
	}
}

// resubscribed is called after a lost connection to Redis: messages for this
// player may be missing, so their sessions start over.
func (h *Hub) resubscribed(channel string) {
	userID, ok := userOf(channel)
	if !ok {
		return // commands are repeated by their sender
	}
	h.mu.Lock()
	var sessions []*session
	for s := range h.sessions[userID] {
		sessions = append(sessions, s)
	}
	h.mu.Unlock()
	for _, s := range sessions {
		h.goTask(func() { h.welcomeAgain(s) })
	}
}

func (h *Hub) welcomeAgain(s *session) {
	h.mu.Lock()
	if !s.ready { // someone else is about to welcome it
		s.missed = true
		h.mu.Unlock()
		return
	}
	s.ready = false
	h.mu.Unlock()

	ctx, cancel := context.WithTimeout(h.ctx, ioTimeout)
	defer cancel()
	user, err := h.db.GetUser(ctx, s.user.ID) // the rating may have changed
	if err == nil {
		err = h.welcome(ctx, s, user)
	}
	if err != nil {
		slog.Error("welcome again", "user_id", s.user.ID, "err", err)
		s.close() // the client connects again
	}
}

func (h *Hub) handle(ctx context.Context, s *session, m clientMessage) {
	var err error
	switch m.Type {
	case "find_game":
		err = h.findGame(ctx, s, m.TC)
	case "cancel_find":
		err = h.cancelFind(ctx, s, m.TC)
	case "create_game":
		err = h.createGame(ctx, s, m.TC)
	case "join_game":
		err = h.joinGame(ctx, s, m.GameID)
	case "play_computer":
		err = h.playComputer(ctx, s, m.TC, m.Level)
	case "move", "resign":
		err = h.play(ctx, s, m)
	default:
		err = clientError{codeBadMessage, "unknown message type"}
	}
	if err == nil || ctx.Err() != nil {
		return
	}
	ce := toClientError(err)
	if ce.code == codeInternal {
		slog.Error("client message failed", "type", m.Type, "user_id", s.user.ID, "err", err)
	}
	s.send(newErrorMessage(ce))
}

func (h *Hub) checkTimeControl(tc string) error {
	if _, ok := h.timeControls[tc]; !ok {
		return clientError{codeBadMessage, "unsupported time control"}
	}
	return nil
}

func (h *Hub) findGame(ctx context.Context, s *session, tc string) error {
	if err := h.checkTimeControl(tc); err != nil {
		return err
	}
	user, err := h.db.GetUser(ctx, s.user.ID) // the rating may have changed since hello
	if err != nil {
		return err
	}
	return h.live.JoinQueue(ctx, tc,
		store.Waiting{UserID: user.ID, Rating: user.Rating, Joined: time.Now()},
		newEnvelope(searching{Type: "searching", TC: tc}).to(user.ID))
}

func (h *Hub) cancelFind(ctx context.Context, s *session, tc string) error {
	if err := h.checkTimeControl(tc); err != nil {
		return err
	}
	if err := h.live.LeaveQueue(ctx, tc, s.user.ID); err != nil {
		return err
	}
	return h.notify(ctx, s.user.ID, searchCancelled{Type: "search_cancelled"})
}

// createGame makes an invite. A player has at most one, and does not search
// for a game at the same time.
func (h *Hub) createGame(ctx context.Context, s *session, tc string) error {
	if err := h.checkTimeControl(tc); err != nil {
		return err
	}
	var queues []string
	for tc := range h.timeControls {
		queues = append(queues, tc)
	}
	id := newUUID()
	return h.live.CreateInvite(ctx,
		store.Invite{ID: id, HostID: s.user.ID, TimeControl: tc}, queues,
		newEnvelope(created{Type: "created", GameID: id, TC: tc}).to(s.user.ID))
}

func (h *Hub) joinGame(ctx context.Context, s *session, id string) error {
	inv, err := h.live.GetInvite(ctx, id)
	if err != nil {
		return err
	}
	if inv.HostID == s.user.ID {
		// The host reloaded the page: they are still waiting.
		s.send(created{Type: "created", GameID: id, TC: inv.TimeControl})
		return nil
	}
	online, err := h.live.Online(ctx, inv.HostID)
	if err != nil {
		return err
	}
	if !online {
		return clientError{codeOpponentAway, "the other player is not connected right now"}
	}
	return h.startGame(ctx, id, inv.TimeControl, inv.HostID, s.user.ID, store.FromInvite)
}

func (h *Hub) playComputer(ctx context.Context, s *session, tc, levelName string) error {
	if err := h.checkTimeControl(tc); err != nil {
		return err
	}
	level, ok := bot.ByName(levelName)
	if !ok {
		return clientError{codeBadMessage, "unknown level"}
	}
	alive, err := h.live.EngineAlive(ctx)
	if err != nil {
		return err
	}
	if !alive {
		return clientError{codeComputerAway, "the computer is not available right now"}
	}
	return h.startGame(ctx, newUUID(), tc, s.user.ID, level.UserID, store.FromComputer)
}

// startGame records a new game and offers it to all servers. The one that
// takes it tells the players.
func (h *Hub) startGame(ctx context.Context, id, tc, userA, userB string, from store.StartFrom) error {
	white, err := h.db.GetUser(ctx, userA)
	if err != nil {
		return err
	}
	black, err := h.db.GetUser(ctx, userB)
	if err != nil {
		return err
	}
	if mathrand.IntN(2) == 0 {
		white, black = black, white
	}
	now := time.Now()
	initial, ok := h.timeControls[tc]
	if !ok {
		return fmt.Errorf("start game: unknown time control %q", tc)
	}
	err = h.live.StartGame(ctx, store.LiveGame{
		ID: id, TimeControl: tc, White: white, Black: black, StartedAt: now,
		Position: store.LivePosition{FEN: game.StartFEN, White: initial, Black: initial},
	}, from)
	if err != nil {
		return err
	}
	slog.Info("game started", "game_id", id, "tc", tc, "from", string(from), "white", white.ID, "black", black.ID)
	h.offer(ctx, id)
	return nil
}

// offer asks for servers to run games. If the message gets lost, a sweep finds
// the games.
func (h *Hub) offer(ctx context.Context, gameIDs ...string) {
	msgs := make([]store.Message, len(gameIDs))
	for i, id := range gameIDs {
		msgs[i] = store.Message{Channel: store.ChannelNewGames, Payload: []byte(id)}
	}
	if err := h.live.Publish(ctx, msgs...); err != nil {
		slog.Warn("offer games", "game_ids", gameIDs, "err", err)
	}
}

// play passes a player's move or resignation on to the owner of the game.
func (h *Hub) play(ctx context.Context, s *session, m clientMessage) error {
	received := time.Now()
	id, err := h.live.UserGame(ctx, s.user.ID)
	if err != nil {
		return err
	}
	if id == "" || id != m.GameID {
		return game.ErrGameOver
	}
	h.command(ctx, s, command{Kind: m.Type, GameID: id, Ply: m.Ply, UCI: m.UCI}, received)
	return nil
}

// command sends c to the game's owner and repeats it until there is an answer.
// A session has one command at a time; a new one replaces the last.
func (h *Hub) command(ctx context.Context, s *session, c command, since time.Time) {
	h.mu.Lock()
	s.seq++
	c.UserID, c.Session, c.Seq = s.user.ID, s.id, s.seq
	s.pending = &pending{command: c, since: since, sentAt: time.Now()}
	h.mu.Unlock()
	h.publishCommand(ctx, c)
}

func (h *Hub) publishCommand(ctx context.Context, c command) {
	err := h.live.Publish(ctx, store.Message{Channel: store.ChannelGame(c.GameID), Payload: encode(c)})
	if err != nil && ctx.Err() == nil {
		slog.Warn("command", "game_id", c.GameID, "kind", c.Kind, "err", err) // sent again later
	}
}

func (h *Hub) retryCommands() {
	type retry struct {
		s *session
		c command
	}
	var retries []retry
	now := time.Now()
	h.mu.Lock()
	for _, sessions := range h.sessions {
		for s := range sessions {
			p := s.pending
			if p == nil || now.Sub(p.sentAt) < retryAfter {
				continue
			}
			if p.tries++; p.tries > retryLimit {
				slog.Error("no answer from the game's owner", "game_id", p.GameID, "kind", p.Kind)
				s.pending = nil
				s.close() // the client connects again and starts over
				continue
			}
			p.sentAt = now
			retries = append(retries, retry{s, p.command})
		}
	}
	h.mu.Unlock()

	ctx, cancel := context.WithTimeout(h.ctx, ioTimeout)
	defer cancel()
	for _, r := range retries {
		id, err := h.live.UserGame(ctx, r.c.UserID)
		if err != nil {
			continue
		}
		if id != r.c.GameID {
			// The game has ended and we missed the news.
			h.goTask(func() { h.welcomeAgain(r.s) })
			continue
		}
		slog.Debug("command sent again", "game_id", id, "kind", r.c.Kind, "ply", r.c.Ply)
		h.publishCommand(ctx, r.c)
	}
}

// beat keeps this server on the list of those that take games.
func (h *Hub) beat() {
	ctx, cancel := context.WithTimeout(h.ctx, beatEvery)
	defer cancel()
	if err := h.live.Beat(ctx); err != nil && h.ctx.Err() == nil {
		slog.Warn("beat", "err", err)
	}
}

// sweep finds the games that no server runs. It offers them to all servers, so
// that they share the games of one that is gone.
func (h *Hub) sweep() {
	ctx, cancel := context.WithTimeout(h.ctx, ioTimeout)
	defer cancel()
	ids, err := h.live.UnownedGames(ctx)
	if err != nil {
		if h.ctx.Err() == nil {
			slog.Error("sweep", "err", err)
		}
		return
	}
	if len(ids) > 0 {
		h.offer(ctx, ids...)
		h.take(ids...)
	}
}

// take makes sure that games get an owner. Every server does this at the same
// time, and leaves each game to the one with the fewest. If that one does not
// react, because it has just crashed, any server will do.
func (h *Hub) take(ids ...string) {
	for range yieldTries {
		ids = slices.DeleteFunc(ids, func(id string) bool { return !h.claim(id, h.live.ClaimGameIfLeastBusy) })
		if len(ids) == 0 {
			return
		}
		select {
		case <-h.ctx.Done():
			return
		case <-time.After(yieldFor):
		}
	}
	for _, id := range ids {
		h.claim(id, h.live.ClaimGame)
	}
}

type claimFunc func(ctx context.Context, id string) (store.LiveGame, *store.Crash, error)

// claim tries to become the owner of a game and runs it. It reports whether the
// game was left to a less busy server.
func (h *Hub) claim(id string, try claimFunc) (left bool) {
	ctx, cancel := context.WithTimeout(h.ctx, ioTimeout)
	defer cancel()
	h.mu.Lock()
	busy := h.games[id] != nil // we lost it a moment ago and are still stopping
	h.mu.Unlock()
	if busy {
		return false
	}

	rec, crash, err := try(ctx, id)
	if errors.Is(err, store.ErrTooBusy) {
		return true
	}
	if errors.Is(err, store.ErrNotOwner) {
		return false // another server was faster
	}
	if crash != nil {
		slog.Warn("taking over a game", "game_id", id, "from", crash.Server, "silent_ms", crash.Silent.Milliseconds())
		metrics.Failover(crash.Silent)
	}
	var g *liveGame
	if err == nil {
		g, err = h.newLiveGame(rec)
	}
	if err != nil {
		if h.ctx.Err() != nil {
			return false
		}
		slog.Error("could not run game", "game_id", id, "err", err)
		if rec.ID != "" {
			// The record is broken and can never be played on. Remove it, or
			// its players would count as playing forever.
			if err := h.live.EndGame(ctx, id, rec.White.ID, rec.Black.ID); err != nil {
				slog.Error("remove broken game", "game_id", id, "err", err)
			}
		}
		return false
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed || h.games[id] != nil {
		return false // the lease runs out and another server takes the game
	}
	h.games[id] = g
	metrics.ActiveGames.Inc()
	h.tasks.Go(g.run)
	return false
}

// renew extends the leases of this server's games and stops those it lost. It
// is also their heartbeat: after a crash, the side to move has used the time up
// to the last one.
func (h *Hub) renew() {
	h.mu.Lock()
	var ids []string
	for id := range h.games {
		ids = append(ids, id)
	}
	h.mu.Unlock()

	ctx, cancel := context.WithTimeout(h.ctx, h.live.OwnerTTL/renewsPerTTL)
	defer cancel()
	lost, err := h.live.RenewGames(ctx, ids...)
	if err != nil {
		if h.ctx.Err() == nil {
			slog.Error("renew", "err", err)
		}
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, id := range lost {
		if g := h.games[id]; g != nil {
			g.stop()
		}
	}
}

// lobby is the matchmaker's view of the hub for one time control.
type lobby struct {
	hub    *Hub
	tc     string
	leader bool // as of the last Lead
}

func (l *lobby) Lead(ctx context.Context) (bool, error) {
	leader, err := l.hub.live.Lead(ctx)
	l.setLeader(leader)
	return leader, err
}

// setLeader clears the metrics that only the leader reports when this server
// stops being it.
func (l *lobby) setLeader(leader bool) {
	if l.leader && !leader {
		metrics.QueueSize.WithLabelValues(l.tc).Set(0)
		metrics.EngineJobs.Set(0)
	}
	l.leader = leader
}

func (l *lobby) Waiting(ctx context.Context) ([]matchmaking.Player, error) {
	queue, err := l.hub.live.Queue(ctx, l.tc)
	if err != nil {
		return nil, err
	}
	metrics.QueueSize.WithLabelValues(l.tc).Set(float64(len(queue)))
	if jobs, err := l.hub.live.PendingJobs(ctx); err == nil {
		metrics.EngineJobs.Set(float64(jobs))
	}
	players := make([]matchmaking.Player, len(queue))
	for i, w := range queue {
		players[i] = matchmaking.Player{ID: w.UserID, Rating: w.Rating, Joined: w.Joined}
	}
	return players, nil
}

// Start starts a game for a pair. On failure both keep their place in the
// queue, unless they left it themselves.
func (l *lobby) Start(ctx context.Context, a, b matchmaking.Player) {
	err := l.hub.startGame(ctx, newUUID(), l.tc, a.ID, b.ID, store.FromQueue)
	if err == nil {
		for _, p := range []matchmaking.Player{a, b} {
			metrics.MatchWait.Observe(time.Since(p.Joined).Seconds())
		}
		return
	}
	if ctx.Err() != nil || errors.Is(err, store.ErrNotQueued) || errors.Is(err, store.ErrPlaying) {
		return
	}
	slog.Error("could not start a matched game", "a", a.ID, "b", b.ID, "err", err)
}

// newUUID returns a random (version 4) UUID. It doubles as the secret in the
// invite link.
func newUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:]) // never fails
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}
