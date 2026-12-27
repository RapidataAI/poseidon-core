package mcpgrant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Endpoints are an authorization server's, as its metadata (RFC 8414) publishes them.
type Endpoints struct {
	Issuer       string
	AuthorizeURL string
	TokenURL     string
	RegisterURL  string
	Scopes       string
	// Resource is true when the server published protected-resource metadata (RFC 9728), whose
	// clients must send the RFC 8707 resource indicator.
	Resource bool
	// ClientIDMetadata is true when the server accepts a client metadata document's URL as client_id.
	ClientIDMetadata bool
}

// ErrNoMetadata means neither the MCP server nor its origin publishes OAuth metadata.
var ErrNoMetadata = errors.New("mcpgrant: no OAuth metadata found")

const discoveryTTL = time.Hour

// Discoverer finds an MCP server's authorization server: protected-resource metadata
// (RFC 9728) first, else authorization-server metadata at the MCP server's own origin.
type Discoverer struct {
	HTTP *http.Client

	mu    sync.Mutex
	cache map[string]cached
}

type cached struct {
	e  Endpoints
	at time.Time
}

// Discover returns mcpURL's endpoints, cached for an hour.
func (d *Discoverer) Discover(ctx context.Context, mcpURL string) (Endpoints, error) {
	d.mu.Lock()
	if c, ok := d.cache[mcpURL]; ok && time.Since(c.at) < discoveryTTL {
		d.mu.Unlock()
		return c.e, nil
	}
	d.mu.Unlock()
	e, err := d.discover(ctx, mcpURL)
	if err != nil {
		return Endpoints{}, err
	}
	d.mu.Lock()
	if d.cache == nil {
		d.cache = map[string]cached{}
	}
	d.cache[mcpURL] = cached{e: e, at: time.Now()}
	d.mu.Unlock()
	return e, nil
}

func (d *Discoverer) discover(ctx context.Context, mcpURL string) (Endpoints, error) {
	u, err := url.Parse(mcpURL)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return Endpoints{}, fmt.Errorf("mcpgrant: %q is not an https url", mcpURL)
	}
	var prm struct {
		AuthorizationServers []string `json:"authorization_servers"`
		ScopesSupported      []string `json:"scopes_supported"`
	}
	issuers := []string{u.Scheme + "://" + u.Host}
	resource := false
	for _, p := range wellKnown(u, "oauth-protected-resource") {
		if d.getJSON(ctx, p, &prm) == nil && len(prm.AuthorizationServers) > 0 {
			issuers, resource = prm.AuthorizationServers, true
			break
		}
	}
	for _, issuer := range issuers {
		iu, err := url.Parse(issuer)
		if err != nil || iu.Scheme != "https" || iu.Host == "" {
			continue
		}
		for _, p := range append(wellKnown(iu, "oauth-authorization-server"), wellKnown(iu, "openid-configuration")...) {
			var md struct {
				Issuer                string   `json:"issuer"`
				AuthorizationEndpoint string   `json:"authorization_endpoint"`
				TokenEndpoint         string   `json:"token_endpoint"`
				RegistrationEndpoint  string   `json:"registration_endpoint"`
				ScopesSupported       []string `json:"scopes_supported"`
				ClientIDMetadata      bool     `json:"client_id_metadata_document_supported"`
			}
			if d.getJSON(ctx, p, &md) != nil || !isHTTPSURL(md.AuthorizationEndpoint) || !isHTTPSURL(md.TokenEndpoint) {
				continue
			}
			if md.RegistrationEndpoint != "" && !isHTTPSURL(md.RegistrationEndpoint) {
				continue
			}
			scopes := prm.ScopesSupported
			if len(scopes) == 0 {
				scopes = md.ScopesSupported
			}
			return Endpoints{Issuer: issuer, AuthorizeURL: md.AuthorizationEndpoint, TokenURL: md.TokenEndpoint,
				RegisterURL: md.RegistrationEndpoint, Scopes: strings.Join(scopes, " "), Resource: resource,
				ClientIDMetadata: md.ClientIDMetadata}, nil
		}
	}
	return Endpoints{}, fmt.Errorf("%w for %s", ErrNoMetadata, mcpURL)
}

func isHTTPSURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Host != ""
}

// wellKnown is the path-inserted metadata URL (RFC 8414 §3), then the origin's own.
func wellKnown(u *url.URL, name string) []string {
	origin := u.Scheme + "://" + u.Host
	out := []string{}
	if p := strings.TrimRight(u.Path, "/"); p != "" {
		out = append(out, origin+"/.well-known/"+name+p)
	}
	return append(out, origin+"/.well-known/"+name)
}

func (d *Discoverer) getJSON(ctx context.Context, u string, out any) error {
	ctx, cancel := withTimeout(ctx)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := d.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GET %s: %s", u, resp.Status)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(out)
}

func withTimeout(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, 15*time.Second)
}
