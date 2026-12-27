package writeruns

import (
	"context"
	"log/slog"
	"slices"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/RapidataAI/poseidon-core/gateway/modules/write-runs/internal/runstest"
	"github.com/RapidataAI/poseidon-core/gateway/modules/write-runs/runs"
	"github.com/RapidataAI/poseidon-core/pkg/k8stest"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi/moduletest"
	"github.com/RapidataAI/poseidon-core/pkg/podlayout"
	"github.com/RapidataAI/poseidon-core/pkg/runspec"
)

// The run pods worker fails an execution whose pod ran and ended without a report, claimed or not, gives
// back an unclaimed one whose pod vanished or never found a node, keeps a live one, and deletes the rest;
// a pod that crashed while its run is too young to settle stays until a later pass fails the run, and an
// unclaimed one whose scheduled pod never started a container is given back.
func TestRunPodsWorkerIntegration(t *testing.T) {
	pool := moduletest.Database(t, New())
	ctx := context.Background()
	runstest.ResetTables(t, pool)
	store := runs.New(pool)
	start := func(vessel string) *runs.Run {
		refs := []runs.Ref{{Name: runs.CapNoop}}
		run, err := store.Propose(ctx, runs.Proposal{VesselName: vessel, Intent: "x", BlastRadius: "y",
			Script: "#!/usr/bin/env bash\nset -euo pipefail\n", Capabilities: refs})
		if err == nil {
			_, err = store.Approve(ctx, run.ID, runs.ApprovalTerms{ApproverID: "riley@example.com", ApproverEmail: "riley@example.com", TTL: time.Hour})
		}
		if err == nil {
			run, err = store.Start(ctx, run.ID, "riley@example.com", true)
		}
		if err != nil {
			t.Fatal(err)
		}
		return run
	}
	ended, vanished, live, unscheduled, crashed, stuck := start("ves-e"), start("ves-v"), start("ves-l"),
		start("ves-u"), start("ves-c"), start("ves-s")
	if _, err := store.Claim(ctx, ended.ID, ended.VesselName, ended.PodName); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "UPDATE write_runs.agent_runs SET started_at = now() - interval '10 minutes'"); err != nil {
		t.Fatal(err)
	}
	pod := func(run *runs.Run, phase corev1.PodPhase, node string) client.Object {
		state := corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ContainerCreating"}}
		switch phase {
		case corev1.PodRunning:
			state = corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}
		case corev1.PodFailed:
			state = corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1}}
		}
		return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: *run.PodName, Namespace: "sessions",
			Labels: map[string]string{podlayout.AppNameLabel: runspec.RunPodApp}}, Spec: corev1.PodSpec{NodeName: node},
			Status: corev1.PodStatus{Phase: phase, ContainerStatuses: []corev1.ContainerStatus{{Name: "runner", State: state}}}}
	}
	young := start("ves-y")
	// The platform copy finished; the runner never got past its image pull.
	stuckPod := pod(stuck, corev1.PodPending, "node-1").(*corev1.Pod)
	stuckPod.Status.InitContainerStatuses = []corev1.ContainerStatus{{Name: "poseidon-platform",
		State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{}}}}
	stuckPod.Status.ContainerStatuses[0].State = corev1.ContainerState{
		Waiting: &corev1.ContainerStateWaiting{Reason: "ImagePullBackOff"}}
	c := k8stest.NewBuilder().WithObjects(pod(ended, corev1.PodFailed, "node-1"),
		pod(live, corev1.PodRunning, "node-1"), pod(unscheduled, corev1.PodPending, ""),
		pod(crashed, corev1.PodFailed, "node-1"), pod(young, corev1.PodFailed, "node-1"),
		stuckPod).Build()
	l := &k8sRunPodLauncher{K8s: c, Namespace: "sessions"}
	l.reap(ctx, runs.NewDecider(store, nil, nil, nil), slog.New(slog.DiscardHandler))

	for run, want := range map[*runs.Run]string{ended: runspec.StatusFailed, vanished: runspec.StatusFailed,
		live: runspec.StatusRunning, unscheduled: runspec.StatusFailed, crashed: runspec.StatusFailed,
		stuck: runspec.StatusFailed} {
		givenBack := run == unscheduled || run == vanished || run == stuck
		if got, _ := store.Get(ctx, run.ID); got.Status != want || givenBack != (got.RunsUsed == 0) {
			t.Errorf("run on %s = %s with %d used, want %s (only the pods that never ran give theirs back)",
				*run.PodName, got.Status, got.RunsUsed, want)
		}
	}
	podsLeft := func() []string {
		var left corev1.PodList
		if err := c.List(ctx, &left); err != nil {
			t.Fatal(err)
		}
		names := []string{}
		for _, p := range left.Items {
			names = append(names, p.Name)
		}
		slices.Sort(names)
		return names
	}
	if got, want := podsLeft(), []string{*live.PodName, *young.PodName}; !slices.Equal(got, slices.Sorted(slices.Values(want))) {
		t.Fatalf("pods left after the first pass = %v, want %v", got, want)
	}
	if got, _ := store.Get(ctx, young.ID); got.Status != runspec.StatusRunning {
		t.Fatalf("the young run = %s after the first pass, want running", got.Status)
	}

	if _, err := pool.Exec(ctx, "UPDATE write_runs.agent_runs SET started_at = now() - interval '5 minutes' WHERE id = $1",
		young.ID); err != nil {
		t.Fatal(err)
	}
	l.reap(ctx, runs.NewDecider(store, nil, nil, nil), slog.New(slog.DiscardHandler))
	if got, _ := store.Get(ctx, young.ID); got.Status != runspec.StatusFailed || got.RunsUsed != 1 {
		t.Fatalf("the young run on a later pass = %s with %d used, want failed with its unit spent", got.Status, got.RunsUsed)
	}
	if got := podsLeft(); !slices.Equal(got, []string{*live.PodName}) {
		t.Fatalf("pods left after the later pass = %v, want only %s", got, *live.PodName)
	}
}
