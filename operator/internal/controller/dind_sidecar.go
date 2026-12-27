package controller

import (
	"fmt"
	"strconv"

	corev1 "k8s.io/api/core/v1"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/podlayout"
	"github.com/RapidataAI/poseidon-core/pkg/runspec"
)

const (
	defaultDindImage = "docker:29.9.3-dind@sha256:7bf70dcb85c822e3fa6f2d332143e474b99147b9d7b39102b0cfe8b04a7dd61b"

	dindHost     = "tcp://127.0.0.1:2375"
	dindDataName = "dind-data"

	// Default for Dind.MTU: at or below eth0 on common CNIs. A bridge above eth0's MTU black-holes large TLS handshakes.
	defaultDindMTU = 1400
	// Inside GKE Sandbox the inner bridge runs at the MTU the runsc test passed with, not eth0's.
	dindGVisorMTU = "65000"
	// gVisor refuses the relative lowerdirs docker falls back to once an overlay's options near one page, so
	// every path character costs layers: overlay2 under a two-character root runs ~90, the default 36.
	dindGVisorDataRoot = "/d"

	// The env var that points a client container's docker CLI at dindHost.
	dockerHostEnvVar = "DOCKER_HOST"

	// The pull Secret lands outside $HOME; vessel/entrypoint.sh copies it into an
	// agent-owned ~/.docker, since a mount under ~/.docker makes the runtime create that dir as root.
	dindDockerConfigVolumeName = "docker-config"
	dindDockerConfigMountPath  = "/etc/poseidon/docker"

	// The session PVC as the agent sees it; dind mounts it at the same path (addSidecar).
	sessionDataVolumeName = podlayout.SessionDataVolumeName
	sessionDataMountPath  = runspec.DataDir

	gvisorRuntimeClass = "gvisor"
	// vessel/poseidon-dind-gvisor.sh, from the platform tree the gvisor sidecar mounts.
	gvisorDindScript = platformBinDir + "/poseidon-dind-gvisor.sh"
	dindPodIPEnv     = "POD_IP"
)

// DindMode is the deployment's one pod runtime. Privileged dind is root on the node; under gVisor every
// session-shaped pod runs in a sandbox, so its dind is root only inside the sandbox's own kernel.
type DindMode string

const (
	// DindPrivileged runs dockerd as root in a privileged container.
	DindPrivileged DindMode = "privileged"
	// DindGVisor runs every pod with runtimeClassName gvisor and dockerd unprivileged inside it.
	DindGVisor DindMode = "gvisor"
)

// dockerd and runc need these on top of the runtime's defaults; the sandbox, not the set, is the boundary.
var gvisorDindCapabilities = []corev1.Capability{"NET_ADMIN", "NET_RAW", "SYS_ADMIN", "SYS_PTRACE", "SYS_RESOURCE"}

// ParseDindMode reads POSEIDON_DIND_MODE; empty is gvisor, so privileged dind is only ever an explicit choice.
func ParseDindMode(s string) (DindMode, error) {
	switch m := DindMode(s); m {
	case "":
		return DindGVisor, nil
	case DindPrivileged, DindGVisor:
		return m, nil
	}
	return "", fmt.Errorf("dind mode %q: want %s or %s", s, DindPrivileged, DindGVisor)
}

// Dind is the operator's dind sidecar setup; the zero value is privileged on the pinned image.
type Dind struct {
	Mode DindMode
	// Image runs both modes; empty keeps the pinned default.
	Image string
	// MTU of privileged dind's bridges; must not exceed the pod's eth0 MTU. Zero is defaultDindMTU.
	MTU int
}

func (d Dind) sandboxed() bool { return d.Mode == DindGVisor }

// sandbox runs spec under gVisor in that mode, on whatever pool the caller pinned it to.
func (d Dind) sandbox(spec *corev1.PodSpec) {
	if !d.sandboxed() {
		return
	}
	spec.RuntimeClassName = new(gvisorRuntimeClass)
	podlayout.StripSandboxIncompatibleSecurityContext(spec)
}

func (d Dind) mtu() string {
	if d.MTU <= 0 {
		return strconv.Itoa(defaultDindMTU)
	}
	return strconv.Itoa(d.MTU)
}

func (d Dind) image() string {
	if d.Image == "" {
		return defaultDindImage
	}
	return d.Image
}

// addSidecar appends the mode's dind container and its volumes (sharing the session PVC when present);
// the pod runs it only once sandbox has applied the same mode.
func (d Dind) addSidecar(spec *corev1.PodSpec) {
	c := d.privilegedContainer()
	if d.sandboxed() {
		c = d.gvisorContainer()
	}
	if podHasVolume(spec, sessionDataVolumeName) {
		c.VolumeMounts = append(c.VolumeMounts, corev1.VolumeMount{
			Name:      sessionDataVolumeName,
			MountPath: sessionDataMountPath,
		})
	}
	spec.Containers = append(spec.Containers, *c)
	// dockerd's image store: images are re-pulled per pod, never persisted.
	spec.Volumes = append(spec.Volumes, corev1.Volume{
		Name:         dindDataName,
		VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}},
	})
}

// privilegedContainer runs dockerd as root with privileged: true.
func (d Dind) privilegedContainer() *corev1.Container {
	return &corev1.Container{
		Name:  "dind",
		Image: d.image(),
		Env: []corev1.EnvVar{
			// No TLS: dockerd binds loopback only (Args), so nothing outside the pod reaches
			// it. Never bind 0.0.0.0 — any pod in the cluster would get root on the node.
			{Name: "DOCKER_TLS_CERTDIR", Value: ""},
		},
		// The image's entrypoint adds its own tcp://0.0.0.0:2375 unless the first arg is `dockerd`,
		// which clashes with dindHost and leaves the pod unready with every exposed URL dead.
		Args: []string{
			"dockerd",
			"--tls=false",
			"--host=" + dindHost,
			"--host=unix:///var/run/docker.sock",
			// --mtu covers the default bridge, which `docker build` RUN steps use too; compose networks need the opt.
			"--mtu=" + d.mtu(),
			"--default-network-opt=bridge=com.docker.network.driver.mtu=" + d.mtu(),
		},
		SecurityContext: &corev1.SecurityContext{
			Privileged:   boolPtr(true),
			RunAsUser:    int64Ptr(0),
			RunAsNonRoot: boolPtr(false),
			SeccompProfile: &corev1.SeccompProfile{
				Type: corev1.SeccompProfileTypeUnconfined,
			},
		},
		VolumeMounts: []corev1.VolumeMount{
			{Name: dindDataName, MountPath: "/var/lib/docker"},
		},
		Resources: dindResources(),
	}
}

// gvisorContainer runs dockerd unprivileged past the image's entrypoint, whose module probes fail on stderr, under
// docker-init as subreaper; gvisorDindScript adds the SNAT dockerd can't; no --dns, so the pod's resolver.
func (d Dind) gvisorContainer() *corev1.Container {
	return &corev1.Container{
		Name:  "dind",
		Image: d.image(),
		Env: []corev1.EnvVar{
			{Name: dindPodIPEnv, ValueFrom: &corev1.EnvVarSource{
				FieldRef: &corev1.ObjectFieldSelector{FieldPath: "status.podIP"},
			}},
		},
		Command: []string{gvisorDindScript},
		Args: []string{
			"docker-init", "-s", "--", "dind", "dockerd",
			"--tls=false",
			"--host=" + dindHost,
			"--host=unix:///var/run/docker.sock",
			"--iptables=false",
			"--ip6tables=false",
			"--mtu=" + dindGVisorMTU,
			"--default-network-opt=bridge=com.docker.network.driver.mtu=" + dindGVisorMTU,
			"--data-root=" + dindGVisorDataRoot,
			"--feature=containerd-snapshotter=false",
		},
		SecurityContext: &corev1.SecurityContext{
			RunAsUser:    int64Ptr(0),
			RunAsNonRoot: boolPtr(false),
			Capabilities: &corev1.Capabilities{Add: gvisorDindCapabilities},
		},
		VolumeMounts: []corev1.VolumeMount{
			{Name: dindDataName, MountPath: dindGVisorDataRoot},
			{Name: platformVolumeName, MountPath: platformMountPath, ReadOnly: true},
		},
		Resources: dindResources(),
	}
}

func dindResources() corev1.ResourceRequirements {
	return corev1.ResourceRequirements{
		Requests: corev1.ResourceList{
			corev1.ResourceMemory: *mustParseQuantity("128Mi"),
			corev1.ResourceCPU:    *mustParseQuantity("50m"),
		},
		Limits: corev1.ResourceList{
			corev1.ResourceMemory: *mustParseQuantity("4Gi"),
			corev1.ResourceCPU:    *mustParseQuantity("2"),
		},
	}
}

// dindAgentEnv returns the env vars to merge into the agent container so that
// `docker` and `docker compose` CLI calls find the sidecar daemon.
func dindAgentEnv(vessel *poseidonv1alpha1.Vessel) []corev1.EnvVar {
	if !vessel.Spec.DindEnabled() {
		return nil
	}
	return []corev1.EnvVar{
		{Name: dockerHostEnvVar, Value: dindHost},
	}
}

// pullSecrets is a pod's ImagePullSecrets for the configured Secret name, none for "".
func pullSecrets(name string) []corev1.LocalObjectReference {
	if name == "" {
		return nil
	}
	return []corev1.LocalObjectReference{{Name: name}}
}

func dindDockerConfigVolume(secret string) corev1.Volume {
	return corev1.Volume{
		Name: dindDockerConfigVolumeName,
		VolumeSource: corev1.VolumeSource{
			Secret: &corev1.SecretVolumeSource{
				SecretName: secret,
				Items: []corev1.KeyToPath{
					{Key: ".dockerconfigjson", Path: "config.json"},
				},
				DefaultMode: int32Ptr(0o400),
				Optional:    boolPtr(true),
			},
		},
	}
}

// withDindPodSpec adds a DindEnabled vessel's dind sidecar and mounts the dockerconfigjson pullSecret
// into the agent, spec.Containers[0], so `docker pull` from the private registry is authenticated.
func withDindPodSpec(spec *corev1.PodSpec, vessel *poseidonv1alpha1.Vessel, dind Dind, pullSecret string) {
	if !vessel.Spec.DindEnabled() {
		return
	}
	if pullSecret == "" {
		dind.addSidecar(spec)
		return
	}
	if len(spec.Containers) > 0 {
		spec.Containers[0].VolumeMounts = append(spec.Containers[0].VolumeMounts, corev1.VolumeMount{
			Name:      dindDockerConfigVolumeName,
			MountPath: dindDockerConfigMountPath,
			ReadOnly:  true,
		})
	}
	spec.Volumes = append(spec.Volumes, dindDockerConfigVolume(pullSecret))
	dind.addSidecar(spec)
}

// podHasVolume reports whether the pod spec already declares a volume by name.
func podHasVolume(spec *corev1.PodSpec, name string) bool {
	for i := range spec.Volumes {
		if spec.Volumes[i].Name == name {
			return true
		}
	}
	return false
}
