// Package fanout relays live hub events between gateway replicas over Postgres
// LISTEN/NOTIFY (moduleapi.Fanout).
package fanout

import (
	"context"
	"encoding/json"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

const (
	channel        = "poseidon_fanout"
	notifyLimit    = 8000
	publishTimeout = time.Second
	sendQueueCap   = 256
	retryMin       = time.Second
	retryMax       = 30 * time.Second
)

type message struct {
	Origin  string `json:"o"`
	Topic   string `json:"t"`
	Key     string `json:"k"`
	Payload []byte `json:"p"`
}

// Bus is one replica's end of the relay; a nil Bus relays nothing.
type Bus struct {
	pool   *pgxpool.Pool
	origin string
	log    *slog.Logger

	mu   sync.RWMutex
	subs map[string][]func(key string, payload []byte)
	// sends holds encoded messages for Run's one sender, which keeps them in publish order.
	sends chan outbound
}

type outbound struct{ topic, msg string }

var _ moduleapi.Fanout = (*Bus)(nil)

// New builds the Bus for the replica named origin; Run must be running for Subscribe to fire.
func New(pool *pgxpool.Pool, origin string, log *slog.Logger) *Bus {
	if log == nil {
		log = slog.Default()
	}
	return &Bus{pool: pool, origin: origin, log: log, subs: map[string][]func(string, []byte){},
		sends: make(chan outbound, sendQueueCap)}
}

// Publish implements moduleapi.Fanout. It never blocks the caller (a hub publish on an agent's
// request): Run sends queued events in publish order, and one that finds the queue full is dropped.
func (b *Bus) Publish(topic, key string, payload []byte) {
	if b == nil {
		return
	}
	if len(payload) > moduleapi.MaxFanoutPayload {
		b.log.Debug("fanout: payload too large to relay", "topic", topic, "bytes", len(payload))
		return
	}
	msg, err := json.Marshal(message{Origin: b.origin, Topic: topic, Key: key, Payload: payload})
	if err != nil || len(msg) >= notifyLimit {
		return
	}
	select {
	case b.sends <- outbound{topic: topic, msg: string(msg)}:
	default:
		b.log.Warn("fanout: send queue full; event not relayed", "topic", topic)
	}
}

func (b *Bus) send(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case o := <-b.sends:
			sctx, cancel := context.WithTimeout(ctx, publishTimeout)
			if _, err := b.pool.Exec(sctx, `SELECT pg_notify($1, $2)`, channel, o.msg); err != nil {
				b.log.Warn("fanout: publish failed", "topic", o.topic, "error", err)
			}
			cancel()
		}
	}
}

// Subscribe implements moduleapi.Fanout.
func (b *Bus) Subscribe(topic string, fn func(key string, payload []byte)) {
	if b == nil {
		return
	}
	b.mu.Lock()
	b.subs[topic] = append(b.subs[topic], fn)
	b.mu.Unlock()
}

// Run sends and listens until ctx ends, reconnecting with backoff; events sent while it is
// reconnecting are lost, which the hubs' polls cover.
func (b *Bus) Run(ctx context.Context) {
	if b == nil {
		return
	}
	sent := make(chan struct{})
	go func() {
		defer close(sent)
		b.send(ctx)
	}()
	defer func() { <-sent }()
	backoff := retryMin
	for ctx.Err() == nil {
		started := time.Now()
		err := b.listen(ctx)
		if ctx.Err() != nil {
			return
		}
		if time.Since(started) > retryMax {
			backoff = retryMin
		}
		b.log.Warn("fanout: listener dropped; reconnecting", "error", err, "after", backoff)
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(2*backoff, retryMax)
	}
}

func (b *Bus) listen(ctx context.Context) error {
	pooled, err := b.pool.Acquire(ctx)
	if err != nil {
		return err
	}
	// LISTEN state lives on the connection, so it must not go back to the pool.
	conn := pooled.Hijack()
	defer func() { _ = conn.Close(context.Background()) }()
	if _, err := conn.Exec(ctx, "LISTEN "+channel); err != nil {
		return err
	}
	for {
		n, err := conn.WaitForNotification(ctx)
		if err != nil {
			return err
		}
		var msg message
		if json.Unmarshal([]byte(n.Payload), &msg) != nil || msg.Origin == b.origin {
			continue
		}
		b.mu.RLock()
		fns := b.subs[msg.Topic]
		b.mu.RUnlock()
		for _, fn := range fns {
			b.deliver(msg.Topic, fn, msg.Key, msg.Payload)
		}
	}
}

func (b *Bus) deliver(topic string, fn func(string, []byte), key string, payload []byte) {
	defer func() {
		if r := recover(); r != nil {
			b.log.Error("fanout: subscriber panicked", "topic", topic, "panic", r)
		}
	}()
	fn(key, payload)
}
