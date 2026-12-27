package runnerapi

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	authenticationv1 "k8s.io/api/authentication/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/k8stest"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/runspec"
)

type recordedRuns struct {
	k8s   client.Client
	queue []int64
	beats []*metav1.Time
}

func (f *recordedRuns) VesselByName(ctx context.Context, name string) (*poseidonv1alpha1.Vessel, error) {
	var v poseidonv1alpha1.Vessel
	if err := f.k8s.Get(ctx, client.ObjectKey{Namespace: "poseidon", Name: name}, &v); err != nil {
		return nil, client.IgnoreNotFound(err)
	}
	return &v, nil
}

func (f *recordedRuns) EnqueueRunDispatch(_ context.Context, _ string, runID int64) error {
	f.queue = append(f.queue, runID)
	return nil
}

func (f *recordedRuns) SetRunHeartbeat(_ context.Context, _ string, at *metav1.Time) error {
	f.beats = append(f.beats, at)
	return nil
}

// minted is what the API server knows of a token: its audience, its user and the pod it is bound to.
// lax ignores the requested audiences; gone is a token whose pod was deleted.
type minted struct {
	aud, user, pod string
	lax, gone      bool
}

const (
	vesselSA = "system:serviceaccount:poseidon:poseidon-agent"
	runSA    = "system:serviceaccount:poseidon:poseidon-run"
)

// reviewTokens answers TokenReviews from tokens like the API server: authenticated only for a
// requested audience, and "api-down" fails the call.
func reviewTokens(tokens map[string]minted) interceptor.Funcs {
	return interceptor.Funcs{Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
		review, ok := obj.(*authenticationv1.TokenReview)
		if !ok {
			return c.Create(ctx, obj, opts...)
		}
		if review.Spec.Token == "api-down" {
			return errors.New("connection refused")
		}
		m, known := tokens[review.Spec.Token]
		if !known || (!m.lax && !slices.Contains(review.Spec.Audiences, m.aud)) {
			review.Status = authenticationv1.TokenReviewStatus{Error: "token not valid for these audiences"}
			return nil
		}
		user := authenticationv1.UserInfo{Username: m.user}
		if m.pod != "" {
			user.Extra = map[string]authenticationv1.ExtraValue{podNameExtra: {m.pod}}
		}
		review.Status = authenticationv1.TokenReviewStatus{Authenticated: !m.gone, Audiences: []string{m.aud}, User: user}
		return nil
	}}
}

func runnersOver(t *testing.T, tokens map[string]minted, objs ...client.Object) (Runners, *recordedRuns) {
	t.Helper()
	c := k8stest.NewBuilder(objs...).WithInterceptorFuncs(reviewTokens(tokens)).Build()
	runs := &recordedRuns{k8s: c}
	return Runners{Auth: &Authenticator{K8s: c, Namespace: "poseidon"}, Vessels: runs}, runs
}

func runnerVessel(name string, runner bool) *poseidonv1alpha1.Vessel {
	return &poseidonv1alpha1.Vessel{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "poseidon"},
		Spec:       poseidonv1alpha1.VesselSpec{RunnerEnabled: runner, OwnerEmail: "riley@example.com"},
	}
}

// Only a live poseidon-runner token of the vessel ServiceAccount bound to the pod the header names, or
// of the run ServiceAccount bound to a run pod and sent without that header, authenticates.
func TestRunnersAuthenticateOnlyTheRunnerToken(t *testing.T) {
	runner := runspec.RunnerTokenAudience
	r, _ := runnersOver(t, map[string]minted{
		"runner-a":      {aud: runner, user: vesselSA, pod: "session-a"},
		"agent-default": {aud: "https://kubernetes.default.svc", user: vesselSA, pod: "session-a"},
		"lax-audience":  {aud: "https://kubernetes.default.svc", user: vesselSA, pod: "session-a", lax: true},
		"other-sa":      {aud: runner, user: "system:serviceaccount:poseidon:default", pod: "session-a"},
		"other-ns":      {aud: runner, user: "system:serviceaccount:elsewhere:poseidon-agent", pod: "session-a"},
		"not-pod-bound": {aud: runner, user: vesselSA},
		"runner-b":      {aud: runner, user: vesselSA, pod: "session-b"},
		"pod-gone":      {aud: runner, user: vesselSA, pod: "session-a", gone: true},
		"run-7":         {aud: runner, user: runSA, pod: "run-7-1"},
		"run-odd-pod":   {aud: runner, user: runSA, pod: "debug"},
		"run-unbound":   {aud: runner, user: runSA},
		"run-agent-aud": {aud: "https://kubernetes.default.svc", user: runSA, pod: "run-7-1"},
	})
	for _, tc := range []struct{ name, vessel, token, want, wantPod string }{
		{"the runner's own token", "session-a", "runner-a", "session-a", ""},
		{"a run pod's token", "", "run-7", "", "run-7-1"},
		{"a run token naming a vessel", "session-a", "run-7", "", ""},
		{"a run token bound to another pod", "", "run-odd-pod", "", ""},
		{"a run token bound to no pod", "", "run-unbound", "", ""},
		{"a run pod's API token", "", "run-agent-aud", "", ""},
		{"wrong audience", "session-a", "agent-default", "", ""},
		{"audience not reviewed", "session-a", "lax-audience", "", ""},
		{"another ServiceAccount", "session-a", "other-sa", "", ""},
		{"another namespace", "session-a", "other-ns", "", ""},
		{"not bound to a pod", "session-a", "not-pod-bound", "", ""},
		{"another vessel's pod", "session-a", "runner-b", "", ""},
		{"the vessel pod's token without its header", "", "runner-a", "", ""},
		{"unauthenticated", "session-a", "guessed", "", ""},
		{"its pod deleted", "session-a", "pod-gone", "", ""},
		{"no token", "session-a", "", "", ""},
		{"TokenReview API error", "session-a", "api-down", "", ""},
		{"TokenReview API error from a run pod", "", "api-down", "", ""},
	} {
		req := httptest.NewRequest(http.MethodPost, "/runner/claim", nil)
		if tc.token != "" {
			req.Header.Set("Authorization", "Bearer "+tc.token)
		}
		req.Header.Set(VesselHeader, tc.vessel)
		got, err := r.Authenticate(req)
		ok := tc.want != "" || tc.wantPod != ""
		if errors.Is(err, moduleapi.ErrSidecarAuthUnavailable) != (tc.token == "api-down") {
			t.Errorf("%s: %v; only a failed review call may be retryable", tc.name, err)
		}
		if got.Vessel != tc.want || got.RunPod != tc.wantPod || (err == nil) != ok {
			t.Errorf("%s: authenticated as %+v (%v), want %q / %q", tc.name, got, err, tc.want, tc.wantPod)
		}
	}
}

// Enabled reads spec.runnerEnabled; Dispatch and Heartbeat reach the vessel's status.
func TestRunnersReachTheVesselStatus(t *testing.T) {
	r, runs := runnersOver(t, nil, runnerVessel("session-on", true), runnerVessel("session-off", false))
	ctx := context.Background()
	for vessel, want := range map[string]bool{"session-on": true, "session-off": false, "session-absent": false} {
		if got, err := r.Enabled(ctx, vessel); err != nil || got != want {
			t.Errorf("Enabled(%s) = %v, %v; want %v", vessel, got, err, want)
		}
	}
	if err := r.Dispatch(ctx, "session-on", 7); err != nil || len(runs.queue) != 1 || runs.queue[0] != 7 {
		t.Fatalf("Dispatch = %v, queue %v", err, runs.queue)
	}
	at := time.Date(2026, 10, 17, 9, 0, 0, 0, time.UTC)
	if err := r.Heartbeat(ctx, "session-on", &at); err != nil {
		t.Fatal(err)
	}
	if err := r.Heartbeat(ctx, "session-on", nil); err != nil {
		t.Fatal(err)
	}
	if len(runs.beats) != 2 || runs.beats[0] == nil || !runs.beats[0].Time.Equal(at) || runs.beats[1] != nil {
		t.Fatalf("heartbeats = %v, want a stamp at %s then a clear", runs.beats, at)
	}
}
