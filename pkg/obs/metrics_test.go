package obs

import (
	"context"
	"os"
	"testing"
	"time"

	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	tracenoop "go.opentelemetry.io/otel/trace/noop"
)

// An unset or empty endpoint must export nothing: outside the chart nothing names a
// collector. Building the exporter dials lazily, so a dead endpoint still succeeds.
func TestSetupMetrics(t *testing.T) {
	cases := []struct {
		name     string
		enabled  string
		endpoint *string
		want     bool
	}{
		{"disabled", "false", nil, false},
		{"empty endpoint is the kill switch", "true", ptr(""), false},
		{"unset endpoint", "true", nil, false},
		{"enabled", "", ptr("http://127.0.0.1:1"), true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setOTelEnv(t, MetricsEnabledEnv, tc.enabled, tc.endpoint)
			t.Setenv(MetricIntervalEnv, "100ms")
			h, err := SetupMetrics(context.Background(), "poseidon-test")
			if err != nil {
				t.Fatal(err)
			}
			if h.Enabled != tc.want {
				t.Fatalf("Enabled = %v, want %v", h.Enabled, tc.want)
			}
			_, isSDK := h.Provider.(*sdkmetric.MeterProvider)
			_, isNoop := h.Provider.(noop.MeterProvider)
			if isSDK != tc.want || (!tc.want && tc.enabled == "false" && !isNoop) {
				t.Fatalf("provider is %T", h.Provider)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			if err := h.Shutdown(ctx); err != nil && !tc.want {
				t.Fatal(err)
			}
		})
	}
}

func ptr(s string) *string { return &s }

// setOTelEnv sets the enabled flag (when non-empty) and the endpoint, unsetting it when nil.
func setOTelEnv(t *testing.T, enabledEnv, enabled string, endpoint *string) {
	t.Helper()
	if enabled != "" {
		t.Setenv(enabledEnv, enabled)
	}
	t.Setenv(OTLPEndpointEnv, "")
	if endpoint == nil {
		if err := os.Unsetenv(OTLPEndpointEnv); err != nil {
			t.Fatal(err)
		}
		return
	}
	t.Setenv(OTLPEndpointEnv, *endpoint)
}

func TestExportInterval(t *testing.T) {
	cases := map[string]time.Duration{
		"":       defaultExportInterval,
		"60s":    60 * time.Second,
		"2m":     2 * time.Minute,
		"30000":  30 * time.Second, // OTel spec: bare integer = milliseconds
		"banana": defaultExportInterval,
		"-5s":    defaultExportInterval,
	}
	for in, want := range cases {
		t.Setenv(MetricIntervalEnv, in)
		if got := exportInterval(); got != want {
			t.Errorf("exportInterval(%q) = %v, want %v", in, got, want)
		}
	}
}

// A shared collector may route a company-prefixed scope into business tables.
func TestNewMeterAndTracerRefuseBusinessScope(t *testing.T) {
	refused := map[string]bool{"Acme.Poseidon": true, "AcmeAI.Gateway": true, "Acme": true, "": true,
		ScopeOperator: false, ScopeGateway: false, "example.com/acme/poseidon": false}
	for scope, want := range refused {
		_, merr := newMeter(noop.NewMeterProvider(), scope)
		_, terr := newTracer(tracenoop.NewTracerProvider(), scope)
		if (merr != nil) != want || (terr != nil) != want {
			t.Errorf("scope %q: meter err %v, tracer err %v, want refused=%v", scope, merr, terr, want)
		}
	}
}

// TestBucketViewsApplySecondScaleBoundaries guards against the bug where
// second-valued observations fell into millisecond-scale default buckets:
// a 0.246s GitHub call and a 0.0007s pgx call both landed in the first default
// bucket ([0,5]), making every percentile read as "instant". The views must
// name-match the instruments — including db.client.operation.duration, which
// otelpgx creates rather than this package — and carry second-scale bounds.
func TestBucketViewsApplySecondScaleBoundaries(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	provider := sdkmetric.NewMeterProvider(
		sdkmetric.WithReader(reader),
		sdkmetric.WithView(bucketViews()...),
	)
	meter := provider.Meter("github.com/RapidataAI/poseidon-core/gateway")

	external, err := meter.Float64Histogram(MetricExternalCallDuration, metric.WithUnit("s"))
	if err != nil {
		t.Fatal(err)
	}
	// Created the way otelpgx would create it — by name, not by this package.
	dbOp, err := meter.Float64Histogram(MetricDBClientOpDuration, metric.WithUnit("s"))
	if err != nil {
		t.Fatal(err)
	}
	external.Record(context.Background(), 0.246)
	dbOp.Record(context.Background(), 0.0007)

	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	bounds := map[string][]float64{}
	counts := map[string][]uint64{}
	for _, scope := range rm.ScopeMetrics {
		for _, m := range scope.Metrics {
			h, ok := m.Data.(metricdata.Histogram[float64])
			if !ok || len(h.DataPoints) == 0 {
				t.Fatalf("metric %s: no histogram data", m.Name)
			}
			bounds[m.Name] = h.DataPoints[0].Bounds
			counts[m.Name] = h.DataPoints[0].BucketCounts
		}
	}

	wantExternal := []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10}
	wantDB := []float64{0.0005, 0.001, 0.0025, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10}
	assertBounds := func(name string, want []float64) {
		t.Helper()
		got := bounds[name]
		if len(got) != len(want) {
			t.Fatalf("%s bounds = %v, want %v", name, got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("%s bounds = %v, want %v", name, got, want)
			}
		}
	}
	assertBounds(MetricExternalCallDuration, wantExternal)
	assertBounds(MetricDBClientOpDuration, wantDB)

	// The observations must land mid-distribution, not in the first bucket.
	if got := counts[MetricExternalCallDuration]; got[0] != 0 {
		t.Fatalf("0.246s landed in the first bucket: %v", got)
	}
	if got := counts[MetricDBClientOpDuration]; got[0] != 0 {
		t.Fatalf("0.7ms landed in the first bucket: %v", got)
	}
}
