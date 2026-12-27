package vessel

import (
	"context"
	"errors"
	"testing"

	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/agents/agentstest"
	"github.com/RapidataAI/poseidon-core/pkg/chatsession"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

func TestApplyCreateIntentIdempotent(t *testing.T) {
	parent := &poseidonv1alpha1.Vessel{ObjectMeta: metav1.ObjectMeta{Name: "session-parent", Namespace: "poseidon"},
		Spec: poseidonv1alpha1.VesselSpec{Snapshot: &poseidonv1alpha1.Snapshot{}}}
	r := newTreeRouter(t, parent)
	ctx := context.Background()
	spec := IntentSpec{
		Prompt: "build it", OwnerID: "u-alice", OwnerEmail: "alice@example.com", OwnerName: "Alice", Harness: agentstest.Harness,
		KeepWarm: true,
		Repos:    []IntentRepo{{URL: "https://github.com/example-org/poseidon.git"}},
	}
	if err := r.ApplySpawn(ctx, "node-x", spec); err != nil {
		t.Fatalf("first create: %v", err)
	}
	var v poseidonv1alpha1.Vessel
	if err := r.K8s.Get(ctx, client.ObjectKey{Namespace: "poseidon", Name: "node-x"}, &v); err != nil {
		t.Fatalf("get created vessel: %v", err)
	}
	if v.Spec.Prompt != "build it" || !v.Spec.KeepWarm {
		t.Fatalf("created vessel spec mismatch: %+v", v.Spec)
	}
	if len(v.Spec.Repos) != 1 {
		t.Fatalf("repos not set: %+v", v.Spec.Repos)
	}
	// The annotation makes the operator run the transcript tailer the dashboard chat reads.
	if got := v.Annotations[chatsession.ChatSpaceAnnotation]; got != chatsession.DashboardChatSpace {
		t.Fatalf("chat-space annotation = %q, want %q", got, chatsession.DashboardChatSpace)
	}

	// Re-applying the same create is a no-op (idempotent on name), not an error.
	if err := r.ApplySpawn(ctx, "node-x", spec); err != nil {
		t.Fatalf("idempotent re-create: %v", err)
	}
}

// TestApplyCreateIntentCarriesAgentSelection guards the model/provider pair on
// the outbox path: a module's spawn picks the agent its build vessel runs on,
// and the choice is worthless if it doesn't survive the intent blob.
func TestApplyCreateIntentCarriesAgentSelection(t *testing.T) {
	r := newTreeRouter(t)
	ctx := context.Background()
	spec := IntentSpec{
		OwnerID: "u-alice", OwnerEmail: "alice@example.com",
		Model:    "relay-sol",
		Provider: agentstest.RelayProvider,
		Harness:  agentstest.RelayHarness,
	}
	if err := r.ApplySpawn(ctx, "node-agent", spec); err != nil {
		t.Fatalf("create: %v", err)
	}
	var v poseidonv1alpha1.Vessel
	if err := r.K8s.Get(ctx, client.ObjectKey{Namespace: "poseidon", Name: "node-agent"}, &v); err != nil {
		t.Fatalf("get: %v", err)
	}
	if v.Spec.Model != "relay-sol" || v.Spec.Provider != agentstest.RelayProvider {
		t.Fatalf("agent selection not applied: model=%q provider=%q", v.Spec.Model, v.Spec.Provider)
	}
	if v.Spec.Harness != agentstest.RelayHarness {
		t.Fatalf("harness not applied: %q", v.Spec.Harness)
	}

	// An unset provider stays unset: the CRD's own default applies, so every pre-picker caller
	// keeps spawning exactly what it spawned before.
	if err := r.ApplySpawn(ctx, "node-agent-default", IntentSpec{OwnerID: "u-alice", OwnerEmail: "alice@example.com", Harness: agentstest.Harness}); err != nil {
		t.Fatalf("create default: %v", err)
	}
	var d poseidonv1alpha1.Vessel
	if err := r.K8s.Get(ctx, client.ObjectKey{Namespace: "poseidon", Name: "node-agent-default"}, &d); err != nil {
		t.Fatalf("get default: %v", err)
	}
	if d.Spec.Provider != "" {
		t.Fatalf("provider defaulted to %q, want empty", d.Spec.Provider)
	}
}

// The spawning surface resolved the refs; one Secret named by several of them mounts once with
// every mapping merged, after the shared bundle, never as a bare envFrom of the whole Secret.
func TestApplyCreateIntentMergesResolvedCredentialRefs(t *testing.T) {
	r := newTreeRouter(t)
	r.CredentialRefs = []poseidonv1alpha1.CredentialRef{{SecretRef: "poseidon-credentials"}, {SecretRef: "poseidon-db-credentials"}}
	ctx := context.Background()
	spec := IntentSpec{
		OwnerID: "u-bob", OwnerEmail: "bob@example.com",
		Harness: agentstest.RelayHarness,
		CredentialRefs: []IntentCredentialRef{
			{SecretRef: "user-bob", EnvMapping: map[string]string{agentstest.TokenKey: agentstest.TokenEnv}},
			{SecretRef: "user-bob", EnvMapping: map[string]string{"OPENROUTER_API_KEY": "OPENROUTER_API_KEY"}},
		},
	}
	if err := r.ApplySpawn(ctx, "node-creds", spec); err != nil {
		t.Fatalf("create: %v", err)
	}
	var v poseidonv1alpha1.Vessel
	if err := r.K8s.Get(ctx, client.ObjectKey{Namespace: "poseidon", Name: "node-creds"}, &v); err != nil {
		t.Fatalf("get: %v", err)
	}
	refs := v.Spec.CredentialRefs
	if len(refs) != 3 || refs[0].SecretRef != "poseidon-credentials" || refs[1].SecretRef != "poseidon-db-credentials" ||
		refs[2].SecretRef != "user-bob" {
		t.Fatalf("want the shared bundle in order, then the user Secret once; got %+v", refs)
	}
	if m := refs[2].EnvMapping; len(m) != 2 || m[agentstest.TokenKey] == "" || m["OPENROUTER_API_KEY"] == "" {
		t.Fatalf("user Secret mounts %+v, want both resolved mappings and nothing else", m)
	}
}

// A selection whose module went off after the intent was queued is refused, and no Vessel is created.
func TestApplyCreateIntentRefusesASwitchedOffModule(t *testing.T) {
	r := newTreeRouter(t)
	r.Agents = declareOffPane(t)
	ctx := context.Background()
	spec := IntentSpec{OwnerID: "u-carol", OwnerEmail: "carol@example.com", Harness: agentstest.Harness}
	err := r.ApplySpawn(ctx, "node-off", spec)
	if se, ok := errors.AsType[*moduleapi.SpawnError](err); !ok || se.Code != "module_disabled" {
		t.Fatalf("err = %v, want module_disabled", err)
	}
	var v poseidonv1alpha1.Vessel
	if err := r.K8s.Get(ctx, client.ObjectKey{Namespace: "poseidon", Name: "node-off"}, &v); !kerrors.IsNotFound(err) {
		t.Fatalf("refused intent must not create a vessel; get err = %v", err)
	}
}

// A profiled vessel mounts the refs its spawn resolved, never the shared bundle.
func TestApplyCreateIntentProfileMountsOnlyItsResolvedRefs(t *testing.T) {
	r := newTreeRouter(t)
	r.CredentialRefs = []poseidonv1alpha1.CredentialRef{{SecretRef: "poseidon-credentials"}}
	r.Profile = func(name string) (moduleapi.Profile, bool) { return moduleapi.Profile{Name: name, Web: true}, true }
	ctx := context.Background()
	spec := IntentSpec{OwnerID: "u-alice", OwnerEmail: "alice@example.com", Harness: agentstest.Harness, Profile: "research-readonly",
		CredentialRefs: []IntentCredentialRef{{SecretRef: "user-alice", EnvMapping: map[string]string{agentstest.TokenKey: agentstest.TokenEnv}}}}
	if err := r.ApplySpawn(ctx, "node-profiled", spec); err != nil {
		t.Fatalf("create: %v", err)
	}
	var v poseidonv1alpha1.Vessel
	if err := r.K8s.Get(ctx, client.ObjectKey{Namespace: "poseidon", Name: "node-profiled"}, &v); err != nil {
		t.Fatalf("get: %v", err)
	}
	if v.Spec.Profile != spec.Profile || v.Spec.RunnerEnabled || v.Spec.Snapshot == nil {
		t.Fatalf("spec = %+v", v.Spec)
	}
	if p := v.Spec.Snapshot.Profile; p == nil || p.Name != spec.Profile || !p.Web {
		t.Fatalf("snapshot profile = %+v", p)
	}
	if refs := v.Spec.CredentialRefs; len(refs) != 1 || refs[0].SecretRef != "user-alice" {
		t.Fatalf("a profiled vessel mounts %+v, want only its resolved ref", refs)
	}
}
