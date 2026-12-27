package packs_test

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/RapidataAI/poseidon-core/pkg/packs"
	"github.com/RapidataAI/poseidon-core/pkg/packs/packstest"
)

// A profile's skills resolve in platform, org or its own pack.
func TestLintDanglingProfile(t *testing.T) {
	root := packstest.Root(t)
	ps, err := packs.LoadAll(root)
	if err != nil {
		t.Fatal(err)
	}
	if fs := packs.LintProfiles(ps); len(fs) != 0 {
		t.Fatalf("fixture profile lints: %v", fs)
	}
	yaml := filepath.Join(root, "orgs", "example", "profiles", "growth-research", "profile.yaml")
	lint := func(body string) []packs.Finding {
		t.Helper()
		if err := os.WriteFile(yaml, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		ps, err := packs.LoadAll(root)
		if err != nil {
			t.Fatal(err)
		}
		return packs.LintProfiles(ps)
	}
	org := slices.IndexFunc(ps, func(p packs.Pack) bool { return p.Name == "org/example" })
	spec, agents, err := packs.LoadProfile(ps[org], "growth-research")
	if err != nil || spec.Model != "opus" || agents == "" {
		t.Fatalf("LoadProfile = %+v, %q, %v", spec, agents, err)
	}

	if fs := lint("skills: [open-pull-request, image-gen]\n"); len(fs) != 0 {
		t.Errorf("org skills: %v", fs)
	}
	for body, want := range map[string]string{
		"skills: [no-such]\n":                     `skill "no-such" is in none of`,
		"skills: [share-files]\neffort: huge\n":   `effort "huge"`,
		"skills: [share-files]\ntemperature: 1\n": "field temperature not found",
	} {
		fs := lint(body)
		if len(fs) != 1 || !strings.Contains(fs[0].Msg, want) {
			t.Errorf("%q: findings %v, want one containing %q", body, fs, want)
		}
	}
}

// A profiled vessel's copy of a pack holds what its profile grants and nothing else.
func TestCutKeepsOnlyWhatTheProfileGrants(t *testing.T) {
	tree := packs.Tree{
		"rules/rules.md":                           []byte("# Growth"),
		"settings.json":                            []byte("{}"),
		"skills/metrics-report/SKILL.md":           []byte("k"),
		"skills/metrics-report/run.sh":             []byte("r"),
		"skills/ad-spend/SKILL.md":                 []byte("a"),
		"profiles/growth-research/AGENTS.md":       []byte("brief"),
		"profiles/growth-research-other/AGENTS.md": []byte("other"),
		"profiles/growth-triage/AGENTS.md":         []byte("triage"),
		"mcp/gmail.yaml":                           []byte("g"),
		"mcp/slack.yaml":                           []byte("s"),
	}
	p := packs.Profile{Name: "growth-research", Pack: "org/example", Skills: []string{"metrics-report"}, MCP: []string{"gmail"}}
	got := slices.Sorted(maps.Keys(tree.Cut("org/example", p)))
	want := []string{"mcp/gmail.yaml", "profiles/growth-research/AGENTS.md", "skills/metrics-report/SKILL.md",
		"skills/metrics-report/run.sh"}
	if !slices.Equal(got, want) {
		t.Errorf("home pack cut = %v, want %v", got, want)
	}
	p.MCP = nil
	if got := slices.Sorted(maps.Keys(tree.Cut("user/riley", p))); len(got) != 0 {
		t.Errorf("a pack that is neither org nor home grants no skill, got %v", got)
	}
}
