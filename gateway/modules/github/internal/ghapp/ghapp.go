// Package ghapp acts as a GitHub App: it signs App JWTs, finds installations, and mints and revokes
// installation tokens. It caches only the App's installation list; callers own token lifetimes.
package ghapp

import (
	"bytes"
	"context"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// MaxRepositories is the most repository_ids GitHub accepts on one installation token.
const MaxRepositories = 500

// App is one GitHub App: its id and private key.
type App struct {
	id      string
	key     *rsa.PrivateKey
	baseURL string
	HTTP    *http.Client
	Now     func() time.Time

	installsMu      sync.Mutex
	installs        []Installation
	installsFetched time.Time
}

// installsTTL is how long the installation list answers lookups; a miss re-reads it at most once per
// installsMissRefresh, so an account that just installed the App is found within a minute.
const (
	installsTTL         = 10 * time.Minute
	installsMissRefresh = time.Minute
)

// New is the App with this id and PEM private key (PKCS#1, as GitHub issues it, or PKCS#8).
// baseURL "" is api.github.com.
func New(id string, pemKey []byte, baseURL string) (*App, error) {
	if strings.TrimSpace(id) == "" {
		return nil, errors.New("ghapp: the App id is empty")
	}
	block, _ := pem.Decode(pemKey)
	if block == nil {
		return nil, errors.New("ghapp: the private key is not PEM")
	}
	key, err := x509.ParsePKCS1PrivateKey(block.Bytes)
	if err != nil {
		k8, err8 := x509.ParsePKCS8PrivateKey(block.Bytes)
		rsaKey, ok := k8.(*rsa.PrivateKey)
		if err8 != nil || !ok {
			return nil, fmt.Errorf("ghapp: the private key is neither PKCS#1 nor PKCS#8 RSA: %w", err)
		}
		key = rsaKey
	}
	if baseURL == "" {
		baseURL = "https://api.github.com"
	}
	return &App{id: strings.TrimSpace(id), key: key, baseURL: strings.TrimRight(baseURL, "/"),
		HTTP: &http.Client{Timeout: 20 * time.Second}, Now: time.Now}, nil
}

// ID is the App's numeric id as configured.
func (a *App) ID() string { return a.id }

// APIError is a non-2xx answer from GitHub.
type APIError struct {
	Status int
	Body   string
	Path   string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("github %s -> %d: %s", e.Path, e.Status, e.Body)
}

// IsStatus reports whether err is a GitHub answer with this status.
func IsStatus(err error, status int) bool {
	var api *APIError
	return errors.As(err, &api) && api.Status == status
}

// JWT is a fresh App JWT, valid for nine minutes.
func (a *App) JWT() (string, error) {
	now := a.Now()
	t := jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.RegisteredClaims{
		Issuer:    a.id,
		IssuedAt:  jwt.NewNumericDate(now.Add(-time.Minute)),
		ExpiresAt: jwt.NewNumericDate(now.Add(9 * time.Minute)),
	})
	s, err := t.SignedString(a.key)
	if err != nil {
		return "", fmt.Errorf("ghapp: sign: %w", err)
	}
	return s, nil
}

// AsApp calls the API with an App JWT.
func (a *App) AsApp(ctx context.Context, method, path string, body, out any) error {
	bearer, err := a.JWT()
	if err != nil {
		return err
	}
	return a.Do(ctx, "Bearer "+bearer, method, path, body, out)
}

// Info is the App's own record.
type Info struct {
	ID   int64  `json:"id"`
	Slug string `json:"slug"`
}

// Self is GET /app.
func (a *App) Self(ctx context.Context) (Info, error) {
	var out Info
	err := a.AsApp(ctx, http.MethodGet, "/app", nil, &out)
	return out, err
}

// Installation is one installation of the App on an account.
type Installation struct {
	ID      int64 `json:"id"`
	Account struct {
		Login string `json:"login"`
		Type  string `json:"type"`
	} `json:"account"`
	// Permissions is what the account accepted; nil when GitHub did not say.
	Permissions map[string]string `json:"permissions"`
}

// InstallationForRepo is the installation that reaches repo ("owner/name").
func (a *App) InstallationForRepo(ctx context.Context, repo string) (Installation, error) {
	var inst Installation
	err := a.AsApp(ctx, http.MethodGet, "/repos/"+repo+"/installation", nil, &inst)
	return inst, err
}

// InstallationForAccount is the installation on an org or user account, read from the App's
// installation list; a 404 APIError when the App is not installed there.
func (a *App) InstallationForAccount(ctx context.Context, login string) (Installation, error) {
	a.installsMu.Lock()
	defer a.installsMu.Unlock()
	age := a.Now().Sub(a.installsFetched)
	if a.installsFetched.IsZero() || age >= installsTTL {
		if err := a.refreshInstallationsLocked(ctx); err != nil {
			return Installation{}, err
		}
	} else if inst, ok := a.findInstallationLocked(login); ok {
		return inst, nil
	} else if age >= installsMissRefresh {
		if err := a.refreshInstallationsLocked(ctx); err != nil {
			return Installation{}, err
		}
	}
	if inst, ok := a.findInstallationLocked(login); ok {
		return inst, nil
	}
	return Installation{}, &APIError{Status: http.StatusNotFound, Path: "GET /app/installations",
		Body: "the App is not installed on " + login}
}

func (a *App) findInstallationLocked(login string) (Installation, bool) {
	for _, inst := range a.installs {
		if strings.EqualFold(inst.Account.Login, login) {
			return inst, true
		}
	}
	return Installation{}, false
}

func (a *App) refreshInstallationsLocked(ctx context.Context) error {
	all, err := a.Installations(ctx)
	if err != nil {
		return err
	}
	a.installs, a.installsFetched = all, a.Now()
	return nil
}

// Installations is every installation of the App (GET /app/installations).
func (a *App) Installations(ctx context.Context) ([]Installation, error) {
	var all []Installation
	for page := 1; ; page++ {
		var batch []Installation
		path := fmt.Sprintf("/app/installations?per_page=100&page=%d", page)
		if err := a.AsApp(ctx, http.MethodGet, path, nil, &batch); err != nil {
			return nil, err
		}
		all = append(all, batch...)
		if len(batch) < 100 {
			return all, nil
		}
	}
}

// Token is a minted installation token.
type Token struct {
	Token       string            `json:"token"`
	ExpiresAt   time.Time         `json:"expires_at"`
	Permissions map[string]string `json:"permissions"`
}

// Mint creates an installation token narrowed to repoIDs (nil: every repo the installation
// reaches) and permissions (nil: the App's own).
func (a *App) Mint(
	ctx context.Context, installation int64, repoIDs []int64, permissions map[string]string,
) (Token, error) {
	body := map[string]any{}
	if repoIDs != nil {
		body["repository_ids"] = repoIDs
	}
	if len(permissions) > 0 {
		body["permissions"] = permissions
	}
	return a.mintWithBody(ctx, installation, body)
}

// MintForRepos creates an installation token narrowed to repository names (nil: all) and permissions.
func (a *App) MintForRepos(
	ctx context.Context, installation int64, repos []string, permissions map[string]string,
) (Token, error) {
	body := map[string]any{}
	if len(repos) > 0 {
		body["repositories"] = repos
	}
	if len(permissions) > 0 {
		body["permissions"] = permissions
	}
	return a.mintWithBody(ctx, installation, body)
}

func (a *App) mintWithBody(ctx context.Context, installation int64, body map[string]any) (Token, error) {
	var tok Token
	path := fmt.Sprintf("/app/installations/%d/access_tokens", installation)
	if err := a.AsApp(ctx, http.MethodPost, path, body, &tok); err != nil {
		return Token{}, err
	}
	if tok.Token == "" {
		return Token{}, fmt.Errorf("ghapp: %s returned no token", path)
	}
	return tok, nil
}

// Revoke invalidates an installation token; one already expired or revoked is no error.
func (a *App) Revoke(ctx context.Context, token string) error {
	err := a.Do(ctx, "token "+token, http.MethodDelete, "/installation/token", nil, nil)
	if IsStatus(err, http.StatusUnauthorized) || IsStatus(err, http.StatusNotFound) {
		return nil
	}
	return err
}

// UserInstallations is every installation of this App the user-to-server token's person can reach.
func (a *App) UserInstallations(ctx context.Context, userToken string) ([]Installation, error) {
	var all []Installation
	for page := 1; ; page++ {
		var out struct {
			Installations []Installation `json:"installations"`
		}
		path := fmt.Sprintf("/user/installations?per_page=100&page=%d", page)
		if err := a.Do(ctx, "token "+userToken, http.MethodGet, path, nil, &out); err != nil {
			return nil, err
		}
		all = append(all, out.Installations...)
		if len(out.Installations) < 100 {
			return all, nil
		}
	}
}

// UserInstallationRepoIDs lists the repos the person reaches in installation, stopping past limit;
// over is true when there were more than limit.
func (a *App) UserInstallationRepoIDs(
	ctx context.Context, userToken string, installation int64, limit int,
) (ids []int64, over bool, err error) {
	for page := 1; ; page++ {
		var out struct {
			Repositories []struct {
				ID int64 `json:"id"`
			} `json:"repositories"`
		}
		path := fmt.Sprintf("/user/installations/%d/repositories?per_page=100&page=%d", installation, page)
		if err := a.Do(ctx, "token "+userToken, http.MethodGet, path, nil, &out); err != nil {
			return nil, false, err
		}
		for _, r := range out.Repositories {
			ids = append(ids, r.ID)
		}
		if len(ids) > limit {
			return nil, true, nil
		}
		if len(out.Repositories) < 100 {
			return ids, false, nil
		}
	}
}

// User is a GitHub account's id and login.
type User struct {
	ID    int64  `json:"id"`
	Login string `json:"login"`
}

// GetUser is GET /users/{login} with token (an installation token suffices).
func (a *App) GetUser(ctx context.Context, token, login string) (User, error) {
	var u User
	err := a.Do(ctx, "token "+token, http.MethodGet, "/users/"+url.PathEscape(login), nil, &u)
	return u, err
}

// Do calls the API with the given Authorization header value.
func (a *App) Do(ctx context.Context, auth, method, path string, body, out any) error {
	var r io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		r = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, a.baseURL+path, r)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", auth)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := a.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet := string(raw)
		if len(snippet) > 300 {
			snippet = snippet[:300]
		}
		p, _, _ := strings.Cut(path, "?")
		return &APIError{Status: resp.StatusCode, Body: snippet, Path: method + " " + p}
	}
	if out != nil && len(raw) > 0 {
		return json.Unmarshal(raw, out)
	}
	return nil
}
