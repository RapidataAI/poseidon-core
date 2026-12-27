package writeruns

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// otherAuth names what authenticates some other caller; none may sit in front of /runner/*,
// whose only authority is the runner token core checks.
var otherAuth = []string{"Agent", "Dashboard", "CLI", "Webhook", "Identity", "ViewerFromContext", "WithViewer",
	"Middleware", "RequireAuth", "BearerOrCookie"}

// Every /runner route is registered in registerRunner (the manifest only declares the prefix), on
// h.Sidecar(h.Runners().Authenticate), with a runner.Handler method and nothing wrapped around it.
func TestRunnerRoutesAreWrappedOnlyByTheRunnerToken(t *testing.T) {
	found := map[string]bool{}
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		parsed, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			return err
		}
		for _, decl := range parsed.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok {
				continue
			}
			ast.Inspect(fn, func(n ast.Node) bool {
				lit, ok := n.(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					return true
				}
				p, _ := strconv.Unquote(lit.Value)
				if p == "/runner" && path == "module.go" && fn.Name.Name == "Manifest" {
					return true
				}
				if p == "/runner" || strings.HasPrefix(p, "/runner/") {
					found[p] = true
					if path != "module.go" || fn.Name.Name != "registerRunner" {
						t.Errorf("%s: %s is named in %s, not registerRunner", path, p, fn.Name.Name)
					}
				}
				return true
			})
			if fn.Name.Name == "registerRunner" {
				checkRegisterRunner(t, fn)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !found["/runner/claim"] || !found["/runner/report"] {
		t.Fatalf("found %v; the scan no longer matches how the runner routes are registered", found)
	}
}

func checkRegisterRunner(t *testing.T, fn *ast.FuncDecl) {
	t.Helper()
	sidecar := ""
	for _, stmt := range fn.Body.List {
		switch s := stmt.(type) {
		case *ast.AssignStmt:
			if len(s.Lhs) == 1 && len(s.Rhs) == 1 && render(s.Rhs[0]) == "h.Sidecar(h.Runners().Authenticate)" {
				sidecar = render(s.Lhs[0])
				continue
			}
			t.Errorf("registerRunner: unexpected statement %s", render(s.Rhs[0]))
		case *ast.ExprStmt:
			call, ok := s.X.(*ast.CallExpr)
			if !ok || sidecar == "" || render(call.Fun) != sidecar+".Handle" || len(call.Args) != 2 {
				t.Errorf("registerRunner: %s is not a Handle on the runner-token sidecar router", render(s.X))
				continue
			}
			h := render(call.Args[1])
			if !strings.HasPrefix(h, "http.HandlerFunc(rh.Handle") || strings.Count(h, "(") != 1 {
				t.Errorf("registerRunner: want http.HandlerFunc(rh.Handle…), nothing else; got %s", h)
			}
		default:
			t.Errorf("registerRunner: unexpected statement")
		}
	}
	if sidecar == "" {
		t.Error("registerRunner no longer serves on h.Sidecar(h.Runners().Authenticate)")
	}
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok {
			for _, bad := range otherAuth {
				if id.Name == bad {
					t.Errorf("registerRunner names %s, which authenticates some other caller", bad)
				}
			}
		}
		return true
	})
}

// render prints a small expression back as source.
func render(e ast.Expr) string {
	switch e := e.(type) {
	case *ast.Ident:
		return e.Name
	case *ast.SelectorExpr:
		return render(e.X) + "." + e.Sel.Name
	case *ast.CallExpr:
		args := make([]string, len(e.Args))
		for i, a := range e.Args {
			args[i] = render(a)
		}
		return render(e.Fun) + "(" + strings.Join(args, ", ") + ")"
	case *ast.BasicLit:
		return e.Value
	}
	return "?"
}
