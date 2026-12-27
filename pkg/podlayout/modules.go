package podlayout

import (
	"strings"

	corev1 "k8s.io/api/core/v1"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
)

const (
	ModulesVolumeName = "poseidon-modules"
	// ModulesMountPath sits beside the platform, not in it: a runtime cannot make a mount point inside a read-only volume.
	ModulesMountPath = "/opt/poseidon-modules"
	// ModulesEnv lists the mounted module ids, comma-separated; poseidon-init reads only these directories.
	ModulesEnv = "POSEIDON_MODULES"
	// The copy-mode init container's own paths: dot-named, so copy-platform skips them as it walks its root.
	moduleCopyPlatform = "/.poseidon-platform"
	moduleCopyTarget   = "/.poseidon-modules"
)

// WithModules mounts each module image at /opt/poseidon-modules/<id> in every container running podImage.
// Call it after WithPlatform: in copy mode each module's init container runs the platform's poseidon-init.
func WithModules(spec *corev1.PodSpec, podImage string, mods []poseidonv1alpha1.ModuleImage, mode PlatformMount,
	initResources corev1.ResourceRequirements) {
	if len(mods) == 0 {
		// Set even empty: unset, poseidon-init reads every directory there, as a local image without the operator does.
		setModulesEnv(spec, podImage, "")
		return
	}
	ids := make([]string, len(mods))
	mounts := make([]corev1.VolumeMount, 0, len(mods))
	if mode == PlatformMountImage {
		for i, m := range mods {
			ids[i] = m.ID
			name := moduleVolumeName(m.ID)
			spec.Volumes = append(spec.Volumes, corev1.Volume{Name: name, VolumeSource: corev1.VolumeSource{
				Image: &corev1.ImageVolumeSource{Reference: m.Image, PullPolicy: corev1.PullIfNotPresent}}})
			mounts = append(mounts, corev1.VolumeMount{Name: name, MountPath: ModulesMountPath + "/" + m.ID, ReadOnly: true})
		}
	} else {
		spec.Volumes = append(spec.Volumes, corev1.Volume{Name: ModulesVolumeName,
			VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}})
		mounts = append(mounts, corev1.VolumeMount{Name: ModulesVolumeName, MountPath: ModulesMountPath, ReadOnly: true})
		for i, m := range mods {
			ids[i] = m.ID
			spec.InitContainers = append(spec.InitContainers, corev1.Container{
				Name:    moduleVolumeName(m.ID),
				Image:   m.Image,
				Command: []string{moduleCopyPlatform + "/bin/poseidon-init", "copy-platform", moduleCopyTarget + "/" + m.ID},
				VolumeMounts: []corev1.VolumeMount{
					{Name: PlatformVolumeName, MountPath: moduleCopyPlatform, ReadOnly: true},
					{Name: ModulesVolumeName, MountPath: moduleCopyTarget},
				},
				SecurityContext: RestrictedSecurityContext(),
				Resources:       initResources,
			})
		}
	}
	for i := range spec.Containers {
		c := &spec.Containers[i]
		if c.Image != podImage {
			continue
		}
		c.VolumeMounts = append(c.VolumeMounts, mounts...)
	}
	setModulesEnv(spec, podImage, strings.Join(ids, ","))
}

func setModulesEnv(spec *corev1.PodSpec, podImage, ids string) {
	for i := range spec.Containers {
		if c := &spec.Containers[i]; c.Image == podImage {
			c.Env = append(c.Env, corev1.EnvVar{Name: ModulesEnv, Value: ids})
		}
	}
}

func moduleVolumeName(id string) string { return "poseidon-module-" + id }
