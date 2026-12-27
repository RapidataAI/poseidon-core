/*
Copyright 2026 Rapidata AG.
SPDX-License-Identifier: MIT
*/

package controller

import (
	"slices"
	"testing"

	corev1 "k8s.io/api/core/v1"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
)

func agentContainer(t *testing.T, pod *corev1.Pod) corev1.Container {
	t.Helper()
	for _, c := range pod.Spec.Containers {
		if c.Name == "agent" {
			return c
		}
	}
	t.Fatal("no agent container in pod")
	return corev1.Container{}
}

// A cli vessel gets a longer termination grace period and a preStop checkpoint
// so the agent can flush its session to the PVC before a node drain kills it.
func TestCliPodGracefulTermination(t *testing.T) {
	r := &VesselReconciler{}
	v := &poseidonv1alpha1.Vessel{}
	v.Name = "session-claude"
	v.Spec.OwnerEmail = "anyone@example.com"

	pod := r.buildCliPodFor(v, "")

	if pod.Spec.TerminationGracePeriodSeconds == nil {
		t.Fatal("cli pod has no terminationGracePeriodSeconds")
	}
	if got := *pod.Spec.TerminationGracePeriodSeconds; got != cliGracePeriodSeconds {
		t.Errorf("terminationGracePeriodSeconds = %d, want %d", got, cliGracePeriodSeconds)
	}

	c := agentContainer(t, pod)
	if c.Lifecycle == nil || c.Lifecycle.PreStop == nil || c.Lifecycle.PreStop.Exec == nil {
		t.Fatal("agent container has no preStop exec hook")
	}
	if !slices.Equal(c.Lifecycle.PreStop.Exec.Command, cliPreStopCheckpoint) {
		t.Errorf("preStop command = %v, want %v", c.Lifecycle.PreStop.Exec.Command, cliPreStopCheckpoint)
	}
}
