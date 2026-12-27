package obs

import (
	"net/http"
	"strings"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel"
	semconv "go.opentelemetry.io/otel/semconv/v1.43.0"
	"go.opentelemetry.io/otel/trace"
)

// TracedTransport wraps base so every request through it opens a client span and
// carries W3C trace context to the peer. base nil means http.DefaultTransport.
//
// It also produces http.client.request.duration on the global MeterProvider, at
// the SDK's default ms-scale buckets — which is correct here, because these
// genuinely are HTTP latencies.
//
// Cheap when tracing is off: with no SDK installed the global provider is a
// no-op and the span records nothing.
//
// The provider is pinned: otelhttp otherwise takes the parent span's, and the parent
// under DetachedTraceContext is a bare span context whose provider records nothing.
func TracedTransport(base http.RoundTripper) http.RoundTripper {
	return otelhttp.NewTransport(base, otelhttp.WithTracerProvider(otel.GetTracerProvider()))
}

// TracedHandler wraps a server's outermost handler so every request gets a
// server span and a http.server.request.duration sample. It goes outside any
// middleware that can answer a request on its own, so what it measures is what
// the client waited for.
//
// health is a path excluded from tracing entirely — the kubelet probe is the
// highest-volume and least interesting request the gateway serves. Pass "" to
// trace everything.
func TracedHandler(h http.Handler, service, health string) http.Handler {
	var opts []otelhttp.Option
	if health != "" {
		opts = append(opts, otelhttp.WithFilter(func(r *http.Request) bool {
			return r.URL.Path != health
		}))
	}
	return otelhttp.NewHandler(h, service, opts...)
}

// RouteTagged wraps the mux itself — names the server span after the pattern
// that will handle the request, and tags that pattern onto the span and onto the
// request-duration metric. It must sit INSIDE TracedHandler: the span it tags has
// to exist already. The metric is reached through otelhttp's Labeler, the only
// way to add an attribute to a measurement otelhttp records after the handler
// returns.
//
// The route is the mux PATTERN, never the concrete URL. http.route is a metric
// attribute as well as a span attribute, so ~70 patterns is bounded where
// /agent/session/<vessel> would mint a series per vessel. http.ServeMux can be
// asked which pattern will handle a request without serving it, which is what
// makes this work on a bare mux with no router library.
//
// An empty pattern means the mux answered with a redirect (a path it wants
// cleaned) rather than a registered handler; there is no route to report, so the
// span keeps the generic name it was started with.
//
// It also tallies the request's SQL statements and pool waits (RequestWork) and records them
// under the same pattern; m may be nil.
func RouteTagged(mux *http.ServeMux, m *GatewayMetrics) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, pattern := mux.Handler(r)
		// http.route is the path template only; "GET /x" would also double the span's method.
		if _, path, ok := strings.Cut(pattern, " "); ok {
			pattern = strings.TrimLeft(path, " \t")
		}
		if pattern != "" {
			route := semconv.HTTPRoute(pattern)
			if span := trace.SpanFromContext(r.Context()); span.IsRecording() {
				span.SetName(r.Method + " " + pattern)
				span.SetAttributes(route)
			}
			if labeler, ok := otelhttp.LabelerFromContext(r.Context()); ok {
				labeler.Add(route)
			}
		}
		ctx, work := WithRequestWork(r.Context())
		mux.ServeHTTP(w, r.WithContext(ctx))
		if pattern != "" {
			m.RecordRequestWork(ctx, pattern, work)
		}
	})
}
