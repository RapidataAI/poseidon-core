package controller

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
)

// external-dns publishes a headless Service's hostname with the addresses of its pods. The address changes with every
// wake, so its record must not be cached for long.
const (
	dnsHostnameAnnotation = "external-dns.kubernetes.io/hostname"
	dnsTTLAnnotation      = "external-dns.kubernetes.io/ttl"
)

// reconcileTCP opens vessel's TCP exposures on its pod's own address: a headless Service gives the pod its DNS name, and
// a NetworkPolicy admits TCPFrom to exactly those ports. Both select the pod by label, so sleep needs no cleanup.
func (r *VesselReconciler) reconcileTCP(ctx context.Context, vessel *poseidonv1alpha1.Vessel) error {
	meta := metav1.ObjectMeta{Name: vessel.Name + "-tcp", Namespace: vessel.Namespace}
	svc, policy := &corev1.Service{ObjectMeta: meta}, &networkingv1.NetworkPolicy{ObjectMeta: meta}
	var open []networkingv1.NetworkPolicyPort
	for _, p := range vessel.Spec.ExposedPorts {
		if p.TCP() && r.Exposure.TCPDomain != "" {
			open = append(open, networkingv1.NetworkPolicyPort{
				Protocol: new(corev1.ProtocolTCP), Port: new(intstr.FromInt32(p.Port)),
			})
		}
	}
	if len(open) == 0 {
		for _, obj := range []client.Object{policy, svc} {
			if err := deleteIfExists(ctx, r.Client, obj, meta.Namespace, meta.Name); err != nil {
				return err
			}
		}
		return nil
	}

	pod := map[string]string{appNameLabel: appNameSession, vesselLabel: vessel.Name}
	own := func(obj client.Object) error {
		obj.SetLabels(map[string]string{appNameLabel: appNameSession, managedByLabel: managedByPoseidon, vesselLabel: vessel.Name})
		return controllerutil.SetControllerReference(vessel, obj, r.Scheme)
	}
	if _, err := controllerutil.CreateOrUpdate(ctx, r.Client, policy, func() error {
		policy.Spec = networkingv1.NetworkPolicySpec{
			PodSelector: metav1.LabelSelector{MatchLabels: pod},
			PolicyTypes: []networkingv1.PolicyType{networkingv1.PolicyTypeIngress},
			Ingress:     []networkingv1.NetworkPolicyIngressRule{{From: r.Exposure.TCPFrom, Ports: open}},
		}
		return own(policy)
	}); err != nil {
		return fmt.Errorf("opening TCP ports: %w", err)
	}
	if _, err := controllerutil.CreateOrUpdate(ctx, r.Client, svc, func() error {
		svc.Annotations = map[string]string{
			dnsHostnameAnnotation: vessel.Name + "." + r.Exposure.TCPDomain, dnsTTLAnnotation: "30",
		}
		svc.Spec.ClusterIP, svc.Spec.Selector = corev1.ClusterIPNone, pod
		return own(svc)
	}); err != nil {
		return fmt.Errorf("naming the vessel's TCP address: %w", err)
	}
	return nil
}
