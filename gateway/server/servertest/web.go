package servertest

import (
	"context"
	"io"
	"log/slog"
	"net/http"

	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/agentapi"
	"github.com/RapidataAI/poseidon-core/gateway/internal/agents"
	"github.com/RapidataAI/poseidon-core/gateway/internal/authz"
	"github.com/RapidataAI/poseidon-core/gateway/internal/inbox"
	"github.com/RapidataAI/poseidon-core/gateway/internal/modhost"
	"github.com/RapidataAI/poseidon-core/gateway/internal/runnerapi"
	"github.com/RapidataAI/poseidon-core/gateway/internal/vessel"
	"github.com/RapidataAI/poseidon-core/gateway/internal/vesselhooks"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi/moduletest"
	"github.com/RapidataAI/poseidon-core/pkg/vesselspec"
)

// The core names a module test outside gateway/ uses; it cannot import gateway/internal.
const (
	EnvEnabled         = modhost.EnvEnabled
	RoleViewer         = authz.RoleViewer
	RoleMember         = authz.RoleMember
	AgentVesselHeader  = agentapi.VesselHeader
	RunnerVesselHeader = runnerapi.VesselHeader
)

// Agents is core's agent registry, which its spawn surfaces ask.
type Agents struct{ r *agents.Registry }

// NewAgents is an empty agent registry.
func NewAgents() *Agents { return &Agents{r: agents.New()} }

// Seal closes the registry to further module registrations, as Run does once modules provisioned.
func (a *Agents) Seal() { a.r.Seal() }

// Check refuses sel as a spawn would.
func (a *Agents) Check(sel moduleapi.AgentSelection) *moduleapi.SpawnError { return a.r.Check(sel) }

// Keys are the keys a vessel on sel mounts.
func (a *Agents) Keys(sel moduleapi.AgentSelection, via moduleapi.SpawnVia) []moduleapi.AgentKey {
	return a.r.Keys(sel, via)
}

// VesselHooks are the hooks every vessel creation and stop runs.
type VesselHooks struct{ h *vesselhooks.Hooks }

// NewVesselHooks is an empty hook set.
func NewVesselHooks() *VesselHooks {
	return &VesselHooks{h: &vesselhooks.Hooks{Log: slog.New(slog.NewTextHandler(io.Discard, nil))}}
}

// Seal closes the set to further module registrations.
func (v *VesselHooks) Seal() { v.h.Seal() }

// New builds a vessel as the gateway does, every module's creation hook applied.
func (v *VesselHooks) New(ctx context.Context, d vesselspec.Defaults, o vesselspec.Options) *poseidonv1alpha1.Vessel {
	return v.h.New(ctx, d, o)
}

// Stopped runs the hooks for vessel stopping, as the gateway does when it sleeps one.
func (v *VesselHooks) Stopped(ctx context.Context, name string) { v.h.Stopped(ctx, name) }

// Inbox is the Inbox's source registry Run hands the modules.
type Inbox struct{ r *inbox.Registry }

// NewInbox is an empty Inbox source registry.
func NewInbox() *Inbox { return &Inbox{r: inbox.NewRegistry()} }

// ChatPoint is core's chat point: where modules claim note kinds, post notes and relay prompts.
type ChatPoint struct{ p *agentapi.ChatPoint }

// NewChatPoint is core's chat point over core's chats (nil: none) with no vessels behind it, as Run builds it.
func NewChatPoint(core *Core) *ChatPoint {
	router := &vessel.Router{}
	cp := &agentapi.ChatPoint{Vessel: router.VesselByName, Prompts: router}
	if core != nil {
		cp.Rec, cp.Rows, cp.Shares = core.chats, core.chats, core.chats
		cp.Forks = &agentapi.ChatForks{Sessions: router, Rows: core.chats}
	}
	return &ChatPoint{p: cp}
}

// IsRelayEcho reports whether text is a prompt a module's relay injected, which the chat never shows as typed.
func (c *ChatPoint) IsRelayEcho(text string) bool { return c.p.IsRelayEcho(text) }

// Prompter takes the prompts a chat point injects into a vessel's session.
type Prompter interface {
	EnqueuePanePrompt(ctx context.Context, name, pane, prompt, source string) error
}

// NewPromptChatPoint is a chat point whose prompts go to p.
func NewPromptChatPoint(p Prompter) *ChatPoint { return &ChatPoint{p: &agentapi.ChatPoint{Prompts: p}} }

// RunnerServices are core's vessel hooks and write-run runner seam over k8s, as Run wires them.
func RunnerServices(k8s client.Client, namespace string) (*VesselHooks, moduleapi.Runners) {
	router := &vessel.Router{K8s: k8s, Namespace: namespace}
	auth := &runnerapi.Authenticator{K8s: k8s, Namespace: namespace}
	return NewVesselHooks(), runnerapi.Runners{Auth: auth, Vessels: router}
}

// AuthenticateAgent checks r's agent token as the /agent surface does.
func AuthenticateAgent(k8s client.Client, namespace string, r *http.Request) error {
	_, err := (&agentapi.Authenticator{K8s: k8s, Namespace: namespace}).Authenticate(r)
	return err
}

// AllowAll is a policy that grants every permission to everyone, as admin, for a test that is not about access;
// Mount gives no host this policy by itself.
func AllowAll() moduleapi.Authz { return moduletest.AllowAll{} }
