package chathub

import (
	"sync"
	"testing"
)

// Isolation by key is the core invariant: a vessel can multiplex many chats, so a
// reply published under one chat's session key must never reach another's stream.
func TestHub_IsolatesByKey(t *testing.T) {
	h := New()
	a, cancelA := h.Subscribe("chat-a")
	defer cancelA()
	b, cancelB := h.Subscribe("chat-b")
	defer cancelB()

	h.Publish("chat-a", Event{Text: "for-a"})

	select {
	case ev := <-a:
		if ev.Text != "for-a" {
			t.Fatalf("chat-a got %q, want %q", ev.Text, "for-a")
		}
	default:
		t.Fatal("chat-a received nothing")
	}
	select {
	case ev := <-b:
		t.Fatalf("chat-b leaked an event for chat-a: %q", ev.Text)
	default:
	}
}

func TestHub_FanOutToMultipleSubscribers(t *testing.T) {
	h := New()
	a, cancelA := h.Subscribe("chat-a")
	defer cancelA()
	b, cancelB := h.Subscribe("chat-a")
	defer cancelB()

	h.Publish("chat-a", Event{Text: "broadcast"})

	for i, ch := range []<-chan Event{a, b} {
		select {
		case ev := <-ch:
			if ev.Text != "broadcast" {
				t.Fatalf("subscriber %d got %q", i, ev.Text)
			}
		default:
			t.Fatalf("subscriber %d received nothing", i)
		}
	}
}

// A cancelled subscriber stops receiving and is removed; publishing afterwards
// must not panic on the closed channel.
func TestHub_CancelStopsDelivery(t *testing.T) {
	h := New()
	ch, cancel := h.Subscribe("chat-a")
	cancel()

	if _, open := <-ch; open {
		t.Fatal("cancel should close the subscriber channel")
	}
	h.Publish("chat-a", Event{Text: "after-cancel"}) // must not panic
}

// Concurrent Publish and Subscribe/cancel must not race or panic on a closed channel.
func TestHub_ConcurrentPublishAndCancel(t *testing.T) {
	h := New()
	var wg sync.WaitGroup
	stop := make(chan struct{})
	for range 4 {
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
					h.Publish("chat-a", Event{Text: "delta"})
				}
			}
		})
	}
	for range 200 {
		_, cancel := h.Subscribe("chat-a")
		cancel()
	}
	close(stop)
	wg.Wait()
}

// Publish never blocks: once a subscriber's buffer fills (a dead/slow browser),
// further events are dropped rather than stalling the ingestion POST.
func TestHub_PublishDoesNotBlockOnFullBuffer(t *testing.T) {
	h := New()
	_, cancel := h.Subscribe("chat-a")
	defer cancel()

	// Overfill well past subBuffer; if Publish blocked, this would deadlock.
	for range subBuffer * 4 {
		h.Publish("chat-a", Event{Text: "x"})
	}
}

// A nil hub and an empty key yield no channel and never panic.
func TestHub_NoOps(t *testing.T) {
	for name, h := range map[string]*Hub{"nil hub": nil, "empty key": New()} {
		key := "chat-a"
		if h != nil {
			key = ""
		}
		ch, cancel := h.Subscribe(key)
		if ch != nil {
			t.Fatalf("%s: want a nil channel", name)
		}
		cancel()
		h.Publish(key, Event{Text: "noop"})
	}
}

// The last status is replayed to a late subscriber (the booting race) until reply text or a
// terminal idle clears it; a live subscriber still sees every event.
func TestHub_StickyStatus(t *testing.T) {
	for _, tc := range []struct {
		name      string
		published []Event
		wantLate  string
	}{
		{"status replayed", []Event{StatusEvent(PhaseBooting, "Starting your session…")}, PhaseBooting},
		{"text clears it", []Event{StatusEvent(PhaseThinking, "Thinking…"), {Text: "the reply"}}, ""},
		{"idle delivered but not sticky", []Event{StatusEvent(PhaseThinking, "Thinking…"), StatusEvent(PhaseIdle, "")}, ""},
	} {
		h := New()
		live, cancelLive := h.Subscribe("chat-a")
		for _, ev := range tc.published {
			h.Publish("chat-a", ev)
		}
		for _, want := range tc.published {
			if ev := <-live; ev.Phase != want.Phase || ev.Text != want.Text {
				t.Fatalf("%s: live got %+v, want %+v", tc.name, ev, want)
			}
		}
		cancelLive()
		late, cancelLate := h.Subscribe("chat-a")
		select {
		case ev := <-late:
			if ev.Kind != KindStatus || ev.Phase != tc.wantLate {
				t.Fatalf("%s: late subscriber got %+v, want %q", tc.name, ev, tc.wantLate)
			}
		default:
			if tc.wantLate != "" {
				t.Fatalf("%s: late subscriber received nothing", tc.name)
			}
		}
		cancelLate()
	}
}
