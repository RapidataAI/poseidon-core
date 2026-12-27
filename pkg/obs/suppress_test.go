package obs

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func suppressibleProvider(recorder sdktrace.SpanProcessor) *sdktrace.TracerProvider {
	return sdktrace.NewTracerProvider(
		sdktrace.WithSpanProcessor(recorder),
		sdktrace.WithSampler(suppressingSampler{sdktrace.ParentBased(sdktrace.AlwaysSample())}),
	)
}

// Suppressing a request has to reach the spans OTHER instrumentation starts from
// its context — otherwise the poll's database span just becomes a parentless
// root and nothing is saved.
func TestSuppressTracingDropsNestedSpans(t *testing.T) {
	recorder := tracetest.NewSpanRecorder()
	tracer := suppressibleProvider(recorder).Tracer("test")

	ctx := SuppressTracing(context.Background())
	serverCtx, server := tracer.Start(ctx, "POST /runner/claim")
	// Stands in for the otelpgx query span the poll issues.
	_, query := tracer.Start(serverCtx, "SELECT agent_runs")
	query.End()
	server.End()

	if got := len(recorder.Ended()); got != 0 {
		names := []string{}
		for _, s := range recorder.Ended() {
			names = append(names, s.Name())
		}
		t.Errorf("recorded %d spans %v, want none", got, names)
	}
	if server.IsRecording() || query.IsRecording() {
		t.Error("suppressed spans must not be recording")
	}

	ctx, server = tracer.Start(context.Background(), "POST /runner/report")
	_, query = tracer.Start(ctx, "UPDATE agent_runs")
	query.End()
	server.End()
	if got := len(recorder.Ended()); got != 2 {
		t.Errorf("unsuppressed: recorded %d spans, want 2", got)
	}
}

func TestSuppressPathsMarksOnlyTheNamedPaths(t *testing.T) {
	var suppressed bool
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		suppressed = tracingSuppressed(r.Context())
		w.WriteHeader(http.StatusOK)
	})
	handler := SuppressPaths(next, "/runner/claim")

	for path, want := range map[string]bool{
		"/runner/claim":  true,
		"/runner/report": false,
		"/api/chats":     false,
		// Exact paths only: a prefix match would silently swallow a sibling route.
		"/runner/claim/x": false,
	} {
		suppressed = false
		req := httptest.NewRequest(http.MethodPost, path, nil)
		handler.ServeHTTP(httptest.NewRecorder(), req)
		if suppressed != want {
			t.Errorf("%s suppressed = %v, want %v", path, suppressed, want)
		}
	}
	for name, h := range map[string]http.Handler{"no paths": SuppressPaths(next), "nil predicate": SuppressWhen(next, nil)} {
		suppressed = true
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/runner/claim", nil))
		if suppressed {
			t.Errorf("%s must pass through untouched", name)
		}
	}
}

// The nginx error-backend replay keeps the original path, so it can only be
// recognised by its header — which is what SuppressWhen exists for.
func TestSuppressWhenMatchesOnAnythingAboutTheRequest(t *testing.T) {
	var suppressed bool
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		suppressed = tracingSuppressed(r.Context())
	})
	handler := SuppressWhen(next, func(r *http.Request) bool {
		return r.Header.Get("X-Code") != ""
	})

	suppressed = false
	replay := httptest.NewRequest(http.MethodHead, "/orders", nil)
	replay.Header.Set("X-Code", "502")
	handler.ServeHTTP(httptest.NewRecorder(), replay)
	if !suppressed {
		t.Error("a replayed ingress error should be suppressed")
	}

	suppressed = false
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/orders", nil))
	if suppressed {
		t.Error("the same path without the header must still be traced")
	}
}
