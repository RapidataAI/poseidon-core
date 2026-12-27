package authz

import (
	"context"
	"testing"

	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/RapidataAI/poseidon-core/api/v1alpha1"
)

// The leader marks each role and binding Ready or not, with the deny code as the reason.
func TestWriteStatus(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	good := role("data-ops", v1alpha1.RoleRule{Permissions: []string{"write-runs.use"}})
	bad := role("typo", v1alpha1.RoleRule{Permissions: []string{"write-run.use"}})
	b := binding("ghost", "typo", group("g"))
	for _, o := range []client.Object{&good, &bad, &b} {
		o.SetNamespace("poseidon")
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(&good, &bad, &b).
		WithStatusSubresource(&v1alpha1.PoseidonRole{}, &v1alpha1.PoseidonRoleBinding{}).Build()
	ctx := context.Background()
	p := Compile(testCatalog(t), nil, []v1alpha1.PoseidonRole{good, bad}, []v1alpha1.PoseidonRoleBinding{b})
	if err := WriteStatus(ctx, c, "poseidon", p); err != nil {
		t.Fatal(err)
	}
	read := func(name string) string {
		var r v1alpha1.PoseidonRole
		if err := c.Get(ctx, client.ObjectKey{Namespace: "poseidon", Name: name}, &r); err != nil {
			t.Fatal(err)
		}
		return meta.FindStatusCondition(r.Status.Conditions, ConditionReady).Reason
	}
	var gb v1alpha1.PoseidonRoleBinding
	if err := c.Get(ctx, client.ObjectKey{Namespace: "poseidon", Name: "ghost"}, &gb); err != nil {
		t.Fatal(err)
	}
	got := map[string]string{"data-ops": read("data-ops"), "typo": read("typo"),
		"ghost": meta.FindStatusCondition(gb.Status.Conditions, ConditionReady).Reason}
	want := map[string]string{"data-ops": "Valid", "typo": CodeUnknownPermission, "ghost": CodeRoleNotFound}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s Ready reason = %q, want %q", k, got[k], v)
		}
	}
}
