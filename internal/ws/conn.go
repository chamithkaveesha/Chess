package ws

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/coder/websocket"

	"github.com/chamithkaveesha/Chess/internal/store"
)

const (
	helloTimeout = 10 * time.Second
	writeTimeout = 5 * time.Second
	pingInterval = 20 * time.Second
	maxMessage   = 4096 // bytes
	sendBuffer   = 64   // messages
)

// session is one authenticated connection.
type session struct {
	id    string
	user  store.User // as of hello
	out   chan []byte
	close context.CancelFunc

	// Guarded by Hub.mu.
	ready   bool // see Hub.welcome
	missed  bool // a message was dropped because the session was not ready
	seq     int  // of the last command
	pending *pending
}

// pending is a command to a game's owner that has no answer yet.
type pending struct {
	command
	since  time.Time // when the player asked for it
	sentAt time.Time
	tries  int
}

func (s *session) send(msg any) { s.sendRaw(encode(msg)) }

// sendRaw queues a message without blocking. A client too slow to keep up is
// disconnected; it gets a fresh snapshot when it comes back.
func (s *session) sendRaw(msg []byte) {
	select {
	case s.out <- msg:
	default:
		s.close()
	}
}

// ServeHTTP serves GET /ws. The library rejects browsers on other origins.
func (h *Hub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return // Accept has already answered
	}
	defer func() { _ = conn.CloseNow() }()
	conn.SetReadLimit(maxMessage)

	ctx, cancel := context.WithCancel(h.ctx)
	defer cancel()

	user, ok := h.hello(ctx, conn)
	if !ok {
		return
	}

	s := &session{id: rand.Text(), user: user, out: make(chan []byte, sendBuffer), close: cancel}
	go s.write(ctx, conn)
	if err := h.attach(ctx, s); err != nil {
		slog.Error("attach", "user_id", user.ID, "err", err)
		return // the client connects again
	}
	defer h.detach(s)

	for {
		_, data, err := conn.Read(ctx)
		if err != nil {
			return
		}
		var m clientMessage
		if err := json.Unmarshal(data, &m); err != nil {
			s.send(errorMessage{Type: "error", Code: codeBadMessage, Message: "the message is not valid JSON"})
			continue
		}
		h.handle(ctx, s, m)
	}
}

// hello reads the first message and checks its token.
func (h *Hub) hello(ctx context.Context, conn *websocket.Conn) (store.User, bool) {
	ctx, cancel := context.WithTimeout(ctx, helloTimeout)
	defer cancel()

	refuse := func(code, message string) (store.User, bool) {
		_ = conn.Write(ctx, websocket.MessageText, encode(errorMessage{Type: "error", Code: code, Message: message}))
		_ = conn.Close(websocket.StatusPolicyViolation, code)
		return store.User{}, false
	}

	_, data, err := conn.Read(ctx)
	if err != nil {
		return store.User{}, false
	}
	var m clientMessage
	if err := json.Unmarshal(data, &m); err != nil || m.Type != "hello" {
		return refuse(codeBadMessage, "the first message must be hello")
	}
	id, err := h.signer.Verify(m.Token)
	if err != nil {
		return refuse(codeBadToken, "invalid token")
	}
	user, err := h.db.GetUser(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return refuse(codeBadToken, "this account no longer exists")
	}
	if err != nil {
		slog.Error("hello", "err", err)
		return refuse(codeInternal, "something went wrong, try again")
	}
	return user, true
}

// write sends queued messages, and pings so that dead connections are noticed.
func (s *session) write(ctx context.Context, conn *websocket.Conn) {
	defer s.close()
	ping := time.NewTicker(pingInterval)
	defer ping.Stop()
	for {
		var op func(context.Context) error
		select {
		case <-ctx.Done():
			return
		case msg := <-s.out:
			op = func(ctx context.Context) error { return conn.Write(ctx, websocket.MessageText, msg) }
		case <-ping.C:
			op = conn.Ping
		}
		// The deadline starts here, not while waiting for something to send.
		opCtx, cancel := context.WithTimeout(ctx, writeTimeout)
		err := op(opCtx)
		cancel()
		if err != nil {
			return
		}
	}
}
