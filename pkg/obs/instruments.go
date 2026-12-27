package obs

import (
	"context"
	"maps"
	"net/http"
	"regexp"
	"sync"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"
)

// Instrument names. One catalog, shared by the operator and the gateway so a
// dashboard never has to guess a spelling.
const (
	MetricVesselStartupDuration = "poseidon.vessel.startup.duration"
	MetricVesselTransition      = "poseidon.vessel.transition"
	MetricVesselActive          = "poseidon.vessel.active"
	MetricExposureObjects       = "poseidon.exposure.objects"
	MetricVesselRetentionAge    = "poseidon.vessel.retention.age"
	MetricPromptDelivered       = "poseidon.prompt.delivered"
	MetricChatStreamActive      = "poseidon.chat.stream.active"
	MetricExternalCallDuration  = "poseidon.external.call.duration"
	MetricDBMigrationsAhead     = "poseidon.db.migrations.ahead"
	MetricModuleHookDuration    = "poseidon.module.hook.duration"
	MetricModulesFailed         = "poseidon.modules.failed"

	// MetricDBClientOpDuration is the semconv-standard histogram otelpgx records
	// on the global MeterProvider. Named here only so bucketViews can target it —
	// the instrument itself is created by the pgx instrumentation, not by us.
	MetricDBClientOpDuration = "db.client.operation.duration"
)

// Attribute values are CLOSED ENUMS. Metric backends keep one series per distinct
// attribute combination — an
// unbounded value (a vessel name, a pod name, an owner email) would mint one
// series per vessel and swamp the backend. Vessel
// identity belongs on spans and logs, never on a metric.
//
// Every recording helper therefore normalizes its string attributes through an
// allowlist; anything unknown becomes AttrOther. Extending an allowlist is a
// reviewed act: the tests in instruments_test.go assert the exact key sets and
// value sets, so an addition has to change a test to land.
const AttrOther = "other"

// sourceGitHub is the one spelling three enums and NormalizePromptSource have to
// agree on — a vessel's spawn source, a prompt's source, and an outbound peer all
// name GitHub, and a typo in any of them silently files data under "other".
const sourceGitHub = "github"

var (
	vesselKinds   = closedEnum("session", "node")
	vesselSources = openEnum("chat", sourceGitHub, "vcs", "cli", "spawn")
	promptSources = openEnum("chat", sourceGitHub, "vcs", "cli", "spawn")
	// "dropped" is a prompt the operator deliberately discarded (an interrupt
	// cancelled it) or the gateway never managed to enqueue; "abandoned" is the
	// one that means a human's message was LOST — retried to the cap and never
	// confirmed. They shared a bucket, which made the only outcome worth paging
	// on invisible inside the noisiest one.
	promptOutcomes = closedEnum("queued", "delivered", "dropped", "abandoned")
	callPeers      = openEnum(sourceGitHub)
	callOutcomes   = closedEnum("ok", "http_error", "error")
	moduleStages   = closedEnum("migrate", "provision", "mount")
)

type enum map[string]struct{}

func closedEnum(values ...string) enum {
	e := make(enum, len(values))
	for _, v := range values {
		e[v] = struct{}{}
	}
	return e
}

// clamp returns v when it is in the enum, AttrOther otherwise — bounded
// cardinality no matter what a caller passes.
func (e enum) clamp(v string) string {
	if _, ok := e[v]; ok {
		return v
	}
	return AttrOther
}

// registrable is a closed enum that modules extend with their own constants at startup.
type registrable struct {
	mu     sync.RWMutex
	values enum
}

func openEnum(values ...string) *registrable {
	return &registrable{values: closedEnum(values...)}
}

func (r *registrable) clamp(v string) string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.values.clamp(v)
}

func (r *registrable) add(values ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, v := range values {
		r.values[v] = struct{}{}
	}
}

func (r *registrable) snapshot() enum {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return maps.Clone(r.values)
}

// RegisterCallers adds a module's WithCaller values to the caller attribute; unregistered ones
// record as AttrOther. Pass constants only, never a per-request value.
func RegisterCallers(callers ...string) { callCallers.add(callers...) }

// RegisterCallPeers adds the peer names a module passes to GatewayMetrics.Transport.
func RegisterCallPeers(peers ...string) { callPeers.add(peers...) }

// RegisterSources adds a module's vessel SourceLabel and queued-prompt Source values.
func RegisterSources(sources ...string) {
	vesselSources.add(sources...)
	promptSources.add(sources...)
}

// OperatorMetrics holds the operator's custom instruments. All methods are
// nil-safe so a code path can record unconditionally.
type OperatorMetrics struct {
	meter           metric.Meter
	startup         metric.Float64Histogram
	transition      metric.Int64Counter
	retentionAge    metric.Float64Histogram
	promptDelivered metric.Int64Counter
}

// NewOperatorMetrics builds the operator's instruments on the given provider.
func NewOperatorMetrics(provider metric.MeterProvider) (*OperatorMetrics, error) {
	meter, err := newMeter(provider, ScopeOperator)
	if err != nil {
		return nil, err
	}
	m := &OperatorMetrics{meter: meter}
	if m.startup, err = meter.Float64Histogram(MetricVesselStartupDuration,
		metric.WithUnit("s"),
		metric.WithDescription("Vessel CR created to pod Ready"),
	); err != nil {
		return nil, err
	}
	if m.transition, err = meter.Int64Counter(MetricVesselTransition,
		metric.WithDescription("Vessel phase transitions"),
	); err != nil {
		return nil, err
	}
	if m.retentionAge, err = meter.Float64Histogram(MetricVesselRetentionAge,
		metric.WithUnit("d"),
		metric.WithDescription("Time since last activity, sampled at each retention check"),
	); err != nil {
		return nil, err
	}
	if m.promptDelivered, err = meter.Int64Counter(MetricPromptDelivered,
		metric.WithDescription("Queued prompts by delivery outcome"),
	); err != nil {
		return nil, err
	}
	return m, nil
}

// RecordVesselStartup records one CR-created→pod-Ready duration.
func (m *OperatorMetrics) RecordVesselStartup(
	ctx context.Context, d time.Duration, kind, source string,
) {
	if m == nil {
		return
	}
	m.startup.Record(ctx, d.Seconds(), metric.WithAttributes(
		attribute.String("kind", vesselKinds.clamp(kind)),
		attribute.String("source", vesselSources.clamp(source)),
	))
}

// Transition reasons — the operator's phase-change vocabulary. Closed so churn
// dashboards group cleanly.
const (
	ReasonCreated      = "created"
	ReasonWake         = "wake"
	ReasonIdle         = "idle"
	ReasonPodFailed    = "pod_failed"
	ReasonPodInvalid   = "pod_invalid"
	ReasonPodSucceeded = "pod_succeeded"
	ReasonPodVanished  = "pod_vanished"
	ReasonNodeLost     = "node_lost"
	ReasonEvictResume  = "evict_resume"
	ReasonCompleted    = "completed"
	ReasonTimeout      = "timeout"
	ReasonError        = "error"
)

var transitionReasons = closedEnum(
	ReasonCreated, ReasonWake, ReasonIdle, ReasonPodFailed, ReasonPodInvalid, ReasonPodSucceeded,
	ReasonPodVanished, ReasonNodeLost, ReasonEvictResume, ReasonCompleted, ReasonTimeout, ReasonError,
)

// vesselPhases covers the Vessel CRD's phase enum plus "none" for a vessel
// that has no phase yet (first reconcile).
var vesselPhases = closedEnum("Running", "Sleeping", "Failed", "none")

// PhaseOrNone maps an empty phase string to "none" for the transition metric.
func PhaseOrNone(phase string) string {
	if phase == "" {
		return "none"
	}
	return phase
}

// RecordVesselTransition counts one phase change.
func (m *OperatorMetrics) RecordVesselTransition(ctx context.Context, from, to, reason string) {
	if m == nil {
		return
	}
	m.transition.Add(ctx, 1, metric.WithAttributes(
		attribute.String("from", vesselPhases.clamp(PhaseOrNone(from))),
		attribute.String("to", vesselPhases.clamp(PhaseOrNone(to))),
		attribute.String("reason", transitionReasons.clamp(reason)),
	))
}

// RecordRetentionAge records one vessel's time-since-last-activity in days.
func (m *OperatorMetrics) RecordRetentionAge(ctx context.Context, age time.Duration, phase string) {
	if m == nil {
		return
	}
	m.retentionAge.Record(ctx, age.Hours()/24, metric.WithAttributes(
		attribute.String("phase", vesselPhases.clamp(PhaseOrNone(phase))),
	))
}

// RecordPromptDelivered counts a queued prompt reaching (or failing to reach)
// its tmux session. The gateway records "queued"/"dropped" at enqueue; the
// operator records "delivered"/"dropped" at the exec — the two ends of the
// question "are prompts being lost between the gateway and a vessel?".
func (m *OperatorMetrics) RecordPromptDelivered(ctx context.Context, source, outcome string) {
	if m == nil {
		return
	}
	m.promptDelivered.Add(ctx, 1, metric.WithAttributes(
		attribute.String("source", NormalizePromptSource(source)),
		attribute.String("outcome", promptOutcomes.clamp(outcome)),
	))
}

// VesselCount is one (phase, kind) bucket of the live fleet.
type VesselCount struct {
	Phase string
	Kind  string
	N     int64
}

// ExposureCount is one resource type's object count.
type ExposureCount struct {
	Resource string
	N        int64
}

var exposureResources = closedEnum("service", "httproute", "certificate")

// RegisterObservables wires the operator's pull-style instruments. Each
// callback runs once per export cycle; returning an error skips that cycle's
// observation rather than failing the export.
func (m *OperatorMetrics) RegisterObservables(
	vesselActive func(context.Context) ([]VesselCount, error),
	exposureObjects func(context.Context) ([]ExposureCount, error),
) error {
	if m == nil {
		return nil
	}
	active, err := m.meter.Int64ObservableUpDownCounter(MetricVesselActive,
		metric.WithDescription("Vessels that currently exist, by phase and kind"))
	if err != nil {
		return err
	}
	exposure, err := m.meter.Int64ObservableGauge(MetricExposureObjects,
		metric.WithDescription("Poseidon-managed exposure objects, by resource type"))
	if err != nil {
		return err
	}
	_, err = m.meter.RegisterCallback(func(ctx context.Context, o metric.Observer) error {
		if counts, err := vesselActive(ctx); err == nil {
			for _, c := range counts {
				o.ObserveInt64(active, c.N, metric.WithAttributes(
					attribute.String("phase", vesselPhases.clamp(PhaseOrNone(c.Phase))),
					attribute.String("kind", vesselKinds.clamp(c.Kind)),
				))
			}
		}
		if counts, err := exposureObjects(ctx); err == nil {
			for _, c := range counts {
				o.ObserveInt64(exposure, c.N, metric.WithAttributes(
					attribute.String("resource", exposureResources.clamp(c.Resource)),
				))
			}
		}
		return nil
	}, active, exposure)
	return err
}

// ParentLabel names the parent of a decomposition child spawned before the split tables
// became the tree; a child spawned since carries SourceLabel "spawn" instead.
const ParentLabel = "poseidon.codes/parent"

// SourceLabel says which surface spawned a vessel.
const SourceLabel = "poseidon.codes/source"

// VesselKind is a vessel's metric kind: "node" for a decomposition child, else "session".
func VesselKind(labels map[string]string) string {
	if labels[ParentLabel] != "" || labels[SourceLabel] == "spawn" {
		return "node"
	}
	return "session"
}

// NormalizePromptSource maps the free-form QueuedPrompt.Source vocabulary onto
// the metric's closed enum. The queue's strings are a UI/debugging surface and
// richer than a metric can afford; everything that isn't a stable entry point
// collapses to "other".
func NormalizePromptSource(source string) string {
	switch source {
	case "review": // GitHub webhook deliveries (reviews, PR comments)
		return sourceGitHub
	case "spawn", "decomposition", "report-up", "parent", "child":
		return "spawn"
	default:
		return promptSources.clamp(source)
	}
}

// GatewayMetrics holds the gateway's custom instruments. All methods are
// nil-safe so handlers can record unconditionally.
type GatewayMetrics struct {
	promptDelivered metric.Int64Counter
	streamActive    metric.Int64UpDownCounter
	externalCall    metric.Float64Histogram
	migrationsAhead metric.Int64Counter
	moduleHook      metric.Float64Histogram
	modulesFailed   metric.Int64Counter
	meter           metric.Meter
	load            loadInstruments
}

// NewGatewayMetrics builds the gateway's instruments on the given provider.
func NewGatewayMetrics(provider metric.MeterProvider) (*GatewayMetrics, error) {
	meter, err := newMeter(provider, ScopeGateway)
	if err != nil {
		return nil, err
	}
	m := &GatewayMetrics{meter: meter}
	if m.promptDelivered, err = meter.Int64Counter(MetricPromptDelivered,
		metric.WithDescription("Queued prompts by delivery outcome"),
	); err != nil {
		return nil, err
	}
	if m.streamActive, err = meter.Int64UpDownCounter(MetricChatStreamActive,
		metric.WithDescription("Open streaming responses"),
	); err != nil {
		return nil, err
	}
	if m.externalCall, err = meter.Float64Histogram(MetricExternalCallDuration,
		metric.WithUnit("s"),
		metric.WithDescription("Outbound calls to external services"),
	); err != nil {
		return nil, err
	}
	if m.migrationsAhead, err = meter.Int64Counter(MetricDBMigrationsAhead,
		metric.WithDescription("Boots that found a migration stream newer than this build, which runs on it unmigrated"),
	); err != nil {
		return nil, err
	}
	if m.moduleHook, err = meter.Float64Histogram(MetricModuleHookDuration,
		metric.WithUnit("s"),
		metric.WithDescription("Calls core makes into a module's contribution (an Inbox source, a hook)"),
	); err != nil {
		return nil, err
	}
	if m.modulesFailed, err = meter.Int64Counter(MetricModulesFailed,
		metric.WithDescription("Feature modules that failed at boot and answer 503 until the gateway restarts"),
	); err != nil {
		return nil, err
	}
	if m.load, err = newLoadInstruments(meter); err != nil {
		return nil, err
	}
	return m, nil
}

// migrationStream bounds the stream attribute: "core" or a module schema name, both
// fixed by what is compiled in.
var migrationStream = regexp.MustCompile(`^[a-z][a-z0-9_]{0,62}$`)

// RecordMigrationsAhead counts one boot that found stream ("core" or a module schema)
// migrated past the newest file this build carries.
func (m *GatewayMetrics) RecordMigrationsAhead(ctx context.Context, stream string) {
	if m == nil {
		return
	}
	if !migrationStream.MatchString(stream) {
		stream = AttrOther
	}
	m.migrationsAhead.Add(ctx, 1, metric.WithAttributes(attribute.String("stream", stream)))
}

// moduleID bounds the module attribute to what a compiled-in manifest id can be.
var moduleID = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)

// RecordModuleFailed counts one boot whose module failed at stage (migrate, provision
// or mount).
func (m *GatewayMetrics) RecordModuleFailed(ctx context.Context, module, stage string) {
	if m == nil {
		return
	}
	if !moduleID.MatchString(module) {
		module = AttrOther
	}
	m.modulesFailed.Add(ctx, 1, metric.WithAttributes(
		attribute.String("module", module), attribute.String("stage", moduleStages.clamp(stage))))
}

// RecordPromptDelivered counts one enqueue outcome ("queued" or "dropped").
func (m *GatewayMetrics) RecordPromptDelivered(ctx context.Context, source, outcome string) {
	if m == nil {
		return
	}
	m.promptDelivered.Add(ctx, 1, metric.WithAttributes(
		attribute.String("source", NormalizePromptSource(source)),
		attribute.String("outcome", promptOutcomes.clamp(outcome)),
	))
}

var streamTransports = closedEnum("sse")

// Meter is the gateway's meter, for a module's own instruments; a nil GatewayMetrics gives a no-op one.
func (m *GatewayMetrics) Meter() metric.Meter {
	if m == nil {
		return noop.NewMeterProvider().Meter(ScopeGateway)
	}
	return m.meter
}

// StreamStarted / StreamEnded bracket one open streaming response. Callers
// must pair them (defer the end) or the gauge drifts.
func (m *GatewayMetrics) StreamStarted(ctx context.Context, transport string) {
	if m == nil {
		return
	}
	m.streamActive.Add(ctx, 1, metric.WithAttributes(
		attribute.String("transport", streamTransports.clamp(transport)),
	))
}

// StreamEnded decrements the open-stream gauge.
func (m *GatewayMetrics) StreamEnded(ctx context.Context, transport string) {
	if m == nil {
		return
	}
	m.streamActive.Add(ctx, -1, metric.WithAttributes(
		attribute.String("transport", streamTransports.clamp(transport)),
	))
}

// RecordExternalCall records one outbound call's duration, tagged with ctx's caller (WithCaller).
func (m *GatewayMetrics) RecordExternalCall(ctx context.Context, peer string, d time.Duration, outcome string) {
	if m == nil {
		return
	}
	m.externalCall.Record(ctx, d.Seconds(), metric.WithAttributes(
		attribute.String("peer.service", callPeers.clamp(peer)),
		attribute.String("outcome", callOutcomes.clamp(outcome)),
		attribute.String(AttrCaller, callCallers.clamp(CallerFrom(ctx))),
	))
}

// Transport wraps an http.RoundTripper so every request through it records
// poseidon.external.call.duration. base nil means http.DefaultTransport.
// Nil-safe: a nil GatewayMetrics returns base unwrapped.
func (m *GatewayMetrics) Transport(base http.RoundTripper, peer string) http.RoundTripper {
	if base == nil {
		base = http.DefaultTransport
	}
	if m == nil {
		return base
	}
	return &measuredTransport{base: base, metrics: m, peer: peer}
}

type measuredTransport struct {
	base    http.RoundTripper
	metrics *GatewayMetrics
	peer    string
}

func (t *measuredTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	labelCall(req.Context())
	start := time.Now()
	resp, err := t.base.RoundTrip(req)
	outcome := "ok"
	switch {
	case err != nil:
		outcome = "error"
	case resp.StatusCode >= 400:
		outcome = "http_error"
	}
	t.metrics.RecordExternalCall(req.Context(), t.peer, time.Since(start), outcome)
	return resp, err
}
