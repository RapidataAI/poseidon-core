package controller

import (
	"context"
	"time"

	"go.opentelemetry.io/otel/codes"
	"k8s.io/apimachinery/pkg/api/errors"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/obs"
	"github.com/RapidataAI/poseidon-core/pkg/vesselspec"
)

// vesselRef is the allow-listed span identity of a vessel, plus the two trace
// contexts the CR carries: the gateway's, which the startup span links to, and
// the vessel's own startup span, which its phase spans nest under. Nothing else
// about a vessel reaches a span.
//
// StartupTrace is populated only while startup is still in progress, so a phase
// helper called outside that window is inert and a later prompt delivery opens
// its own trace rather than being filed under a startup that finished hours ago.
func vesselRef(vessel *poseidonv1alpha1.Vessel) obs.VesselRef {
	ref := obs.VesselRef{
		Name:        vessel.Name,
		Kind:        obs.VesselKind(vessel.Labels),
		Owner:       vessel.Spec.OwnerEmail,
		Traceparent: vessel.Annotations[vesselspec.TraceparentAnnotation],
	}
	if startingUp(vessel) {
		ref.StartupTrace = vessel.Annotations[vesselspec.StartupTraceAnnotation]
	}
	return ref
}

// startingUp reports whether this vessel is still inside its first-boot window —
// the startup annotation is spent the moment the first pod turns Ready, which is
// exactly when the startup trace stops accepting children.
func startingUp(vessel *poseidonv1alpha1.Vessel) bool {
	return vessel.Annotations[vesselspec.StartupAnnotation] == vesselspec.StartupPending
}

// ensureStartupTrace decides this vessel's startup span identity and writes it to
// the CR, once. Everything downstream reads it back rather than deriving it, so a
// restart mid-startup resumes into the same trace instead of splitting the
// waterfall in two.
//
// It emits no span, so a pass that turns out to change nothing else stays silent.
// The write itself only ever happens on a first pass, which by definition acts.
func (r *VesselReconciler) ensureStartupTrace(ctx context.Context, vessel *poseidonv1alpha1.Vessel) error {
	if !startingUp(vessel) || vessel.Annotations[vesselspec.StartupTraceAnnotation] != "" {
		return nil
	}
	traceparent := obs.EncodeSpanContext(obs.NewStartupSpanContext())
	if traceparent == "" {
		return nil
	}
	if vessel.Annotations == nil {
		vessel.Annotations = map[string]string{}
	}
	vessel.Annotations[vesselspec.StartupTraceAnnotation] = traceparent
	return r.Update(ctx, vessel)
}

// tracePhase runs fn inside one startup-phase span, back-dated to start. Outside
// a startup window StartupPhase hands back a non-recording span, so this is
// exactly fn() with no allocation — which is what keeps a wake and every
// steady-state pass free of phase spans.
func (r *VesselReconciler) tracePhase(
	ctx context.Context,
	vessel *poseidonv1alpha1.Vessel,
	name string,
	start time.Time,
	fn func(context.Context) error,
) error {
	phaseCtx, span := r.Tracer.StartupPhase(ctx, vesselRef(vessel), name, start)
	err := fn(phaseCtx)
	if err != nil {
		span.RecordError(err)
		// A conflict is a lost write race that Reconcile requeues, not a failed phase.
		if !errors.IsConflict(err) {
			span.SetStatus(codes.Error, "startup phase failed")
		}
	}
	span.End()
	return err
}

// traceTransition emits the span for a phase change worth measuring, then logs
// the transition through a logger carrying that span's ids — the one log row a
// wake or sleep span can be joined to. The lines that explain WHY the pass acted
// ("cli session idle, putting to sleep") are written before any span exists, so
// they cannot carry ids; this is the committed-transition line, and it is what a
// trace-to-logs query lands on.
//
// Cold creation is deliberately absent: the CR-created→pod-Ready span
// (recordStartupOnce) already covers it, and a second span for the same event
// would double-count every startup.
func (r *VesselReconciler) traceTransition(
	ctx context.Context,
	vessel *poseidonv1alpha1.Vessel,
	from, phase poseidonv1alpha1.VesselPhase,
	reason string,
) {
	switch {
	case phase == poseidonv1alpha1.VesselPhaseRunning && reason == obs.ReasonWake:
		ctx = r.Tracer.VesselWake(ctx, vesselRef(vessel))
	case phase == poseidonv1alpha1.VesselPhaseSleeping:
		ctx = r.Tracer.VesselSleep(ctx, vesselRef(vessel))
	}
	logf.FromContext(ctx).Info("vessel phase changed",
		"vessel", vessel.Name, "from", obs.PhaseOrNone(string(from)), "to", string(phase), "reason", reason)
}
