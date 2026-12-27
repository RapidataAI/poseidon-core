package obs

import (
	"bytes"
	"context"
	"testing"

	"github.com/go-logr/logr"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

func assertCorrelated(t *testing.T, rec map[string]any, sc trace.SpanContext) {
	t.Helper()
	if got, want := rec[KeyTraceID], sc.TraceID().String(); got != want {
		t.Errorf("%s = %v, want %s", KeyTraceID, got, want)
	}
	if got, want := rec[KeySpanID], sc.SpanID().String(); got != want {
		t.Errorf("%s = %v, want %s", KeySpanID, got, want)
	}
}

// The operator path, end to end through the real chain: obs.Logger's handler,
// the logr bridge over it, a logger in the context, and a log line written the
// way a reconcile writes one. logr carries no context, so the ids can only
// arrive as values.
func TestLogrBridgedLoggerInsideSpanIsCorrelated(t *testing.T) {
	var buf bytes.Buffer
	bridged := logr.FromSlogHandler(loggerTo(&buf, "poseidon-operator").Handler())

	ctx, span := sdktrace.NewTracerProvider().Tracer("test").Start(context.Background(), "vessel.startup")
	defer span.End()
	ctx = logr.NewContext(ctx, bridged)

	ctx = ContextWithSpanLogger(ctx, span.SpanContext())

	// Exactly how the reconciler logs: pull the logger back out of the context.
	logger, err := logr.FromContext(ctx)
	if err != nil {
		t.Fatalf("logger missing from context: %v", err)
	}
	logger.Info("vessel startup recorded", "vessel", "session-00431cba")

	rec := decode(t, &buf)
	assertCorrelated(t, rec, span.SpanContext())
	if rec[KeyService] != "poseidon-operator" {
		t.Errorf("%s = %v, want poseidon-operator", KeyService, rec[KeyService])
	}
	if rec[KeySeverity] != "INFO" {
		t.Errorf("%s = %v, want INFO", KeySeverity, rec[KeySeverity])
	}
	// The canonical keys have to stay top-level for the receiver to find them,
	// and the caller's own values must survive alongside them.
	if rec["vessel"] != "session-00431cba" {
		t.Errorf("caller values lost: %v", rec)
	}
}

func TestSpanLogAttrs(t *testing.T) {
	if got := SpanLogAttrs(trace.SpanContext{}); got != nil {
		t.Errorf("invalid span context yielded %v, want nil", got)
	}

	_, span := sdktrace.NewTracerProvider().Tracer("test").Start(context.Background(), "s")
	defer span.End()
	got := SpanLogAttrs(span.SpanContext())
	want := []any{
		KeyTraceID, span.SpanContext().TraceID().String(),
		KeySpanID, span.SpanContext().SpanID().String(),
	}
	if len(got) != len(want) {
		t.Fatalf("SpanLogAttrs = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("SpanLogAttrs = %v, want %v", got, want)
		}
	}

	// With no span or no logr logger the context comes back unchanged rather than inventing one.
	ctx := context.Background()
	if ContextWithSpanLogger(ctx, trace.SpanContext{}) != ctx || ContextWithSpanLogger(ctx, span.SpanContext()) != ctx {
		t.Error("a context with no span or no logr logger must be returned unchanged")
	}
}
