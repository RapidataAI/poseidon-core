package packs

import (
	"bufio"
	"fmt"
	"os"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// Frontmatter is the leading --- block of a SKILL.md or rule, read as YAML.
type Frontmatter struct {
	Name         string
	Description  string
	ArgumentHint string
	Listed       string // "true" or "false"; a string so Lint can report anything else
	OutputStyle  string
	Requires     []string
	Replaces     []string
	Scoped       bool // a paths: key is present, so the rule is not always loaded
	// Unknown lists keys none of the fields read and no harness is known to; Lint warns on them.
	Unknown []string
	// Invalid is why the block is not YAML (it was then read one `key: value` line at a time).
	Invalid string
}

// harnessKeys are frontmatter keys Poseidon does not read but copies through to the harness.
var harnessKeys = []string{"allowed-tools", "disable-model-invocation", "user-invocable", "model", "license",
	"metadata", "version"}

// Listed reports whether a skill appears in the session's skill list: every skill but one whose
// frontmatter says listed: false. An unlisted skill is still installed for a brief that names its path.
func Listed(fm *Frontmatter) bool { return fm == nil || fm.Listed != "false" }

// Enabled reports whether every feature fm requires is on. Nil features is a gateway that does not
// report them, which gates nothing.
func (fm *Frontmatter) Enabled(features []string) bool {
	if fm == nil || features == nil {
		return true
	}
	for _, f := range fm.Requires {
		if !slices.Contains(features, f) {
			return false
		}
	}
	return true
}

// readFrontmatter reads the frontmatter of the file at path.
func readFrontmatter(path string) (*Frontmatter, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	var b strings.Builder
	sc := bufio.NewScanner(f)
	for n := 0; sc.Scan(); n++ {
		if n == 0 && sc.Text() != "---" {
			break
		}
		b.WriteString(sc.Text() + "\n")
		if n > 0 && sc.Text() == "---" {
			break
		}
	}
	fm := ParseFrontmatter(b.String())
	return &fm, sc.Err()
}

// frontmatterBlock is the YAML between a leading --- line and the next; false when doc has none.
func frontmatterBlock(doc string) (string, bool) {
	rest, ok := strings.CutPrefix(doc, "---\n")
	if !ok {
		return "", false
	}
	if strings.HasPrefix(rest, "---\n") || rest == "---" {
		return "", true
	}
	block, _, ok := strings.Cut(rest, "\n---\n")
	if !ok {
		block, ok = strings.CutSuffix(rest, "\n---")
	}
	if !ok {
		block, ok = strings.CutSuffix(rest, "\n---\n")
	}
	return block, ok
}

// ParseFrontmatter reads doc's leading --- block; no terminated block is an empty Frontmatter.
func ParseFrontmatter(doc string) Frontmatter {
	block, ok := frontmatterBlock(strings.ReplaceAll(doc, "\r\n", "\n"))
	if !ok || strings.TrimSpace(block) == "" {
		return Frontmatter{}
	}
	var nodes yaml.Node
	if err := yaml.Unmarshal([]byte(block), &nodes); err != nil {
		fm := frontmatterFromLines(block)
		fm.Invalid = err.Error()
		return fm
	}
	if len(nodes.Content) != 1 || nodes.Content[0].Kind != yaml.MappingNode {
		fm := frontmatterFromLines(block)
		fm.Invalid = "not a mapping of keys to values"
		return fm
	}
	var fm Frontmatter
	m := nodes.Content[0]
	for i := 0; i+1 < len(m.Content); i += 2 {
		k, v := m.Content[i].Value, m.Content[i+1]
		if err := fm.set(k, v); err != nil && fm.Invalid == "" {
			fm.Invalid = err.Error()
		}
	}
	return fm
}

func (fm *Frontmatter) set(key string, v *yaml.Node) error {
	str := func(dst *string) error {
		if v.Kind != yaml.ScalarNode {
			return fmt.Errorf("%s: want a single value", key)
		}
		*dst = strings.TrimSpace(v.Value)
		return nil
	}
	list := func(dst *[]string) error {
		switch v.Kind {
		case yaml.ScalarNode:
			*dst = splitList(v.Value)
		case yaml.SequenceNode:
			for _, it := range v.Content {
				if it.Kind != yaml.ScalarNode {
					return fmt.Errorf("%s: want a list of values", key)
				}
				if s := strings.TrimSpace(it.Value); s != "" {
					*dst = append(*dst, s)
				}
			}
		default:
			return fmt.Errorf("%s: want a value or a list", key)
		}
		return nil
	}
	switch key {
	case "name":
		return str(&fm.Name)
	case "description":
		return str(&fm.Description)
	case "argument-hint":
		return str(&fm.ArgumentHint)
	case "listed":
		return str(&fm.Listed)
	case OutputStyleKey:
		return str(&fm.OutputStyle)
	case RequiresKey:
		return list(&fm.Requires)
	case ReplacesKey:
		return list(&fm.Replaces)
	case "paths":
		fm.Scoped = true
	default:
		if !slices.Contains(harnessKeys, key) {
			fm.Unknown = append(fm.Unknown, key)
		}
	}
	return nil
}

// frontmatterFromLines reads single-line `key: value` pairs, for a block YAML refuses.
func frontmatterFromLines(block string) Frontmatter {
	var fm Frontmatter
	for ln := range strings.SplitSeq(block, "\n") {
		k, v, found := strings.Cut(ln, ":")
		if !found || k == "" || strings.HasPrefix(k, " ") {
			continue
		}
		_ = fm.set(k, &yaml.Node{Kind: yaml.ScalarNode, Value: unquote(v)})
	}
	return fm
}

// splitList reads a one-line list, `[a, b]` or `a, b`.
func splitList(v string) []string {
	v = strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(v), "["), "]")
	var out []string
	for item := range strings.SplitSeq(v, ",") {
		if item = unquote(item); item != "" {
			out = append(out, item)
		}
	}
	return out
}

func unquote(s string) string {
	return strings.Trim(strings.TrimSpace(s), `"'`)
}

// manifestKeys are the keys pack.yaml has.
var manifestKeys = []string{"audience", "locked"}

// parseManifest reads pack.yaml; a file that is not YAML is read one line at a time for audience and locked, so
// org locks hold, and returns the error beside it.
func parseManifest(b []byte) (Manifest, error) {
	var raw map[string]yaml.Node
	if err := yaml.Unmarshal(b, &raw); err != nil {
		return manifestFromLines(string(b)), err
	}
	var m Manifest
	for k, v := range raw {
		var dst *[]string
		switch k {
		case "audience":
			dst = &m.Audience
		case "locked":
			dst = &m.Locked
		default:
			m.Unknown = append(m.Unknown, k)
			continue
		}
		var fm Frontmatter
		if err := fm.set(RequiresKey, &v); err != nil {
			return manifestFromLines(string(b)), fmt.Errorf("%s: want a list", k)
		}
		*dst = fm.Requires
	}
	slices.Sort(m.Unknown)
	return m, nil
}

// manifestFromLines reads audience and locked from a pack.yaml YAML refuses: `key: a, b`, `key: [a, b]`, or the
// key alone with `- item` lines under it.
func manifestFromLines(doc string) Manifest {
	var m Manifest
	var dst *[]string
	for ln := range strings.SplitSeq(doc, "\n") {
		ln, _, _ = strings.Cut(ln, " #")
		if strings.HasPrefix(strings.TrimSpace(ln), "#") || strings.TrimSpace(ln) == "" {
			continue
		}
		if item, ok := strings.CutPrefix(strings.TrimSpace(ln), "- "); ok && dst != nil {
			if item = unquote(item); item != "" {
				*dst = append(*dst, item)
			}
			continue
		}
		dst = nil
		k, v, found := strings.Cut(ln, ":")
		if !found || strings.HasPrefix(k, " ") {
			continue
		}
		switch k {
		case "audience":
			dst = &m.Audience
		case "locked":
			dst = &m.Locked
		default:
			continue
		}
		*dst = append(*dst, splitList(v)...)
	}
	return m
}
