package moduleapi

import (
	"context"
	"net/http"

	"go.opentelemetry.io/otel/metric"
)

// Metrics is the gateway's instruments a module records on; *obs.GatewayMetrics implements it, nil included.
type Metrics interface {
	// Transport wraps base (nil: http.DefaultTransport) to time each call to peer as an external call.
	Transport(base http.RoundTripper, peer string) http.RoundTripper
	// StreamStarted and StreamEnded bracket one open streaming response; defer the end.
	StreamStarted(ctx context.Context, transport string)
	StreamEnded(ctx context.Context, transport string)
	// Meter makes a module's own instruments; their names and attribute values are closed, like core's.
	Meter() metric.Meter
}
