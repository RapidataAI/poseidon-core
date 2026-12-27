package packs

import (
	"fmt"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"sort"

	"github.com/RapidataAI/poseidon-core/pkg/mcpspec"
)

var alwaysLoadedCap = map[Scope]int{
	ScopePlatform: 8000,
	ScopeOrg:      21500,
	ScopeUser:     4000,
}

// AlwaysLoadedCap is the per-pack ceiling, in characters, on rules without `paths:` frontmatter.
func AlwaysLoadedCap() map[Scope]int { return maps.Clone(alwaysLoadedCap) }

// settingOwner names the one layer allowed to set each settings.json key.
var settingOwner = map[string]Scope{
	"hooks":                             ScopePlatform,
	"permissions":                       ScopePlatform,
	"enableAllProjectMcpServers":        ScopePlatform,
	"skipDangerousModePermissionPrompt": ScopePlatform,
	"outputStyle":                       ScopeUser,
}

// defaultSettings may be set by org and user packs; the most specific wins.
var defaultSettings = map[string]bool{"model": true}

var skillPointer = regexp.MustCompile("skills/([a-z0-9-]+)/")

// Finding is one lint result. A warning does not block a publish.
type Finding struct {
	Pack    string
	Path    string // relative to the pack dir, "" for pack-level findings
	Msg     string
	Warning bool
}

func (f Finding) String() string {
	s := f.Pack
	if f.Path != "" {
		s += "/" + f.Path
	}
	if f.Warning {
		return s + ": warning: " + f.Msg
	}
	return s + ": " + f.Msg
}

// Errors drops the warnings.
func Errors(fs []Finding) []Finding {
	return slices.DeleteFunc(slices.Clone(fs), func(f Finding) bool { return f.Warning })
}

// lintSkill checks one skill's frontmatter.
func lintSkill(s Skill, add, warn func(path, format string, a ...any)) {
	rel := filepath.Join("skills", s.Name, "SKILL.md")
	fm := s.Frontmatter
	if fm == nil {
		add(rel, "missing")
		return
	}
	if fm.Name != s.Name {
		add(rel, "frontmatter name %q does not match directory %q", fm.Name, s.Name)
	}
	if fm.Description == "" {
		add(rel, "no description: frontmatter; the skill list cannot route to it")
	}
	if fm.Listed != "" && fm.Listed != "true" && fm.Listed != "false" {
		add(rel, "listed: %q, want true or false", fm.Listed)
	}
	if fm.OutputStyle != "" && !outputStyleName.MatchString(fm.OutputStyle) {
		add(rel, "%s: %q, want lower-case letters, digits and dashes (at most 40)", OutputStyleKey, fm.OutputStyle)
	}
	lintFrontmatter(rel, *fm, add, warn)
}

// lintFrontmatter reports a block YAML refuses through invalid and warns on keys nothing reads. A skill's
// refused block is an error: a harness that parses it drops the skill's description.
func lintFrontmatter(rel string, fm Frontmatter, invalid, warn func(path, format string, a ...any)) {
	if fm.Invalid != "" {
		invalid(rel, "frontmatter is not valid YAML (%s); only single-line `key: value` pairs are read. "+
			"Quote the value", fm.Invalid)
	}
	for _, k := range fm.Unknown {
		warn(rel, "frontmatter key %q is not read by Poseidon or a harness", k)
	}
}

// Lint checks one pack on its own: skill frontmatter (strict YAML, a routing clause), the always-loaded
// cap, settings ownership, and that it carries no CLAUDE.md and (outside an org) no locked: list. It
// warns on size budgets and counts that drift.
func Lint(p Pack) []Finding {
	var out []Finding
	add := func(path, format string, a ...any) {
		out = append(out, Finding{Pack: p.Name, Path: path, Msg: fmt.Sprintf(format, a...)})
	}
	warn := func(path, format string, a ...any) {
		out = append(out, Finding{Pack: p.Name, Path: path, Msg: fmt.Sprintf(format, a...), Warning: true})
	}

	for _, s := range p.Skills {
		lintSkill(s, add, warn)
		if s.Frontmatter != nil {
			lintSkillText(s, add, warn)
		}
	}
	for _, r := range p.Rules {
		_, body, _ := splitFrontmatter(r.Body)
		warnDriftingCounts(filepath.Join("rules", r.Name+".md"), body, warn)
	}

	seen := map[string]bool{}
	for _, sk := range p.Skills {
		if seen[sk.Name] {
			add(filepath.Join("skills", sk.Name), "skill name shipped twice (platform and a module pack, or two modules)")
		}
		seen[sk.Name] = true
	}
	seen = map[string]bool{}
	for _, r := range p.Rules {
		if seen[r.Name] {
			add(filepath.Join("rules", r.Name+".md"), "rule name shipped twice (platform and a module pack, or two modules)")
		}
		seen[r.Name] = true
	}
	for _, st := range p.strays {
		add(st, "a module pack holds only skills/ and rules/")
	}

	for _, f := range p.MCP {
		if _, err := mcpspec.Parse(f.ID, f.Body); err != nil {
			add(filepath.Join("mcp", f.ID+".yaml"), "%v", err)
		}
	}

	total := 0
	for _, r := range p.Rules {
		rel := filepath.Join("rules", r.Name+".md")
		if p.Scope == ScopePlatform && len(r.Frontmatter.Replaces) > 0 {
			add(rel, "replaces: is for org and user rules; nothing sits below platform")
		}
		lintFrontmatter(rel, r.Frontmatter, warn, warn)
		if !r.Scoped {
			total += r.Size
		}
	}
	if limit := alwaysLoadedCap[p.Scope]; total > limit {
		add("rules", "%d always-loaded chars, over the %s cap of %d; scope rules with paths: or move them into skills",
			total, p.Scope, limit)
	}

	keys := make([]string, 0, len(p.Settings))
	for k := range p.Settings {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		owner, owned := settingOwner[k]
		switch {
		case defaultSettings[k]:
			if p.Scope == ScopePlatform {
				add("settings.json", "%q is a default for org or user packs", k)
			}
		case !owned:
			add("settings.json", "%q is not owned by any layer", k)
		case owner != p.Scope:
			add("settings.json", "%q belongs to the %s layer, not %s", k, owner, p.Scope)
		}
	}

	if p.Context != "" {
		add(ContextFile, "is never loaded from a pack; put always-on text in rules/rules.md")
	}
	if p.manifestErr != nil {
		add(ManifestFile, "not YAML: %v", p.manifestErr)
	}
	for _, k := range p.Manifest.Unknown {
		warn(ManifestFile, "key %q is not one of %v", k, manifestKeys)
	}
	if len(p.Manifest.Locked) > 0 && p.Scope != ScopeOrg {
		add(ManifestFile, "only an org pack may lock skills")
	}
	return out
}

// LintAll lints every pack plus the cross-pack rules: illegal shadows, rules pointing at a skill a
// vessel with this pack may not have, the same command or table in two loaded rules, and the size of
// everything always loaded together.
func LintAll(ps []Pack) []Finding {
	var out []Finding
	for _, p := range ps {
		out = append(out, Lint(p)...)
	}
	out = append(out, lintSharedSnippets(ps)...)
	out = append(out, LintRenderedContext(ps)...)

	plan := PlanSkills(ps)
	for _, sh := range plan.Shadows {
		if sh.Ignored {
			out = append(out, Finding{Pack: sh.Shadowed, Path: filepath.Join("skills", sh.Skill),
				Msg: fmt.Sprintf("shadows %s's %s, which is platform or locked; the copy is ignored", sh.Winner, sh.Skill)})
		}
	}

	always, anywhere := map[string]bool{}, map[string]bool{}
	for _, p := range ps {
		for _, s := range p.Skills {
			anywhere[s.Name] = true
			if p.Scope == ScopePlatform || p.Scope == ScopeOrg {
				always[s.Name] = true
			}
		}
	}
	for _, p := range ps {
		own := map[string]bool{}
		for _, s := range p.Skills {
			own[s.Name] = true
		}
		for _, r := range p.Rules {
			seen := map[string]bool{}
			for _, m := range skillPointer.FindAllStringSubmatch(r.Body, -1) {
				name := m[1]
				if own[name] || always[name] || seen[name] {
					continue
				}
				seen[name] = true
				if !anywhere[name] {
					out = append(out, Finding{Pack: p.Name, Path: filepath.Join("rules", r.Name+".md"), Warning: true,
						Msg: fmt.Sprintf("points at skills/%s/, which no loaded pack ships (it may live only in the store)", name)})
					continue
				}
				out = append(out, Finding{Pack: p.Name, Path: filepath.Join("rules", r.Name+".md"),
					Msg: fmt.Sprintf("points at skills/%s/, which neither this pack nor platform/org ships", name)})
			}
		}
	}
	return out
}
