package controller

import (
	"maps"
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
)

// The mode decides only the runtime: every pod keeps its shape's pool, and under gvisor a profiled vessel
// without dind is sandboxed too.
func TestDindSidecarByMode(t *testing.T) {
	vesselPool := testScheduling(t)
	privilegedArgs := func(mtu string) []string {
		return []string{"dockerd", "--tls=false", "--host=tcp://127.0.0.1:2375", "--mtu=" + mtu,
			"--default-network-opt=bridge=com.docker.network.driver.mtu=" + mtu}
	}
	gvisorArgs := []string{"docker-init", "-s", "--", "dind", "dockerd", "--tls=false", "--host=tcp://127.0.0.1:2375",
		"--iptables=false", "--ip6tables=false", "--mtu=65000",
		"--default-network-opt=bridge=com.docker.network.driver.mtu=65000", "--data-root=/d",
		"--feature=containerd-snapshotter=false"}

	for _, tc := range []struct {
		name    string
		dind    Dind
		profile string
		gvisor  bool
		image   string
		mtu     string
	}{
		{"zero value is privileged", Dind{}, "", false, defaultDindImage, "1400"},
		{"privileged image setting", Dind{Mode: DindPrivileged, Image: "dind:x"}, "", false, "dind:x", "1400"},
		{"privileged MTU setting", Dind{MTU: 1450}, "", false, defaultDindImage, "1450"},
		{"privileged profiled vessel", Dind{Mode: DindPrivileged}, "triage", false, "", ""},
		{"gvisor mode", Dind{Mode: DindGVisor, Image: "dind:x"}, "", true, "dind:x", ""},
		{"gvisor profiled vessel", Dind{Mode: DindGVisor}, "triage", true, "", ""},
	} {
		pod := (&VesselReconciler{
			Platform:  VesselPlatformConfig{Dind: tc.dind},
			Pod:       VesselPodConfig{Scheduling: vesselPool},
			Callbacks: VesselCallbackConfig{GatewayServiceURL: "http://gw"},
		}).buildCliPodFor(&poseidonv1alpha1.Vessel{ObjectMeta: metav1.ObjectMeta{Name: "x"},
			Spec: poseidonv1alpha1.VesselSpec{RunnerEnabled: true, Profile: tc.profile}}, "").Spec

		sandboxed := pod.RuntimeClassName != nil && *pod.RuntimeClassName == "gvisor"
		if sandboxed != tc.gvisor || !maps.Equal(pod.NodeSelector, vesselPool.NodeSelector) ||
			len(pod.Tolerations) != len(vesselPool.Tolerations) {
			t.Errorf("%s: runtimeClass %v, nodeSelector %v, tolerations %v",
				tc.name, pod.RuntimeClassName, pod.NodeSelector, pod.Tolerations)
		}
		if tc.gvisor {
			assertSandboxAdmits(t, tc.name, &pod)
		}
		i := slices.IndexFunc(pod.Containers, func(c corev1.Container) bool { return c.Name == "dind" })
		if (i >= 0) != (tc.image != "") {
			t.Errorf("%s: dind sidecar present %v, want %v", tc.name, i >= 0, tc.image != "")
		}
		if i < 0 {
			continue
		}
		c := pod.Containers[i]
		argv := slices.Concat(c.Command, c.Args)
		wantArgs := privilegedArgs(tc.mtu)
		if tc.gvisor {
			wantArgs = gvisorArgs
		}
		if c.Image != tc.image {
			t.Errorf("%s: image %q", tc.name, c.Image)
		}
		// The dind image's entrypoint adds a 0.0.0.0 listener unless `dockerd` is its first argument.
		if !slices.Equal(c.Args[:2], wantArgs[:2]) {
			t.Errorf("%s: args %q", tc.name, c.Args)
		}
		for _, want := range wantArgs {
			if !slices.Contains(argv, want) {
				t.Errorf("%s: argv %q lacks %q", tc.name, argv, want)
			}
		}
		if slices.ContainsFunc(argv, func(a string) bool { return strings.Contains(a, "0.0.0.0") }) {
			t.Errorf("%s: argv %q binds 0.0.0.0", tc.name, argv)
		}
		if !tc.gvisor && (c.SecurityContext.Privileged == nil || !*c.SecurityContext.Privileged) {
			t.Errorf("%s: dind is not privileged", tc.name)
		}
		if tc.gvisor {
			assertGVisorScriptInputs(t, tc.name, &c)
		}
		for _, m := range c.VolumeMounts {
			if !podHasVolume(&pod, m.Name) {
				t.Errorf("%s: mount %q names no volume", tc.name, m.Name)
			}
		}
		if !slices.ContainsFunc(c.VolumeMounts, func(m corev1.VolumeMount) bool {
			return m.MountPath == sessionDataMountPath
		}) {
			t.Errorf("%s: dind does not mount the session disk at /data", tc.name)
		}
	}
}

// GKE Sandbox does not support privileged mode, seccomp, AppArmor, SELinux, No New Privileges, procMount,
// bidirectional mount propagation, sysctls or hostPath.
func assertSandboxAdmits(t *testing.T, name string, pod *corev1.PodSpec) {
	t.Helper()
	if sc := pod.SecurityContext; sc != nil && (sc.SeccompProfile != nil || sc.AppArmorProfile != nil ||
		sc.SELinuxOptions != nil || len(sc.Sysctls) > 0) {
		t.Errorf("%s: pod securityContext %+v", name, sc)
	}
	for _, c := range slices.Concat(pod.InitContainers, pod.Containers) {
		if sc := c.SecurityContext; sc != nil && (sc.Privileged != nil || sc.AllowPrivilegeEscalation != nil ||
			sc.ProcMount != nil || sc.SeccompProfile != nil || sc.AppArmorProfile != nil || sc.SELinuxOptions != nil) {
			t.Errorf("%s: container %q securityContext %+v", name, c.Name, sc)
		}
		for _, m := range c.VolumeMounts {
			if m.MountPropagation != nil && *m.MountPropagation == corev1.MountPropagationBidirectional {
				t.Errorf("%s: container %q mounts %q bidirectionally", name, c.Name, m.MountPath)
			}
		}
	}
	for _, v := range pod.Volumes {
		if v.HostPath != nil {
			t.Errorf("%s: hostPath volume %q", name, v.Name)
		}
	}
}

// poseidon-dind-gvisor.sh runs from the platform mount, SNATs to POD_IP and needs NET_ADMIN for iptables.
func assertGVisorScriptInputs(t *testing.T, name string, c *corev1.Container) {
	t.Helper()
	if !slices.ContainsFunc(c.VolumeMounts, func(m corev1.VolumeMount) bool {
		return m.Name == platformVolumeName && m.MountPath == platformMountPath && m.ReadOnly
	}) {
		t.Errorf("%s: dind mounts %v, want the platform read-only at %s", name, c.VolumeMounts, platformMountPath)
	}
	if !slices.ContainsFunc(c.Env, func(e corev1.EnvVar) bool {
		return e.Name == "POD_IP" && e.ValueFrom != nil && e.ValueFrom.FieldRef.FieldPath == "status.podIP"
	}) {
		t.Errorf("%s: env %v lacks POD_IP from status.podIP", name, c.Env)
	}
	if !slices.Equal(c.SecurityContext.Capabilities.Add,
		[]corev1.Capability{"NET_ADMIN", "NET_RAW", "SYS_ADMIN", "SYS_PTRACE", "SYS_RESOURCE"}) {
		t.Errorf("%s: capabilities %v", name, c.SecurityContext.Capabilities)
	}
}

// The gvisor dind entrypoint ships in the platform, so a gvisor dind pod on any other platform is refused.
func TestSandboxPlatformStale(t *testing.T) {
	for _, tc := range []struct {
		name     string
		mode     DindMode
		profile  string
		platform string
		want     bool
	}{
		{"privileged on an old platform", DindPrivileged, "", "old", false},
		{"gvisor on the operator's platform", DindGVisor, "", "cur", false},
		{"gvisor on an old platform", DindGVisor, "", "old", true},
		{"profiled vessel runs no dind", DindGVisor, "triage", "old", false},
	} {
		r := &VesselReconciler{Platform: VesselPlatformConfig{PlatformImage: "cur", VesselImage: "img", Dind: Dind{Mode: tc.mode}}}
		v := &poseidonv1alpha1.Vessel{Spec: poseidonv1alpha1.VesselSpec{Profile: tc.profile, Image: "img", PlatformImage: tc.platform}}
		if got := r.sandboxPlatformStale(v); got != tc.want {
			t.Errorf("%s: stale %v, want %v", tc.name, got, tc.want)
		}
	}
}

// A mount under $HOME makes the runtime create its missing parents as root, which breaks buildx and docker login.
func TestDindPodSpecMountsNothingUnderAgentHome(t *testing.T) {
	spec := &corev1.PodSpec{Containers: []corev1.Container{{Name: "agent"}}}
	withDindPodSpec(spec, &poseidonv1alpha1.Vessel{}, Dind{}, "registry-pull")
	if len(spec.Containers[0].VolumeMounts) == 0 {
		t.Fatal("agent container got no docker config mount")
	}
	for _, m := range spec.Containers[0].VolumeMounts {
		if strings.HasPrefix(m.MountPath, "/home/agent") {
			t.Fatalf("agent mount %q sits under $HOME", m.MountPath)
		}
	}
}
