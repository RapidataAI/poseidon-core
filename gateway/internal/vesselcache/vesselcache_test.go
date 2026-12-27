package vesselcache

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/k8stest"
)

func TestListReadsTheCacheOnlyForLabelVesselListsInItsNamespace(t *testing.T) {
	vessel := func(ns, name string) *poseidonv1alpha1.Vessel {
		return &poseidonv1alpha1.Vessel{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, Labels: map[string]string{"k": "v"}}}
	}
	pod := func(name string) *corev1.Pod {
		return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "sessions", Name: name}}
	}
	direct := k8stest.NewBuilder().
		WithObjects(vessel("sessions", "direct"), vessel("other", "direct"), pod("direct")).
		WithIndex(&poseidonv1alpha1.Vessel{}, "metadata.name", func(o client.Object) []string { return []string{o.GetName()} }).
		Build()
	cached := k8stest.NewBuilder().
		WithObjects(vessel("sessions", "cached"), vessel("other", "cached"), pod("cached")).Build()
	c := Wrap(direct, cached, "sessions")

	for _, tc := range []struct {
		name string
		list client.ObjectList
		opts []client.ListOption
		want string
	}{
		{"vessels in the namespace", &poseidonv1alpha1.VesselList{}, []client.ListOption{client.InNamespace("sessions")}, "cached"},
		{"vessels by label", &poseidonv1alpha1.VesselList{}, []client.ListOption{client.InNamespace("sessions"), client.MatchingLabels{"k": "v"}}, "cached"},
		{"vessels in another namespace", &poseidonv1alpha1.VesselList{}, []client.ListOption{client.InNamespace("other")}, "direct"},
		{"vessels by field", &poseidonv1alpha1.VesselList{}, []client.ListOption{client.InNamespace("sessions"), client.MatchingFields{"metadata.name": "direct"}}, "direct"},
		{"a page of vessels", &poseidonv1alpha1.VesselList{}, []client.ListOption{client.InNamespace("sessions"), client.Limit(10)}, "direct"},
		{"pods", &corev1.PodList{}, []client.ListOption{client.InNamespace("sessions")}, "direct"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := c.List(context.Background(), tc.list, tc.opts...); err != nil {
				t.Fatal(err)
			}
			var names []string
			switch l := tc.list.(type) {
			case *poseidonv1alpha1.VesselList:
				for _, v := range l.Items {
					names = append(names, v.Name)
				}
			case *corev1.PodList:
				for _, p := range l.Items {
					names = append(names, p.Name)
				}
			}
			if len(names) != 1 || names[0] != tc.want {
				t.Fatalf("listed %v, want [%s]", names, tc.want)
			}
		})
	}

	var got poseidonv1alpha1.Vessel
	if err := c.Get(context.Background(), client.ObjectKey{Namespace: "sessions", Name: "direct"}, &got); err != nil {
		t.Fatalf("a Get must read the API server: %v", err)
	}
}

func TestReaderGetsVesselsFromTheCacheAndMissesFromTheAPIServer(t *testing.T) {
	vessel := func(name, phase string) *poseidonv1alpha1.Vessel {
		v := &poseidonv1alpha1.Vessel{ObjectMeta: metav1.ObjectMeta{Namespace: "sessions", Name: name}}
		v.Status.Phase = poseidonv1alpha1.VesselPhase(phase)
		return v
	}
	direct := k8stest.NewBuilder().WithObjects(vessel("both", "direct"), vessel("new", "direct"),
		&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "sessions", Name: "both"}}).Build()
	cached := k8stest.NewBuilder().WithObjects(vessel("both", "cached")).Build()
	r := Wrap(direct, cached, "sessions").Reader()

	for _, tc := range []struct{ name, want string }{
		{"both", "cached"},
		{"new", "direct"},
	} {
		var got poseidonv1alpha1.Vessel
		if err := r.Get(context.Background(), client.ObjectKey{Namespace: "sessions", Name: tc.name}, &got); err != nil {
			t.Fatalf("Get %s: %v", tc.name, err)
		}
		if string(got.Status.Phase) != tc.want {
			t.Errorf("Get %s read %s, want %s", tc.name, got.Status.Phase, tc.want)
		}
	}
	if err := r.Get(context.Background(), client.ObjectKey{Namespace: "sessions", Name: "both"}, &corev1.Pod{}); err != nil {
		t.Errorf("a pod Get must read the API server: %v", err)
	}
}
