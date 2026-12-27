package obs

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace/noop"
)

// http.route must be the mux PATTERN, never the concrete URL: it is a metric
// attribute as well as a span attribute, and ~70 patterns is bounded where
// /agent/session/<vessel> would mint a series per vessel. The gateway's mux is a
// bare http.ServeMux, so this asserts the pattern really is recoverable from one.
func TestTracedServerTagsTheRoutePattern(t *testing.T) {
	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	otel.SetTracerProvider(provider)
	t.Cleanup(func() { otel.SetTracerProvider(noop.NewTracerProvider()) })

	mux := http.NewServeMux()
	ok := func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) }
	mux.HandleFunc("/agent/session/", ok)
	mux.HandleFunc("GET /api/boards/{id}", ok)
	mux.HandleFunc("/health", ok)
	mux.HandleFunc("/", ok)

	server := httptest.NewServer(TracedHandler(RouteTagged(mux, nil), "poseidon-gateway", "/health"))
	t.Cleanup(server.Close)

	cases := map[string]string{
		"/agent/session/session-00431cba": "GET /agent/session/",
		"/agent/session/cli-riley-9f2":    "GET /agent/session/",
		"/board":                          "GET /",
		"/api/boards/b1":                  "GET /api/boards/{id}",
	}
	for path, wantName := range cases {
		recorder.Reset()
		resp, err := server.Client().Get(server.URL + path)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		resp.Body.Close()

		spans := recorder.Ended()
		if len(spans) != 1 {
			t.Fatalf("GET %s recorded %d spans, want 1", path, len(spans))
		}
		if got := spans[0].Name(); got != wantName {
			t.Errorf("GET %s span name = %q, want %q", path, got, wantName)
		}
		var route string
		for _, kv := range spans[0].Attributes() {
			if kv.Key == "http.route" {
				route = kv.Value.AsString()
			}
		}
		if want := wantName[len("GET "):]; route != want {
			t.Errorf("GET %s http.route = %q, want the pattern %q", path, route, want)
		}
	}

	// The kubelet probe is the highest-volume, least interesting request the
	// gateway serves, and it is filtered out entirely.
	recorder.Reset()
	resp, err := server.Client().Get(server.URL + "/health")
	if err != nil {
		t.Fatalf("GET /health: %v", err)
	}
	resp.Body.Close()
	if got := len(recorder.Ended()); got != 0 {
		t.Errorf("GET /health recorded %d spans, want 0", got)
	}
}
