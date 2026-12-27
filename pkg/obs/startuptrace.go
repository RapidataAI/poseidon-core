package obs

import (
	"context"
	"crypto/rand"

	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

// A vessel's startup spans many reconcile passes, minutes apart, and has to
// survive an operator restart and a leader-election handover. So the identity of
// its `vessel.startup` span is decided ONCE, up front, and persisted on the CR:
// every later pass — in any process — reads it back and parents its phase spans
// to it, and the pass that finally observes the pod Ready emits `vessel.startup`
// itself with exactly those ids.
//
// The alternative was to parent the phases straight to the gateway traceparent
// already on the CR, which needs no new state. It was rejected because it makes
// the phases SIBLINGS of vessel.startup rather than children — the flat shape
// that made the first version of this unreadable — and because it would quietly
// convert vessel.startup's reviewed link-to-the-request into a parent-child
// nesting. Predetermining the ids keeps both the waterfall and that decision.

// NewStartupSpanContext mints the identity of one vessel's startup span. It is a
// fresh trace: vessel.startup stays a root that LINKS to the request that
// created the vessel, so the two remain separate traces joined by the link.
func NewStartupSpanContext() trace.SpanContext {
	var traceID trace.TraceID
	var spanID trace.SpanID
	// crypto/rand.Read never returns an error (it panics internally on a broken
	// entropy source), so an all-zero id is unreachable here.
	_, _ = rand.Read(traceID[:])
	_, _ = rand.Read(spanID[:])
	return trace.NewSpanContext(trace.SpanContextConfig{
		TraceID:    traceID,
		SpanID:     spanID,
		TraceFlags: trace.FlagsSampled,
		Remote:     true,
	})
}

// EncodeSpanContext renders a span context in W3C traceparent form, which is
// what gets stored on the CR — the same wire shape the gateway's annotation
// already uses, so one decoder serves both.
func EncodeSpanContext(sc trace.SpanContext) string {
	if !sc.IsValid() {
		return ""
	}
	return Traceparent(trace.ContextWithSpanContext(context.Background(), sc))
}

// DecodeSpanContext parses a stored traceparent back into a span context. An
// empty or malformed value yields the zero value, which every caller treats as
// "no startup trace" rather than an error.
func DecodeSpanContext(traceparent string) trace.SpanContext {
	return LinkFromTraceparent(traceparent).SpanContext
}

type forcedIDsKey struct{}

// WithForcedSpanIDs makes the NEXT span started from ctx take exactly these ids
// instead of freshly generated ones. It applies to one span: the returned
// context is handed to a single tracer.Start and never propagated further, so
// nothing else can inherit the forcing.
//
// This is the one piece of machinery predetermined ids need. The SDK's
// IDGenerator hook receives the start context, which is what makes it possible
// at all — see startupIDGenerator.
func WithForcedSpanIDs(ctx context.Context, sc trace.SpanContext) context.Context {
	if !sc.IsValid() {
		return ctx
	}
	return context.WithValue(ctx, forcedIDsKey{}, sc)
}

func forcedIDs(ctx context.Context) (trace.SpanContext, bool) {
	if ctx == nil {
		return trace.SpanContext{}, false
	}
	sc, ok := ctx.Value(forcedIDsKey{}).(trace.SpanContext)
	return sc, ok && sc.IsValid()
}

// startupIDGenerator hands out random ids like the SDK's default, except when
// the start context carries forced ones.
type startupIDGenerator struct{}

func (startupIDGenerator) NewIDs(ctx context.Context) (trace.TraceID, trace.SpanID) {
	if sc, ok := forcedIDs(ctx); ok {
		return sc.TraceID(), sc.SpanID()
	}
	var traceID trace.TraceID
	var spanID trace.SpanID
	_, _ = rand.Read(traceID[:])
	_, _ = rand.Read(spanID[:])
	return traceID, spanID
}

func (startupIDGenerator) NewSpanID(ctx context.Context, _ trace.TraceID) trace.SpanID {
	if sc, ok := forcedIDs(ctx); ok {
		return sc.SpanID()
	}
	var spanID trace.SpanID
	_, _ = rand.Read(spanID[:])
	return spanID
}

var _ sdktrace.IDGenerator = startupIDGenerator{}
