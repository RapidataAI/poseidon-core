// Package packs loads and lints the layered skill/rule/settings packs a vessel
// workspace is assembled from.
package packs

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"
)

// Scope is the layer a pack belongs to, in increasing specificity.
type Scope string

const (
	ScopePlatform Scope = "platform"
	ScopeOrg      Scope = "org"
	ScopeUser     Scope = "user"
)

var scopeOrder = map[Scope]int{ScopePlatform: 0, ScopeOrg: 1, ScopeUser: 2}

// scopeDirs maps the on-disk parent directory of a non-platform pack to its scope; any other
// directory is not a pack.
var scopeDirs = map[string]Scope{"orgs": ScopeOrg, "users": ScopeUser}

// OutputStyleKey in a skill's frontmatter makes its body selectable as an output style (Settings › You).
const OutputStyleKey = "output-style"

var outputStyleName = regexp.MustCompile(`^[a-z0-9-]{1,40}$`)

// ContextFile is never loaded from a pack: always-on text goes in rules/, one file per pack.
const ContextFile = "CLAUDE.md"

// ModulesDir holds one pack per feature module, folded into platform at load (foldModules).
const ModulesDir = "modules"

// ManifestFile is a pack's optional pack.yaml.
const ManifestFile = "pack.yaml"

// Pack is one loaded pack directory.
type Pack struct {
	Name     string // "platform", "org/acme", "user/ada"
	Scope    Scope
	Dir      string
	Skills   []Skill
	Rules    []Rule
	Context  string // absolute path of a stray ContextFile, "" when absent; Lint rejects it
	Settings map[string]json.RawMessage
	Manifest Manifest
	MCP      []MCPFile
	Profiles []ProfileFile
	// strays are module pack entries outside skills/ and rules/, which the fold leaves out; Lint fails on them.
	strays []string
	// manifestErr is why pack.yaml is not YAML; Load goes on with an empty Manifest, Lint fails on it.
	manifestErr error
}

// MCPFile is one mcp/<id>.yaml: an MCP server the pack's sessions get (pkg/mcpspec).
type MCPFile struct {
	ID   string
	Path string
	Body []byte
}

// Manifest is pack.yaml.
type Manifest struct {
	Audience []string // e.g. group:payments; informational until the store resolves by it
	Locked   []string // org packs only: skill names no user pack may shadow
	Unknown  []string // keys pack.yaml has none of; Lint warns on them
}

// Handle is the pack name without its scope: "acme" for "org/acme".
func (p Pack) Handle() string {
	_, h, _ := strings.Cut(p.Name, "/")
	return h
}

// Skill is one skills/<name>/ directory.
type Skill struct {
	Name        string // directory name
	Dir         string
	Frontmatter *Frontmatter // nil when SKILL.md is missing
	// Module is the module whose packs/modules/<id>/ this came from; "" for the platform pack's own.
	Module string
}

// Rule is one rules/*.md file.
type Rule struct {
	Name   string // file name without .md
	Path   string
	Scoped bool // has `paths:` frontmatter, so it is not always loaded
	Size   int  // characters
	Body   string
	Module string // as Skill.Module
	// Frontmatter is read from Body at load; Gate strips its gate keys from Body, not from here.
	Frontmatter Frontmatter
}

// NameFromPath turns a pack directory relative to the packs root into its name and scope.
func NameFromPath(rel string) (string, Scope, error) {
	parts := strings.Split(filepath.ToSlash(filepath.Clean(rel)), "/")
	if len(parts) == 1 && parts[0] == string(ScopePlatform) {
		return string(ScopePlatform), ScopePlatform, nil
	}
	if len(parts) == 2 && parts[1] != "" {
		if s, ok := scopeDirs[parts[0]]; ok {
			return string(s) + "/" + parts[1], s, nil
		}
	}
	return "", "", fmt.Errorf("pack path %q is not platform, orgs/<o> or users/<u>", rel)
}

// LoadAll loads every pack under root, ordered platform → org → user, then by name.
// Pack dirs are absolute, so links into them resolve from anywhere.
func LoadAll(root string) ([]Pack, error) {
	root, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	var rels []string
	if isDir(filepath.Join(root, string(ScopePlatform))) {
		rels = append(rels, string(ScopePlatform))
	}
	for dir := range scopeDirs {
		entries, err := os.ReadDir(filepath.Join(root, dir))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			if e.IsDir() {
				rels = append(rels, dir+"/"+e.Name())
			}
		}
	}
	out := make([]Pack, 0, len(rels))
	for _, rel := range rels {
		name, _, err := NameFromPath(rel)
		if err != nil {
			return nil, err
		}
		p, err := Load(filepath.Join(root, rel), name)
		if err != nil {
			return nil, err
		}
		if p.Scope == ScopePlatform {
			if p, err = foldModules(p, filepath.Join(root, ModulesDir)); err != nil {
				return nil, err
			}
		}
		out = append(out, p)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Scope != out[j].Scope {
			return scopeOrder[out[i].Scope] < scopeOrder[out[j].Scope]
		}
		return out[i].Name < out[j].Name
	})
	return out, nil
}

// Load reads one pack directory. It does not lint; call Lint for that.
func Load(dir, name string) (Pack, error) {
	scope := ScopePlatform
	if name != string(ScopePlatform) {
		s, _, ok := strings.Cut(name, "/")
		if !ok {
			return Pack{}, fmt.Errorf("pack name %q has no scope", name)
		}
		scope = Scope(s)
	}
	if _, ok := scopeOrder[scope]; !ok {
		return Pack{}, fmt.Errorf("pack %q: unknown scope %q", name, scope)
	}
	p := Pack{Name: name, Scope: scope, Dir: dir}

	if fileExists(filepath.Join(dir, ContextFile)) {
		p.Context = filepath.Join(dir, ContextFile)
	}

	var err error
	if p.Skills, p.Rules, err = loadSkillsAndRules(dir); err != nil {
		return Pack{}, err
	}

	if b, err := os.ReadFile(filepath.Join(dir, "settings.json")); err == nil {
		if err := json.Unmarshal(b, &p.Settings); err != nil {
			return Pack{}, fmt.Errorf("pack %s: settings.json: %w", name, err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return Pack{}, err
	}

	mcpEntries, err := readDirIfExists(filepath.Join(dir, "mcp"))
	if err != nil {
		return Pack{}, err
	}
	for _, e := range mcpEntries {
		if e.IsDir() || filepath.Ext(e.Name()) != ".yaml" {
			continue
		}
		mp := filepath.Join(dir, "mcp", e.Name())
		b, err := os.ReadFile(mp)
		if err != nil {
			return Pack{}, err
		}
		p.MCP = append(p.MCP, MCPFile{ID: strings.TrimSuffix(e.Name(), ".yaml"), Path: mp, Body: b})
	}

	if p.Profiles, err = loadProfiles(dir); err != nil {
		return Pack{}, err
	}

	if b, err := os.ReadFile(filepath.Join(dir, ManifestFile)); err == nil {
		p.Manifest, p.manifestErr = parseManifest(b)
	} else if !errors.Is(err, os.ErrNotExist) {
		return Pack{}, err
	}
	return p, nil
}

func readDirIfExists(dir string) ([]os.DirEntry, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	return entries, err
}

func isDir(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

// foldModules adds each packs/modules/<id>/ under dir, in id order, to platform: its skills and rules,
// tagged with the id, which Prune treats as an implicit requires: <id>. Anything else there is a stray.
func foldModules(platform Pack, dir string) (Pack, error) {
	ids, err := readDirIfExists(dir)
	if err != nil {
		return Pack{}, err
	}
	for _, id := range ids {
		if !id.IsDir() {
			platform.strays = append(platform.strays, filepath.Join(ModulesDir, id.Name()))
			continue
		}
		md, shown := filepath.Join(dir, id.Name()), filepath.Join(ModulesDir, id.Name())
		if platform, err = foldModule(platform, id.Name(), md, shown); err != nil {
			return Pack{}, err
		}
	}
	return platform, nil
}

// FoldModule folds module id's packs directory dir (a module image's, skills/ and rules/ only) into the
// platform pack of ps, as LoadAll folds packs/modules/<id>; without a platform pack ps is unchanged.
func FoldModule(ps []Pack, id, dir string) ([]Pack, error) {
	for i := range ps {
		if ps[i].Scope != ScopePlatform {
			continue
		}
		p, err := foldModule(ps[i], id, dir, dir)
		if err != nil {
			return nil, err
		}
		out := slices.Clone(ps)
		out[i] = p
		return out, nil
	}
	return ps, nil
}

// foldModule adds md's skills and rules to platform tagged with module id; anything else there is a stray under shown.
func foldModule(platform Pack, id, md, shown string) (Pack, error) {
	entries, err := os.ReadDir(md)
	if err != nil {
		return Pack{}, err
	}
	for _, e := range entries {
		if n := e.Name(); !e.IsDir() || n != "skills" && n != "rules" {
			platform.strays = append(platform.strays, filepath.Join(shown, n))
		}
	}
	skills, rules, err := loadSkillsAndRules(md)
	if err != nil {
		return Pack{}, err
	}
	for _, sk := range skills {
		sk.Module = id
		platform.Skills = append(platform.Skills, sk)
	}
	for _, r := range rules {
		r.Module = id
		platform.Rules = append(platform.Rules, r)
	}
	return platform, nil
}

// loadSkillsAndRules reads a pack directory's skills/ and rules/.
func loadSkillsAndRules(dir string) (skills []Skill, rules []Rule, err error) {
	skillEntries, err := readDirIfExists(filepath.Join(dir, "skills"))
	if err != nil {
		return nil, nil, err
	}
	for _, e := range skillEntries {
		if !e.IsDir() {
			continue
		}
		sd := filepath.Join(dir, "skills", e.Name())
		fm, err := readFrontmatter(filepath.Join(sd, "SKILL.md"))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, nil, err
		}
		skills = append(skills, Skill{Name: e.Name(), Dir: sd, Frontmatter: fm})
	}

	ruleEntries, err := readDirIfExists(filepath.Join(dir, "rules"))
	if err != nil {
		return nil, nil, err
	}
	for _, e := range ruleEntries {
		if e.IsDir() || filepath.Ext(e.Name()) != ".md" {
			continue
		}
		rp := filepath.Join(dir, "rules", e.Name())
		b, err := os.ReadFile(rp)
		if err != nil {
			return nil, nil, err
		}
		body := StripCatalog(string(b))
		fm := ParseFrontmatter(body)
		rules = append(rules, Rule{
			Name: strings.TrimSuffix(e.Name(), ".md"), Path: rp, Scoped: fm.Scoped,
			Size: utf8.RuneCountInString(body), Body: body, Frontmatter: fm,
		})
	}

	return skills, rules, nil
}
