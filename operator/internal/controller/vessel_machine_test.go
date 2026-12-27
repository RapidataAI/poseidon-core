package controller

import (
	"reflect"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"

	"github.com/RapidataAI/poseidon-core/pkg/machineprofile"
)

const testMachinesJSON = `[
  {"name":"highmem","label":"High memory (104 GB)","switchable":true,
   "resources":{"requests":{"cpu":"8","memory":"104Gi"},"limits":{"cpu":"16","memory":"104Gi"}},
   "nodeSelector":{"cloud.google.com/compute-class":"poseidon-vessel-highmem"},
   "tolerations":[{"key":"example.com/workload-type","operator":"Equal","value":"poseidon-vessel-highmem","effect":"NoSchedule"}]},
  {"name":"gpu-l4","label":"GPU (NVIDIA L4)","storageClass":"standard-rwo",
   "resources":{"requests":{"cpu":"8","memory":"48Gi"},"limits":{"cpu":"15","memory":"48Gi","nvidia.com/gpu":"1"}},
   "nodeSelector":{"cloud.google.com/compute-class":"poseidon-vessel-gpu"},
   "tolerations":[{"key":"example.com/workload-type","operator":"Equal","value":"poseidon-vessel-gpu","effect":"NoSchedule"}]}
]`

func machineReconciler(t *testing.T) *VesselReconciler {
	t.Helper()
	m, err := machineprofile.Parse(testMachinesJSON)
	if err != nil {
		t.Fatal(err)
	}
	return &VesselReconciler{Pod: VesselPodConfig{Scheduling: testScheduling(t), SessionStorageClass: "poseidon-session", Machines: m}}
}

func machineVessel(machine string) *poseidonv1alpha1.Vessel {
	v := plainCliVessel("session-abc123")
	v.Spec.Machine = machine
	return v
}

// Configuring profiles must not move a single byte of a standard vessel's pod; a
// profile's pod gets its resources and pool, and a GPU only on the agent.
func TestMachineProfilePods(t *testing.T) {
	before := (&VesselReconciler{Pod: VesselPodConfig{Scheduling: testScheduling(t), SessionStorageClass: "poseidon-session"}}).
		buildCliPodFor(machineVessel(""), "poseidon-session")
	r := machineReconciler(t)
	for _, name := range []string{"", "standard", "retired-profile"} {
		got := r.buildCliPodFor(machineVessel(name), "poseidon-session")
		if !reflect.DeepEqual(before, got) {
			t.Errorf("machine %q: pod differs from the pre-profile standard pod", name)
		}
	}
	if got := before.Spec.Containers[0].Resources; !reflect.DeepEqual(got, agentResources()) {
		t.Fatalf("standard resources = %+v", got)
	}

	pod := r.buildCliPodFor(machineVessel("highmem"), "poseidon-session")
	res := pod.Spec.Containers[0].Resources
	if res.Limits.Memory().String() != "104Gi" || res.Requests.Cpu().String() != "8" {
		t.Fatalf("resources = %+v", res)
	}
	if pod.Spec.NodeSelector["cloud.google.com/compute-class"] != "poseidon-vessel-highmem" || len(pod.Spec.NodeSelector) != 1 {
		t.Fatalf("nodeSelector = %v", pod.Spec.NodeSelector)
	}
	if len(pod.Spec.Tolerations) != 1 || pod.Spec.Tolerations[0].Value != "poseidon-vessel-highmem" {
		t.Fatalf("tolerations = %v", pod.Spec.Tolerations)
	}

	// The GPU pool is pinned by the disk's standard-rwo class.
	pod = r.buildCliPodFor(machineVessel("gpu-l4"), "standard-rwo")
	if pod.Spec.NodeSelector["cloud.google.com/compute-class"] != "poseidon-vessel-gpu" {
		t.Fatalf("nodeSelector = %v", pod.Spec.NodeSelector)
	}
	if q := pod.Spec.Containers[0].Resources.Limits[gpuResource]; q.Cmp(resource.MustParse("1")) != 0 {
		t.Fatalf("agent gpu limit = %v", q)
	}
	if len(pod.Spec.Containers) < 2 {
		t.Fatal("want a dind sidecar")
	}
	for _, c := range pod.Spec.Containers[1:] {
		if _, ok := c.Resources.Limits[gpuResource]; ok {
			t.Fatalf("container %s got a GPU", c.Name)
		}
	}
	if p := r.buildCliPodFor(machineVessel("gpu-l4"), "poseidon-session"); p.Spec.NodeSelector != nil {
		t.Fatalf("GPU vessel on a hyperdisk PVC must not pin to the GPU pool: %v", p.Spec.NodeSelector)
	}
}

// Under either mode a profile runs on its own pool; the mode only decides the runtime.
func TestMachineProfileSandbox(t *testing.T) {
	for _, tc := range []struct {
		name, machine, pvcClass string
		mode                    DindMode
		pool, memory            string
	}{
		{"standard under gvisor", "", "poseidon-session", DindGVisor, "poseidon-vessel", "16Gi"},
		{"highmem under gvisor", "highmem", "poseidon-session", DindGVisor, "poseidon-vessel-highmem", "104Gi"},
		{"highmem privileged", "highmem", "poseidon-session", DindPrivileged, "poseidon-vessel-highmem", "104Gi"},
		{"gpu under gvisor", "gpu-l4", "standard-rwo", DindGVisor, "poseidon-vessel-gpu", "48Gi"},
	} {
		r := machineReconciler(t)
		r.Platform.Dind = Dind{Mode: tc.mode}
		pod := r.buildCliPodFor(machineVessel(tc.machine), tc.pvcClass).Spec
		sandboxed := pod.RuntimeClassName != nil && *pod.RuntimeClassName == gvisorRuntimeClass
		pool := pod.NodeSelector["example.com/workload"] + pod.NodeSelector["cloud.google.com/compute-class"]
		if sandboxed != (tc.mode == DindGVisor) || pool != tc.pool || pod.Containers[0].Resources.Limits.Memory().String() != tc.memory {
			t.Errorf("%s: sandboxed %v, nodeSelector %v, resources %+v", tc.name, sandboxed, pod.NodeSelector,
				pod.Containers[0].Resources)
		}
		if tc.machine != "" && (len(pod.Tolerations) != 1 || pod.Tolerations[0].Value != tc.pool) {
			t.Errorf("%s: tolerations %v", tc.name, pod.Tolerations)
		}
	}
}

func TestAgentOOMKilledAt(t *testing.T) {
	pod := &corev1.Pod{
		Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "agent"}, {Name: "dind"}}},
		Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{
			{Name: "dind", State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Reason: "OOMKilled"}}},
		}},
	}
	if agentOOMKilledAt(pod) != nil {
		t.Fatal("a sidecar OOM is not the agent's")
	}
	pod.Status.ContainerStatuses = append(pod.Status.ContainerStatuses, corev1.ContainerStatus{
		Name: "agent", State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Reason: "OOMKilled"}},
	})
	if agentOOMKilledAt(pod) == nil {
		t.Fatal("want the agent's OOM kill")
	}
}
