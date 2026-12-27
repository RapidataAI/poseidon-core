package moduleapi

import (
	"fmt"
	"io/fs"
	"regexp"
	"slices"
	"strings"
)

var packPattern = regexp.MustCompile(`^org/[a-z0-9][a-z0-9-]*$`)

// Profile narrows a vessel a module spawns to one job. Its pod gets no shared credentials, org or
// personal secrets, memory, MCP servers, runner or Docker, its workspace only Skills, and on /agent
// it reaches its own lifecycle routes and Routes alone.
type Profile struct {
	// Name is permanent and starts with the module's id: SpawnRequest.Profile and spec.profile name it.
	Name string
	// Pack ("org/acme") holds profiles/<Name>/: its skills, rules, model and effort. Empty keeps Skills.
	Pack string
	// Skills are the skill directories a profile without Pack keeps, from any pack the vessel pins.
	Skills []string
	// Routes are "METHOD /agent/prefix" patterns, a prefix covering what is below it; no method is any.
	Routes []string
	// Web leaves the WebFetch and WebSearch tools on. What the vessel reads can then leave it, so a
	// module serves a Viewer with Web no content another person restricted.
	Web bool
	// Seed is the profile's first profile.yaml and AGENTS.md: the gateway publishes them under
	// Pack's profiles/<Name>/ once, while it has none. From then on people own them.
	Seed fs.FS
	// Allow caps what the profile's pack may ask for. A Web profile allowing any says why in review:
	// untrusted input, private data and sending out never meet in one session.
	Allow Allow
}

// Allow names the MCP server ids and env var names a profile's profile.yaml may ask for.
type Allow struct {
	MCP     []string
	Secrets []string
}

// Allows reports whether p's Routes admit method on path.
func (p Profile) Allows(method, path string) bool {
	return slices.ContainsFunc(p.Routes, func(pattern string) bool {
		m, prefix := SplitPattern(pattern)
		return (m == "" || m == method) && Covers(prefix, path)
	})
}

func (p Profile) validate(module string) error {
	if p.Name != module && !strings.HasPrefix(p.Name, module+"-") || !idPattern.MatchString(p.Name) {
		return fmt.Errorf("profile %q: want a name starting with the module id", p.Name)
	}
	if p.Pack != "" && !packPattern.MatchString(p.Pack) {
		return fmt.Errorf("profile %s: pack %q is not org/<o>", p.Name, p.Pack)
	}
	if p.Seed != nil && p.Pack == "" {
		return fmt.Errorf("profile %s: a Seed needs a Pack to seed", p.Name)
	}
	for _, r := range p.Routes {
		_, path := SplitPattern(r)
		if !strings.HasPrefix(path, "/agent/") || len(path) == len("/agent/") ||
			strings.ContainsAny(path, "%\r\n") || strings.Contains(path, "//") || !isCleanPath(path) {
			return fmt.Errorf("profile %s: route %q must sit strictly below /agent/", p.Name, r)
		}
	}
	return nil
}
