package vesselbridge

import (
	"context"
	"log/slog"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/k8stest"
)

// A sleeping vessel's event runs the stop hooks unless the store already holds a newer vessel,
// which a slow boot replay reaches after the vessel woke.
func TestWatcherStopsOnlyCurrentSnapshots(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name  string
		event poseidonv1alpha1.VesselPhase
		woke  bool // the store moved on to Running after the event
		store bool
		want  int
	}{
		{"sleeping, current", poseidonv1alpha1.VesselPhaseSleeping, false, true, 1},
		{"failed, current", poseidonv1alpha1.VesselPhaseFailed, false, true, 1},
		{"sleeping, woke since", poseidonv1alpha1.VesselPhaseSleeping, true, true, 0},
		{"running", poseidonv1alpha1.VesselPhaseRunning, false, true, 0},
		{"no store", poseidonv1alpha1.VesselPhaseSleeping, false, false, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stored := &poseidonv1alpha1.Vessel{ObjectMeta: metav1.ObjectMeta{Name: "ves-a", Namespace: "s"}}
			stored.Status.Phase = tc.event
			k8s := k8stest.NewBuilder(stored).WithStatusSubresource(stored).Build()
			var event poseidonv1alpha1.Vessel
			if err := k8s.Get(ctx, client.ObjectKeyFromObject(stored), &event); err != nil {
				t.Fatal(err)
			}
			if tc.woke {
				cur := event.DeepCopy()
				cur.Status.Phase = poseidonv1alpha1.VesselPhaseRunning
				if err := k8s.Status().Update(ctx, cur); err != nil {
					t.Fatal(err)
				}
			}
			stops := 0
			w := NewWatcher(slog.New(slog.DiscardHandler))
			w.Stopped = func(context.Context, string) { stops++ }
			if tc.store {
				w.latest = k8s
			}
			w.seen(ctx, &event)
			if stops != tc.want {
				t.Fatalf("stop hooks ran %d times, want %d", stops, tc.want)
			}
		})
	}
}
