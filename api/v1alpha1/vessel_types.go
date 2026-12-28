/*
Copyright 2026 Rapidata AG.
SPDX-License-Identifier: MIT
*/

package v1alpha1

import (
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// VesselAgentMode controls the agent's permission posture: "build" (default) edits freely,
// "plan" starts in read-only planning mode (`--permission-mode plan`).
// +kubebuilder:validation:Enum=build;plan
type VesselAgentMode string

const (
	VesselAgentModeBuild VesselAgentMode = "build"
	VesselAgentModePlan  VesselAgentMode = "plan"
)

// VesselEffort sets the harness's `--effort` dial; empty uses the model default.
// "ultracode" is xhigh plus standing multi-agent orchestration permission.
// +kubebuilder:validation:Enum="";low;medium;high;xhigh;max;ultracode
type VesselEffort string

const (
	VesselEffortLow       VesselEffort = "low"
	VesselEffortMedium    VesselEffort = "medium"
	VesselEffortHigh      VesselEffort = "high"
	VesselEffortXHigh     VesselEffort = "xhigh"
	VesselEffortMax       VesselEffort = "max"
	VesselEffortUltracode VesselEffort = "ultracode"
)

// VesselHarness selects the agent binary in the vessel's tmux pane; empty is an unknown harness.
// The gateway refuses an id no module declares and a harness x provider pair its descriptor does not.
// +kubebuilder:validation:Pattern=`^[a-z][a-z0-9]*(-[a-z0-9]+)*$`
// +kubebuilder:validation:MaxLength=63
type VesselHarness string

// VesselProvider selects the model backend; the harness's descriptor decides which pairs run. The
// default is moduleapi.NativeProvider, a harness reaching its model through no provider proxy.
// +kubebuilder:validation:Pattern=`^[a-z][a-z0-9]*(-[a-z0-9]+)*$`
// +kubebuilder:validation:MaxLength=63
type VesselProvider string

// VesselStorage configures persistent storage for interactive sessions.
type VesselStorage struct {
	// size is the PVC storage request (e.g. "4Gi"), grown online up to a 50Gi cap via
	// /agent/resize; some cloud disk types refuse volumes under 4Gi, so the default stays there.
	// +optional
	// +kubebuilder:default="4Gi"
	Size string `json:"size,omitempty"`

	// storageClass for the PVC. If empty, uses the cluster default.
	// +optional
	StorageClass string `json:"storageClass,omitempty"`
}

// VesselSpec defines the desired state of Vessel.
type VesselSpec struct {
	// model is passed to the harness verbatim; empty uses the harness default.
	// +optional
	Model string `json:"model,omitempty"`

	// effort is the launch-time `--effort` dial; empty uses the model default.
	// +optional
	Effort VesselEffort `json:"effort,omitempty"`

	// machine names the profile ("standard" or chart vessel.machineProfiles); applied on next pod create.
	// +optional
	// +kubebuilder:default="standard"
	Machine string `json:"machine,omitempty"`

	// provider selects the model backend; the default is the native provider, stored on CRs: never change it.
	// +optional
	// +kubebuilder:default="claude"
	Provider VesselProvider `json:"provider,omitempty"`

	// harness selects the agent binary in the tmux pane; orthogonal to provider. Every vessel names one:
	// empty is an unknown harness, whose pod fails its boot and whose prompts the operator holds.
	// +optional
	Harness VesselHarness `json:"harness,omitempty"`

	// agentMode selects "build" (default) or read-only "plan" permission posture.
	// +optional
	// +kubebuilder:default="build"
	AgentMode VesselAgentMode `json:"agentMode,omitempty"`

	// prompt is the opening prompt staged by the entrypoint for the initial launch.
	// +optional
	Prompt string `json:"prompt,omitempty"`

	// promptImages are attachment refs (id + in-pod path, no bytes) fetched by the entrypoint before launch.
	// +optional
	PromptImages []QueuedImage `json:"promptImages,omitempty"`

	// chat is the id of the chat spec.prompt opens. Empty: the vessel hosts no chat.
	// +optional
	Chat string `json:"chat,omitempty"`

	// image is the agent pod's image; the gateway sets the deployment's vessel image at spawn.
	// +optional
	Image string `json:"image,omitempty"`

	// platformImage is the poseidon-platform image mounted read-only at /opt/poseidon.
	// Set at spawn and moved with image to the operator's current ones on wake (repinOnWake); empty runs those.
	// +optional
	PlatformImage string `json:"platformImage,omitempty"`

	// moduleImages are the enabled modules' vessel images, each mounted read-only at /opt/poseidon-modules/<id>.
	// Stamped at spawn and moved with platformImage on wake; empty mounts none.
	// +optional
	// +listType=map
	// +listMapKey=id
	// +kubebuilder:validation:MaxItems=32
	ModuleImages []ModuleImage `json:"moduleImages,omitempty"`

	// snapshot pins the packs this vessel's workspace is assembled from, resolved at spawn and
	// re-pinned only by Update packs. Empty until the gateway pins it, at spawn or at first boot.
	// +optional
	Snapshot *Snapshot `json:"snapshot,omitempty"`

	// repos is an optional list of git repositories to pre-clone.
	// If empty, the agent decides from its rules' repository catalog.
	// +optional
	Repos []RepoRef `json:"repos,omitempty"`

	// credentialRefs lists Kubernetes Secrets to mount into the agent pod.
	// +optional
	CredentialRefs []CredentialRef `json:"credentialRefs,omitempty"`

	// timeoutMinutes is the idle timeout before sleep (capped at 24h so warm chat pods fit).
	// +optional
	// +kubebuilder:default=30
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=1440
	TimeoutMinutes int32 `json:"timeoutMinutes,omitempty"`

	// storage configures the session's persistent volume.
	// +optional
	Storage *VesselStorage `json:"storage,omitempty"`

	// exposedPorts publishes pod ports on {name}.{vessel}.{baseDomain} (requires SESSION_CERT_ISSUER).
	// +optional
	// +kubebuilder:validation:MaxItems=10
	// +kubebuilder:validation:XValidation:rule="self.all(p, !(p.port in [2375, 3000, 7681]) && (p.port != 8931 || (p.name == 'code' && (!has(p.sso) || p.sso == true))) && (p.port != 8930 || p.name == 'recording'))",message="ports 2375, 3000, 7681, 8930 and 8931 are reserved for the session pod"
	// +kubebuilder:validation:XValidation:rule="self.all(p, p.name != 'www' && (p.name != 'code' || (p.port == 8931 && (!has(p.sso) || p.sso == true))) && (p.name != 'recording' || p.port == 8930) && !p.name.startsWith('session-') && !p.name.startsWith('ves-') && !p.name.startsWith('node-') && !p.name.startsWith('t-') && !p.name.startsWith('cli-'))",message="exposure name is reserved"
	ExposedPorts []ExposedPort `json:"exposedPorts,omitempty"`

	// ownerID is the users.id the vessel works for: every ownership check compares it, and an empty one
	// is nobody's. The gateway always sets it.
	// +optional
	OwnerID string `json:"ownerID,omitempty"`

	// ownerName is the owner's display name.
	// +optional
	OwnerName string `json:"ownerName,omitempty"`

	// ownerEmail is the owner's contact email, for display and commit co-authorship only.
	// +optional
	OwnerEmail string `json:"ownerEmail,omitempty"`

	// parentRef is the spawning Vessel's name (empty for a root); set server-side only.
	// +optional
	ParentRef string `json:"parentRef,omitempty"`

	// featureRef is the root Vessel name shared by every node of one feature tree.
	// +optional
	FeatureRef string `json:"featureRef,omitempty"`

	// keepWarm pins the pod awake indefinitely, skipping idle-sleep.
	// +optional
	KeepWarm bool `json:"keepWarm,omitempty"`

	// keepWarmUntil pins the vessel awake until this deadline.
	// +optional
	KeepWarmUntil *metav1.Time `json:"keepWarmUntil,omitempty"`

	// retainUntil keeps the slept vessel and its PVC until this instant even past the retention window.
	// +optional
	RetainUntil *metav1.Time `json:"retainUntil,omitempty"`

	// runnerEnabled attaches the write-run sidecar (docs/design/write-access.md), letting this
	// session execute scripts a human approved; the gateway sets it while write-runs is on.
	// +optional
	RunnerEnabled bool `json:"runnerEnabled,omitempty"`

	// profile narrows a module-spawned vessel to one job (moduleapi.Profile): no shared or org
	// credentials, Kubernetes token, memory, runner or Docker, and only the profile's /agent routes.
	// +optional
	Profile string `json:"profile,omitempty"`
}

// WarmPinned reports whether the vessel is pinned awake at now — either
// indefinitely (keepWarm) or until keepWarmUntil.
func (s VesselSpec) WarmPinned(now time.Time) bool {
	if s.KeepWarm {
		return true
	}
	return s.KeepWarmUntil != nil && now.Before(s.KeepWarmUntil.Time)
}

// DindEnabled reports whether the Docker-in-Docker sidecar is attached: every vessel but a profiled one.
func (s VesselSpec) DindEnabled() bool {
	return s.Profile == ""
}

// ModuleImage is one module's vessel image (moduleapi.Manifest.Vessel).
type ModuleImage struct {
	// id is the module's manifest id, the directory it mounts at.
	// +required
	// +kubebuilder:validation:Pattern=`^[a-z][a-z0-9]*(-[a-z0-9]+)*$`
	// +kubebuilder:validation:MaxLength=40
	ID string `json:"id"`

	// image is the reference the pod pulls.
	// +required
	// +kubebuilder:validation:MinLength=1
	Image string `json:"image"`
}

// ExposedPort publishes a pod netns port on {name}.{vessel}.{baseDomain} behind a per-vessel wildcard cert,
// or under protocol tcp as itself on the vessel's own address, {vessel}.{tcpDomain}:{port}.
// +kubebuilder:validation:XValidation:rule="!has(self.protocol) || self.protocol != 'tcp' || (has(self.sso) && !self.sso)",message="a TCP exposure cannot have sso"
type ExposedPort struct {
	// name is the subdomain label, e.g. "api" → api.{vessel}.{baseDomain}.
	// +required
	// +kubebuilder:validation:Pattern=`^[a-z]([-a-z0-9]{0,14}[a-z0-9])?$`
	Name string `json:"name"`

	// port in the pod netns to expose; 2375, 3000, and 7681 are reserved.
	// +required
	// +kubebuilder:validation:Minimum=1024
	// +kubebuilder:validation:Maximum=65535
	Port int32 `json:"port"`

	// sso gates the subdomain behind gateway OIDC auth (default true); set false for cross-origin XHR/CORS.
	// +optional
	// +kubebuilder:default=true
	SSO *bool `json:"sso,omitempty"`

	// protocol is http (default) or tcp.
	// +optional
	// +kubebuilder:validation:Enum=http;tcp
	Protocol string `json:"protocol,omitempty"`
}

// Exposure protocols; an empty one is HTTP.
const (
	ProtocolHTTP = "http"
	ProtocolTCP  = "tcp"
)

// TCP reports whether the port is reached directly instead of through an HTTP route.
func (e ExposedPort) TCP() bool { return e.Protocol == ProtocolTCP }

// SSOEnabled reports whether the exposure requires gateway OIDC auth (default true).
func (e ExposedPort) SSOEnabled() bool {
	return e.SSO == nil || *e.SSO
}

// RepoRef references a git repository to clone.
type RepoRef struct {
	// +required
	URL string `json:"url"`

	// branch to clone; empty uses the default branch.
	// +optional
	Branch string `json:"branch,omitempty"`
}

// CredentialRef references a Kubernetes Secret to inject into the agent pod.
type CredentialRef struct {
	// +required
	SecretRef string `json:"secretRef"`

	// envMapping maps Secret keys to env var names; empty injects all keys verbatim.
	// +optional
	EnvMapping map[string]string `json:"envMapping,omitempty"`
}

// VesselPhase is the operator-owned pod lifecycle phase.
// +kubebuilder:validation:Enum=Running;Sleeping;Failed
type VesselPhase string

const (
	VesselPhaseRunning  VesselPhase = "Running"
	VesselPhaseSleeping VesselPhase = "Sleeping" // pod deleted, PVC retained; wakes on activity
	VesselPhaseFailed   VesselPhase = "Failed"
)

// VesselActivity reports whether the agent is mid-turn (busy), blocked on a user (waiting), or idle.
// Orthogonal to Phase and WorkState; empty means unknown (rendered as not busy).
// +kubebuilder:validation:Enum=busy;idle;waiting
type VesselActivity string

const (
	VesselActivityBusy    VesselActivity = "busy"
	VesselActivityIdle    VesselActivity = "idle"
	VesselActivityWaiting VesselActivity = "waiting"
)

// VesselTurnReason classifies how the last turn ended on an idle transition (defaults to completed).
type VesselTurnReason string

const (
	VesselTurnCompleted   VesselTurnReason = "completed"
	VesselTurnError       VesselTurnReason = "error"
	VesselTurnInterrupted VesselTurnReason = "interrupted"
)

// WaitKind constants classify a waiting session so the UI renders the matching control.
const (
	WaitKindPlan           = "plan"
	WaitKindDeliveryFailed = "delivery-failed"
	WaitKindDialog         = "dialog"
)

// VesselPendingQuestion is one AskUserQuestion or relayed TUI dialog waiting on user input.
type VesselPendingQuestion struct {
	ID string `json:"id"`
	// sessionKey is the pane that asked ("" = the base pane).
	// +optional
	SessionKey string           `json:"sessionKey,omitempty"`
	Questions  []VesselQuestion `json:"questions"`
	// +optional
	AskedAt metav1.Time `json:"askedAt,omitempty"`
	// dialog marks a modal TUI dialog answered via QueuedPrompt.SelectOption instead of a follow-up prompt.
	// +optional
	Dialog bool `json:"dialog,omitempty"`
}

// VesselQuestion mirrors one entry of AskUserQuestion's `questions[]`.
type VesselQuestion struct {
	Question string `json:"question"`
	// +optional
	Header string `json:"header,omitempty"`
	// +optional
	MultiSelect bool `json:"multiSelect,omitempty"`
	// options are selectable choices; empty means free-text.
	// +optional
	Options []VesselQuestionOption `json:"options,omitempty"`
}

// VesselQuestionOption is one selectable choice for a VesselQuestion.
type VesselQuestionOption struct {
	Label string `json:"label"`
	// +optional
	Description string `json:"description,omitempty"`
	// preview is optional markdown rendered beside the choice.
	// +optional
	Preview string `json:"preview,omitempty"`
}

// QueuedPrompt is one message or control action awaiting operator delivery into a cli vessel.
// State walks Pending → Submitted → Observed; entries leave the queue only at Observed.
type QueuedPrompt struct {
	// +optional
	ID     string `json:"id,omitempty"`
	Prompt string `json:"prompt"`
	// sessionKey is the pane the prompt goes to ("" = the base pane).
	// +optional
	SessionKey string `json:"sessionKey,omitempty"`
	// +optional
	Source string `json:"source,omitempty"`
	// images are attachment refs (id + in-pod path, no bytes) fetched by the operator before delivery.
	// +optional
	Images []QueuedImage `json:"images,omitempty"`
	// +optional
	QueuedAt metav1.Time `json:"queuedAt,omitempty"`
	// interrupt drops undelivered prompts queued ahead of it for the same session and sends Escape.
	// +optional
	Interrupt bool `json:"interrupt,omitempty"`
	// approve answers the ExitPlanMode plan-review dialog (best-effort, never retried).
	// +optional
	Approve bool `json:"approve,omitempty"`
	// selectOption picks the 0-based option of a relayed modal TUI dialog (best-effort, never retried).
	// +optional
	SelectOption *int32 `json:"selectOption,omitempty"`
	// compact triggers context compaction (best-effort, never retried).
	// +optional
	Compact bool `json:"compact,omitempty"`
	// attempts counts delivery tries started, stamped before each exec so crashes still count toward the cap.
	// +optional
	Attempts int32 `json:"attempts,omitempty"`
	// state tracks delivery progress (empty reads as Pending).
	// +optional
	State PromptState `json:"state,omitempty"`
}

// PromptState tracks one queue entry; entries leave the queue only at Observed, never Submitted.
// +kubebuilder:validation:Enum=Pending;Submitted;Observed;Completed
type PromptState string

const (
	PromptPending   PromptState = "Pending"
	PromptSubmitted PromptState = "Submitted" // written before exec so retries confirm instead of re-sending
	PromptObserved  PromptState = "Observed"  // prompt entered the conversation; safe to dequeue
	PromptCompleted PromptState = "Completed"
)

// Delivered reports whether the prompt entered the conversation and may be dequeued.
func (p QueuedPrompt) Delivered() bool {
	return p.State == PromptObserved || p.State == PromptCompleted
}

// NeedsConfirmation reports whether an earlier pass handed this entry over with unknown outcome.
func (p QueuedPrompt) NeedsConfirmation() bool { return p.State == PromptSubmitted }

// QueuedImage references one attachment by ID and in-pod Path (no bytes stored in etcd).
type QueuedImage struct {
	ID   string `json:"id"`
	Path string `json:"path"`
}

// QueuedRun is one write-run dispatch drained at-most-once; carries only RunID (never scripts/creds).
type QueuedRun struct {
	RunID int64 `json:"runID"`
	// +optional
	QueuedAt metav1.Time `json:"queuedAt,omitempty"`
}

// QueuedRetitle is one requested retitle, drained at-most-once into the in-pod title pass.
type QueuedRetitle struct {
	// sessionKey is the pane whose chat is retitled ("" = the base pane).
	// +optional
	SessionKey string `json:"sessionKey,omitempty"`
	Digest     string `json:"digest"`
	// +optional
	QueuedAt metav1.Time `json:"queuedAt,omitempty"`
}

// SchedulingReason classifies a VesselSchedulingIssue.
// +kubebuilder:validation:Enum=VolumeZone;Capacity;GPU;Other
type SchedulingReason string

const (
	// SchedulingReasonVolumeZone: the session's disk pins it to a zone with no room.
	SchedulingReasonVolumeZone SchedulingReason = "VolumeZone"
	// SchedulingReasonCapacity: no node has the CPU or memory the pod requests.
	SchedulingReasonCapacity SchedulingReason = "Capacity"
	// SchedulingReasonGPU: the pod needs a GPU and no GPU node is free.
	SchedulingReasonGPU SchedulingReason = "GPU"
	// SchedulingReasonOther: unschedulable for any other reason.
	SchedulingReasonOther SchedulingReason = "Other"
)

// VesselSchedulingIssue is the scheduler's verdict on a pod it cannot place.
type VesselSchedulingIssue struct {
	Reason SchedulingReason `json:"reason"`

	// detail is the scheduler's own PodScheduled message.
	// +optional
	Detail string `json:"detail,omitempty"`

	// since is when the session first became unschedulable.
	Since metav1.Time `json:"since"`
}

// VesselStatus defines the observed state of Vessel.
type VesselStatus struct {
	// +optional
	Phase VesselPhase `json:"phase,omitempty"`

	// chats is each chat's live state, keyed by chat id; spec.chat's entry may be absent until it has state.
	// +optional
	Chats map[string]VesselChat `json:"chats,omitempty"`

	// pendingQuestions holds open AskUserQuestion / relayed-dialog prompts for the dashboard.
	// +optional
	PendingQuestions []VesselPendingQuestion `json:"pendingQuestions,omitempty"`

	// +optional
	PodName string `json:"podName,omitempty"`

	// +optional
	URL string `json:"url,omitempty"`

	// exposedURLs maps spec.exposedPorts names to public URLs.
	// +optional
	ExposedURLs map[string]string `json:"exposedURLs,omitempty"`

	// +optional
	PVCName string `json:"pvcName,omitempty"`

	// authTokenSecret names the per-Vessel Secret for /agent/* callbacks.
	// +optional
	AuthTokenSecret string `json:"authTokenSecret,omitempty"`

	// runnerTokenSecret names the per-Vessel Secret mounted only in the runner sidecar for /runner/*.
	// +optional
	RunnerTokenSecret string `json:"runnerTokenSecret,omitempty"`

	// schedulingIssue records why a Pending pod cannot be placed; nil once placed or non-Running.
	// +optional
	SchedulingIssue *VesselSchedulingIssue `json:"schedulingIssue,omitempty"`

	// +optional
	LastOOMKillTime *metav1.Time `json:"lastOOMKillTime,omitempty"`

	// +optional
	StartTime *metav1.Time `json:"startTime,omitempty"`

	// +optional
	CompletionTime *metav1.Time `json:"completionTime,omitempty"`

	// failureReason says why the pod failed while phase is Failed; cleared when Running again.
	// +optional
	FailureReason string `json:"failureReason,omitempty"`

	// +optional
	LastActivityTime *metav1.Time `json:"lastActivityTime,omitempty"`

	// summary is the short human-readable title generated in-pod and posted via /agent/chat/title.
	// +optional
	Summary string `json:"summary,omitempty"`

	// pendingPrompts is the operator-drained delivery queue (at-least-once; entries leave at Observed).
	// +optional
	PendingPrompts []QueuedPrompt `json:"pendingPrompts,omitempty"`

	// pendingRetitles holds "refresh title" requests, drained at-most-once and never delivered as a turn.
	// +optional
	PendingRetitles []QueuedRetitle `json:"pendingRetitles,omitempty"`

	// pendingRuns holds approved write-run IDs drained at-most-once to nudge the runner sidecar.
	// +optional
	PendingRuns []QueuedRun `json:"pendingRuns,omitempty"`

	// runHeartbeat is the runner sidecar's last heartbeat; while fresh, blocks idle-sleep and eviction.
	// +optional
	RunHeartbeat *metav1.Time `json:"runHeartbeat,omitempty"`
}

// RunHeartbeatTTL is how long one run heartbeat keeps the vessel live.
const RunHeartbeatTTL = 5 * time.Minute

// RunInFlight reports whether a write-run heartbeated within RunHeartbeatTTL.
func (s *VesselStatus) RunInFlight(now time.Time) bool {
	return s.RunHeartbeat != nil && now.Sub(s.RunHeartbeat.Time) < RunHeartbeatTTL
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.phase`
// +kubebuilder:printcolumn:name="Pod",type=string,JSONPath=`.status.podName`
// +kubebuilder:printcolumn:name="URL",type=string,JSONPath=`.status.url`,priority=1
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// Vessel is a PVC-backed agent session running in an isolated Kubernetes pod.
type Vessel struct {
	metav1.TypeMeta `json:",inline"`

	// +optional
	metav1.ObjectMeta `json:"metadata,omitzero"`

	// +required
	Spec VesselSpec `json:"spec"`

	// +optional
	Status VesselStatus `json:"status,omitzero"`
}

// +kubebuilder:object:root=true

// VesselList contains a list of Vessel.
type VesselList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []Vessel `json:"items"`
}

func init() {
	addKnownTypes(&Vessel{}, &VesselList{})
}

// Snapshot is the pack set one vessel boots with.
type Snapshot struct {
	// +optional
	Image string `json:"image,omitempty"`
	// +optional
	Packs []PackRef `json:"packs,omitempty"`
	// settings are the owner's personal settings, pinned with the packs.
	// +optional
	Settings *UserSettings `json:"settings,omitempty"`
	// profile is the effective profile of a vessel spawned with spec.profile, computed once at spawn.
	// +optional
	Profile *SnapshotProfile `json:"profile,omitempty"`
}

// SnapshotProfile is what a profiled vessel was granted at spawn.
type SnapshotProfile struct {
	Name string `json:"name"`
	// pack holds profiles/<name>/ (profile.yaml, AGENTS.md); "" is a profile defined in Go only.
	// +optional
	Pack string `json:"pack,omitempty"`
	// skills are skill names from the platform, org or profile pack.
	// +optional
	Skills []string `json:"skills,omitempty"`
	// +optional
	Model string `json:"model,omitempty"`
	// +optional
	Effort string `json:"effort,omitempty"`
	// deny are harness tool names removed from the session.
	// +optional
	Deny []string `json:"deny,omitempty"`
	// mcp are the MCP server ids the session gets, already cut to the module's allow list.
	// +optional
	MCP []string `json:"mcp,omitempty"`
	// secrets are the env var names GET /agent/secrets serves, already cut to the module's allow list.
	// +optional
	Secrets []string `json:"secrets,omitempty"`
	// web leaves the vessel's egress open; without it the pod reaches only the gateway, DNS and the model API.
	// +optional
	Web bool `json:"web,omitempty"`
}

// UserSettings are the profile settings a vessel boots with. Empty means off.
type UserSettings struct {
	// outputStyle names an output style a pack skill declares (output-style:); "" is the default style.
	// +optional
	OutputStyle string `json:"outputStyle,omitempty"`
	// notifyTerminal rings the attached terminal when a turn ends or blocks.
	// +optional
	NotifyTerminal bool `json:"notifyTerminal,omitempty"`
	// disableAutoCompact stops the agent compacting on its own, idle compaction included; /compact still works.
	// +optional
	DisableAutoCompact bool `json:"disableAutoCompact,omitempty"`
	// autoCompactWindow is the context size, in tokens, the agent compacts at; 0 leaves its own.
	// +optional
	AutoCompactWindow int32 `json:"autoCompactWindow,omitempty"`
	// progressUpdates has the agent say in a line what it is doing during a long stretch of tool calls.
	// +optional
	ProgressUpdates bool `json:"progressUpdates,omitempty"`
}

// PackRef pins one pack revision. Rev 0 is the copy baked into the image.
type PackRef struct {
	Name string `json:"name"`
	// +optional
	Rev int64 `json:"rev,omitempty"`
	// +optional
	SHA256 string `json:"sha256,omitempty"`
}
