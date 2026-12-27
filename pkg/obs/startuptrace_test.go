package obs

import (
	"context"
	"testing"
	"time"

	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

// startupTracer mirrors the provider SetupTraces builds — the forced-id generator
// is what the whole predetermined-identity scheme rests on, so the tests exercise
// it rather than a plain provider.
func startupTracer(t *testing.T) (*OperatorTracer, *tracetest.SpanRecorder) {
	t.Helper()
	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(
		sdktrace.WithSpanProcessor(recorder),
		sdktrace.WithSampler(suppressingSampler{sdktrace.ParentBased(sdktrace.AlwaysSample())}),
		sdktrace.WithIDGenerator(startupIDGenerator{}),
	)
	tracer, err := NewOperatorTracer(provider)
	if err != nil {
		t.Fatal(err)
	}
	return tracer, recorder
}

func TestStartupSpanContextRoundTrip(t *testing.T) {
	sc := NewStartupSpanContext()
	if !sc.IsValid() {
		t.Fatal("minted span context is invalid")
	}
	if !sc.IsSampled() {
		t.Error("startup span context must be sampled, or its children are dropped")
	}
	got := DecodeSpanContext(EncodeSpanContext(sc))
	if got.TraceID() != sc.TraceID() || got.SpanID() != sc.SpanID() {
		t.Errorf("round trip = %s/%s, want %s/%s", got.TraceID(), got.SpanID(), sc.TraceID(), sc.SpanID())
	}
	if other := NewStartupSpanContext(); other.TraceID() == sc.TraceID() || other.SpanID() == sc.SpanID() {
		t.Error("minted a duplicate startup span context")
	}
	if got := EncodeSpanContext(trace.SpanContext{}); got != "" {
		t.Errorf("EncodeSpanContext(zero) = %q, want empty", got)
	}
	if sc := DecodeSpanContext("garbage"); sc.IsValid() {
		t.Error("DecodeSpanContext(garbage) yielded a valid span context")
	}
}

// THE deliverable: the phases and the envelope have to come out as one tree, even
// though they are emitted from different reconcile passes and the parent is
// emitted last. A flat trace is exactly the bug this fixes.
func TestStartupPhasesNestUnderTheStartupSpan(t *testing.T) {
	tracer, recorder := startupTracer(t)

	startup := NewStartupSpanContext()
	v := VesselRef{
		Name:         "session-00431cba",
		Kind:         "session",
		Owner:        "riley@example.com",
		StartupTrace: EncodeSpanContext(startup),
	}
	created := time.Now().Add(-93 * time.Second)

	// Pass 1: credentials, exposure, pod created.
	for _, phase := range []struct {
		name  string
		start time.Time
	}{
		{SpanVesselCredentials, created.Add(2 * time.Second)},
		{SpanVesselExposure, created.Add(3 * time.Second)},
		{SpanVesselPodCreate, created.Add(5 * time.Second)},
	} {
		_, span := tracer.StartupPhase(context.Background(), v, phase.name, phase.start)
		span.End()
	}
	// Pass N, minutes later: the pod is finally Ready.
	_, wait := tracer.StartupPhase(context.Background(), v, SpanVesselWaitReady, created.Add(6*time.Second))
	wait.End()
	// And only now is the envelope emitted, taking the predetermined ids.
	tracer.VesselStartup(context.Background(), v, created)

	spans := recorder.Ended()
	if len(spans) != 5 {
		t.Fatalf("recorded %d spans, want 5", len(spans))
	}

	var root sdktrace.ReadOnlySpan
	children := map[string]sdktrace.ReadOnlySpan{}
	for _, s := range spans {
		if s.Name() == SpanVesselStartup {
			root = s
			continue
		}
		children[s.Name()] = s
	}
	if root == nil {
		t.Fatal("no vessel.startup span")
	}
	// The envelope took the persisted identity, which is the only reason the
	// children point at it.
	if root.SpanContext().TraceID() != startup.TraceID() {
		t.Errorf("startup trace id = %s, want the persisted %s", root.SpanContext().TraceID(), startup.TraceID())
	}
	if root.SpanContext().SpanID() != startup.SpanID() {
		t.Errorf("startup span id = %s, want the persisted %s", root.SpanContext().SpanID(), startup.SpanID())
	}
	if root.Parent().IsValid() {
		t.Error("vessel.startup must stay a root")
	}

	for _, name := range []string{
		SpanVesselCredentials, SpanVesselExposure,
		SpanVesselPodCreate, SpanVesselWaitReady,
	} {
		child, ok := children[name]
		if !ok {
			t.Errorf("missing phase span %q", name)
			continue
		}
		if child.SpanContext().TraceID() != startup.TraceID() {
			t.Errorf("%s trace id = %s, want %s", name, child.SpanContext().TraceID(), startup.TraceID())
		}
		if child.Parent().SpanID() != startup.SpanID() {
			t.Errorf("%s parent = %s, want the startup span %s", name, child.Parent().SpanID(), startup.SpanID())
		}
		// Phases carry the join key and nothing else; the owner email stays on
		// the startup span alone.
		assertSpanKeys(t, child, AttrVesselName, AttrVesselKind)
	}
}

// A phase back-dated across passes has to report the wall-clock it really took,
// not the length of the pass that noticed it was over.
func TestWaitReadyPhaseIsBackDated(t *testing.T) {
	tracer, recorder := startupTracer(t)
	v := VesselRef{Name: "session-x", Kind: "session", StartupTrace: EncodeSpanContext(NewStartupSpanContext())}

	podStarted := time.Now().Add(-80 * time.Second)
	_, span := tracer.StartupPhase(context.Background(), v, SpanVesselWaitReady, podStarted)
	span.End()

	got := onlySpan(t, recorder)
	if !got.StartTime().Equal(podStarted) {
		t.Errorf("start = %v, want the pod-creation stamp %v", got.StartTime(), podStarted)
	}
	if d := got.EndTime().Sub(got.StartTime()); d < 79*time.Second {
		t.Errorf("wait duration = %v, want ≈80s", d)
	}
}

// Outside a startup window there is no persisted identity, so the phase helpers
// are inert — a wake and every steady-state pass stay span-free.
func TestStartupPhaseOutsideTheWindowIsInert(t *testing.T) {
	tracer, recorder := startupTracer(t)
	ctx, span := tracer.StartupPhase(context.Background(), testVessel(), SpanVesselPodCreate, time.Now())
	span.End()
	if got := len(recorder.Ended()); got != 0 {
		t.Errorf("recorded %d spans outside a startup window, want 0", got)
	}
	if ctx == nil {
		t.Error("must still return a usable context")
	}

	var nilTracer *OperatorTracer
	_, span = nilTracer.StartupPhase(context.Background(), testVessel(), SpanVesselPodCreate, time.Now())
	span.End()
}

// A prompt delivered during startup belongs to that startup; one delivered after
// it opens its own trace.
func TestPromptDeliverJoinsTheStartupTrace(t *testing.T) {
	tracer, recorder := startupTracer(t)
	startup := NewStartupSpanContext()
	v := testVessel()
	v.StartupTrace = EncodeSpanContext(startup)

	_, span := tracer.PromptDeliver(context.Background(), v, PromptRef{Source: "chat"})
	span.End()

	got := onlySpan(t, recorder)
	if got.SpanContext().TraceID() != startup.TraceID() {
		t.Errorf("delivery trace id = %s, want the startup's %s", got.SpanContext().TraceID(), startup.TraceID())
	}
	if got.Parent().SpanID() != startup.SpanID() {
		t.Errorf("delivery parent = %s, want the startup span %s", got.Parent().SpanID(), startup.SpanID())
	}

	tracer, recorder = startupTracer(t)
	_, span = tracer.PromptDeliver(context.Background(), testVessel(), PromptRef{Source: "chat"})
	span.End()
	if got := onlySpan(t, recorder); got.Parent().IsValid() {
		t.Error("a delivery outside a startup window must be its own root")
	}
}

// The forcing must apply to one span only — a context that leaked it would give
// every later span the same ids.
func TestForcedIDsApplyToASingleSpan(t *testing.T) {
	tracer, recorder := startupTracer(t)
	forced := NewStartupSpanContext()

	ctx := WithForcedSpanIDs(context.Background(), forced)
	_, first := tracer.tracer.Start(ctx, "forced", trace.WithNewRoot())
	first.End()
	_, second := tracer.tracer.Start(context.Background(), "not-forced", trace.WithNewRoot())
	second.End()

	spans := recorder.Ended()
	if len(spans) != 2 {
		t.Fatalf("recorded %d spans, want 2", len(spans))
	}
	if spans[0].SpanContext().SpanID() != forced.SpanID() {
		t.Errorf("first span id = %s, want the forced %s", spans[0].SpanContext().SpanID(), forced.SpanID())
	}
	if spans[1].SpanContext().SpanID() == forced.SpanID() {
		t.Error("a span started without the forcing context reused the forced ids")
	}
}
