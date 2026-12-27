package obs

import (
	"context"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

// AttrCaller names which gateway feature made an outbound call. GitHub's budget is
// shared with every vessel's gh, so its spend has to be attributable per feature.
const AttrCaller = "caller"

// Core's callers of the GitHub API; a module adds its own with RegisterCallers.
const (
	CallerPRSweep   = "pr-sweep"
	CallerRenovate  = "renovate"
	CallerOrgMember = "org-member"
)

var callCallers = openEnum(CallerPRSweep, CallerRenovate, CallerOrgMember)

type callerKey struct{}

// WithCaller tags every outbound call made under ctx with caller, on
// poseidon.external.call.duration, http.client.request.duration and the client span.
func WithCaller(ctx context.Context, caller string) context.Context {
	return context.WithValue(ctx, callerKey{}, caller)
}

// CallerFrom is the caller WithCaller set on ctx, or "".
func CallerFrom(ctx context.Context) string {
	c, _ := ctx.Value(callerKey{}).(string)
	return c
}

// labelCall puts ctx's caller on the otelhttp client metric and span of the request
// in flight; measuredTransport runs inside otelhttp, which is what makes both reachable.
func labelCall(ctx context.Context) {
	kv := attribute.String(AttrCaller, callCallers.clamp(CallerFrom(ctx)))
	if l, ok := otelhttp.ClientLabelerFromContext(ctx); ok {
		l.Add(kv)
	}
	trace.SpanFromContext(ctx).SetAttributes(kv)
}
