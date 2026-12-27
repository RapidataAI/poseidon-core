package packs

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path"
	"slices"
	"sort"
	"strings"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/packs"
)

// Catalog is the packs baked into the gateway image, the same tree the vessel image carries.
type Catalog struct {
	packs []packs.Pack
	// image is packs as loaded, before SetFeatures prunes them: ImageTree serves it.
	image []packs.Pack
	// features prune what a deployment never loads (packs.Prune); nil prunes nothing.
	features []string
}

// SetFeatures drops every skill and rule whose requires: names a feature that is off, here and in
// every overlay: the gateway lists, serves and offers only what this deployment can load.
func (c *Catalog) SetFeatures(features []string) {
	if c != nil {
		c.features = features
		c.packs = packs.Prune(c.image, features)
	}
}

// LoadCatalog reads dir; a missing or unreadable dir is an empty catalog.
func LoadCatalog(dir string) *Catalog {
	ps, err := packs.LoadAll(dir)
	if err != nil {
		slog.Warn("packs: catalog unavailable", "dir", dir, "error", err)
		return &Catalog{}
	}
	return &Catalog{packs: ps, image: ps}
}

// Entry is one pack as Settings › What sessions get lists it for a caller.
type Entry struct {
	Name     string      `json:"name"`
	Scope    string      `json:"scope"`
	Skills   []SkillInfo `json:"skills"`
	Rules    []RuleInfo  `json:"rules"`
	Required bool        `json:"required"`
	On       bool        `json:"on"`  // loads in the caller's new sessions
	Rev      int64       `json:"rev"` // newest live store revision; 0 is the image copy
	// ReadOnly is the platform pack: it ships with the vessel image and changes by pull request.
	ReadOnly bool `json:"readOnly,omitempty"`
}

// SkillInfo is one skill's routing line; Path opens it via File. The shadow fields describe it
// against the caller's loaded packs.
type SkillInfo struct {
	Name         string `json:"name"`
	Description  string `json:"description"`
	Path         string `json:"path"`
	OutputStyle  string `json:"outputStyle,omitempty"`  // the frontmatter's output-style: this skill is selectable as
	Overrides    string `json:"overrides,omitempty"`    // the pack whose same-named skill this replaces
	OverriddenBy string `json:"overriddenBy,omitempty"` // the pack whose copy replaces this one
	IgnoredFor   string `json:"ignoredFor,omitempty"`   // a platform or locked pack that keeps its own copy
}

// RuleInfo is one rules file; a scoped one loads only for files matching its paths:.
type RuleInfo struct {
	Name   string `json:"name"`
	Scoped bool   `json:"scoped"`
	Path   string `json:"path"`
	// ReplacedBy is the more specific pack whose rule replaces: this one for the caller.
	ReplacedBy string `json:"replacedBy,omitempty"`
}

// ErrNoFile answers a File request outside a pack's tree.
var ErrNoFile = errors.New("no such pack file")

// File returns one file of a pack, path relative to the pack root. Callers gate user packs.
func (c *Catalog) File(pack, rel string) ([]byte, error) {
	if c == nil {
		return nil, ErrNoFile
	}
	clean := path.Clean("/" + rel)[1:]
	if clean == "" || strings.HasPrefix(clean, ".") {
		return nil, ErrNoFile
	}
	for _, p := range c.packs {
		if p.Name != pack {
			continue
		}
		full, ok := p.Source(clean)
		if !ok {
			return nil, ErrNoFile
		}
		st, err := os.Lstat(full)
		if err != nil || !st.Mode().IsRegular() || st.Size() > 1<<20 {
			return nil, ErrNoFile
		}
		return os.ReadFile(full)
	}
	return nil, ErrNoFile
}

// Entries lists the packs in precedence order — platform, org, the caller's own user pack — each of
// which loads in the caller's sessions.
func (c *Catalog) Entries(org string, mine string) []Entry {
	out := []Entry{}
	seen := map[string]bool{}
	if c != nil {
		var loaded []packs.Pack
		for _, p := range c.packs {
			if p.Scope == packs.ScopePlatform || p.Name == "org/"+org || p.Name == mine {
				loaded = append(loaded, p)
			}
		}
		replaced := packs.Replaced(loaded)
		for _, p := range c.packs {
			switch {
			case p.Scope == packs.ScopeOrg && p.Name != "org/"+org,
				p.Scope == packs.ScopeUser && p.Name != mine:
				continue
			}
			e := Entry{Name: p.Name, Scope: string(p.Scope), Skills: []SkillInfo{}, Rules: []RuleInfo{},
				Required: true, On: true, ReadOnly: p.Scope == packs.ScopePlatform}
			for _, s := range p.Skills {
				if s.Frontmatter != nil {
					e.Skills = append(e.Skills, SkillInfo{Name: s.Name, Description: s.Frontmatter.Description,
						Path: "skills/" + s.Name + "/SKILL.md", OutputStyle: s.Frontmatter.OutputStyle})
				}
			}
			sort.Slice(e.Skills, func(i, j int) bool { return e.Skills[i].Name < e.Skills[j].Name })
			for _, r := range p.Rules {
				e.Rules = append(e.Rules, RuleInfo{Name: r.Name, Scoped: r.Scoped, Path: "rules/" + r.Name + ".md",
					ReplacedBy: replaced[p.Scope][r.Name]})
			}
			out = append(out, e)
			seen[p.Name] = true
		}
	}
	if mine != "" && !seen[mine] {
		out = append(out, Entry{Name: mine, Scope: string(packs.ScopeUser), Skills: []SkillInfo{}, Rules: []RuleInfo{},
			Required: true, On: true})
	}
	annotateShadows(out, c, org, mine)
	order := map[string]int{string(packs.ScopePlatform): 0, string(packs.ScopeOrg): 1, string(packs.ScopeUser): 2}
	sort.SliceStable(out, func(i, j int) bool {
		if order[out[i].Scope] != order[out[j].Scope] {
			return order[out[i].Scope] < order[out[j].Scope]
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// Header is what a session shows about its packs: the pinned set and active shadows.
type Header struct {
	Packs   []string       `json:"packs"`
	Shadows []packs.Shadow `json:"shadows,omitempty"`
	// Updates is what a restart would bring; empty is up to date.
	Updates []Update `json:"updates,omitempty"`
	// Skills are what the agent in the vessel runs as /<name>; none for a profiled vessel.
	Skills []SkillLine `json:"skills,omitempty"`
}

// SkillLine is one skill the chat composer offers after a slash.
type SkillLine struct {
	Name         string `json:"name"`
	Description  string `json:"description"`
	ArgumentHint string `json:"argumentHint,omitempty"`
}

// HeaderFor describes a vessel's snapshot from the exact revisions it pinned; nil shows the
// platform pack only.
func (c *Catalog) HeaderFor(ctx context.Context, store *Store, s *poseidonv1alpha1.Snapshot) Header {
	h := Header{Packs: []string{}}
	if c == nil {
		return h
	}
	var sel []packs.Pack
	image := map[string]packs.Pack{}
	for _, p := range c.packs {
		image[p.Name] = p
		if p.Scope == packs.ScopePlatform {
			sel = append(sel, p)
		}
	}
	if s != nil {
		for _, ref := range s.Packs {
			h.Packs = append(h.Packs, ref.Name)
			if ref.Rev == 0 {
				if p, ok := image[ref.Name]; ok {
					sel = append(sel, p)
				}
				continue
			}
			if p, err := materialised.load(ctx, store, ref.Name, ref.Rev); err == nil {
				sel = append(sel, p)
			}
		}
	}
	plan := packs.PlanSkills(packs.Gate(sel, c.features))
	for _, sh := range plan.Shadows {
		if !sh.Ignored {
			h.Shadows = append(h.Shadows, sh)
		}
	}
	if s == nil || s.Profile == nil {
		for _, sk := range plan.Skills {
			if packs.Listed(sk.Frontmatter) {
				fm := sk.Frontmatter
				h.Skills = append(h.Skills, SkillLine{Name: sk.Name, Description: fm.Description, ArgumentHint: fm.ArgumentHint})
			}
		}
		slices.SortFunc(h.Skills, func(a, b SkillLine) int { return strings.Compare(a.Name, b.Name) })
	}
	return h
}

// annotateShadows marks each skill with how the collision rules treat it for this caller.
func annotateShadows(out []Entry, c *Catalog, org string, mine string) {
	if c == nil {
		return
	}
	byName := map[string]packs.Pack{}
	loaded := map[string]bool{"platform": true, "org/" + org: true, mine: true}
	var base []packs.Pack
	for _, p := range c.packs {
		byName[p.Name] = p
		if loaded[p.Name] {
			base = append(base, p)
		}
	}
	for i := range out {
		p, ok := byName[out[i].Name]
		if !ok || !loaded[p.Name] || len(out[i].Skills) == 0 {
			continue
		}
		plan := packs.PlanSkills(base)
		for j := range out[i].Skills {
			sk := &out[i].Skills[j]
			for _, sh := range plan.Shadows {
				switch {
				case sh.Skill != sk.Name:
				case sh.Ignored && sh.Shadowed == p.Name:
					sk.IgnoredFor = sh.Winner
				case !sh.Ignored && sh.Winner == p.Name:
					sk.Overrides = sh.Shadowed
				case !sh.Ignored && sh.Shadowed == p.Name:
					sk.OverriddenBy = sh.Winner
				}
			}
		}
	}
}
