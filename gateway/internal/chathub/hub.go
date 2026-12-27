// Package chathub is the gateway's in-process pub/sub fan-out for live chat
// replies. The /agent/chat/stream ingestion (agentapi.ChatStreamHandler)
// publishes each dashboard-originated assistant message keyed by the per-chat
// session key; the dashboard's per-chat SSE endpoint (web,
// GET /api/chats/{id}/stream) subscribes by that same key and pushes the
// message to the browser the instant the gateway receives it — removing the
// frontend's transcript poll from the latency path.
//
// It is strictly an acceleration layer: the durable record still
// lands in Postgres via recordDashboardReply, and the dashboard's
// /api/chats/{id}/messages poll remains the initial load + fallback, so a
// missing or unsubscribed hub degrades to polling alone.
//
// Isolation is by key: a multi-session vessel multiplexes many chats through one pod, so
// publishing under the per-chat session key (chats.external_key, the "chat-…"
// key) keeps one chat's replies from interleaving into another's stream.
package chathub

import (
	"encoding/json"
	"sync"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// subBuffer bounds how many events a single subscriber can fall behind before
// the hub drops the newest rather than block the publisher. A dashboard reply
// is one event per assistant message/block, so a small buffer comfortably
// absorbs a burst while a slow client drains; a dead client's buffer fills and
// further publishes to it are dropped (never blocking ingestion).
const subBuffer = 32

// Event kinds. The zero value (KindText) keeps every existing producer that
// builds an Event{Text: …} working unchanged — a text event is one assistant
// message/block. KindStatus carries an ephemeral live-activity status (the agent
// is thinking / running a named tool / the session is booting) that the dashboard
// renders as a transient status line rather than a transcript bubble.
const (
	KindText   = ""
	KindStatus = "status"
	// KindTool says the chat logged a tool call; it carries nothing, the dashboard rereads its log.
	KindTool = "tool"
)

// Status phases for a KindStatus Event. PhaseIdle is terminal — it tells the
// dashboard the turn finished (freeze the elapsed timer) and is never retained as
// the sticky status, so a later subscriber doesn't inherit a stale "idle".
const (
	PhaseBooting  = "booting"  // pre-agent: pod waking / session bootstrapping
	PhaseThinking = "thinking" // agent working a turn, no specific tool
	PhaseTool     = "tool"     // agent running a named tool (Label says which)
	PhaseWaiting  = "waiting"  // agent blocked on the user
	PhaseIdle     = "idle"     // turn finished — clears the status line
)

// Event is one published chat event. For KindText, Text carries a complete
// assistant message/block (the transcript is written per block, not per token)
// and Seq is the durable per-chat seq when known (0 otherwise); the SSE layer uses
// it to give each block a stable message id so the browser groups blocks into bubbles. For
// KindStatus, Phase + Label describe the agent's live activity and Text/Seq are
// unused.
type Event struct {
	Kind  string
	Text  string
	Seq   int64
	Phase string
	Label string
}

// ToolEvent builds a KindTool event.
func ToolEvent() Event {
	return Event{Kind: KindTool}
}

// StatusEvent builds a KindStatus event for the given phase and human label.
func StatusEvent(phase, label string) Event {
	return Event{Kind: KindStatus, Phase: phase, Label: label}
}

// Hub fans published events out to per-key subscribers. The zero value is not
// usable; construct with New. A nil *Hub is safe: Publish no-ops and Subscribe
// returns a nil channel with a no-op cancel, so a deployment that never wires a
// hub simply has no SSE acceleration (the poll still works).
type Hub struct {
	mu   sync.Mutex
	subs map[string]map[chan Event]struct{}
	// lastStatus retains the most recent non-terminal KindStatus event per key so
	// a subscriber that connects mid-turn (or just after a booting status was
	// published, before its EventSource was open) immediately sees the current
	// activity — the publish→subscribe race the booting status would otherwise
	// lose. Cleared when real reply text arrives (KindText) or the turn ends
	// (PhaseIdle), so an idle chat never replays a stale status to a fresh viewer.
	lastStatus map[string]Event
	relay      moduleapi.Fanout
}

const relayTopic = "chat"

// Relay sends every Publish to the other replicas' hubs and delivers theirs here. Call it
// once, before the hub serves.
func (h *Hub) Relay(f moduleapi.Fanout) {
	if h == nil || f == nil {
		return
	}
	h.relay = f
	f.Subscribe(relayTopic, func(key string, payload []byte) {
		var ev Event
		if json.Unmarshal(payload, &ev) == nil {
			h.deliver(key, ev)
		}
	})
}

// New constructs an empty Hub ready for Subscribe/Publish.
func New() *Hub {
	return &Hub{
		subs:       make(map[string]map[chan Event]struct{}),
		lastStatus: make(map[string]Event),
	}
}

// Subscribe registers interest in events published under key and returns a
// receive channel plus a cancel func. The caller MUST invoke cancel (e.g. via
// defer) when it stops reading, or the subscriber leaks and its buffer wedges.
// A nil Hub or empty key yields a nil channel and a no-op cancel, so callers
// can subscribe unconditionally and fall back to polling when there's nothing
// to stream.
func (h *Hub) Subscribe(key string) (<-chan Event, func()) {
	if h == nil || key == "" {
		return nil, func() {}
	}
	ch := make(chan Event, subBuffer)
	h.mu.Lock()
	if h.subs == nil {
		h.subs = make(map[string]map[chan Event]struct{})
	}
	if h.lastStatus == nil {
		h.lastStatus = make(map[string]Event)
	}
	set := h.subs[key]
	if set == nil {
		set = make(map[chan Event]struct{})
		h.subs[key] = set
	}
	set[ch] = struct{}{}
	// Replay the current sticky status (if any) so a viewer opening a chat with a
	// turn already in flight — or one that just sent and is waiting for its pod to
	// wake — sees the live status without waiting for the next published event.
	// Safe under the lock: ch was just made with a non-zero buffer, so this never
	// blocks.
	if st, ok := h.lastStatus[key]; ok {
		ch <- st
	}
	h.mu.Unlock()

	var once sync.Once
	cancel := func() {
		once.Do(func() {
			h.mu.Lock()
			if set := h.subs[key]; set != nil {
				delete(set, ch)
				if len(set) == 0 {
					delete(h.subs, key)
				}
			}
			h.mu.Unlock()
			close(ch)
		})
	}
	return ch, cancel
}

// HasStatus reports whether key currently holds a sticky status — an activity
// line a subscriber would be caught up with on connect. The stream loop asks
// before reconciling, so a chat that never streamed a status costs nothing.
func (h *Hub) HasStatus(key string) bool {
	if h == nil || key == "" {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	_, ok := h.lastStatus[key]
	return ok
}

// Status returns key's sticky status, if it holds one.
func (h *Hub) Status(key string) (Event, bool) {
	if h == nil || key == "" {
		return Event{}, false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	ev, ok := h.lastStatus[key]
	return ev, ok
}

// Publish delivers ev to every current subscriber of key. It never blocks: a
// subscriber whose buffer is full (a slow or dead browser) drops the event
// rather than stalling the ingestion POST that called Publish — the durable
// Postgres record and the dashboard poll still carry the message, so a dropped
// delta only costs that one client a bit of latency until its next poll. A nil
// Hub or empty key is a no-op.
func (h *Hub) Publish(key string, ev Event) {
	if h == nil || key == "" {
		return
	}
	h.deliver(key, ev)
	if h.relay != nil {
		if payload, err := json.Marshal(ev); err == nil {
			h.relay.Publish(relayTopic, key, payload)
		}
	}
}

func (h *Hub) deliver(key string, ev Event) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.lastStatus == nil {
		h.lastStatus = make(map[string]Event)
	}
	// Maintain the sticky status so a subscriber connecting mid-turn can be caught
	// up (see lastStatus). A non-terminal status becomes the sticky; real reply
	// text or a terminal idle clears it so a fresh viewer of an idle chat sees
	// nothing rather than a stale status.
	switch {
	case ev.Kind == KindStatus && ev.Phase != PhaseIdle:
		h.lastStatus[key] = ev
	case ev.Kind == KindStatus && ev.Phase == PhaseIdle:
		delete(h.lastStatus, key)
	case ev.Kind == KindText:
		delete(h.lastStatus, key)
	}
	// Hold h.mu across the non-blocking send so cancel() cannot close ch mid-send.
	for ch := range h.subs[key] {
		select {
		case ch <- ev:
		default: // subscriber is behind; drop rather than block ingestion
		}
	}
}
