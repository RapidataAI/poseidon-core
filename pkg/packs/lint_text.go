package packs

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
)

// Budgets the agent-doc lint warns past. They live here, never in the docs themselves.
const (
	// DescriptionWarnChars is about two sentences: the skill list pays for a description on every turn.
	DescriptionWarnChars = 300
	// BodyWarnLines is where a skill's body should split into reference files beside it.
	BodyWarnLines = 150
	// sharedSnippetMinChars keeps short commands (`git status`) out of the duplicate check.
	sharedSnippetMinChars = 24
)

// useClause is the routing clause every listed description needs: "Use when …" or "Use for …".
var useClause = regexp.MustCompile(`(?i)\buse (it |this )?(when|for|whenever|before)\b`)

// driftingCount is a number of 3 or more in front of an inventory noun, a count that goes stale as the
// code grows. A bound ("2+ repos", "≤ 10 files") is a threshold, not an inventory, and is not matched.
var driftingCount = regexp.MustCompile(`(?i)(?:^|[^\d≤≥<>~+.\s])\s*\b(?:[3-9]|\d{2,})\s+(?:[a-z-]+\s+)?` +
	`(?:skills|rules|modules|services|microservices|repos|repositories|migrations|endpoints|routes|tables|` +
	`columns|analyzers|packages|crates|workflows|stories|tabs|tools|harnesses|packs|hooks|components|pages|` +
	`tests|benchmarks|models|servers|commands|flags|files|issues|PRs)\b`)

var (
	fence      = regexp.MustCompile("(?m)^\\s*```")
	inlineCode = regexp.MustCompile("`([^`\n]+)`")
)

// lintSkillText checks what a harness reading the frontmatter as YAML loses: a block it refuses, a value
// it cuts short (an unquoted ` #` starts a comment), the routing clause, and the size budgets.
func lintSkillText(s Skill, add, warn func(path, format string, a ...any)) {
	rel := filepath.Join("skills", s.Name, "SKILL.md")
	raw, err := os.ReadFile(filepath.Join(s.Dir, "SKILL.md"))
	if err != nil {
		return
	}
	block, body, ok := splitFrontmatter(strings.ReplaceAll(string(raw), "\r\n", "\n"))
	if !ok {
		return
	}
	fm := s.Frontmatter
	if fm.Invalid != "" {
		return
	}
	lines := frontmatterFromLines(block)
	if lines.Description != fm.Description && strings.HasPrefix(lines.Description, fm.Description) {
		add(rel, "YAML reads the description as %q, cutting the rest; quote it", fm.Description)
	}
	if Listed(fm) && fm.Description != "" && !useClause.MatchString(fm.Description) {
		add(rel, `description has no "Use when …" or "Use for …" clause; the skill list routes on it`)
	}
	if n := len([]rune(fm.Description)); n > DescriptionWarnChars {
		warn(rel, "description is %d chars, over %d; move the mechanism into the body", n, DescriptionWarnChars)
	}
	if n := strings.Count(strings.TrimRight(body, "\n"), "\n") + 1; n > BodyWarnLines {
		warn(rel, "body is %d lines, over %d; move catalogs and long recipes into files beside SKILL.md", n, BodyWarnLines)
	}
	warnDriftingCounts(rel, body, warn)
}

// warnDriftingCounts flags counts in prose; code blocks are left alone.
func warnDriftingCounts(rel, doc string, warn func(path, format string, a ...any)) {
	for i, part := range fence.Split(doc, -1) {
		if i%2 == 1 {
			continue
		}
		for _, m := range driftingCount.FindAllString(inlineCode.ReplaceAllString(part, ""), -1) {
			m = strings.TrimSpace(strings.TrimLeft(m, "([,;:"))
			warn(rel, "%q is a count that drifts; name the command that lists them instead", m)
		}
	}
}

// splitFrontmatter cuts a leading --- block off doc.
func splitFrontmatter(doc string) (block, body string, ok bool) {
	rest, found := strings.CutPrefix(doc, "---\n")
	if !found {
		return "", doc, false
	}
	i := strings.Index(rest, "\n---\n")
	if i < 0 {
		return "", doc, false
	}
	return rest[:i+1], rest[i+len("\n---\n"):], true
}

// ruleSnippets are the commands (fenced lines, inline code with a space) and table rows of a rule
// long enough that two copies are a second owner of the same fact.
func ruleSnippets(body string) map[string]bool {
	out := map[string]bool{}
	keep := func(s string) {
		if s = strings.TrimSpace(s); len(s) >= sharedSnippetMinChars {
			out[s] = true
		}
	}
	for i, part := range fence.Split(body, -1) {
		for line := range strings.SplitSeq(part, "\n") {
			switch {
			case i%2 == 1:
				keep(line)
			case strings.HasPrefix(strings.TrimSpace(line), "|") && !strings.Contains(line, "---"):
				keep(line)
			}
		}
		if i%2 == 0 {
			for _, m := range inlineCode.FindAllStringSubmatch(part, -1) {
				if strings.Contains(m[1], " ") {
					keep(m[1])
				}
			}
		}
	}
	return out
}

// lintSharedSnippets warns when two always-loaded rules carry the same command or table row and
// neither replaces the other: the copies drift, and the agent picks one at random.
func lintSharedSnippets(ps []Pack) []Finding {
	type owner struct {
		pack     string
		rule     string
		replaces []string
	}
	where := map[string][]owner{}
	for _, p := range ps {
		for _, r := range p.Rules {
			if r.Scoped {
				continue
			}
			o := owner{p.Name, r.Name, ParseFrontmatter(r.Body).Replaces}
			for s := range ruleSnippets(r.Body) {
				where[s] = append(where[s], o)
			}
		}
	}
	snippets := make([]string, 0, len(where))
	for s := range where {
		snippets = append(snippets, s)
	}
	sort.Strings(snippets)
	var out []Finding
	seen := map[string]bool{}
	for _, s := range snippets {
		owners := where[s]
		for i, a := range owners {
			for _, b := range owners[i+1:] {
				same := a.pack == b.pack && a.rule == b.rule
				if same || slices.Contains(a.replaces, b.rule) || slices.Contains(b.replaces, a.rule) {
					continue
				}
				key := a.pack + "/" + a.rule + "|" + b.pack + "/" + b.rule
				if seen[key] {
					continue
				}
				seen[key] = true
				out = append(out, Finding{Pack: b.pack, Path: filepath.Join("rules", b.rule+".md"), Warning: true,
					Msg: fmt.Sprintf("repeats %s's rules/%s.md (%q); keep one owner, or add replaces: %s", a.pack, a.rule, s, a.rule)})
			}
		}
	}
	return out
}

// RenderedContextWarnBytes is 80% of the tightest budget a harness gives the workspace's always-loaded
// text (rules plus the skill list); past it, some harness truncates or drops the tail.
const RenderedContextWarnBytes = 64 << 10

// RenderedContextBytes is the size of the always-loaded text a vessel loading ps gets: every rule
// without paths: that survives replaces:, and the skill list, as AGENTS.md assembles them.
func RenderedContextBytes(ps []Pack) int {
	n := 0
	for _, p := range Gate(ps, nil) {
		for _, r := range p.Rules {
			if !r.Scoped {
				n += len(r.Body) + 1
			}
		}
	}
	return n + len(RenderSkillList(PlanSkills(ps).Skills))
}

// LintRenderedContext warns when the always-loaded text of ps outgrows RenderedContextWarnBytes.
func LintRenderedContext(ps []Pack) []Finding {
	n := RenderedContextBytes(ps)
	if n <= RenderedContextWarnBytes {
		return nil
	}
	names := make([]string, 0, len(ps))
	for _, p := range ps {
		names = append(names, p.Name)
	}
	return []Finding{{Pack: strings.Join(names, "+"), Warning: true, Msg: fmt.Sprintf(
		"always-loaded rules and skill list are %d bytes, over %d; scope rules with paths:, move detail into skills, "+
			"or shorten descriptions", n, RenderedContextWarnBytes)}}
}
