// Package podlayout holds the pod-spec wiring shared by the operator's vessel pods and the write-runs
// module's run pods: platform mounting, runner volumes, connector mounts, sandbox stripping, and run-pod config.
package podlayout

import (
	"strings"

	corev1 "k8s.io/api/core/v1"
)

// PlatformMount picks how a poseidon-platform image reaches a pod at /opt/poseidon.
type PlatformMount string

const (
	// PlatformMountImage mounts the image directly as a read-only image volume.
	PlatformMountImage PlatformMount = "image"
	// PlatformMountCopy copies it into an emptyDir from an init container, for nodes without image volumes.
	PlatformMountCopy PlatformMount = "copy"
)

const (
	PlatformVolumeName = "poseidon-platform"
	PlatformMountPath  = "/opt/poseidon"
	PlatformBinDir     = PlatformMountPath + "/bin"
	PlatformCopyTarget = "/platform"
)

// WithPlatform mounts platformImage into every container running podImage, defaulting Containers[0].Command
// to entrypoint.sh only when empty. initResources sizes the copy-mode init container.
func WithPlatform(spec *corev1.PodSpec, podImage, platformImage string, mode PlatformMount,
	initResources corev1.ResourceRequirements) {
	if mode == PlatformMountImage {
		spec.Volumes = append(spec.Volumes, corev1.Volume{
			Name: PlatformVolumeName,
			VolumeSource: corev1.VolumeSource{
				Image: &corev1.ImageVolumeSource{Reference: platformImage, PullPolicy: corev1.PullIfNotPresent},
			},
		})
	} else {
		spec.Volumes = append(spec.Volumes, corev1.Volume{
			Name:         PlatformVolumeName,
			VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}},
		})
		spec.InitContainers = append(spec.InitContainers, corev1.Container{
			Name:            PlatformVolumeName,
			Image:           platformImage,
			Command:         []string{"/bin/poseidon-init", "copy-platform", PlatformCopyTarget},
			VolumeMounts:    []corev1.VolumeMount{{Name: PlatformVolumeName, MountPath: PlatformCopyTarget}},
			SecurityContext: RestrictedSecurityContext(),
			Resources:       initResources,
		})
	}
	for i := range spec.Containers {
		c := &spec.Containers[i]
		if c.Image != podImage {
			continue
		}
		c.VolumeMounts = append(c.VolumeMounts, corev1.VolumeMount{
			Name: PlatformVolumeName, MountPath: PlatformMountPath, ReadOnly: true,
		})
		c.Env = append(c.Env, corev1.EnvVar{Name: "POSEIDON_BIN", Value: PlatformBinDir})
		if i == 0 && len(c.Command) == 0 {
			c.Command = []string{PlatformBinDir + "/entrypoint.sh"}
		}
	}
}

// ImageName is ref's last path segment without its tag or digest.
func ImageName(ref string) string {
	if i := strings.Index(ref, "@"); i >= 0 {
		ref = ref[:i]
	}
	ref = ref[strings.LastIndex(ref, "/")+1:]
	if i := strings.Index(ref, ":"); i >= 0 {
		ref = ref[:i]
	}
	return ref
}
