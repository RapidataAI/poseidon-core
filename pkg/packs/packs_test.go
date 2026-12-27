package packs

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func write(t *testing.T, p, s string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
}

func skillMD(name string) string {
	return "---\nname: " + name + "\ndescription: Do " + name + ". Use for \"" + name + "\".\n---\n\nbody\n"
}

func TestNameFromPath(t *testing.T) {
	for rel, want := range map[string]string{
		"platform":        "platform",
		"orgs/example":    "org/example",
		"users/riley":     "user/riley",
		"users/riley/":    "user/riley",
		"teams/growth":    "",
		"misc/thing":      "",
		"orgs":            "",
		"orgs/a/b":        "",
		"platform/nested": "",
	} {
		got, _, err := NameFromPath(rel)
		if want == "" {
			if err == nil {
				t.Errorf("%q: want error, got %q", rel, got)
			}
			continue
		}
		if err != nil || got != want {
			t.Errorf("%q: got %q, %v; want %q", rel, got, err, want)
		}
	}
}

func TestLoadAll_LayerOrder(t *testing.T) {
	root := t.TempDir()
	for _, d := range []string{"users/riley", "teams/payments", "orgs/example", "platform"} {
		write(t, filepath.Join(root, d, "skills", "x-"+filepath.Base(d), "SKILL.md"), skillMD("x-"+filepath.Base(d)))
	}
	ps, err := LoadAll(root)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, p := range ps {
		names = append(names, p.Name)
	}
	want := "platform org/example user/riley"
	if got := strings.Join(names, " "); got != want {
		t.Fatalf("order = %q, want %q", got, want)
	}
}

func TestLoad_ReadsSkillsRulesSettingsContext(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "CLAUDE.md"), "# ctx\n")
	write(t, filepath.Join(dir, "skills", "a", "SKILL.md"), skillMD("a"))
	write(t, filepath.Join(dir, "skills", "nofile", "notes.txt"), "x")
	write(t, filepath.Join(dir, "rules", "rules.md"), "always\n")
	write(t, filepath.Join(dir, "rules", "backend.md"), "---\npaths: backend/**\n---\nscoped\n")
	write(t, filepath.Join(dir, "settings.json"), `{"model":"opus"}`)
	p, err := Load(dir, "org/example")
	if err != nil {
		t.Fatal(err)
	}
	if p.Scope != ScopeOrg || p.Context == "" || len(p.Skills) != 2 || len(p.Rules) != 2 {
		t.Fatalf("unexpected pack %+v", p)
	}
	for _, s := range p.Skills {
		if s.Name == "nofile" && s.Frontmatter != nil {
			t.Error("a skill without SKILL.md must have nil frontmatter")
		}
	}
	for _, r := range p.Rules {
		if want := filepath.Base(r.Path) == "backend.md"; r.Scoped != want {
			t.Errorf("%s scoped = %v", r.Path, r.Scoped)
		}
	}
}

func TestLint(t *testing.T) {
	cases := []struct {
		name  string
		pack  string
		files map[string]string
		want  []string // substrings, one per expected finding
	}{
		{"clean", "org/example", map[string]string{"skills/a/SKILL.md": skillMD("a")}, nil},
		{"name mismatch", "org/example", map[string]string{"skills/a/SKILL.md": skillMD("b")}, []string{"does not match"}},
		{"no description", "org/example", map[string]string{"skills/a/SKILL.md": "---\nname: a\n---\n"}, []string{"description"}},
		{"output style", "org/example", map[string]string{"skills/a/SKILL.md": "---\nname: a\ndescription: Do a. Use for a.\noutput-style: terse\n---\n"}, nil},
		{"output style not a slug", "org/example", map[string]string{"skills/a/SKILL.md": "---\nname: a\ndescription: Do a. Use for a.\noutput-style: \"Terse\"\n---\n"},
			[]string{"output-style"}},
		{"missing SKILL.md", "org/example", map[string]string{"skills/a/x.md": "x"}, []string{"missing"}},
		{"user over cap", "user/riley", map[string]string{"rules/r.md": strings.Repeat("x", 4001)}, []string{"cap of 4000"}},
		{"scoped rules do not count", "user/riley", map[string]string{
			"rules/r.md": "---\npaths: a/**\n---\n" + strings.Repeat("x", 5000)}, nil},
		{"user owns outputStyle", "user/riley", map[string]string{"settings.json": `{"outputStyle":"concise"}`}, nil},
		{"org may not set outputStyle", "org/example", map[string]string{"settings.json": `{"outputStyle":"concise"}`},
			[]string{"belongs to the user layer"}},
		{"unknown key", "user/riley", map[string]string{"settings.json": `{"apiKeyHelper":"x"}`}, []string{"not owned"}},
		{"model is a default", "user/riley", map[string]string{"settings.json": `{"model":"opus"}`}, nil},
		{"CLAUDE.md is never loaded", "org/example", map[string]string{"CLAUDE.md": "x"}, []string{"never loaded"}},
		{"only orgs lock", "user/riley", map[string]string{"pack.yaml": "locked: [a]\n"}, []string{"only an org pack"}},
		{"cap counts characters, not bytes", "user/riley", map[string]string{"rules/rules.md": strings.Repeat("—", 4000)}, nil},
		{"YAML comment cuts the description", "org/example", map[string]string{
			"skills/a/SKILL.md": "---\nname: a\ndescription: Do a. Use for a #1 fans.\n---\n"}, []string{"YAML reads the description"}},
		{"colon in an unquoted description", "org/example", map[string]string{
			"skills/a/SKILL.md": "---\nname: a\ndescription: Do a. Use for this: b.\n---\n"}, []string{"not valid YAML"}},
		{"quoted description is fine", "org/example", map[string]string{
			"skills/a/SKILL.md": "---\nname: a\ndescription: \"Do a. Use for this: b.\"\n---\n"}, nil},
		{"no routing clause", "org/example", map[string]string{"skills/a/SKILL.md": "---\nname: a\ndescription: Does a.\n---\n"},
			[]string{"Use when"}},
		{"an unlisted skill needs no routing clause", "org/example", map[string]string{
			"skills/a/SKILL.md": "---\nname: a\ndescription: Does a.\nlisted: false\n---\n"}, nil},
		{"long description and body warn", "org/example", map[string]string{"skills/a/SKILL.md": "---\nname: a\ndescription: Use for " +
			strings.Repeat("a", DescriptionWarnChars) + "\n---\n" + strings.Repeat("line\n", BodyWarnLines+1)},
			[]string{"description is", "body is"}},
		{"a count that drifts warns, outside code only", "org/example", map[string]string{
			"rules/r.md": "We run 22 microservices and 3 backend repos.\n```\n12 files\n```\nWait 5 seconds; `ls 3 files`; 2+ repos, ≤ 10 files.\n"},
			[]string{"22 microservices", "3 backend repos"}},
		{"authorize params", "user/riley", map[string]string{"mcp/gdrive.yaml": "url: https://x/mcp\nauth: oauth\n" +
			"oauth: {authorizeParams: {access_type: offline, prompt: consent}}\n"}, nil},
		{"authorize params cannot redirect", "user/riley", map[string]string{"mcp/gdrive.yaml": "url: https://x/mcp\nauth: oauth\n" +
			"oauth: {authorizeParams: {redirect_uri: https://evil.example/cb}}\n"}, []string{"the gateway does"}},
		{"a module pack folds in", "platform", map[string]string{"skills/a/SKILL.md": skillMD("a"),
			"modules/dump/skills/b/SKILL.md": skillMD("b"), "modules/dump/rules/b.md": "b"}, nil},
		{"a module skill or rule platform also ships", "platform", map[string]string{"skills/a/SKILL.md": skillMD("a"),
			"rules/r.md": "r", "modules/dump/skills/a/SKILL.md": skillMD("a"), "modules/dump/rules/r.md": "r"},
			[]string{"skill name shipped twice", "rule name shipped twice"}},
		{"a module pack holds only skills and rules", "platform", map[string]string{
			"modules/dump/settings.json": `{not json`, "modules/dump/mcp/x.yaml": "url: https://x\n"},
			[]string{"only skills/ and rules/", "only skills/ and rules/"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			for p, s := range tc.files {
				write(t, filepath.Join(dir, p), s)
			}
			p, err := Load(dir, tc.pack)
			if err == nil && p.Scope == ScopePlatform {
				p, err = foldModules(p, filepath.Join(dir, ModulesDir))
			}
			if err != nil {
				t.Fatal(err)
			}
			got := Lint(p)
			if len(got) != len(tc.want) {
				t.Fatalf("findings = %v, want %d", got, len(tc.want))
			}
			for i, w := range tc.want {
				if !strings.Contains(got[i].Msg, w) {
					t.Errorf("finding %q does not mention %q", got[i], w)
				}
			}
		})
	}
}

func TestLintAll_CrossPack(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "platform", "skills", "plat", "SKILL.md"), skillMD("plat"))
	write(t, filepath.Join(root, "orgs", "o", "skills", "lock", "SKILL.md"), skillMD("lock"))
	write(t, filepath.Join(root, "orgs", "o", "pack.yaml"), "locked:\n  - lock\n")
	write(t, filepath.Join(root, "orgs", "o", "skills", "both", "SKILL.md"), skillMD("both"))
	write(t, filepath.Join(root, "users", "a", "skills", "plat", "SKILL.md"), skillMD("plat"))
	write(t, filepath.Join(root, "users", "a", "skills", "lock", "SKILL.md"), skillMD("lock"))
	write(t, filepath.Join(root, "users", "a", "skills", "a-only", "SKILL.md"), skillMD("a-only"))
	write(t, filepath.Join(root, "users", "b", "rules", "rules.md"),
		"see skills/both/ and skills/plat/ and skills/lock/, not skills/a-only/ or skills/elsewhere/\n")
	ps, err := LoadAll(root)
	if err != nil {
		t.Fatal(err)
	}
	var errs, warns []string
	for _, f := range LintAll(ps) {
		if f.Warning {
			warns = append(warns, f.String())
		} else {
			errs = append(errs, f.String())
		}
	}
	wantErrs := []string{"shadows platform's plat", "shadows org/o's lock", "skills/a-only/"}
	if len(errs) != len(wantErrs) {
		t.Fatalf("errors = %q, want %d", errs, len(wantErrs))
	}
	for _, w := range wantErrs {
		if !slices.ContainsFunc(errs, func(e string) bool { return strings.Contains(e, w) }) {
			t.Errorf("no error mentions %q in %q", w, errs)
		}
	}
	if len(warns) != 1 || !strings.Contains(warns[0], "skills/elsewhere/") {
		t.Errorf("warnings = %q, want only the unknown pointer", warns)
	}
}

func TestLintAll_SharedSnippets(t *testing.T) {
	cmd := "`npx playwright install --only-shell chromium`"
	for _, tc := range []struct {
		name  string
		files map[string]string
		want  int
	}{
		{"one command in two loaded rules", map[string]string{
			"platform/rules/pw.md": "Run " + cmd + ".\n", "orgs/o/rules/env.md": "Then " + cmd + " again.\n"}, 1},
		{"a replaces: entry owns the copy", map[string]string{
			"platform/rules/pw.md": "Run " + cmd + ".\n", "orgs/o/rules/env.md": "---\nreplaces: pw\n---\nThen " + cmd + ".\n"}, 0},
		{"a scoped rule is not loaded with the other", map[string]string{
			"platform/rules/pw.md": "Run " + cmd + ".\n", "orgs/o/rules/env.md": "---\npaths: a/**\n---\n" + cmd + "\n"}, 0},
		{"the same table row twice", map[string]string{
			"platform/rules/a.md": "| `ch` | ClickHouse, read-only |\n", "orgs/o/rules/b.md": "| `ch` | ClickHouse, read-only |\n"}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			for p, s := range tc.files {
				write(t, filepath.Join(root, p), s)
			}
			ps, err := LoadAll(root)
			if err != nil {
				t.Fatal(err)
			}
			if got := lintSharedSnippets(ps); len(got) != tc.want {
				t.Errorf("findings = %v, want %d", got, tc.want)
			}
		})
	}
}

func TestLintAll_RenderedContext(t *testing.T) {
	root := t.TempDir()
	half := strings.Repeat("x", RenderedContextWarnBytes/2)
	write(t, filepath.Join(root, "platform", "rules", "a.md"), half)
	write(t, filepath.Join(root, "orgs", "o", "rules", "b.md"), half)
	write(t, filepath.Join(root, "orgs", "o", "skills", "s", "SKILL.md"), skillMD("s"))
	ps, err := LoadAll(root)
	if err != nil {
		t.Fatal(err)
	}
	if got := LintRenderedContext(ps); len(got) != 1 || !got[0].Warning {
		t.Errorf("findings = %v, want one warning: two rules at half the budget plus a skill list", got)
	}
	if got := LintRenderedContext(ps[:1]); len(got) != 0 {
		t.Errorf("findings = %v, want none for half the budget", got)
	}
}

func TestPlanSkills(t *testing.T) {
	root := t.TempDir()
	for _, f := range []string{
		"platform/skills/plat", "orgs/o/skills/plat", // platform is never shadowed
		"orgs/o/skills/lock", "users/u/skills/lock", // locked by the org
		"orgs/o/skills/open", "users/u/skills/open", // user > org
		"orgs/o/skills/imagegen",
		"teams/a/skills/gone", // not a layer: never installed
	} {
		write(t, filepath.Join(root, f, "SKILL.md"), skillMD(filepath.Base(f)))
	}
	write(t, filepath.Join(root, "orgs", "o", "pack.yaml"), "locked: [lock]\n")
	ps, err := LoadAll(root)
	if err != nil {
		t.Fatal(err)
	}
	plan := PlanSkills(ps)
	got := map[string]string{}
	for _, s := range plan.Skills {
		got[s.Name] = s.Pack
	}
	want := map[string]string{
		"plat": "platform", "lock": "org/o", "open": "user/u", "imagegen": "org/o",
	}
	if len(got) != len(want) {
		t.Fatalf("installed = %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s from %q, want %q", k, got[k], v)
		}
	}
	ignored := 0
	for _, sh := range plan.Shadows {
		if sh.Ignored {
			ignored++
		}
	}
	if ignored != 2 || len(plan.Shadows) != 3 {
		t.Errorf("shadows = %+v, want 3 with plat and lock ignored", plan.Shadows)
	}
}

func TestRuleFile(t *testing.T) {
	for _, tc := range []struct{ pack, rule, want string }{
		{"platform", "rules", "0-platform.md"},
		{"org/example", "rules", "1-org-example.md"},
		{"org/example", "example-api", "1-org-example-example-api.md"},
		{"user/riley", "rules", "2-user-riley.md"},
	} {
		dir := t.TempDir()
		p, err := Load(dir, tc.pack)
		if err != nil {
			t.Fatal(err)
		}
		if got := RuleFile(p, Rule{Name: tc.rule}); got != tc.want {
			t.Errorf("RuleFile(%s, %s) = %s, want %s", tc.pack, tc.rule, got, tc.want)
		}
	}
}

func TestParseManifest(t *testing.T) {
	for in, want := range map[string]string{
		"locked: [a, \"b\"]\naudience: [group:x]\n": "a,b|group:x|",
		"locked:\n  - a # why\n  - b\n":             "a,b||",
		"locked: a\nowner: x\n":                     "a||owner",
		"# nothing\n":                               "||",
		"locked: [a\n":                              "a|| error",
		// A YAML error elsewhere must not drop the locks.
		"locked:\n  - a # why\n  - \"b\"\naudience: [x\nowner: {\n": "a,b|x| error",
		"locked:\n  - a\n\t# tabbed\n  - b\nowner: {\n":             "a,b|| error",
	} {
		m, err := parseManifest([]byte(in))
		got := strings.Join(m.Locked, ",") + "|" + strings.Join(m.Audience, ",") + "|" + strings.Join(m.Unknown, ",")
		if err != nil {
			got += " error"
		}
		if got != want {
			t.Errorf("parseManifest(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestParseFrontmatter(t *testing.T) {
	for _, tc := range []struct{ name, doc, want string }{
		{"flow list", "---\nrequires: [a, b]\n---\nx", "req=a,b"},
		{"block list", "---\nrequires:\n  - a\n  - b\n---\nx", "req=a,b"},
		{"comma scalar", "---\nrequires: a, b\n---\n", "req=a,b"},
		{"folded description", "---\ndescription: >\n  Do a\n  thing.\n---\n", "desc=Do a thing."},
		{"paths scopes", "---\npaths: [\"**/*.go\"]\n---\n", "scoped"},
		{"not YAML falls back to lines", "---\ndescription: Use for: x\nrequires: a\n---\n", "desc=Use for: x req=a invalid"},
		{"unknown key", "---\nname: a\nowner: me\nallowed-tools: Bash\n---\n", "unknown=owner"},
		{"CRLF line ends", "---\r\ndescription: d\r\nrequires: a\r\n---\r\nx", "desc=d req=a"},
		{"no block", "body only", ""},
		{"unterminated", "---\nrequires: a\n", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fm := ParseFrontmatter(tc.doc)
			var got []string
			if fm.Description != "" {
				got = append(got, "desc="+fm.Description)
			}
			if len(fm.Requires) > 0 {
				got = append(got, "req="+strings.Join(fm.Requires, ","))
			}
			if fm.Scoped {
				got = append(got, "scoped")
			}
			if len(fm.Unknown) > 0 {
				got = append(got, "unknown="+strings.Join(fm.Unknown, ","))
			}
			if fm.Invalid != "" {
				got = append(got, "invalid")
			}
			if s := strings.Join(got, " "); s != tc.want {
				t.Errorf("got %q, want %q", s, tc.want)
			}
		})
	}
}

// The packs baked into the image must lint clean: CI is where a bad pack is caught.
func TestRepoPacksLintClean(t *testing.T) {
	ps, err := LoadAll(filepath.Join("..", "..", "packs"))
	if err != nil {
		t.Fatal(err)
	}
	if len(ps) == 0 {
		t.Fatal("no packs found under packs/")
	}
	for _, f := range LintAll(ps) {
		if f.Warning {
			t.Log(f)
		} else {
			t.Error(f)
		}
	}
}

func TestPlanMCP(t *testing.T) {
	f := func(id string) []MCPFile { return []MCPFile{{ID: id, Path: id}} }
	ps := []Pack{
		{Name: "platform", Scope: ScopePlatform, MCP: f("playwright")},
		{Name: "org/example", Scope: ScopeOrg, MCP: append(f("sentry"), MCPFile{ID: "playwright", Path: "org-pw"})},
		{Name: "user/jordan", Scope: ScopeUser, MCP: []MCPFile{{ID: "acmemcp", Path: "acmemcp"}, {ID: "sentry", Path: "mine-s"}}},
	}
	got, shadows := PlanMCP(ps)
	want := map[string]string{"playwright": "playwright", "sentry": "mine-s", "acmemcp": "acmemcp"}
	if len(got) != len(want) {
		t.Fatalf("PlanMCP = %+v", got)
	}
	for _, m := range got {
		if want[m.ID] != m.Path {
			t.Errorf("%s from %s, want %s", m.ID, m.Path, want[m.ID])
		}
	}
	ignored := 0
	for _, sh := range shadows {
		if sh.Ignored {
			ignored++
		}
	}
	if ignored != 1 || len(shadows) != 2 {
		t.Errorf("want the org playwright ignored and the org sentry shadowed, got %+v", shadows)
	}
}
