package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/RapidataAI/poseidon-core/gateway/internal/extpoints"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/obs"
)

// A slow overlay shows up as the overlays phase of the session feed and nowhere else, and
// the request's statements are tallied.
func TestFeedPhasesAttributeASlowDependencyIntegration(t *testing.T) {
	const delay = 60 * time.Millisecond
	f := newFeedFixture(t)
	reader := sdkmetric.NewManualReader()
	m, err := obs.NewGatewayMetrics(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)))
	if err != nil {
		t.Fatal(err)
	}
	withMetrics(f.h, m)
	if err := f.h.SessionPoints().Register("slow", extpoints.Contribution{
		Overlays: []moduleapi.SessionOverlay{{Keys: []string{"slow"}, Read: func(_ context.Context, _ moduleapi.Viewer, rows []moduleapi.OverlayRow) ([]map[string]any, error) {
			time.Sleep(delay)
			return make([]map[string]any, len(rows)), nil
		}}},
	}); err != nil {
		t.Fatal(err)
	}

	ctx, work := obs.WithRequestWork(context.Background())
	rr := httptest.NewRecorder()
	f.h.HandleSessions(rr, httptest.NewRequest(http.MethodGet, "/api/sessions", nil).WithContext(ctx))
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /api/sessions: %d %s", rr.Code, rr.Body)
	}
	if work.SQLCalls() == 0 {
		t.Fatal("no statements tallied for the request")
	}

	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	phases := map[string]float64{}
	for _, sm := range rm.ScopeMetrics {
		for _, mt := range sm.Metrics {
			if h, ok := mt.Data.(metricdata.Histogram[float64]); ok && mt.Name == obs.MetricFeedPhaseDuration {
				for _, dp := range h.DataPoints {
					phase, _ := dp.Attributes.Value("phase")
					phases[phase.AsString()] += dp.Sum
				}
			}
		}
	}
	for _, p := range []string{"vessels", "membership", "work", "lineage", "overlays", "chats", "encode"} {
		got, ok := phases[p]
		switch {
		case !ok:
			t.Errorf("phase %s not recorded; got %v", p, phases)
		case p == "overlays" && got < delay.Seconds():
			t.Errorf("overlays = %.3fs, want at least the overlay's %v", got, delay)
		case p != "overlays" && got >= delay.Seconds():
			t.Errorf("%s = %.3fs took the overlay's delay", p, got)
		}
	}
}
