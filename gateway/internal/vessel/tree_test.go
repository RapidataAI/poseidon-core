package vessel

import (
	"context"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/agents"
	"github.com/RapidataAI/poseidon-core/gateway/internal/agents/agentstest"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
	"github.com/RapidataAI/poseidon-core/gateway/internal/db/dbtest"
	"github.com/RapidataAI/poseidon-core/gateway/internal/productitems"
	"github.com/RapidataAI/poseidon-core/pkg/k8stest"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// newTreeRouter builds a Router whose fake client has the status subresource
// enabled (roll-up patches status) and a recording key provisioner.
func newTreeRouter(t *testing.T, objs ...client.Object) *Router {
	t.Helper()
	c := k8stest.NewBuilder().
		WithStatusSubresource(&poseidonv1alpha1.Vessel{}).
		WithObjects(objs...).Build()
	return routerOn(t, c)
}

// openTreeStore opens the test Postgres and returns an enabled product-item
// store. Tests that need durable business state (work-state, PRs) skip cleanly
// when POSEIDON_TEST_DATABASE_URL is unset.
func openTreeStore(t *testing.T) *productitems.Store {
	t.Helper()
	database := dbtest.OpenDB(t)
	store := productitems.New(database)
	return store
}

// ownerRow is email's users row in the test database, as a Person.
func ownerRow(t *testing.T, email string) moduleapi.Person {
	t.Helper()
	id, err := chatstore.New(dbtest.OpenDB(t)).EnsureUser(context.Background(), email, email)
	if err != nil {
		t.Fatal(err)
	}
	return moduleapi.Person{ID: id, Email: email, Name: email}
}

func mustWorkState(t *testing.T, s *productitems.Store, name string) string {
	t.Helper()
	ws, err := s.WorkStateByVessel(context.Background(), name)
	if err != nil {
		t.Fatalf("WorkStateByVessel %s: %v", name, err)
	}
	return ws
}

// TestResolveChildAgent covers the triple a child boots on: what each field
// inherits, what a partial pin completes on its own, and the pairs no pod could
// start. It is the whole point of the per-subtask picker — the approving human
// sends one, two or three of the fields, and the rest has to resolve to
// something launchable.
func TestResolveChildAgent(t *testing.T) {
	reg := agents.New()
	agentstest.Declare(t, reg, nil)
	agentstest.DeclareRelay(t, reg)
	const (
		nativeP = poseidonv1alpha1.VesselProvider(moduleapi.NativeProvider)
		relayP  = poseidonv1alpha1.VesselProvider(agentstest.RelayProvider)
		paneH   = poseidonv1alpha1.VesselHarness(agentstest.Harness)
		relayH  = poseidonv1alpha1.VesselHarness(agentstest.RelayHarness)
	)
	parentOn := func(h poseidonv1alpha1.VesselHarness, p poseidonv1alpha1.VesselProvider, model string) *poseidonv1alpha1.Vessel {
		return &poseidonv1alpha1.Vessel{
			ObjectMeta: metav1.ObjectMeta{Name: "root", Namespace: "poseidon"},
			Spec:       poseidonv1alpha1.VesselSpec{Harness: h, Provider: p, Model: model, Chat: "own"},
		}
	}
	switched := parentOn(paneH, nativeP, "pane-large")
	switched.SetModel("own", "pane-small")
	reset := parentOn(paneH, nativeP, "pane-small")
	reset.SetModel("own", "")
	for _, tc := range []struct {
		name    string
		parent  *poseidonv1alpha1.Vessel
		sub     ChildPins
		want    ChildAgent
		wantErr bool
	}{
		{
			name:   "nothing pinned inherits the whole agent",
			parent: parentOn(relayH, relayP, "relay-terra"),
			sub:    ChildPins{},
			want:   ChildAgent{Harness: relayH, Provider: relayP, Model: "relay-terra"},
		},
		{
			name:   "a native parent's model is inherited",
			parent: parentOn(paneH, nativeP, "pane-tiny"),
			sub:    ChildPins{},
			want:   ChildAgent{Harness: paneH, Provider: nativeP, Model: "pane-tiny"},
		},
		{
			name:   "a parent spelled with the native alias inherits like a native one",
			parent: parentOn(paneH, "native", "pane-tiny"),
			sub:    ChildPins{},
			want:   ChildAgent{Harness: paneH, Provider: nativeP, Model: "pane-tiny"},
		},
		{
			name:   "a parent switched mid-chat hands down the model it runs now",
			parent: switched,
			sub:    ChildPins{},
			want:   ChildAgent{Harness: paneH, Provider: nativeP, Model: "pane-small"},
		},
		{
			name:   "a parent reset to the launch default hands down no stale pin",
			parent: reset,
			sub:    ChildPins{},
			want:   ChildAgent{Harness: paneH, Provider: nativeP, Model: ""},
		},
		{
			name:   "a harness alone pulls its own backend and default model",
			parent: parentOn(paneH, "", "pane-large"),
			sub:    ChildPins{Harness: relayH},
			want:   ChildAgent{Harness: relayH, Provider: relayP, Model: agentstest.RelayModel},
		},
		{
			name:   "a model alone implies its family's backend and harness",
			parent: parentOn(paneH, "", "pane-large"),
			sub:    ChildPins{Model: "relay-luna"},
			want:   ChildAgent{Harness: relayH, Provider: relayP, Model: "relay-luna"},
		},
		{
			name:   "a native model moves a relay child back to the native backend",
			parent: parentOn(paneH, relayP, "relay-sol"),
			sub:    ChildPins{Model: "pane-tiny"},
			want:   ChildAgent{Harness: paneH, Provider: nativeP, Model: "pane-tiny"},
		},
		{
			name:   "an OpenRouter model runs under the parent's native harness",
			parent: parentOn(paneH, "", "pane-large"),
			sub:    ChildPins{Model: "openrouter/x-ai/grok-4.6"},
			want:   ChildAgent{Harness: paneH, Provider: nativeP, Model: "openrouter/x-ai/grok-4.6"},
		},
		{
			// The refused cell: the relay harness runs only on its own provider.
			name:    "the relay harness with a native model is refused",
			parent:  parentOn(paneH, "", "pane-large"),
			sub:     ChildPins{Harness: relayH, Model: "pane-large"},
			wantErr: true,
		},
		{
			name:    "the relay harness with a foreign model is refused",
			parent:  parentOn(paneH, "", ""),
			sub:     ChildPins{Harness: relayH, Model: "openrouter/x-ai/grok-4.6"},
			wantErr: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ResolveChildAgent(tc.parent, tc.sub)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("ResolveChildAgent = %+v, want an error", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("ResolveChildAgent: %v", err)
			}
			if got != tc.want {
				t.Fatalf("ResolveChildAgent = %+v, want %+v", got, tc.want)
			}
		})
	}
}

// TestReactivateOnUserPrompt pins the multi-feature-in-one-chat fix: a human
// follow-up (a user-facing source) pulls a finished chat back out of `done` so
// it stays visible for the next feature, while system deliveries and non-done
// states are left untouched. DB-backed like the other work-state tests.
func TestReactivateOnUserPrompt(t *testing.T) {
	store := openTreeStore(t)
	ctx := context.Background()

	const (
		name  = "node-reactivate"
		owner = "reactivate-owner@example.com"
	)
	who := ownerRow(t, owner)
	root := &poseidonv1alpha1.Vessel{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "poseidon"},
		Spec:       poseidonv1alpha1.VesselSpec{OwnerID: who.ID, OwnerEmail: owner},
	}
	r := newTreeRouter(t, root)
	r.Items = store
	if _, err := store.Track(ctx, productitems.TrackInput{VesselName: name, Owner: who}); err != nil {
		t.Fatal(err)
	}

	// A user follow-up on a done chat re-opens it for the next feature.
	r.SetWorkState(ctx, name, moduleapi.WorkDone)
	r.ReactivateOnUserPrompt(ctx, name, "web")
	if ws := mustWorkState(t, store, name); ws != string(moduleapi.WorkBuilding) {
		t.Fatalf("web follow-up on done → %q, want building", ws)
	}

	// A system-originated delivery (a child roll-up, a review re-fire) must NOT
	// bounce a completed feature back to building.
	r.SetWorkState(ctx, name, moduleapi.WorkDone)
	for _, src := range []string{"review", "report-up", "parent", "child", "stakeholder"} {
		r.ReactivateOnUserPrompt(ctx, name, src)
		if ws := mustWorkState(t, store, name); ws != string(moduleapi.WorkDone) {
			t.Fatalf("system source %q reactivated done → %q, want done", src, ws)
		}
	}

	// Only `done` reactivates: a review vessel keeps its open-PR column.
	r.SetWorkState(ctx, name, moduleapi.WorkReview)
	r.ReactivateOnUserPrompt(ctx, name, "web")
	if ws := mustWorkState(t, store, name); ws != string(moduleapi.WorkReview) {
		t.Fatalf("web follow-up on review → %q, want review (unchanged)", ws)
	}
}
