package controller

import (
	"cmp"
	"context"
	"fmt"
	"regexp"
	"strings"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/chatsession"
)

// podSchedulingIssue reads the scheduler's verdict off a pod it has not placed;
// nil once the pod is scheduled or before the scheduler has looked at it.
func podSchedulingIssue(pod *corev1.Pod) *poseidonv1alpha1.VesselSchedulingIssue {
	for _, c := range pod.Status.Conditions {
		if c.Type != corev1.PodScheduled {
			continue
		}
		if c.Status != corev1.ConditionFalse || c.Reason != corev1.PodReasonUnschedulable {
			return nil
		}
		reason := classifySchedulingMessage(c.Message)
		if reason != poseidonv1alpha1.SchedulingReasonVolumeZone && requestsGPU(pod) {
			reason = poseidonv1alpha1.SchedulingReasonGPU
		}
		return &poseidonv1alpha1.VesselSchedulingIssue{
			Reason: reason,
			Detail: c.Message,
			Since:  c.LastTransitionTime,
		}
	}
	return nil
}

// classifySchedulingMessage buckets the scheduler's free-text message. A zonal
// disk outranks capacity: it is why the room on other zones' nodes cannot help.
func classifySchedulingMessage(msg string) poseidonv1alpha1.SchedulingReason {
	switch {
	case strings.Contains(msg, "PersistentVolume's node affinity"),
		strings.Contains(msg, "volume node affinity conflict"):
		return poseidonv1alpha1.SchedulingReasonVolumeZone
	case strings.Contains(msg, "Insufficient cpu"),
		strings.Contains(msg, "Insufficient memory"):
		return poseidonv1alpha1.SchedulingReasonCapacity
	default:
		return poseidonv1alpha1.SchedulingReasonOther
	}
}

// gpuResource is the extended resource the GKE GPU device plugin advertises.
const gpuResource corev1.ResourceName = "nvidia.com/gpu"

// requestsGPU reports whether any container asks for a GPU. Such a pod waits on
// a scale-up of a capped, often stocked-out pool, whatever the scheduler says.
func requestsGPU(pod *corev1.Pod) bool {
	for _, c := range pod.Spec.Containers {
		if _, ok := c.Resources.Limits[gpuResource]; ok {
			return true
		}
	}
	return false
}

// reconcileSchedulingIssue mirrors pod's scheduling verdict onto the vessel so
// the chat can say why a queued prompt is not running. It writes only when the
// reason changes, since the scheduler rewrites the detail on every attempt.
func (r *VesselReconciler) reconcileSchedulingIssue(ctx context.Context, vessel *poseidonv1alpha1.Vessel, pod *corev1.Pod) error {
	next := podSchedulingIssue(pod)
	cur := vessel.Status.SchedulingIssue
	switch {
	case next == nil && cur == nil:
		return nil
	case next != nil && cur != nil:
		if next.Reason == cur.Reason {
			return nil
		}
		// A recreated pod restarts the condition's clock; the wait did not.
		if cur.Since.Before(&next.Since) {
			next.Since = cur.Since
		}
	}
	return r.patchStatus(ctx, vessel, func() {
		vessel.Status.SchedulingIssue = next
	})
}

// agentOOMKilledAt is when the agent container was OOM-killed, nil when it was
// not. Kubelet sets memory.oom.group, so any OOM in it ends here.
func agentOOMKilledAt(pod *corev1.Pod) *metav1.Time {
	if len(pod.Spec.Containers) == 0 {
		return nil
	}
	agent := pod.Spec.Containers[0].Name
	for _, cs := range pod.Status.ContainerStatuses {
		if cs.Name != agent {
			continue
		}
		for _, t := range []*corev1.ContainerStateTerminated{cs.State.Terminated, cs.LastTerminationState.Terminated} {
			if t != nil && t.Reason == "OOMKilled" {
				at := t.FinishedAt
				return &at
			}
		}
	}
	return nil
}

// lowOnResource picks the starved resource out of a kubelet eviction message
// ("The node was low on resource: memory. ...").
var lowOnResource = regexp.MustCompile(`low on resource: ([a-z-]+)`)

// podLostToNode reports a pod its node took down: kubelet's graceful shutdown reasons, or an agent
// container the runtime no longer knows after a reboot.
func podLostToNode(pod *corev1.Pod) bool {
	switch pod.Status.Reason {
	case "Terminated", "NodeShutdown", "Shutdown":
		return true
	}
	for _, cs := range pod.Status.ContainerStatuses {
		if t := cs.State.Terminated; len(pod.Spec.Containers) > 0 && cs.Name == pod.Spec.Containers[0].Name && t != nil {
			// Kubelet's word for a container it lost, and containerd's.
			return t.Reason == "ContainerStatusUnknown" || t.Reason == "Unknown"
		}
	}
	return false
}

// memoryResumePrompt is the resume prompt for a pod lost to memory, "" for any other pod. Only an eviction
// proves the node was full: OOMKilled reads the same at the container's limit and on a full node.
func memoryResumePrompt(pod *corev1.Pod) string {
	m := lowOnResource.FindStringSubmatch(pod.Status.Message)
	switch {
	case pod.Status.Reason == "Evicted" && m != nil && m[1] == "memory":
		return chatsession.ResumePromptNodeMemory
	case agentOOMKilledAt(pod) != nil:
		return chatsession.ResumePromptMemory
	}
	return ""
}

// podFailureReason names why a Failed pod failed: the pod's own reason (an eviction), else how
// the agent container ended; "" when the status says neither.
func podFailureReason(pod *corev1.Pod) string {
	if r := pod.Status.Reason; r != "" {
		if m := lowOnResource.FindStringSubmatch(pod.Status.Message); m != nil {
			return r + ": " + m[1]
		}
		return r
	}
	if len(pod.Spec.Containers) == 0 {
		return ""
	}
	for _, cs := range pod.Status.ContainerStatuses {
		if t := cs.State.Terminated; cs.Name == pod.Spec.Containers[0].Name && t != nil {
			return fmt.Sprintf("%s (exit %d)", cmp.Or(t.Reason, "Error"), t.ExitCode)
		}
	}
	return ""
}
