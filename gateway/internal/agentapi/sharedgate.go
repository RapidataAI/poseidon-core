package agentapi

import (
	"net/http"
	"path"
	"strings"

	"github.com/RapidataAI/poseidon-core/pkg/sharedpolicy"
)

// sharedClassifiedPatterns lists every exact /agent/* registration pattern the central shared-vessel gate accounts
// for; a module's own routes declare theirs in Manifest.Shared (checked by TestEveryAgentRouteClassifiedForSharedGate).
var sharedClassifiedPatterns = map[string]bool{
	"/agent/chat/stream":   true,
	"/agent/chat/command":  true,
	"/agent/chat/title":    true,
	"/agent/events":        true,
	"/agent/keepalive":     true,
	"/agent/question":      true,
	"/agent/image":         true,
	"/agent/snapshot":      true,
	"/agent/secrets":       true,
	"/agent/packs":         true,
	"/agent/vessels":       true,
	"/agent/resize":        true,
	"/agent/expose":        true,
	"/agent/pr":            true,
	"/agent/pr/open":       true,
	"/agent/pr/watch":      true,
	"/agent/session":       true,
	"/agent/sidebar/rules": true,
}

func cleanAgentPath(raw string) string {
	return path.Clean("/" + strings.TrimPrefix(raw, "/"))
}

func pathMatch(cleaned, prefix string) bool {
	return cleaned == prefix || strings.HasPrefix(cleaned, prefix+"/")
}

func checkSharedRoute(pol *sharedpolicy.Policy, method, rawPath string) (bool, string) {
	if !pol.Shared() {
		return true, ""
	}
	p := cleanAgentPath(rawPath)
	switch {
	case pathMatch(p, "/agent/packs/user"):
		if method != http.MethodGet {
			return false, "personal packs are read-only in shared sessions"
		}
		if !pol.Allowed(sharedpolicy.CapPersonalPacks) {
			return false, "personal packs are disabled by this session's shared-vessel policy"
		}
	case pathMatch(p, "/agent/secrets"):
		if p != "/agent/secrets" || method != http.MethodGet {
			return false, "secrets cannot be modified from a shared session"
		}
	case pathMatch(p, "/agent/sidebar/rules"):
		if method != http.MethodGet {
			return false, "sidebar rules are read-only in shared sessions"
		}
	}
	return true, ""
}

// SharedRouteClassified reports whether an HTTP route pattern (with optional method prefix) is
// explicitly accounted for by the central shared-vessel gate.
func SharedRouteClassified(pattern string) bool {
	if _, rest, ok := strings.Cut(strings.TrimSpace(pattern), " "); ok {
		pattern = strings.TrimSpace(rest)
	}
	return sharedClassifiedPatterns[cleanAgentPath(pattern)]
}
