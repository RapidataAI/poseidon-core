package controller

import (
	"context"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/obs"
	"github.com/RapidataAI/poseidon-core/pkg/vesselspec"
)

// sourceLabel is the label the gateway stamps on a Vessel CR at creation to
// record which entry point asked for it.
const sourceLabel = "poseidon.codes/source"

// recordStartupOnce measures CR-created → pod-Ready exactly once per vessel.
// The gateway stamps StartupAnnotation=pending at creation; the first reconcile
// that observes the pod Ready overwrites it with the measured duration and
// records the histogram sample. A wake finds the annotation already spent. The
// annotation write commits before the sample so a conflict retries the
// reconcile instead of double-counting.
//
// The clock is time.Since(creation), not the pod's Ready condition transition:
// reconcile latency between "pod Ready" and "vessel usable" is part of what the
// metric exists to expose.
func (r *VesselReconciler) recordStartupOnce(ctx context.Context, vessel *poseidonv1alpha1.Vessel, pod *corev1.Pod) error {
	if vessel.Annotations[vesselspec.StartupAnnotation] != vesselspec.StartupPending {
		return nil
	}
	if !podReady(pod) {
		return nil
	}
	// Captured before the annotation below is spent: that write is what closes the
	// startup window, and with it the trace the spans have to land in.
	ref := vesselRef(vessel)
	podStarted := vessel.CreationTimestamp.Time
	if vessel.Status.StartTime != nil {
		podStarted = vessel.Status.StartTime.Time
	}

	elapsed := time.Since(vessel.CreationTimestamp.Time)
	vessel.Annotations[vesselspec.StartupAnnotation] = elapsed.Round(time.Millisecond).String()
	if err := r.Update(ctx, vessel); err != nil {
		return err
	}
	r.Metrics.RecordVesselStartup(ctx, elapsed,
		obs.VesselKind(vessel.Labels), vessel.Labels[sourceLabel])

	// The wait for the pod to report Ready is the phase that usually owns most of
	// a startup, and it is the one no single reconcile pass observes: the pass that
	// created the pod ended, a dozen requeues found it not ready yet, and this one
	// sees it Ready. So it is emitted here, back-dated to when the pod was created —
	// one bar covering the real wait, rather than a span per polling pass.
	_, waitSpan := r.Tracer.StartupPhase(ctx, ref, obs.SpanVesselWaitReady, podStarted)
	waitSpan.End()

	// The histogram answers "is the fleet getting slower"; the span answers "what
	// happened to THIS vessel", at full precision, linked to the request that
	// created it and now carrying the phases underneath it.
	ctx = r.Tracer.VesselStartup(ctx, ref, vessel.CreationTimestamp.Time)
	logf.FromContext(ctx).Info("vessel startup recorded",
		"vessel", vessel.Name, "elapsed", elapsed.Round(time.Millisecond))
	return nil
}

// FleetObserver backs the operator's pull-style instruments: fleet size by
// phase/kind and the exposure-object inventory. It reads through the uncached
// APIReader on the export interval (one LIST per resource per minute) so a
// callback can never block on informer sync during startup.
type FleetObserver struct {
	Reader     client.Reader
	Namespaces []string
}

// list runs one List per observed namespace and hands each page to add.
func (f *FleetObserver) list(ctx context.Context, newList func() client.ObjectList, add func(client.ObjectList), opts ...client.ListOption) error {
	for _, ns := range f.Namespaces {
		list := newList()
		if err := f.Reader.List(ctx, list, append(opts, client.InNamespace(ns))...); err != nil {
			return err
		}
		add(list)
	}
	return nil
}

// certificateGVK is cert-manager's Certificate, listed as metadata only — the
// operator builds these unstructured (exposure.go) and has no typed client.
var certificateGVK = schema.GroupVersionKind{Group: "cert-manager.io", Version: "v1", Kind: "Certificate"}

// managedSelector matches every object the operator creates for a vessel or
// module workload (services, ingresses, certificates, PVCs).
var managedSelector = client.MatchingLabels{managedByLabel: managedByPoseidon}

// VesselCounts groups the live fleet by (phase, kind).
func (f *FleetObserver) VesselCounts(ctx context.Context) ([]obs.VesselCount, error) {
	counts := map[[2]string]int64{}
	if err := f.list(ctx, func() client.ObjectList { return &poseidonv1alpha1.VesselList{} }, func(l client.ObjectList) {
		vessels := l.(*poseidonv1alpha1.VesselList)
		for i := range vessels.Items {
			v := &vessels.Items[i]
			counts[[2]string{string(v.Status.Phase), obs.VesselKind(v.Labels)}]++
		}
	}); err != nil {
		return nil, err
	}
	out := make([]obs.VesselCount, 0, len(counts))
	for key, n := range counts {
		out = append(out, obs.VesselCount{Phase: key[0], Kind: key[1], N: n})
	}
	return out, nil
}

// podReady reports whether pod is running, not terminating, and passing its
// readiness probe.
func podReady(pod *corev1.Pod) bool {
	if pod.DeletionTimestamp != nil || pod.Status.Phase != corev1.PodRunning {
		return false
	}
	for _, c := range pod.Status.Conditions {
		if c.Type == corev1.PodReady {
			return c.Status == corev1.ConditionTrue
		}
	}
	return false
}

// ExposureObjects counts the poseidon-managed Services, HTTPRoutes and
// Certificates. Metadata-only lists keep the payload small at scale.
func (f *FleetObserver) ExposureObjects(ctx context.Context) ([]obs.ExposureCount, error) {
	count := func(gvk schema.GroupVersionKind) (int64, error) {
		var n int64
		err := f.list(ctx, func() client.ObjectList {
			list := &metav1.PartialObjectMetadataList{}
			list.SetGroupVersionKind(gvk)
			return list
		}, func(l client.ObjectList) {
			n += int64(len(l.(*metav1.PartialObjectMetadataList).Items))
		}, managedSelector)
		if meta.IsNoMatchError(err) {
			return 0, nil
		}
		return n, err
	}
	services, err := count(corev1.SchemeGroupVersion.WithKind("Service"))
	if err != nil {
		return nil, err
	}
	routes, err := count(httpRouteGVK)
	if err != nil {
		return nil, err
	}
	certificates, err := count(certificateGVK)
	if err != nil {
		return nil, err
	}
	return []obs.ExposureCount{
		{Resource: "service", N: services},
		{Resource: "httproute", N: routes},
		{Resource: "certificate", N: certificates},
	}, nil
}
