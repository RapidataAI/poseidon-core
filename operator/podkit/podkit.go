// Package podkit is what a controller outside the operator needs to run a pod the way a
// vessel runs: dind, the mounted platform, node pinning and per-port exposures.
package podkit

import (
	"context"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/operator/internal/controller"
)

type (
	ExposureSettings = controller.ExposureSettings
	Dind             = controller.Dind
	DindMode         = controller.DindMode
	PodScheduling    = controller.PodScheduling
	PlatformMount    = controller.PlatformMount
)

const (
	DindHost             = controller.DindHost
	DockerHostEnvVar     = controller.DockerHostEnvVar
	DataDirEnvVar        = controller.DataDirEnvVar
	SessionDataMountPath = controller.SessionDataMountPath
	ShmVolumeName        = controller.ShmVolumeName
	ShmMountPath         = controller.ShmMountPath
	ExposureCertSuffix   = controller.ExposureCertSuffix
	AppNameLabel         = controller.AppNameLabel
	ManagedByLabel       = controller.ManagedByLabel
	ManagedByPoseidon    = controller.ManagedByPoseidon
	SourceLabel          = controller.SourceLabel
	PlatformMountCopy    = controller.PlatformMountCopy
	PlatformMountImage   = controller.PlatformMountImage
	DindPrivileged       = controller.DindPrivileged
)

// ReconcileExposures makes owner's certificate and ingresses (or routes) match ports.
func ReconcileExposures(ctx context.Context, c client.Client, scheme *runtime.Scheme, owner client.Object,
	s ExposureSettings, ownerName, namespace string, ports []poseidonv1alpha1.ExposedPort) error {
	return controller.ReconcileExposures(ctx, c, scheme, owner, s, ownerName, namespace, ports)
}

// WithPlatform mounts the platform image ref into spec, whose main image is podImage.
func WithPlatform(spec *corev1.PodSpec, podImage, ref string, mode PlatformMount) {
	controller.WithPlatform(spec, podImage, ref, mode)
}

// DefaultPodSecurityContext is the security context every session-shaped pod runs under.
func DefaultPodSecurityContext() *corev1.PodSecurityContext {
	return controller.DefaultPodSecurityContext()
}

// DshmVolume is the memory-backed /dev/shm volume a session-shaped pod mounts at ShmMountPath.
func DshmVolume() corev1.Volume { return controller.DshmVolume() }

// ServicePortsEqual reports whether two Service port lists match, ignoring what the API server defaults.
func ServicePortsEqual(a, b []corev1.ServicePort) bool { return controller.ServicePortsEqual(a, b) }

// ParsePodScheduling reads the node selector and tolerations JSON a session pod is pinned with.
func ParsePodScheduling(nodeSelectorJSON, tolerationsJSON string) (PodScheduling, error) {
	return controller.ParsePodScheduling(nodeSelectorJSON, tolerationsJSON)
}

// ParseDindMode reads a dind mode; empty is gVisor.
func ParseDindMode(s string) (DindMode, error) { return controller.ParseDindMode(s) }
