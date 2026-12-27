package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/RapidataAI/poseidon-core/gateway/modules/write-runs/runs"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/runspec"
)

var riley = moduleapi.Person{ID: "riley@example.com", Email: "riley@example.com"}

type fakePods struct {
	unplaceable, err error
	claimThenFail    func(runs.Run) error
	launched         []string
}

func (f *fakePods) Prepare(context.Context, string) (runs.RunPodLaunch, error) {
	if f.unplaceable != nil {
		return nil, f.unplaceable
	}
	return func(_ context.Context, run runs.Run) error {
		if f.claimThenFail != nil {
			return f.claimThenFail(run)
		}
		if f.err != nil {
			return f.err
		}
		f.launched = append(f.launched, *run.PodName)
		return nil
	}, nil
}

// In pod mode a start launches the run's own pod and only that pod's token claims and reports it; the
// vessel's runner token, a run pod's token for another run and a failed launch get nothing.
func TestRunPodsIntegration(t *testing.T) {
	h := newHarness(t, map[string]string{"session-p": "vessel-runner"})
	pods := &fakePods{}
	h.decider.Pods = pods
	h.handler.PodsOnly = true
	ctx := context.Background()

	run := h.proposedRun(t, "session-p")
	if _, derr := h.decider.Approve(ctx, run.ID, runs.ApproveRequest{Approver: moduleapi.Person{ID: "riley@example.com", Email: "riley@example.com"},
		StartNow: true, MaxRuns: 2}); derr != nil {
		t.Fatal(derr)
	}
	run, _ = h.store.Get(ctx, run.ID)
	pod := runspec.RunPodName(run.ID, 1)
	if run.PodName == nil || *run.PodName != pod || len(pods.launched) != 1 || pods.launched[0] != pod {
		t.Fatalf("start recorded pod %v, launched %v; want %s", run.PodName, pods.launched, pod)
	}
	h.runners.RunPods = map[string]string{pod: "run-token", runspec.RunPodName(run.ID+1, 1): "other-run-token",
		runspec.RunPodName(run.ID, 2): "stale-attempt-token"}
	claim := func(id int64) string {
		b, _ := json.Marshal(runspec.ClaimRequest{RunID: id})
		return string(b)
	}
	report := fmt.Sprintf(`{"runId":%d,"stream":"stdout","body":"ok\n"}`, run.ID)

	for _, tc := range []struct {
		name, vessel, token, body string
		fn                        func(http.ResponseWriter, *http.Request)
		want                      int
	}{
		{"the vessel pod's runner token", "session-p", "vessel-runner", "{}", h.handler.HandleClaim, http.StatusUnauthorized},
		{"the vessel pod's token naming the run", "session-p", "vessel-runner", claim(run.ID), h.handler.HandleClaim, http.StatusUnauthorized},
		{"another run's pod", "", "other-run-token", claim(run.ID), h.handler.HandleClaim, http.StatusUnauthorized},
		{"another attempt's pod", "", "stale-attempt-token", claim(run.ID), h.handler.HandleClaim, http.StatusUnauthorized},
		{"its own pod naming another run", "", "run-token", claim(run.ID + 1), h.handler.HandleClaim, http.StatusUnauthorized},
		{"its own pod", "", "run-token", claim(run.ID), h.handler.HandleClaim, http.StatusOK},
		{"its own pod again", "", "run-token", claim(run.ID), h.handler.HandleClaim, http.StatusConflict},
		{"a report from the vessel pod", "session-p", "vessel-runner", report, h.handler.HandleReport, http.StatusForbidden},
		{"a report from its own pod", "", "run-token", report, h.handler.HandleReport, http.StatusOK},
	} {
		w := h.call(t, "/runner/x", tc.vessel, tc.token, tc.body, tc.fn)
		if w.Code != tc.want || (w.Code != http.StatusOK && strings.Contains(w.Body.String(), canary)) {
			t.Errorf("%s = %d %s, want %d", tc.name, w.Code, w.Body.String(), tc.want)
		}
	}

	h.runners.RunPods[runspec.RunPodName(run.ID, 2)] = "second-attempt-token"
	if _, err := h.store.Finish(ctx, run.ID, 0); err != nil {
		t.Fatal(err)
	}
	if _, derr := h.decider.Start(ctx, run.ID, riley, "riley@example.com"); derr != nil {
		t.Fatal(derr)
	}
	if w := h.call(t, "/runner/claim", "", "run-token", claim(run.ID), h.handler.HandleClaim); w.Code != http.StatusUnauthorized {
		t.Errorf("the first attempt's pod claiming the second = %d, want 401", w.Code)
	}
	done := fmt.Sprintf(`{"runId":%d,"done":true,"exitCode":0}`, run.ID)
	if w := h.call(t, "/runner/report", "", "run-token", done, h.handler.HandleReport); w.Code != http.StatusUnauthorized {
		t.Errorf("the first attempt's pod closing the second = %d, want 401", w.Code)
	}
	if w := h.call(t, "/runner/claim", "", "second-attempt-token", claim(run.ID), h.handler.HandleClaim); w.Code != http.StatusOK {
		t.Errorf("the second attempt's pod = %d %s, want 200", w.Code, w.Body.String())
	}
	refunded, _ := h.decider.Refund(ctx, run.ID, &pod, "stale", false)
	h.decider.Fail(ctx, run.ID, &pod, "stale")
	if got, _ := h.store.Get(ctx, run.ID); refunded || got.Status != runspec.StatusRunning || got.RunsUsed != 2 {
		t.Errorf("the first attempt's refund or fail reached the second: %+v", got)
	}

	pods.unplaceable = errors.New("another org's image")
	blocked := h.proposedRun(t, "session-r")
	_, derr := h.decider.Approve(ctx, blocked.ID, runs.ApproveRequest{Approver: moduleapi.Person{ID: "riley@example.com", Email: "riley@example.com"}, StartNow: true})
	if got, _ := h.store.Get(ctx, blocked.ID); derr == nil || got.Status != runspec.StatusApproved || got.RunsUsed != 0 {
		t.Fatalf("an unplaceable vessel = %v, run %+v; want 503 with the grant unspent", derr, got)
	}
	pods.unplaceable = nil

	pods.err = errors.New("pods are forbidden")
	failed := h.proposedRun(t, "session-q")
	_, derr = h.decider.Approve(ctx, failed.ID, runs.ApproveRequest{Approver: moduleapi.Person{ID: "riley@example.com", Email: "riley@example.com"}, StartNow: true})
	got, err := h.store.Get(ctx, failed.ID)
	if derr == nil || derr.Status != http.StatusServiceUnavailable || err != nil || got.Status != runspec.StatusFailed ||
		got.RunsUsed != 0 {
		t.Fatalf("a failed launch = %v, run %+v (%v); want 503 and a failed run with its unit back", derr, got, err)
	}
	pods.err = nil
	restarted, derr := h.decider.Start(ctx, failed.ID, riley, "riley@example.com")
	if derr != nil || *restarted.PodName != runspec.RunPodName(failed.ID, 2) {
		t.Fatalf("starting the given-back run again = %v, pod %v; want a new pod name", derr, restarted)
	}

	// A create that failed client-side after the pod claimed the run: the run is started, not given back.
	pods.claimThenFail = func(r runs.Run) error {
		_, err := h.store.Claim(ctx, r.ID, r.VesselName, r.PodName)
		return errors.Join(err, errors.New("create timed out"))
	}
	claimed := h.proposedRun(t, "session-s")
	_, derr = h.decider.Approve(ctx, claimed.ID, runs.ApproveRequest{Approver: moduleapi.Person{ID: "riley@example.com", Email: "riley@example.com"}, StartNow: true})
	if got, _ := h.store.Get(ctx, claimed.ID); derr != nil || got.Status != runspec.StatusRunning || got.ClaimedAt == nil {
		t.Fatalf("a claimed run whose create errored = %v, %+v; want it started", derr, got)
	}

	// A create that failed after the worker had already given the run back: the start says so, never 200.
	pods.claimThenFail = func(r runs.Run) error {
		_, err := h.store.Refund(ctx, r.ID, r.PodName, 75)
		return errors.Join(err, errors.New("create timed out"))
	}
	settled := h.proposedRun(t, "session-u")
	_, derr = h.decider.Approve(ctx, settled.ID, runs.ApproveRequest{Approver: moduleapi.Person{ID: "riley@example.com", Email: "riley@example.com"}, StartNow: true})
	if derr == nil || derr.Status != http.StatusServiceUnavailable {
		t.Fatalf("a run the worker gave back while its create errored = %v; want 503", derr)
	}

	// A create that failed because its request was cancelled: the run is still given back, and 503.
	cancelled := h.proposedRun(t, "session-t")
	if _, derr := h.decider.Approve(ctx, cancelled.ID, runs.ApproveRequest{Approver: moduleapi.Person{ID: "riley@example.com", Email: "riley@example.com"}}); derr != nil {
		t.Fatal(derr)
	}
	reqCtx, cancel := context.WithCancel(ctx)
	pods.claimThenFail = func(runs.Run) error { cancel(); return context.Canceled }
	_, derr = h.decider.Start(reqCtx, cancelled.ID, riley, "riley@example.com")
	if got, _ := h.store.Get(ctx, cancelled.ID); derr == nil || derr.Status != http.StatusServiceUnavailable ||
		got.Status != runspec.StatusFailed || got.RunsUsed != 0 {
		t.Fatalf("a create cancelled with its request = %v, %+v; want 503 and the run given back", derr, got)
	}
}

// In sidecar mode a vessel whose live pod has no runner refuses the start with the grant unspent.
func TestSidecarStartNeedsARunnerIntegration(t *testing.T) {
	h := newHarness(t, map[string]string{"session-n": "vessel-runner"})
	h.decider.SidecarReady = func(context.Context, string) error { return errors.New("started without a runner") }
	run := h.proposedRun(t, "session-n")
	_, derr := h.decider.Approve(context.Background(), run.ID, runs.ApproveRequest{Approver: moduleapi.Person{ID: "riley@example.com", Email: "riley@example.com"},
		StartNow: true})
	if got, _ := h.store.Get(context.Background(), run.ID); derr == nil || derr.Status != http.StatusServiceUnavailable ||
		got.Status != runspec.StatusApproved || got.RunsUsed != 0 {
		t.Fatalf("a start without a runner = %v, %+v; want 503 with the grant unspent", derr, got)
	}
}
