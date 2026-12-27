package vesselbridge

import (
	"context"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/k8stest"
)

// A repinned vessel's chat gets one note naming the new platform, posted only after the marker is
// cleared; a vessel without the marker, or a stale view of one, posts nothing.
func TestRepinNote(t *testing.T) {
	for _, tc := range []struct {
		name   string
		marker string
		stale  bool
		want   []string
	}{
		{"repinned", "reg/poseidon-platform:2026.11.13.1442-f5013f03", false,
			[]string{"ves-a: This chat moved to platform 2026.11.13.1442-f5013f03."}},
		{"not repinned", "", false, nil},
		{"stale view", "reg/poseidon-platform:2026.11.13", true, nil},
	} {
		stored := &poseidonv1alpha1.Vessel{ObjectMeta: metav1.ObjectMeta{Name: "ves-a", Namespace: "s"}}
		if tc.marker != "" {
			stored.Annotations = map[string]string{PlatformRepinnedAnnotation: tc.marker}
		}
		k8s := k8stest.NewClient(stored)
		var seen poseidonv1alpha1.Vessel
		if err := k8s.Get(context.Background(), client.ObjectKeyFromObject(stored), &seen); err != nil {
			t.Fatal(err)
		}
		if tc.stale {
			bumped := seen.DeepCopy()
			bumped.Labels = map[string]string{"touched": "yes"}
			if err := k8s.Update(context.Background(), bumped); err != nil {
				t.Fatal(err)
			}
		}
		var notes []string
		n := &RepinNote{K8s: k8s, Note: func(_ context.Context, vessel, text string) { notes = append(notes, vessel+": "+text) }}
		n.Seen(context.Background(), &seen)
		var after poseidonv1alpha1.Vessel
		_ = k8s.Get(context.Background(), client.ObjectKeyFromObject(stored), &after)
		_, still := after.Annotations[PlatformRepinnedAnnotation]
		if len(notes) != len(tc.want) || (len(notes) > 0 && notes[0] != tc.want[0]) || still != (tc.stale && tc.marker != "") {
			t.Errorf("%s: notes %v, marker left %v", tc.name, notes, still)
		}
	}
}
