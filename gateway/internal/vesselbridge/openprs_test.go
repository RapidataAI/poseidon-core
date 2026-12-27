package vesselbridge

import (
	"context"
	"log/slog"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/k8stest"
	"github.com/RapidataAI/poseidon-core/pkg/vesselspec"
)

func TestOpenPRLabelerSync(t *testing.T) {
	vessel := func(name string, labelled bool) client.Object {
		v := &poseidonv1alpha1.Vessel{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "s"}}
		if labelled {
			v.Labels = map[string]string{vesselspec.OpenPRLabel: "true"}
		}
		return v
	}
	k8s := k8stest.NewBuilder().WithObjects(
		vessel("opens", false), vessel("closed", true), vessel("still-open", true), vessel("idle", false),
	).Build()
	l := &OpenPRLabeler{K8s: k8s, Namespace: "s", Log: slog.Default(), Open: func(context.Context) ([]string, error) {
		return []string{"opens", "still-open", "no-cr"}, nil
	}}

	added, removed, err := l.Sync(context.Background())
	if err != nil || added != 1 || removed != 1 {
		t.Fatalf("Sync() = %d added, %d removed, %v; want 1, 1, nil", added, removed, err)
	}
	for name, want := range map[string]bool{"opens": true, "closed": false, "still-open": true, "idle": false} {
		var v poseidonv1alpha1.Vessel
		if err := k8s.Get(context.Background(), client.ObjectKey{Namespace: "s", Name: name}, &v); err != nil {
			t.Fatal(err)
		}
		if got := v.Labels[vesselspec.OpenPRLabel] == "true"; got != want {
			t.Errorf("%s labelled = %v, want %v", name, got, want)
		}
	}
}
