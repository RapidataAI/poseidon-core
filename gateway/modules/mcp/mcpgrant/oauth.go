package mcpgrant

import (
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/oauthgrant"
)

// Token is one grant; see oauthgrant.Token.
type Token = oauthgrant.Token

// Refresher renews a grant; Client.Refresh in production.
type Refresher = oauthgrant.Refresher

// Store keeps each person's grant for one server in the vault, under the server id.
type Store = oauthgrant.Store

// Status is what the dashboard shows. It never carries token bytes.
type Status = oauthgrant.Status

// Lapse says why a grant that was made no longer serves.
type Lapse = oauthgrant.Lapse

// ClientCache keeps one dynamically registered client per authorization server, redirect URI and scope set.
type ClientCache = oauthgrant.ClientCache

var (
	// ErrRejected marks an exchange or refresh the authorization server refused. Terminal.
	ErrRejected = oauthgrant.ErrRejected
	// ErrWrongWorkspace means the grant belongs to a workspace other than the provider's TeamID.
	ErrWrongWorkspace = oauthgrant.ErrWrongWorkspace
	// ErrNotConnected means the person has no usable grant and has to (re)connect.
	ErrNotConnected = oauthgrant.ErrNotConnected
)

// Client performs client registration and the token exchanges for one provider.
type Client struct {
	*oauthgrant.Client
	P Provider
}

// NewClient builds a client. redirectURL is the gateway's /auth/<name>/callback.
func NewClient(p Provider, redirectURL string) *Client {
	return &Client{Client: oauthgrant.NewClient(p.config(), redirectURL), P: p}
}

// NewStore builds the Store for server name. refresh may be nil in tests that never renew.
func NewStore(name string, vault moduleapi.SecretVault, refresh Refresher) *Store {
	return oauthgrant.NewStore(name, vault, refresh)
}

func (p Provider) config() oauthgrant.Config {
	c := oauthgrant.Config{AuthorizeURL: p.AuthorizeURL, TokenURL: p.TokenURL, RegisterURL: p.RegisterURL,
		ClientID: p.ClientID, ClientSecret: p.ClientSecret, Scopes: p.Scopes, AuthorizeParams: p.AuthorizeParams,
		TeamID: p.TeamID}
	if p.Resource {
		c.Resource = p.MCPURL
	}
	return c
}
