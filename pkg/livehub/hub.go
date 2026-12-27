// Package livehub fans a module's keyed live events out to the streams watching each key, on every
// gateway replica once Relay is set, and tracks the seqs a collaborative doc's stream relayed.
package livehub

import (
	"encoding/json"
	"sync"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// KindUpdate carries one accepted Yjs update and the seq it took (UpdateEvent); KindResync tells an
// editor to fetch the doc's state (SeqEvent) because an update was too big to relay, or was lost.
const (
	KindUpdate = "update"
	KindResync = "resync"
)

// Event is one hub message; it crosses replicas as JSON, so its field names are wire format.
type Event struct {
	Kind    string
	Payload json.RawMessage `json:",omitempty"`
}

// UpdateEvent is the update event's data; Update is base64 on the wire.
type UpdateEvent struct {
	Update []byte `json:"update"`
	Seq    int64  `json:"seq"`
}

// SeqEvent is the data of an event that only names a seq.
type SeqEvent struct {
	Seq int64 `json:"seq"`
}

// Hub fans events out to the live streams subscribed to each key. All methods are safe on a nil *Hub.
type Hub struct {
	mu     sync.Mutex
	subs   map[string]map[chan Event]struct{}
	relay  moduleapi.Fanout
	buffer int
}

// New builds an empty Hub whose subscribers each hold up to buffer events; past that a slow
// subscriber's events are dropped rather than block the publisher.
func New(buffer int) *Hub {
	return &Hub{subs: make(map[string]map[chan Event]struct{}), buffer: buffer}
}

// Relay sends every Publish to the other replicas' hubs and delivers theirs here. Call it once,
// before the hub serves.
func (h *Hub) Relay(f moduleapi.Fanout) {
	if h == nil || f == nil {
		return
	}
	h.relay = f
	f.Subscribe("events", func(key string, payload []byte) {
		var ev Event
		if json.Unmarshal(payload, &ev) == nil {
			h.deliver(key, ev)
		}
	})
}

// Subscribe registers a subscriber for key and returns its channel plus a cancel that
// unsubscribes and closes the channel.
func (h *Hub) Subscribe(key string) (<-chan Event, func()) {
	if h == nil {
		return nil, func() {}
	}
	ch := make(chan Event, h.buffer)
	h.mu.Lock()
	if h.subs[key] == nil {
		h.subs[key] = make(map[chan Event]struct{})
	}
	h.subs[key][ch] = struct{}{}
	h.mu.Unlock()
	var once sync.Once
	return ch, func() {
		once.Do(func() {
			h.mu.Lock()
			delete(h.subs[key], ch)
			if len(h.subs[key]) == 0 {
				delete(h.subs, key)
			}
			h.mu.Unlock()
			close(ch)
		})
	}
}

// Publish delivers ev to key's subscribers here and on the other replicas, without blocking. An
// event too big for Fanout stays on this replica, except an update, which relays as resync.
func (h *Hub) Publish(key string, ev Event) {
	if h == nil {
		return
	}
	h.deliver(key, ev)
	if h.relay == nil {
		return
	}
	payload, err := json.Marshal(ev)
	if err != nil {
		return
	}
	if len(payload) > moduleapi.MaxFanoutPayload {
		if ev.Kind != KindUpdate {
			return
		}
		var u UpdateEvent
		_ = json.Unmarshal(ev.Payload, &u)
		resync, _ := json.Marshal(SeqEvent{Seq: u.Seq})
		payload, _ = json.Marshal(Event{Kind: KindResync, Payload: resync})
	}
	h.relay.Publish("events", key, payload)
}

// PublishUpdate announces an accepted Yjs update to key's editors.
func (h *Hub) PublishUpdate(key string, update []byte, seq int64) {
	payload, _ := json.Marshal(UpdateEvent{Update: update, Seq: seq})
	h.Publish(key, Event{Kind: KindUpdate, Payload: payload})
}

func (h *Hub) deliver(key string, ev Event) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for ch := range h.subs[key] {
		select {
		case ch <- ev:
		default:
		}
	}
}
