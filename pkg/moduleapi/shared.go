package moduleapi

import (
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/RapidataAI/poseidon-core/pkg/sharedpolicy"
)

// SharedRoutes declares what a module's agent routes do for a shared vessel (Viewer.SharedPolicy.Shared(), nil
// included). An entry is a pattern as the module registers it; one without a method covers every method on its path.
type SharedRoutes struct {
	// Capabilities are the module's own shared-vessel policy settings, off unless the org, owner or session turns one
	// on (Settings › Sharing). Each is sharedpolicy.ModuleKey(module id, Name) unless it is Bare.
	Capabilities []SharedCapability
	// Gated routes answer 403 shared_session before their handler runs unless the policy allows their capability:
	// pattern → Capabilities name.
	Gated map[string]string
	// Checked routes read Viewer.SharedPolicy in their handler and decide there.
	Checked []string
	// Allowed routes serve a shared vessel like a private one.
	Allowed []string
	// AllowedUnder allows every route under an agent prefix, now and later, each with why nothing under it hands
	// out the owner's credentials or acts as the owner; no Gated, Checked or Allowed route may sit under one.
	AllowedUnder map[string]string
}

// SharedCapability is one setting a module adds to the shared-vessel policy.
type SharedCapability struct {
	// Name is lower-case words joined by '-'.
	Name        string
	Title       string
	Description string
	// Bare keeps Name itself as the policy key, for a setting stored before module keys existed ("write-runs");
	// otherwise the key is sharedpolicy.ModuleKey(module id, Name).
	Bare bool
	// Ceiling and Default turn a Bare setting on in the org config a deployment gets without POSEIDON_SHARED_POLICY;
	// a namespaced one is under the module:* ceiling and off by default.
	Ceiling, Default bool
}

var capabilityName = regexp.MustCompile(`^[a-z][a-z0-9]*(-[a-z0-9]+)*$`)

// Verdict is how s declares the registered pattern: "gated", "checked", "allowed" or "".
func (s SharedRoutes) Verdict(pattern string) string {
	names := func(e string) bool { return SharedEntryMatches(e, pattern) }
	_, path := SplitPattern(pattern)
	switch {
	case s.gateOf(pattern) != "":
		return "gated"
	case slices.ContainsFunc(s.Checked, names):
		return "checked"
	case slices.ContainsFunc(s.Allowed, names):
		return "allowed"
	}
	for prefix := range s.AllowedUnder {
		if Covers(strings.TrimSuffix(prefix, "/"), path) {
			return "allowed"
		}
	}
	return ""
}

// gateOf is the capability name gating the registered pattern, "" when it is not gated.
func (s SharedRoutes) gateOf(pattern string) string {
	for e, name := range s.Gated {
		if SharedEntryMatches(e, pattern) {
			return name
		}
	}
	return ""
}

// Entries are every exact entry of s: Gated, Checked and Allowed.
func (s SharedRoutes) Entries() []string {
	return slices.Concat(slices.Sorted(maps.Keys(s.Gated)), s.Checked, s.Allowed)
}

// IsCatchAll reports whether pattern serves a whole subtree ("/agent/x/" or "/agent/x/{rest...}"), as a prefix does.
func IsCatchAll(pattern string) bool {
	_, path := SplitPattern(pattern)
	return strings.HasSuffix(path, "/") || strings.HasSuffix(path, "...}")
}

// SharedEntryMatches reports whether a SharedRoutes entry names the registered pattern.
func SharedEntryMatches(entry, pattern string) bool {
	method, path := SplitPattern(entry)
	registeredMethod, registered := SplitPattern(pattern)
	return path == registered && (method == "" || method == registeredMethod)
}

func (m Manifest) validateShared() error {
	for i, c := range m.Shared.Capabilities {
		if !capabilityName.MatchString(c.Name) || len(c.Name) > 63 || strings.TrimSpace(c.Title) == "" {
			return fmt.Errorf("module %s: shared capability %q needs a lower-case name and a title", m.ID, c.Name)
		}
		if slices.ContainsFunc(m.Shared.Capabilities[:i], func(o SharedCapability) bool { return o.Name == c.Name }) {
			return fmt.Errorf("module %s: shared capability %q is declared twice", m.ID, c.Name)
		}
		if (c.Ceiling || c.Default) && !c.Bare {
			return fmt.Errorf("module %s: shared capability %q sets Ceiling or Default, which only a Bare setting has", m.ID, c.Name)
		}
		if c.Default && !c.Ceiling {
			return fmt.Errorf("module %s: shared capability %q is on by default above its ceiling", m.ID, c.Name)
		}
	}
	for p, name := range m.Shared.Gated {
		if !slices.ContainsFunc(m.Shared.Capabilities, func(c SharedCapability) bool { return c.Name == name }) {
			return fmt.Errorf("module %s: shared route %q is gated by %q, which Shared.Capabilities does not declare",
				m.ID, p, name)
		}
	}
	all := m.Shared.Entries()
	for i, p := range all {
		if err := m.CheckRoute(SurfaceAgent, p); err != nil {
			return fmt.Errorf("shared route: %w", err)
		}
		if slices.ContainsFunc(all[:i], func(o string) bool { return SharedEntryMatches(o, p) || SharedEntryMatches(p, o) }) {
			return fmt.Errorf("module %s: shared route %q overlaps another entry", m.ID, p)
		}
	}
	for _, p := range m.Shared.Allowed {
		if IsCatchAll(p) {
			return fmt.Errorf("module %s: shared route %q serves a subtree: allow it in AllowedUnder with why", m.ID, p)
		}
	}
	for prefix, why := range m.Shared.AllowedUnder {
		trimmed := strings.TrimSuffix(prefix, "/")
		if method, _ := SplitPattern(prefix); method != "" || !strings.HasPrefix(trimmed, "/agent/") {
			return fmt.Errorf("module %s: shared prefix %q is not a method-less /agent/ path", m.ID, prefix)
		}
		if err := m.CheckRoute(SurfaceAgent, prefix); err != nil {
			return fmt.Errorf("shared prefix: %w", err)
		}
		if strings.TrimSpace(why) == "" {
			return fmt.Errorf("module %s: shared prefix %s needs why nothing under it hands out the owner's "+
				"credentials or acts as the owner", m.ID, prefix)
		}
		for _, p := range all {
			if _, path := SplitPattern(p); Covers(trimmed, path) {
				return fmt.Errorf("module %s: shared route %q sits under the allowed prefix %s", m.ID, p, prefix)
			}
		}
	}
	return nil
}

// refuseUnlessAllowed answers 403 shared_session to a shared vessel whose policy does not allow key, and serves
// everyone else with next.
func refuseUnlessAllowed(key string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if v, _ := ViewerFromContext(r.Context()); !v.SharedPolicy.Allowed(key) {
			WriteError(w, http.StatusForbidden, "shared_session", "this session is shared and its policy does not "+
				"allow "+key+": its owner can turn it on in the session's Share settings if the organization allows it")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// SharedKey is the policy key of the module's shared capability name, for a Checked handler's Policy.Allowed.
func (m Manifest) SharedKey(name string) string {
	for _, c := range m.Shared.Capabilities {
		if c.Name == name && c.Bare {
			return c.Name
		}
	}
	return sharedpolicy.ModuleKey(m.ID, name)
}

// SharedCatalog is the module's settings as the policy knows them; the gateway parses POSEIDON_SHARED_POLICY
// against core's and every compiled module's, on or off.
func (m Manifest) SharedCatalog() []sharedpolicy.Capability {
	out := make([]sharedpolicy.Capability, 0, len(m.Shared.Capabilities))
	for _, c := range m.Shared.Capabilities {
		out = append(out, sharedpolicy.Capability{Key: m.SharedKey(c.Name), Module: m.ID, Title: c.Title,
			Description: c.Description, Ceiling: c.Ceiling, Default: c.Default})
	}
	return out
}

// GateShared wraps a Gated agent route's handler in refuseUnlessAllowed; the hosts call it for every agent route.
func (m Manifest) GateShared(pattern string, h http.Handler) http.Handler {
	if name := m.Shared.gateOf(pattern); name != "" {
		return refuseUnlessAllowed(m.SharedKey(name), h)
	}
	return h
}
