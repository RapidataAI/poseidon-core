package server

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// Core serves no runner route: /runner/* is the write-runs module's, behind core's runner
// token alone (the module's runner_routes_test.go), never behind a core middleware here.
func TestCoreServesNoRunnerRoute(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		parsed, err := parser.ParseFile(token.NewFileSet(), f, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(parsed, func(n ast.Node) bool {
			if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == token.STRING {
				if p, _ := strconv.Unquote(lit.Value); p == "/runner" || strings.HasPrefix(p, "/runner/") {
					t.Errorf("%s names %s; the runner surface is the write-runs module's", f, p)
				}
			}
			return true
		})
	}
}

// Every gateway path that builds a Vessel goes through the create hooks.
func TestVesselCreationRunsTheCreateHooks(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	err = filepath.WalkDir(filepath.Join(root, "gateway"), func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		parsed, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			return err
		}
		ast.Inspect(parsed, func(n ast.Node) bool {
			if sel, ok := n.(*ast.SelectorExpr); ok {
				x, _ := sel.X.(*ast.Ident)
				if x != nil && x.Name == "vesselspec" && sel.Sel.Name == "New" &&
					!strings.HasPrefix(rel, "gateway/internal/vesselhooks/") {
					t.Errorf("%s builds a Vessel with vesselspec.New; use the create hooks' New", rel)
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile("server.go")
	if err != nil {
		t.Fatal(err)
	}
	main := strings.Join(strings.Fields(string(raw)), " ")
	if strings.Count(main, "CreateHooks: vesselHooks") < 2 {
		t.Error("server.go no longer wires CreateHooks: vesselHooks on both router and webHandler")
	}
	for _, wire := range []string{"Vessels: vesselHooks", "vesselHooks.Seal()"} {
		if !strings.Contains(main, wire) {
			t.Errorf("server.go no longer wires %q", wire)
		}
	}
}
