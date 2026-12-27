package githubapp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// ErrRejected marks an exchange or refresh GitHub refused — a consumed code, a
// rotated-away refresh token, a revoked authorization. Terminal, not retryable.
var ErrRejected = errors.New("githubapp: authorization rejected")

// Token is one user-to-server grant. RefreshToken is ROTATED on every refresh:
// the value returned here invalidates the one that bought it.
type Token struct {
	AccessToken           string
	RefreshToken          string
	ExpiresAt             time.Time
	RefreshTokenExpiresAt time.Time
}

// Client performs the two token-endpoint exchanges against GitHub.
type Client struct {
	cfg  Config
	http *http.Client
	now  func() time.Time
}

// NewClient builds a Client. A nil httpClient gets a 15s-timeout default.
func NewClient(cfg Config, httpClient *http.Client) *Client {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 15 * time.Second}
	}
	return &Client{cfg: cfg.withDefaults(), http: httpClient, now: time.Now}
}

// AuthorizeURL is where to send the browser to start a flow. GitHub Apps carry
// their permissions on the installation, so no `scope` is requested here.
func (c *Client) AuthorizeURL(state string) string {
	q := url.Values{
		"client_id":    {c.cfg.ClientID},
		"redirect_uri": {c.cfg.RedirectURL},
		"state":        {state},
	}
	return c.cfg.AuthorizeURL + "?" + q.Encode()
}

// Exchange trades an authorization code for a user-to-server token pair.
func (c *Client) Exchange(ctx context.Context, code string) (Token, error) {
	return c.post(ctx, url.Values{
		"client_id":     {c.cfg.ClientID},
		"client_secret": {c.cfg.ClientSecret},
		"code":          {code},
		"redirect_uri":  {c.cfg.RedirectURL},
	})
}

// Refresh trades a rotating refresh token for a fresh pair.
func (c *Client) Refresh(ctx context.Context, refreshToken string) (Token, error) {
	if strings.TrimSpace(refreshToken) == "" {
		return Token{}, fmt.Errorf("%w: no refresh token stored", ErrRejected)
	}
	return c.post(ctx, url.Values{
		"client_id":     {c.cfg.ClientID},
		"client_secret": {c.cfg.ClientSecret},
		"grant_type":    {"refresh_token"},
		"refresh_token": {refreshToken},
	})
}

// tokenResponse is GitHub's token payload. `error` shares the body with the
// tokens because a refusal arrives as HTTP 200 — see post.
type tokenResponse struct {
	AccessToken           string `json:"access_token"`
	RefreshToken          string `json:"refresh_token"`
	ExpiresIn             int64  `json:"expires_in"`
	RefreshTokenExpiresIn int64  `json:"refresh_token_expires_in"`
	Error                 string `json:"error"`
	ErrorDescription      string `json:"error_description"`
}

func (c *Client) post(ctx context.Context, form url.Values) (Token, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.cfg.TokenURL,
		strings.NewReader(form.Encode()))
	if err != nil {
		return Token{}, fmt.Errorf("githubapp: build token request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "poseidon-gateway")

	resp, err := c.http.Do(req)
	if err != nil {
		return Token{}, fmt.Errorf("githubapp: token request failed: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode/100 != 2 {
		return Token{}, fmt.Errorf("%w: %d %s: %s", ErrRejected,
			resp.StatusCode, resp.Status, strings.TrimSpace(string(raw)))
	}

	var payload tokenResponse
	if err := json.Unmarshal(raw, &payload); err != nil {
		return Token{}, fmt.Errorf("githubapp: decode token response: %w", err)
	}
	// GitHub answers a bad code or a dead refresh token with HTTP 200 and an
	// `error` field, so the status line alone never means success here.
	if payload.Error != "" {
		desc := payload.ErrorDescription
		if desc == "" {
			desc = payload.Error
		}
		return Token{}, fmt.Errorf("%w: %s: %s", ErrRejected, payload.Error, desc)
	}
	if payload.AccessToken == "" {
		return Token{}, fmt.Errorf("%w: response carried no access_token", ErrRejected)
	}

	now := c.now()
	tok := Token{AccessToken: payload.AccessToken, RefreshToken: payload.RefreshToken}
	if payload.ExpiresIn > 0 {
		tok.ExpiresAt = now.Add(time.Duration(payload.ExpiresIn) * time.Second)
	}
	if payload.RefreshTokenExpiresIn > 0 {
		tok.RefreshTokenExpiresAt = now.Add(time.Duration(payload.RefreshTokenExpiresIn) * time.Second)
	}
	return tok, nil
}

// HasInstallation reports whether the App is installed anywhere the user can
// reach. A token with no installation behind it can write nothing.
func (c *Client) HasInstallation(ctx context.Context, accessToken string) (bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		c.cfg.APIBaseURL+"/user/installations?per_page=1", nil)
	if err != nil {
		return false, fmt.Errorf("githubapp: build installations request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "poseidon-gateway")

	resp, err := c.http.Do(req)
	if err != nil {
		return false, fmt.Errorf("githubapp: installations request failed: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return false, fmt.Errorf("githubapp: installations: %d %s: %s",
			resp.StatusCode, resp.Status, strings.TrimSpace(string(raw)))
	}
	var payload struct {
		TotalCount int `json:"total_count"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return false, fmt.Errorf("githubapp: decode installations: %w", err)
	}
	return payload.TotalCount > 0, nil
}
