package mcpgrant

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"sort"
	"strings"

	"github.com/RapidataAI/poseidon-core/pkg/mcpspec"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/oauthgrant"
)

const (
	flowCookie = "poseidon_mcp_flow"
	// SettingsPath is the dashboard page that connects a server; the connect flow settles there.
	SettingsPath = "/settings/mcp-servers"
)

// UserServers is the slice of packs.MCPIndex the dashboard uses: the viewer's newest packs.
type UserServers interface {
	ForUser(ctx context.Context, userID string) (map[string]mcpspec.Server, error)
}

// Connections serves Settings → MCP servers: every server in the viewer's packs, with
// the connect flow for oauth ones.
type Connections struct {
	Registry *Registry
	Servers  UserServers
	// Secrets tell which of a key-based server's required vars the viewer's sessions get.
	Secrets moduleapi.SecretsResolver
	// FlowKey seals the OAuth flow cookie across replicas.
	FlowKey []byte
}

func (c *Connections) flow() oauthgrant.Flow {
	return oauthgrant.Flow{Cookie: flowCookie, Path: "/auth/mcp", Key: c.FlowKey}
}

// Connection is one row of the list. It never carries a token or a secret value.
type Connection struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Pack  string `json:"pack"`
	// Auth is "oauth" (Connect in Settings), "key" (needs secrets) or "none".
	Auth     string        `json:"auth"`
	Requires []Requirement `json:"requires,omitempty"`
	Status
	// Error says why an oauth server cannot be connected (no metadata, no client), when it cannot.
	Error string `json:"error,omitempty"`
}

// Requirement is one env var a key-based server needs, and whether the viewer's sessions have it.
type Requirement struct {
	Name string `json:"name"`
	Set  bool   `json:"set"`
}

// HandleList routes /api/connections: GET lists, DELETE /api/connections/{id} disconnects.
func (c *Connections) HandleList(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user, _ := moduleapi.ViewerFromContext(ctx)
	if user.UserID == "" {
		http.Error(w, "not authenticated", http.StatusUnauthorized)
		return
	}
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/connections"), "/")
	switch {
	case rest == "" && r.Method == http.MethodGet:
		out, err := c.list(ctx, user.UserID)
		if err != nil {
			slog.ErrorContext(ctx, "mcpgrant: list connections failed", "error", err, "user", user.UserID)
			http.Error(w, "failed to list connections", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(out)
	case rest != "" && !strings.Contains(rest, "/") && r.Method == http.MethodDelete:
		// The grant is keyed by id alone, so a server since removed from the packs still disconnects.
		st := NewStore(rest, c.Registry.Vault, nil)
		if err := st.Delete(ctx, user.UserID); err != nil {
			slog.ErrorContext(ctx, "mcpgrant: disconnect failed", "server", rest, "error", err, "user", user.UserID)
			http.Error(w, "failed to disconnect", http.StatusInternalServerError)
			return
		}
		slog.InfoContext(ctx, "mcpgrant: account disconnected", "server", rest, "user", user.UserID)
		w.WriteHeader(http.StatusNoContent)
	default:
		http.Error(w, "want GET /api/connections or DELETE /api/connections/{id}", http.StatusNotFound)
	}
}

func (c *Connections) list(ctx context.Context, userID string) ([]Connection, error) {
	servers, err := c.Servers.ForUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	var set map[string]bool
	if c.Secrets != nil {
		if set, err = c.Secrets.Names(ctx, userID); err != nil {
			return nil, err
		}
	}
	out := []Connection{}
	for _, s := range servers {
		row := Connection{ID: s.ID, Title: s.DisplayTitle(), Pack: s.Pack, Auth: "none"}
		if s.Auth != mcpspec.AuthOAuth {
			for _, v := range s.Requires {
				row.Requires = append(row.Requires, Requirement{Name: v, Set: set[v]})
			}
			if len(row.Requires) > 0 {
				row.Auth = "key"
			}
			row.Available = true
			out = append(out, row)
			continue
		}
		row.Auth = mcpspec.AuthOAuth
		if _, perr := c.Registry.Provider(ctx, s); perr != nil {
			row.Error = perr.Error()
		} else {
			row.Available = true
		}
		st, err := StatusStore(s, c.Registry.Vault).Status(ctx, userID)
		if err != nil {
			return nil, err
		}
		row.Connected, row.ConnectedAt, row.Lapse = st.Connected, st.ConnectedAt, st.Lapse
		out = append(out, row)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// HandleConnect is GET /api/connections/{id}/connect[?return=/path]: a full-page navigation that resolves a
// client, parks the flow in a cookie and sends the browser to the server's consent screen.
func (c *Connections) HandleConnect(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user, _ := moduleapi.ViewerFromContext(ctx)
	if user.UserID == "" {
		http.Error(w, "not authenticated", http.StatusUnauthorized)
		return
	}
	id, ok := strings.CutSuffix(strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/connections/"), "/"), "/connect")
	if !ok || id == "" || strings.Contains(id, "/") {
		http.Error(w, "want /api/connections/{id}/connect", http.StatusNotFound)
		return
	}
	servers, err := c.Servers.ForUser(ctx, user.UserID)
	if err != nil {
		http.Error(w, "failed to read your packs", http.StatusInternalServerError)
		return
	}
	s, ok := servers[id]
	if !ok || s.Auth != mcpspec.AuthOAuth {
		http.Error(w, "no oauth MCP server "+id+" in your packs", http.StatusBadRequest)
		return
	}
	prov, err := c.Registry.Provider(ctx, s)
	if err != nil {
		slog.WarnContext(ctx, "mcpgrant: server cannot be connected", "server", id, "error", err)
		settle(w, r, id, "failed")
		return
	}
	cl := c.Registry.Client(prov)
	clientID, err := cl.Register(ctx)
	if err != nil {
		slog.ErrorContext(ctx, "mcpgrant: client registration failed", "server", id, "error", err)
		settle(w, r, id, "failed")
		return
	}
	f, err := c.flow().Begin(w, id, clientID, user.UserID, dashboardPath(r.URL.Query().Get("return")))
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, cl.AuthorizeURLFor(clientID, f.State, f.Verifier), http.StatusFound)
}

// HandleCallback is /auth/mcp/callback for every server: it checks the flow belongs to the
// signed-in user, exchanges the code and stores the grant under the server id.
func (c *Connections) HandleCallback(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user, _ := moduleapi.ViewerFromContext(ctx)
	if user.UserID == "" {
		http.Error(w, "not authenticated", http.StatusUnauthorized)
		return
	}
	f, ferr := c.flow().Finish(w, r, user.UserID)
	q := r.URL.Query()
	if e := q.Get("error"); e != "" {
		slog.WarnContext(ctx, "mcpgrant: authorization declined", "server", f.Key, "error", e,
			"description", q.Get("error_description"))
		settle(w, r, f.Key, "failed")
		return
	}
	if ferr != nil {
		slog.WarnContext(ctx, "mcpgrant: flow state rejected", "server", f.Key, "user", user.UserID)
		settle(w, r, f.Key, "failed")
		return
	}
	servers, err := c.Servers.ForUser(ctx, user.UserID)
	s, ok := servers[f.Key]
	if err != nil || !ok {
		settle(w, r, f.Key, "failed")
		return
	}
	prov, err := c.Registry.Provider(ctx, s)
	if err != nil {
		settle(w, r, f.Key, "failed")
		return
	}
	clientID := f.ClientID
	if prov.ClientID != "" {
		clientID = prov.ClientID
	}
	cl := c.Registry.Client(prov)
	tok, err := cl.Exchange(ctx, clientID, q.Get("code"), f.Verifier)
	if err != nil {
		slog.ErrorContext(ctx, "mcpgrant: code exchange failed", "server", f.Key, "error", err, "user", user.UserID)
		switch {
		case errors.Is(err, ErrWrongWorkspace):
			settle(w, r, f.Key, "wrong-workspace")
		default:
			if errors.Is(err, ErrRejected) {
				cl.Forget(ctx)
			}
			settle(w, r, f.Key, "failed")
		}
		return
	}
	if err := c.Registry.Store(cl).Save(ctx, user.UserID, tok); err != nil {
		slog.ErrorContext(ctx, "mcpgrant: failed to store grant", "server", f.Key, "error", err, "user", user.UserID)
		settle(w, r, f.Key, "failed")
		return
	}
	slog.InfoContext(ctx, "mcpgrant: account connected", "server", f.Key, "user", user.UserID)
	if f.Return != "" {
		http.Redirect(w, r, f.Return, http.StatusFound)
		return
	}
	settle(w, r, f.Key, "connected")
}

// dashboardPath keeps ret only when it is a path on this origin, so the callback is no open redirect.
func dashboardPath(ret string) string {
	u, err := url.Parse(ret)
	if err != nil || !strings.HasPrefix(ret, "/") || strings.HasPrefix(ret, "//") || strings.Contains(ret, "\\") ||
		u.Scheme != "" || u.Host != "" || strings.HasPrefix(ret, SettingsPath) {
		return ""
	}
	return ret
}

func settle(w http.ResponseWriter, r *http.Request, id, outcome string) {
	http.Redirect(w, r, SettingsPath+"?"+url.Values{"connection": {id}, "outcome": {outcome}}.Encode(), http.StatusFound)
}
