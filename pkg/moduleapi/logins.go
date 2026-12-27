package moduleapi

import (
	"context"
	"time"
)

// Login is one agent login a session's vessel mounts, a row of its card's "logins".
type Login struct {
	// Module is the module that contributed the row; core sets it.
	Module string `json:"module"`
	// Provider names the login's service for a person ("Acme").
	Provider string `json:"provider"`
	// Account is the login's email, or its token's label.
	Account string `json:"account"`
	// TokenID is the module's id of the login, as its switch names it; "" when it has none.
	TokenID string `json:"tokenId,omitempty"`
	// Mode is the module's own billing flavor ("oauth", "api-key", "shared").
	Mode string `json:"mode,omitempty"`
	// Main marks the login the session's own harness and model spend.
	Main bool `json:"main"`
	// Usage is the login's last reported windows, as the module measures them.
	Usage []UsageWindow `json:"usage,omitempty"`
}

// UsageWindow is how much of one window of a login's allowance is used.
type UsageWindow struct {
	// Label names the window for a person ("5h", "Week").
	Label string `json:"label"`
	// Used is the fraction spent, 0 to 1.
	Used       float64   `json:"used"`
	ResetsAt   time.Time `json:"resetsAt,omitzero"`
	ObservedAt time.Time `json:"observedAt,omitzero"`
}

// LoginVessel is the vessel whose logins a module lists: its owner and the agent it runs.
type LoginVessel struct {
	Name, OwnerID string
	// Sel is the vessel's harness and provider, with the model its main session runs now.
	Sel AgentSelection
}

// SessionLogins lists the logins of the module's a vessel mounts, as v sees them; core asks it only
// for one session's own card, and an error or a slow answer drops only this module's rows.
type SessionLogins func(ctx context.Context, v Viewer, vessel LoginVessel) ([]Login, error)
