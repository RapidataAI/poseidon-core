package chathub

import (
	"testing"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi/moduletest"
)

func TestRelayReachesSubscriberOnAnotherReplica(t *testing.T) {
	fa, fb := moduletest.LinkedFanouts()
	a, b := New(), New()
	a.Relay(fa)
	b.Relay(fb)
	ch, cancel := b.Subscribe("chat-a")
	defer cancel()

	a.Publish("chat-a", StatusEvent(PhaseTool, "Bash"))

	select {
	case ev := <-ch:
		if ev.Kind != KindStatus || ev.Label != "Bash" {
			t.Fatalf("got %+v, want the Bash status", ev)
		}
	default:
		t.Fatal("a viewer on the other replica received nothing")
	}
	if _, ok := b.Status("chat-a"); !ok {
		t.Fatal("the other replica holds no sticky status for a viewer connecting mid-turn")
	}
}
