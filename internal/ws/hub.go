package ws

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	mathrand "math/rand/v2"
	"sync"
	"time"

	"github.com/chamithkaveesha/Chess/internal/auth"
	"github.com/chamithkaveesha/Chess/internal/game"
	"github.com/chamithkaveesha/Chess/internal/matchmaking"
	"github.com/chamithkaveesha/Chess/internal/store"
)

const inviteTTL = time.Hour

// Hub connects players to games. Redis says who plays which game and keeps
// every position, so games continue after a restart. The hub itself holds the
// connections, the invites and the actors that run the games.
//
// For now there can be only one server per Redis: each would resume and
// run all the games.
//
// Lock order: queueMu, then mu. A game's actor takes mu (through liveGame), so
// code holding mu must never wait for an actor, and it must not do I/O.
type Hub struct {
	db           *store.DB
	live         *store.Live
	signer       *auth.Signer
	timeControls map[string]time.Duration

	ctx    context.Context // cancelled by Close
	cancel context.CancelFunc
	tasks  sync.WaitGroup // matchers and running games

	// queueMu makes "is this player connected?" and the queue change that
	// follows from it one step.
	queueMu sync.Mutex

	mu       sync.Mutex
	closed   bool
	sessions map[string]map[*session]struct{} // by user id; one per open tab
	invites  map[string]invite                // by game id
	games    map[string]*liveGame             // by game id; the ones running here
}

// invite is a game waiting for its second player.
type invite struct {
	hostID  string
	tc      string
	created time.Time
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
		invites:      map[string]invite{},
		games:        map[string]*liveGame{},
	}
}

// Start resumes the games that were running when the server stopped and starts
// matchmaking. Call it before serving connections.
func (h *Hub) Start(ctx context.Context) error {
	ids, err := h.live.ActiveGames(ctx)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := h.resume(ctx, id); err != nil {
			// One broken record must not keep the server down.
			slog.Error("could not resume game", "game_id", id, "err", err)
		}
	}
	for tc := range h.timeControls {
		h.tasks.Go(func() { matchmaking.Run(h.ctx, lobby{hub: h, tc: tc}) })
	}
	return nil
}

func (h *Hub) resume(ctx context.Context, id string) error {
	rec, err := h.live.LoadGame(ctx, id)
	if err != nil {
		return err
	}
	g, err := h.newLiveGame(rec)
	if err != nil {
		// It can never be played on. Remove it, or its players would count as
		// playing forever.
		return errors.Join(err, h.live.EndGame(ctx, id, rec.White.ID, rec.Black.ID))
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.games[id] = g
	h.tasks.Go(g.run)
	slog.Info("game resumed", "game_id", id, "ply", len(rec.Position.Moves))
	return nil
}

// Close disconnects everyone and stops all games, which stay in Redis for the
// next start. It waits until everything is saved.
func (h *Hub) Close() {
	h.mu.Lock()
	h.closed = true
	h.mu.Unlock()
	h.cancel()
	h.tasks.Wait()
}

// attach registers a session and sends welcome, plus the running game if the
// player has one.
func (h *Hub) attach(ctx context.Context, s *session) error {
	h.mu.Lock()
	if h.sessions[s.user.ID] == nil {
		h.sessions[s.user.ID] = map[*session]struct{}{}
	}
	h.sessions[s.user.ID][s] = struct{}{}
	h.mu.Unlock()

	// welcome must come first and must agree with everything sent after it. So
	// messages before it are dropped, and if there were any, the player's game
	// may have changed since we looked it up: look again.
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
		g := h.games[id]
		msg := welcome{Type: "welcome", User: newUserInfo(s.user)}
		if g != nil {
			msg.GameID = g.rec.ID
		}
		s.ready = true
		s.send(msg)
		if g != nil {
			s.send(g.matchedFor(s.user.ID))
		}
		h.mu.Unlock()

		if g != nil {
			// If the game ends first, the session still gets game_over.
			_ = g.actor.Sync(ctx, func(st game.State) { s.send(g.state(st)) })
		}
		return nil
	}
}

func (h *Hub) detach(s *session) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.sessions[s.user.ID], s)
	if len(h.sessions[s.user.ID]) == 0 {
		delete(h.sessions, s.user.ID) // the lobby takes them out of the queue
	}
}

func (h *Hub) connected(userID string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.sessions[userID]) > 0
}

// sendTo sends msg to every session of a user. The caller holds mu.
func (h *Hub) sendTo(userID string, msg any) {
	for s := range h.sessions[userID] {
		if s.ready {
			s.send(msg)
		} else {
			s.missed = true
		}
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
	case "move", "resign":
		err = h.play(ctx, s, m)
	default:
		err = clientError{codeBadMessage, "unknown message type"}
	}
	if err == nil || ctx.Err() != nil {
		return
	}
	var ce clientError
	if !errors.As(err, &ce) {
		ce = toClientError(err)
	}
	if ce.code == codeInternal {
		slog.Error("client message failed", "type", m.Type, "user_id", s.user.ID, "err", err)
	}
	s.send(errorMessage{Type: "error", Code: ce.code, Message: ce.message})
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

	h.queueMu.Lock()
	defer h.queueMu.Unlock()
	err = h.live.JoinQueue(ctx, tc, store.Waiting{UserID: user.ID, Rating: user.Rating, Joined: time.Now()})
	if err != nil {
		return err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.dropInvites(user.ID)
	h.sendTo(user.ID, searching{Type: "searching", TC: tc})
	return nil
}

func (h *Hub) cancelFind(ctx context.Context, s *session, tc string) error {
	if err := h.checkTimeControl(tc); err != nil {
		return err
	}
	if err := h.live.LeaveQueue(ctx, tc, s.user.ID); err != nil {
		return err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.sendTo(s.user.ID, searchCancelled{Type: "search_cancelled"})
	return nil
}

// createGame makes an invite. A player has at most one, and does not search
// for a game at the same time.
func (h *Hub) createGame(ctx context.Context, s *session, tc string) error {
	if err := h.checkTimeControl(tc); err != nil {
		return err
	}
	playing, err := h.live.UserGame(ctx, s.user.ID)
	if err != nil {
		return err
	}
	if playing != "" {
		return store.ErrPlaying
	}
	for tc := range h.timeControls {
		if err := h.live.LeaveQueue(ctx, tc, s.user.ID); err != nil {
			return err
		}
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	h.dropInvites(s.user.ID)
	id := newUUID()
	h.invites[id] = invite{hostID: s.user.ID, tc: tc, created: time.Now()}
	h.sendTo(s.user.ID, created{Type: "created", GameID: id, TC: tc})
	return nil
}

// dropInvites removes a user's invites and all expired ones. The caller holds
// mu.
func (h *Hub) dropInvites(userID string) {
	for id, inv := range h.invites {
		if inv.hostID == userID || time.Since(inv.created) > inviteTTL {
			delete(h.invites, id)
		}
	}
}

func (h *Hub) joinGame(ctx context.Context, s *session, id string) error {
	h.mu.Lock()
	inv, ok := h.invites[id]
	h.mu.Unlock()
	switch {
	case !ok || time.Since(inv.created) > inviteTTL:
		return clientError{codeGameNotFound, "this game has already started or no longer exists"}
	case inv.hostID == s.user.ID:
		// The host reloaded the page: they are still waiting.
		s.send(created{Type: "created", GameID: id, TC: inv.tc})
		return nil
	case !h.connected(inv.hostID):
		return clientError{codeOpponentAway, "the other player is not connected right now"}
	}
	// If two players open the link at once, only one can start game id: the
	// host is then already playing.
	return h.startGame(ctx, id, inv.tc, inv.hostID, s.user.ID, false)
}

// startGame records a new game, runs it and tells both players. matched means
// that the players come from the queue.
func (h *Hub) startGame(ctx context.Context, id, tc, userA, userB string, matched bool) error {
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
	initial := h.timeControls[tc]
	rec := store.LiveGame{
		ID: id, TimeControl: tc, White: white, Black: black, StartedAt: now,
		Position: store.LivePosition{FEN: game.StartFEN, White: initial, Black: initial, At: now},
	}
	g, err := h.newLiveGame(rec)
	if err != nil {
		return err
	}
	if err := h.live.StartGame(ctx, rec, matched); err != nil {
		return err
	}
	slog.Info("game started", "game_id", id, "tc", tc, "matched", matched, "white", white.ID, "black", black.ID)

	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return nil // the next start resumes it
	}
	h.games[id] = g
	h.dropInvites(white.ID)
	h.dropInvites(black.ID)
	h.sendTo(white.ID, g.matchedFor(white.ID))
	h.sendTo(black.ID, g.matchedFor(black.ID))
	h.tasks.Go(g.run)
	h.mu.Unlock()

	_ = g.actor.Sync(h.ctx, func(st game.State) { g.broadcast(g.state(st)) })
	return nil
}

// play handles the messages for a running game.
func (h *Hub) play(ctx context.Context, s *session, m clientMessage) error {
	h.mu.Lock()
	g := h.games[m.GameID]
	h.mu.Unlock()
	if g == nil {
		return game.ErrGameOver
	}
	if m.Type == "resign" {
		return g.actor.Resign(ctx, s.user.ID)
	}
	return g.actor.Move(ctx, s.user.ID, m.Ply, m.UCI)
}

// lobby is the matchmaker's view of the hub for one time control.
type lobby struct {
	hub *Hub
	tc  string
}

// Waiting returns the queued players who are connected and drops the others.
func (l lobby) Waiting(ctx context.Context) ([]matchmaking.Player, error) {
	h := l.hub
	h.queueMu.Lock()
	defer h.queueMu.Unlock()
	queue, err := h.live.Queue(ctx, l.tc)
	if err != nil {
		return nil, err
	}
	var players []matchmaking.Player
	for _, w := range queue {
		if !h.connected(w.UserID) {
			if err := h.live.LeaveQueue(ctx, l.tc, w.UserID); err != nil {
				return nil, err
			}
			continue
		}
		players = append(players, matchmaking.Player{ID: w.UserID, Rating: w.Rating, Joined: w.Joined})
	}
	return players, nil
}

// Start starts a game for a pair. On failure both keep their place in the
// queue, unless they left it themselves.
func (l lobby) Start(ctx context.Context, a, b matchmaking.Player) {
	err := l.hub.startGame(ctx, newUUID(), l.tc, a.ID, b.ID, true)
	if err == nil || ctx.Err() != nil || errors.Is(err, store.ErrNotQueued) || errors.Is(err, store.ErrPlaying) {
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

func encode(msg any) []byte {
	b, err := json.Marshal(msg)
	if err != nil {
		panic(fmt.Sprintf("ws: encode %T: %v", msg, err)) // only our own types get here
	}
	return b
}
