package agentapi

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"github.com/RapidataAI/poseidon-core/gateway/internal/agents"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chathub"
	"github.com/RapidataAI/poseidon-core/gateway/internal/vessel"
)

const (
	maxStatusLabel          = 200
	statusHeartbeatInterval = 60 * time.Second
)

// StatusLine publishes a chat's live status line ("Thinking…", "Reading files") to its dashboard, never
// persisted, and keeps a live turn's busy heartbeat fresh.
type StatusLine struct {
	Hub    *chathub.Hub
	Router *vessel.Router
}

// publish sends one status frame for the chat in pane sessionKey; v is already resolved for that pane.
func (h *StatusLine) publish(ctx context.Context, v *poseidonv1alpha1.Vessel, sessionKey, phase, label string) {
	if len(label) > maxStatusLabel {
		label = label[:maxStatusLabel]
	}
	// Heartbeat runs for every chat origin; pre-check the informer copy to avoid a GET when already fresh.
	if h.Router != nil && isLiveStatusPhase(phase) && !busyHeartbeatFresh(v, sessionKey) {
		h.refreshBusyHeartbeat(ctx, v.Name, sessionKey)
	}
	if key, ok := dashboardSessionKey(ctx, v, sessionKey); ok {
		h.Hub.Publish(key, chathub.StatusEvent(phase, label))
	}
}

func isLiveStatusPhase(phase string) bool {
	return phase == chathub.PhaseThinking || phase == chathub.PhaseTool
}

// busyHeartbeatFresh skips the live GET only when the informer copy is already live and fresh;
// a stale !Live copy falls through to the live GET so heartbeats are never missed.
func busyHeartbeatFresh(v *poseidonv1alpha1.Vessel, sessionKey string) bool {
	chat, ok := v.ChatOfSession(sessionKey)
	if !ok || !v.ChatLive(chat) {
		return false
	}
	c, _ := v.Chat(chat)
	return c.LastActive != nil && time.Since(c.LastActive.Time) < statusHeartbeatInterval
}

// refreshBusyHeartbeat debounces durable busy-heartbeat patches and never resurrects a non-live turn.
func (h *StatusLine) refreshBusyHeartbeat(ctx context.Context, vesselName, sessionKey string) {
	objKey := client.ObjectKey{Namespace: h.Router.Namespace, Name: vesselName}
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var cur poseidonv1alpha1.Vessel
		if err := h.Router.K8s.Get(ctx, objKey, &cur); err != nil {
			return err
		}
		// Subagents and background work count as live: once the parent's turn has
		// ended, their tool frames are the only proof of life.
		if busyHeartbeatFresh(&cur, sessionKey) {
			return nil // fresh enough, or nothing live to refresh
		}
		chat, ok := cur.ChatOfSession(sessionKey)
		if !ok {
			return nil
		}
		patched := cur.DeepCopy()
		if !patched.TouchBusy(chat, metav1.Now()) {
			return nil
		}
		return h.Router.K8s.Status().Patch(ctx, patched, client.MergeFromWithOptions(&cur, client.MergeFromWithOptimisticLock{}))
	})
	if err != nil {
		slog.DebugContext(ctx, "status: busy heartbeat refresh failed", "vessel", vesselName, "session", sessionKey, "err", err)
	}
}

// toolLabel is the live status line for a tool call: by what the harness's descriptor says the tool does,
// a shell command by what it runs.
func toolLabel(harnessID, name string, input any) string {
	switch agents.ToolKind(harnessID, name) {
	case moduleapi.ToolShell:
		cmd, _ := asObject(input)["command"].(string)
		return shellLabel(cmd)
	case moduleapi.ToolRead:
		return "Reading files"
	case moduleapi.ToolEdit, moduleapi.ToolWrite:
		return "Editing files"
	case moduleapi.ToolSearch:
		return "Searching the code"
	case moduleapi.ToolFind:
		return "Looking for files"
	case moduleapi.ToolDelegate:
		return "Delegating to a subagent"
	case moduleapi.ToolFetch:
		return "Fetching a web page"
	case moduleapi.ToolWebSearch:
		return "Searching the web"
	case moduleapi.ToolPlan:
		return "Planning"
	}
	switch {
	case strings.HasPrefix(name, "mcp__playwright__"), strings.HasPrefix(name, "playwright_"):
		return "Driving the browser"
	case name == "":
		return "Working"
	}
	return "Running " + name
}

// shellLabel names a command by the tool it runs, else "Running a command".
func shellLabel(cmd string) string {
	c := strings.ToLower(cmd)
	has := func(subs ...string) bool {
		for _, s := range subs {
			if strings.Contains(c, s) {
				return true
			}
		}
		return false
	}
	switch {
	case has("git clone"):
		for tok := range strings.FieldsSeq(cmd) {
			if t := strings.ToLower(tok); strings.Contains(t, "github.com") || strings.HasSuffix(t, ".git") {
				tok = strings.TrimSuffix(strings.TrimSuffix(tok, ".git"), "/")
				if repo := tok[strings.LastIndex(tok, "/")+1:]; repo != "" {
					return "Cloning " + repo
				}
				break
			}
		}
		return "Cloning a repository"
	case has("clickhouse"):
		return "Querying ClickHouse"
	case has("psql", "pghost"):
		return "Querying Postgres"
	case has("gh pr", "gh issue", "gh run"):
		return "Working with GitHub"
	case has("kubectl"):
		return "Inspecting the cluster"
	case has("go build", "go test", "go run", "go vet"):
		return "Running Go"
	case has("npm ", "yarn ", "vite"):
		return "Running npm"
	case has("docker"):
		return "Running Docker"
	case has("git "):
		return "Running git"
	case has("curl", "wget"):
		return "Fetching data"
	}
	return "Running a command"
}
