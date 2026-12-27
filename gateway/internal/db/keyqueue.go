package db

import (
	"context"
	"sync"
)

// keyQueue lets one caller per key through at a time; the zero value is ready.
type keyQueue struct {
	mu    sync.Mutex
	slots map[string]*keySlot
}

type keySlot struct {
	turn chan struct{}
	refs int
}

// enter waits for key's turn or ctx's end; leave gives the turn up.
func (q *keyQueue) enter(ctx context.Context, key string) (leave func(), err error) {
	q.mu.Lock()
	s := q.slots[key]
	if s == nil {
		if q.slots == nil {
			q.slots = map[string]*keySlot{}
		}
		s = &keySlot{turn: make(chan struct{}, 1)}
		q.slots[key] = s
	}
	s.refs++
	q.mu.Unlock()
	drop := func() {
		q.mu.Lock()
		defer q.mu.Unlock()
		if s.refs--; s.refs == 0 {
			delete(q.slots, key)
		}
	}
	select {
	case s.turn <- struct{}{}:
		return func() { <-s.turn; drop() }, nil
	case <-ctx.Done():
		drop()
		return nil, ctx.Err()
	}
}
