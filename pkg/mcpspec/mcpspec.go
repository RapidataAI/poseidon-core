// Package mcpspec is one MCP server per pack file (mcp/<id>.yaml): parsing, selection and ${VAR}
// expansion. Each harness's render-mcp turns the selected servers into its own config.
package mcpspec

import (
	"bytes"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// AuthOAuth marks a server the gateway brokers a per-user grant for.
const AuthOAuth = "oauth"

// typeSSE is the legacy HTTP+SSE transport.
const typeSSE = "sse"

// Server is one mcp/<id>.yaml. The id is the file name and becomes the tool prefix
// (mcp__<id>__…), so renaming a file renames every tool it serves.
type Server struct {
	ID string `yaml:"-" json:"id"`
	// Pack is the pack the winning file came from, when the caller knows it.
	Pack    string            `yaml:"-" json:"pack,omitempty"`
	Type    string            `yaml:"type,omitempty" json:"type,omitempty"` // http | sse for a url; stdio for a command
	Command string            `yaml:"command,omitempty" json:"command,omitempty"`
	Args    []string          `yaml:"args,omitempty" json:"args,omitempty"`
	Env     map[string]string `yaml:"env,omitempty" json:"env,omitempty"`
	URL     string            `yaml:"url,omitempty" json:"url,omitempty"`
	Headers map[string]string `yaml:"headers,omitempty" json:"headers,omitempty"`
	// Auth "oauth" routes the server through the gateway's per-user grant proxy.
	Auth string `yaml:"auth,omitempty" json:"auth,omitempty"`
	// Title labels the server in Settings → MCP servers and in owner DMs; default the id.
	Title string `yaml:"title,omitempty" json:"title,omitempty"`
	// OAuth overrides what the gateway would discover from the url's metadata (RFC 9728, 8414).
	OAuth *OAuth `yaml:"oauth,omitempty" json:"oauth,omitempty"`
	// Tools limits which tools an oauth server lists and runs.
	Tools *Tools `yaml:"tools,omitempty" json:"tools,omitempty"`
	// Requires lists env vars that must be non-empty, or the server is left out.
	Requires []string `yaml:"requires,omitempty" json:"requires,omitempty"`
	// OptOut is the env var that switches the server off when "1"; default POSEIDON_DISABLE_<ID>_MCP.
	OptOut string `yaml:"optOut,omitempty" json:"optOut,omitempty"`
}

// OAuth is an oauth server's authorization endpoints and request shape.
type OAuth struct {
	AuthorizeURL string `yaml:"authorizeURL,omitempty" json:"authorizeURL,omitempty"`
	TokenURL     string `yaml:"tokenURL,omitempty" json:"tokenURL,omitempty"`
	// RegisterURL is the RFC 7591 endpoint; without one the issuer needs a client in gateway config.
	RegisterURL string `yaml:"registerURL,omitempty" json:"registerURL,omitempty"`
	Scopes      string `yaml:"scopes,omitempty" json:"scopes,omitempty"`
	// Resource sends the RFC 8707 resource indicator (the url) on authorize and token calls.
	Resource bool `yaml:"resource,omitempty" json:"resource,omitempty"`
	// AuthorizeParams are extra query parameters on the authorize URL, e.g. Google's access_type.
	AuthorizeParams map[string]string `yaml:"authorizeParams,omitempty" json:"authorizeParams,omitempty"`
}

var reservedAuthorizeParams = []string{"response_type", "client_id", "redirect_uri", "scope", "state",
	"code_challenge", "code_challenge_method", "resource", "team"}

// ReservedAuthorizeParams are set by the gateway itself, so authorizeParams cannot name them.
func ReservedAuthorizeParams() []string { return slices.Clone(reservedAuthorizeParams) }

// Tools bounds an oauth server's tools: Allow by name prefix, none meaning every tool. Unheld names
// write tools, exactly and inside Allow, whose calls are forwarded without the owner's approval.
type Tools struct {
	Allow  []string `yaml:"allow,omitempty" json:"allow,omitempty"`
	Unheld []string `yaml:"unheld,omitempty" json:"unheld,omitempty"`
}

var (
	idRe   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)
	varRef = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)
)

// Parse reads mcp/<id>.yaml, refusing unknown keys: for publishing and linting a pack.
// A command with spaces and no args is split on whitespace.
func Parse(id string, b []byte) (Server, error) { return parse(id, b, true) }

// ParseLenient reads mcp/<id>.yaml as Parse does but ignores unknown keys, so a vessel older
// than the file keeps the server instead of dropping it.
func ParseLenient(id string, b []byte) (Server, error) { return parse(id, b, false) }

func parse(id string, b []byte, strict bool) (Server, error) {
	var s Server
	if !idRe.MatchString(id) {
		return s, fmt.Errorf("mcp/%s.yaml: id must match %s", id, idRe)
	}
	if strings.EqualFold(id, "changes") {
		return s, fmt.Errorf("mcp/%s.yaml: the id changes is reserved for /agent/mcp/changes/", id)
	}
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(strict)
	if err := dec.Decode(&s); err != nil {
		return s, fmt.Errorf("mcp/%s.yaml: %w", id, err)
	}
	s.ID = id
	if s.Command != "" && len(s.Args) == 0 && strings.ContainsAny(s.Command, " \t") {
		f := strings.Fields(s.Command)
		s.Command, s.Args = f[0], f[1:]
	}
	switch {
	case (s.Command == "") == (s.URL == ""):
		return s, fmt.Errorf("mcp/%s.yaml: set exactly one of command or url", id)
	case s.URL != "" && s.Type == "":
		s.Type = "http"
	case s.URL != "" && s.Type != "http" && s.Type != typeSSE:
		return s, fmt.Errorf("mcp/%s.yaml: a url server's type is http or sse, not %q", id, s.Type)
	case s.Command != "" && s.Type != "" && s.Type != "stdio":
		return s, fmt.Errorf("mcp/%s.yaml: a command server's type is stdio, not %q", id, s.Type)
	}
	if s.Command != "" {
		s.Type = ""
		if len(s.Headers) > 0 {
			return s, fmt.Errorf("mcp/%s.yaml: headers apply to a url server only", id)
		}
	}
	if s.Auth != "" && s.Auth != AuthOAuth {
		return s, fmt.Errorf("mcp/%s.yaml: auth is %s or unset, not %q", id, AuthOAuth, s.Auth)
	}
	if s.Auth == AuthOAuth && s.URL == "" {
		return s, fmt.Errorf("mcp/%s.yaml: an oauth server needs a url", id)
	}
	if s.Auth != AuthOAuth && (s.OAuth != nil || s.Tools != nil) {
		return s, fmt.Errorf("mcp/%s.yaml: oauth and tools apply to an auth: oauth server only", id)
	}
	if s.Auth == AuthOAuth {
		if err := validateOAuth(s); err != nil {
			return s, err
		}
	}
	return s, validateUnheld(s)
}

func validateUnheld(s Server) error {
	if s.Tools == nil {
		return nil
	}
	for _, name := range s.Tools.Unheld {
		if name == "" || !s.AllowTool(name) {
			return fmt.Errorf("mcp/%s.yaml: tools.unheld names %q, which tools.allow does not admit", s.ID, name)
		}
	}
	return nil
}

// validateOAuth checks the urls and parameters the gateway itself sends for an oauth server.
func validateOAuth(s Server) error {
	urls := []string{s.URL}
	if s.OAuth != nil {
		urls = append(urls, s.OAuth.AuthorizeURL, s.OAuth.TokenURL, s.OAuth.RegisterURL)
	}
	for _, u := range urls {
		if u != "" && (!strings.HasPrefix(u, "https://") || strings.Contains(u, "${")) {
			return fmt.Errorf("mcp/%s.yaml: the gateway calls an oauth server's urls, so each is a literal https:// url", s.ID)
		}
	}
	if s.OAuth != nil {
		for k := range s.OAuth.AuthorizeParams {
			if k == "" || slices.Contains(reservedAuthorizeParams, k) {
				return fmt.Errorf("mcp/%s.yaml: oauth.authorizeParams cannot set %q, the gateway does", s.ID, k)
			}
		}
	}
	return nil
}

// DisplayTitle is Title, or the id.
func (s Server) DisplayTitle() string {
	if s.Title != "" {
		return s.Title
	}
	return s.ID
}

// AllowTool reports whether an oauth server may list and run the tool name.
func (s Server) AllowTool(name string) bool {
	if s.Tools == nil || len(s.Tools.Allow) == 0 {
		return true
	}
	return slices.ContainsFunc(s.Tools.Allow, func(p string) bool { return strings.HasPrefix(name, p) })
}

// UnheldTool reports whether tools.unheld names the tool, so its call skips the owner's approval.
func (s Server) UnheldTool(name string) bool {
	return s.Tools != nil && slices.Contains(s.Tools.Unheld, name)
}

// Proxied is how a vessel reaches an oauth server: the gateway's proxy on the vessel bearer,
// which adds the owner's token. Any other server is returned as it is.
func (s Server) Proxied() Server {
	if s.Auth != AuthOAuth {
		return s
	}
	return Server{ID: s.ID, Type: "http", URL: "${POSEIDON_GATEWAY_URL}/agent/mcp/" + s.ID, Headers: map[string]string{
		"Authorization":      "Bearer ${POSEIDON_AUTH_TOKEN}",
		"X-Poseidon-Vessel":  "${POSEIDON_VESSEL_NAME}",
		"X-Poseidon-Session": "${POSEIDON_SESSION_KEY:-}",
	}}
}

// OptOutVar is the env var that switches s off.
func (s Server) OptOutVar() string {
	if s.OptOut != "" {
		return s.OptOut
	}
	return "POSEIDON_DISABLE_" + strings.ToUpper(strings.ReplaceAll(s.ID, "-", "_")) + "_MCP"
}

// Enabled reports whether s is wired: not opted out and every required var set.
func (s Server) Enabled(getenv func(string) string) bool {
	if getenv(s.OptOutVar()) == "1" {
		return false
	}
	for _, v := range s.Requires {
		if getenv(v) == "" {
			return false
		}
	}
	return true
}

// Expand replaces ${NAME} for each NAME in vars, everywhere in s; every other reference stays
// literal for the harness to read from its env, so a credential never lands in a config file.
func (s Server) Expand(vars map[string]string) Server {
	sub := func(v string) string {
		return varRef.ReplaceAllStringFunc(v, func(m string) string {
			if val, ok := vars[m[2:len(m)-1]]; ok {
				return val
			}
			return m
		})
	}
	out := s
	out.Command, out.URL = sub(s.Command), sub(s.URL)
	out.Args = make([]string, len(s.Args))
	for i, a := range s.Args {
		out.Args[i] = sub(a)
	}
	out.Env, out.Headers = subMap(s.Env, sub), subMap(s.Headers, sub)
	return out
}

func subMap(m map[string]string, sub func(string) string) map[string]string {
	if m == nil {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = sub(v)
	}
	return out
}
