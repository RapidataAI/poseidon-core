package attention

import (
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
)

// A durable open question wins with its (newest) asked-at; a bare Running+waiting activity
// waits with no timestamp; a dismissal hides exactly the IDs it lists.
func TestWaiting(t *testing.T) {
	t0 := metav1.NewTime(time.Now().Add(-time.Hour))
	t1 := metav1.NewTime(time.Now())
	asked := func(qs ...poseidonv1alpha1.VesselPendingQuestion) *poseidonv1alpha1.Vessel {
		v := &poseidonv1alpha1.Vessel{}
		v.Status.PendingQuestions = qs
		return v
	}
	older := poseidonv1alpha1.VesselPendingQuestion{ID: "a", AskedAt: t0, Questions: []poseidonv1alpha1.VesselQuestion{{Question: "older?"}}}
	newer := poseidonv1alpha1.VesselPendingQuestion{ID: "b", AskedAt: t1, Questions: []poseidonv1alpha1.VesselQuestion{{Question: "newer?"}}}
	pod := func(phase poseidonv1alpha1.VesselPhase, activity poseidonv1alpha1.VesselActivity) *poseidonv1alpha1.Vessel {
		v := &poseidonv1alpha1.Vessel{Spec: poseidonv1alpha1.VesselSpec{Chat: "own"}}
		v.Status.Phase = phase
		v.Status.Chats = map[string]poseidonv1alpha1.VesselChat{"own": {Activity: activity, WaitingReason: "approve?"}}
		return v
	}
	running := poseidonv1alpha1.VesselPhaseRunning

	for _, tc := range []struct {
		name      string
		v         *poseidonv1alpha1.Vessel
		dismissed string
		want      string // "" = not waiting
		wantAt    *metav1.Time
		wantSig   string
	}{
		{"newest pending question", asked(older, newer), "", "newer?", &t1, "q:a,b"},
		{"dismissed, then a new ask shows only the new one", asked(older, newer), "q:a", "newer?", &t1, "q:a,b"},
		{"the older one stays hidden when the newer is dismissed later", asked(older, newer), "q:b", "older?", &t0, "q:a,b"},
		{"every pending question dismissed", asked(older, newer), "q:a,b", "", nil, "q:a,b"},
		{"running pod waiting mid-turn", pod(running, poseidonv1alpha1.VesselActivityWaiting), "", "approve?", nil, "w:approve?"},
		{"mid-turn wait dismissed", pod(running, poseidonv1alpha1.VesselActivityWaiting), "w:approve?", "", nil, "w:approve?"},
		{"slept pod's stale waiting activity", pod(poseidonv1alpha1.VesselPhaseSleeping, poseidonv1alpha1.VesselActivityWaiting), "", "", nil, ""},
		{"idle running pod", pod(running, poseidonv1alpha1.VesselActivityIdle), "", "", nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, reason, at := Waiting(tc.v, tc.dismissed)
			if w != (tc.want != "") || reason != tc.want || (at == nil) != (tc.wantAt == nil) || (at != nil && !at.Equal(tc.wantAt.Time)) {
				t.Fatalf("Waiting: got (%v, %q, %v), want %q at %v", w, reason, at, tc.want, tc.wantAt)
			}
			if sig := QuestionSignature(tc.v); sig != tc.wantSig {
				t.Fatalf("QuestionSignature: got %q, want %q", sig, tc.wantSig)
			}
		})
	}
}

// What counts as blocked, and the order-independent signature a dismissal keys on, as the
// Inbox and the dismiss handler both read them.
func TestBlockState(t *testing.T) {
	failed := string(poseidonv1alpha1.VesselPhaseFailed)
	running := string(poseidonv1alpha1.VesselPhaseRunning)

	cases := []struct {
		name        string
		phase       string
		prs         []PR
		wantBlocked bool
		wantSig     string
	}{
		{"failed pod, no PRs", failed, nil, true, "failed"},
		{"failed pod outranks PRs", failed, []PR{{Repo: "r", Number: 1, State: "open"}}, true, "failed"},
		{"no PRs, running", running, nil, false, ""},
		{"single closed", running, []PR{{Repo: "r", Number: 1, State: "closed"}}, true, "closed:r#1"},
		{"all closed", running, []PR{{Repo: "r", Number: 2, State: "closed"}, {Repo: "r", Number: 1, State: "closed"}}, true, "closed:r#1,r#2"},
		{"merged + closed is progress", running, []PR{{Repo: "r", Number: 1, State: "merged"}, {Repo: "r", Number: 2, State: "closed"}}, false, ""},
		{"open + closed is progress", running, []PR{{Repo: "r", Number: 1, State: "open"}, {Repo: "r", Number: 2, State: "closed"}}, false, ""},
		{"all merged", running, []PR{{Repo: "r", Number: 1, State: "merged"}}, false, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, sig, blocked := BlockState(tc.phase, tc.prs)
			if blocked != tc.wantBlocked {
				t.Fatalf("blocked: want %v, got %v", tc.wantBlocked, blocked)
			}
			if sig != tc.wantSig {
				t.Fatalf("signature: want %q, got %q", tc.wantSig, sig)
			}
			if _, open := OpenBlock(tc.phase, tc.prs, ""); open != blocked {
				t.Fatalf("undismissed OpenBlock: want %v, got %v", blocked, open)
			}
			if _, open := OpenBlock(tc.phase, tc.prs, sig); open {
				t.Fatal("OpenBlock still open after dismissing its own signature")
			}
		})
	}
}
