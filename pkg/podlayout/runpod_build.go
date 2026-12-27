package podlayout

import (
	"encoding/json"
	"maps"
	"path"
	"slices"
	"strconv"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/RapidataAI/poseidon-core/pkg/runspec"
)

// RunPodPlacement holds the scheduling/runtime fields that vary per run-pod launch.
type RunPodPlacement struct {
	Node         string
	Tolerations  []corev1.Toleration
	RuntimeClass string
	Sandboxed    bool
}

// BuildRunPod builds the canonical pod-mode write-run Pod for runID against vesselName's PVC.
// Shared by write-runs (creation) and k8sguard (exact spec verification).
func BuildRunPod(
	cfg RunPodConfig, runID int64, namespace, podName, vesselName, pvcName, vesselProfile string, at RunPodPlacement,
) *corev1.Pod {
	volumes := []corev1.Volume{
		SessionDataVolume(pvcName),
		RunnerExecVolume(),
		RunnerTokenVolume(),
		RunnerCAVolume(vesselName + SessionCertSecretSuffix),
	}
	mounts := []corev1.VolumeMount{
		{Name: SessionDataVolumeName, MountPath: runspec.DataDir},
		{Name: RunnerExecVolumeName, MountPath: runspec.ExecDir},
		{Name: RunnerTokenVolumeName, MountPath: path.Dir(runspec.RunnerTokenFile), ReadOnly: true},
		{Name: RunnerCAVolumeName, MountPath: path.Dir(runspec.SessionCAFile), ReadOnly: true},
	}
	volumes = append(volumes, ConnectorVolumes(cfg.Connectors)...)
	mounts = append(mounts, ConnectorMounts(cfg.Connectors)...)
	// A profile vessel's agent gets no org env, so its runs trust no org CA either.
	if cfg.OrgEnvSecret != "" && len(cfg.OrgCAKeys) > 0 && vesselProfile == "" {
		volumes = append(volumes, RunnerOrgCAVolume(cfg.OrgEnvSecret, cfg.OrgCAKeys))
		mounts = append(mounts, corev1.VolumeMount{
			Name: RunnerOrgCAVolumeName, MountPath: runspec.OrgCADir, ReadOnly: true,
		})
	}

	security := DefaultPodSecurityContext()

	runnerEnv := []corev1.EnvVar{
		{Name: GatewayURLEnvVar, Value: cfg.GatewayURL},
	}
	runnerEnv = append(runnerEnv, cfg.LogEnv...)
	if len(cfg.Connectors) > 0 {
		if raw, err := json.Marshal(cfg.Connectors); err == nil {
			runnerEnv = append(runnerEnv, corev1.EnvVar{Name: runspec.RunnerConnectorsEnv, Value: string(raw)})
		}
	}

	labels := make(map[string]string, len(cfg.ExtraLabels)+3)
	maps.Copy(labels, cfg.ExtraLabels)
	// Required system labels are stamped last and never include the vessel Service selector.
	labels[AppNameLabel] = runspec.RunPodApp
	labels[cfg.EffectiveRunLabelKey()] = strconv.FormatInt(runID, 10)
	labels[runspec.RunVesselLabel] = vesselName

	var pullSecrets []corev1.LocalObjectReference
	if len(cfg.ImagePullSecrets) > 0 {
		pullSecrets = make([]corev1.LocalObjectReference, len(cfg.ImagePullSecrets))
		for i, s := range cfg.ImagePullSecrets {
			pullSecrets[i] = corev1.LocalObjectReference{Name: s}
		}
	}

	falseVal := false
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: podName, Namespace: namespace, Labels: labels},
		Spec: corev1.PodSpec{
			RestartPolicy:                corev1.RestartPolicyNever,
			ServiceAccountName:           runspec.RunServiceAccount,
			AutomountServiceAccountToken: &falseVal,
			EnableServiceLinks:           &falseVal,
			ImagePullSecrets:             pullSecrets,
			Tolerations:                  slices.Clone(at.Tolerations),
			SecurityContext:              security,
			Volumes:                      volumes,
			Containers: []corev1.Container{{
				Name:            RunnerContainerName,
				Image:           cfg.OrgImage,
				Command:         []string{PlatformBinDir + "/poseidon-runner", "--run", strconv.FormatInt(runID, 10)},
				Env:             runnerEnv,
				VolumeMounts:    mounts,
				SecurityContext: RestrictedSecurityContext(),
				Resources:       RunnerResources(),
			}},
		},
	}
	// Reuse RunnerResources on copy-mode init so effective pod requests and limits stay unchanged.
	WithPlatform(&pod.Spec, cfg.OrgImage, cfg.PlatformImage, cfg.PlatformMount, RunnerResources())
	if at.RuntimeClass != "" {
		rc := at.RuntimeClass
		pod.Spec.RuntimeClassName = &rc
	}
	if at.Sandboxed {
		StripSandboxIncompatibleSecurityContext(&pod.Spec)
	}
	if at.Node == "" {
		pod.Spec.NodeSelector = maps.Clone(cfg.NodeSelector)
	} else {
		pod.Spec.Affinity = &corev1.Affinity{NodeAffinity: &corev1.NodeAffinity{
			RequiredDuringSchedulingIgnoredDuringExecution: &corev1.NodeSelector{
				NodeSelectorTerms: []corev1.NodeSelectorTerm{{MatchFields: []corev1.NodeSelectorRequirement{{
					Key: "metadata.name", Operator: corev1.NodeSelectorOpIn, Values: []string{at.Node},
				}}}},
			},
		}}
	}
	return pod
}

// MatchesRunPodSpec reports whether gotLabels and got match the canonical run pod built by BuildRunPod
// for expected placement, leaving only Tolerations free to vary.
func MatchesRunPodSpec(
	cfg RunPodConfig, runID int64, namespace, podName, vesselName, pvcName, vesselProfile string,
	gotLabels map[string]string, got *corev1.PodSpec, expected RunPodPlacement,
) bool {
	if got == nil || cfg.OrgImage == "" || cfg.PlatformImage == "" || cfg.GatewayURL == "" || pvcName == "" {
		return false
	}
	want := BuildRunPod(cfg, runID, namespace, podName, vesselName, pvcName, vesselProfile, expected)
	if !maps.Equal(gotLabels, want.Labels) {
		return false
	}
	if !hasSafeRunPodIsolation(got) || !hasExpectedRunPodDefaults(got, &want.Spec) {
		return false
	}
	return equality.Semantic.DeepEqual(got.RuntimeClassName, want.Spec.RuntimeClassName) &&
		maps.Equal(got.NodeSelector, want.Spec.NodeSelector) &&
		equality.Semantic.DeepEqual(got.Affinity, want.Spec.Affinity) &&
		equality.Semantic.DeepEqual(got.ImagePullSecrets, want.Spec.ImagePullSecrets) &&
		equality.Semantic.DeepEqual(got.Volumes, want.Spec.Volumes) &&
		equality.Semantic.DeepEqual(got.SecurityContext, want.Spec.SecurityContext) &&
		equality.Semantic.DeepEqual(got.InitContainers, want.Spec.InitContainers) &&
		equality.Semantic.DeepEqual(got.Containers, want.Spec.Containers)
}

func hasSafeRunPodIsolation(got *corev1.PodSpec) bool {
	if got.HostPID || got.HostIPC || got.HostNetwork ||
		(got.ShareProcessNamespace != nil && *got.ShareProcessNamespace) ||
		len(got.HostAliases) > 0 || got.DNSConfig != nil ||
		(got.DNSPolicy != "" && got.DNSPolicy != corev1.DNSClusterFirst) {
		return false
	}
	if got.NodeName != "" || got.SchedulerName != "" || got.PriorityClassName != "" ||
		got.Priority != nil || len(got.Overhead) > 0 ||
		(got.PreemptionPolicy != nil && *got.PreemptionPolicy != corev1.PreemptLowerPriority) {
		return false
	}
	return got.Hostname == "" && got.Subdomain == "" && got.HostUsers == nil &&
		len(got.ResourceClaims) == 0 && len(got.TopologySpreadConstraints) == 0 &&
		len(got.SchedulingGates) == 0 && got.Resources == nil && len(got.EphemeralContainers) == 0
}

func hasExpectedRunPodDefaults(got, want *corev1.PodSpec) bool {
	return got.RestartPolicy == want.RestartPolicy &&
		got.ServiceAccountName == want.ServiceAccountName &&
		(got.DeprecatedServiceAccount == "" || got.DeprecatedServiceAccount == want.ServiceAccountName) &&
		got.AutomountServiceAccountToken != nil && !*got.AutomountServiceAccountToken &&
		got.EnableServiceLinks != nil && !*got.EnableServiceLinks
}
