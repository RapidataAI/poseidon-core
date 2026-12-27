package controller

import (
	"context"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/podlayout"
)

// The exported names below are operator/podkit's: what a controller outside this
// module needs to run pods the way vessels run.

// ExposureSettings publishes an owner's ports on <port>.<owner>.<base domain>.
type ExposureSettings = exposureSettings

// The pod wiring every session-shaped pod shares.
const (
	DindHost             = dindHost
	DockerHostEnvVar     = dockerHostEnvVar
	DataDirEnvVar        = dataDirEnvVar
	SessionDataMountPath = sessionDataMountPath
	ShmVolumeName        = shmVolumeName
	ShmMountPath         = shmMountPath
	ExposureCertSuffix   = sessionCertSecretSuffix
	AppNameLabel         = appNameLabel
	ManagedByLabel       = managedByLabel
	ManagedByPoseidon    = managedByPoseidon
	SourceLabel          = sourceLabel
)

// ReconcileExposures makes owner's certificate and ingresses (or routes) match ports.
func ReconcileExposures(ctx context.Context, c client.Client, scheme *runtime.Scheme, owner client.Object,
	s ExposureSettings, ownerName, namespace string, ports []poseidonv1alpha1.ExposedPort) error {
	return reconcileExposures(ctx, c, scheme, owner, s, ownerName, namespace, ports)
}

// AddSidecar adds the mode's dind sidecar to spec; call Sandbox on the finished spec too.
func (d Dind) AddSidecar(spec *corev1.PodSpec) { d.addSidecar(spec) }

// Sandbox runs the finished spec under the deployment's runtime: gVisor in that mode, unchanged otherwise.
// It keeps the pool the caller pinned, so apply PodScheduling either way.
func (d Dind) Sandbox(spec *corev1.PodSpec) { d.sandbox(spec) }

// Apply pins spec to the configured node pool.
func (s PodScheduling) Apply(spec *corev1.PodSpec) { s.apply(spec) }

// WithPlatform mounts the platform image ref into spec, whose main image is podImage.
func WithPlatform(spec *corev1.PodSpec, podImage, ref string, mode PlatformMount) {
	withPlatform(spec, podImage, ref, mode)
}

func DefaultPodSecurityContext() *corev1.PodSecurityContext {
	return podlayout.DefaultPodSecurityContext()
}

func DshmVolume() corev1.Volume { return dshmVolume() }

func ServicePortsEqual(a, b []corev1.ServicePort) bool { return servicePortsEqual(a, b) }
