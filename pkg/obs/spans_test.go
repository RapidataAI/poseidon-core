package obs

import (
	"context"
	"errors"
	"sort"
	"testing"
	"time"

	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

// The attribute KEY SET of every span is an allow-list, not a starting point:
// prompt bodies, transcripts, tokens and credentials must never reach a span,
// and the owner email must reach ONLY a startup span (never a metric). So each
// helper's exact emitted key set is asserted here — adding a field cannot land
// without changing this file.

func recordingTracer(t *testing.T) (*OperatorTracer, *tracetest.SpanRecorder) {
	t.Helper()
	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	tracer, err := NewOperatorTracer(provider)
	if err != nil {
		t.Fatalf("NewOperatorTracer: %v", err)
	}
	return tracer, recorder
}

func onlySpan(t *testing.T, recorder *tracetest.SpanRecorder) sdktrace.ReadOnlySpan {
	t.Helper()
	spans := recorder.Ended()
	if len(spans) != 1 {
		t.Fatalf("recorded %d spans, want exactly 1", len(spans))
	}
	return spans[0]
}

func assertSpanKeys(t *testing.T, span sdktrace.ReadOnlySpan, want ...string) {
	t.Helper()
	var got []string
	for _, kv := range span.Attributes() {
		got = append(got, string(kv.Key))
	}
	sort.Strings(got)
	sort.Strings(want)
	if len(got) != len(want) {
		t.Fatalf("span %q attribute keys = %v, want %v", span.Name(), got, want)
	}
	for i := range got {
		if got[i] != want[i] {
			t.Fatalf("span %q attribute keys = %v, want %v", span.Name(), got, want)
		}
	}
}

func spanAttr(t *testing.T, span sdktrace.ReadOnlySpan, key string) string {
	t.Helper()
	for _, kv := range span.Attributes() {
		if string(kv.Key) == key {
			return kv.Value.AsString()
		}
	}
	t.Fatalf("span %q has no attribute %q", span.Name(), key)
	return ""
}

func testVessel() VesselRef {
	return VesselRef{Name: "session-00431cba", Kind: "session", Owner: "riley@example.com"}
}

func TestVesselStartupSpanAttributes(t *testing.T) {
	tracer, recorder := recordingTracer(t)
	created := time.Now().Add(-42 * time.Second)
	tracer.VesselStartup(context.Background(), testVessel(), created)

	span := onlySpan(t, recorder)
	if span.Name() != SpanVesselStartup {
		t.Errorf("span name = %q, want %q", span.Name(), SpanVesselStartup)
	}
	assertSpanKeys(t, span, AttrVesselName, AttrVesselKind, AttrVesselOwner)
	if got := spanAttr(t, span, AttrVesselOwner); got != "riley@example.com" {
		t.Errorf("owner = %q, want the raw email (a decided RFC point: raw, not hashed)", got)
	}
	// Back-dated to CR creation: the span's width is the whole startup, not the
	// reconcile that noticed the pod was ready.
	if !span.StartTime().Equal(created) {
		t.Errorf("start time = %v, want the CR creation timestamp %v", span.StartTime(), created)
	}
	if span.EndTime().Sub(span.StartTime()) < 40*time.Second {
		t.Errorf("startup duration = %v, want ≈42s", span.EndTime().Sub(span.StartTime()))
	}
}

func TestVesselStartupSpanLinksToCreatingTrace(t *testing.T) {
	provider := sdktrace.NewTracerProvider()
	gatewayCtx, gatewaySpan := provider.Tracer("gateway").Start(context.Background(), "POST /webhook/chat")
	gatewaySpan.End()

	vessel := testVessel()
	vessel.Traceparent = Traceparent(gatewayCtx)

	tracer, recorder := recordingTracer(t)
	tracer.VesselStartup(context.Background(), vessel, time.Now())

	span := onlySpan(t, recorder)
	links := span.Links()
	if len(links) != 1 {
		t.Fatalf("recorded %d links, want 1 (the traceparent from the Vessel CR)", len(links))
	}
	if got, want := links[0].SpanContext.TraceID(), gatewaySpan.SpanContext().TraceID(); got != want {
		t.Errorf("link trace id = %s, want the gateway's %s", got, want)
	}
	// A LINK, not a parent: the reconcile happens minutes later and must survive
	// an operator restart and a leader-election handover.
	if span.Parent().IsValid() {
		t.Error("startup span must be a new root, linked to the creating trace rather than nested in it")
	}

	tracer, recorder = recordingTracer(t)
	tracer.VesselStartup(context.Background(), VesselRef{Name: "cli-riley-9f2", Kind: "cli"}, time.Now())
	span = onlySpan(t, recorder)
	if len(span.Links()) != 0 {
		t.Errorf("recorded %d links, want none for a vessel with no traceparent annotation", len(span.Links()))
	}
	// No owner on the CR means no owner key at all, rather than an empty one.
	assertSpanKeys(t, span, AttrVesselName, AttrVesselKind)
}

func TestVesselWakeAndSleepSpanAttributes(t *testing.T) {
	for name, emit := range map[string]func(*OperatorTracer, context.Context){
		SpanVesselWake:  func(tr *OperatorTracer, ctx context.Context) { tr.VesselWake(ctx, testVessel()) },
		SpanVesselSleep: func(tr *OperatorTracer, ctx context.Context) { tr.VesselSleep(ctx, testVessel()) },
	} {
		tracer, recorder := recordingTracer(t)
		start := time.Now().Add(-3 * time.Second)
		emit(tracer, WithReconcileStart(context.Background(), start))

		span := onlySpan(t, recorder)
		if span.Name() != name {
			t.Errorf("span name = %q, want %q", span.Name(), name)
		}
		// The owner email is startup-only. A wake or sleep carries the join key
		// and nothing else.
		assertSpanKeys(t, span, AttrVesselName, AttrVesselKind)
		if !span.StartTime().Equal(start) {
			t.Errorf("%s start time = %v, want the reconcile start %v", name, span.StartTime(), start)
		}
	}
}

func TestPromptDeliverSpanAttributes(t *testing.T) {
	tracer, recorder := recordingTracer(t)
	ctx, span := tracer.PromptDeliver(context.Background(), testVessel(), PromptRef{
		Source: "review", ID: "be0241bf", Attempt: 8, Harness: "fake-cli", Session: "agent",
	})
	if ctx == nil {
		t.Fatal("PromptDeliver must return a context carrying the span")
	}
	span.End()

	recorded := onlySpan(t, recorder)
	if recorded.Name() != SpanPromptDeliver {
		t.Errorf("span name = %q, want %q", recorded.Name(), SpanPromptDeliver)
	}
	// The attempt separates one wedged session from many cold boots.
	assertSpanKeys(t, recorded, AttrVesselName, AttrVesselKind, AttrPromptSource,
		AttrPromptID, AttrPromptAttempt, AttrHarness, AttrSessionName)
	if got := spanAttr(t, recorded, AttrHarness); got != "fake-cli" {
		t.Errorf("harness = %q, want fake-cli", got)
	}
	// The queue's vocabulary is richer than the span's: "review" is a GitHub
	// webhook delivery.
	if got, want := spanAttr(t, recorded, AttrPromptSource), "github"; got != want {
		t.Errorf("prompt source = %q, want %q", got, want)
	}
}

func TestReconcileFailedSpanCarriesTheError(t *testing.T) {
	tracer, recorder := recordingTracer(t)
	tracer.ReconcileFailed(WithReconcileStart(context.Background(), time.Now().Add(-time.Second)),
		testVessel(), errors.New("ensuring PVC: quota exceeded"))

	span := onlySpan(t, recorder)
	if span.Name() != SpanVesselReconcile {
		t.Errorf("span name = %q, want %q", span.Name(), SpanVesselReconcile)
	}
	assertSpanKeys(t, span, AttrVesselName, AttrVesselKind)
	if span.Status().Code != codes.Error {
		t.Errorf("status = %v, want Error: an errored reconcile always reports its failure", span.Status().Code)
	}
	if len(span.Events()) == 0 {
		t.Error("expected the error recorded as a span event")
	}

	// A pass without an error emits nothing; controller_runtime_reconcile_total counts every pass.
	tracer, recorder = recordingTracer(t)
	tracer.ReconcileFailed(context.Background(), testVessel(), nil)
	if got := len(recorder.Ended()); got != 0 {
		t.Errorf("recorded %d spans for a clean reconcile, want 0", got)
	}
}

func TestVesselKindIsClamped(t *testing.T) {
	tracer, recorder := recordingTracer(t)
	tracer.VesselWake(context.Background(), VesselRef{Name: "weird-1", Kind: "something-new"})
	if got := spanAttr(t, onlySpan(t, recorder), AttrVesselKind); got != AttrOther {
		t.Errorf("kind = %q, want %q", got, AttrOther)
	}
}

// Every helper is nil-safe so a reconcile path can trace unconditionally, the
// way it already records metrics.
func TestNilOperatorTracerIsSafe(t *testing.T) {
	var tracer *OperatorTracer
	tracer.VesselStartup(context.Background(), testVessel(), time.Now())
	tracer.VesselWake(context.Background(), testVessel())
	tracer.VesselSleep(context.Background(), testVessel())
	tracer.ReconcileFailed(context.Background(), testVessel(), errors.New("boom"))
	ctx, span := tracer.PromptDeliver(context.Background(), testVessel(), PromptRef{Source: "chat"})
	if ctx == nil {
		t.Fatal("nil tracer must still return a usable context")
	}
	span.End()
	tracer.PromptAbandon(context.Background(), testVessel(), PromptRef{Source: "chat"}, "max-attempts")
	RecordDeliveryRetry(nil, DeliveryFailure{Reason: "x"})
}

// A retried attempt carries the in-pod script's diagnosis but is no failure: prompt.abandon is.
func TestRecordDeliveryRetryTagsTheSpan(t *testing.T) {
	tracer, recorder := recordingTracer(t)
	_, span := tracer.PromptDeliver(context.Background(), testVessel(), PromptRef{Source: "chat"})
	RecordDeliveryRetry(span, DeliveryFailure{
		ExitCode: 7,
		Reason:   "not-observed",
		Detail:   "reason=not-observed harness=fake-cli pane=no-agent",
	})
	span.End()

	recorded := onlySpan(t, recorder)
	if recorded.Status().Code != codes.Unset {
		t.Errorf("status = %v, want Unset", recorded.Status().Code)
	}
	if got := spanAttr(t, recorded, AttrDeliveryReason); got != "not-observed" {
		t.Errorf("reason = %q", got)
	}
	assertSpanKeys(t, recorded, AttrVesselName, AttrVesselKind, AttrPromptSource,
		AttrDeliveryExit, AttrDeliveryReason, AttrDeliveryDetail)
}

// An abandoned prompt is a message a human lost. It gets its own error span so
// the loss is visible in traces, not only in a log line.
func TestPromptAbandonSpan(t *testing.T) {
	tracer, recorder := recordingTracer(t)
	tracer.PromptAbandon(context.Background(), testVessel(),
		PromptRef{Source: "chat", ID: "abc", Attempt: 8, Harness: "fake-cli", Session: "agent"}, "max-attempts")

	span := onlySpan(t, recorder)
	if span.Name() != SpanPromptAbandon {
		t.Errorf("span name = %q, want %q", span.Name(), SpanPromptAbandon)
	}
	if span.Status().Code != codes.Error {
		t.Errorf("status = %v, want Error", span.Status().Code)
	}
	assertSpanKeys(t, span, AttrVesselName, AttrVesselKind, AttrPromptSource,
		AttrPromptID, AttrPromptAttempt, AttrHarness, AttrSessionName, AttrDeliveryReason)
}
