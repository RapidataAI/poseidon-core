package obs

import (
	"context"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"
)

// Span names. A Vessel lives for hours, so there is deliberately no span for a
// session: a span that long never exports while it matters and blows the batch
// processor's queue. What is traced instead are the events with a duration worth
// measuring, correlated by AttrVesselName.
const (
	SpanVesselStartup   = "vessel.startup"
	SpanVesselWake      = "vessel.wake"
	SpanVesselSleep     = "vessel.sleep"
	SpanPromptDeliver   = "prompt.deliver"
	SpanPromptAbandon   = "prompt.abandon"
	SpanVesselReconcile = "vessel.reconcile"
)

// Startup phase spans. vessel.startup on its own says a startup took 93s and
// nothing about where the 93s went, so each phase that can dominate it gets a
// child span, emitted the moment that phase completes. They are children of the
// PERSISTED startup span (startuptrace.go), which is what lets phases from
// different reconcile passes — and different operator processes — land in one
// waterfall.
const (
	SpanVesselCredentials = "vessel.credentials"
	SpanVesselExposure    = "vessel.exposure.reconcile"
	SpanVesselPodCreate   = "vessel.pod.create"
	SpanVesselWaitReady   = "vessel.wait.ready"
)

// Span attribute keys — an ALLOW-LIST, not a starting point. Prompt bodies,
// transcripts, tokens and credentials are never span attributes; neither is
// anything else absent from this list. The helpers below are the only writers,
// and spans_test.go asserts the exact key set each one emits, so adding a field
// means changing a test.
//
// AttrVesselName and AttrVesselOwner are unbounded — one value per vessel, one
// per person. That is fine on a span, which is a row in a 14-day table, and
// forbidden on a metric, whose every attribute combination is a permanent
// pre-aggregated series. Metric attributes come from the closed enums in
// instruments.go and from nowhere else.
const (
	AttrVesselName   = "poseidon.vessel.name"
	AttrVesselKind   = "poseidon.vessel.kind"
	AttrVesselOwner  = "poseidon.vessel.owner"
	AttrPromptSource = "poseidon.prompt.source"

	// Delivery detail. A failed delivery used to export nothing but
	// "delivery not confirmed", which cannot separate a busy TUI from a pane
	// that fell out of its agent — so the in-pod script's own diagnosis rides
	// the span. AttrDeliveryDetail is the raw key=value line the script wrote:
	// one attribute rather than one per field, so the script can report a new
	// fact without an allow-list change.
	AttrPromptID       = "poseidon.prompt.id"
	AttrPromptAttempt  = "poseidon.prompt.attempt"
	AttrHarness        = "poseidon.harness"
	AttrSessionName    = "poseidon.session.name"
	AttrDeliveryExit   = "poseidon.delivery.exit_code"
	AttrDeliveryReason = "poseidon.delivery.reason"
	AttrDeliveryDetail = "poseidon.delivery.detail"
)

// deliveryDetailMax bounds AttrDeliveryDetail. The in-pod diagnostic is a fixed
// set of short key=value pairs, so this only ever truncates a script that has
// gone wrong — which is exactly when an unbounded attribute would hurt.
const deliveryDetailMax = 512

// VesselRef is the allow-listed identity of the vessel a span describes.
// Traceparent is the CR's poseidon.codes/traceparent annotation, which is
// what lets a startup span join the request that created the vessel.
type VesselRef struct {
	Name        string
	Kind        string
	Owner       string
	Traceparent string
	// StartupTrace is the persisted identity of this vessel's vessel.startup
	// span, in traceparent form, and it is set ONLY while startup is still in
	// progress. Present means "this pass belongs to a startup": phase spans
	// nest under it, and a prompt delivered inside the window joins the same
	// trace instead of opening one of its own.
	StartupTrace string
}

// startupSpanContext decodes StartupTrace, or the zero value when this vessel is
// past its startup window.
func (v VesselRef) startupSpanContext() trace.SpanContext {
	return DecodeSpanContext(v.StartupTrace)
}

// PromptRef is the allow-listed description of one queued prompt. It carries no
// prompt text, by design.
type PromptRef struct {
	Source string
	// ID is the queue entry id — the correlation key the in-pod helper stamps on
	// its submission, so a span joins the turn it produced. Empty when the entry
	// carries none.
	ID string
	// Attempt is this delivery's 1-based try. Separating the first attempt from
	// the eighth is what tells a cold boot apart from a wedged session.
	Attempt int
	// Harness and Session name which agent adapter and which tmux pane the
	// delivery targeted. Both are why a fleet-wide error rate is actionable:
	// the failure modes are per-harness and a wedge is per-pane.
	Harness string
	Session string
}

func (p PromptRef) attrs() []attribute.KeyValue {
	attrs := []attribute.KeyValue{attribute.String(AttrPromptSource, NormalizePromptSource(p.Source))}
	if p.ID != "" {
		attrs = append(attrs, attribute.String(AttrPromptID, p.ID))
	}
	if p.Attempt > 0 {
		attrs = append(attrs, attribute.Int(AttrPromptAttempt, p.Attempt))
	}
	if p.Harness != "" {
		attrs = append(attrs, attribute.String(AttrHarness, p.Harness))
	}
	if p.Session != "" {
		attrs = append(attrs, attribute.String(AttrSessionName, p.Session))
	}
	return attrs
}

func (v VesselRef) identityAttrs() []attribute.KeyValue {
	return []attribute.KeyValue{
		attribute.String(AttrVesselName, v.Name),
		attribute.String(AttrVesselKind, vesselKinds.clamp(v.Kind)),
	}
}

// OperatorTracer holds the operator's tracer. Every method is nil-safe so a
// reconcile path can trace unconditionally, the way it already records metrics.
type OperatorTracer struct {
	tracer trace.Tracer
}

// NewOperatorTracer builds the operator's tracer on the given provider.
func NewOperatorTracer(provider trace.TracerProvider) (*OperatorTracer, error) {
	tracer, err := newTracer(provider, ScopeOperator)
	if err != nil {
		return nil, err
	}
	return &OperatorTracer{tracer: tracer}, nil
}

type reconcileStartKey struct{}

// WithReconcileStart stamps the moment a reconcile pass began. A reconcile that
// changes nothing emits no span at all, so the span for one that DOES act can
// only be opened once the action is known — by then the pass is nearly over.
// Back-dating it to this stamp is what keeps its duration honest.
func WithReconcileStart(ctx context.Context, t time.Time) context.Context {
	return context.WithValue(ctx, reconcileStartKey{}, t)
}

// reconcileStart returns the stamp, or now when the caller set none — a
// zero-duration span beats a span reaching back to the epoch.
func reconcileStart(ctx context.Context) time.Time {
	if t, ok := ctx.Value(reconcileStartKey{}).(time.Time); ok && !t.IsZero() {
		return t
	}
	return time.Now()
}

// VesselStartup emits the CR-created → pod-Ready span, back-dated to the CR's
// creation timestamp so its width is the whole startup rather than the reconcile
// that noticed the pod was ready.
//
// It LINKS to the creating request's trace rather than nesting inside it: the
// reconcile runs minutes later, in another process, and must survive an operator
// restart and a leader-election handover — none of which a parent-child
// relationship held open across processes would.
//
// This is the one span carrying AttrVesselOwner. Startup regressions are usually
// specific to one person's credentials, repo set or PVC size, which is exactly
// the join the raw email buys.
//
// The returned context carries the span's ids on its logger — see logtrace.go
// for why a logr-bridged log line cannot derive them for itself. Log from it, or
// the span has no log rows to join.
func (t *OperatorTracer) VesselStartup(
	ctx context.Context, v VesselRef, created time.Time,
) context.Context {
	if t == nil {
		return ctx
	}
	attrs := v.identityAttrs()
	if v.Owner != "" {
		attrs = append(attrs, attribute.String(AttrVesselOwner, v.Owner))
	}

	opts := []trace.SpanStartOption{
		trace.WithNewRoot(),
		trace.WithTimestamp(created),
		trace.WithAttributes(attrs...),
	}
	if link := LinkFromTraceparent(v.Traceparent); link.SpanContext.IsValid() {
		opts = append(opts, trace.WithLinks(link))
	}
	// Take the ids the first acting pass predetermined and persisted, so the
	// phase spans already emitted against them become this span's children. A
	// vessel with no persisted identity (created before this existed, or with
	// tracing off at the time) falls back to fresh ids and a childless span —
	// the shape this replaced.
	startCtx := WithForcedSpanIDs(ctx, v.startupSpanContext())
	_, span := t.tracer.Start(startCtx, SpanVesselStartup, opts...)
	span.End()
	return ContextWithSpanLogger(ctx, span.SpanContext())
}

// StartupPhase opens one phase of a vessel's startup as a child of the persisted
// startup span, back-dated to start — which for the pod-Ready wait is several
// reconcile passes ago, and is the whole point: the phase is measured over the
// wall-clock it actually took, not over the pass that noticed it finished.
//
// The caller ends the returned span. Outside a startup window (no persisted
// identity) this is a no-op returning a non-recording span, so a wake or a
// steady-state pass emits nothing.
func (t *OperatorTracer) StartupPhase(
	ctx context.Context, v VesselRef, name string, start time.Time,
) (context.Context, trace.Span) {
	parent := v.startupSpanContext()
	if t == nil || !parent.IsValid() {
		return ctx, noop.Span{}
	}
	spanCtx, span := t.tracer.Start(
		trace.ContextWithSpanContext(ctx, parent), name,
		trace.WithTimestamp(start),
		trace.WithAttributes(v.identityAttrs()...),
	)
	return ContextWithSpanLogger(spanCtx, span.SpanContext()), span
}

// VesselWake emits the span for a reconcile that brought a sleeping vessel back
// up, measured from the start of that pass. Returns a context whose logger
// carries the span's ids.
func (t *OperatorTracer) VesselWake(ctx context.Context, v VesselRef) context.Context {
	return t.emitPassSpan(ctx, SpanVesselWake, v)
}

// VesselSleep emits the span for a reconcile that put a vessel to sleep —
// whether idle, exited, or vanished under the pod. Returns a context whose
// logger carries the span's ids.
func (t *OperatorTracer) VesselSleep(ctx context.Context, v VesselRef) context.Context {
	return t.emitPassSpan(ctx, SpanVesselSleep, v)
}

func (t *OperatorTracer) emitPassSpan(ctx context.Context, name string, v VesselRef) context.Context {
	if t == nil {
		return ctx
	}
	_, span := t.tracer.Start(ctx, name,
		trace.WithNewRoot(),
		trace.WithTimestamp(reconcileStart(ctx)),
		trace.WithAttributes(v.identityAttrs()...),
	)
	span.End()
	return ContextWithSpanLogger(ctx, span.SpanContext())
}

// PromptDeliver brackets one queued prompt's delivery into a vessel's tmux
// session — the pod-exec that can hang, time out, or be retried. The caller ends
// the returned span; the returned context carries both the span and its ids on
// its logger, so a log line written during the delivery joins the span on
// trace_id whichever logger the caller reaches for.
func (t *OperatorTracer) PromptDeliver(ctx context.Context, v VesselRef, p PromptRef) (context.Context, trace.Span) {
	if t == nil {
		return ctx, noop.Span{}
	}
	attrs := append(v.identityAttrs(), p.attrs()...)
	opts := []trace.SpanStartOption{trace.WithAttributes(attrs...)}
	// A prompt delivered while the vessel is still starting up belongs to that
	// startup — the seeded first message is what the user is waiting for. Once
	// the window has closed a delivery is its own event and opens its own trace.
	if parent := v.startupSpanContext(); parent.IsValid() {
		ctx = trace.ContextWithSpanContext(ctx, parent)
	} else {
		opts = append(opts, trace.WithNewRoot())
	}
	spanCtx, span := t.tracer.Start(ctx, SpanPromptDeliver, opts...)
	return ContextWithSpanLogger(spanCtx, span.SpanContext()), span
}

// DeliveryFailure is the in-pod delivery script's own account of why it gave
// up: the exit code the exec reported, the short reason token the script named,
// and the raw key=value diagnostic behind it.
type DeliveryFailure struct {
	ExitCode int
	Reason   string
	Detail   string
}

// RecordDeliveryRetry tags a prompt.deliver attempt that did not confirm with the in-pod script's account.
// Its status stays Unset: the operator retries it, and only prompt.abandon is a prompt actually lost.
func RecordDeliveryRetry(span trace.Span, f DeliveryFailure) {
	if span == nil {
		return
	}
	reason := f.Reason
	if reason == "" {
		reason = "delivery not confirmed"
	}
	attrs := []attribute.KeyValue{attribute.String(AttrDeliveryReason, reason)}
	if f.ExitCode != 0 {
		attrs = append(attrs, attribute.Int(AttrDeliveryExit, f.ExitCode))
	}
	if f.Detail != "" {
		attrs = append(attrs, attribute.String(AttrDeliveryDetail, truncate(f.Detail, deliveryDetailMax)))
	}
	span.SetAttributes(attrs...)
}

// PromptAbandon emits the span for a queued prompt the operator gave up on —
// the retry cap or the age backstop reached, the sender told their message was
// never sent.
//
// Its own span rather than an event on the last delivery: an abandonment is the
// outcome the delivery spans exist to predict, and until it had one the only
// record of a message actually being LOST was a log line. The failed deliveries
// that preceded it are already correlated by AttrPromptID.
func (t *OperatorTracer) PromptAbandon(ctx context.Context, v VesselRef, p PromptRef, reason string) {
	if t == nil {
		return
	}
	attrs := append(v.identityAttrs(), p.attrs()...)
	if reason != "" {
		attrs = append(attrs, attribute.String(AttrDeliveryReason, reason))
	}
	_, span := t.tracer.Start(ctx, SpanPromptAbandon,
		trace.WithNewRoot(),
		trace.WithAttributes(attrs...),
	)
	span.SetStatus(codes.Error, "prompt abandoned undelivered")
	span.End()
}

// truncate caps s at n runes, marking the cut so a reader knows the value is
// partial.
func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

// ReconcileFailed emits the span for a reconcile that returned an error. A
// no-op pass is silent and an acting pass is named after what it did, but a
// failing pass always gets a span, tagged with the error: suppression exists to
// keep the boring reconciles out, never to hide the broken ones.
func (t *OperatorTracer) ReconcileFailed(ctx context.Context, v VesselRef, err error) {
	if t == nil || err == nil {
		return
	}
	_, span := t.tracer.Start(ctx, SpanVesselReconcile,
		trace.WithNewRoot(),
		trace.WithTimestamp(reconcileStart(ctx)),
		trace.WithAttributes(v.identityAttrs()...),
	)
	span.RecordError(err)
	span.SetStatus(codes.Error, err.Error())
	span.End()
}
