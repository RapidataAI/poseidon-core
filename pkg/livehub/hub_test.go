package livehub

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi/moduletest"
)

// A key's events reach only its subscribers, here and on another replica; an update too big for
// Fanout relays as resync while local editors get it whole; a slow subscriber never blocks Publish,
// cancel is idempotent, and a nil hub is inert.
func TestHub(t *testing.T) {
	fa, fb := moduletest.LinkedFanouts()
	h, other := New(4), New(4)
	h.Relay(fa)
	other.Relay(fb)
	here, cancelHere := h.Subscribe("a")
	elsewhere, cancelElsewhere := h.Subscribe("b")
	defer cancelElsewhere()
	there, cancelThere := other.Subscribe("a")
	defer cancelThere()

	h.Publish("a", Event{Kind: "presence", Payload: json.RawMessage(`{"x":1}`)})
	if ev := <-there; ev.Kind != "presence" || string(ev.Payload) != `{"x":1}` {
		t.Fatalf("relayed as %+v", ev)
	}
	<-here
	h.PublishUpdate("a", make([]byte, moduleapi.MaxFanoutPayload), 8)
	if ev := <-there; ev.Kind != KindResync || string(ev.Payload) != `{"seq":8}` {
		t.Fatalf("oversized update relayed as %s %s, want resync", ev.Kind, ev.Payload)
	}
	var whole UpdateEvent
	if ev := <-here; ev.Kind != KindUpdate || json.Unmarshal(ev.Payload, &whole) != nil || len(whole.Update) != moduleapi.MaxFanoutPayload {
		t.Fatalf("local editors got %s with %d bytes", ev.Kind, len(whole.Update))
	}
	select {
	case ev := <-elsewhere:
		t.Fatalf("subscriber of b got %+v", ev)
	default:
	}

	for range 12 {
		h.Publish("a", Event{Kind: "presence"})
	}
	cancelHere()
	cancelHere()
	for range here {
	}

	var nilHub *Hub
	ch, cancel := nilHub.Subscribe("a")
	defer cancel()
	nilHub.Publish("a", Event{})
	if ch != nil {
		t.Fatal("nil hub returned a channel")
	}
}

// A stream relays seqs as they come; a hole that stays open past GapWait means one was dropped.
func TestSeqTrackerFindsALostUpdate(t *testing.T) {
	now := time.Now()
	s := NewSeqTracker(4)
	s.Saw(5, now)
	s.Saw(7, now)
	if s.GapOlderThan(now.Add(GapWait / 2)) {
		t.Fatal("a gap is reported before GapWait")
	}
	s.Saw(6, now)
	if s.GapOlderThan(now.Add(2*GapWait)) || s.Behind(7) || !s.Behind(8) {
		t.Fatalf("filled gap still open: next = %d", s.next)
	}
	s.Saw(10, now)
	if !s.GapOlderThan(now.Add(GapWait)) {
		t.Fatal("the missing 8 and 9 are not reported")
	}
	s.Reset(10)
	if s.GapOlderThan(now.Add(time.Hour)) || s.next != 11 || s.Max() != 10 {
		t.Fatalf("after resync: next = %d", s.next)
	}
}
