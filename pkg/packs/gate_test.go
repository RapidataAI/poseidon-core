package packs

import (
	"path/filepath"
	"regexp"
	"slices"
	"testing"
)

func TestGate(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "platform", "skills", "plain", "SKILL.md"), skillMD("plain"))
	write(t, filepath.Join(root, "modules", "dump", "skills", "dumpy", "SKILL.md"), skillMD("dumpy"))
	write(t, filepath.Join(root, "modules", "dump", "rules", "hand.md"), "hand back\n")
	write(t, filepath.Join(root, "platform", "rules", "rules.md"), "core\n")
	write(t, filepath.Join(root, "platform", "rules", "chat.md"), "---\nrequires: [example-chat]\n---\nchat\n")
	write(t, filepath.Join(root, "platform", "rules", "env.md"), "generic env\n")
	write(t, filepath.Join(root, "orgs", "acme", "rules", "env.md"), "---\nreplaces: env\npaths: \"**/*.go\"\n---\nacme env\n")
	write(t, filepath.Join(root, "orgs", "acme", "rules", "rules.md"), "---\nrequires: notes\nreplaces: [rules]\n---\nacme core\n")
	ps, err := LoadAll(root)
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name     string
		features []string
		skills   []string
		rules    []string // pack:name=body
	}{
		{"an older gateway gates nothing", nil, []string{"dumpy", "plain"},
			[]string{"platform:chat=chat\n", "platform:hand=hand back\n",
				"org/acme:env=---\npaths: \"**/*.go\"\n---\nacme env\n", "org/acme:rules=acme core\n"}},
		{"core only keeps the ungated and the org's replacement", []string{}, []string{"plain"},
			[]string{"platform:rules=core\n", "org/acme:env=---\npaths: \"**/*.go\"\n---\nacme env\n"}},
		{"a module on loads its pack and what requires it", []string{"dump", "example-chat", "notes"}, []string{"dumpy", "plain"},
			[]string{"platform:chat=chat\n", "platform:hand=hand back\n", "org/acme:env=---\npaths: \"**/*.go\"\n---\nacme env\n", "org/acme:rules=acme core\n"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var skills, rules []string
			for _, p := range Gate(ps, tc.features) {
				for _, s := range p.Skills {
					skills = append(skills, s.Name)
				}
				for _, r := range p.Rules {
					rules = append(rules, p.Name+":"+r.Name+"="+r.Body)
				}
			}
			slices.Sort(skills)
			slices.Sort(rules)
			want := slices.Sorted(slices.Values(tc.rules))
			if !slices.Equal(skills, tc.skills) || !slices.Equal(rules, want) {
				t.Errorf("skills %q rules %q, want %q %q", skills, rules, tc.skills, want)
			}
		})
	}
}

func loadedRules(ps []Pack) (bodies []string, skills []string) {
	for _, p := range ps {
		for _, r := range p.Rules {
			if !r.Scoped {
				bodies = append(bodies, r.Body)
			}
		}
		for _, s := range p.Skills {
			skills = append(skills, s.Name)
		}
	}
	slices.Sort(skills)
	return bodies, skills
}

// A deployment running no module and no Chat sees no Google Chat text.
func TestCoreOnlySessionIsGeneric(t *testing.T) {
	platform := repoPlatform(t)
	bodies, _ := loadedRules(Gate([]Pack{platform}, []string{}))
	specific := regexp.MustCompile(`(?i)google chat`)
	for _, b := range bodies {
		if m := specific.FindString(b); m != "" {
			t.Errorf("core rules mention %q:\n%s", m, b)
		}
	}
}

// repoPlatform is the repo's platform pack with every module pack folded in.
func repoPlatform(t *testing.T) Pack {
	t.Helper()
	ps, err := LoadAll(filepath.Join("..", "..", "packs"))
	if err != nil {
		t.Fatal(err)
	}
	return ps[0]
}

// Gate keys go as whole YAML nodes; every other key stays for the harness.
func TestStripGateKeys(t *testing.T) {
	for in, want := range map[string]string{
		"---\nrequires:\n  - a\n  - b\npaths: x\n---\nbody":            "---\npaths: x\n---\nbody",
		"---\nreplaces: [env]\nrequires: a, b\n---\n\nbody":            "body",
		"---\ndescription: >\n  long\nrequires: a\n---\nbody":          "---\ndescription: >\n  long\n---\nbody",
		"---\nrequires:\n  - a\n\n  - b\npaths: x\n---\nbody":          "---\npaths: x\n---\nbody",
		"---\nrequires:\n  - a\n  # why\n  - b\npaths: x\n---\nbody":   "---\npaths: x\n---\nbody",
		"---\nname: n\nrequires: [a]\n# paths below\npaths: x\n---\nb": "---\nname: n\n# paths below\npaths: x\n---\nb",
		"---\n{paths: [\"src/**\"], requires: browser}\n---\nb":        "---\n{paths: [\"src/**\"]}\n---\nb",
		"---\n{requires: browser, replaces: [env]}\n---\nb":            "b",
		"---\r\nrequires: a\r\npaths: x\r\n---\r\nbody":                "---\npaths: x\n---\nbody",
		"---\nrequires: a\r\npaths: x\r\n---\r\nbody":                  "---\npaths: x\n---\nbody",
		"no frontmatter": "no frontmatter",
	} {
		if got := stripGateKeys(in); got != want {
			t.Errorf("stripGateKeys(%q) = %q, want %q", in, got, want)
		}
	}
}
