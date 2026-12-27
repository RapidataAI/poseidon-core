package controller

import (
	"reflect"
	"testing"

	corev1 "k8s.io/api/core/v1"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
)

const testPlatformRef = "ghcr.io/example-org/poseidon-platform:test"

func platformVessel(platformImage string) *poseidonv1alpha1.Vessel {
	v := runnerVessel(true)
	v.Spec.Image = "ghcr.io/example-org/poseidon-org-example:test"
	v.Spec.PlatformImage = platformImage
	return v
}

func platformMountOf(c *corev1.Container) *corev1.VolumeMount {
	for i := range c.VolumeMounts {
		if c.VolumeMounts[i].Name == platformVolumeName {
			return &c.VolumeMounts[i]
		}
	}
	return nil
}

func TestPlatformUnpinnedVesselRunsCurrentImages(t *testing.T) {
	r := &VesselReconciler{
		Callbacks: VesselCallbackConfig{GatewayServiceURL: testGatewayURL},
		Platform: VesselPlatformConfig{
			PlatformMount: PlatformMountImage,
			VesselImage:   "ghcr.io/example-org/poseidon-org-example:current",
			PlatformImage: testPlatformRef,
		},
	}
	v := platformVessel("")
	v.Spec.Image = "ghcr.io/example-org/poseidon-vessel:old"
	pod := r.buildCliPodFor(v, "")
	if got := pod.Spec.Containers[0].Image; got != r.Platform.VesselImage {
		t.Fatalf("agent image = %s, want the operator's %s", got, r.Platform.VesselImage)
	}
	if vol := podVolume(&pod.Spec, platformVolumeName); vol == nil || vol.Image == nil || vol.Image.Reference != testPlatformRef {
		t.Fatalf("platform volume = %+v, want %s", vol, testPlatformRef)
	}
	if v.Spec.Image != "ghcr.io/example-org/poseidon-vessel:old" {
		t.Fatal("building the pod mutated the vessel's spec")
	}
}

func TestPlatformImageVolume(t *testing.T) {
	r := &VesselReconciler{Callbacks: VesselCallbackConfig{GatewayServiceURL: testGatewayURL}, Platform: VesselPlatformConfig{PlatformMount: PlatformMountImage}}
	pod := r.buildCliPodFor(platformVessel(testPlatformRef), "")
	v := podVolume(&pod.Spec, platformVolumeName)
	if v == nil || v.Image == nil || v.Image.Reference != testPlatformRef {
		t.Fatalf("platform volume = %+v, want image volume of %s", v, testPlatformRef)
	}
	if len(pod.Spec.InitContainers) != 0 {
		t.Fatal("image mode must not add the copy init container")
	}

	agent := &pod.Spec.Containers[0]
	if m := platformMountOf(agent); m == nil || m.MountPath != "/opt/poseidon" || !m.ReadOnly {
		t.Fatalf("agent platform mount = %+v", m)
	}
	if want := []string{"/opt/poseidon/bin/entrypoint.sh"}; !reflect.DeepEqual(agent.Command, want) {
		t.Fatalf("agent command = %v, want %v", agent.Command, want)
	}
	if want := []string{"/bin/bash", "/opt/poseidon/bin/poseidon-checkpoint.sh"}; !reflect.DeepEqual(agent.Lifecycle.PreStop.Exec.Command, want) {
		t.Fatalf("preStop = %v, want %v", agent.Lifecycle.PreStop.Exec.Command, want)
	}

	runner := findContainer(&pod.Spec, runnerContainerName)
	if runner == nil || platformMountOf(runner) == nil {
		t.Fatal("the runner sidecar runs the same image and needs the platform too")
	}
	if want := []string{"/opt/poseidon/bin/poseidon-runner"}; !reflect.DeepEqual(runner.Command, want) {
		t.Fatalf("runner command = %v, want %v", runner.Command, want)
	}
	for _, c := range pod.Spec.Containers {
		if c.Image != pod.Spec.Containers[0].Image && platformMountOf(&c) != nil {
			t.Fatalf("container %s runs another image and must not get the platform", c.Name)
		}
	}
}

func TestPlatformCopyMode(t *testing.T) {
	r := &VesselReconciler{Callbacks: VesselCallbackConfig{GatewayServiceURL: testGatewayURL}, Platform: VesselPlatformConfig{PlatformMount: PlatformMountCopy}}
	pod := r.buildCliPodFor(platformVessel(testPlatformRef), "")
	v := podVolume(&pod.Spec, platformVolumeName)
	if v == nil || v.EmptyDir == nil {
		t.Fatalf("copy mode volume = %+v, want an emptyDir", v)
	}
	if len(pod.Spec.InitContainers) != 1 || pod.Spec.InitContainers[0].Image != testPlatformRef {
		t.Fatalf("copy mode init containers = %+v", pod.Spec.InitContainers)
	}
	if platformMountOf(&pod.Spec.Containers[0]) == nil {
		t.Fatal("agent must mount the copied platform")
	}
}
