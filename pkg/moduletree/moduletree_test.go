package moduletree

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"testing"
)

func TestCodeownersMatchers(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	dir := "/gateway/modules/splits/"
	for pattern, want := range map[string]bool{
		"*": true, "*.go": true, "/gateway/": true, "gateway/": true, "/gateway/modules/*": true, "/gateway/**": true,
		"/gateway/modules/splits/": true, "modules": true, "/frontend/": false, "/gateway/modules/dump/": false,
		"/gateway/modules/splits/migrations/": false, "Makefile": false, "/docs/**": false,
	} {
		if got := reaches(pattern, dir); got != want {
			t.Errorf("reaches(%q) = %v, want %v", pattern, got, want)
		}
	}
	for pattern, want := range map[string]bool{
		"/gateway/modules/*/migrations/": true, "/gateway/modules/splits/migrations/": true, "migrations/": true,
		"/gateway/modules/splits/": false, "/gateway/": false, "/gateway/modules/dump/x/": false,
		"no-such-name": false, "/frontend/src/modules/splits/x": false,
	} {
		if got := inside(root, pattern, dir); got != want {
			t.Errorf("inside(%q) = %v, want %v", pattern, got, want)
		}
	}
}

func TestHooksOwnerProblem(t *testing.T) {
	const hooks = "/acme/modules/*/hooks.yaml"
	module := ownerLine{"/acme/modules/crm/", []string{"@ada", "@lead"}}
	line := func(owners ...string) ownerLine { return ownerLine{hooks, owners} }
	for _, tc := range []struct {
		name  string
		lines []ownerLine
		want  string // "" is fine
	}{
		{"below every module line, the platform owner alone", []ownerLine{module, line("@lead")}, ""},
		{"missing", []ownerLine{module}, "no " + hooks},
		{"above a module line", []ownerLine{line("@lead"), module}, "move " + hooks + " below"},
		{"taken back by a later unanchored-looking module glob", []ownerLine{module, line("@lead"), {"acme/modules/crm/*.yaml", []string{"@ada", "@lead"}}}, "takes hooks.yaml back"},
		{"taken back by a later parent", []ownerLine{module, line("@lead"), {"/acme/", []string{"@ada"}}}, "takes hooks.yaml back"},
		{"taken back by a later glob", []ownerLine{module, line("@lead"), {"*.yaml", []string{"@ada"}}}, "takes hooks.yaml back"},
		{"repeated later for the module owners", []ownerLine{module, line("@lead"), line("@ada")}, "want only the platform owner"},
		{"shared with a module owner", []ownerLine{module, line("@lead", "@ada")}, "want only the platform owner"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := hooksOwnerProblem(tc.lines, hooks, "@lead")
			if tc.want == "" && got != "" || tc.want != "" && !regexp.MustCompile(regexp.QuoteMeta(tc.want)).MatchString(got) {
				t.Errorf("hooksOwnerProblem() = %q, want %q", got, tc.want)
			}
		})
	}
}

// The post-cut shape, a deployment's own module beside core at a tag, is the row no in-repo tree runs.
func TestRelImport(t *testing.T) {
	const nested = coreModule + "/deploy"
	const extras = "github.com/acme/extras"
	for _, tc := range []struct {
		ip, own, ownDir string
		upstream        []string
		want            string
		ok              bool
	}{
		{coreModule + "/pkg/moduleapi", coreModule, ".", nil, "pkg/moduleapi", true},
		{coreModule + "/pkg/moduleapi", nested, "deploy", nil, "pkg/moduleapi", true},
		{nested + "/modules/x", nested, "deploy", nil, "deploy/modules/x", true},
		{"github.com/acme/deploy/modules/x", "github.com/acme/deploy", ".", nil, "modules/x", true},
		{coreModule + "/pkg/moduleapi", "github.com/acme/deploy", ".", nil, "pkg/moduleapi", true},
		{extras + "/modules/notes", nested, "deploy", []string{extras}, "modules/notes", true},
		{extras + "/pkg/notesapi", nested, "deploy", []string{extras}, "pkg/notesapi", true},
		{extras + "/modules/notes", nested, "deploy", nil, "", false},
		{"github.com/acme/deploy", "github.com/acme/deploy", "deploy", nil, "deploy", true},
		{"github.com/other/lib", nested, "deploy", []string{extras}, "", false},
	} {
		if got, ok := relImportRef(tc.ip, tc.own, tc.ownDir, tc.upstream); got.rel != tc.want || ok != tc.ok {
			t.Errorf("relImportRef(%q, %q, %v) = %q, %v; want %q, %v", tc.ip, tc.own, tc.upstream, got.rel, ok, tc.want, tc.ok)
		}
	}
}

func TestSQLTableScanners(t *testing.T) {
	coreSet := map[string]bool{"users": true, "chats": true}
	qualified := regexp.MustCompile(`(?i)(\breferences\s+)?(?:"public"|\bpublic)\."?(users|chats)"?(?:[^\w"]|$)`)
	for _, tc := range []struct {
		sql  string
		want []string
	}{
		{"SELECT * FROM demo.items AS users, demo.other", nil},
		{"CREATE INDEX users ON demo.items (id)", nil},
		{"SELECT * FROM users,chats", []string{"users", "chats"}},
		{"TRUNCATE TABLE users", []string{"users"}},
		{`CREATE TABLE items (owner uuid REFERENCES "public"."users"(id))`, nil},
		{`SELECT "public"."users".id FROM demo.items`, []string{"users"}},
	} {
		got := findCoreTableRefs(tc.sql, coreSet, qualified)
		if !slices.Equal(got, tc.want) {
			t.Errorf("findCoreTableRefs(%q) = %v, want %v", tc.sql, got, tc.want)
		}
	}
	schemas := map[string]string{"my_mod": "my-mod", "other_mod": "other-mod"}
	for _, tc := range []struct {
		sql  string
		want [][2]string
	}{
		{"SELECT * FROM my_mod.a, ONLY other_mod.b", [][2]string{{"other_mod", "b"}}},
		{"TRUNCATE TABLE other_mod.b", [][2]string{{"other_mod", "b"}}},
		{"CREATE TABLE IF NOT EXISTS other_mod.b (id int)", [][2]string{{"other_mod", "b"}}},
	} {
		got := findOtherSchemaRefs(tc.sql, "my_mod", schemas)
		if !slices.Equal(got, tc.want) {
			t.Errorf("findOtherSchemaRefs(%q) = %v, want %v", tc.sql, got, tc.want)
		}
	}
}

type errorRecorder struct {
	testing.TB
	errs []string
}

func (r *errorRecorder) Errorf(format string, args ...any) {
	r.errs = append(r.errs, fmt.Sprintf(format, args...))
}

func TestCheckMigrationStream(t *testing.T) {
	for _, tc := range []struct {
		name   string
		files  map[string]string
		wantOK bool
	}{
		{"up and down", map[string]string{"000001_a.up.sql": "", "000001_a.down.sql": "", "LATEST": "000001_a"}, true},
		{"down-only newest", map[string]string{"000001_a.up.sql": "", "000002_b.down.sql": "", "LATEST": "000002_b"}, false},
		{"down-only older", map[string]string{"000001_a.down.sql": "", "000002_b.up.sql": "", "LATEST": "000002_b"}, false},
		{"stale LATEST", map[string]string{"000001_a.up.sql": "", "000002_b.up.sql": "", "LATEST": "000001_a"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			for name, body := range tc.files {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			r := &errorRecorder{TB: t}
			checkMigrationStream(r, dir, dir)
			if ok := len(r.errs) == 0; ok != tc.wantOK {
				t.Fatalf("errors %q, want ok=%v", r.errs, tc.wantOK)
			}
		})
	}
}
