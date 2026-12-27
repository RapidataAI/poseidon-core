package packs

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// ProfilesDir holds a pack's profiles, one profiles/<name>/ each with profile.yaml and AGENTS.md.
const ProfilesDir = "profiles"

// ProfileSpec is profiles/<name>/profile.yaml: what a module-started session asks for.
type ProfileSpec struct {
	// Skills are skill names from the platform, org or the profile's own pack.
	Skills  []string `yaml:"skills" json:"skills"`
	MCP     []string `yaml:"mcp" json:"mcp"`
	Secrets []string `yaml:"secrets" json:"secrets"`
	Model   string   `yaml:"model" json:"model"`
	Effort  string   `yaml:"effort" json:"effort"`
	Deny    []string `yaml:"deny" json:"deny"`
}

// ProfileFile is one profiles/<name>/ directory as Load read it.
type ProfileFile struct {
	Name   string
	Spec   ProfileSpec
	Agents string // AGENTS.md, the profile's rules
	Err    error  // profile.yaml missing or unparsable
}

// Profile is the effective profile pinned in the snapshot: the spec cut to what its module allows.
type Profile struct {
	Name    string   `json:"name"`
	Pack    string   `json:"pack,omitempty"` // holds profiles/<Name>/; "" is a profile defined in Go only
	Skills  []string `json:"skills"`
	Model   string   `json:"model,omitempty"`
	Effort  string   `json:"effort,omitempty"`
	Deny    []string `json:"deny,omitempty"`
	MCP     []string `json:"mcp,omitempty"`
	Secrets []string `json:"secrets,omitempty"`
	Web     bool     `json:"web"`
}

var efforts = []string{"", "low", "medium", "high", "xhigh", "max"}

// Efforts are the effort values a profile may ask for; "" keeps the owner's default.
func Efforts() []string { return slices.Clone(efforts) }

// ParseProfileSpec reads profile.yaml, refusing unknown keys.
func ParseProfileSpec(b []byte) (ProfileSpec, error) {
	var s ProfileSpec
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	if err := dec.Decode(&s); err != nil && !errors.Is(err, io.EOF) {
		return ProfileSpec{}, err
	}
	return s, nil
}

// LoadProfile is profile name of p: its spec and AGENTS.md.
func LoadProfile(p Pack, name string) (ProfileSpec, string, error) {
	i := slices.IndexFunc(p.Profiles, func(f ProfileFile) bool { return f.Name == name })
	if i < 0 {
		return ProfileSpec{}, "", fmt.Errorf("pack %s has no %s/%s/profile.yaml", p.Name, ProfilesDir, name)
	}
	f := p.Profiles[i]
	return f.Spec, f.Agents, f.Err
}

func loadProfiles(dir string) ([]ProfileFile, error) {
	entries, err := readDirIfExists(filepath.Join(dir, ProfilesDir))
	if err != nil {
		return nil, err
	}
	var out []ProfileFile
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		pd := filepath.Join(dir, ProfilesDir, e.Name())
		f := ProfileFile{Name: e.Name()}
		if b, err := os.ReadFile(filepath.Join(pd, "profile.yaml")); err != nil {
			f.Err = err
		} else if f.Spec, err = ParseProfileSpec(b); err != nil {
			f.Err = fmt.Errorf("profile.yaml: %w", err)
		}
		if b, err := os.ReadFile(filepath.Join(pd, "AGENTS.md")); err == nil {
			f.Agents = string(b)
		}
		out = append(out, f)
	}
	return out, nil
}

// LintProfiles checks every profile in ps against the packs it can reach: each skill must exist in
// platform, org or its own pack.
func LintProfiles(ps []Pack) []Finding {
	has := map[string]map[string]bool{}
	var base []string
	for _, p := range ps {
		has[p.Name] = map[string]bool{}
		for _, s := range p.Skills {
			has[p.Name][s.Name] = true
		}
		if p.Scope == ScopePlatform || p.Scope == ScopeOrg {
			base = append(base, p.Name)
		}
	}
	var out []Finding
	for _, p := range ps {
		for _, f := range p.Profiles {
			rel := filepath.Join(ProfilesDir, f.Name, "profile.yaml")
			add := func(format string, a ...any) {
				out = append(out, Finding{Pack: p.Name, Path: rel, Msg: fmt.Sprintf(format, a...)})
			}
			if f.Err != nil {
				add("%v", f.Err)
				continue
			}
			if !slices.Contains(efforts, f.Spec.Effort) {
				add("effort %q, want one of %v", f.Spec.Effort, efforts[1:])
			}
			where := append(slices.Clone(base), p.Name)
			for _, skill := range f.Spec.Skills {
				if !slices.ContainsFunc(where, func(n string) bool { return has[n][skill] }) {
					add("skill %q is in none of %v", skill, where)
				}
			}
		}
	}
	return out
}

// Cut is t, a revision of pack, as a vessel under p may read it: the skills p grants from it, p's own
// profiles/<name>/ when pack is p's home, and the MCP files p names. No rules, settings or other profiles.
func (t Tree) Cut(pack string, p Profile) Tree {
	scope, _, _ := strings.Cut(pack, "/")
	plain := scope == string(ScopeOrg) || pack == p.Pack
	keep := func(path string) bool {
		dir, rest, _ := strings.Cut(path, "/")
		switch dir {
		case "skills":
			skill, _, _ := strings.Cut(rest, "/")
			return plain && slices.Contains(p.Skills, skill)
		case ProfilesDir:
			return pack == p.Pack && strings.HasPrefix(rest, p.Name+"/")
		case "mcp":
			return slices.Contains(p.MCP, strings.TrimSuffix(rest, ".yaml"))
		}
		return false
	}
	out := Tree{}
	for path, b := range t {
		if keep(path) {
			out[path] = b
		}
	}
	return out
}
