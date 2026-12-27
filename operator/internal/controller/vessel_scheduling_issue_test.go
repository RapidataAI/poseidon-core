package controller

import (
	"context"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/k8stest"
)

const zoneFullMessage = "0/24 nodes are available: 1 Insufficient memory, 15 node(s) didn't match Pod's node affinity/selector, " +
	"2 node(s) had untolerated taint(s), 3 node(s) didn't match PersistentVolume's node affinity, 4 Insufficient cpu."

func unschedulablePod(msg string, since time.Time) *corev1.Pod {
	return &corev1.Pod{Status: corev1.PodStatus{
		Phase: corev1.PodPending,
		Conditions: []corev1.PodCondition{{
			Type:               corev1.PodScheduled,
			Status:             corev1.ConditionFalse,
			Reason:             corev1.PodReasonUnschedulable,
			Message:            msg,
			LastTransitionTime: metav1.NewTime(since),
		}},
	}}
}

func TestClassifySchedulingMessage(t *testing.T) {
	for _, tc := range []struct {
		msg  string
		want poseidonv1alpha1.SchedulingReason
	}{
		{zoneFullMessage, poseidonv1alpha1.SchedulingReasonVolumeZone},
		{"0/3 nodes are available: 3 node(s) had volume node affinity conflict.", poseidonv1alpha1.SchedulingReasonVolumeZone},
		{"0/5 nodes are available: 2 Insufficient cpu, 3 node(s) didn't match Pod's node affinity/selector.", poseidonv1alpha1.SchedulingReasonCapacity},
		{"0/5 nodes are available: 5 node(s) had untolerated taint(s).", poseidonv1alpha1.SchedulingReasonOther},
	} {
		if got := classifySchedulingMessage(tc.msg); got != tc.want {
			t.Errorf("classify(%q) = %s, want %s", tc.msg, got, tc.want)
		}
	}
}

func TestPodSchedulingIssue(t *testing.T) {
	if podSchedulingIssue(unschedulablePod(zoneFullMessage, time.Now())) == nil {
		t.Fatal("unschedulable pod: want an issue")
	}
	scheduled := &corev1.Pod{Status: corev1.PodStatus{Conditions: []corev1.PodCondition{{
		Type: corev1.PodScheduled, Status: corev1.ConditionTrue,
	}}}}
	if got := podSchedulingIssue(scheduled); got != nil {
		t.Fatalf("scheduled pod: issue = %+v, want nil", got)
	}
	if got := podSchedulingIssue(&corev1.Pod{}); got != nil {
		t.Fatalf("pod the scheduler has not seen: issue = %+v, want nil", got)
	}
	gpu := unschedulablePod("0/12 nodes are available: 12 node(s) didn't match Pod's node affinity/selector.", time.Now())
	gpu.Spec.Containers = []corev1.Container{{Resources: corev1.ResourceRequirements{
		Limits: corev1.ResourceList{gpuResource: resource.MustParse("1")},
	}}}
	if got := podSchedulingIssue(gpu); got == nil || got.Reason != poseidonv1alpha1.SchedulingReasonGPU {
		t.Fatalf("GPU pod issue = %+v, want GPU", got)
	}
}

func schedulingTestReconciler(t *testing.T, v *poseidonv1alpha1.Vessel) (*VesselReconciler, client.Client) {
	t.Helper()
	fc := k8stest.NewBuilder(v).
		WithStatusSubresource(&poseidonv1alpha1.Vessel{}).Build()
	return &VesselReconciler{Client: fc, Scheme: k8stest.NewScheme()}, fc
}

func readVessel(t *testing.T, c client.Client, name string) *poseidonv1alpha1.Vessel {
	t.Helper()
	var v poseidonv1alpha1.Vessel
	if err := c.Get(context.Background(), client.ObjectKey{Namespace: "poseidon", Name: name}, &v); err != nil {
		t.Fatal(err)
	}
	return &v
}

// A recreated pod restarts the condition clock, but the user has been waiting
// since the first pod, so the earlier Since wins; a placed pod clears the issue.
func TestReconcileSchedulingIssue(t *testing.T) {
	ctx := context.Background()
	first := time.Date(2026, 10, 8, 8, 19, 0, 0, time.UTC)
	v := &poseidonv1alpha1.Vessel{ObjectMeta: metav1.ObjectMeta{Name: "session-a", Namespace: "poseidon"}}
	v.Status.Phase = poseidonv1alpha1.VesselPhaseRunning
	v.Status.SchedulingIssue = &poseidonv1alpha1.VesselSchedulingIssue{
		Reason: poseidonv1alpha1.SchedulingReasonCapacity,
		Since:  metav1.NewTime(first),
	}
	r, fc := schedulingTestReconciler(t, v)

	cur := readVessel(t, fc, "session-a")
	pod := unschedulablePod(zoneFullMessage, first.Add(30*time.Minute))
	if err := r.reconcileSchedulingIssue(ctx, cur, pod); err != nil {
		t.Fatal(err)
	}

	got := readVessel(t, fc, "session-a").Status.SchedulingIssue
	if got == nil || got.Reason != poseidonv1alpha1.SchedulingReasonVolumeZone {
		t.Fatalf("issue = %+v, want VolumeZone", got)
	}
	if !got.Since.Time.Equal(first) {
		t.Fatalf("since = %v, want the first pod's %v", got.Since, first)
	}

	placed := &corev1.Pod{Status: corev1.PodStatus{Conditions: []corev1.PodCondition{{
		Type: corev1.PodScheduled, Status: corev1.ConditionTrue,
	}}}}
	cur = readVessel(t, fc, "session-a")
	if err := r.reconcileSchedulingIssue(ctx, cur, placed); err != nil {
		t.Fatal(err)
	}
	if got := readVessel(t, fc, "session-a").Status.SchedulingIssue; got != nil {
		t.Fatalf("issue = %+v, want cleared once placed", got)
	}
}
