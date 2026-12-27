package mcpgrant

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/RapidataAI/poseidon-core/gateway/modules/mcp/sqlc"
	"github.com/RapidataAI/poseidon-core/pkg/mcpspec"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// OrgClient is the gateway's own app at an authorization server with no dynamic registration
// (Slack, Google). It is used only toward that server's token endpoint, so a pack file cannot redirect it.
type OrgClient struct {
	ClientID     string
	ClientSecret string
	// TeamID, when set, is the only Slack workspace a grant may belong to.
	TeamID string
}

// Registry turns an oauth mcp/<id>.yaml into the provider, client and grant store that serve it.
type Registry struct {
	// Vault holds each person's grants, one entry per server id.
	Vault moduleapi.SecretVault
	// RedirectURL is the one redirect_uri every server is sent: /auth/mcp/callback, or the public
	// forwarder to it when the gateway's own host is not one an authorization server accepts.
	RedirectURL string
	HTTP        *http.Client
	Discover    *Discoverer
	// OrgClients are keyed by the token endpoint's origin, e.g. "https://oauth2.googleapis.com".
	OrgClients map[string]OrgClient
	// Clients caches dynamic registrations; nil registers a client per connect flow.
	Clients ClientCache
	// ClientMetadataURL is the public URL of the gateway's client metadata document; empty when
	// no authorization server can fetch one.
	ClientMetadataURL string
}

// ErrNotOAuth is a server that is not auth: oauth.
var ErrNotOAuth = errors.New("mcpgrant: server is not an oauth server")

// Provider resolves s's endpoints: the file's own, else discovered from its url.
func (r *Registry) Provider(ctx context.Context, s mcpspec.Server) (Provider, error) {
	if s.Auth != mcpspec.AuthOAuth {
		return Provider{}, ErrNotOAuth
	}
	p := Provider{Name: s.ID, Title: s.DisplayTitle(), MCPURL: s.URL, Binding: GrantBinding(s), AllowTool: s.AllowTool,
		UnheldTool: s.UnheldTool}
	clientMetadata := false
	if s.OAuth != nil {
		p.AuthorizeURL, p.TokenURL, p.RegisterURL = s.OAuth.AuthorizeURL, s.OAuth.TokenURL, s.OAuth.RegisterURL
		p.Scopes, p.Resource, p.AuthorizeParams = s.OAuth.Scopes, s.OAuth.Resource, s.OAuth.AuthorizeParams
	}
	if p.AuthorizeURL == "" || p.TokenURL == "" {
		e, err := r.Discover.Discover(ctx, s.URL)
		if err != nil {
			return Provider{}, err
		}
		p.AuthorizeURL, p.TokenURL = or(p.AuthorizeURL, e.AuthorizeURL), or(p.TokenURL, e.TokenURL)
		p.RegisterURL, p.Scopes = or(p.RegisterURL, e.RegisterURL), or(p.Scopes, e.Scopes)
		p.Resource = p.Resource || e.Resource
		clientMetadata = e.ClientIDMetadata
	}
	if oc, ok := r.OrgClients[origin(p.TokenURL)]; ok {
		p.ClientID, p.ClientSecret, p.TeamID = oc.ClientID, oc.ClientSecret, oc.TeamID
	} else if p.RegisterURL == "" && clientMetadata && r.ClientMetadataURL != "" {
		p.ClientID, p.MetadataClient = r.ClientMetadataURL, true
	}
	if !p.Configured() {
		if clientMetadata {
			return p, fmt.Errorf("mcpgrant: %s takes a client metadata document, "+
				"but the gateway has no public redirect URL to serve one", origin(p.TokenURL))
		}
		return p, fmt.Errorf("mcpgrant: %s has no dynamic registration and no client in gateway config", origin(p.TokenURL))
	}
	return p, nil
}

// Client is the OAuth client for p.
func (r *Registry) Client(p Provider) *Client {
	c := NewClient(p, r.RedirectURL)
	if r.HTTP != nil {
		c.HTTP = r.HTTP
	}
	c.Cache = r.Clients
	return c
}

// Store holds each person's grant for the server c serves, refreshed through c.
func (r *Registry) Store(c *Client) *Store {
	st := NewStore(c.P.Name, r.Vault, c.Refresh)
	st.Bind = c.P.Binding
	return st
}

// StatusStore reads s's grants for Status only: it renews nothing.
func StatusStore(s mcpspec.Server, vault moduleapi.SecretVault) *Store {
	st := NewStore(s.ID, vault, nil)
	st.Bind = GrantBinding(s)
	return st
}

// GrantBinding is where s sends a grant's tokens: its url, and the token endpoint its file names
// (a discovered one follows from the url). A grant made for one binding is never sent to another.
func GrantBinding(s mcpspec.Server) string {
	b := s.URL
	if s.OAuth != nil && s.OAuth.TokenURL != "" {
		b += " token=" + s.OAuth.TokenURL
	}
	return b
}

func or(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func origin(u string) string {
	p, err := url.Parse(u)
	if err != nil {
		return ""
	}
	return p.Scheme + "://" + p.Host
}

// DBClients is ClientCache on Postgres mcp.oauth_clients.
type DBClients struct{ DB *pgxpool.Pool }

// Get returns "" when nothing is registered yet.
func (c DBClients) Get(ctx context.Context, issuer, redirect, scopes string) (string, error) {
	id, err := sqlc.New(c.DB).GetOAuthClient(ctx,
		sqlc.GetOAuthClientParams{Issuer: issuer, RedirectUri: redirect, Scopes: scopes})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return id, err
}

func (c DBClients) Put(ctx context.Context, issuer, redirect, scopes, clientID string) error {
	return sqlc.New(c.DB).PutOAuthClient(ctx,
		sqlc.PutOAuthClientParams{Issuer: issuer, RedirectUri: redirect, Scopes: scopes, ClientID: clientID})
}

func (c DBClients) Delete(ctx context.Context, issuer, redirect, scopes string) error {
	return sqlc.New(c.DB).DeleteOAuthClient(ctx,
		sqlc.DeleteOAuthClientParams{Issuer: issuer, RedirectUri: redirect, Scopes: scopes})
}
