/*
Copyright 2026 Rapidata AG.
SPDX-License-Identifier: MIT
*/

package controller

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/intstr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/hostutil"
	"github.com/RapidataAI/poseidon-core/pkg/podlayout"
)

const (
	sessionCertSuffix       = "-cert"
	sessionCertSecretSuffix = podlayout.SessionCertSecretSuffix
	sessionTLSMountPath     = "/etc/poseidon/session-tls"
	sessionTLSVolumeName    = "session-tls"
)

// exposureSettings holds Gateway API exposure configuration shared by Vessel and podkit consumers.
type exposureSettings struct {
	BaseDomain        string
	ClusterDomain     string
	GatewayPort       int32
	SessionCertIssuer string
	// GatewayNamespace hosts poseidon-gateway for /__poseidon/wake; empty uses the owner's namespace.
	GatewayNamespace string
	// GatewayClassName enables Gateway API routes (exposure_gateway.go); SessionGatewayName is the shared Gateway.
	GatewayClassName   string
	SessionGatewayName string
	// Scheme is SESSION_SCHEME: empty or https, or http for a localhost BaseDomain (no certs at all).
	Scheme string
	// TCPHost is where raw TCP exposures answer, each on its own port; empty turns them off.
	TCPHost string
}

// published are the ports this deployment can serve. Only the HTTP ones get a certificate and routes from the
// operator: the gateway writes a TCP exposure's route when it reserves the port (agentapi.tcpPorts).
func (s exposureSettings) published(ports []poseidonv1alpha1.ExposedPort) []poseidonv1alpha1.ExposedPort {
	return slices.DeleteFunc(slices.Clone(ports), func(p poseidonv1alpha1.ExposedPort) bool {
		return p.TCP() && s.TCPHost == "" || !p.TCP() && !s.configured()
	})
}

func httpPorts(ports []poseidonv1alpha1.ExposedPort) []poseidonv1alpha1.ExposedPort {
	return slices.DeleteFunc(slices.Clone(ports), poseidonv1alpha1.ExposedPort.TCP)
}

// plainHTTP reports whether hosts are served without TLS, which hostutil.SessionScheme allows on localhost alone.
func (s exposureSettings) plainHTTP() bool {
	scheme, err := hostutil.SessionScheme(s.Scheme, s.BaseDomain)
	return err == nil && scheme == hostutil.SchemeHTTP
}

func (s exposureSettings) scheme() string {
	if s.plainHTTP() {
		return hostutil.SchemeHTTP
	}
	return hostutil.SchemeHTTPS
}

// configured reports whether hosts can be served at all: a base, Gateway API, and a cert issuer unless plain HTTP.
func (s exposureSettings) configured() bool {
	if s.Scheme == hostutil.SchemeHTTP && !s.plainHTTP() {
		return false
	}
	return s.BaseDomain != "" && s.gatewayMode() && (s.SessionCertIssuer != "" || s.plainHTTP())
}

func (s exposureSettings) enabled(ports []poseidonv1alpha1.ExposedPort) bool {
	return len(httpPorts(ports)) > 0 && s.configured()
}

func (s exposureSettings) url(ownerName string, p poseidonv1alpha1.ExposedPort) string {
	if p.TCP() {
		return hostutil.TCPURL(s.TCPHost, p.TCPPort)
	}
	return s.scheme() + "://" + s.host(ownerName, p.Name)
}

func (s exposureSettings) host(ownerName, exposureName string) string {
	return fmt.Sprintf("%s.%s.%s", exposureName, ownerName, s.BaseDomain)
}

// DesiredURLs maps exposure names to canonical origin URLs (no trailing slash).
func (s exposureSettings) DesiredURLs(ownerName string, ports []poseidonv1alpha1.ExposedPort) map[string]string {
	ports = s.published(ports)
	if len(ports) == 0 {
		return nil
	}
	urls := make(map[string]string, len(ports))
	for _, p := range ports {
		urls[p.Name] = s.url(ownerName, p)
	}
	return urls
}

// Env emits POSEIDON_EXPOSED_URL_<NAME> and POSEIDON_EXPOSED_BASE_URL without trailing slashes
// (consumers append paths; trailing slashes break OIDC issuers and path matching), plus Vite allowed hosts. The
// base alone tells poseidon-init that the vessel can expose ports, so a vessel that may take a TCP one gets it.
func (s exposureSettings) Env(ownerName string, ports []poseidonv1alpha1.ExposedPort) []corev1.EnvVar {
	ports = s.published(ports)
	if len(ports) == 0 && s.TCPHost == "" {
		return nil
	}
	env := make([]corev1.EnvVar, 0, len(ports)+2)
	if s.configured() {
		env = append(env, corev1.EnvVar{
			Name:  "POSEIDON_EXPOSED_BASE_URL",
			Value: s.scheme() + "://" + s.BaseDomain,
		}, corev1.EnvVar{
			Name:  "__VITE_ADDITIONAL_SERVER_ALLOWED_HOSTS",
			Value: "." + s.BaseDomain,
		})
	}
	for _, p := range ports {
		suffix := strings.ToUpper(strings.ReplaceAll(p.Name, "-", "_"))
		env = append(env, corev1.EnvVar{
			Name:  "POSEIDON_EXPOSED_URL_" + suffix,
			Value: s.url(ownerName, p),
		})
	}
	return env
}

// ServicePorts returns one ServicePort per distinct port number (duplicate numbers make a Service invalid).
func (s exposureSettings) ServicePorts(ports []poseidonv1alpha1.ExposedPort) []corev1.ServicePort {
	ports = s.published(ports)
	if len(ports) == 0 {
		return nil
	}
	out := make([]corev1.ServicePort, 0, len(ports))
	seen := make(map[int32]bool, len(ports))
	for _, p := range ports {
		if seen[p.Port] {
			continue
		}
		seen[p.Port] = true
		name := p.Name
		if name == webServicePortName {
			name = "ves-http" // no exposure may start with ves-
		}
		out = append(out, corev1.ServicePort{
			Name:       name,
			Port:       p.Port,
			TargetPort: intstr.FromInt32(p.Port),
			Protocol:   corev1.ProtocolTCP,
		})
	}
	return out
}

// TLSVolume mounts the per-owner cert Secret as optional so pod start never deadlocks on slow issuance.
func (s exposureSettings) TLSVolume(ownerName string, ports []poseidonv1alpha1.ExposedPort) []corev1.Volume {
	if !s.enabled(ports) || s.plainHTTP() {
		return nil
	}
	optional := true
	return []corev1.Volume{
		{
			Name: sessionTLSVolumeName,
			VolumeSource: corev1.VolumeSource{
				Secret: &corev1.SecretVolumeSource{
					SecretName: ownerName + sessionCertSecretSuffix,
					Optional:   &optional,
				},
			},
		},
	}
}

// TLSMount is the read-only VolumeMount matching TLSVolume.
func (s exposureSettings) TLSMount(ports []poseidonv1alpha1.ExposedPort) []corev1.VolumeMount {
	if !s.enabled(ports) || s.plainHTTP() {
		return nil
	}
	return []corev1.VolumeMount{
		{
			Name:      sessionTLSVolumeName,
			MountPath: sessionTLSMountPath,
			ReadOnly:  true,
		},
	}
}

// reconcileExposures reconciles the per-owner wildcard Certificate and Envoy Gateway routes.
func reconcileExposures(ctx context.Context, c client.Client, scheme *runtime.Scheme, owner client.Object, s exposureSettings, ownerName, namespace string, ports []poseidonv1alpha1.ExposedPort) error {
	if !s.configured() {
		return nil
	}
	ports = httpPorts(ports)
	if len(ports) > 0 && !s.plainHTTP() {
		if err := ensureExposureCertificate(ctx, c, scheme, owner, s, ownerName, namespace); err != nil {
			return fmt.Errorf("ensuring exposure certificate: %w", err)
		}
	}
	return reconcileExposureGateway(ctx, c, scheme, owner, s, ownerName, namespace, ports)
}

// ensureExposureCertificate creates/updates the unstructured cert-manager Certificate for *.{owner}.{base}.
func ensureExposureCertificate(ctx context.Context, c client.Client, scheme *runtime.Scheme, owner client.Object, s exposureSettings, ownerName, namespace string) error {
	certName := ownerName + sessionCertSuffix
	// Only *.{owner}.{base}: listing bare {owner}.{base} overlaps the shared *.{base} cert and breaks HTTP/2 on Envoy.
	dnsNames := []any{fmt.Sprintf("*.%s.%s", ownerName, s.BaseDomain)}

	existing := &unstructured.Unstructured{}
	existing.SetAPIVersion("cert-manager.io/v1")
	existing.SetKind("Certificate")
	if err := c.Get(ctx, client.ObjectKey{Namespace: namespace, Name: certName}, existing); err == nil {
		gotDNS, _, _ := unstructured.NestedSlice(existing.Object, "spec", "dnsNames")
		gotIssuer, _, _ := unstructured.NestedString(existing.Object, "spec", "issuerRef", "name")
		if slices.Equal(gotDNS, dnsNames) && gotIssuer == s.SessionCertIssuer {
			return nil
		}
		if err := unstructured.SetNestedSlice(existing.Object, dnsNames, "spec", "dnsNames"); err != nil {
			return err
		}
		if err := unstructured.SetNestedField(existing.Object, s.SessionCertIssuer, "spec", "issuerRef", "name"); err != nil {
			return err
		}
		return c.Update(ctx, existing)
	} else if !errors.IsNotFound(err) {
		return err
	}

	cert := &unstructured.Unstructured{}
	cert.SetAPIVersion("cert-manager.io/v1")
	cert.SetKind("Certificate")
	cert.SetName(certName)
	cert.SetNamespace(namespace)
	cert.SetLabels(map[string]string{
		appNameLabel:   appNameSession,
		managedByLabel: managedByPoseidon,
		vesselLabel:    ownerName,
	})
	if err := unstructured.SetNestedMap(cert.Object, map[string]any{
		"secretName": ownerName + sessionCertSecretSuffix,
		"dnsNames":   dnsNames,
		"issuerRef": map[string]any{
			"name":  s.SessionCertIssuer,
			"kind":  "ClusterIssuer",
			"group": "cert-manager.io",
		},
	}, "spec"); err != nil {
		return err
	}

	if err := controllerutil.SetControllerReference(owner, cert, scheme); err != nil {
		return err
	}
	if err := c.Create(ctx, cert); err != nil && !errors.IsAlreadyExists(err) {
		return fmt.Errorf("creating certificate: %w", err)
	}
	return nil
}

// pruneExposureRoutes deletes an owner's exposure Gateway and HTTPRoutes while keeping its Certificate intact.
func pruneExposureRoutes(ctx context.Context, c client.Client, scheme *runtime.Scheme, owner client.Object, s exposureSettings, ownerName, namespace string) error {
	return reconcileExposures(ctx, c, scheme, owner, s, ownerName, namespace, nil)
}

// ensureSessionRoute creates or updates the main session subdomain HTTPRoute.
func (r *VesselReconciler) ensureSessionRoute(ctx context.Context, vessel *poseidonv1alpha1.Vessel) error {
	if !r.Exposure.gatewayMode() {
		return nil
	}
	return ensureSessionRoute(ctx, r.Client, r.Scheme, vessel, r.Exposure, vessel.Name, vessel.Namespace, webServicePort)
}

func (r *VesselReconciler) desiredExposedURLs(vessel *poseidonv1alpha1.Vessel) map[string]string {
	return r.Exposure.DesiredURLs(vessel.Name, vessel.Spec.ExposedPorts)
}

func (r *VesselReconciler) exposureEnv(vessel *poseidonv1alpha1.Vessel) []corev1.EnvVar {
	return r.Exposure.Env(vessel.Name, vessel.Spec.ExposedPorts)
}

func (r *VesselReconciler) exposureTLSVolume(vessel *poseidonv1alpha1.Vessel) []corev1.Volume {
	return r.Exposure.TLSVolume(vessel.Name, vessel.Spec.ExposedPorts)
}

func (r *VesselReconciler) exposureTLSMount(vessel *poseidonv1alpha1.Vessel) []corev1.VolumeMount {
	return r.Exposure.TLSMount(vessel.Spec.ExposedPorts)
}

func (r *VesselReconciler) exposureServicePorts(vessel *poseidonv1alpha1.Vessel) []corev1.ServicePort {
	return r.Exposure.ServicePorts(vessel.Spec.ExposedPorts)
}

var exposuresOffLogged sync.Once

func (r *VesselReconciler) reconcileExposures(ctx context.Context, vessel *poseidonv1alpha1.Vessel) error {
	if !r.Exposure.configured() {
		if len(httpPorts(vessel.Spec.ExposedPorts)) > 0 {
			exposuresOffLogged.Do(func() {
				logf.FromContext(ctx).Info("vessels request exposedPorts but operator has no BaseDomain/SessionCertIssuer/GatewayClassName; skipping exposures",
					"vessel", vessel.Name)
			})
		}
		return nil
	}
	return reconcileExposures(ctx, r.Client, r.Scheme, vessel, r.Exposure, vessel.Name, vessel.Namespace, vessel.Spec.ExposedPorts)
}

// pruneExposureRoutes drops exposure Gateway and HTTPRoutes while the vessel has no pod.
func (r *VesselReconciler) pruneExposureRoutes(ctx context.Context, vessel *poseidonv1alpha1.Vessel) error {
	if !r.Exposure.configured() {
		return nil
	}
	return pruneExposureRoutes(ctx, r.Client, r.Scheme, vessel, r.Exposure, vessel.Name, vessel.Namespace)
}
