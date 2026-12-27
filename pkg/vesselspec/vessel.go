package vesselspec

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
)

// Canonical spec defaults. Surfaces with a deliberately different default set
// it in their Defaults / Options; everything else inherits these.
const (
	DefaultStorageSize    = "4Gi"
	DefaultTimeoutMinutes = int32(30)
)

// StartupAnnotation is StartupPending from CR creation until the operator records the first
// Ready, so poseidon.vessel.startup.duration gets one sample per vessel and a wake never re-records.
const (
	StartupAnnotation = "poseidon.codes/startup"
	StartupPending    = "pending"
)

// OpenPRLabel marks a vessel with an open PR; the gateway keeps it level with its prs rows and
// the operator retains a labelled vessel for at least its default window, so a late review still lands.
const OpenPRLabel = "poseidon.codes/open-pr"

// TraceparentAnnotation carries the W3C trace context of the request that
// created the vessel, so the operator's vessel.startup span can link back to it
// and one trace runs from a Chat message to a running pod. The operator
// reconciles minutes later, in another process — an annotation survives an
// operator restart and a leader-election handover, which an in-memory
// correlation map would not.
//
// Absent or malformed, the startup span is simply unlinked.
const TraceparentAnnotation = "poseidon.codes/traceparent"

// StartupTraceAnnotation holds the identity of this vessel's `vessel.startup`
// span, in traceparent form, decided by the operator on the first pass that acts
// on a not-yet-Ready vessel. Startup spans many reconcile passes minutes apart,
// so the span cannot be opened up front and held — but its phase spans have to
// end up inside it. Writing the ids down first is what makes that possible
// across passes, across an operator restart, and across a leader-election
// handover.
//
// Written by the operator, not the gateway: only the operator knows when startup
// actually begins. Absent means "not yet decided" (or a vessel from before this
// existed), which yields a childless startup span rather than an error.
const StartupTraceAnnotation = "poseidon.codes/startup-trace"

// Pod labels of a vessel. The vessel Service selects LabelVessel; the profile egress NetworkPolicy selects
// LabelProfile and LabelWeb, so a pod without LabelWeb "true" is cut off from the internet.
const (
	LabelVessel  = "poseidon.codes/vessel"
	LabelProfile = "poseidon.codes/profile"
	LabelWeb     = "poseidon.codes/web"
)

// Defaults is the deployment-level configuration a gateway surface is wired
// with at startup (image, namespace, shared credentials, size/timeout
// policy). Zero values fall back to the package constants above.
type Defaults struct {
	Namespace     string
	Image         string
	PlatformImage string
	// ModuleImages are the running modules' vessel images (Manifest.Vessel), each mounted at /opt/poseidon-modules/<id>.
	ModuleImages   []poseidonv1alpha1.ModuleImage
	CredentialRefs []poseidonv1alpha1.CredentialRef
	StorageSize    string // "" → DefaultStorageSize
	TimeoutMinutes int32  // 0 → DefaultTimeoutMinutes
	// ExposedPorts is stamped on the new vessel; nil on a deployment without session subdomains.
	ExposedPorts []poseidonv1alpha1.ExposedPort
	// RunnerEnabled attaches the write-run sidecar (docs/design/write-access.md); the
	// gateway's create hooks set it while the write-runs module is on.
	RunnerEnabled bool
}

// Options carries the per-request fields for one Vessel. Mode and Name are
// required; everything else has a sensible default.
type Options struct {
	Name      string
	AgentMode poseidonv1alpha1.VesselAgentMode // "" → build
	Model     string
	// Effort is the reasoning effort the session launches with ("" → the model's
	// own default, i.e. no --effort flag).
	Effort poseidonv1alpha1.VesselEffort
	// Machine is the machine profile ("" → standard).
	Machine string
	// Provider selects the model backend; its harness's descriptor decides which pair.
	Provider poseidonv1alpha1.VesselProvider
	// Harness selects the agent binary in the pane; every caller names one, as "" is an unknown harness.
	Harness poseidonv1alpha1.VesselHarness
	Prompt  string
	// PromptImages are the image refs attached to an opening Prompt (id +
	// in-pod path, no bytes). The entrypoint fetches them before launching
	// the agent, so an image-bearing first message still boot-seeds via Prompt
	// instead of the prompt queue.
	PromptImages []poseidonv1alpha1.QueuedImage
	// Chat is the id of the vessel's own chat (spec.chat); the gateway always sets it.
	Chat string

	OwnerID    string
	OwnerName  string
	OwnerEmail string

	Labels      map[string]string
	Annotations map[string]string
	Repos       []poseidonv1alpha1.RepoRef

	// Traceparent is the creating request's W3C trace context, from
	// obs.Traceparent(ctx). Empty (no active span, or tracing disabled) leaves
	// the annotation off entirely rather than writing a placeholder the operator
	// would have to recognise.
	Traceparent string

	// ParentRef / FeatureRef wire this vessel into a feature tree.
	// Set only for spawned children; empty for standalone/root vessels.
	ParentRef  string
	FeatureRef string

	// CredentialRefs replaces Defaults.CredentialRefs when non-nil. The web
	// surface uses this to append the per-user credential Secret to the
	// shared refs.
	CredentialRefs []poseidonv1alpha1.CredentialRef

	// StorageSize / TimeoutMinutes override the deployment defaults when set.
	StorageSize    string
	TimeoutMinutes int32

	// Profile is spec.profile (moduleapi.Profile); a profiled vessel never gets the runner.
	Profile string
	// Snapshot pins the packs the workspace is assembled from; nil is pinned at first boot.
	// Its Image is filled from Defaults.Image when empty.
	Snapshot *poseidonv1alpha1.Snapshot
}

// New assembles a Vessel CR. It owns every cross-surface default — storage
// size, idle timeout, agent-mode fallback, and the standard dev-stack port
// exposures — so the chat, GitHub, web, and CLI paths can't drift apart again.
func New(d Defaults, o Options) *poseidonv1alpha1.Vessel {
	agentMode := o.AgentMode
	if agentMode == "" {
		agentMode = poseidonv1alpha1.VesselAgentModeBuild
	}

	storage := o.StorageSize
	if storage == "" {
		storage = d.StorageSize
	}
	if storage == "" {
		storage = DefaultStorageSize
	}

	timeout := o.TimeoutMinutes
	if timeout == 0 {
		timeout = d.TimeoutMinutes
	}
	if timeout == 0 {
		timeout = DefaultTimeoutMinutes
	}

	creds := o.CredentialRefs
	if creds == nil {
		creds = d.CredentialRefs
	}

	annotations := map[string]string{StartupAnnotation: StartupPending}
	if o.Traceparent != "" {
		annotations[TraceparentAnnotation] = o.Traceparent
	}
	maps.Copy(annotations, o.Annotations)

	snapshot := o.Snapshot
	if snapshot != nil && snapshot.Image == "" {
		snapshot = snapshot.DeepCopy()
		snapshot.Image = d.Image
	}

	return &poseidonv1alpha1.Vessel{
		ObjectMeta: metav1.ObjectMeta{
			Name:        o.Name,
			Namespace:   d.Namespace,
			Labels:      o.Labels,
			Annotations: annotations,
		},
		Spec: poseidonv1alpha1.VesselSpec{
			AgentMode:      agentMode,
			Model:          o.Model,
			Effort:         o.Effort,
			Machine:        o.Machine,
			Provider:       CanonicalProvider(o.Provider),
			Harness:        o.Harness,
			Prompt:         o.Prompt,
			PromptImages:   o.PromptImages,
			Chat:           o.Chat,
			Image:          d.Image,
			PlatformImage:  d.PlatformImage,
			ModuleImages:   d.ModuleImages,
			Repos:          o.Repos,
			CredentialRefs: creds,
			Storage:        &poseidonv1alpha1.VesselStorage{Size: storage},
			TimeoutMinutes: timeout,
			OwnerID:        o.OwnerID,
			OwnerName:      o.OwnerName,
			OwnerEmail:     o.OwnerEmail,
			ParentRef:      o.ParentRef,
			FeatureRef:     o.FeatureRef,
			ExposedPorts:   d.ExposedPorts,
			RunnerEnabled:  d.RunnerEnabled && o.Profile == "",
			Snapshot:       snapshot,
			Profile:        o.Profile,
		},
	}
}

// Exposures is the deployment's dev stack a new vessel requests (JSON in POSEIDON_VESSEL_EXPOSED_PORTS; unset is
// none), and none without a session base domain; the running modules' servers come on top.
func Exposures(baseDomain, devStackJSON string) ([]poseidonv1alpha1.ExposedPort, error) {
	if baseDomain == "" {
		return nil, nil
	}
	var devStack []poseidonv1alpha1.ExposedPort
	if devStackJSON != "" {
		if err := json.Unmarshal([]byte(devStackJSON), &devStack); err != nil {
			return nil, fmt.Errorf("POSEIDON_VESSEL_EXPOSED_PORTS: %w", err)
		}
	}
	var out []poseidonv1alpha1.ExposedPort
	for _, p := range devStack {
		if slices.ContainsFunc(out, func(q poseidonv1alpha1.ExposedPort) bool { return q.Name == p.Name }) {
			continue
		}
		if err := poseidonv1alpha1.ValidateUserExposure(p.Name, p.Port); err != nil {
			return nil, fmt.Errorf("POSEIDON_VESSEL_EXPOSED_PORTS: %w", err)
		}
		out = append(out, p)
	}
	return out, nil
}

// ModuleImageRef is Helm's images.modules reference for module id: every "{id}" in ref names it.
func ModuleImageRef(ref, id string) string {
	return strings.ReplaceAll(ref, "{id}", id)
}
