package controller

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/k8stest"
	"github.com/RapidataAI/poseidon-core/pkg/vesselspec"
)

func boundPVC(name, class, request, capacity string) *corev1.PersistentVolumeClaim {
	pvc := &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "poseidon"},
		Spec: corev1.PersistentVolumeClaimSpec{
			StorageClassName: &class,
			Resources: corev1.VolumeResourceRequirements{
				Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse(request)},
			},
		},
		Status: corev1.PersistentVolumeClaimStatus{Phase: corev1.ClaimBound},
	}
	if capacity != "" {
		pvc.Status.Capacity = corev1.ResourceList{corev1.ResourceStorage: resource.MustParse(capacity)}
	}
	return pvc
}

func plainCliVessel(name string) *poseidonv1alpha1.Vessel {
	return &poseidonv1alpha1.Vessel{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "poseidon"},
		Spec: poseidonv1alpha1.VesselSpec{
			Storage: &poseidonv1alpha1.VesselStorage{Size: "5Gi"},
		},
	}
}

// The returned class decides whether the pod may be pinned to the Hyperdisk pool,
// so an existing legacy disk must report its own class.
func TestEnsurePVCStorageClass(t *testing.T) {
	for _, tc := range []struct {
		name, specClass, sessionClass, machine string
		existing                               *corev1.PersistentVolumeClaim
		want                                   string
	}{
		{name: "defaults to the session class", sessionClass: "poseidon-session", want: "poseidon-session"},
		{name: "spec class beats the default", specClass: "premium-rwo", sessionClass: "poseidon-session", want: "premium-rwo"},
		{name: "no configured class rides the cluster default"},
		{name: "an existing legacy disk keeps its class", sessionClass: "poseidon-session",
			existing: boundPVC("session-x-data", "standard-rwo", "5Gi", "5Gi"), want: "standard-rwo"},
		{name: "a machine profile's class wins", machine: "gpu-l4", sessionClass: "poseidon-session", want: "standard-rwo"},
		{name: "a profile without a class keeps the default", machine: "highmem", sessionClass: "poseidon-session", want: "poseidon-session"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			vessel := plainCliVessel("session-x")
			vessel.Spec.Storage.StorageClass = tc.specClass
			vessel.Spec.Machine = tc.machine
			b := k8stest.NewBuilder(vessel).WithStatusSubresource(vessel)
			if tc.existing != nil {
				b = b.WithObjects(tc.existing)
			}
			c := b.Build()
			r := &VesselReconciler{Client: c, Scheme: c.Scheme(), Pod: VesselPodConfig{SessionStorageClass: tc.sessionClass, Machines: machineReconciler(t).Pod.Machines}}

			class, err := r.ensurePVC(ctx, vessel)
			if err != nil {
				t.Fatalf("ensurePVC: %v", err)
			}
			if class != tc.want {
				t.Errorf("returned class = %q; want %q", class, tc.want)
			}
			var got corev1.PersistentVolumeClaim
			if err := c.Get(ctx, types.NamespacedName{Namespace: "poseidon", Name: "session-x-data"}, &got); err != nil {
				t.Fatalf("get PVC: %v", err)
			}
			if gotClass := ptrOr(got.Spec.StorageClassName); gotClass != tc.want {
				t.Errorf("PVC storageClass = %q; want %q", gotClass, tc.want)
			}
		})
	}
}

func ptrOr(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func TestDesiredStorageQuantity(t *testing.T) {
	r := &VesselReconciler{}
	for _, tc := range []struct{ name, size, want string }{
		{"default when unset", "", vesselspec.DefaultStorageSize},
		{"respects explicit size", "20Gi", "20Gi"},
		{"clamps above the cap", "200Gi", "50Gi"},
		{"falls back on garbage", "lots-please", vesselspec.DefaultStorageSize},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := &poseidonv1alpha1.Vessel{}
			if tc.size != "" {
				v.Spec.Storage = &poseidonv1alpha1.VesselStorage{Size: tc.size}
			}
			q := r.desiredStorageQuantity(v)
			if got := q.String(); got != tc.want {
				t.Fatalf("desiredStorageQuantity(%q) = %q, want %q", tc.size, got, tc.want)
			}
		})
	}
}

func TestExpandExistingPVC(t *testing.T) {
	ctx := context.Background()
	vessel := plainCliVessel("session-failed")
	vessel.Spec.Storage.Size = "20Gi"
	vessel.Status.Phase = poseidonv1alpha1.VesselPhaseFailed
	pvc := boundPVC("session-failed-data", "poseidon-session", "4Gi", "4Gi")
	c := k8stest.NewBuilder(vessel, pvc).WithStatusSubresource(vessel).Build()
	r := &VesselReconciler{Client: c, Scheme: c.Scheme()}

	r.expandExistingPVC(ctx, vessel)

	var got corev1.PersistentVolumeClaim
	if err := c.Get(ctx, types.NamespacedName{Namespace: "poseidon", Name: "session-failed-data"}, &got); err != nil {
		t.Fatalf("get PVC: %v", err)
	}
	if req := got.Spec.Resources.Requests[corev1.ResourceStorage]; req.String() != "20Gi" {
		t.Fatalf("PVC request = %s, want 20Gi", req.String())
	}
}
