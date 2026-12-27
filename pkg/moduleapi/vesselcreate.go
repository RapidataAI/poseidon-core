package moduleapi

import "context"

// VesselPoint shapes the vessels core creates, on every path: a chat-channel thread, the
// dashboard, a decomposition child, an intent from the outbox.
type VesselPoint interface {
	// OnCreate registers fn, during Provision only, to run as each vessel is built. A panic
	// in fn is logged and leaves the vessel as the other hooks made it.
	OnCreate(fn func(c *VesselCreate))
	// OnStop registers fn, during Provision only, to run whenever a vessel is seen asleep or
	// failed, or its CR is deleted; it repeats for the same vessel, so fn must be idempotent.
	OnStop(fn func(ctx context.Context, vessel string))
}

// VesselCreate is one vessel being built, as an OnCreate hook sees it. A hook can only add
// a capability: one an earlier hook switched on stays on.
type VesselCreate struct {
	// Name and OwnerID say which vessel and for whom; changing them changes nothing.
	Name    string
	OwnerID string
	// Runner attaches the write-run runner sidecar (spec.runnerEnabled): the operator mints
	// its token and runs it beside the agent, which never sees that token.
	Runner bool
	// Keys are stored key kinds (AgentKey.Kind) the vessel mounts when its owner or the
	// deployment has one; a vessel with neither still starts, without it.
	Keys []string
}
