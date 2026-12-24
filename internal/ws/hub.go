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
	"github.com/chamithkaveesha/Chess/internal/clock"
	"github.com/chamithkaveesha/Chess/internal/game"
	"github.com/chamithkaveesha/Chess/internal/store"
)

const (
	inviteTTL    = time.Hour
	saveAttempts = 3
	saveTimeout  = 5 * time.Second
)

// Store is the part of the store the hub needs.
type Store interface {
	GetUser(ctx context.Context, id string) (store.User, error)
	SaveGame(ctx context.Context, g store.FinishedGame) error
}

// Hub connects players to games. In week 1 everything is in this process's
// memory, so games are lost on restart; Redis takes over in weeks 2 and 3.
//
// Lock order: a game's actor calls the hub (through liveGame) and takes mu, so
// code holding mu must never wait for an actor.
type Hub struct {
	store        Store
	signer       *auth.Signer
	timeControls map[string]time.Duration

	ctx    context.Context // cancelled by Close
	cancel context.CancelFunc
	games  sync.WaitGroup // running games, including saving their results

	mu       sync.Mutex
	closed   bool
	sessions map[string]map[*session]struct{} // by user id; one per open tab
	invites  map[string]invite                // by game id
	playing  map[string]*liveGame             // by user id
}

// invite is a game waiting for its second player.
type invite struct {
	host    store.User
	tc      string
	created time.Time
}

type liveGame struct {
	hub          *Hub
	id           string
	tc           string
	white, black store.User
	actor        *game.Actor
}

func NewHub(s Store, signer *auth.Signer) *Hub {
	ctx, cancel := context.WithCancel(context.Background())
	return &Hub{
		store:        s,
		signer:       signer,
		timeControls: map[string]time.Duration{"5+0": 5 * time.Minute},
		ctx:          ctx,
		cancel:       cancel,
		sessions:     map[string]map[*session]struct{}{},
		invites:      map[string]invite{},
		playing:      map[string]*liveGame{},
	}
}

// Close disconnects everyone, stops all games and waits until the results of
// finished games are saved.
func (h *Hub) Close() {
	h.mu.Lock()
	h.closed = true
	h.mu.Unlock()
	h.cancel()
	h.games.Wait()
}

// attach registers a session and sends welcome, plus the running game if the
// player has one.
func (h *Hub) attach(ctx context.Context, s *session) {
	h.mu.Lock()
	if h.sessions[s.user.ID] == nil {
		h.sessions[s.user.ID] = map[*session]struct{}{}
	}
	h.sessions[s.user.ID][s] = struct{}{}

	g := h.playing[s.user.ID]
	msg := welcome{Type: "welcome", User: newUserInfo(s.user)}
	if g != nil {
		msg.GameID = g.id
	}
	s.send(msg)
	if g != nil {
		s.send(g.matchedFor(s.user.ID))
	}
	h.mu.Unlock()

	if g != nil {
		// If the game ends first, the session has already been sent game_over.
		_ = g.actor.Sync(ctx, func(st game.State) { s.send(g.state(st)) })
	}
}

func (h *Hub) detach(s *session) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.sessions[s.user.ID], s)
	if len(h.sessions[s.user.ID]) == 0 {
		delete(h.sessions, s.user.ID)
	}
}

func (h *Hub) handle(ctx context.Context, s *session, m clientMessage) {
	switch m.Type {
	case "create_game":
		h.createGame(s, m.TC)
	case "join_game":
		h.joinGame(ctx, s, m.GameID)
	case "move":
		h.move(ctx, s, m)
	default:
		s.sendError(codeBadMessage, "unknown message type")
	}
}

// createGame makes an invite. A player has at most one: a new invite replaces
// the old one.
func (h *Hub) createGame(s *session, tc string) {
	if _, ok := h.timeControls[tc]; !ok {
		s.sendError(codeBadMessage, "unsupported time control")
		return
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	if h.playing[s.user.ID] != nil {
		s.sendError(codeAlreadyPlaying, "finish your current game first")
		return
	}
	now := time.Now()
	for id, inv := range h.invites {
		if inv.host.ID == s.user.ID || now.Sub(inv.created) > inviteTTL {
			delete(h.invites, id)
		}
	}
	id := newUUID()
	h.invites[id] = invite{host: s.user, tc: tc, created: now}
	s.send(created{Type: "created", GameID: id, TC: tc})
}

func (h *Hub) joinGame(ctx context.Context, s *session, id string) {
	g := h.startGame(s, id)
	if g == nil {
		return
	}
	slog.Info("game started", "game_id", id, "tc", g.tc, "white", g.white.ID, "black", g.black.ID)
	_ = g.actor.Sync(ctx, func(st game.State) { g.broadcast(g.state(st)) })
}

// startGame turns an invite into a running game and tells both players. It
// returns nil if it could not, after telling s why.
func (h *Hub) startGame(s *session, id string) *liveGame {
	h.mu.Lock()
	defer h.mu.Unlock()

	inv, ok := h.invites[id]
	switch {
	case h.closed:
		return nil
	case h.playing[s.user.ID] != nil:
		s.sendError(codeAlreadyPlaying, "finish your current game first")
		return nil
	case !ok || time.Since(inv.created) > inviteTTL:
		s.sendError(codeGameNotFound, "this game has already started or no longer exists")
		return nil
	case inv.host.ID == s.user.ID:
		// The host reloaded the page: they are still waiting.
		s.send(created{Type: "created", GameID: id, TC: inv.tc})
		return nil
	case len(h.sessions[inv.host.ID]) == 0:
		s.sendError(codeOpponentAway, "the other player is not connected right now")
		return nil
	}

	g := &liveGame{hub: h, id: id, tc: inv.tc, white: inv.host, black: s.user}
	if mathrand.IntN(2) == 0 {
		g.white, g.black = g.black, g.white
	}
	g.actor = game.New(game.Config{
		ID:          id,
		White:       game.Player{ID: g.white.ID, Name: g.white.Name},
		Black:       game.Player{ID: g.black.ID, Name: g.black.Name},
		TimeControl: g.tc,
		Initial:     h.timeControls[g.tc],
	}, g)

	for inviteID, other := range h.invites {
		if other.host.ID == g.white.ID || other.host.ID == g.black.ID {
			delete(h.invites, inviteID)
		}
	}
	for _, u := range []store.User{g.white, g.black} {
		h.playing[u.ID] = g
		h.sendTo(u.ID, g.matchedFor(u.ID))
	}
	h.games.Go(g.run)
	return g
}

func (h *Hub) move(ctx context.Context, s *session, m clientMessage) {
	h.mu.Lock()
	g := h.playing[s.user.ID]
	h.mu.Unlock()
	if g == nil || g.id != m.GameID {
		s.sendError(codeGameOver, "you are not playing this game, or it is over")
		return
	}
	err := g.actor.Move(ctx, s.user.ID, m.Ply, m.UCI)
	if err == nil || ctx.Err() != nil {
		return
	}
	code := codeInternal
	switch {
	case errors.Is(err, game.ErrIllegalMove):
		code = codeIllegalMove
	case errors.Is(err, game.ErrNotYourTurn):
		code = codeNotYourTurn
	case errors.Is(err, game.ErrWrongPly):
		code = codeWrongPly
	case errors.Is(err, game.ErrGameOver):
		code = codeGameOver
	}
	s.sendError(code, err.Error())
}

// sendTo sends msg to every session of a user. The caller holds mu.
func (h *Hub) sendTo(userID string, msg any) {
	for s := range h.sessions[userID] {
		s.send(msg)
	}
}

// run plays the game and saves the result.
func (g *liveGame) run() {
	res := g.actor.Run(g.hub.ctx)
	if res == nil {
		slog.Warn("game stopped before it finished", "game_id", g.id)
		return
	}
	slog.Info("game finished", "game_id", g.id, "result", res.Score, "reason", res.Reason)

	finished := store.FinishedGame{
		ID: g.id, White: g.white, Black: g.black, TimeControl: g.tc,
		Result: res.Score, Reason: res.Reason, PGN: res.PGN,
		StartedAt: res.StartedAt, EndedAt: res.EndedAt,
	}
	for attempt := 1; attempt <= saveAttempts; attempt++ {
		// Not the hub's context: a shutdown must not lose the result.
		ctx, cancel := context.WithTimeout(context.Background(), saveTimeout)
		err := g.hub.store.SaveGame(ctx, finished)
		cancel()
		if err == nil {
			return
		}
		slog.Error("save game", "game_id", g.id, "attempt", attempt, "err", err)
		if attempt < saveAttempts {
			time.Sleep(time.Duration(attempt) * time.Second)
		}
	}
	slog.Error("game result lost", "game_id", g.id, "result", res.Score, "pgn", res.PGN)
}

// Moved implements game.Listener.
func (g *liveGame) Moved(uci string, s game.State) {
	slog.Debug("move", "game_id", g.id, "ply", s.Ply, "uci", uci)
	g.broadcast(moved{Type: "moved", position: newPosition(g.id, s), UCI: uci})
}

// GameOver implements game.Listener. It sends game_over and frees the players
// in one step, so a session that attaches sees either the message or no game.
func (g *liveGame) GameOver(s game.State, r game.Result) {
	h := g.hub
	h.mu.Lock()
	defer h.mu.Unlock()
	msg := gameOver{
		Type: "game_over", position: newPosition(g.id, s), Result: r.Score, Reason: r.Reason,
	}
	for _, id := range []string{g.white.ID, g.black.ID} {
		h.sendTo(id, msg)
		delete(h.playing, id)
	}
}

func (g *liveGame) broadcast(msg any) {
	g.hub.mu.Lock()
	defer g.hub.mu.Unlock()
	g.hub.sendTo(g.white.ID, msg)
	g.hub.sendTo(g.black.ID, msg)
}

func (g *liveGame) matchedFor(userID string) matched {
	side, opponent := clock.White, g.black
	if userID == g.black.ID {
		side, opponent = clock.Black, g.white
	}
	return matched{
		Type: "matched", GameID: g.id, TC: g.tc, Color: colorName(side), Opponent: newUserInfo(opponent),
	}
}

func (g *liveGame) state(s game.State) state {
	return state{Type: "state", position: newPosition(g.id, s), Moves: s.Moves}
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
