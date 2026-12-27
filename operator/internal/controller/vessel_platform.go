package controller

import (
	"context"
	"fmt"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/podlayout"
	"github.com/RapidataAI/poseidon-core/pkg/vesselspec"
)

// PlatformMount picks how a poseidon-platform image reaches the pod at /opt/poseidon.
type PlatformMount = podlayout.PlatformMount

const (
	// PlatformMountImage mounts the image directly as a read-only image volume.
	PlatformMountImage = podlayout.PlatformMountImage
	// PlatformMountCopy copies it into an emptyDir from an init container, for nodes without image volumes.
	PlatformMountCopy = podlayout.PlatformMountCopy
)

const (
	platformVolumeName = podlayout.PlatformVolumeName
	platformMountPath  = podlayout.PlatformMountPath
	platformBinDir     = podlayout.PlatformBinDir
)

func platformInitResources() corev1.ResourceRequirements {
	return corev1.ResourceRequirements{
		Requests: corev1.ResourceList{
			corev1.ResourceCPU:    resource.MustParse("100m"),
			corev1.ResourceMemory: resource.MustParse("64Mi"),
		},
	}
}

// withPlatform mounts the platform image ref into every container running podImage.
// Containers[0] without a command gets the platform's entrypoint.
func withPlatform(spec *corev1.PodSpec, podImage, ref string, mode PlatformMount) {
	podlayout.WithPlatform(spec, podImage, ref, mode, platformInitResources())
}

const (
	// PinPlatformAnnotation "true" keeps a vessel on the images it was created with when it wakes.
	PinPlatformAnnotation = "poseidon.codes/pin-platform"
	// PlatformRepinnedAnnotation carries the platform a wake moved a vessel to, until the gateway
	// has posted the note into its chat and cleared it.
	PlatformRepinnedAnnotation = "poseidon.codes/platform-repinned"
)

// VesselModule is one module that ships a vessel image, as Helm renders it (POSEIDON_VESSEL_MODULES):
// switched off, it is still listed so a repin can take its exposures away.
type VesselModule struct {
	ID        string                         `json:"id"`
	Enabled   bool                           `json:"enabled"`
	Exposures []poseidonv1alpha1.ExposedPort `json:"exposures,omitempty"`
}

// repin is what a waking vessel moves to.
type repin struct {
	image, platform string
	modules         []poseidonv1alpha1.ModuleImage
	ports           []poseidonv1alpha1.ExposedPort
}

// repinTarget is the images a waking vessel moves to; false keeps it where it is. A vessel on another
// image name stays: the platform has to match the org image it was built against. A moved registry path doesn't count.
// The modules move with the platform, the operator's current set, and with them their exposures.
func (r *VesselReconciler) repinTarget(v *poseidonv1alpha1.Vessel) (repin, bool) {
	t := repin{image: r.Platform.VesselImage, platform: r.Platform.PlatformImage, modules: r.currentModules()}
	t.ports = r.moduleExposures(v.Spec.ExposedPorts, t.modules)
	switch {
	case !r.Platform.RepinPlatformOnWake, v.Spec.PlatformImage == "", r.Platform.VesselImage == "", r.Platform.PlatformImage == "",
		v.Annotations[PinPlatformAnnotation] == "true",
		podlayout.ImageName(v.Spec.Image) != podlayout.ImageName(r.Platform.VesselImage),
		v.Spec.Image == t.image && v.Spec.PlatformImage == t.platform && slices.Equal(v.Spec.ModuleImages, t.modules) &&
			slices.EqualFunc(v.Spec.ExposedPorts, t.ports, sameExposure):
		return repin{}, false
	}
	return t, true
}

// currentModules are the operator's module images, in id order: each enabled one on the platform's tag.
func (r *VesselReconciler) currentModules() []poseidonv1alpha1.ModuleImage {
	if r.Platform.ModuleImage == "" {
		return nil
	}
	var out []poseidonv1alpha1.ModuleImage
	for _, m := range r.Platform.Modules {
		if m.Enabled {
			out = append(out, poseidonv1alpha1.ModuleImage{ID: m.ID, Image: vesselspec.ModuleImageRef(r.Platform.ModuleImage, m.ID)})
		}
	}
	slices.SortFunc(out, func(a, b poseidonv1alpha1.ModuleImage) int { return strings.Compare(a.ID, b.ID) })
	return out
}

// moduleExposures are ports with every known module's exposures taken out unless mods mounts it, then each
// mounted one's added where nothing holds its name or port yet; without session subdomains ports stay as they are.
func (r *VesselReconciler) moduleExposures(
	ports []poseidonv1alpha1.ExposedPort, mods []poseidonv1alpha1.ModuleImage,
) []poseidonv1alpha1.ExposedPort {
	if r.Exposure.BaseDomain == "" {
		return ports
	}
	mounted := func(id string) bool {
		return slices.ContainsFunc(mods, func(m poseidonv1alpha1.ModuleImage) bool { return m.ID == id })
	}
	out := slices.Clone(ports)
	for _, m := range r.Platform.Modules {
		if mounted(m.ID) {
			continue
		}
		for _, e := range m.Exposures {
			out = slices.DeleteFunc(out, func(p poseidonv1alpha1.ExposedPort) bool { return sameExposure(p, e) })
		}
	}
	for _, m := range r.Platform.Modules {
		if !mounted(m.ID) {
			continue
		}
		for _, e := range m.Exposures {
			taken := slices.ContainsFunc(out, func(p poseidonv1alpha1.ExposedPort) bool { return p.Name == e.Name || p.Port == e.Port })
			if !taken && len(out) < vesselspec.MaxExposedPorts {
				out = append(out, e)
			}
		}
	}
	return out
}

func sameExposure(a, b poseidonv1alpha1.ExposedPort) bool {
	return a.Name == b.Name && a.Port == b.Port && a.SSOEnabled() == b.SSOEnabled() && a.TCPPort == b.TCPPort
}

// repinOnWake moves a waking vessel onto the operator's current images, with its pack snapshot's
// image, and with note marks it for the gateway's chat note. Packs and /data stay as they are.
func (r *VesselReconciler) repinOnWake(ctx context.Context, v *poseidonv1alpha1.Vessel, note bool) error {
	t, ok := r.repinTarget(v)
	if !ok {
		return nil
	}
	base := v.DeepCopy()
	from := v.Spec.PlatformImage
	image, platform := t.image, t.platform
	v.Spec.Image, v.Spec.PlatformImage, v.Spec.ModuleImages, v.Spec.ExposedPorts = image, platform, t.modules, t.ports
	if v.Spec.Snapshot != nil {
		v.Spec.Snapshot.Image = image
	}
	if note && from != platform {
		if v.Annotations == nil {
			v.Annotations = map[string]string{}
		}
		v.Annotations[PlatformRepinnedAnnotation] = platform
	}
	// Locked: the patch replaces moduleImages and exposedPorts whole, and /agent/expose may have moved the ports.
	if err := r.Patch(ctx, v, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{})); err != nil {
		return fmt.Errorf("repinning the platform on wake: %w", err)
	}
	logf.FromContext(ctx).Info("repinned platform on wake", "vessel", v.Name, "from", from, "to", platform)
	return nil
}

// sandboxPlatformStale reports a vessel whose next pod would run gvisor dind on a platform other than the operator's:
// the gvisor dind entrypoint ships in the platform, so on an older one dind never starts.
func (r *VesselReconciler) sandboxPlatformStale(v *poseidonv1alpha1.Vessel) bool {
	return v.Spec.DindEnabled() && r.Platform.Dind.sandboxed() && r.Platform.PlatformImage != "" &&
		r.pinnedImages(v).Spec.PlatformImage != r.Platform.PlatformImage
}

// pinnedImages gives a vessel created before spec.platformImage the operator's current images and modules.
func (r *VesselReconciler) pinnedImages(v *poseidonv1alpha1.Vessel) *poseidonv1alpha1.Vessel {
	if v.Spec.PlatformImage != "" {
		return v
	}
	v = v.DeepCopy()
	v.Spec.Image, v.Spec.PlatformImage, v.Spec.ModuleImages = r.Platform.VesselImage, r.Platform.PlatformImage, r.currentModules()
	return v
}
