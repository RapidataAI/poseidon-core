package podlayout

import (
	"fmt"
	"path"
	"regexp"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/RapidataAI/poseidon-core/pkg/runspec"
)

const (
	AppNameLabel            = "app.kubernetes.io/name"
	SessionDataVolumeName   = "session-data"
	SessionCertSecretSuffix = "-tls"
	RunnerContainerName     = "runner"
	RunnerExecVolumeName    = "runner-exec"
	RunnerTokenVolumeName   = "runner-token"
	RunnerCAVolumeName      = "runner-ca"
	RunnerOrgCAVolumeName   = "runner-org-ca"
	RunnerTokenTTLSeconds   = int64(600)
	GatewayURLEnvVar        = "POSEIDON_GATEWAY_URL"
)

// orgCACertKey is the only key shape a runner may project out of the org-env Secret.
var orgCACertKey = regexp.MustCompile(`^POSEIDON_CA_CERT_[A-Z0-9_]+$`)

// ParseOrgCACertKeys reads comma-separated CA cert keys; any key not matching POSEIDON_CA_CERT_* is
// dropped and returned in the error so non-CA secrets are never projected.
func ParseOrgCACertKeys(raw string) ([]string, error) {
	var keys, rejected []string
	for k := range strings.SplitSeq(raw, ",") {
		switch k = strings.TrimSpace(k); {
		case k == "":
		case orgCACertKey.MatchString(k):
			keys = append(keys, k)
		default:
			rejected = append(rejected, k)
		}
	}
	if len(rejected) > 0 {
		return keys, fmt.Errorf("POSEIDON_ORG_CA_CERT_KEYS: not a POSEIDON_CA_CERT_* key: %s", strings.Join(rejected, ", "))
	}
	return keys, nil
}

// SessionDataVolume mounts the vessel's PersistentVolumeClaim as session-data.
func SessionDataVolume(pvcName string) corev1.Volume {
	return corev1.Volume{
		Name: SessionDataVolumeName,
		VolumeSource: corev1.VolumeSource{
			PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: pvcName},
		},
	}
}

// RunnerExecVolume is the 8Mi memory-backed tmpfs the runner stages approved scripts into.
func RunnerExecVolume() corev1.Volume {
	limit := resource.MustParse("8Mi")
	return corev1.Volume{
		Name: RunnerExecVolumeName,
		VolumeSource: corev1.VolumeSource{
			EmptyDir: &corev1.EmptyDirVolumeSource{
				Medium:    corev1.StorageMediumMemory,
				SizeLimit: &limit,
			},
		},
	}
}

// RunnerTokenVolume projects a short-lived ServiceAccount token scoped to runspec.RunnerTokenAudience.
func RunnerTokenVolume() corev1.Volume {
	ttl := RunnerTokenTTLSeconds
	return corev1.Volume{
		Name: RunnerTokenVolumeName,
		VolumeSource: corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{
			Sources: []corev1.VolumeProjection{{ServiceAccountToken: &corev1.ServiceAccountTokenProjection{
				Audience:          runspec.RunnerTokenAudience,
				ExpirationSeconds: &ttl,
				Path:              path.Base(runspec.RunnerTokenFile),
			}}},
		}},
	}
}

// RunnerCAVolume projects only ca.crt from the vessel's session-tls Secret (optional: cert-manager is async).
func RunnerCAVolume(secretName string) corev1.Volume {
	optional := true
	return corev1.Volume{
		Name: RunnerCAVolumeName,
		VolumeSource: corev1.VolumeSource{
			Secret: &corev1.SecretVolumeSource{
				SecretName: secretName,
				Items:      []corev1.KeyToPath{{Key: "ca.crt", Path: path.Base(runspec.SessionCAFile)}},
				Optional:   &optional,
			},
		},
	}
}

// RunnerOrgCAVolume projects only the approved POSEIDON_CA_CERT_* keys from orgEnvSecret.
func RunnerOrgCAVolume(secretName string, keys []string) corev1.Volume {
	optional := true
	items := make([]corev1.KeyToPath, 0, len(keys))
	for _, k := range keys {
		items = append(items, corev1.KeyToPath{Key: k, Path: k})
	}
	return corev1.Volume{
		Name: RunnerOrgCAVolumeName,
		VolumeSource: corev1.VolumeSource{
			Secret: &corev1.SecretVolumeSource{SecretName: secretName, Items: items, Optional: &optional},
		},
	}
}

// RunnerResources returns the shared resource requests and limits for runner containers.
func RunnerResources() corev1.ResourceRequirements {
	return corev1.ResourceRequirements{
		Requests: corev1.ResourceList{
			corev1.ResourceMemory: resource.MustParse("64Mi"),
			corev1.ResourceCPU:    resource.MustParse("25m"),
		},
		Limits: corev1.ResourceList{
			corev1.ResourceMemory: resource.MustParse("2Gi"),
			corev1.ResourceCPU:    resource.MustParse("1"),
		},
	}
}

// ConnectorVolumeName returns the canonical volume name for the index-th deduplicated connector ConfigMap.
func ConnectorVolumeName(index int) string {
	return fmt.Sprintf("conn-%d", index)
}

// ConnectorVolumes returns deduplicated optional ConfigMap volumes for configured runner connectors.
func ConnectorVolumes(connectors []runspec.Connector) []corev1.Volume {
	var out []corev1.Volume
	seen := map[string]bool{}
	optional := true
	idx := 0
	for _, c := range connectors {
		if c.ConfigMap == "" || c.MountPath == "" || seen[c.ConfigMap] {
			continue
		}
		seen[c.ConfigMap] = true
		out = append(out, corev1.Volume{
			Name: ConnectorVolumeName(idx),
			VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{
				LocalObjectReference: corev1.LocalObjectReference{Name: c.ConfigMap},
				Optional:             &optional,
			}},
		})
		idx++
	}
	return out
}

// ConnectorMounts returns read-only VolumeMounts matching ConnectorVolumes.
func ConnectorMounts(connectors []runspec.Connector) []corev1.VolumeMount {
	var out []corev1.VolumeMount
	seen := map[string]bool{}
	idx := 0
	for _, c := range connectors {
		if c.ConfigMap == "" || c.MountPath == "" || seen[c.ConfigMap] {
			continue
		}
		seen[c.ConfigMap] = true
		out = append(out, corev1.VolumeMount{
			Name: ConnectorVolumeName(idx), MountPath: c.MountPath, ReadOnly: true,
		})
		idx++
	}
	return out
}
