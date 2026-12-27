// Package sharedpolicy defines the 3-layer capability policy for shared vessels
// (org ceiling/defaults -> owner preferences -> per-vessel overrides).
package sharedpolicy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
)

// Core's own settings; a module declares its own in Manifest.Shared.Capabilities.
const (
	CapOrgRepoPR       = "org-repo-pr"
	CapPersonalRepoPR  = "personal-repo-pr"
	CapOtherSessions   = "other-sessions"
	CapPersonalSecrets = "personal-secrets"
	CapPersonalPacks   = "personal-packs"

	MCPPrefix          = "mcp:"
	MCPWildcard        = "mcp:*"
	ModulePrefix       = "module:"
	ModuleWildcard     = "module:*"
	maxStoredOverrides = 138
)

var (
	ErrInvalidKey   = errors.New("sharedpolicy: invalid capability key")
	ErrAboveCeiling = errors.New("sharedpolicy: capability exceeds org ceiling")
)

// Capability is one setting the policy knows: core's own, or one a compiled module declares.
type Capability struct {
	Key         string `json:"key"`
	Title       string `json:"title"`
	Description string `json:"description,omitempty"`
	// Module is the id of the module that declares it; "" for core's own.
	Module string `json:"module,omitempty"`
	// Ceiling and Default are its state when POSEIDON_SHARED_POLICY is unset.
	Ceiling bool `json:"-"`
	Default bool `json:"-"`
}

var coreCapabilities = []Capability{
	{Key: CapOrgRepoPR, Title: "Org pull requests", Description: "Open draft PRs on organization repositories.",
		Ceiling: true, Default: true},
	{Key: CapPersonalRepoPR, Title: "Personal repo PRs", Description: "Open draft PRs on your personal repositories."},
	{Key: CapOtherSessions, Title: "Other sessions", Description: "Read transcripts or metadata of your other sessions."},
	{Key: CapPersonalSecrets, Title: "Personal secrets", Description: "Expose your personal secrets to the session."},
	{Key: CapPersonalPacks, Title: "Personal packs", Description: "Mount your personal skills and rules packs."},
}

// CoreCapabilities are core's own settings in display order.
func CoreCapabilities() []Capability { return slices.Clone(coreCapabilities) }

// Matches pkg/mcpspec's server id grammar; "changes" is reserved for /agent/mcp/changes/.
var mcpIDRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)

// moduleKeyRe is module:<module id>.<capability name>, each part a module id's grammar (at most 63 bytes).
var moduleKeyRe = regexp.MustCompile(`^module:([a-z][a-z0-9]*(-[a-z0-9]+)*)\.([a-z][a-z0-9]*(-[a-z0-9]+)*)$`)

// bareKeyRe is a setting's own key ("write-runs"), core's or one a module kept from before module keys.
var bareKeyRe = regexp.MustCompile(`^[a-z][a-z0-9]*(-[a-z0-9]+)*$`)

// ModuleKey is the capability key of a module's shared-vessel capability name.
func ModuleKey(moduleID, name string) string { return ModulePrefix + moduleID + "." + name }

// ValidKey reports whether k has a capability key's form: a bare key, mcp:<id> or module:<id>.<name> (and their
// wildcards if allowWildcard). Form alone, so a removed or disabled module's stored override still decodes.
func ValidKey(k string, allowWildcard bool) bool {
	if k == MCPWildcard || k == ModuleWildcard {
		return allowWildcard
	}
	if strings.HasPrefix(k, ModulePrefix) {
		m := moduleKeyRe.FindStringSubmatch(k)
		return m != nil && len(m[1]) <= 63 && len(m[3]) <= 63
	}
	if id, ok := strings.CutPrefix(k, MCPPrefix); ok {
		return mcpIDRe.MatchString(id) && !strings.EqualFold(id, "changes")
	}
	return len(k) <= 63 && bareKeyRe.MatchString(k)
}

// OrgConfig holds the deployment-wide ceiling (hard max) and default enablement for shared vessels.
type OrgConfig struct {
	Ceiling  map[string]bool `json:"ceiling,omitempty"`
	Defaults map[string]bool `json:"defaults,omitempty"`
	catalog  []Capability
}

// DefaultOrgConfig is the OrgConfig used when POSEIDON_SHARED_POLICY is unset: each catalog entry's
// Ceiling and Default, every MCP server and module key under the ceiling.
func DefaultOrgConfig(catalog []Capability) OrgConfig {
	c := OrgConfig{Ceiling: map[string]bool{MCPWildcard: true, ModuleWildcard: true}, Defaults: map[string]bool{},
		catalog: slices.Clone(catalog)}
	for _, cp := range catalog {
		if cp.Ceiling {
			c.Ceiling[cp.Key] = true
		}
		if cp.Default {
			c.Defaults[cp.Key] = true
		}
	}
	return c
}

// Catalog is every setting the config knows, in display order.
func (c OrgConfig) Catalog() []Capability { return slices.Clone(c.catalog) }

// Known reports whether k is a key c may set: an mcp: or module: key by its form, a bare key only from the catalog.
func (c OrgConfig) Known(k string, allowWildcard bool) bool {
	if !ValidKey(k, allowWildcard) {
		return false
	}
	if strings.HasPrefix(k, MCPPrefix) || strings.HasPrefix(k, ModulePrefix) {
		return true
	}
	return slices.ContainsFunc(c.catalog, func(cp Capability) bool { return cp.Key == k })
}

// ParseOrgConfig parses and validates POSEIDON_SHARED_POLICY against catalog, core's settings and every compiled
// module's (known before parsing, so a module's bare key is no typo). Blank or "{}" uses DefaultOrgConfig.
func ParseOrgConfig(raw string, catalog []Capability) (OrgConfig, error) {
	for i, cp := range catalog {
		if !ValidKey(cp.Key, false) || strings.HasPrefix(cp.Key, MCPPrefix) {
			return OrgConfig{}, fmt.Errorf("%w: catalog key %q", ErrInvalidKey, cp.Key)
		}
		if slices.ContainsFunc(catalog[:i], func(o Capability) bool { return o.Key == cp.Key }) {
			return OrgConfig{}, fmt.Errorf("%w: catalog key %q is declared twice", ErrInvalidKey, cp.Key)
		}
	}
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "{}" {
		cfg := DefaultOrgConfig(catalog)
		return cfg, cfg.Validate()
	}
	var wire struct {
		Ceiling  json.RawMessage `json:"ceiling"`
		Defaults json.RawMessage `json:"defaults"`
	}
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&wire); err != nil {
		return OrgConfig{}, fmt.Errorf("sharedpolicy: invalid POSEIDON_SHARED_POLICY: %w", err)
	}
	if dec.More() {
		return OrgConfig{}, fmt.Errorf("sharedpolicy: trailing data in POSEIDON_SHARED_POLICY")
	}
	cfg := DefaultOrgConfig(catalog)
	hasCeiling := false
	if b := bytes.TrimSpace(wire.Ceiling); len(b) > 0 && !bytes.Equal(b, []byte("null")) {
		m, err := decodeBoolMap(b, true)
		if err != nil {
			return OrgConfig{}, fmt.Errorf("sharedpolicy: ceiling: %w", err)
		}
		cfg.Ceiling = m
		hasCeiling = true
	}
	if b := bytes.TrimSpace(wire.Defaults); len(b) > 0 && !bytes.Equal(b, []byte("null")) {
		m, err := decodeBoolMap(b, false)
		if err != nil {
			return OrgConfig{}, fmt.Errorf("sharedpolicy: defaults: %w", err)
		}
		cfg.Defaults = m
	} else if hasCeiling {
		for k := range cfg.Defaults {
			if !cfg.CeilingAllows(k) {
				delete(cfg.Defaults, k)
			}
		}
	}
	if err := cfg.Validate(); err != nil {
		return OrgConfig{}, err
	}
	return cfg, nil
}

// CeilingAllows reports whether the org ceiling admits capability key k (an explicit key overrides mcp:* or module:*).
func (c OrgConfig) CeilingAllows(k string) bool {
	if !ValidKey(k, false) {
		return false
	}
	if v, ok := c.Ceiling[k]; ok {
		return v
	}
	switch {
	case strings.HasPrefix(k, MCPPrefix):
		return c.Ceiling[MCPWildcard]
	case strings.HasPrefix(k, ModulePrefix):
		return c.Ceiling[ModuleWildcard]
	}
	return false
}

// Validate checks every key and enforces defaults ⊆ ceiling.
func (c OrgConfig) Validate() error {
	for k := range c.Ceiling {
		if !c.Known(k, true) {
			return fmt.Errorf("%w: ceiling key %q", ErrInvalidKey, k)
		}
	}
	for k, on := range c.Defaults {
		if !c.Known(k, false) {
			return fmt.Errorf("%w: default key %q", ErrInvalidKey, k)
		}
		if on && !c.CeilingAllows(k) {
			return fmt.Errorf("%w: default %q is true but blocked by ceiling", ErrAboveCeiling, k)
		}
	}
	return nil
}

// DecodeStoredOverrides strictly decodes persisted JSONB overrides (SQL NULL -> nil, nil).
func DecodeStoredOverrides(raw []byte) (map[string]bool, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	return decodeBoolMap(trimmed, false)
}

func decodeBoolMap(raw []byte, allowWildcard bool) (map[string]bool, error) {
	var entries map[string]json.RawMessage
	if err := json.Unmarshal(raw, &entries); err != nil {
		return nil, err
	}
	if entries == nil {
		return nil, errors.New("expected JSON object")
	}
	out := make(map[string]bool, len(entries))
	for k, val := range entries {
		if !ValidKey(k, allowWildcard) {
			return nil, fmt.Errorf("%w: %q", ErrInvalidKey, k)
		}
		trimmed := bytes.TrimSpace(val)
		if bytes.Equal(trimmed, []byte("null")) {
			return nil, fmt.Errorf("capability %q must be boolean, not null", k)
		}
		var b bool
		if err := json.Unmarshal(trimmed, &b); err != nil {
			return nil, fmt.Errorf("capability %q must be boolean", k)
		}
		out[k] = b
	}
	return out, nil
}

// Policy is the immutable resolved shared-vessel policy attached to a request/Viewer.
// Its zero/nil value fails closed: Resolved()==false, Shared()==true, Allowed()==false.
type Policy struct {
	resolved bool
	shared   bool
	allowed  map[string]bool
}

var (
	privatePolicy = &Policy{resolved: true, shared: false}
	denyAllPolicy = &Policy{resolved: true, shared: true}
)

// Private returns the singleton policy for an unshared vessel (all capabilities allowed).
func Private() *Policy { return privatePolicy }

// DenyAll returns a resolved shared policy that denies every capability (used when owner is missing).
func DenyAll() *Policy { return denyAllPolicy }

// ForTestShared constructs a resolved shared policy allowing only the named capabilities.
func ForTestShared(caps ...string) *Policy {
	m := make(map[string]bool, len(caps))
	for _, k := range caps {
		m[k] = true
	}
	return &Policy{resolved: true, shared: true, allowed: m}
}

type contextKey struct{}

// WithContext attaches p to ctx.
func WithContext(ctx context.Context, p *Policy) context.Context {
	return context.WithValue(ctx, contextKey{}, p)
}

// FromContext returns the policy attached to ctx, or nil (fail-closed) when absent.
func FromContext(ctx context.Context) *Policy {
	p, _ := ctx.Value(contextKey{}).(*Policy)
	return p
}

func (p *Policy) Resolved() bool { return p != nil && p.resolved }
func (p *Policy) Shared() bool   { return p == nil || !p.resolved || p.shared }
func (p *Policy) Allowed(cap string) bool {
	if p == nil || !p.resolved {
		return false
	}
	return !p.shared || p.allowed[cap]
}

// Resolve computes effective(k) = ceilingAllows(k) && (vessel[k] ?? user[k] ?? defaults[k] ?? false).
func (c OrgConfig) Resolve(userOverrides, vesselOverrides map[string]bool) *Policy {
	allowed := make(map[string]bool)
	seen := make(map[string]struct{})
	for _, m := range []map[string]bool{c.Defaults, userOverrides, vesselOverrides} {
		for k := range m {
			if _, ok := seen[k]; ok {
				continue
			}
			seen[k] = struct{}{}
			if !c.CeilingAllows(k) {
				continue
			}
			var on bool
			if v, ok := vesselOverrides[k]; ok {
				on = v
			} else if v, ok := userOverrides[k]; ok {
				on = v
			} else {
				on = c.Defaults[k]
			}
			if on {
				allowed[k] = true
			}
		}
	}
	return &Policy{resolved: true, shared: true, allowed: allowed}
}

// ApplyPatch validates patch against c's ceiling and applies it to current (nil deletes a key to inherit).
func (c OrgConfig) ApplyPatch(current map[string]bool, patch map[string]*bool) (map[string]bool, error) {
	for k, val := range patch {
		if !c.Known(k, false) {
			return nil, fmt.Errorf("%w: %q", ErrInvalidKey, k)
		}
		if val != nil && *val && !c.CeilingAllows(k) {
			return nil, fmt.Errorf("%w: %q", ErrAboveCeiling, k)
		}
	}
	next := make(map[string]bool, len(current)+len(patch))
	maps.Copy(next, current)
	for k, val := range patch {
		if val == nil {
			delete(next, k)
		} else {
			next[k] = *val
		}
	}
	if len(next) == 0 {
		return nil, nil
	}
	if len(next) > maxStoredOverrides {
		return nil, fmt.Errorf("%w: too many overrides (max %d)", ErrInvalidKey, maxStoredOverrides)
	}
	return next, nil
}

func (c OrgConfig) capabilityKeys(mcpIDs, moduleKeys []string) []string {
	keys := make([]string, 0, len(c.catalog)+len(mcpIDs)+len(moduleKeys))
	for _, cp := range c.catalog {
		if !strings.HasPrefix(cp.Key, ModulePrefix) {
			keys = append(keys, cp.Key)
		}
	}
	for _, id := range mcpIDs {
		if k := MCPPrefix + id; ValidKey(k, false) {
			keys = append(keys, k)
		}
	}
	for _, k := range moduleKeys {
		if ValidKey(k, false) && !slices.Contains(keys, k) {
			keys = append(keys, k)
		}
	}
	return keys
}

// CeilingMap expands c.Ceiling (including its wildcards) over the catalog's bare keys, mcpIDs and moduleKeys.
func (c OrgConfig) CeilingMap(mcpIDs, moduleKeys []string) map[string]bool {
	return c.buildCapMap(mcpIDs, moduleKeys, c.CeilingAllows)
}

// DefaultsMap expands c.Defaults (clamped by ceiling) over the catalog's bare keys, mcpIDs and moduleKeys.
func (c OrgConfig) DefaultsMap(mcpIDs, moduleKeys []string) map[string]bool {
	return c.buildCapMap(mcpIDs, moduleKeys, func(k string) bool { return c.CeilingAllows(k) && c.Defaults[k] })
}

// EffectiveMap computes the effective boolean for the catalog's bare keys, mcpIDs and moduleKeys.
func (c OrgConfig) EffectiveMap(
	userOverrides, vesselOverrides map[string]bool, mcpIDs, moduleKeys []string,
) map[string]bool {
	pol := c.Resolve(userOverrides, vesselOverrides)
	return c.buildCapMap(mcpIDs, moduleKeys, pol.Allowed)
}

func (c OrgConfig) buildCapMap(mcpIDs, moduleKeys []string, fn func(string) bool) map[string]bool {
	keys := c.capabilityKeys(mcpIDs, moduleKeys)
	out := make(map[string]bool, len(keys))
	for _, k := range keys {
		out[k] = fn(k)
	}
	return out
}
