package controller

import (
	"context"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/k8stest"
)

func TestFleetObserverCountsEveryNamespace(t *testing.T) {
	c := k8stest.NewBuilder().WithObjects(
		&poseidonv1alpha1.Vessel{ObjectMeta: metav1.ObjectMeta{Namespace: "poseidon", Name: "session-old"},
			Status: poseidonv1alpha1.VesselStatus{Phase: poseidonv1alpha1.VesselPhaseSleeping}},
		&poseidonv1alpha1.Vessel{ObjectMeta: metav1.ObjectMeta{Namespace: "poseidon-sessions", Name: "session-new"},
			Status: poseidonv1alpha1.VesselStatus{Phase: poseidonv1alpha1.VesselPhaseSleeping}},
		&poseidonv1alpha1.Vessel{ObjectMeta: metav1.ObjectMeta{Namespace: "elsewhere", Name: "session-other"},
			Status: poseidonv1alpha1.VesselStatus{Phase: poseidonv1alpha1.VesselPhaseSleeping}},
	).Build()
	f := &FleetObserver{Reader: c, Namespaces: []string{"poseidon-sessions", "poseidon"}}
	counts, err := f.VesselCounts(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var total int64
	for _, vc := range counts {
		total += vc.N
	}
	if total != 2 {
		t.Fatalf("counted %d vessels, want 2 (both observed namespaces, not the third)", total)
	}
}
