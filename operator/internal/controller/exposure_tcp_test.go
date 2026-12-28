package controller

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
)

// The policy is all that guards a TCP port, so it must open the exposed ones, to TCPFrom, and nothing once TCP is off.
func TestReconcileTCP(t *testing.T) {
	r, vessel, fc := sleepFixture(t, poseidonv1alpha1.VesselPhaseRunning)
	vpn := networkingv1.NetworkPolicyPeer{PodSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "vpn"}}}
	r.Exposure.TCPDomain, r.Exposure.TCPFrom = "tcp.example", []networkingv1.NetworkPolicyPeer{vpn}
	key := client.ObjectKey{Namespace: vessel.Namespace, Name: vessel.Name + "-tcp"}
	http := vessel.Spec.ExposedPorts

	for _, port := range []int32{25565, 25566} {
		vessel.Spec.ExposedPorts = append(http[:1:1], poseidonv1alpha1.ExposedPort{Name: "mc", Port: port, Protocol: "tcp"})
		if err := r.reconcileTCP(t.Context(), vessel); err != nil {
			t.Fatal(err)
		}
		var svc corev1.Service
		var policy networkingv1.NetworkPolicy
		if err := fc.Get(t.Context(), key, &svc); err != nil {
			t.Fatal(err)
		}
		if err := fc.Get(t.Context(), key, &policy); err != nil {
			t.Fatal(err)
		}
		if svc.Spec.ClusterIP != corev1.ClusterIPNone || svc.Annotations[dnsHostnameAnnotation] != "session-abc.tcp.example" ||
			svc.Spec.Selector[vesselLabel] != vessel.Name {
			t.Errorf("Service = %+v %v", svc.Spec, svc.Annotations)
		}
		in := policy.Spec.Ingress
		if len(in) != 1 || len(in[0].Ports) != 1 || in[0].Ports[0].Port.IntVal != port || len(in[0].From) != 1 ||
			in[0].From[0].PodSelector.MatchLabels["app"] != "vpn" || policy.Spec.PodSelector.MatchLabels[vesselLabel] != vessel.Name {
			t.Errorf("NetworkPolicy = %+v, want port %d of this vessel open to the VPN alone", policy.Spec, port)
		}
	}

	r.Exposure.TCPDomain = "" // switched off with the exposure still in the spec
	if err := r.reconcileTCP(t.Context(), vessel); err != nil {
		t.Fatal(err)
	}
	for _, obj := range []client.Object{&corev1.Service{}, &networkingv1.NetworkPolicy{}} {
		if err := fc.Get(t.Context(), key, obj); !apierrors.IsNotFound(err) {
			t.Errorf("%T after TCP went off: %v, want it gone", obj, err)
		}
	}
}
