package db

import (
	"context"
	"errors"
	"testing"
)

func TestKeyQueueHoldsOneCallerPerKey(t *testing.T) {
	var q keyQueue
	leave, err := q.enter(t.Context(), "a")
	if err != nil {
		t.Fatal(err)
	}
	other, err := q.enter(t.Context(), "b")
	if err != nil {
		t.Fatalf("another key waited: %v", err)
	}
	other()
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := q.enter(ended, "a"); !errors.Is(err, context.Canceled) {
		t.Fatalf("a held key let a second caller in: %v", err)
	}
	leave()
	again, err := q.enter(t.Context(), "a")
	if err != nil {
		t.Fatalf("a freed key stayed held: %v", err)
	}
	again()
	if len(q.slots) != 0 {
		t.Fatalf("slots left behind: %v", q.slots)
	}
}
