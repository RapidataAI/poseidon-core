package controller

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/obs"
	"github.com/RapidataAI/poseidon-core/pkg/vesselspec"
)

// vesselRef carries the startup trace only inside the startup window, so a later
// prompt delivery is never filed under a finished startup.
func TestVesselRefReadsTheCR(t *testing.T) {
	const traceparent = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
	vessel := &poseidonv1alpha1.Vessel{
		ObjectMeta: metav1.ObjectMeta{
			Name:        "session-00431cba",
			Annotations: map[string]string{vesselspec.TraceparentAnnotation: traceparent},
		},
		Spec: poseidonv1alpha1.VesselSpec{OwnerEmail: "riley@example.com"},
	}
	got := vesselRef(vessel)
	want := obs.VesselRef{
		Name:        "session-00431cba",
		Kind:        "session",
		Owner:       "riley@example.com",
		Traceparent: traceparent,
	}
	if got != want {
		t.Errorf("vesselRef = %+v, want %+v", got, want)
	}

	startup := obs.EncodeSpanContext(obs.NewStartupSpanContext())
	for value, want := range map[string]string{vesselspec.StartupPending: startup, "1m33.2s": "", "": ""} {
		v := startupVessel(startup)
		v.Annotations[vesselspec.StartupAnnotation] = value
		if value == "" {
			delete(v.Annotations, vesselspec.StartupAnnotation)
		}
		if got := vesselRef(v).StartupTrace; got != want {
			t.Errorf("StartupTrace with startup=%q is %q, want %q", value, got, want)
		}
	}
}

// Cold creation is covered by the CR-created→pod-Ready startup span, so the
// transition path must stay silent for it — otherwise every startup is counted
// twice, once at full width and once as the reconcile that created the pod.
func TestTraceTransitionSpanNames(t *testing.T) {
	cases := []struct {
		name   string
		phase  poseidonv1alpha1.VesselPhase
		reason string
		want   string // "" means: no span at all
	}{
		{"wake", poseidonv1alpha1.VesselPhaseRunning, obs.ReasonWake, obs.SpanVesselWake},
		{"cold create", poseidonv1alpha1.VesselPhaseRunning, obs.ReasonCreated, ""},
		{"idle sleep", poseidonv1alpha1.VesselPhaseSleeping, obs.ReasonIdle, obs.SpanVesselSleep},
		{"pod vanished", poseidonv1alpha1.VesselPhaseSleeping, obs.ReasonPodVanished, obs.SpanVesselSleep},
		{"failed", poseidonv1alpha1.VesselPhaseFailed, obs.ReasonPodFailed, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			recorder := tracetest.NewSpanRecorder()
			tracer, err := obs.NewOperatorTracer(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder)))
			if err != nil {
				t.Fatal(err)
			}
			r := &VesselReconciler{Tracer: tracer}
			vessel := &poseidonv1alpha1.Vessel{ObjectMeta: metav1.ObjectMeta{Name: "session-abc"}}

			r.traceTransition(context.Background(), vessel, poseidonv1alpha1.VesselPhaseRunning, tc.phase, tc.reason)

			spans := recorder.Ended()
			if tc.want == "" {
				if len(spans) != 0 {
					t.Fatalf("recorded %d spans, want none", len(spans))
				}
				return
			}
			if len(spans) != 1 {
				t.Fatalf("recorded %d spans, want 1", len(spans))
			}
			if got := spans[0].Name(); got != tc.want {
				t.Errorf("span name = %q, want %q", got, tc.want)
			}
		})
	}
}

// The whole point of the span is to be joinable to a log line. logr carries no
// context, so the ids have to arrive as logger values — this asserts they do,
// through the same bridge the operator installs in main.
func TestTraceTransitionLogsWithTraceIDs(t *testing.T) {
	var buf bytes.Buffer
	recorder := tracetest.NewSpanRecorder()
	tracer, err := obs.NewOperatorTracer(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder)))
	if err != nil {
		t.Fatal(err)
	}
	ctx := logf.IntoContext(context.Background(),
		logr.FromSlogHandler(slog.NewJSONHandler(&buf, nil)))

	r := &VesselReconciler{Tracer: tracer}
	r.traceTransition(ctx, &poseidonv1alpha1.Vessel{ObjectMeta: metav1.ObjectMeta{Name: "session-abc"}},
		poseidonv1alpha1.VesselPhaseRunning, poseidonv1alpha1.VesselPhaseSleeping, obs.ReasonIdle)

	spans := recorder.Ended()
	if len(spans) != 1 {
		t.Fatalf("recorded %d spans, want 1", len(spans))
	}
	var rec map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(buf.String())), &rec); err != nil {
		t.Fatalf("log line is not JSON (%v): %s", err, buf.String())
	}
	if got, want := rec[obs.KeyTraceID], spans[0].SpanContext().TraceID().String(); got != want {
		t.Errorf("%s = %v, want the sleep span's %s", obs.KeyTraceID, got, want)
	}
	if got, want := rec[obs.KeySpanID], spans[0].SpanContext().SpanID().String(); got != want {
		t.Errorf("%s = %v, want the sleep span's %s", obs.KeySpanID, got, want)
	}
}

func startupVessel(traceparent string) *poseidonv1alpha1.Vessel {
	return &poseidonv1alpha1.Vessel{
		ObjectMeta: metav1.ObjectMeta{
			Name: "session-00431cba",
			Annotations: map[string]string{
				vesselspec.StartupAnnotation:      vesselspec.StartupPending,
				vesselspec.StartupTraceAnnotation: traceparent,
			},
		},
	}
}

func TestTracePhaseStatus(t *testing.T) {
	conflict := apierrors.NewConflict(schema.GroupResource{Resource: "vessels"}, "session-00431cba", errors.New("modified"))
	cases := []struct {
		name string
		err  error
		want codes.Code
	}{
		{"ok", nil, codes.Unset},
		{"failure", errors.New("boom"), codes.Error},
		{"wrapped conflict", fmt.Errorf("ensuring auth token: %w", conflict), codes.Unset},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			recorder := tracetest.NewSpanRecorder()
			tracer, err := obs.NewOperatorTracer(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder)))
			if err != nil {
				t.Fatal(err)
			}
			r := &VesselReconciler{Tracer: tracer}
			vessel := startupVessel(obs.EncodeSpanContext(obs.NewStartupSpanContext()))

			got := r.tracePhase(context.Background(), vessel, "vessel.credentials", time.Now(),
				func(context.Context) error { return tc.err })

			if got != tc.err {
				t.Errorf("tracePhase returned %v, want %v", got, tc.err)
			}
			spans := recorder.Ended()
			if len(spans) != 1 {
				t.Fatalf("recorded %d spans, want 1", len(spans))
			}
			if code := spans[0].Status().Code; code != tc.want {
				t.Errorf("status = %v, want %v", code, tc.want)
			}
		})
	}
}
