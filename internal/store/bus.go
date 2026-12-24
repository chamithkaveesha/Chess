package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"

	"github.com/redis/go-redis/v9"
)

// ChannelNewGames carries the ids of games that need an owner.
const ChannelNewGames = "games:unowned"

// ChannelGame carries players' commands to the owner of a game.
func ChannelGame(gameID string) string { return "game:" + gameID + ":in" }

// ChannelUser carries messages for a player to the servers they are connected
// to. Someone subscribes to it exactly while the player is connected, so it
// also tells who is online.
func ChannelUser(userID string) string { return userChannelPrefix + userID }

const userChannelPrefix = "user:"

// Message is a pub/sub message.
type Message struct {
	Channel string
	Payload []byte
}

// Bus is one server's pub/sub connection. Redis does not keep messages: a
// server that is briefly disconnected misses them.
type Bus struct {
	ps            *redis.PubSub
	onMessage     func(Message)
	onResubscribe func(channel string)
	done          chan struct{}

	ops sync.Mutex // keeps SUBSCRIBE and UNSUBSCRIBE in the order of the counts

	mu   sync.Mutex
	subs map[string]*subscription
}

type subscription struct {
	users     int
	confirmed chan struct{} // closed once Redis has confirmed it
}

// OpenBus connects to pub/sub. onResubscribe is called for every channel that
// was restored after a lost connection, when messages may be missing. Both
// functions are called from one goroutine and must not block.
func (l *Live) OpenBus(onMessage func(Message), onResubscribe func(channel string)) *Bus {
	b := &Bus{
		ps:            l.rdb.Subscribe(context.Background()),
		onMessage:     onMessage,
		onResubscribe: onResubscribe,
		done:          make(chan struct{}),
		subs:          map[string]*subscription{},
	}
	go b.receive()
	return b
}

// Close stops the callbacks and waits for a running one.
func (b *Bus) Close() {
	_ = b.ps.Close()
	<-b.done
}

func (b *Bus) receive() {
	defer close(b.done)
	for m := range b.ps.ChannelWithSubscriptions(redis.WithChannelSize(1000)) {
		switch m := m.(type) {
		case *redis.Message:
			b.onMessage(Message{Channel: m.Channel, Payload: []byte(m.Payload)})
		case *redis.Subscription:
			if m.Kind == "subscribe" && b.confirm(m.Channel) {
				b.onResubscribe(m.Channel)
			}
		}
	}
}

// confirm reports whether the subscription had been confirmed before.
func (b *Bus) confirm(channel string) (again bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	sub := b.subs[channel]
	if sub == nil {
		return false
	}
	select {
	case <-sub.confirmed:
		return true
	default:
		close(sub.confirmed)
		return false
	}
}

// Subscribe returns once messages on the channel will arrive. Every successful
// call needs its own Unsubscribe.
func (b *Bus) Subscribe(ctx context.Context, channel string) error {
	b.ops.Lock()
	b.mu.Lock()
	sub := b.subs[channel]
	if sub == nil {
		sub = &subscription{confirmed: make(chan struct{})}
		b.subs[channel] = sub
	}
	sub.users++
	first := sub.users == 1
	b.mu.Unlock()
	if first {
		if err := b.ps.Subscribe(ctx, channel); err != nil {
			// The client subscribes again when it reconnects.
			slog.Warn("subscribe", "channel", channel, "err", err)
		}
	}
	b.ops.Unlock()

	select {
	case <-sub.confirmed:
		return nil
	case <-ctx.Done():
		b.Unsubscribe(channel)
		return fmt.Errorf("subscribe to %s: %w", channel, ctx.Err())
	}
}

func (b *Bus) Unsubscribe(channel string) {
	b.ops.Lock()
	defer b.ops.Unlock()
	b.mu.Lock()
	sub := b.subs[channel]
	sub.users--
	last := sub.users == 0
	if last {
		delete(b.subs, channel)
	}
	b.mu.Unlock()
	if last {
		if err := b.ps.Unsubscribe(context.Background(), channel); err != nil && !errors.Is(err, redis.ErrClosed) {
			slog.Warn("unsubscribe", "channel", channel, "err", err)
		}
	}
}

// Publish sends messages in order.
func (l *Live) Publish(ctx context.Context, msgs ...Message) error {
	_, err := l.rdb.Pipelined(ctx, func(p redis.Pipeliner) error {
		for _, m := range msgs {
			p.Publish(ctx, m.Channel, m.Payload)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("publish: %w", err)
	}
	return nil
}

// Online reports whether the player is connected to any server.
func (l *Live) Online(ctx context.Context, userID string) (bool, error) {
	ch := ChannelUser(userID)
	n, err := l.rdb.PubSubNumSub(ctx, ch).Result()
	if err != nil {
		return false, fmt.Errorf("online: %w", err)
	}
	return n[ch] > 0, nil
}
