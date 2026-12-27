package github

import (
	"context"
	"log/slog"
	"maps"
	"slices"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/k8stest"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi/moduletest"
	"github.com/RapidataAI/poseidon-core/pkg/vesselspec"
)

type recordedRenewals struct{ keys []string }

func (r *recordedRenewals) Renew(_ context.Context, key, _ string) (time.Time, error) {
	r.keys = append(r.keys, key)
	return time.Now().Add(time.Hour), nil
}

// The renewer renews only running vessels with an owner who may still act, each once until it is due.
func TestRenewDueVessels(t *testing.T) {
	vessel := func(name string, phase poseidonv1alpha1.VesselPhase, owner string, annotations map[string]string) *poseidonv1alpha1.Vessel {
		return &poseidonv1alpha1.Vessel{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "sessions", Annotations: annotations},
			Spec:       poseidonv1alpha1.VesselSpec{OwnerID: owner},
			Status:     poseidonv1alpha1.VesselStatus{Phase: phase},
		}
	}
	cluster := &moduletest.Cluster{Sessions: "sessions", K8s: k8stest.NewClient(
		vessel("ves-running", poseidonv1alpha1.VesselPhaseRunning, "u1", nil),
		vessel("ves-asleep", poseidonv1alpha1.VesselPhaseSleeping, "u1", nil),
		vessel("ves-ownerless", poseidonv1alpha1.VesselPhaseRunning, "", nil),
		vessel("ves-reassigned", poseidonv1alpha1.VesselPhaseRunning, "u2",
			map[string]string{vesselspec.NeedsOwnerCredentialAnnotation: "true"}),
	)}
	rec := &recordedRenewals{}
	due := map[string]time.Time{"ves-gone": time.Now().Add(-time.Minute)}
	for _, round := range []string{"first", "before due"} {
		renewDueVessels(context.Background(), rec, cluster, due, time.Now(), slog.Default())
		if !slices.Equal(rec.keys, []string{"ves-running"}) || !slices.Equal(slices.Sorted(maps.Keys(due)), []string{"ves-running"}) {
			t.Fatalf("%s round: renewed %v, tracking %v; want ves-running only", round, rec.keys, due)
		}
	}
}
