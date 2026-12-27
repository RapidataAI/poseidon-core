package obs

import (
	"context"
	"net/http"

	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

type suppressKey struct{}

// SuppressTracing marks ctx so that no span started beneath it is recorded.
//
// This exists for the machine polls: a runner sidecar asking "is there work for
// me" is a request whose answer is almost always no, and there is nothing in a
// span of it that a human would ever read. Dropping it at the handler is not
// enough, because the poll's Postgres query is instrumented independently and
// would then export as a PARENTLESS root span — trading one span for another and
// littering the trace list with orphans. The marker travels on the request
// context, so every instrumentation that starts a span from it is covered,
// including the pgx tracer, which has never heard of this package.
//
// Metrics are unaffected. Poll volume and latency still land in
// http.server.request.duration and db.client.operation.duration, where a
// pre-aggregated series costs nothing per request — so the cheap signal is kept
// and only the expensive one is dropped.
func SuppressTracing(ctx context.Context) context.Context {
	return context.WithValue(ctx, suppressKey{}, struct{}{})
}

func tracingSuppressed(ctx context.Context) bool {
	return ctx != nil && ctx.Value(suppressKey{}) != nil
}

// SuppressPaths wraps next so requests for exactly these paths run with tracing
// suppressed. It must sit OUTSIDE TracedHandler: the marker has to be on the
// context before the server span starts, or the sampler never sees it.
func SuppressPaths(next http.Handler, paths ...string) http.Handler {
	if len(paths) == 0 {
		return next
	}
	suppressed := make(map[string]struct{}, len(paths))
	for _, p := range paths {
		suppressed[p] = struct{}{}
	}
	return SuppressWhen(next, func(r *http.Request) bool {
		_, ok := suppressed[r.URL.Path]
		return ok
	})
}

// SuppressWhen is SuppressPaths for a request that isn't identified by its path —
// the nginx error-backend replay, which is recognised by a header and can arrive
// on any path. Same placement rule: OUTSIDE TracedHandler.
func SuppressWhen(next http.Handler, pred func(*http.Request) bool) http.Handler {
	if pred == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if pred(r) {
			r = r.WithContext(SuppressTracing(r.Context()))
		}
		next.ServeHTTP(w, r)
	})
}

// suppressingSampler drops anything started under a suppressed context and
// otherwise defers to the wrapped sampler. Sampling is where this has to happen:
// a dropped parent leaves a valid but unsampled span context, so ParentBased
// drops the children too — which is what stops a suppressed request's database
// span from re-appearing as a root.
type suppressingSampler struct {
	sdktrace.Sampler
}

func (s suppressingSampler) ShouldSample(p sdktrace.SamplingParameters) sdktrace.SamplingResult {
	if tracingSuppressed(p.ParentContext) {
		return sdktrace.SamplingResult{
			Decision:   sdktrace.Drop,
			Tracestate: trace.SpanContextFromContext(p.ParentContext).TraceState(),
		}
	}
	return s.Sampler.ShouldSample(p)
}

func (s suppressingSampler) Description() string {
	return "Suppressible{" + s.Sampler.Description() + "}"
}
