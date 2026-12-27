package ctxutil

import (
	"context"
	"testing"
	"time"

	"go.opentelemetry.io/otel/trace"
)

func TestWithoutValuesDropsValuesAndPreservesCancellation(t *testing.T) {
	type key struct{}
	deadline := time.Now().Add(time.Minute)
	sc := trace.NewSpanContext(trace.SpanContextConfig{
		TraceID:    trace.TraceID{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16},
		SpanID:     trace.SpanID{1, 2, 3, 4, 5, 6, 7, 8},
		TraceFlags: trace.FlagsSampled,
	})
	parent := trace.ContextWithSpanContext(context.WithValue(context.Background(), key{}, "secret"), sc)
	base, cancel := context.WithDeadline(parent, deadline)
	defer cancel()

	stripped := WithoutValues(base)
	if _, ok := stripped.(interface{ AfterFunc(func()) func() bool }); !ok {
		t.Fatal("WithoutValues(traced) must expose AfterFunc to avoid watcher goroutines")
	}
	if stripped.Value(key{}) != nil {
		t.Fatalf("expected nil value, got %v", stripped.Value(key{}))
	}
	if gotSC := trace.SpanContextFromContext(stripped); !gotSC.Equal(sc) {
		t.Fatalf("span context = %v, want %v", gotSC, sc)
	}
	gotDeadline, ok := stripped.Deadline()
	if !ok || !gotDeadline.Equal(deadline) {
		t.Fatalf("deadline = (%v, %v), want (%v, true)", gotDeadline, ok, deadline)
	}
	cancel()
	select {
	case <-stripped.Done():
	default:
		t.Fatal("expected cancellation to propagate")
	}
	if stripped.Err() == nil {
		t.Fatal("expected non-nil Err after cancel")
	}
	var nilCtx context.Context
	if WithoutValues(nilCtx).Err() != nil {
		t.Fatal("nil parent should default to non-canceled background context")
	}
}
