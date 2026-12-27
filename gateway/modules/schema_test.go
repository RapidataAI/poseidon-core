package modules_test

import (
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/RapidataAI/poseidon-core/pkg/moduletree"
)

// Needs POSEIDON_TEST_DATABASE_URL.
func TestModuleSchemas(t *testing.T) { moduletree.CheckDatabase(t, coreTree(t)) }

func TestCoreMigrationStream(t *testing.T) {
	root := repoRoot(t)
	dir := filepath.Join(root, "gateway", "internal", "db", "migrations")
	moduletree.CheckMigrationStream(t, root, dir)
	moduletree.CheckSingleTransactionMigrations(t, root, dir)
}

// The role's search_path lets core SQL read a module's table, which breaks with the module off;
// sqlc sees only core's query files, so raw SQL is checked here.
func TestCoreSQLNamesNoModuleTable(t *testing.T) {
	root := repoRoot(t)
	tables := moduleTables(t, root)
	listItem := `(?:only\s+)?"?\w+"?(?:\."?\w+"?)?(?:\s+(?:as\s+)?\w+)?\s*,\s*`
	names := regexp.MustCompile(`(?i)\b(?:from|join|using|into|update|table|truncate|references|copy|lock(?:\s+table)?|on)\s+(?:if\s+exists\s+)?(?:only\s+)?(?:` + listItem + `)*(?:"?\w+"?\.)?"?(` +
		strings.Join(tables, "|") + `)"?\b`)
	skip := map[string]bool{
		"gateway/modules": true, "gateway/internal/db/migrations": true, "frontend": true,
		"node_modules": true, ".git": true, "bin": true, "testdata": true, "dist": true,
	}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if _, err := os.Stat(filepath.Join(p, "go.mod")); skip[rel] || skip[d.Name()] || err == nil && p != root {
				return filepath.SkipDir
			}
			return nil
		}
		var texts []string
		switch {
		case strings.HasSuffix(rel, ".sql"):
			raw, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			texts = []string{regexp.MustCompile(`--[^\n]*`).ReplaceAllString(string(raw), "")}
		case strings.HasSuffix(rel, ".go") && !strings.HasSuffix(rel, "_test.go"):
			f, err := parser.ParseFile(token.NewFileSet(), p, nil, 0)
			if err != nil {
				return err
			}
			texts = moduletree.ExtractGoStringLiterals(f)
		}
		for _, text := range texts {
			if m := names.FindStringSubmatch(text); m != nil {
				t.Errorf("%s queries %s, a module's table: reach it through a moduleapi seam", rel, m[1])
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// moduleTables are the tables core's modules create in their own schemas.
func moduleTables(t *testing.T, root string) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(root, "gateway", "modules", "*", "migrations", "*.up.sql"))
	if err != nil {
		t.Fatal(err)
	}
	create := regexp.MustCompile(`(?i)\bcreate\s+table\s+(?:if\s+not\s+exists\s+)?"?\w+"?\."?(\w+)"?`)
	var out []string
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range create.FindAllStringSubmatch(string(raw), -1) {
			if !slices.Contains(out, m[1]) {
				out = append(out, m[1])
			}
		}
	}
	if len(out) == 0 {
		t.Fatal("found no module table in gateway/modules/*/migrations")
	}
	return out
}
