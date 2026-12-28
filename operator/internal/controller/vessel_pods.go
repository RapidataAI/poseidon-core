package controller

import (
	"encoding/json"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/envutil"
	"github.com/RapidataAI/poseidon-core/pkg/harness"
	"github.com/RapidataAI/poseidon-core/pkg/podlayout"
	"github.com/RapidataAI/poseidon-core/pkg/runspec"
	"github.com/RapidataAI/poseidon-core/pkg/vesselspec"
)

const (
	chatSpaceAnnotation   = "poseidon.codes/chat-space"
	safeToEvictAnnotation = "cluster-autoscaler.kubernetes.io/safe-to-evict"
	evictAllowed          = "true"
	evictBlocked          = "false"

	shmVolumeName = "dshm"
	shmMountPath  = "/dev/shm"
	runVolumeName = "poseidon-run"
	runMountPath  = "/run/poseidon"
	dataDirEnvVar = "DATA_DIR"

	// Exceeds K8s's 30s default so preStop checkpointing and dind shutdown complete on drain.
	cliGracePeriodSeconds int64 = 60
)

// Invoked via bash so it does not rely on the script's executable bit.
var cliPreStopCheckpoint = []string{"/bin/bash", platformBinDir + "/poseidon-checkpoint.sh"}

type vesselMachine struct {
	resources    corev1.ResourceRequirements
	scheduling   PodScheduling
	sessionClass string
}

// machineFor resolves spec.machine, falling back to the reconciler's default resources, scheduling, and storage class.
func (r *VesselReconciler) machineFor(vessel *poseidonv1alpha1.Vessel) vesselMachine {
	p, ok := r.Pod.Machines.Lookup(vessel.Spec.Machine)
	if !ok {
		return vesselMachine{resources: agentResources(), scheduling: r.Pod.Scheduling, sessionClass: r.Pod.SessionStorageClass}
	}
	m := vesselMachine{
		resources:    *p.Resources.DeepCopy(),
		scheduling:   PodScheduling{NodeSelector: p.NodeSelector, Tolerations: p.Tolerations},
		sessionClass: r.Pod.SessionStorageClass,
	}
	if p.StorageClass != "" {
		m.sessionClass = p.StorageClass
	}
	return m
}

// pinsToPool gates node-pool pinning on the PVC's storage class so disks on another class never hit FailedAttachVolume.
func pinsToPool(pvcStorageClass, sessionClass string) bool {
	return sessionClass == "" || pvcStorageClass == sessionClass
}

func agentResources() corev1.ResourceRequirements {
	return corev1.ResourceRequirements{
		Requests: corev1.ResourceList{
			corev1.ResourceMemory: *quantityOr(os.Getenv("POSEIDON_AGENT_MEMORY_REQUEST"), defaultAgentMemoryRequest),
			corev1.ResourceCPU:    *quantityOr(os.Getenv("POSEIDON_AGENT_CPU_REQUEST"), defaultAgentCPURequest),
		},
		Limits: corev1.ResourceList{
			corev1.ResourceMemory: *mustParseQuantity("16Gi"),
			corev1.ResourceCPU:    *mustParseQuantity("4"),
		},
	}
}

// buildCliPodFor builds a Vessel's pod, pinning to the vessel pool only when its PVC can attach there.
func (r *VesselReconciler) buildCliPodFor(vessel *poseidonv1alpha1.Vessel, pvcStorageClass string) *corev1.Pod {
	env := []corev1.EnvVar{
		{Name: dataDirEnvVar, Value: sessionDataMountPath},
		// Platform images that predate the removal of spec.mode refuse to boot without it;
		// a pinned vessel can still run one.
		{Name: "POSEIDON_MODE", Value: "cli"},
		{Name: "POSEIDON_AGENT_MODE", Value: vesselspec.AgentModeString(vessel.Spec.AgentMode)},
	}
	if model := vessel.Spec.Model; model != "" {
		env = append(env, corev1.EnvVar{Name: vesselspec.ModelEnvVar, Value: model})
	}
	if effort := vessel.Spec.Effort; effort != "" {
		env = append(env, corev1.EnvVar{Name: vesselspec.EffortEnvVar, Value: string(effort)})
	}
	env = append(env, promptEnv(vessel)...)
	if vessel.Spec.OwnerName != "" {
		env = append(env, corev1.EnvVar{Name: "POSEIDON_USER_NAME", Value: vessel.Spec.OwnerName})
	}
	if vessel.Spec.OwnerID != "" {
		env = append(env, corev1.EnvVar{Name: "POSEIDON_OWNER_ID", Value: vessel.Spec.OwnerID})
	}
	if vessel.Spec.OwnerEmail != "" {
		env = append(env, corev1.EnvVar{Name: "POSEIDON_USER_EMAIL", Value: vessel.Spec.OwnerEmail})
	}
	if vessel.Annotations[chatSpaceAnnotation] != "" {
		env = append(env, corev1.EnvVar{Name: "POSEIDON_CHAT_STREAM", Value: "1"})
	}
	if r.Callbacks.DashboardURL != "" {
		env = append(env, corev1.EnvVar{Name: "POSEIDON_SESSION_URL", Value: r.Callbacks.DashboardURL + "/chat/" + vessel.Name})
	}
	env = append(env, corev1.EnvVar{Name: "POSEIDON_DASHBOARD_QUESTIONS", Value: "1"})
	if vessel.Spec.Profile != "" {
		env = append(env, corev1.EnvVar{Name: "POSEIDON_VESSEL_PROFILE", Value: vessel.Spec.Profile},
			corev1.EnvVar{Name: "POSEIDON_DISABLE_USER_MEMORY", Value: "1"})
	}
	env = append(env, r.agentTelemetryEnv(vessel)...)
	env = append(env, r.orgEnvUserOnlyMasks(vessel)...)
	env = append(env, providerEnv(vessel)...)
	env = append(env, r.buildEnvVars(vessel)...)
	env = append(env, r.agentAuthEnv(vessel)...)
	env = append(env, dindAgentEnv(vessel)...)
	env = append(env, r.exposureEnv(vessel)...)
	env = append(env, r.deploymentEnv(env)...)

	vessel = r.pinnedImages(vessel)
	machine := r.machineFor(vessel)
	connVols := podlayout.ConnectorVolumes(r.Pod.Connectors)
	connMounts := podlayout.ConnectorMounts(r.Pod.Connectors)
	tlsVols := r.exposureTLSVolume(vessel)
	tlsMounts := r.exposureTLSMount(vessel)
	volumes := make([]corev1.Volume, 0, 3+len(connVols)+len(tlsVols))
	volumes = append(volumes,
		podlayout.SessionDataVolume(vessel.Status.PVCName),
		dshmVolume(),
		runVolume(),
	)
	volumes = append(volumes, connVols...)
	volumes = append(volumes, tlsVols...)
	mounts := make([]corev1.VolumeMount, 0, 3+len(connMounts)+len(tlsMounts))
	mounts = append(mounts,
		corev1.VolumeMount{Name: sessionDataVolumeName, MountPath: sessionDataMountPath},
		corev1.VolumeMount{Name: shmVolumeName, MountPath: shmMountPath},
		corev1.VolumeMount{Name: runVolumeName, MountPath: runMountPath},
	)
	mounts = append(mounts, connMounts...)
	mounts = append(mounts, tlsMounts...)

	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:        vessel.Name,
			Namespace:   vessel.Namespace,
			Labels:      r.podLabels(vessel),
			Annotations: interactivePodAnnotations(vessel),
		},
		Spec: corev1.PodSpec{
			RestartPolicy:                 corev1.RestartPolicyNever,
			EnableServiceLinks:            boolPtr(false),
			ServiceAccountName:            runspec.VesselServiceAccount,
			TerminationGracePeriodSeconds: int64Ptr(cliGracePeriodSeconds),
			ImagePullSecrets:              pullSecrets(r.Pod.PullSecret),
			SecurityContext:               podlayout.DefaultPodSecurityContext(),
			Volumes:                       volumes,
			Containers: []corev1.Container{
				{
					Name:    "agent",
					Image:   vessel.Spec.Image,
					Env:     env,
					EnvFrom: r.buildEnvFrom(vessel),
					Ports: []corev1.ContainerPort{
						{Name: "http", ContainerPort: ttydContainerPort, Protocol: corev1.ProtocolTCP},
					},
					VolumeMounts:    mounts,
					SecurityContext: podlayout.RestrictedSecurityContext(),
					Resources:       machine.resources,
					// Ready within a second of the terminal binding; only 30s of failed probes, not three, mark it NotReady.
					ReadinessProbe: &corev1.Probe{
						ProbeHandler: corev1.ProbeHandler{
							TCPSocket: &corev1.TCPSocketAction{Port: intstr.FromInt32(ttydContainerPort)},
						},
						InitialDelaySeconds: 1,
						PeriodSeconds:       1,
						FailureThreshold:    30,
					},
					Lifecycle: &corev1.Lifecycle{
						PreStop: &corev1.LifecycleHandler{
							Exec: &corev1.ExecAction{Command: cliPreStopCheckpoint},
						},
					},
				},
			},
		},
	}
	if vessel.Spec.Profile != "" {
		pod.Spec.AutomountServiceAccountToken = boolPtr(false)
	}
	withDindPodSpec(&pod.Spec, vessel, r.Platform.Dind, r.Pod.PullSecret)
	if !r.Callbacks.RunnerPods {
		withRunnerPodSpec(&pod.Spec, vessel, runnerGateway{service: r.Callbacks.GatewayServiceURL, tls: r.Callbacks.RunnerGatewayURL},
			runnerOrgCA{secret: r.Pod.OrgEnvSecret, keys: r.Pod.OrgCACertKeys}, r.Pod.Connectors)
	}
	withPlatform(&pod.Spec, vessel.Spec.Image, vessel.Spec.PlatformImage, r.Platform.PlatformMount)
	podlayout.WithModules(&pod.Spec, vessel.Spec.Image, vessel.Spec.ModuleImages, r.Platform.PlatformMount, platformInitResources())
	if pinsToPool(pvcStorageClass, machine.sessionClass) {
		machine.scheduling.apply(&pod.Spec)
	}
	r.Platform.Dind.sandbox(&pod.Spec)
	return pod
}

// isForbiddenExtraEnv rejects env var names that would shadow operator-controlled or security-critical settings.
func isForbiddenExtraEnv(name string) bool {
	if name == "" || strings.HasPrefix(name, "SSL_CERT_") {
		return true
	}
	switch name {
	case "PATH", "HOME", "SHELL", "LC_ALL", "IFS", "BASH_ENV", "ENV", "LD_PRELOAD", "LD_LIBRARY_PATH",
		"POSEIDON_AUTH_TOKEN", "POSEIDON_GATEWAY_URL", "POSEIDON_VESSEL_NAME", "POSEIDON_SESSION_URL",
		"POSEIDON_DASHBOARD_QUESTIONS", "POSEIDON_VESSEL_PROFILE", "POSEIDON_DISABLE_USER_MEMORY",
		"POSEIDON_VCS_HOST", "POSEIDON_VCS_DEFAULT_NAMESPACE",
		"POSEIDON_OWNER_ID", "POSEIDON_VCS_ENV_FILE", "POSEIDON_VCS_LOGIN", "POSEIDON_VCS_COAUTHOR_EMAIL", "POSEIDON_COAUTHOR_FILE",
		"POSEIDON_USER_NAME", "POSEIDON_USER_EMAIL", runspec.RunnerConnectorsEnv, podlayout.ModulesEnv, "POSEIDON_HARNESS_ROOTS",
		harnessEnv, "POSEIDON_WRAPPER",
		"CURL_CA_BUNDLE", "REQUESTS_CA_BUNDLE", "NODE_EXTRA_CA_CERTS":
		return true
	}
	return slices.Contains(harness.UserOnlyEnv(), name)
}

// harnessEnv tells the entrypoint which agent CLI to boot.
const harnessEnv = "POSEIDON_HARNESS"

// deploymentEnv is what the vessel entrypoint sets up only for a deployment that configured it.
// ExtraEnv is forwarded to agent containers only (never runnerSidecar), skipping forbidden or existing names.
func (r *VesselReconciler) deploymentEnv(existing ...[]corev1.EnvVar) []corev1.EnvVar {
	var env []corev1.EnvVar
	used := map[string]bool{}
	for _, list := range existing {
		for _, e := range list {
			used[e.Name] = true
		}
	}
	if r.Pod.VCSHost != "" {
		env = append(env, corev1.EnvVar{Name: "POSEIDON_VCS_HOST", Value: r.Pod.VCSHost})
		used["POSEIDON_VCS_HOST"] = true
	}
	if r.Pod.VCSDefaultNamespace != "" {
		env = append(env, corev1.EnvVar{Name: "POSEIDON_VCS_DEFAULT_NAMESPACE", Value: r.Pod.VCSDefaultNamespace})
		used["POSEIDON_VCS_DEFAULT_NAMESPACE"] = true
	}
	for _, e := range r.Pod.ExtraEnv {
		if isForbiddenExtraEnv(e.Name) || used[e.Name] {
			continue
		}
		used[e.Name] = true
		env = append(env, e)
	}
	return env
}

// interactivePodAnnotations sets cluster-autoscaler safe-to-evict (CRD-owned pods otherwise pin nodes forever).
func interactivePodAnnotations(vessel *poseidonv1alpha1.Vessel) map[string]string {
	return map[string]string{
		safeToEvictAnnotation: safeToEvictFor(vessel),
	}
}

// safeToEvictFor blocks voluntary scale-down while busy, seed-turn pending, warm-pinned, or running a write-run.
func safeToEvictFor(vessel *poseidonv1alpha1.Vessel) string {
	if vessel.Status.AnyBusy() || vessel.SeedTurnPending() || vessel.Spec.WarmPinned(time.Now()) ||
		vessel.Status.RunInFlight(time.Now()) {
		return evictBlocked
	}
	return evictAllowed
}

// runVolume holds resolved secrets at /run/poseidon in memory (never on the PVC).
func runVolume() corev1.Volume {
	sizeLimit := resource.MustParse("16Mi")
	return corev1.Volume{
		Name: runVolumeName,
		VolumeSource: corev1.VolumeSource{
			EmptyDir: &corev1.EmptyDirVolumeSource{Medium: corev1.StorageMediumMemory, SizeLimit: &sizeLimit},
		},
	}
}

// dshmVolume provides a 1Gi /dev/shm emptyDir for whatever a session runs; Playwright's Chromium never needs it
// (every launch passes --disable-dev-shm-usage).
func dshmVolume() corev1.Volume {
	sizeLimit := resource.MustParse("1Gi")
	return corev1.Volume{
		Name: shmVolumeName,
		VolumeSource: corev1.VolumeSource{
			EmptyDir: &corev1.EmptyDirVolumeSource{
				Medium:    corev1.StorageMediumMemory,
				SizeLimit: &sizeLimit,
			},
		},
	}
}

func (r *VesselReconciler) podLabels(vessel *poseidonv1alpha1.Vessel) map[string]string {
	labels := map[string]string{
		appNameLabel:   appNameSession,
		managedByLabel: managedByPoseidon,
		vesselLabel:    vessel.Name,
	}
	if vessel.Spec.Profile != "" {
		s := vessel.Spec.Snapshot
		labels[vesselspec.LabelProfile] = vessel.Spec.Profile
		labels[vesselspec.LabelWeb] = strconv.FormatBool(s != nil && s.Profile != nil && s.Profile.Web)
	}
	return labels
}

func (r *VesselReconciler) buildEnvVars(vessel *poseidonv1alpha1.Vessel) []corev1.EnvVar {
	var env []corev1.EnvVar

	for _, cred := range vessel.Spec.CredentialRefs {
		if len(cred.EnvMapping) > 0 {
			for secretKey, envName := range cred.EnvMapping {
				env = append(env, corev1.EnvVar{
					Name: envName,
					ValueFrom: &corev1.EnvVarSource{
						SecretKeyRef: &corev1.SecretKeySelector{
							LocalObjectReference: corev1.LocalObjectReference{Name: cred.SecretRef},
							Key:                  secretKey,
						},
					},
				})
			}
		}
	}

	// poseidon-init boot clones each of these into the workspace.
	if len(vessel.Spec.Repos) > 0 {
		if b, err := json.Marshal(vessel.Spec.Repos); err == nil {
			env = append(env, corev1.EnvVar{Name: "POSEIDON_REPOS", Value: string(b)})
		}
	}

	return env
}

// providerEnv is the agent container's harness env, so both the entrypoint and pod-execs see it.
func providerEnv(vessel *poseidonv1alpha1.Vessel) []corev1.EnvVar {
	h, err := harness.For(string(vessel.Spec.Harness))
	if err != nil {
		return []corev1.EnvVar{{Name: harnessEnv, Value: string(vessel.Spec.Harness)}}
	}
	env := []corev1.EnvVar{{Name: harnessEnv, Value: h.Name()}}
	if pe, ok := h.(harness.PodEnver); ok {
		for _, e := range pe.PodEnv(vessel.Spec.Model) {
			env = append(env, corev1.EnvVar{Name: e.Name, Value: e.Value})
		}
	}
	return env
}

func (r *VesselReconciler) agentTelemetryEnv(vessel *poseidonv1alpha1.Vessel) []corev1.EnvVar {
	id := string(vessel.Spec.Harness)
	if h, err := harness.For(id); err == nil {
		id = h.Name()
	}
	if r.Pod.AgentOTLPEndpoint == "" {
		return nil
	}
	attrs := strings.Join([]string{
		"poseidon.harness=" + id,
		"poseidon.vessel=" + vessel.Name,
		"poseidon.owner=" + strings.ToLower(vessel.Spec.OwnerEmail),
		"poseidon.parent=" + vessel.Spec.ParentRef,
	}, ",")
	env := []corev1.EnvVar{
		{Name: "POSEIDON_AGENT_OTLP_ENDPOINT", Value: r.Pod.AgentOTLPEndpoint},
		{Name: "POSEIDON_AGENT_OTEL_RESOURCE_ATTRIBUTES", Value: attrs},
	}
	if envutil.Bool("POSEIDON_AGENT_OTEL_CAPTURE_CONTENT") {
		env = append(env, corev1.EnvVar{Name: "POSEIDON_AGENT_OTEL_CAPTURE_CONTENT", Value: "1"})
	}
	return env
}

// orgEnvUserOnlyMasks shadows every installed harness's user-only env with "" so a misconfigured
// OrgEnvSecret cannot leak one.
func (r *VesselReconciler) orgEnvUserOnlyMasks(vessel *poseidonv1alpha1.Vessel) []corev1.EnvVar {
	if r.Pod.OrgEnvSecret == "" || vessel.Spec.Profile != "" {
		return nil
	}
	var env []corev1.EnvVar
	for _, name := range harness.UserOnlyEnv() {
		env = append(env, corev1.EnvVar{Name: name, Value: ""})
	}
	return env
}

// buildEnvFrom marks every Secret optional so a retired Secret never blocks a retained Vessel from waking.
func (r *VesselReconciler) buildEnvFrom(vessel *poseidonv1alpha1.Vessel) []corev1.EnvFromSource {
	optional := true
	var envFrom []corev1.EnvFromSource
	if r.Pod.OrgEnvSecret != "" && vessel.Spec.Profile == "" {
		envFrom = append(envFrom, corev1.EnvFromSource{SecretRef: &corev1.SecretEnvSource{
			LocalObjectReference: corev1.LocalObjectReference{Name: r.Pod.OrgEnvSecret}, Optional: &optional,
		}})
	}
	for _, cred := range vessel.Spec.CredentialRefs {
		if len(cred.EnvMapping) == 0 && cred.SecretRef != r.Pod.OrgEnvSecret {
			envFrom = append(envFrom, corev1.EnvFromSource{
				SecretRef: &corev1.SecretEnvSource{
					LocalObjectReference: corev1.LocalObjectReference{Name: cred.SecretRef}, Optional: &optional,
				},
			})
		}
	}
	return envFrom
}

func mustParseQuantity(s string) *resource.Quantity {
	q := resource.MustParse(s)
	return &q
}

// Agent requests used when the env override is unset or unparseable.
const (
	defaultAgentCPURequest    = "2"
	defaultAgentMemoryRequest = "4Gi"
)

// quantityOr parses v, falling back to def when it is empty or unparseable so a
// bad override can never crash the operator.
func quantityOr(v, def string) *resource.Quantity {
	if q, err := resource.ParseQuantity(strings.TrimSpace(v)); err == nil {
		return &q
	}
	return mustParseQuantity(def)
}

func boolPtr(b bool) *bool    { return &b }
func int64Ptr(i int64) *int64 { return &i }
func int32Ptr(i int32) *int32 { return &i }
