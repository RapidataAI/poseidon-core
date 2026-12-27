package podlayout

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/RapidataAI/poseidon-core/pkg/obs"
	"github.com/RapidataAI/poseidon-core/pkg/runspec"
	"github.com/RapidataAI/poseidon-core/pkg/vesselspec"
)

const (
	// DefaultRunLabelKey is the vendor-neutral run-ID label stamped when POSEIDON_RUN_POD_RUN_LABEL is empty.
	DefaultRunLabelKey = "poseidon/run"
	// RunPodConfigVersion is the POSEIDON_RUN_POD_CONFIG_VERSION marker the chart sets in pod mode.
	RunPodConfigVersion = "2"
)

// Reserved label prefixes rejected in ExtraLabels so user labels cannot hijack pod selectors.
const (
	reservedK8sLabelPrefix = "app.kubernetes.io/"
	reservedCRDLabelPrefix = "poseidon.codes/"
)

// EnvGetter reads deployment environment variables; capital Getenv lets hack/check-env-example.sh scan call sites.
type EnvGetter interface {
	Getenv(string) string
}

// EnvFunc adapts a plain lookup function (such as os.Getenv) to EnvGetter.
type EnvFunc func(string) string

func (f EnvFunc) Getenv(key string) string { return f(key) }

// RunPodConfig holds deployment-supplied settings for run pods (vessel.runner.mode: pod) with zero vendor defaults.
type RunPodConfig struct {
	OrgImage              string
	PlatformImage         string
	PlatformMount         PlatformMount
	GatewayURL            string
	StorageClass          string
	NodeSelector          map[string]string
	Tolerations           []corev1.Toleration
	RuntimeClass          string
	SandboxRuntimeClasses []string
	ImagePullSecrets      []string
	RunLabelKey           string
	ExtraLabels           map[string]string
	OrgEnvSecret          string
	OrgCAKeys             []string
	Connectors            []runspec.Connector
	// LogEnv is the gateway's own OTLP log settings, handed to the runner so its logs go the same way.
	LogEnv []corev1.EnvVar
}

// EffectiveRunLabelKey returns RunLabelKey or DefaultRunLabelKey when unset.
func (c RunPodConfig) EffectiveRunLabelKey() string {
	if c.RunLabelKey != "" {
		return c.RunLabelKey
	}
	return DefaultRunLabelKey
}

// ParseRunPodConfig parses and validates the POSEIDON_RUN_POD_* environment contract for pod mode.
func ParseRunPodConfig(env EnvGetter, log *slog.Logger) (RunPodConfig, error) {
	if got := strings.TrimSpace(env.Getenv("POSEIDON_RUN_POD_CONFIG_VERSION")); got != RunPodConfigVersion {
		return RunPodConfig{}, fmt.Errorf(
			"POSEIDON_RUN_POD_CONFIG_VERSION=%q, want %q: deploy the matching Helm chart with or before this gateway",
			got, RunPodConfigVersion)
	}
	cfg := RunPodConfig{
		OrgImage:              strings.TrimSpace(env.Getenv("VESSEL_IMAGE")),
		PlatformImage:         strings.TrimSpace(env.Getenv("POSEIDON_PLATFORM_IMAGE")),
		PlatformMount:         PlatformMount(strings.TrimSpace(env.Getenv("POSEIDON_PLATFORM_MOUNT"))),
		GatewayURL:            strings.TrimSpace(env.Getenv("POSEIDON_RUN_GATEWAY_URL")),
		StorageClass:          strings.TrimSpace(env.Getenv("POSEIDON_SESSION_STORAGE_CLASS")),
		RuntimeClass:          strings.TrimSpace(env.Getenv("POSEIDON_RUN_POD_RUNTIME_CLASS")),
		SandboxRuntimeClasses: parseCSV(env.Getenv("POSEIDON_RUN_POD_SANDBOX_RUNTIME_CLASSES")),
		ImagePullSecrets:      parseCSV(env.Getenv("POSEIDON_RUN_POD_IMAGE_PULL_SECRETS")),
		RunLabelKey:           strings.TrimSpace(env.Getenv("POSEIDON_RUN_POD_RUN_LABEL")),
		OrgEnvSecret:          strings.TrimSpace(env.Getenv("POSEIDON_ORG_ENV_SECRET")),
	}
	if strings.TrimSpace(env.Getenv(obs.OTLPEndpointEnv)) != "" {
		for _, k := range []string{obs.OTLPEndpointEnv, obs.LogsEnabledEnv, obs.LogConsoleEnv} {
			if v := strings.TrimSpace(env.Getenv(k)); v != "" {
				cfg.LogEnv = append(cfg.LogEnv, corev1.EnvVar{Name: k, Value: v})
			}
		}
	}
	caKeys, caErr := ParseOrgCACertKeys(env.Getenv("POSEIDON_ORG_CA_CERT_KEYS"))
	if caErr != nil && log != nil {
		log.Warn("run pods: ignoring rejected org CA cert keys", "err", caErr)
	}
	cfg.OrgCAKeys = caKeys
	if raw := strings.TrimSpace(env.Getenv("POSEIDON_RUN_POD_NODE_SELECTOR")); raw != "" {
		if err := json.Unmarshal([]byte(raw), &cfg.NodeSelector); err != nil {
			return RunPodConfig{}, fmt.Errorf("POSEIDON_RUN_POD_NODE_SELECTOR: %w", err)
		}
	}
	if raw := strings.TrimSpace(env.Getenv("POSEIDON_RUN_POD_TOLERATIONS")); raw != "" {
		if err := json.Unmarshal([]byte(raw), &cfg.Tolerations); err != nil {
			return RunPodConfig{}, fmt.Errorf("POSEIDON_RUN_POD_TOLERATIONS: %w", err)
		}
	}
	if raw := strings.TrimSpace(env.Getenv("POSEIDON_RUN_POD_LABELS")); raw != "" {
		if err := json.Unmarshal([]byte(raw), &cfg.ExtraLabels); err != nil {
			return RunPodConfig{}, fmt.Errorf("POSEIDON_RUN_POD_LABELS: %w", err)
		}
	}
	if raw := strings.TrimSpace(env.Getenv(runspec.RunnerConnectorsEnv)); raw != "" {
		if err := json.Unmarshal([]byte(raw), &cfg.Connectors); err != nil {
			return RunPodConfig{}, fmt.Errorf("%s: %w", runspec.RunnerConnectorsEnv, err)
		}
	}
	if err := validateRunPodConfig(&cfg); err != nil {
		return RunPodConfig{}, err
	}
	return cfg, nil
}

func validateRunPodConfig(c *RunPodConfig) error {
	if c.GatewayURL == "" || c.OrgImage == "" || c.PlatformImage == "" {
		return errors.New("runner mode pod needs POSEIDON_RUN_GATEWAY_URL, VESSEL_IMAGE and POSEIDON_PLATFORM_IMAGE")
	}
	switch c.PlatformMount {
	case "", PlatformMountImage, PlatformMountCopy:
	default:
		return fmt.Errorf("POSEIDON_PLATFORM_MOUNT: invalid value %q (want %q, %q, or empty)",
			c.PlatformMount, PlatformMountImage, PlatformMountCopy)
	}
	for _, s := range c.ImagePullSecrets {
		if errs := validation.IsDNS1123Subdomain(s); len(errs) > 0 {
			return fmt.Errorf("POSEIDON_RUN_POD_IMAGE_PULL_SECRETS: invalid secret name %q: %s", s, strings.Join(errs, "; "))
		}
	}
	if c.RunLabelKey != "" {
		if errs := validation.IsQualifiedName(c.RunLabelKey); len(errs) > 0 {
			return fmt.Errorf("POSEIDON_RUN_POD_RUN_LABEL: invalid label key %q: %s", c.RunLabelKey, strings.Join(errs, "; "))
		}
		if strings.HasPrefix(c.RunLabelKey, reservedK8sLabelPrefix) {
			return fmt.Errorf("POSEIDON_RUN_POD_RUN_LABEL: reserved prefix %q on %q", reservedK8sLabelPrefix, c.RunLabelKey)
		}
		switch c.RunLabelKey {
		case runspec.RunVesselLabel, vesselspec.LabelVessel, vesselspec.LabelProfile, vesselspec.LabelWeb:
			return fmt.Errorf("POSEIDON_RUN_POD_RUN_LABEL: key %q collides with a selector label", c.RunLabelKey)
		}
	}
	effectiveRunLabel := c.EffectiveRunLabelKey()
	for k, v := range c.ExtraLabels {
		if errs := validation.IsQualifiedName(k); len(errs) > 0 {
			return fmt.Errorf("POSEIDON_RUN_POD_LABELS: invalid label key %q: %s", k, strings.Join(errs, "; "))
		}
		if errs := validation.IsValidLabelValue(v); len(errs) > 0 {
			return fmt.Errorf("POSEIDON_RUN_POD_LABELS: invalid label value %q for %q: %s", v, k, strings.Join(errs, "; "))
		}
		if strings.HasPrefix(k, reservedK8sLabelPrefix) ||
			strings.HasPrefix(k, reservedCRDLabelPrefix) || k == effectiveRunLabel {
			return fmt.Errorf("POSEIDON_RUN_POD_LABELS: key %q is reserved", k)
		}
	}
	return nil
}

func parseCSV(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var out []string
	for item := range strings.SplitSeq(raw, ",") {
		if item = strings.TrimSpace(item); item != "" && !slices.Contains(out, item) {
			out = append(out, item)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
