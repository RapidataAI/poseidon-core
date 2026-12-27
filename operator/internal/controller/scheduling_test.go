package controller

import (
	"testing"

	corev1 "k8s.io/api/core/v1"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
)

const (
	testNodeSelectorJSON = `{"example.com/workload":"poseidon-vessel"}`
	testTolerationsJSON  = `[{"key":"example.com/workload-type","operator":"Equal","value":"poseidon-vessel","effect":"NoSchedule"}]`
)

func testScheduling(t *testing.T) PodScheduling {
	t.Helper()
	s, err := ParsePodScheduling(testNodeSelectorJSON, testTolerationsJSON)
	if err != nil {
		t.Fatalf("ParsePodScheduling: %v", err)
	}
	return s
}

func assertScheduled(t *testing.T, what string, spec corev1.PodSpec) {
	t.Helper()
	if got := spec.NodeSelector["example.com/workload"]; got != "poseidon-vessel" {
		t.Fatalf("%s: nodeSelector = %v, want example.com/workload=poseidon-vessel", what, spec.NodeSelector)
	}
	var found bool
	for _, tol := range spec.Tolerations {
		if tol.Key == "example.com/workload-type" && tol.Value == "poseidon-vessel" && tol.Effect == corev1.TaintEffectNoSchedule {
			found = true
		}
	}
	if !found {
		t.Fatalf("%s: tolerations = %v, want the poseidon-vessel NoSchedule toleration", what, spec.Tolerations)
	}
}

func assertUnscheduled(t *testing.T, what string, spec corev1.PodSpec) {
	t.Helper()
	if spec.NodeSelector != nil || len(spec.Tolerations) != 0 {
		t.Fatalf("%s: want no scheduling constraint, got nodeSelector=%v tolerations=%v", what, spec.NodeSelector, spec.Tolerations)
	}
}

func TestParsePodScheduling(t *testing.T) {
	empty, err := ParsePodScheduling("", "  ")
	if err != nil || empty.NodeSelector != nil || empty.Tolerations != nil {
		t.Fatalf("blank input: got %+v, %v; want zero value, nil", empty, err)
	}

	s := testScheduling(t)
	if s.NodeSelector["example.com/workload"] != "poseidon-vessel" || len(s.Tolerations) != 1 {
		t.Fatalf("parsed = %+v", s)
	}
	if s.Tolerations[0].Operator != corev1.TolerationOpEqual {
		t.Fatalf("operator = %q, want Equal", s.Tolerations[0].Operator)
	}

	if _, err := ParsePodScheduling(`{"a":`, ""); err == nil {
		t.Fatal("malformed node selector: want error")
	}
	if _, err := ParsePodScheduling("", `{"not":"a list"}`); err == nil {
		t.Fatal("malformed tolerations: want error")
	}
}

// Every pod that boots the agent image lands on the vessel pool when one is
// configured; the zero value is the off switch.
func TestPodScheduling_AppliedToEveryAgentPod(t *testing.T) {
	s := testScheduling(t)
	vessel := &poseidonv1alpha1.Vessel{}
	vessel.Name = "session-abc123"

	r := &VesselReconciler{Pod: VesselPodConfig{Scheduling: s}}
	assertScheduled(t, "cli pod", r.buildCliPodFor(vessel, "").Spec)

	assertUnscheduled(t, "unconfigured cli pod", (&VesselReconciler{}).buildCliPodFor(vessel, "").Spec)
}

// apply must copy: two pods built from one reconciler share no backing storage.
func TestPodScheduling_ApplyCopies(t *testing.T) {
	s := testScheduling(t)
	var a, b corev1.PodSpec
	s.apply(&a)
	s.apply(&b)
	a.NodeSelector["example.com/workload"] = "mutated"
	if b.NodeSelector["example.com/workload"] != "poseidon-vessel" {
		t.Fatal("nodeSelector aliased between pods")
	}
	if s.NodeSelector["example.com/workload"] != "poseidon-vessel" {
		t.Fatal("nodeSelector aliased into the config")
	}
}

// A vessel is pinned to the pool only when its session disk can follow it
// there: the pool's machine family attaches the configured session class and
// nothing else, so a legacy disk on the cluster default class must keep the
// pod off the pool or it hangs on FailedAttachVolume. Without a configured
// class the gate is off and the pre-existing behaviour (pin everything) holds.
func TestPodScheduling_GatedOnSessionStorageClass(t *testing.T) {
	s := testScheduling(t)
	vessel := &poseidonv1alpha1.Vessel{}
	vessel.Name = "session-abc123"

	gated := &VesselReconciler{Pod: VesselPodConfig{Scheduling: s, SessionStorageClass: "poseidon-session"}}
	assertScheduled(t, "cli pod on the session class", gated.buildCliPodFor(vessel, "poseidon-session").Spec)
	assertUnscheduled(t, "cli pod on a legacy class", gated.buildCliPodFor(vessel, "standard-rwo").Spec)
	assertUnscheduled(t, "cli pod on the cluster default", gated.buildCliPodFor(vessel, "").Spec)

	ungated := &VesselReconciler{Pod: VesselPodConfig{Scheduling: s}}
	assertScheduled(t, "cli pod, no class configured", ungated.buildCliPodFor(vessel, "standard-rwo").Spec)
}
