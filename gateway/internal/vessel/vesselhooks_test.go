package vessel

import (
	"context"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/agents/agentstest"
	"github.com/RapidataAI/poseidon-core/gateway/internal/vesselhooks"
	"github.com/RapidataAI/poseidon-core/pkg/chatsession"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// Every vessel the router builds runs the create hooks: a thread, a dashboard chat and an
// outbox intent (a split's children among them) all get the runner when a hook attaches it.
func TestEveryRouterCreatePathRunsTheHooks(t *testing.T) {
	ctx := context.Background()
	for _, attach := range []bool{false, true} {
		parent := &poseidonv1alpha1.Vessel{
			ObjectMeta: metav1.ObjectMeta{Name: "root-h", Namespace: "poseidon"},
			Spec:       poseidonv1alpha1.VesselSpec{OwnerID: person("riley@example.com").ID, OwnerEmail: "riley@example.com"},
		}
		r := newTreeRouter(t, parent)
		give(t, r, person("riley@example.com").ID)
		var seen []string
		hooks := &vesselhooks.Hooks{}
		_ = hooks.OnCreate("runs", func(c *moduleapi.VesselCreate) {
			seen = append(seen, c.Name)
			c.Runner = attach
		})
		r.CreateHooks = hooks

		thread, _, err := r.EnsureForChat(ctx, "session-thread", chatsession.Origin{Source: "example_chat", Key: "rooms/A|threads/B"}, "hi", nil,
			poseidonv1alpha1.VesselAgentModeBuild, person("riley@example.com"))
		if err != nil {
			t.Fatal(err)
		}
		chat, err := r.SpawnCliVessel(ctx, person("riley@example.com"))
		if err != nil {
			t.Fatal(err)
		}
		spec := IntentSpec{OwnerID: person("riley@example.com").ID, OwnerEmail: "riley@example.com", Harness: agentstest.Harness}
		if err := r.ApplySpawn(ctx, "node-h", spec); err != nil {
			t.Fatal(err)
		}
		intent, err := r.VesselByName(ctx, "node-h")
		if err != nil || intent == nil {
			t.Fatalf("intent vessel: %v", err)
		}
		for _, v := range []*poseidonv1alpha1.Vessel{thread, chat, intent} {
			if v.Spec.RunnerEnabled != attach {
				t.Errorf("attach=%v: %s RunnerEnabled = %v", attach, v.Name, v.Spec.RunnerEnabled)
			}
		}
		if len(seen) != 3 {
			t.Errorf("attach=%v: hooks ran for %v, want all three vessels", attach, seen)
		}
	}
}
