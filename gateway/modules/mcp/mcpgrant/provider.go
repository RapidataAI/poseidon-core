// Package mcpgrant brokers a person's account on an `auth: oauth` MCP server to their own vessels:
// the grant is taken in the browser and kept in the per-person vault; the token never leaves the gateway.
package mcpgrant

// Provider describes one hosted MCP server and how to obtain a grant for it.
type Provider struct {
	// Name is the server id: /agent/mcp/<id>, Secret poseidon-<lower id>-<hash>.
	Name string
	// Title is the human label used in the dashboard and in owner DMs.
	Title string

	MCPURL       string
	AuthorizeURL string
	TokenURL     string
	// RegisterURL is the RFC 7591 endpoint. Used only when ClientID is empty.
	RegisterURL string

	// ClientID/ClientSecret identify a pre-registered app; an empty ClientID
	// registers a public client per connect flow instead.
	ClientID     string
	ClientSecret string
	// MetadataClient means ClientID is the URL of the gateway's client metadata document: a public client.
	MetadataClient bool
	Scopes         string
	// Resource sends the RFC 8707 resource indicator on authorize and token calls.
	Resource bool
	// AuthorizeParams are extra authorize-URL parameters; the flow's own always win.
	AuthorizeParams map[string]string
	// TeamID, when set, is the only Slack workspace a grant may belong to.
	TeamID string

	// AllowTool reports whether tools.allow admits a tool name; read vs write is decided upstream.
	AllowTool func(name string) bool
	// Binding is what a grant is tied to (GrantBinding); a grant made for another binding is not used.
	Binding string
	// UnheldTool reports whether tools.unheld forwards a write without the owner's approval; nil is none.
	UnheldTool func(name string) bool
}

// Unheld reports whether a call to the write tool name is forwarded instead of held.
func (p Provider) Unheld(name string) bool {
	return p.UnheldTool != nil && p.UnheldTool(name)
}

// Configured reports whether a connect flow can run: a dynamically
// registering provider always can, a pre-registered one needs its secret.
func (p Provider) Configured() bool {
	if p.RegisterURL != "" && p.ClientID == "" {
		return true
	}
	return p.ClientID != "" && (p.ClientSecret != "" || p.MetadataClient)
}
