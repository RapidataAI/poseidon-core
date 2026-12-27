// Package oauthgrant takes a person's OAuth grant in the browser (authorization code with PKCE) and
// keeps it in a module's per-person vault, renewing it on read; the token never leaves the gateway.
package oauthgrant

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

const registeredClientName = "Poseidon"

// Config is one authorization server and the client the gateway is there.
type Config struct {
	AuthorizeURL string
	TokenURL     string
	// RegisterURL is the RFC 7591 endpoint, used only when ClientID is empty.
	RegisterURL string
	// ClientID/ClientSecret identify a pre-registered app; an empty ClientID registers a public
	// client per connect flow instead.
	ClientID     string
	ClientSecret string
	Scopes       string
	// AuthorizeParams are extra authorize-URL parameters; the flow's own always win.
	AuthorizeParams map[string]string
	// Resource, when set, is sent as the RFC 8707 resource indicator on authorize and token calls.
	Resource string
	// TeamID, when set, is the only Slack workspace a grant may belong to.
	TeamID string
}

// ErrRejected marks an exchange or refresh the authorization server refused —
// a consumed code, a rotated-away refresh token, a revoked grant. Terminal.
var ErrRejected = errors.New("oauthgrant: authorization rejected")

// ErrWrongWorkspace means the grant belongs to a workspace other than the
// provider's TeamID.
var ErrWrongWorkspace = errors.New("oauthgrant: grant is for another workspace")

// Token is one grant. RefreshToken rotates: storing the new one invalidates the old. ClientID is
// the client the grant belongs to, which every later refresh must present.
type Token struct {
	ClientID     string
	AccessToken  string
	RefreshToken string
	ExpiresAt    time.Time
	TeamID       string
}

// Client performs client registration and the token exchanges for one authorization server.
type Client struct {
	P           Config
	RedirectURL string
	HTTP        *http.Client
	// Cache reuses one dynamic registration per authorization server; nil registers per flow.
	Cache ClientCache
	now   func() time.Time
}

// NewClient builds a client. redirectURL is the gateway's /auth/<name>/callback.
func NewClient(p Config, redirectURL string) *Client {
	return &Client{P: p, RedirectURL: redirectURL, HTTP: &http.Client{Timeout: 15 * time.Second}, now: time.Now}
}

func (c *Client) clock() time.Time {
	if c.now == nil {
		return time.Now()
	}
	return c.now()
}

// Register returns the client id a connect flow uses: the pre-registered one, the cached public (PKCE,
// no secret) client for this server, or a new one. It travels with the flow and is stored with the grant.
func (c *Client) Register(ctx context.Context) (string, error) {
	if c.P.ClientID != "" {
		return c.P.ClientID, nil
	}
	issuer, scopes := origin(c.P.RegisterURL), scopeSet(c.P.Scopes)
	if c.Cache != nil {
		if id, err := c.Cache.Get(ctx, issuer, c.RedirectURL, scopes); err == nil && id != "" {
			return id, nil
		}
	}
	id, err := c.register(ctx)
	if err == nil && c.Cache != nil {
		_ = c.Cache.Put(ctx, issuer, c.RedirectURL, scopes, id)
	}
	return id, err
}

// Forget drops a cached registration the authorization server no longer honours.
func (c *Client) Forget(ctx context.Context) {
	if c.Cache != nil && c.P.ClientID == "" {
		_ = c.Cache.Delete(ctx, origin(c.P.RegisterURL), c.RedirectURL, scopeSet(c.P.Scopes))
	}
}

func (c *Client) register(ctx context.Context) (string, error) {
	body, _ := json.Marshal(map[string]any{
		"client_name":                registeredClientName,
		"redirect_uris":              []string{c.RedirectURL},
		"grant_types":                []string{"authorization_code", "refresh_token"},
		"response_types":             []string{"code"},
		"token_endpoint_auth_method": "none",
		"scope":                      c.P.Scopes,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.P.RegisterURL, strings.NewReader(string(body)))
	if err != nil {
		return "", fmt.Errorf("oauthgrant: build register request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return "", fmt.Errorf("oauthgrant: register request failed: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode/100 != 2 {
		return "", fmt.Errorf("oauthgrant: register: %s: %s", resp.Status, strings.TrimSpace(string(raw)))
	}
	var out struct {
		ClientID string  `json:"client_id"`
		Scope    *string `json:"scope"`
	}
	if err := json.Unmarshal(raw, &out); err != nil || out.ClientID == "" {
		return "", fmt.Errorf("oauthgrant: register response carried no client_id")
	}
	// RFC 7591 lets a server leave scope out of its answer; only an answer that names scopes is checked.
	if out.Scope != nil {
		if missing := missingScopes(c.P.Scopes, *out.Scope); len(missing) > 0 {
			return "", fmt.Errorf("oauthgrant: register: the server registered the client without %s",
				strings.Join(missing, " "))
		}
	}
	return out.ClientID, nil
}

// NewVerifier returns a PKCE code verifier (RFC 7636 §4.1).
func NewVerifier() (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("oauthgrant: generate verifier: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

// Challenge is the S256 code challenge of verifier.
func Challenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// AuthorizeURLFor is where to send the browser to start a flow.
func (c *Client) AuthorizeURLFor(clientID, state, verifier string) string {
	q := url.Values{
		"response_type":         {"code"},
		"client_id":             {clientID},
		"redirect_uri":          {c.RedirectURL},
		"scope":                 {c.P.Scopes},
		"state":                 {state},
		"code_challenge":        {Challenge(verifier)},
		"code_challenge_method": {"S256"},
	}
	for k, v := range c.P.AuthorizeParams {
		if !q.Has(k) {
			q.Set(k, v)
		}
	}
	if c.P.Resource != "" {
		q.Set("resource", c.P.Resource)
	}
	if c.P.TeamID != "" {
		q.Set("team", c.P.TeamID)
	}
	u, err := url.Parse(c.P.AuthorizeURL)
	if err != nil {
		return c.P.AuthorizeURL + "?" + q.Encode()
	}
	// RFC 6749 §3.1: the endpoint's own query must be kept, and a second "?" would break it.
	for k, v := range u.Query() {
		if !q.Has(k) {
			q[k] = v
		}
	}
	u.RawQuery = q.Encode()
	return u.String()
}

// Exchange trades an authorization code for a grant, refusing one issued for
// a workspace other than the provider's TeamID.
func (c *Client) Exchange(ctx context.Context, clientID, code, verifier string) (Token, error) {
	tok, err := c.post(ctx, clientID, url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {c.RedirectURL},
		"code_verifier": {verifier},
	})
	if err != nil {
		return Token{}, err
	}
	if c.P.TeamID != "" && tok.TeamID != c.P.TeamID {
		return Token{}, fmt.Errorf("%w: got %q", ErrWrongWorkspace, tok.TeamID)
	}
	return tok, nil
}

// Refresh trades a rotating refresh token for a fresh grant.
func (c *Client) Refresh(ctx context.Context, clientID, refreshToken string) (Token, error) {
	if strings.TrimSpace(refreshToken) == "" {
		return Token{}, fmt.Errorf("%w: no refresh token stored", ErrRejected)
	}
	return c.post(ctx, clientID, url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {refreshToken},
	})
}

func (c *Client) post(ctx context.Context, clientID string, form url.Values) (Token, error) {
	form.Set("client_id", clientID)
	if c.P.ClientSecret != "" {
		form.Set("client_secret", c.P.ClientSecret)
	}
	if c.P.Resource != "" {
		form.Set("resource", c.P.Resource)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.P.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return Token{}, fmt.Errorf("oauthgrant: build token request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return Token{}, fmt.Errorf("oauthgrant: token request failed: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode/100 == 4 {
		return Token{}, fmt.Errorf("%w: %s: %s", ErrRejected, resp.Status, strings.TrimSpace(string(raw)))
	}
	if resp.StatusCode/100 != 2 {
		return Token{}, fmt.Errorf("oauthgrant: token endpoint: %s: %s", resp.Status, strings.TrimSpace(string(raw)))
	}
	var payload struct {
		OK           *bool  `json:"ok"`
		Error        string `json:"error"`
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int64  `json:"expires_in"`
		Team         struct {
			ID string `json:"id"`
		} `json:"team"`
		// Slack's oauth.v2.access puts a grant of user scopes alone here, not at the top.
		AuthedUser struct {
			AccessToken  string `json:"access_token"`
			RefreshToken string `json:"refresh_token"`
			ExpiresIn    int64  `json:"expires_in"`
		} `json:"authed_user"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return Token{}, fmt.Errorf("oauthgrant: decode token response: %w", err)
	}
	// Slack answers a refusal with HTTP 200 and ok:false.
	if (payload.OK != nil && !*payload.OK) || payload.Error != "" {
		return Token{}, fmt.Errorf("%w: %s", ErrRejected, payload.Error)
	}
	if u := payload.AuthedUser; payload.AccessToken == "" && u.AccessToken != "" {
		payload.AccessToken, payload.RefreshToken, payload.ExpiresIn = u.AccessToken, u.RefreshToken, u.ExpiresIn
	}
	if payload.AccessToken == "" {
		return Token{}, fmt.Errorf("%w: response carried no access_token", ErrRejected)
	}
	tok := Token{ClientID: clientID, AccessToken: payload.AccessToken, RefreshToken: payload.RefreshToken,
		TeamID: payload.Team.ID}
	if payload.ExpiresIn > 0 {
		tok.ExpiresAt = c.clock().Add(time.Duration(payload.ExpiresIn) * time.Second)
	}
	return tok, nil
}

// ClientCache keeps one dynamically registered client per authorization server, redirect URI and
// scope set (scopeSet), so servers asking the same issuer for different scopes never share one.
type ClientCache interface {
	Get(ctx context.Context, issuer, redirect, scopes string) (string, error)
	Put(ctx context.Context, issuer, redirect, scopes, clientID string) error
	Delete(ctx context.Context, issuer, redirect, scopes string) error
}

// scopeSet is scopes sorted and deduplicated, so the same set always names the same cached client.
func scopeSet(scopes string) string {
	f := strings.Fields(scopes)
	slices.Sort(f)
	return strings.Join(slices.Compact(f), " ")
}

func missingScopes(requested, granted string) []string {
	have := map[string]bool{}
	for s := range strings.FieldsSeq(granted) {
		have[s] = true
	}
	var missing []string
	for s := range strings.FieldsSeq(scopeSet(requested)) {
		if !have[s] {
			missing = append(missing, s)
		}
	}
	return missing
}

func origin(u string) string {
	p, err := url.Parse(u)
	if err != nil {
		return ""
	}
	return p.Scheme + "://" + p.Host
}
