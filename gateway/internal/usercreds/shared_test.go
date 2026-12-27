package usercreds

import (
	"context"
	"errors"
	"testing"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
)

const testORKey = "sk-or-v1-0123456789abcdef0123456789abcdef"

func TestSharedRoundTrip(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)

	// Absent is a normal state, not an error: it is what every deployment
	// looks like before an admin installs a key.
	st, err := s.SharedStatus(ctx)
	if err != nil {
		t.Fatalf("SharedStatus on empty: %v", err)
	}
	if st["hasOpenRouter"] != false {
		t.Fatal("expected no shared key before one is set")
	}

	if err := s.SetShared(ctx, KindOpenRouter, testORKey, "admin@example.com"); err != nil {
		t.Fatalf("SetShared: %v", err)
	}
	st, err = s.SharedStatus(ctx)
	if err != nil {
		t.Fatalf("SharedStatus: %v", err)
	}
	if st["hasOpenRouter"] != true {
		t.Fatal("expected the shared key to be reported")
	}
	if st["setBy"] != "admin@example.com" {
		t.Fatalf("setBy = %v, want the actor", st["setBy"])
	}
	if st["setAt"] == nil {
		t.Fatal("SetAt should be stamped")
	}
	// The hint must identify the key without carrying it.
	if st["openRouterHint"] != "…cdef" {
		t.Fatalf("hint = %v, want the last 4 chars", st["openRouterHint"])
	}

	if err := s.DeleteShared(ctx, KindOpenRouter); err != nil {
		t.Fatalf("DeleteShared: %v", err)
	}
	if st, _ = s.SharedStatus(ctx); st["hasOpenRouter"] != false {
		t.Fatal("expected the shared key to be gone")
	}
	// Deleting again is a no-op, not an error — the dashboard's Remove button
	// must be safe to double-click.
	if err := s.DeleteShared(ctx, KindOpenRouter); err != nil {
		t.Fatalf("DeleteShared (absent): %v", err)
	}
}

// An unknown kind never lands in the shared Secret, and another provider's key in
// the OpenRouter slot is a 400 rather than a deployment-wide boot failure.
func TestSetSharedRejectsPersonalOnlyKinds(t *testing.T) {
	s := newStore(t)
	for kind, want := range map[string]error{"github": ErrUnknownKind, KindOpenRouter: ErrInvalidToken} {
		err := s.SetShared(context.Background(), kind, "sk-ant-api-xxxxxxxxxxxxxxxxxxxx", "admin@example.com")
		if !errors.Is(err, want) {
			t.Fatalf("SetShared(%s) error = %v, want %v", kind, err, want)
		}
	}
}

func TestAgentKeyRefPrefersPersonalKey(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	if _, ok, err := s.AgentKeyRef(ctx, KindOpenRouter, "user-1"); err != nil || ok {
		t.Fatalf("nothing stored: ok = %v, %v; want none", ok, err)
	}
	if err := s.SetShared(ctx, KindOpenRouter, testORKey, "admin@example.com"); err != nil {
		t.Fatalf("SetShared: %v", err)
	}

	// No personal key: everyone falls back to the shared one.
	ref, ok, err := s.AgentKeyRef(ctx, KindOpenRouter, "user-1")
	if err != nil || !ok || ref.SecretRef != SharedSecretName {
		t.Fatalf("AgentKeyRef = %v, %v, %v; want the shared secret", ref, ok, err)
	}

	// A personal key overrides it, and the ref moves to the user's own Secret
	// so the vessel records whose account pays.
	if err := s.Set(ctx, "user-1", KindOpenRouter, testORKey); err != nil {
		t.Fatalf("Set personal: %v", err)
	}
	ref, ok, err = s.AgentKeyRef(ctx, KindOpenRouter, "user-1")
	if err != nil || !ok || ref.SecretRef != SecretName("user-1") {
		t.Fatalf("AgentKeyRef after personal = %v, %v, %v; want the per-user secret", ref, ok, err)
	}
	if ref.EnvMapping[OpenRouterAPIKeyEnvKey] != OpenRouterAPIKeyEnvKey {
		t.Fatalf("EnvMapping = %v, want the key mounted under its own name", ref.EnvMapping)
	}
}

func TestStatusReportsPersonalOpenRouter(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	if err := s.Set(ctx, "user-1", KindOpenRouter, testORKey); err != nil {
		t.Fatalf("Set: %v", err)
	}
	st, err := s.Status(ctx, "user-1")
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if st["hasOpenRouter"] != true {
		t.Fatal("expected hasOpenRouter")
	}
	if err := s.Delete(ctx, "user-1", KindOpenRouter); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if st, _ = s.Status(ctx, "user-1"); st["hasOpenRouter"] != false {
		t.Fatal("expected the personal key to be gone")
	}
}

func TestMergeCredentialRefMergesSameSecret(t *testing.T) {
	// The per-user Secret is already in the list carrying a module's token, so
	// a personal OpenRouter key must extend that entry rather than add a second
	// one — two refs to the same Secret would drop a mount.
	refs := []poseidonv1alpha1.CredentialRef{
		{SecretRef: "poseidon-credentials"},
		{SecretRef: SecretName("abc"), EnvMapping: map[string]string{"PANE_TOKEN": "PANE_TOKEN"}},
	}
	got := MergeCredentialRef(refs, poseidonv1alpha1.CredentialRef{
		SecretRef:  SecretName("abc"),
		EnvMapping: map[string]string{OpenRouterAPIKeyEnvKey: OpenRouterAPIKeyEnvKey},
	})
	if len(got) != 2 {
		t.Fatalf("len = %d, want the list unchanged in length", len(got))
	}
	m := got[1].EnvMapping
	if m["PANE_TOKEN"] == "" || m[OpenRouterAPIKeyEnvKey] == "" {
		t.Fatalf("EnvMapping = %v, want both keys", m)
	}

	got = MergeCredentialRef(got, poseidonv1alpha1.CredentialRef{
		SecretRef:  SharedSecretName,
		EnvMapping: map[string]string{OpenRouterAPIKeyEnvKey: OpenRouterAPIKeyEnvKey},
	})
	if len(got) != 3 || got[2].SecretRef != SharedSecretName {
		t.Fatalf("got %v, want the shared secret appended", got)
	}
	// An empty ref must not add a mount that would fail the pod's container config.
	if out := MergeCredentialRef(got, poseidonv1alpha1.CredentialRef{}); len(out) != 3 {
		t.Fatalf("empty ref changed the list: %v", out)
	}
}

func TestSharedKind(t *testing.T) {
	s := newStore(t)
	if k, err := s.SharedKind(" OpenRouter "); err != nil || k.Kind != KindOpenRouter {
		t.Fatalf("SharedKind(openrouter) = %q, %v", k.Kind, err)
	}
	if _, err := s.SharedKind("nope"); !errors.Is(err, ErrUnknownKind) {
		t.Fatalf("SharedKind(nope) error = %v, want ErrUnknownKind", err)
	}
}
