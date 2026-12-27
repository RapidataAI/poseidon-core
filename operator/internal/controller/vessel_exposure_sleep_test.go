/*
Copyright 2026 Rapidata AG.
SPDX-License-Identifier: MIT
*/

package controller

import (
	"context"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/k8stest"
)

func gatewayTestScheme() *runtime.Scheme {
	scheme := k8stest.NewScheme()
	for _, gvk := range []schema.GroupVersionKind{gatewayGVK, httpRouteGVK, certificateGVK} {
		scheme.AddKnownTypeWithName(gvk, &unstructured.Unstructured{})
		scheme.AddKnownTypeWithName(gvk.GroupVersion().WithKind(gvk.Kind+"List"), &unstructured.UnstructuredList{})
	}
	return scheme
}

// sleepFixture builds a vessel that owns its exposure Gateway/HTTPRoute plus its main
// session HTTPRoute, and a reconciler wired to a fake client holding all of them.
func sleepFixture(t *testing.T, phase poseidonv1alpha1.VesselPhase) (*VesselReconciler, *poseidonv1alpha1.Vessel, client.Client) {
	t.Helper()
	scheme := gatewayTestScheme()
	vessel := &poseidonv1alpha1.Vessel{
		ObjectMeta: metav1.ObjectMeta{Name: "session-abc", Namespace: "poseidon", UID: types.UID("u")},
		Spec: poseidonv1alpha1.VesselSpec{
			ExposedPorts: []poseidonv1alpha1.ExposedPort{{Name: "app", Port: 3001}},
		},
	}
	vessel.Status.Phase = phase
	expGW := newUnstructured(gatewayGVK, vessel.Name, "poseidon", map[string]string{vesselLabel: vessel.Name})
	expRoute := newUnstructured(httpRouteGVK, vessel.Name+"-x-app", "poseidon", map[string]string{
		vesselLabel: vessel.Name, exposureRouteLabel: labelOn,
	})
	sessRoute := newUnstructured(httpRouteGVK, vessel.Name, "poseidon", map[string]string{vesselLabel: vessel.Name})
	fc := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(vessel, expGW, expRoute, sessRoute).
		WithStatusSubresource(vessel).
		Build()
	r := &VesselReconciler{
		Client: fc,
		Scheme: scheme,
		Exposure: ExposureSettings{
			BaseDomain:         "poseidon.example.com",
			SessionCertIssuer:  "ca-cluster-issuer",
			GatewayClassName:   "poseidon-envoy",
			SessionGatewayName: "poseidon-sessions",
		},
	}
	return r, vessel, fc
}

func unstructuredExists(t *testing.T, c client.Client, gvk schema.GroupVersionKind, name string) bool {
	t.Helper()
	got := newUnstructured(gvk, "", "", nil)
	err := c.Get(context.Background(), client.ObjectKey{Namespace: "poseidon", Name: name}, got)
	if err != nil && !apierrors.IsNotFound(err) {
		t.Fatalf("get %s %s: %v", gvk.Kind, name, err)
	}
	return err == nil
}

// expectExposurePruned asserts the exposure Gateway and HTTPRoute are gone while the session
// HTTPRoute stays: it fronts ttyd and carries /__poseidon/wake.
func expectExposurePruned(t *testing.T, c client.Client) {
	t.Helper()
	if unstructuredExists(t, c, gatewayGVK, "session-abc") {
		t.Error("exposure Gateway survived")
	}
	if unstructuredExists(t, c, httpRouteGVK, "session-abc-x-app") {
		t.Error("exposure HTTPRoute survived")
	}
	if !unstructuredExists(t, c, httpRouteGVK, "session-abc") {
		t.Error("session HTTPRoute was pruned")
	}
}

// Sleeping and Failed leave every exposure host fronting no pod; a wake must not prune what startup just created.
func TestUpdatePhase_ExposureRoutes(t *testing.T) {
	for _, tt := range []struct {
		from, to   poseidonv1alpha1.VesselPhase
		wantPruned bool
	}{
		{poseidonv1alpha1.VesselPhaseRunning, poseidonv1alpha1.VesselPhaseSleeping, true},
		{poseidonv1alpha1.VesselPhaseRunning, poseidonv1alpha1.VesselPhaseFailed, true},
		{poseidonv1alpha1.VesselPhaseSleeping, poseidonv1alpha1.VesselPhaseRunning, false},
	} {
		t.Run(string(tt.to), func(t *testing.T) {
			r, vessel, fc := sleepFixture(t, tt.from)
			if _, err := r.updatePhase(context.Background(), vessel, tt.to, "test"); err != nil {
				t.Fatalf("updatePhase: %v", err)
			}
			if tt.wantPruned {
				expectExposurePruned(t, fc)
				return
			}
			if !unstructuredExists(t, fc, gatewayGVK, "session-abc") || !unstructuredExists(t, fc, httpRouteGVK, "session-abc-x-app") {
				t.Error("exposure route or gateway was pruned on wake")
			}
		})
	}

	// A vessel that never requested a port has nothing to prune and must still sleep.
	vessel := &poseidonv1alpha1.Vessel{
		ObjectMeta: metav1.ObjectMeta{Name: "session-bare", Namespace: "poseidon", UID: types.UID("u")},
	}
	vessel.Status.Phase = poseidonv1alpha1.VesselPhaseRunning
	scheme := gatewayTestScheme()
	fc := fake.NewClientBuilder().WithScheme(scheme).WithObjects(vessel).WithStatusSubresource(vessel).Build()
	r := &VesselReconciler{
		Client: fc, Scheme: scheme,
		Exposure: ExposureSettings{BaseDomain: "poseidon.example.com", SessionCertIssuer: "ca", GatewayClassName: "poseidon-envoy", SessionGatewayName: "poseidon-sessions"},
	}
	if _, err := r.updatePhase(context.Background(), vessel, poseidonv1alpha1.VesselPhaseSleeping, "idle"); err != nil {
		t.Fatalf("updatePhase on a vessel with no exposures: %v", err)
	}
}

// updatePhase prunes only on a transition it sees; a vessel already Sleeping or
// Failed, as every one is across an operator restart, relies on this level check.
func TestReconcileCli_PrunesExposureRoutesWhileAsleepOrFailed(t *testing.T) {
	for _, phase := range []poseidonv1alpha1.VesselPhase{
		poseidonv1alpha1.VesselPhaseSleeping,
		poseidonv1alpha1.VesselPhaseFailed,
	} {
		t.Run(string(phase), func(t *testing.T) {
			r, vessel, fc := sleepFixture(t, phase)
			// Past wakeSignalWindow for a quiet pass, well inside retention.
			stale := metav1.NewTime(time.Now().Add(-time.Hour))
			vessel.Status.LastActivityTime = &stale

			if _, err := r.reconcileCli(context.Background(), vessel); err != nil {
				t.Fatalf("reconcileCli: %v", err)
			}
			expectExposurePruned(t, fc)
		})
	}
}
