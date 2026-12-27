package controller

import (
	"testing"

	corev1 "k8s.io/api/core/v1"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
)

// Every pod we create must opt out of Kubernetes service-link env injection.
// The namespace holds one 7-port Service per retained vessel, so leaving this on
// puts >20k env vars (~1MB) in each pod, and building a child process's
// environment is quadratic in that count — it made a single `$(cmd)` cost 2.7s
// instead of 3.5ms, which every tool call, hook and compiler fork paid.
func assertServiceLinksDisabled(t *testing.T, what string, spec corev1.PodSpec) {
	t.Helper()
	if spec.EnableServiceLinks == nil {
		t.Fatalf("%s: EnableServiceLinks is nil, which Kubernetes defaults to true", what)
	}
	if *spec.EnableServiceLinks {
		t.Fatalf("%s: EnableServiceLinks = true, want false", what)
	}
}

func TestServiceLinksDisabled(t *testing.T) {
	vessel := &poseidonv1alpha1.Vessel{}
	vessel.Name = "session-abc123"
	assertServiceLinksDisabled(t, "cli pod", (&VesselReconciler{}).buildCliPodFor(vessel, "").Spec)
}
