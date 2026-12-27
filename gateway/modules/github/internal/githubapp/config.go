// Package githubapp implements the GitHub App user-to-server OAuth flow that
// fills the GitHub credential slot, and the exchange that renews it.
package githubapp

import (
	"errors"
	"os"
	"strings"
)

// GitHub's own OAuth endpoints. Both are overridable on Config so tests can
// point at an httptest server.
const (
	DefaultAuthorizeURL = "https://github.com/login/oauth/authorize"
	DefaultTokenURL     = "https://github.com/login/oauth/access_token"
	DefaultAPIBaseURL   = "https://api.github.com"
)

// Config is the GitHub App's OAuth configuration.
type Config struct {
	// ClientID is the App's OAuth client id (`Iv1.…` or `Iv23li…`), not the
	// numeric App id.
	ClientID string

	// ClientSecret authenticates the token exchange and doubles as the HMAC
	// key binding a flow's `state` to the signed-in user (see state.go).
	ClientSecret string

	// RedirectURL must byte-match a callback URL registered on the App, or
	// GitHub refuses the authorize request.
	RedirectURL string

	// Slug is the App's URL name, used to link a user at the installation
	// page when their token carries no access. Optional.
	Slug         string
	Host         string
	AuthorizeURL string
	TokenURL     string
	APIBaseURL   string
}

// ConfigFromEnv reads the App configuration from os.Getenv.
func ConfigFromEnv() (*Config, error) { return ConfigFromEnvFunc(os.Getenv) }

// ConfigFromEnvFunc reads the App configuration via getenv; nil when client id is unset.
func ConfigFromEnvFunc(getenv func(string) string) (*Config, error) {
	clientID := strings.TrimSpace(getenv("POSEIDON_GITHUB_APP_CLIENT_ID"))
	if clientID == "" {
		return nil, nil
	}
	secret := strings.TrimSpace(getenv("POSEIDON_GITHUB_APP_CLIENT_SECRET"))
	if secret == "" {
		return nil, errors.New("POSEIDON_GITHUB_APP_CLIENT_SECRET is required when POSEIDON_GITHUB_APP_CLIENT_ID is set")
	}
	redirect := strings.TrimSpace(getenv("POSEIDON_GITHUB_APP_REDIRECT_URL"))
	if redirect == "" {
		return nil, errors.New("POSEIDON_GITHUB_APP_REDIRECT_URL is required when POSEIDON_GITHUB_APP_CLIENT_ID is set")
	}
	host := strings.TrimSpace(getenv("POSEIDON_VCS_HOST"))
	if host == "" {
		host = strings.TrimSpace(getenv("GITHUB_HOST"))
	}
	host = strings.TrimRight(strings.TrimPrefix(strings.TrimPrefix(host, "https://"), "http://"), "/")
	apiBase := strings.TrimRight(strings.TrimSpace(getenv("POSEIDON_GITHUB_API_BASE_URL")), "/")
	return &Config{
		ClientID:     clientID,
		ClientSecret: secret,
		RedirectURL:  redirect,
		Slug:         strings.TrimSpace(getenv("POSEIDON_GITHUB_APP_SLUG")),
		Host:         host,
		APIBaseURL:   apiBase,
	}, nil
}

func (c Config) host() string {
	if c.Host != "" {
		return c.Host
	}
	return "github.com"
}

func (c Config) withDefaults() Config {
	h := c.host()
	if c.AuthorizeURL == "" {
		if h == "github.com" {
			c.AuthorizeURL = DefaultAuthorizeURL
		} else {
			c.AuthorizeURL = "https://" + h + "/login/oauth/authorize"
		}
	}
	if c.TokenURL == "" {
		if h == "github.com" {
			c.TokenURL = DefaultTokenURL
		} else {
			c.TokenURL = "https://" + h + "/login/oauth/access_token"
		}
	}
	if c.APIBaseURL == "" {
		if h == "github.com" {
			c.APIBaseURL = DefaultAPIBaseURL
		} else {
			c.APIBaseURL = "https://" + h + "/api/v3"
		}
	}
	return c
}

// InstallURL is where to send a user whose authorization carried no repository access.
func (c Config) InstallURL() string {
	if c.Slug == "" {
		return ""
	}
	return "https://" + c.host() + "/apps/" + c.Slug + "/installations/new"
}
