package packs

import (
	"fmt"
	"slices"
	"sort"
)

// Installed is one skill as it lands in the workspace skills/ dir.
type Installed struct {
	Name        string
	Pack        string
	Dir         string
	Frontmatter *Frontmatter
}

// Shadow records a skill name shipped by more than one pack.
type Shadow struct {
	Skill    string `json:"skill"`
	Winner   string `json:"winner"` // pack whose copy is installed under the bare name
	Shadowed string `json:"shadowed"`
	Ignored  bool   `json:"ignored,omitempty"` // the more specific copy tried to shadow a platform or locked skill
}

// Plan is the skill set a list of packs installs.
type Plan struct {
	Skills  []Installed
	Shadows []Shadow
}

// PlanSkills applies the collision rules: user > org shadows, never a platform skill or one an
// org lists in locked:.
func PlanSkills(ps []Pack) Plan {
	type cp struct {
		pack  *Pack
		skill Skill
	}
	byName := map[string][]cp{}
	for i := range ps {
		for _, s := range ps[i].Skills {
			if s.Frontmatter != nil {
				byName[s.Name] = append(byName[s.Name], cp{&ps[i], s})
			}
		}
	}

	var plan Plan
	for name, rest := range byName {
		sort.SliceStable(rest, func(i, j int) bool { return scopeOrder[rest[i].pack.Scope] < scopeOrder[rest[j].pack.Scope] })
		if len(rest) == 0 {
			continue
		}
		win := rest[0]
		for _, c := range rest[1:] {
			locked := win.pack.Scope == ScopePlatform ||
				(win.pack.Scope == ScopeOrg && slices.Contains(win.pack.Manifest.Locked, name))
			if locked {
				plan.Shadows = append(plan.Shadows,
					Shadow{Skill: name, Winner: win.pack.Name, Shadowed: c.pack.Name, Ignored: true})
				continue
			}
			plan.Shadows = append(plan.Shadows, Shadow{Skill: name, Winner: c.pack.Name, Shadowed: win.pack.Name})
			win = c
		}
		plan.Skills = append(plan.Skills, Installed{Name: name, Pack: win.pack.Name, Dir: win.skill.Dir,
			Frontmatter: win.skill.Frontmatter})
	}
	sort.Slice(plan.Skills, func(i, j int) bool { return plan.Skills[i].Name < plan.Skills[j].Name })
	sort.Slice(plan.Shadows, func(i, j int) bool {
		if plan.Shadows[i].Skill != plan.Shadows[j].Skill {
			return plan.Shadows[i].Skill < plan.Shadows[j].Skill
		}
		return plan.Shadows[i].Shadowed < plan.Shadows[j].Shadowed
	})
	return plan
}

// RuleFile is the file name a pack's rule is installed under: 0-platform.md, 1-org-acme.md,
// 1-org-acme-growth.md, 2-user-ada.md. The digit makes a directory listing follow layer precedence.
func RuleFile(p Pack, r Rule) string {
	base := fmt.Sprintf("%d-%s", scopeOrder[p.Scope], p.Scope)
	if p.Scope != ScopePlatform {
		base += "-" + p.Handle()
	}
	if r.Name != "rules" {
		base += "-" + r.Name
	}
	return base + ".md"
}

// InstalledMCP is the mcp/<id>.yaml a session wires for one server id.
type InstalledMCP struct {
	ID   string `json:"id"`
	Pack string `json:"pack"`
	Path string `json:"path"`
}

// PlanMCP applies the skill rules to mcp/<id>.yaml: user > org shadows, never a platform server.
func PlanMCP(ps []Pack) ([]InstalledMCP, []Shadow) {
	ordered := make([]Pack, len(ps))
	copy(ordered, ps)
	sort.SliceStable(ordered, func(i, j int) bool { return scopeOrder[ordered[i].Scope] < scopeOrder[ordered[j].Scope] })
	win := map[string]*Pack{}
	path := map[string]string{}
	var ids []string
	var shadows []Shadow
	for i := range ordered {
		p := &ordered[i]
		for _, f := range p.MCP {
			cur, ok := win[f.ID]
			switch {
			case !ok:
				ids = append(ids, f.ID)
			case cur.Scope == ScopePlatform:
				shadows = append(shadows, Shadow{Skill: "mcp/" + f.ID, Winner: cur.Name, Shadowed: p.Name, Ignored: true})
				continue
			default:
				shadows = append(shadows, Shadow{Skill: "mcp/" + f.ID, Winner: p.Name, Shadowed: cur.Name})
			}
			win[f.ID], path[f.ID] = p, f.Path
		}
	}
	sort.Strings(ids)
	out := make([]InstalledMCP, 0, len(ids))
	for _, id := range ids {
		out = append(out, InstalledMCP{ID: id, Pack: win[id].Name, Path: path[id]})
	}
	return out, shadows
}
