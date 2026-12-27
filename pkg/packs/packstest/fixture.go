// Package packstest builds a packs root for tests: the repo's real platform pack plus a small org
// pack, since org packs live in the pack store, not in git.
package packstest

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/RapidataAI/poseidon-core/pkg/packs"
)

// Skills each fixture pack ships; tests assert on these names.
var (
	OrgSkills = []string{"image-gen", "metrics-report", "open-pull-request", "query-warehouse"}
)

// RepoPlatform is the repo's packs/platform directory.
func RepoPlatform() string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Join(filepath.Dir(file), "..", "..", "..", "packs", "platform")
}

// Root writes the fixture packs under a fresh temp dir and returns it.
func Root(t testing.TB) string {
	t.Helper()
	root := t.TempDir()
	if err := WriteRoot(root); err != nil {
		t.Fatal(err)
	}
	return root
}

// WriteRoot writes the fixture packs under root, for a TestMain without a testing.TB.
func WriteRoot(root string) error {
	platform, err := packs.ReadTree(RepoPlatform(), packs.MaxPackBytes)
	if err != nil {
		return err
	}
	files := map[string]string{
		"orgs/example/rules/example-api.md": "---\npaths:\n  - \"example-api/**\"\n---\n\n" +
			"# Comments in example-api\n",
		"orgs/example/skills/image-gen/scripts/run.sh": "#!/usr/bin/env bash\necho image\n",
		"orgs/example/profiles/growth-research/profile.yaml": "skills: [share-files, metrics-report]\n" +
			"model: opus\neffort: high\ndeny: [Bash]\n",
		"orgs/example/profiles/growth-research/AGENTS.md": "# Research a person\n",
		"orgs/example/mcp/sentry.yaml":                    "url: https://mcp.sentry.dev/mcp\n",
	}
	for p, b := range platform {
		files["platform/"+p] = string(b)
	}
	modules, err := packs.ReadTree(filepath.Join(RepoPlatform(), "..", packs.ModulesDir), packs.MaxPackBytes)
	if err != nil {
		return err
	}
	for p, b := range modules {
		files[packs.ModulesDir+"/"+p] = string(b)
	}
	for rel, def := range map[string]struct {
		rules  string
		skills []string
	}{
		"orgs/example": {"# Example\n\nOpen PRs with skills/open-pull-request/.\n", OrgSkills},
	} {
		files[rel+"/rules/rules.md"] = def.rules
		for _, s := range def.skills {
			files[rel+"/skills/"+s+"/SKILL.md"] = "---\nname: " + s + "\ndescription: Do " + s + ". Use for " + s +
				".\n---\n\nbody\n"
		}
	}
	for p, b := range files {
		full := filepath.Join(root, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(full, []byte(b), 0o644); err != nil {
			return err
		}
	}
	return nil
}
