package packs

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// Frontmatter keys that decide whether a skill or rule loads; Gate strips them from rule bodies.
const (
	// RequiresKey lists features (module ids or core integrations) that must all be on.
	RequiresKey = "requires"
	// ReplacesKey, on an org or user rule, names less specific rules it stands in for.
	ReplacesKey = "replaces"
)

// FeatureExposures is the core feature the gateway reports beside module ids; poseidon-init probes it.
const FeatureExposures = "exposures"

// Replaced maps each rule name a rule of ps replaces: to the pack whose rule replaces it, by the
// scope it is replaced in.
func Replaced(ps []Pack) map[Scope]map[string]string {
	out := map[Scope]map[string]string{}
	for _, p := range ps {
		for _, r := range p.Rules {
			for _, name := range r.Frontmatter.Replaces {
				for s, n := range scopeOrder {
					if n < scopeOrder[p.Scope] {
						if out[s] == nil {
							out[s] = map[string]string{}
						}
						out[s][name] = p.Name
					}
				}
			}
		}
	}
	return out
}

// Prune drops the skills and rules whose module, or a feature their requires: names, is off.
func Prune(ps []Pack, features []string) []Pack {
	out := make([]Pack, len(ps))
	for i, p := range ps {
		p.Skills = slices.DeleteFunc(slices.Clone(p.Skills), func(s Skill) bool {
			return !moduleOn(s.Module, features) || !s.Frontmatter.Enabled(features)
		})
		p.Rules = slices.DeleteFunc(slices.Clone(p.Rules), func(r Rule) bool {
			return !moduleOn(r.Module, features) || !r.Frontmatter.Enabled(features)
		})
		out[i] = p
	}
	return out
}

// Gate prunes ps, drops the rules a kept rule of a more specific pack replaces:, and strips both
// keys from the rule bodies it keeps.
func Gate(ps []Pack, features []string) []Pack {
	out := Prune(ps, features)
	replaced := Replaced(out)
	for i := range out {
		out[i].Rules = slices.DeleteFunc(out[i].Rules, func(r Rule) bool { return replaced[out[i].Scope][r.Name] != "" })
		for j, r := range out[i].Rules {
			out[i].Rules[j].Body = stripGateKeys(r.Body)
		}
	}
	return out
}

// stripGateKeys removes the requires: and replaces: entries from a leading frontmatter block, every other line kept
// (with LF endings), and the block itself once no other key is left in it.
func stripGateKeys(body string) string {
	body = strings.ReplaceAll(body, "\r\n", "\n")
	rest, ok := strings.CutPrefix(body, "---\n")
	if !ok {
		return body
	}
	block, after, ok := strings.Cut(rest, "\n---\n")
	if !ok {
		return body
	}
	var doc yaml.Node
	if yaml.Unmarshal([]byte(block), &doc) != nil || len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		return body
	}
	m := doc.Content[0]
	if m.Style&yaml.FlowStyle != 0 {
		return stripFlowGateKeys(m, after)
	}
	lines := strings.Split(block, "\n")
	drop, others := gateKeyLines(m.Content, lines)
	if !others {
		return strings.TrimLeft(after, "\n")
	}
	var kept []string
	for i, ln := range lines {
		if !drop[i] {
			kept = append(kept, ln)
		}
	}
	return "---\n" + strings.Join(kept, "\n") + "\n---\n" + after
}

// stripFlowGateKeys re-encodes a one-line {…} mapping without the gate keys, which line ranges cannot cut out.
func stripFlowGateKeys(m *yaml.Node, after string) string {
	var kept []*yaml.Node
	for i := 0; i+1 < len(m.Content); i += 2 {
		if k := m.Content[i].Value; k != RequiresKey && k != ReplacesKey {
			kept = append(kept, m.Content[i], m.Content[i+1])
		}
	}
	if len(kept) == 0 {
		return strings.TrimLeft(after, "\n")
	}
	m.Content = kept
	out, err := yaml.Marshal(m)
	if err != nil {
		return "---\n" + after
	}
	return "---\n" + string(out) + "---\n" + after
}

// gateKeyLines marks the 0-based lines of block that hold a gate key's entry, from its key through its value's last
// line, and reports whether another key is left.
func gateKeyLines(m []*yaml.Node, lines []string) (drop []bool, others bool) {
	n := len(lines)
	drop = make([]bool, n)
	for i := 0; i+1 < len(m); i += 2 {
		if k := m[i].Value; k != RequiresKey && k != ReplacesKey {
			others = true
			continue
		}
		end := n
		if i+2 < len(m) {
			end = m[i+2].Line - 1
		}
		// Blank and comment lines before the next key belong to it, not to the entry dropped.
		for end > m[i].Line && isBlankOrComment(lines[end-1]) {
			end--
		}
		for l := m[i].Line - 1; l < end; l++ {
			drop[l] = true
		}
	}
	return drop, others
}

func isBlankOrComment(ln string) bool {
	t := strings.TrimSpace(ln)
	return t == "" || strings.HasPrefix(t, "#")
}

// Source is the file on disk for rel, a path in p's tree: a skill's file under that skill's Dir and a
// rule under its Path, so a module's files resolve to its own pack; false for a skill or rule p lacks.
func (p Pack) Source(rel string) (string, bool) {
	if !ValidPath(rel) {
		return "", false
	}
	parts := strings.SplitN(rel, "/", 3)
	switch {
	case len(parts) >= 2 && parts[0] == "skills":
		i := slices.IndexFunc(p.Skills, func(s Skill) bool { return s.Name == parts[1] })
		if i < 0 {
			return "", false
		}
		return filepath.Join(append([]string{p.Skills[i].Dir}, parts[2:]...)...), true
	case len(parts) == 2 && parts[0] == "rules" && strings.HasSuffix(parts[1], ".md"):
		i := slices.IndexFunc(p.Rules, func(r Rule) bool { return r.Name+".md" == parts[1] })
		if i < 0 {
			return "", false
		}
		return p.Rules[i].Path, true
	}
	return filepath.Join(p.Dir, filepath.FromSlash(rel)), true
}

// Tree reads p's files, a folded module's from its own pack under p's skills/ and rules/.
func (p Pack) Tree(limit int) (Tree, error) {
	t, err := ReadTree(p.Dir, limit)
	if err != nil {
		return nil, err
	}
	for _, s := range p.Skills {
		if s.Module == "" {
			continue
		}
		st, err := ReadTree(s.Dir, limit)
		if err != nil {
			return nil, err
		}
		for rel, b := range st {
			t["skills/"+s.Name+"/"+rel] = b
		}
	}
	for _, r := range p.Rules {
		if r.Module == "" {
			continue
		}
		b, err := os.ReadFile(r.Path)
		if err != nil {
			return nil, err
		}
		t["rules/"+r.Name+".md"] = b
	}
	total := 0
	for _, b := range t {
		if total += len(b); total > limit {
			return nil, fmt.Errorf("tree over %d bytes", limit)
		}
	}
	return t, nil
}

func moduleOn(module string, features []string) bool {
	return module == "" || features == nil || slices.Contains(features, module)
}
