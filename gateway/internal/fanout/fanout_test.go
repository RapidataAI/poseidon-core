package fanout

import (
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/RapidataAI/poseidon-core/gateway/internal/db/dbtest"
)

func TestBusDeliverRecoversSubscriberPanic(t *testing.T) {
	b := New(nil, "pod-a", slog.New(slog.NewTextHandler(io.Discard, nil)))
	called := false
	b.deliver("t", func(string, []byte) { panic("boom") }, "k", nil)
	b.deliver("t", func(string, []byte) { called = true }, "k", nil)
	if !called {
		t.Fatal("sibling subscriber did not run after panic")
	}
}

// A publisher (a hub publish on an agent's request) never waits on Postgres: a full queue drops.
func TestBusPublishNeverBlocks(t *testing.T) {
	b := New(nil, "pod-a", slog.New(slog.NewTextHandler(io.Discard, nil)))
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range sendQueueCap + 1 {
			b.Publish("t", "k", []byte("v"))
		}
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Publish blocked with nothing sending")
	}
	if len(b.sends) != sendQueueCap {
		t.Fatalf("queued %d, want the first %d", len(b.sends), sendQueueCap)
	}
}

func TestBusRelaysToOtherReplicasOnly(t *testing.T) {
	ctx := t.Context()
	database := dbtest.OpenDB(t)

	a, b := New(database.Pool, "pod-a", slog.Default()), New(database.Pool, "pod-b", slog.Default())
	got := make(chan string, 4)
	a.Subscribe("t", func(key string, _ []byte) { got <- "a:" + key })
	b.Subscribe("t", func(key string, p []byte) { got <- "b:" + key + ":" + string(p) })
	go a.Run(ctx)
	go b.Run(ctx)

	deadline := time.After(10 * time.Second)
	for {
		a.Publish("t", "k", []byte("v"))
		select {
		case m := <-got:
			if m != "b:k:v" {
				t.Fatalf("got %q, want only the other replica to hear it", m)
			}
			return
		case <-time.After(200 * time.Millisecond):
		case <-deadline:
			t.Fatal("the other replica never heard the publish")
		}
	}
}
