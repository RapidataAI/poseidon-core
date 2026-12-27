package obs

import (
	"context"
	"testing"
	"time"

	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"
)

func TestSetupTraces(t *testing.T) {
	cases := []struct {
		name     string
		enabled  string
		endpoint *string
		want     bool
	}{
		{"disabled", "false", nil, false},
		{"empty endpoint is the kill switch", "true", ptr(""), false},
		{"unset endpoint", "true", nil, false},
		{"enabled", "", ptr("http://127.0.0.1:1"), true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setOTelEnv(t, TracesEnabledEnv, tc.enabled, tc.endpoint)
			h, err := SetupTraces(context.Background(), "poseidon-test")
			if err != nil {
				t.Fatal(err)
			}
			if h.Enabled != tc.want {
				t.Fatalf("Enabled = %v, want %v", h.Enabled, tc.want)
			}
			_, isSDK := h.Provider.(*sdktrace.TracerProvider)
			_, isNoop := h.Provider.(noop.TracerProvider)
			if isSDK != tc.want || (!tc.want && tc.enabled == "false" && !isNoop) {
				t.Fatalf("provider is %T", h.Provider)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			if err := h.Shutdown(ctx); err != nil && !tc.want {
				t.Fatal(err)
			}
		})
	}
}

// The traceparent round trip is the only thing holding the gateway's trace and
// the operator's startup span together, and it crosses a process boundary as a
// stored annotation — so it is asserted end to end rather than trusted.
func TestTraceparentRoundTrip(t *testing.T) {
	provider := sdktrace.NewTracerProvider()
	ctx, span := provider.Tracer("test").Start(context.Background(), "create-vessel")
	defer span.End()

	traceparent := Traceparent(ctx)
	if traceparent == "" {
		t.Fatal("an active span must yield a traceparent")
	}

	link := LinkFromTraceparent(traceparent)
	if !link.SpanContext.IsValid() {
		t.Fatalf("traceparent %q did not extract into a valid link", traceparent)
	}
	if got, want := link.SpanContext.TraceID(), span.SpanContext().TraceID(); got != want {
		t.Errorf("link trace id = %s, want %s", got, want)
	}
	if got, want := link.SpanContext.SpanID(), span.SpanContext().SpanID(); got != want {
		t.Errorf("link span id = %s, want %s", got, want)
	}
	if got := Traceparent(context.Background()); got != "" {
		t.Errorf("Traceparent with no span = %q, want empty", got)
	}
}

// A vessel created before the annotation existed, or one whose annotation was
// mangled, must get an unlinked span rather than a broken one.
func TestLinkFromTraceparentInvalid(t *testing.T) {
	for _, in := range []string{
		"",
		"   ",
		"not-a-traceparent",
		"00-00000000000000000000000000000000-0000000000000000-01", // all-zero ids
	} {
		if link := LinkFromTraceparent(in); link.SpanContext.IsValid() {
			t.Errorf("LinkFromTraceparent(%q) yielded a valid link", in)
		}
	}
}

func TestTracesEnabledDefaultsOn(t *testing.T) {
	cases := map[string]bool{
		"":       true,
		"true":   true,
		"false":  false,
		"banana": true, // a typo in a Helm value must not silence telemetry
	}
	for in, want := range cases {
		t.Setenv(TracesEnabledEnv, in)
		if got := tracesEnabled(); got != want {
			t.Errorf("tracesEnabled with %q = %v, want %v", in, got, want)
		}
	}
}

// A webhook answers immediately and does the real work on a goroutine that must
// outlive the response. The trace has to survive that handoff or the vessel the
// task creates starts a trace of its own; the cancellation must not.
func TestDetachedTraceContext(t *testing.T) {
	provider := sdktrace.NewTracerProvider()
	ctx, span := provider.Tracer("test").Start(context.Background(), "POST /webhook/github")
	defer span.End()

	cancellable, cancel := context.WithCancel(ctx)
	detached := DetachedTraceContext(cancellable)
	cancel()

	if err := detached.Err(); err != nil {
		t.Errorf("detached context is cancelled (%v); the background task must survive the response", err)
	}
	sc := trace.SpanContextFromContext(detached)
	if got, want := sc.TraceID(), span.SpanContext().TraceID(); got != want {
		t.Errorf("detached trace id = %s, want %s", got, want)
	}
	if got, want := sc.SpanID(), span.SpanContext().SpanID(); got != want {
		t.Errorf("detached span id = %s, want %s", got, want)
	}
	if sc := trace.SpanContextFromContext(DetachedTraceContext(context.Background())); sc.IsValid() {
		t.Error("no span in, no span context out")
	}
}
