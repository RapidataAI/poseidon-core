package mcp

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/RapidataAI/poseidon-core/gateway/modules/mcp/mcpgrant"
	"github.com/RapidataAI/poseidon-core/pkg/dumpapi"
	"github.com/RapidataAI/poseidon-core/pkg/mcpspec"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/sharedpolicy"
)

// MCPProxy serves /agent/mcp/{id} for every `auth: oauth` server a vessel's pinned packs ship:
// it builds the server's provider from its pack file and proxies as MCPGrantHandler does.
type MCPProxy struct {
	Servers moduleapi.PackMCPIndex
	Grants  *mcpgrant.Registry
	Authors moduleapi.ChatAuthors
	// HTTP calls the upstream MCP server; use safehttp.Client, since a pack file names it.
	HTTP   *http.Client
	Notify func(ctx context.Context, userID, text string) error
	// SessionURL names a vessel's session in the owner's DM.
	SessionURL func(ctx context.Context, vessel string) string
	// Changes holds write calls for the owner's approval; nil refuses every write.
	Changes changeHolder
	// Stage receives Drive downloads too large to return inline; nil forwards them.
	Stage dumpapi.Publisher
	// SettingsURL is where the owner connects a server, named in a disconnected server's instructions.
	SettingsURL string

	throttle NotifyThrottle
	tools    mcpgrant.ToolCache
}

// ServeHTTP answers a server the vessel's packs do not ship, or one the gateway cannot reach the
// authorization server of, as an empty server, so the session starts and the tools stay absent.
func (p *MCPProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	v, ok := moduleapi.ViewerFromContext(ctx)
	if !ok || v.Vessel == "" {
		http.Error(w, "unauthenticated", http.StatusUnauthorized)
		return
	}
	id := strings.Trim(strings.TrimPrefix(r.URL.Path, "/agent/mcp/"), "/")
	if id == "" && r.Method == http.MethodGet {
		p.serveConnected(w, r, v)
		return
	}
	// A shared session learns nothing about a server its policy keeps off, and starts no discovery for it.
	if server, _, _ := strings.Cut(id, "/"); !v.SharedPolicy.Allowed(sharedpolicy.MCPPrefix + server) {
		http.Error(w, "MCP server "+server+" is disabled by this session's shared-vessel policy", http.StatusForbidden)
		return
	}
	empty := mcpgrant.Provider{Name: id, Title: id, AllowTool: func(string) bool { return false }}
	servers, _, err := p.Servers.ForVessel(ctx, v.Vessel)
	if err != nil {
		slog.ErrorContext(ctx, "mcp proxy: reading the vessel's packs failed", "vessel", v.Vessel, "server", id, "error", err)
		http.Error(w, "MCP server lookup failed", http.StatusBadGateway)
		return
	}
	s, ok := servers[id]
	if !ok || s.Auth != mcpspec.AuthOAuth {
		serveDisconnected(w, r, readBody(r), empty, id+" is not a sign-in MCP server in this session's packs.")
		return
	}
	prov, err := p.Grants.Provider(ctx, s)
	if err != nil {
		slog.WarnContext(ctx, "mcp proxy: server not usable", "vessel", v.Vessel, "server", id, "error", err)
		empty.Title = s.DisplayTitle()
		serveDisconnected(w, r, readBody(r), empty,
			"Poseidon cannot run "+empty.Title+"'s sign-in, so no account can be connected to it: "+err.Error()+".")
		return
	}
	c := p.Grants.Client(prov)
	h := &MCPGrantHandler{Provider: prov, Tokens: p.Grants.Store(c), Authors: p.Authors, HTTP: p.HTTP,
		Notify: p.Notify, SessionURL: p.SessionURL, Throttle: &p.throttle, Tools: &p.tools, Changes: p.Changes,
		Stage: p.Stage, SettingsURL: p.SettingsURL}
	h.ServeHTTP(w, r)
}

// serveConnected maps each oauth server the calling session's account has connected to when, which
// poseidon-launch-mark hashes so a pane restarts onto a server connected, or reconnected, after it launched.
func (p *MCPProxy) serveConnected(w http.ResponseWriter, r *http.Request, v moduleapi.Viewer) {
	ctx := r.Context()
	servers, _, err := p.Servers.ForVessel(ctx, v.Vessel)
	if err != nil {
		http.Error(w, "MCP server lookup failed", http.StatusBadGateway)
		return
	}
	owner, err := accountOwner(ctx, p.Authors, v, strings.TrimSpace(r.Header.Get(sessionHeader)))
	if err != nil {
		http.Error(w, "chat author lookup failed", http.StatusBadGateway)
		return
	}
	connected := map[string]string{}
	if owner != "" {
		for id, s := range servers {
			if s.Auth != mcpspec.AuthOAuth || !v.SharedPolicy.Allowed(sharedpolicy.MCPPrefix+id) {
				continue
			}
			st, err := mcpgrant.StatusStore(s, p.Grants.Vault).Status(ctx, owner)
			if err != nil {
				http.Error(w, "MCP connection lookup failed", http.StatusBadGateway)
				return
			}
			if st.Connected {
				connected[id] = ""
				if st.ConnectedAt != nil {
					connected[id] = st.ConnectedAt.UTC().Format(time.RFC3339)
				}
			}
		}
	}
	writeRPC(w, map[string]any{"connected": connected})
}

func readBody(r *http.Request) []byte {
	if r.Method != http.MethodPost {
		return nil
	}
	b, _ := io.ReadAll(io.LimitReader(r.Body, maxMCPBody))
	return b
}
