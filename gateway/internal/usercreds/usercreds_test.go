package usercreds

import (
	"context"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/RapidataAI/poseidon-core/pkg/k8stest"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/openrouterapi"
)

const (
	KindOpenRouter         = openrouterapi.KeyKind
	OpenRouterAPIKeyEnvKey = openrouterapi.KeyEnv
)

func newStore(t *testing.T, objs ...client.Object) *Store {
	t.Helper()
	b := k8stest.NewBuilder()
	if len(objs) > 0 {
		b = b.WithObjects(objs...)
	}
	return NewStore(b.Build(), "poseidon").WithKinds(openrouterapi.CredentialKind)
}

func TestSecretNameDeterministicAndDNSSafe(t *testing.T) {
	got1 := SecretName("user-abc")
	got2 := SecretName("user-abc")
	if got1 != got2 {
		t.Fatalf("SecretName is not deterministic: %q vs %q", got1, got2)
	}
	if !strings.HasPrefix(got1, SecretNamePrefix) {
		t.Fatalf("SecretName missing prefix: %q", got1)
	}
	for _, r := range got1 {
		ok := (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-'
		if !ok {
			t.Fatalf("SecretName contains invalid char %q: %q", r, got1)
		}
	}
	if len(got1) > 63 {
		t.Fatalf("SecretName longer than 63 chars: %q", got1)
	}
	if SecretName("user-abc") == SecretName("user-xyz") {
		t.Fatalf("SecretName collision across different subjects")
	}
	for _, sub := range []string{
		"auth0|507f1f77bcf86cd799439011",
		"riley@example.com",
		"ÜserÜnicode",
		"with spaces and / slashes",
		"",
	} {
		name := SecretName(sub)
		if !strings.HasPrefix(name, SecretNamePrefix) {
			t.Fatalf("SecretName(%q) bad prefix: %q", sub, name)
		}
	}
}

func TestValidateToken(t *testing.T) {
	cases := []struct {
		name    string
		kind    moduleapi.CredentialKind
		token   string
		wantErr bool
	}{
		{"openrouter key", openrouterapi.CredentialKind, testORKey, false},
		{"empty", openrouterapi.CredentialKind, "", true},
		{"whitespace inside", openrouterapi.CredentialKind, "sk-or-v1-" + strings.Repeat("a", 20) + " tail", true},
		{"trims outer whitespace", openrouterapi.CredentialKind, "  " + testORKey + "  ", false},
		{"too long", openrouterapi.CredentialKind, "sk-or-v1-" + strings.Repeat("a", MaxTokenLen+10), true},
		{"another provider's key in the openrouter slot", openrouterapi.CredentialKind, "sk-ant-api-xxxxxxxxxxxxxxxxxxxx", true},
		{"github pat in the openrouter slot", openrouterapi.CredentialKind, "ghp_xxxxxxxxxxxxxxxxxxxxxxxxxxxx", true},
		{"openrouter too short", openrouterapi.CredentialKind, "sk-or-v1", true},
		{"a kind with no prefix takes any key", moduleapi.CredentialKind{Kind: "any"}, "ghp_" + strings.Repeat("g", 36), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateToken(tc.kind, tc.token)
			if tc.wantErr && err == nil {
				t.Fatalf("expected error, got nil")
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}

// Set and Delete touch only their own kind's key, and Delete removes a Secret it leaves empty.
func TestSetAndDeleteKeepOtherKeys(t *testing.T) {
	store := newStore(t)
	ctx := context.Background()
	const sub, alone = "auth0|abc123", "auth0|alone"
	secretData := func(sub string) map[string][]byte {
		var got corev1.Secret
		err := store.k8s.Get(ctx, client.ObjectKey{Namespace: "poseidon", Name: SecretName(sub)}, &got)
		if err != nil && !kerrors.IsNotFound(err) {
			t.Fatal(err)
		}
		return got.Data
	}
	if err := store.ModuleKeys("example-").Mutate(ctx, sub, func(m map[string][]byte) error {
		m["example-a"] = []byte("1")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{sub, alone} {
		if err := store.Set(ctx, s, KindOpenRouter, testORKey); err != nil {
			t.Fatalf("Set: %v", err)
		}
	}
	if d := secretData(sub); string(d[OpenRouterAPIKeyEnvKey]) != testORKey || string(d["example-a"]) != "1" {
		t.Fatalf("after Set: %v, want both keys", d)
	}
	for range 2 {
		if err := store.Delete(ctx, sub, KindOpenRouter); err != nil {
			t.Fatalf("Delete: %v", err)
		}
	}
	if d := secretData(sub); len(d) != 1 || string(d["example-a"]) != "1" {
		t.Fatalf("after Delete: %v, want the module's key alone", d)
	}
	if err := store.Delete(ctx, alone, KindOpenRouter); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if d := secretData(alone); d != nil {
		t.Fatalf("after deleting the last key: %v, want the Secret gone", d)
	}
}

func TestStatusTreatsEmptyKeysAsMissing(t *testing.T) {
	sub := "auth0|abc"
	rogue := &corev1.Secret{}
	rogue.Name = SecretName(sub)
	rogue.Namespace = "poseidon"
	rogue.Labels = map[string]string{LabelManagedBy: ManagedByGateway, LabelUserID: sub}
	rogue.Data = map[string][]byte{OpenRouterAPIKeyEnvKey: {}, "SOME_OTHER_KEY": []byte("x")}

	k := k8stest.NewClient(rogue)
	store := NewStore(k, "poseidon").WithKinds(openrouterapi.CredentialKind)
	st, err := store.Status(context.Background(), sub)
	if err != nil {
		t.Fatalf("Status err: %v", err)
	}
	if st["hasOpenRouter"] != false {
		t.Fatalf("expected all false: %+v", st)
	}
}
