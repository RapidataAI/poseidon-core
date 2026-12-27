package secretvault

import (
	"context"
	"errors"
	"reflect"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/RapidataAI/poseidon-core/pkg/k8stest"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

const ana = "5f0c2b8e-1d34-4a7e-9b2a-6c1e0f3d8a11"

func k8s(t *testing.T, objs ...client.Object) client.Client {
	t.Helper()
	return k8stest.NewClient(objs...)
}

func secret(name string, labels map[string]string, data map[string][]byte) *corev1.Secret {
	return &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "gw", Labels: labels}, Data: data}
}

// One module's entries are labelled with it and their person, read back, replaced only from a
// fresh read, and never visible to another module's vault.
func TestVaultIsScopedToItsModule(t *testing.T) {
	ctx := context.Background()
	c := k8s(t)
	a, b := Vault{K8s: c, Namespace: "gw", Scope: "alpha"}, Vault{K8s: c, Namespace: "gw", Scope: "beta"}
	if err := a.Put(ctx, moduleapi.VaultEntry{Kind: "slack", UserID: ana, Data: map[string][]byte{"k": []byte("1")}}); err != nil {
		t.Fatal(err)
	}
	var sec corev1.Secret
	if err := c.Get(ctx, client.ObjectKey{Namespace: "gw", Name: Name("slack", ana)}, &sec); err != nil {
		t.Fatal(err)
	}
	if sec.Labels[LabelModule] != "alpha" || sec.Labels[LabelCredential] != "slack" || sec.Labels[LabelManagedBy] != "gateway" ||
		sec.Labels[LabelUserID] != ana {
		t.Fatalf("labels = %v", sec.Labels)
	}
	e, ok, err := a.Get(ctx, "slack", ana)
	if err != nil || !ok || string(e.Data["k"]) != "1" || e.Version == "" || e.UserID != ana {
		t.Fatalf("Get = %+v %v %v", e, ok, err)
	}
	if _, _, err := b.Get(ctx, "slack", ana); !errors.Is(err, moduleapi.ErrVaultForeign) {
		t.Fatalf("another module read the entry: %v", err)
	}
	if err := b.Delete(ctx, "slack", ana); !errors.Is(err, moduleapi.ErrVaultForeign) {
		t.Fatalf("another module deleted the entry: %v", err)
	}
	if err := a.Put(ctx, moduleapi.VaultEntry{Kind: "slack", UserID: ana}); !errors.Is(err, moduleapi.ErrVaultConflict) {
		t.Fatalf("a create over an existing entry = %v, want ErrVaultConflict", err)
	}
	e.Data = map[string][]byte{"k": []byte("2")}
	if err := a.Put(ctx, e); err != nil {
		t.Fatal(err)
	}
	if err := a.Put(ctx, e); !errors.Is(err, moduleapi.ErrVaultConflict) {
		t.Fatalf("a replace from a stale read = %v, want ErrVaultConflict", err)
	}
	if err := a.Delete(ctx, "slack", ana); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := a.Get(ctx, "slack", ana); ok || err != nil {
		t.Fatalf("after Delete: ok=%v err=%v", ok, err)
	}
	if err := a.Delete(ctx, "slack", ana); err != nil {
		t.Fatalf("deleting nothing = %v", err)
	}
}

// Core's Secrets never carry the credential label, so no kind reaches one, even a kind that lands
// on its name; an entry labelled for another person or no module is foreign too.
func TestVaultRefusesWhatItDidNotWrite(t *testing.T) {
	ctx := context.Background()
	env := secret(Name("env-user", ana), map[string]string{LabelManagedBy: "gateway"}, map[string][]byte{"X": []byte("x")})
	unscoped := secret(Name("example", ana), map[string]string{LabelManagedBy: "gateway", LabelCredential: "example", LabelUserID: ana},
		map[string][]byte{"access-token": []byte("a")})
	someoneElse := secret(Name("notion", ana), map[string]string{LabelManagedBy: "gateway", LabelCredential: "notion",
		LabelModule: "mcp", LabelUserID: "another-user"}, map[string][]byte{"access-token": []byte("b")})
	c := k8s(t, env, unscoped, someoneElse)
	mcp := Vault{K8s: c, Namespace: "gw", Scope: "mcp"}

	if _, _, err := mcp.Get(ctx, "env-user", ana); !errors.Is(err, moduleapi.ErrVaultForeign) {
		t.Errorf("read core's env Secret: %v", err)
	}
	if err := mcp.Put(ctx, moduleapi.VaultEntry{Kind: "env-user", UserID: ana, Version: "1"}); !errors.Is(err, moduleapi.ErrVaultForeign) {
		t.Errorf("replaced core's env Secret: %v", err)
	}
	if err := mcp.Delete(ctx, "env-user", ana); !errors.Is(err, moduleapi.ErrVaultForeign) {
		t.Errorf("deleted core's env Secret: %v", err)
	}
	for _, kind := range []string{"example", "notion"} {
		if _, _, err := mcp.Get(ctx, kind, ana); !errors.Is(err, moduleapi.ErrVaultForeign) {
			t.Errorf("%s: read an entry the vault did not write for ana: %v", kind, err)
		}
	}
	var got corev1.Secret
	if err := c.Get(ctx, client.ObjectKeyFromObject(env), &got); err != nil || string(got.Data["X"]) != "x" {
		t.Errorf("core's env Secret changed: %v %v", got.Data, err)
	}
	if _, ok, err := mcp.Get(ctx, "a_b", ana); ok || err != nil {
		t.Errorf("a kind no Secret name can hold = %v %v, want absent", ok, err)
	}
	if err := mcp.Put(ctx, moduleapi.VaultEntry{Kind: "a_b", UserID: ana}); err == nil {
		t.Error("stored a kind no Secret name can hold")
	}
}

func TestScopedVaultHidesExportedK8sClient(t *testing.T) {
	c := k8s(t)
	v := (Vault{K8s: c, Namespace: "gw", Scope: "alpha"}).Scoped()
	if reflect.ValueOf(v).FieldByName("K8s").IsValid() {
		t.Fatal("Scoped() must not expose exported K8s field")
	}
	if err := v.Put(context.Background(), moduleapi.VaultEntry{Kind: "slack", UserID: ana, Data: map[string][]byte{"k": []byte("1")}}); err != nil {
		t.Fatal(err)
	}
	e, ok, err := v.Get(context.Background(), "slack", ana)
	if err != nil || !ok || string(e.Data["k"]) != "1" {
		t.Fatalf("Get = %+v %v %v", e, ok, err)
	}
}

// The github module keeps its workload tokens under ghtok kinds, keyed by ids no label value can
// hold as they are (devenv/<name>); core writes none of them, so the vault must store and read them back.
func TestVaultAllowsGithubTokenKinds(t *testing.T) {
	ctx := context.Background()
	c := k8s(t)
	v := Vault{K8s: c, Namespace: "gw", Scope: "github"}
	for _, kind := range []string{"ghtok", "ghtok-owner", "ghtok-owner-gen"} {
		for _, id := range []string{"u-ana", "devenv/pr1633-videos"} {
			if err := v.Put(ctx, moduleapi.VaultEntry{Kind: kind, UserID: id, Data: map[string][]byte{"k": []byte(kind)}}); err != nil {
				t.Fatalf("Put %s %s = %v", kind, id, err)
			}
			e, ok, err := v.Get(ctx, kind, id)
			if err != nil || !ok || string(e.Data["k"]) != kind || e.UserID != id {
				t.Fatalf("Get %s %s = %+v %v %v", kind, id, e, ok, err)
			}
			var sec corev1.Secret
			if err := c.Get(ctx, client.ObjectKey{Namespace: "gw", Name: Name(kind, id)}, &sec); err != nil {
				t.Fatal(err)
			}
			if errs := validation.IsValidLabelValue(sec.Labels[LabelUserID]); len(errs) > 0 {
				t.Fatalf("%s %s: user label %q: %v", kind, id, sec.Labels[LabelUserID], errs)
			}
		}
	}
}
