package vessel

import (
	"context"
	"errors"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
)

func sleepingVessel(name string) *poseidonv1alpha1.Vessel {
	return &poseidonv1alpha1.Vessel{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "poseidon"},
		Spec:       poseidonv1alpha1.VesselSpec{Chat: "own"},
		Status: poseidonv1alpha1.VesselStatus{Phase: poseidonv1alpha1.VesselPhaseSleeping,
			Chats: map[string]poseidonv1alpha1.VesselChat{"cht_a": {Session: "chat-a"}}},
	}
}

func TestEnqueuePrompt_AppendsAndWakes(t *testing.T) {
	r := newTreeRouter(t, sleepingVessel("cli-x"))

	if err := r.EnqueuePrompt(context.Background(), "cli-x", "first", "chat"); err != nil {
		t.Fatalf("enqueue first: %v", err)
	}
	if err := r.EnqueuePrompt(context.Background(), "cli-x", "second", "review"); err != nil {
		t.Fatalf("enqueue second: %v", err)
	}
	if err := r.EnqueueChatPrompt(context.Background(), "cli-x", "cht_a", "third", "chat", nil); err != nil {
		t.Fatalf("enqueue for a chat: %v", err)
	}
	if err := r.EnqueueChatPrompt(context.Background(), "cli-x", "cht_gone", "lost", "chat", nil); !errors.Is(err, ErrNoChat) {
		t.Fatalf("enqueue for an unknown chat = %v, want ErrNoChat", err)
	}

	var v poseidonv1alpha1.Vessel
	if err := r.K8s.Get(context.Background(), client.ObjectKey{Namespace: "poseidon", Name: "cli-x"}, &v); err != nil {
		t.Fatalf("get: %v", err)
	}
	if len(v.Status.PendingPrompts) != 3 {
		t.Fatalf("PendingPrompts = %d, want 3: %+v", len(v.Status.PendingPrompts), v.Status.PendingPrompts)
	}
	// Order is preserved so the agent reads them as they arrived.
	if v.Status.PendingPrompts[0].Prompt != "first" || v.Status.PendingPrompts[1].Prompt != "second" {
		t.Fatalf("order wrong: %+v", v.Status.PendingPrompts)
	}
	if v.Status.PendingPrompts[0].Source != "chat" || v.Status.PendingPrompts[1].Source != "review" {
		t.Fatalf("source not recorded: %+v", v.Status.PendingPrompts)
	}
	if v.Status.PendingPrompts[0].ID == "" || v.Status.PendingPrompts[0].ID == v.Status.PendingPrompts[1].ID {
		t.Fatalf("ids should be unique and non-empty: %+v", v.Status.PendingPrompts)
	}
	// Enqueue must wake a slept pod by stamping LastActivityTime.
	if v.Status.LastActivityTime == nil {
		t.Fatal("LastActivityTime not stamped — operator won't wake the pod")
	}
	// Plain EnqueuePrompt targets the vessel's own chat on the base pane; a chat id targets its pane.
	if p0, p2 := v.Status.PendingPrompts[0].SessionKey, v.Status.PendingPrompts[2].SessionKey; p0 != "" || p2 != "chat-a" {
		t.Fatalf("panes = %q, %q; want \"\" and chat-a", p0, p2)
	}
}

// SetChatModel records a per-chat model override, storing an empty model as an
// explicit reset (never dropping it) and not waking the pod — the change applies
// on the chat's next prompt. An unknown chat is refused.
func TestSetChatModel(t *testing.T) {
	r := newTreeRouter(t, sleepingVessel("cli-x"))
	ctx := context.Background()

	if err := r.SetChatModel(ctx, "cli-x", "cht_a", "pane-large"); err != nil {
		t.Fatalf("set chat model: %v", err)
	}
	if err := r.SetChatModel(ctx, "cli-x", "own", ""); err != nil {
		t.Fatalf("set own chat's model: %v", err)
	}
	if err := r.SetChatModel(ctx, "cli-x", "cht_gone", "pane-large"); !errors.Is(err, ErrNoChat) {
		t.Fatalf("set an unknown chat's model = %v, want ErrNoChat", err)
	}

	var v poseidonv1alpha1.Vessel
	if err := r.K8s.Get(ctx, client.ObjectKey{Namespace: "poseidon", Name: "cli-x"}, &v); err != nil {
		t.Fatalf("get: %v", err)
	}
	if got := v.ChatModel("cht_a"); got != "pane-large" {
		t.Fatalf("cht_a's model = %q, want pane-large", got)
	}
	// The reset is stored (not absent) so the operator can tell reset-to-default
	// apart from an untouched chat.
	if m := v.Status.Chats["own"].Model; m == nil || *m != "" {
		t.Fatalf("own chat's model = %v, want an explicit empty override", m)
	}
	// A model change does NOT stamp LastActivityTime — it must not wake a slept pod
	// on its own (the next prompt does).
	if v.Status.LastActivityTime != nil {
		t.Fatal("SetChatModel must not wake the pod")
	}
}

// A retitle rides its own list, never the prompt queue, keeps only the newest
// digest per conversation, and wakes a slept pod to run.
func TestRetitleChat_KeepsNewestPerChatAndWakes(t *testing.T) {
	r := newTreeRouter(t, sleepingVessel("cli-x"))
	ctx := context.Background()
	for _, q := range []struct{ chat, digest string }{{"own", "old"}, {"cht_a", "lounge"}, {"own", "new"}} {
		if err := r.RetitleChat(ctx, "cli-x", q.chat, q.digest); err != nil {
			t.Fatalf("retitle %q: %v", q.chat, err)
		}
	}

	var v poseidonv1alpha1.Vessel
	if err := r.K8s.Get(ctx, client.ObjectKey{Namespace: "poseidon", Name: "cli-x"}, &v); err != nil {
		t.Fatalf("get: %v", err)
	}
	got := v.Status.PendingRetitles
	if len(got) != 2 || got[0].SessionKey != "chat-a" || got[0].Digest != "lounge" ||
		got[1].SessionKey != "" || got[1].Digest != "new" {
		t.Fatalf("PendingRetitles = %+v, want cht_a's and the own chat's newest", got)
	}
	if len(v.Status.PendingPrompts) != 0 {
		t.Fatalf("PendingPrompts = %+v, want none", v.Status.PendingPrompts)
	}
	if v.Status.LastActivityTime == nil {
		t.Fatal("LastActivityTime not stamped — operator won't wake the pod")
	}
}
