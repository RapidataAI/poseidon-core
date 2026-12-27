package runspec

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// The /runner/* wire contract. This is the credential handoff, and the split it
// sits on is what carries the whole security property:
//
//	/agent/*   reachable with the vessel's POSEIDON_AUTH_TOKEN — never returns a credential
//	/runner/*  requires the RunnerTokenAudience token at RunnerTokenFile, mounted only
//	           into the runner's container — returns credentials
//
// A confused (or prompt-injected) agent with a full shell in its own container
// can call every /agent/* endpoint it likes and still cannot obtain a write
// credential, because the token that would let it is not in its container.

// RunnerProtoHeader carries the claim protocol a runner speaks; the gateway hands credentials only to
// a runner at RunnerProto or later, so a sidecar still on an older binary gets none.
const (
	RunnerProtoHeader = "X-Poseidon-Runner-Proto"
	RunnerProto       = 2
)

// ClaimRequest asks the gateway for the work of one approved run. The claim is
// CONSUMING gateway-side: one started execution is handed out at most once, so
// a stale or replayed claim gets a refusal rather than a second copy of the
// credentials. With no RunID the gateway answers with the vessel's next
// unclaimed execution — the runner's boot-time catch-up, and what a dispatch
// nudge (a payload-less SIGUSR1 from the operator) triggers. A run pod sends
// only its RunID, and the gateway hands it that run alone.
type ClaimRequest struct {
	RunID int64 `json:"runId"`
	// Vessel is the runner's own vessel, used to confirm the run belongs to the
	// pod asking for it — a runner token is per-vessel, so this prevents one
	// vessel's runner from claiming another's approved run.
	Vessel string `json:"vessel,omitempty"`
}

// ClaimResponse is the payload the runner executes. Everything in it is derived
// from the grant: the script is the approved bytes, Env holds only the keys the
// approved capabilities named, and StallSeconds / MaxSeconds are the limits the
// runner enforces on itself.
type ClaimResponse struct {
	RunID  int64    `json:"runId"`
	Slug   string   `json:"slug,omitempty"`
	Script string   `json:"script"`
	Args   []string `json:"args,omitempty"`
	// SHA256 is the grant's content address. The runner recomputes the approval hash
	// over the bytes it just received and refuses on mismatch.
	SHA256 string `json:"sha256"`
	// AccessGrants are the approved provider-owned grants (Meta stripped) covered by SHA256.
	AccessGrants []AccessGrant `json:"accessGrants,omitempty"`
	// Env is the per-run credential bundle, dropped when the process exits.
	Env map[string]string `json:"env,omitempty"`
	// ConnectorKeys names the runner connectors this run requires; the runner exits 127 if any key
	// has no matching connector configured.
	ConnectorKeys []string `json:"connectorKeys,omitempty"`
	// Capabilities is the granted set, echoed so the runner can log what it was
	// authorized for without consulting the DB.
	Capabilities []string `json:"capabilities,omitempty"`
	// LogPath is where the runner mirrors output inside the session volume, so
	// the agent reads it as an ordinary file.
	LogPath string `json:"logPath,omitempty"`
	// StallSeconds kills the script once it has printed nothing for that long;
	// MaxSeconds is the absolute ceiling. Zero StallSeconds means a gateway that
	// predates them, so DeadlineSeconds is enforced as a plain wall clock.
	StallSeconds    int `json:"stallSeconds,omitempty"`
	MaxSeconds      int `json:"maxSeconds,omitempty"`
	DeadlineSeconds int `json:"deadlineSeconds"`
}

// ReportRequest streams execution back to the gateway. A report carries either
// log output or a terminal exit code:
//
//   - Chunks (with Done false) append to the audit log as they arrive, so a long
//     run is observable rather than a black box until it finishes.
//   - Done true closes the run and moves it to succeeded/failed.
//
// The gateway is the audit authority here: the copy the runner also writes to
// the session volume is a convenience for the agent (which reads it as a normal
// file), while these rows are what survive the pod, the PVC and retention.
type ReportRequest struct {
	RunID  int64  `json:"runId"`
	Vessel string `json:"vessel"`
	// Stream is "stdout" or "stderr" for a log chunk; empty on the final report.
	Stream string `json:"stream,omitempty"`
	Body   string `json:"body,omitempty"`
	Done   bool   `json:"done,omitempty"`
	// Heartbeat says the script is still executing. It is what keeps the sweeper
	// from failing, and the vessel from idle-sleeping under, a long quiet run.
	Heartbeat bool `json:"heartbeat,omitempty"`
	// ExitCode is meaningful only when Done. A timeout or a runner-side failure
	// reports a non-zero code with a message on stderr, so "failed" is never
	// silent about why.
	ExitCode int `json:"exitCode,omitempty"`
	// Setup marks a Done report whose script never started: the runner's own staging, CA or connector failed.
	Setup bool `json:"setup,omitempty"`
}

// ReportResponse acknowledges a report. Accepted is false when the gateway
// declined the chunk (an unknown or already-finished run), which tells the runner
// to stop streaming rather than retry forever.
type ReportResponse struct {
	Accepted bool   `json:"accepted"`
	Status   string `json:"status,omitempty"`
}

// MaxLogChunkBytes bounds one streamed chunk. The runner flushes on this size or
// on its flush interval, whichever comes first.
const MaxLogChunkBytes = 16 * 1024

// MaxRunLogBytes bounds how much output one execution may stream to the audit
// log. Past it the runner keeps the process alive but stops forwarding, and says
// so in the log — a runaway `set -x` must not be able to fill the gateway's DB.
const MaxRunLogBytes = 4 * 1024 * 1024

// DefaultTimeoutSeconds is how long a run may go without printing anything when
// the proposal names no timeout. A script that keeps printing is never killed for
// taking long, only for going quiet — which is what a wedged one does.
const DefaultTimeoutSeconds = 900

// MaxTimeoutSeconds is the longest silence a proposal may ask for.
const MaxTimeoutSeconds = 3600

// MaxRunSeconds is the absolute ceiling on one execution, matching the longest
// grant window an approver can give.
const MaxRunSeconds = 8 * 3600

// HeartbeatInterval is how often the runner reports a live script.
// HeartbeatGraceSeconds is how long the sweeper waits past a missed heartbeat.
const (
	HeartbeatInterval     = 60 * time.Second
	HeartbeatGraceSeconds = 5 * 60
)

// Paths inside the session volume. The agent authors scripts under ScriptsDir so
// a human can read them in the session too, and the runner mirrors output under
// RunsDir so the agent reads a finished run's log as an ordinary file — no new
// tool, no API call, just `cat`.
const (
	// DataDir is the session PVC mount point, identical in both containers. That
	// sameness is a feature goal: the script sees the repo the agent just cloned
	// and the CSV it just produced, at the paths the agent used.
	DataDir = "/data"
	// WorkspaceDir is where clones live.
	WorkspaceDir = DataDir + "/workspace"
	// ScriptsDir is where the agent writes candidate scripts.
	ScriptsDir = WorkspaceDir + "/.poseidon/runs"
	// RunsDir holds per-run output, keyed by run id.
	RunsDir = DataDir + "/.poseidon/runs"
)

// LogPath is where a run's output is mirrored inside the session volume.
//
// This copy is a convenience for the agent, NOT the audit record: it lives on a
// volume the agent can write, so it is exactly as trustworthy as the pod. The
// authoritative copy is the agent_run_events rows the runner streams to the
// gateway, which nothing in the pod can reach.
func LogPath(runID int64) string {
	return fmt.Sprintf("%s/%d/out.log", RunsDir, runID)
}

// ExecDir is where the runner stages an approved script before executing it: a
// small memory-backed volume INSIDE the runner container, which the operator
// mounts and the runner writes.
//
// It lives in the shared contract rather than being written twice because the two
// sides must agree: if the operator mounted the tmpfs elsewhere, the runner would
// silently stage onto the container's ordinary filesystem — still out of the
// agent's reach, but no longer memory-backed or size-limited.
const ExecDir = "/run/poseidon"

// RunnerConnectorsEnv holds the JSON-encoded []Connector forwarded to runner containers.
const RunnerConnectorsEnv = "POSEIDON_RUNNER_CONNECTORS"

// Connector declares one data-driven runner connector binary and its optional ConfigMap mount.
type Connector struct {
	Name         string   `json:"name"`
	Binary       string   `json:"binary"`
	Capabilities []string `json:"capabilities,omitempty"`
	TokenEnvKey  string   `json:"tokenEnvKey,omitempty"`
	// StripEnvKeys leave the claim's env, and the connector alone may emit them even where the run env
	// policy forbids them (a Postgres proxy's PGHOST); an undeclared forbidden key fails the run before its script.
	StripEnvKeys []string `json:"stripEnvKeys,omitempty"`
	ConfigMap    string   `json:"configMap,omitempty"`
	MountPath    string   `json:"mountPath,omitempty"`
}

// SessionCAFile is the internal CA the operator mounts into the runner (ca.crt
// only, from the vessel's session-tls Secret). The runner trusts it on top of the
// system bundle for every run; absent when the vessel has no exposed ports.
const SessionCAFile = "/etc/poseidon/session-tls/ca.crt"

// OrgCADir holds the org-env Secret's POSEIDON_CA_CERT_* keys, one file each, projected into the
// runner alone. Never a path the agent container can write: a planted CA would intercept approved runs.
const OrgCADir = "/etc/poseidon/org-ca"

// RunnerTokenFile is the runner's projected ServiceAccount token, which the kubelet replaces before it
// expires: read it on every request, never once at boot.
const RunnerTokenFile = "/etc/poseidon/runner-token/token"

// RunnerTokenAudience is that token's only audience; the gateway's TokenReview accepts no other.
const RunnerTokenAudience = "poseidon-runner"

// VesselServiceAccount is the ServiceAccount every vessel pod runs as, so the one a runner token names.
const VesselServiceAccount = "poseidon-agent"

// RunServiceAccount is the ServiceAccount of a run pod, whose runner token names it; it has no RBAC.
const RunServiceAccount = "poseidon-run"

// RunnerModePod in POSEIDON_RUNNER_MODE (Helm vessel.runner.mode) runs every approved execution in a pod
// of its own; anything else ("sidecar") in the vessel pod's runner. Gateway and operator read it alike.
const RunnerModePod = "pod"

// A run pod carries app.kubernetes.io/name RunPodApp and its vessel's name in RunVesselLabel; the
// operator holds that vessel's pod back while one is not finished, since both need its one disk.
const (
	RunPodApp      = "poseidon-run"
	RunVesselLabel = "poseidon.codes/run-vessel"
)

// runPodPrefix starts every run pod's name.
const runPodPrefix = "run-"

// RunPodName names the pod one attempt of a run executes in: a re-run is a new pod, never the old name.
func RunPodName(runID int64, attempt int) string {
	return fmt.Sprintf("%s%d-%d", runPodPrefix, runID, attempt)
}

// RunOfPod is the run a RunPodName pod executes; false for any other name.
func RunOfPod(pod string) (int64, bool) {
	rest, ok := strings.CutPrefix(pod, runPodPrefix)
	id, attempt, found := strings.Cut(rest, "-")
	if !ok || !found {
		return 0, false
	}
	n, err := strconv.ParseInt(id, 10, 64)
	if _, aerr := strconv.Atoi(attempt); err != nil || aerr != nil || n <= 0 {
		return 0, false
	}
	return n, true
}
