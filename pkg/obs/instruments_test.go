package obs

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sort"
	"testing"
	"time"

	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

// The attribute KEY SET of every instrument is a contract with the
// metric backend: adding an attribute multiplies series
// cardinality, so it must show up here as a reviewed diff. Values are equally
// closed — anything outside an instrument's enum must clamp to "other".

func collect(t *testing.T, reader *sdkmetric.ManualReader) map[string][]attribute.Set {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatalf("collect: %v", err)
	}
	got := map[string][]attribute.Set{}
	for _, scope := range rm.ScopeMetrics {
		for _, m := range scope.Metrics {
			switch data := m.Data.(type) {
			case metricdata.Sum[int64]:
				for _, dp := range data.DataPoints {
					got[m.Name] = append(got[m.Name], dp.Attributes)
				}
			case metricdata.Gauge[int64]:
				for _, dp := range data.DataPoints {
					got[m.Name] = append(got[m.Name], dp.Attributes)
				}
			case metricdata.Histogram[float64]:
				for _, dp := range data.DataPoints {
					got[m.Name] = append(got[m.Name], dp.Attributes)
				}
			case metricdata.Histogram[int64]:
				for _, dp := range data.DataPoints {
					got[m.Name] = append(got[m.Name], dp.Attributes)
				}
			default:
				t.Fatalf("metric %s: unhandled data type %T", m.Name, m.Data)
			}
		}
	}
	return got
}

func keysOf(set attribute.Set) []string {
	var keys []string
	for _, kv := range set.ToSlice() {
		keys = append(keys, string(kv.Key))
	}
	sort.Strings(keys)
	return keys
}

func assertKeys(t *testing.T, sets []attribute.Set, want ...string) {
	t.Helper()
	sort.Strings(want)
	if len(sets) == 0 {
		t.Fatal("no data points recorded")
	}
	for _, set := range sets {
		got := keysOf(set)
		if len(got) != len(want) {
			t.Fatalf("attribute keys = %v, want %v", got, want)
		}
		for i := range got {
			if got[i] != want[i] {
				t.Fatalf("attribute keys = %v, want %v", got, want)
			}
		}
	}
}

func strValue(t *testing.T, set attribute.Set, key string) string {
	t.Helper()
	v, ok := set.Value(attribute.Key(key))
	if !ok {
		t.Fatalf("attribute %q missing", key)
	}
	return v.AsString()
}

func TestOperatorMetricsAttributeSets(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	m, err := NewOperatorMetrics(provider)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	m.RecordVesselStartup(ctx, 12*time.Second, "session", "chat")
	m.RecordVesselTransition(ctx, "", "Running", ReasonCreated)
	m.RecordRetentionAge(ctx, 72*time.Hour, "Sleeping")
	m.RecordPromptDelivered(ctx, "review", "delivered")
	if err := m.RegisterObservables(
		func(context.Context) ([]VesselCount, error) {
			return []VesselCount{{Phase: "Running", Kind: "node", N: 4}}, nil
		},
		func(context.Context) ([]ExposureCount, error) {
			return []ExposureCount{{Resource: "httproute", N: 1961}}, nil
		},
	); err != nil {
		t.Fatal(err)
	}

	got := collect(t, reader)
	assertKeys(t, got[MetricVesselStartupDuration], "kind", "source")
	assertKeys(t, got[MetricVesselTransition], "from", "to", "reason")
	assertKeys(t, got[MetricVesselRetentionAge], "phase")
	assertKeys(t, got[MetricPromptDelivered], "source", "outcome")
	assertKeys(t, got[MetricVesselActive], "phase", "kind")
	assertKeys(t, got[MetricExposureObjects], "resource")

	// The transition's empty from-phase must have been mapped, not dropped.
	if v := strValue(t, got[MetricVesselTransition][0], "from"); v != "none" {
		t.Fatalf("from = %q, want none", v)
	}
	// review is a github-webhook delivery.
	if v := strValue(t, got[MetricPromptDelivered][0], "source"); v != "github" {
		t.Fatalf("source = %q, want github", v)
	}

	// A vessel name leaking into an enum slot must clamp to "other", never become a new series.
	m.RecordVesselStartup(ctx, time.Second, "session-00431cba", "riley@example.com")
	clamped := false
	for _, set := range collect(t, reader)[MetricVesselStartupDuration] {
		if strValue(t, set, "kind") == AttrOther && strValue(t, set, "source") == AttrOther {
			clamped = true
		}
	}
	if !clamped {
		t.Fatal("unknown kind/source were not clamped to other")
	}
}

func TestGatewayMetricsAttributeSets(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	m, err := NewGatewayMetrics(provider)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	m.RecordPromptDelivered(ctx, "chat", "queued")
	m.StreamStarted(ctx, "sse")
	m.StreamEnded(ctx, "sse")
	m.RecordExternalCall(ctx, "github", 120*time.Millisecond, "ok")
	m.RecordMigrationsAhead(ctx, "core")
	m.RecordMigrationsAhead(ctx, "Not A Schema")
	m.RecordModuleHook(ctx, "beta", "inbox", HookTimeout, 2*time.Second)
	m.RecordModuleFailed(ctx, "feature-requests", "migrate")
	m.RecordModuleFailed(ctx, "Not An Id", "boot")
	_, done := m.FeedPhase(ctx, "sessions", "a vessel name")
	done()
	work := &RequestWork{}
	m.RecordRequestWork(ctx, "/api/sessions", work)
	m.RecordPoolAcquire(ctx, time.Millisecond)
	if err := m.ObservePool(func() PoolStats { return PoolStats{Acquired: 2, Idle: 1, Max: 4} }); err != nil {
		t.Fatal(err)
	}

	got := collect(t, reader)
	assertKeys(t, got[MetricFeedPhaseDuration], "feed", "phase")
	if v := strValue(t, got[MetricFeedPhaseDuration][0], "phase"); v != AttrOther {
		t.Fatalf("phase = %q, want %q", v, AttrOther)
	}
	assertKeys(t, got[MetricRequestDBCalls], "http.route")
	assertKeys(t, got[MetricDBPoolAcquire])
	assertKeys(t, got[MetricDBPoolConnections], "state")
	assertKeys(t, got[MetricDBPoolMaxConnection])
	assertKeys(t, got[MetricPromptDelivered], "source", "outcome")
	assertKeys(t, got[MetricChatStreamActive], "transport")
	assertKeys(t, got[MetricExternalCallDuration], "peer.service", "outcome", AttrCaller)
	assertKeys(t, got[MetricDBMigrationsAhead], "stream")
	assertKeys(t, got[MetricModuleHookDuration], "module", "point", "outcome")
	streams := map[string]bool{}
	for _, set := range got[MetricDBMigrationsAhead] {
		streams[strValue(t, set, "stream")] = true
	}
	if len(streams) != 2 || !streams["core"] || !streams[AttrOther] {
		t.Fatalf("stream values = %v, want core and %s", streams, AttrOther)
	}
	assertKeys(t, got[MetricModulesFailed], "module", "stage")
	failed := map[string]bool{}
	for _, set := range got[MetricModulesFailed] {
		failed[strValue(t, set, "module")+"/"+strValue(t, set, "stage")] = true
	}
	if len(failed) != 2 || !failed["feature-requests/migrate"] || !failed[AttrOther+"/"+AttrOther] {
		t.Fatalf("module/stage values = %v", failed)
	}
}

func TestNormalizePromptSource(t *testing.T) {
	cases := map[string]string{
		"chat":          "chat",
		"review":        "github",
		"vcs":           "vcs",
		"cli":           "cli",
		"routine":       AttrOther,
		"spawn":         "spawn",
		"decomposition": "spawn",
		"report-up":     "spawn",
		"parent":        "spawn",
		"child":         "spawn",
		"web":           AttrOther,
		"answer":        AttrOther,
		"stakeholder":   AttrOther,
		"":              AttrOther,
	}
	for in, want := range cases {
		if got := NormalizePromptSource(in); got != want {
			t.Errorf("NormalizePromptSource(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestVesselKind(t *testing.T) {
	cases := []struct {
		labels map[string]string
		want   string
	}{
		{map[string]string{ParentLabel: "ves-14xqrphcy6n3wd"}, "node"},
		{map[string]string{SourceLabel: "spawn"}, "node"},
		{map[string]string{SourceLabel: "spawn-detached"}, "session"},
		{map[string]string{"poseidon.codes/source": "chat"}, "session"},
		{nil, "session"},
	}
	for _, c := range cases {
		if got := VesselKind(c.labels); got != c.want {
			t.Errorf("VesselKind(%v) = %q, want %q", c.labels, got, c.want)
		}
	}
}

func TestNilMetricsAreSafe(t *testing.T) {
	ctx := context.Background()
	var om *OperatorMetrics
	om.RecordVesselStartup(ctx, time.Second, "session", "chat")
	om.RecordVesselTransition(ctx, "Running", "Sleeping", ReasonIdle)
	om.RecordRetentionAge(ctx, time.Hour, "Sleeping")
	om.RecordPromptDelivered(ctx, "chat", "dropped")
	if err := om.RegisterObservables(nil, nil); err != nil {
		t.Fatal(err)
	}

	var gm *GatewayMetrics
	gm.RecordPromptDelivered(ctx, "chat", "queued")
	gm.StreamStarted(ctx, "sse")
	gm.StreamEnded(ctx, "sse")
	gm.RecordExternalCall(ctx, "github", time.Second, "ok")
	gm.RecordMigrationsAhead(ctx, "core")
	gm.RecordModuleFailed(ctx, "notes", "mount")
	_, done := gm.FeedPhase(ctx, "sessions", "vessels")
	done()
	gm.RecordRequestWork(ctx, "/api/sessions", &RequestWork{})
	gm.RecordPoolAcquire(ctx, time.Millisecond)
	if err := gm.ObservePool(nil); err != nil {
		t.Fatal(err)
	}
	if rt := gm.Transport(nil, "github"); rt != http.DefaultTransport {
		t.Fatal("nil metrics Transport must return the base unwrapped")
	}
}

func TestTransportRecordsOutcomes(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	m, err := NewGatewayMetrics(provider)
	if err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/fail" {
			w.WriteHeader(http.StatusBadGateway)
		}
	}))
	defer srv.Close()

	client := &http.Client{Transport: m.Transport(nil, "github")}
	for _, path := range []string{"/", "/fail"} {
		req, err := http.NewRequestWithContext(WithCaller(context.Background(), CallerPRSweep), http.MethodGet, srv.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
	}
	// Transport error path.
	errClient := &http.Client{Transport: m.Transport(roundTripperFunc(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("boom")
	}), "unregistered-peer")}
	if _, err := errClient.Get(srv.URL); err == nil {
		t.Fatal("expected transport error")
	}

	got := collect(t, reader)
	outcomes := map[string]bool{}
	for _, set := range got[MetricExternalCallDuration] {
		outcomes[strValue(t, set, "outcome")+"/"+strValue(t, set, AttrCaller)] = true
	}
	for _, want := range []string{"ok/pr-sweep", "http_error/pr-sweep", "error/" + AttrOther} {
		if !outcomes[want] {
			t.Errorf("missing outcome/caller %q in %v", want, outcomes)
		}
	}
}

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// TestEnumValueSets pins each attribute enum to its COMPLETE allowed value
// list, "other" included. Metric attribute values are a contract with the
// metric backend, so growing (or shrinking) an enum must
// show up as a reviewed diff here, not just in instruments.go.
func TestEnumValueSets(t *testing.T) {
	cases := []struct {
		name string
		e    enum
		want []string
	}{
		{"vesselKinds", vesselKinds, []string{"session", "node"}},
		{"vesselSources", vesselSources.snapshot(), []string{"chat", "github", "vcs", "cli", "spawn"}},
		{"promptSources", promptSources.snapshot(), []string{"chat", "github", "vcs", "cli", "spawn"}},
		{"promptOutcomes", promptOutcomes, []string{"queued", "delivered", "dropped", "abandoned"}},
		{"callPeers", callPeers.snapshot(), []string{"github"}},
		{"callOutcomes", callOutcomes, []string{"ok", "http_error", "error"}},
		{"callCallers", callCallers.snapshot(), []string{"pr-sweep", "renovate", "org-member"}},
		{"transitionReasons", transitionReasons, []string{
			"created", "wake", "idle", "pod_failed", "pod_invalid", "pod_succeeded",
			"pod_vanished", "node_lost", "evict_resume", "completed", "timeout", "error"}},
		{"vesselPhases", vesselPhases, []string{"Running", "Sleeping", "Failed", "none"}},
		{"exposureResources", exposureResources, []string{"service", "httproute", "certificate"}},
		{"streamTransports", streamTransports, []string{"sse"}},
	}
	for _, tc := range cases {
		if len(tc.e) != len(tc.want) {
			t.Errorf("%s: has %d values, test pins %d — update both together", tc.name, len(tc.e), len(tc.want))
		}
		for _, v := range tc.want {
			if _, ok := tc.e[v]; !ok {
				t.Errorf("%s: missing pinned value %q", tc.name, v)
			}
			// A pinned value must survive clamping unchanged.
			if got := tc.e.clamp(v); got != v {
				t.Errorf("%s: clamp(%q) = %q", tc.name, v, got)
			}
		}
		// The one value allowed beyond every enum: the bounded catch-all.
		if got := tc.e.clamp("definitely-not-a-value"); got != AttrOther {
			t.Errorf("%s: clamp(unknown) = %q, want %q", tc.name, got, AttrOther)
		}
	}
	for _, r := range []*registrable{callCallers, vesselSources, promptSources} {
		before := r.snapshot()
		t.Cleanup(func() { r.mu.Lock(); r.values = before; r.mu.Unlock() })
	}
	RegisterCallers("module-caller")
	RegisterSources("module-source")
	if callCallers.clamp("module-caller") != "module-caller" || NormalizePromptSource("module-source") != "module-source" {
		t.Error("a registered value clamped to other")
	}
}
