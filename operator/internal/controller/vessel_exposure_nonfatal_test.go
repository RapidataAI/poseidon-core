/*
Copyright 2026 Rapidata AG.
SPDX-License-Identifier: MIT
*/

package controller

import (
	"context"
	"fmt"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
)

func webhookTimeout() error {
	return apierrors.NewInternalError(fmt.Errorf(
		`failed calling webhook "validate.gateway.networking.k8s.io": context deadline exceeded`))
}

// A rejected route or gateway (exposure or session) must cost the session its URLs, not its pod.
func TestReconcileCli_CreatesPodWhenRouteAdmissionRejects(t *testing.T) {
	for _, tc := range []struct {
		name    string
		exposed bool
	}{
		{"exposure route rejected", true},
		{"session route rejected", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, vessel, fc := nonfatalFixture(t, func(obj client.Object) error {
				if u, ok := obj.(*unstructured.Unstructured); ok && (u.GroupVersionKind() == httpRouteGVK || u.GroupVersionKind() == gatewayGVK) {
					return webhookTimeout()
				}
				return nil
			})
			if !tc.exposed {
				vessel.Spec.ExposedPorts = nil
				if err := fc.Update(context.Background(), vessel); err != nil {
					t.Fatalf("clearing ExposedPorts on fixture: %v", err)
				}
			}
			if _, err := r.reconcileCli(context.Background(), vessel); err != nil {
				t.Fatalf("reconcileCli must not fail on a rejected route: %v", err)
			}
			if err := fc.Get(context.Background(),
				client.ObjectKey{Namespace: vessel.Namespace, Name: vessel.Name}, &corev1.Pod{}); err != nil {
				t.Fatalf("agent pod was not created while route admission was down: %v", err)
			}
		})
	}
}

// The Service is a different matter and must stay fatal: it fronts the ttyd web
// terminal, so a pod without it is a session nobody can attach to. This test is the
// fence around the one above — "best-effort" applies to the reach-it surface, not
// to everything that happens to sit before the pod.
func TestReconcileCli_ServiceFailureStillFailsTheReconcile(t *testing.T) {
	r, vessel, fc := nonfatalFixture(t, func(obj client.Object) error {
		if _, ok := obj.(*corev1.Service); ok {
			return apierrors.NewInternalError(fmt.Errorf("service quota exhausted"))
		}
		return nil
	})

	if _, err := r.reconcileCli(context.Background(), vessel); err == nil {
		t.Fatal("reconcileCli must fail when the session Service cannot be created")
	}
	if err := fc.Get(context.Background(),
		client.ObjectKey{Namespace: vessel.Namespace, Name: vessel.Name}, &corev1.Pod{}); !apierrors.IsNotFound(err) {
		t.Fatalf("pod must not be built without its Service, got %v", err)
	}
}

// A pod spec the API server rejects is rejected again on every pass, so the vessel parks Failed
// until a fresh prompt instead of retrying it all retention long.
func TestReconcileCli_InvalidPodParksVesselFailed(t *testing.T) {
	r, vessel, fc := nonfatalFixture(t, func(obj client.Object) error {
		if _, ok := obj.(*corev1.Pod); ok {
			return apierrors.NewInvalid(corev1.SchemeGroupVersion.WithKind("Pod").GroupKind(), "session-boot", nil)
		}
		return nil
	})

	if _, err := r.reconcileCli(context.Background(), vessel); err != nil {
		t.Fatalf("an invalid pod spec must park the vessel, not requeue: %v", err)
	}
	var got poseidonv1alpha1.Vessel
	if err := fc.Get(context.Background(), client.ObjectKeyFromObject(vessel), &got); err != nil {
		t.Fatal(err)
	}
	if got.Status.Phase != poseidonv1alpha1.VesselPhaseFailed || got.Status.CompletionTime == nil || wakeSignaled(&got) {
		t.Fatalf("status = %s, completion %v, wake %v; want Failed, stamped, not waking",
			got.Status.Phase, got.Status.CompletionTime, wakeSignaled(&got))
	}
}

// A sleeping vessel's pass is also its exposure prune, so the requeue that
// schedules it doubles as the ceiling on how long a dead ingress can stay loaded
// in the nginx controller. Uncapped, a vessel idle for an hour did not look at
// itself again for the rest of the retention window.
func TestCheckRetention_CapsIdleRequeue(t *testing.T) {
	r, vessel, _ := sleepFixture(t, poseidonv1alpha1.VesselPhaseSleeping)
	idle := metav1.NewTime(time.Now().Add(-time.Hour))
	vessel.Status.LastActivityTime = &idle

	res, err := r.checkRetention(context.Background(), vessel)
	if err != nil {
		t.Fatalf("checkRetention: %v", err)
	}
	if res.RequeueAfter > maxIdleRequeue {
		t.Errorf("sleeping vessel requeued in %v, which leaves its ingresses loaded past the %v cap",
			res.RequeueAfter, maxIdleRequeue)
	}
	if res.RequeueAfter <= 0 {
		t.Errorf("sleeping vessel must still be requeued, got %v", res.RequeueAfter)
	}
}

// An expired sleeping vessel is deleted on this pass without falling through to provision PVC/Service/Pod.
func TestReconcileCli_ExpiredSleeperDeletesWithoutBooting(t *testing.T) {
	r, vessel, fc := sleepFixture(t, poseidonv1alpha1.VesselPhaseSleeping)
	expired := metav1.NewTime(time.Now().Add(-defaultRetentionDuration - time.Hour))
	vessel.Status.LastActivityTime = &expired

	if _, err := r.reconcileCli(context.Background(), vessel); err != nil {
		t.Fatalf("reconcileCli: %v", err)
	}
	err := fc.Get(context.Background(),
		client.ObjectKey{Namespace: vessel.Namespace, Name: vessel.Name}, &poseidonv1alpha1.Vessel{})
	if !apierrors.IsNotFound(err) {
		t.Fatalf("expired vessel was not deleted, got %v", err)
	}
	for _, check := range []struct {
		kind string
		obj  client.Object
		name string
	}{
		{"Pod", &corev1.Pod{}, vessel.Name},
		{"Service", &corev1.Service{}, vessel.Name},
		{"PVC", &corev1.PersistentVolumeClaim{}, vessel.Name + "-data"},
	} {
		if err := fc.Get(context.Background(), client.ObjectKey{Namespace: vessel.Namespace, Name: check.name}, check.obj); !apierrors.IsNotFound(err) {
			t.Fatalf("retention delete must not create %s %s, got %v", check.kind, check.name, err)
		}
	}
}

// nonfatalFixture builds a cli vessel due to boot its first pod, behind a client
// that fails Create for whichever kinds reject says it should.
func nonfatalFixture(t *testing.T, reject func(client.Object) error) (*VesselReconciler, *poseidonv1alpha1.Vessel, client.Client) {
	t.Helper()
	scheme := gatewayTestScheme()
	vessel := &poseidonv1alpha1.Vessel{
		ObjectMeta: metav1.ObjectMeta{Name: "session-boot", Namespace: "poseidon", UID: types.UID("u")},
		Spec: poseidonv1alpha1.VesselSpec{
			ExposedPorts: []poseidonv1alpha1.ExposedPort{{Name: "app", Port: 3001}},
		},
	}
	fc := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(vessel).
		WithStatusSubresource(vessel).
		WithInterceptorFuncs(interceptor.Funcs{
			Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
				if err := reject(obj); err != nil {
					return err
				}
				return c.Create(ctx, obj, opts...)
			},
		}).
		Build()
	return &VesselReconciler{
		Client: fc,
		Scheme: scheme,
		Exposure: ExposureSettings{
			BaseDomain:         "poseidon.example.com",
			SessionCertIssuer:  "ca-cluster-issuer",
			GatewayClassName:   "poseidon-envoy",
			SessionGatewayName: "poseidon-sessions",
		},
	}, vessel, fc
}
