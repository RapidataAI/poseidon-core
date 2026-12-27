package vessel

import (
	"context"
	"errors"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/chatsession"
	"github.com/RapidataAI/poseidon-core/pkg/ids"
)

// A new chat is a fresh id naming its own pane, registered for reply routing and opened on the
// vessel; a fork records its source pane and anchor; two new chats never collide.
func TestNewChatOpensItsPane(t *testing.T) {
	r := newTreeRouter(t, &poseidonv1alpha1.Vessel{
		ObjectMeta: metav1.ObjectMeta{Name: "session-abc", Namespace: "poseidon"},
		Spec:       poseidonv1alpha1.VesselSpec{Chat: "own"},
	})
	ctx := context.Background()
	plain, err := r.NewChat(ctx, "session-abc")
	if err != nil {
		t.Fatalf("NewChat: %v", err)
	}
	fork, err := r.NewForkChat(ctx, "session-abc", "", "a-1")
	if err != nil {
		t.Fatalf("NewForkChat: %v", err)
	}
	if plain == fork || !ids.IsChat(plain) || !ids.IsChat(fork) {
		t.Fatalf("ids %q, %q: want two distinct chat ids", plain, fork)
	}
	var got poseidonv1alpha1.Vessel
	if err := r.K8s.Get(ctx, client.ObjectKey{Namespace: "poseidon", Name: "session-abc"}, &got); err != nil {
		t.Fatalf("get vessel: %v", err)
	}
	for id, wantFork := range map[string]string{plain: "", fork: "@a-1"} {
		if space, thread, ok := ChatSessionThread(&got, id); !ok || space != chatsession.DashboardChatSpace || thread != id {
			t.Errorf("%s registered (%q, %q, %v), want the dashboard thread %q", id, space, thread, ok, id)
		}
		if c, ok := got.Status.Chats[id]; !ok || c.Session != id || c.Fork != wantFork {
			t.Errorf("%s entry = %+v (%v), want pane %q fork %q", id, c, ok, id, wantFork)
		}
		if owner, _ := got.ChatOfSession(id); owner != id {
			t.Errorf("pane %s runs chat %q, want %q", id, owner, id)
		}
	}
	if err := r.RewindChat(ctx, "session-abc", "cht_unknown", ""); !errors.Is(err, ErrNoChat) {
		t.Errorf("RewindChat on an unknown chat = %v, want ErrNoChat", err)
	}
}

// Ending a chat drops its routing and its pane's queued work; a running pod's operator then
// kills the pane, a slept one has none so the entry goes at once. The vessel's own chat and an
// unknown chat are left alone.
func TestEndChat(t *testing.T) {
	const pane = "cht_side"
	for _, tc := range []struct {
		name      string
		phase     poseidonv1alpha1.VesselPhase
		end       string
		wantEnded bool // entry kept with End set
		wantGone  bool // entry deleted
	}{
		{"running pod kills the pane", poseidonv1alpha1.VesselPhaseRunning, pane, true, false},
		{"slept pod drops the entry", poseidonv1alpha1.VesselPhaseSleeping, pane, false, true},
		{"the vessel's own chat stays", poseidonv1alpha1.VesselPhaseRunning, "own", false, false},
		{"an unknown chat is a no-op", poseidonv1alpha1.VesselPhaseRunning, "cht_nope", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := &poseidonv1alpha1.Vessel{
				ObjectMeta: metav1.ObjectMeta{Name: "session-abc", Namespace: "poseidon",
					Annotations: map[string]string{ChatSessionAnnotationPrefix + pane: chatsession.DashboardChatSpace + "|" + pane}},
				Spec: poseidonv1alpha1.VesselSpec{Chat: "own"},
				Status: poseidonv1alpha1.VesselStatus{Phase: tc.phase,
					Chats:            map[string]poseidonv1alpha1.VesselChat{"own": {}, pane: {Session: pane}},
					PendingPrompts:   []poseidonv1alpha1.QueuedPrompt{{Prompt: "mine", SessionKey: pane}, {Prompt: "base"}},
					PendingQuestions: []poseidonv1alpha1.VesselPendingQuestion{{ID: "q", SessionKey: pane}},
					PendingRetitles:  []poseidonv1alpha1.QueuedRetitle{{SessionKey: pane, Digest: "d"}},
				},
			}
			r := newTreeRouter(t, v)
			ctx := context.Background()
			for range 2 { // ending twice is the same as once
				if err := r.EndChat(ctx, "session-abc", tc.end); err != nil {
					t.Fatalf("EndChat: %v", err)
				}
			}
			var got poseidonv1alpha1.Vessel
			if err := r.K8s.Get(ctx, client.ObjectKey{Namespace: "poseidon", Name: "session-abc"}, &got); err != nil {
				t.Fatalf("get vessel: %v", err)
			}
			c, kept := got.Status.Chats[pane]
			ended := tc.wantEnded || tc.wantGone
			if kept == tc.wantGone || c.End != tc.wantEnded {
				t.Errorf("side chat = %+v (kept %v), want ended %v gone %v", c, kept, tc.wantEnded, tc.wantGone)
			}
			if _, ok := got.Status.Chats["own"]; !ok {
				t.Error("the vessel's own chat lost its entry")
			}
			if _, routed := got.Annotations[ChatSessionAnnotationPrefix+pane]; routed == ended {
				t.Errorf("routing annotation kept = %v, want %v", routed, !ended)
			}
			wantPrompts := 2
			if ended {
				wantPrompts = 1
			}
			if len(got.Status.PendingPrompts) != wantPrompts || got.Status.PendingPrompts[len(got.Status.PendingPrompts)-1].Prompt != "base" ||
				(len(got.Status.PendingQuestions) == 0) != ended || (len(got.Status.PendingRetitles) == 0) != ended {
				t.Errorf("queues = %+v / %+v / %+v; want the pane's work dropped = %v and the base pane's kept",
					got.Status.PendingPrompts, got.Status.PendingQuestions, got.Status.PendingRetitles, ended)
			}
		})
	}
}
