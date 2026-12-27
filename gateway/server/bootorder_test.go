package server

import (
	"go/ast"
	"go/parser"
	"go/token"
	"testing"
)

// mainCalls walks Run and any same-file helper it invokes, returning the call-order
// sequence index of the first call to each pkg.Fun (or Fun), matching the last two
// selector parts so field receivers like inf.modules.Provision match modules.Provision.
func mainCalls(t *testing.T) map[string]int {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "server.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	funcs := map[string]*ast.FuncDecl{}
	for _, d := range f.Decls {
		if fn, ok := d.(*ast.FuncDecl); ok && fn.Recv == nil && fn.Body != nil {
			funcs[fn.Name.Name] = fn
		}
	}
	order := map[string]int{}
	seq := 0
	var walk func(name string, stack map[string]bool)
	walk = func(fnName string, stack map[string]bool) {
		fn, ok := funcs[fnName]
		if !ok || stack[fnName] {
			return
		}
		stack[fnName] = true
		defer delete(stack, fnName)
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			name := callName(call.Fun)
			if name != "" {
				seq++
				if _, seen := order[name]; !seen {
					order[name] = seq
				}
				if _, helper := funcs[name]; helper {
					walk(name, stack)
				}
			}
			return true
		})
	}
	walk("Run", map[string]bool{})
	return order
}

func callName(expr ast.Expr) string {
	switch fn := expr.(type) {
	case *ast.Ident:
		return fn.Name
	case *ast.SelectorExpr:
		switch x := fn.X.(type) {
		case *ast.Ident:
			return x.Name + "." + fn.Sel.Name
		case *ast.SelectorExpr:
			return x.Sel.Name + "." + fn.Sel.Name
		}
	}
	return ""
}

// Modules provision after every core service a module may call is built, and before
// any worker runs or a route is mounted or served.
func TestModulesProvisionAfterCoreAndBeforeServing(t *testing.T) {
	calls := mainCalls(t)
	provision, ok := calls["modules.Provision"]
	if !ok {
		t.Fatal("Run no longer calls modules.Provision")
	}
	for _, before := range []string{"modules.Migrate", "db.Open", "chatstore.New", "productitems.New",
		"usercreds.NewStore", "packs.NewStore", "web.NewHandler", "spawn.New", "subscribeCoreVCS"} {
		if idx, ok := calls[before]; !ok || idx > provision {
			t.Errorf("%s (seq %d) must run before modules.Provision (seq %d)", before, idx, provision)
		}
	}
	for _, after := range []string{"startBackgroundWorkers", "modules.Mount", "modules.StartWorkers", "srv.ListenAndServe"} {
		if idx, ok := calls[after]; !ok || idx < provision {
			t.Errorf("%s (seq %d) must run after modules.Provision (seq %d)", after, idx, provision)
		}
	}
}
