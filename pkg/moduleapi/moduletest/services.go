package moduletest

import (
	"maps"
	"sync"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// WithService makes Use(name) return v, as if a required module had offered it.
func WithService(name string, v any) Option {
	return func(h *Host) {
		if h.services == nil {
			h.services = map[string]any{}
		}
		h.services[name] = v
	}
}

// Services implements moduleapi.Host.
func (h *Host) Services() moduleapi.ServicePoint { return services{h} }

// Offered returns what the module offered, by name.
func (h *Host) Offered() map[string]any {
	h.mu.Lock()
	defer h.mu.Unlock()
	return maps.Clone(h.offered)
}

type services struct{ h *Host }

func (s services) Offer(name string, v any) {
	s.h.mu.Lock()
	defer s.h.mu.Unlock()
	if s.h.sealed || v == nil {
		s.h.t.Fatalf("moduletest: %s offered %s outside Provision or without a value", s.h.manifest.ID, name)
	}
	if err := moduleapi.CheckOffer(s.h.manifest, name); err != nil {
		s.h.t.Fatal(err)
	}
	if s.h.offered == nil {
		s.h.offered = map[string]any{}
	}
	s.h.offered[name] = v
}

func (s services) Use(name string) (any, bool) {
	if err := moduleapi.CheckUse(s.h.manifest, name); err != nil {
		s.h.t.Fatal(err)
	}
	v, ok := s.h.services[name]
	return v, ok
}

// Fanout implements moduleapi.Host: one fake host is one replica, so nothing is relayed.
func (h *Host) Fanout() moduleapi.Fanout { return nopFanout{} }

type nopFanout struct{}

func (nopFanout) Publish(string, string, []byte)         {}
func (nopFanout) Subscribe(string, func(string, []byte)) {}

// LinkedFanouts are two replicas' Fanouts: a Publish on one reaches the other's Subscribe
// at once, never its own.
func LinkedFanouts() (a, b moduleapi.Fanout) {
	x, y := &linkedFanout{}, &linkedFanout{}
	x.peer, y.peer = y, x
	return x, y
}

type linkedFanout struct {
	mu   sync.Mutex
	subs map[string][]func(string, []byte)
	peer *linkedFanout
}

func (f *linkedFanout) Publish(topic, key string, payload []byte) {
	f.peer.mu.Lock()
	fns := f.peer.subs[topic]
	f.peer.mu.Unlock()
	for _, fn := range fns {
		fn(key, payload)
	}
}

func (f *linkedFanout) Subscribe(topic string, fn func(string, []byte)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.subs == nil {
		f.subs = map[string][]func(string, []byte){}
	}
	f.subs[topic] = append(f.subs[topic], fn)
}
