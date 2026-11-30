package lintcheck

import (
	"go/ast"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// testingTypes are the testing package's types a test or a helper takes.
var testingTypes = map[string]bool{"T": true, "B": true, "F": true, "TB": true}

// testingParam is the name of a function's *testing.T, *testing.B,
// *testing.F or testing.TB parameter, and its place among the parameters;
// "" when it has none.
func testingParam(ft *ast.FuncType) (string, int) {
	i := 0
	for _, field := range ft.Params.List {
		typ := field.Type
		if star, ok := typ.(*ast.StarExpr); ok {
			typ = star.X
		}
		if sel, ok := typ.(*ast.SelectorExpr); ok {
			if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "testing" && testingTypes[sel.Sel.Name] && len(field.Names) > 0 {
				return field.Names[0].Name, i
			}
		}
		i += max(len(field.Names), 1)
	}
	return "", 0
}

// calls reports whether body calls one of methods on recv, outside the
// function literals that take a testing value of their own.
func calls(body *ast.BlockStmt, recv string, methods ...string) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		if lit, ok := n.(*ast.FuncLit); ok {
			if name, _ := testingParam(lit.Type); name != "" {
				return false
			}
		}
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
			if id, ok := sel.X.(*ast.Ident); ok && id.Name == recv {
				for _, m := range methods {
					found = found || sel.Sel.Name == m
				}
			}
		}
		return !found
	})
	return found
}

// callsDirectly reports whether body calls one of methods on recv itself,
// outside any function literal, which runs when and where it is called.
func callsDirectly(body *ast.BlockStmt, recv string, methods ...string) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		if _, ok := n.(*ast.FuncLit); ok {
			return false
		}
		if call, ok := n.(*ast.CallExpr); ok {
			if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
				if id, ok := sel.X.(*ast.Ident); ok && id.Name == recv {
					for _, m := range methods {
						found = found || sel.Sel.Name == m
					}
				}
			}
		}
		return !found
	})
	return found
}

// testFunc is a test's, a benchmark's, a fuzz target's or an example's
// name.
var testFunc = regexp.MustCompile(`^(Test|Benchmark|Fuzz|Example)`)

// TestHelpersCallHelper holds Style Decisions, "Test helpers": a helper
// that fails the test itself calls t.Helper, so the failure names the line
// that called it, and takes its *testing.T first, after a context if it
// has one. A failure in a function literal, as a handler's, is reported
// from where the literal runs, which t.Helper doesn't change.
func TestHelpersCallHelper(t *testing.T) {
	for _, f := range tests(t) {
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Body == nil || testFunc.MatchString(fn.Name.Name) {
				continue
			}
			name, i := testingParam(fn.Type)
			if name == "" || name == "_" {
				continue
			}
			if i > 1 || i == 1 && !isContext(fn.Type.Params.List[0].Type) {
				t.Errorf("%s: %s takes its %s as parameter %d; first, or after a context (Style Decisions, Test helpers)", where(fn.Name), fn.Name.Name, name, i+1)
			}
			if callsDirectly(fn.Body, name, "Fatal", "Fatalf", "FailNow", "Error", "Errorf", "Fail", "Skip", "Skipf", "SkipNow") && !callsDirectly(fn.Body, name, "Helper") {
				t.Errorf("%s: %s fails its test and never calls %s.Helper (Style Decisions, Test helpers)", where(fn.Name), fn.Name.Name, name)
			}
		}
	}
}

// TestNoGoroutineFailsTheTest holds Best Practices, "Don't call t.Fatal
// from separate goroutines": only the test's own goroutine may stop it.
func TestNoGoroutineFailsTheTest(t *testing.T) {
	for _, f := range tests(t) {
		ast.Inspect(f, func(n ast.Node) bool {
			var ft *ast.FuncType
			var body *ast.BlockStmt
			switch n := n.(type) {
			case *ast.FuncDecl:
				ft, body = n.Type, n.Body
			case *ast.FuncLit:
				ft, body = n.Type, n.Body
			default:
				return true
			}
			name, _ := testingParam(ft)
			if name == "" || body == nil {
				return true
			}
			ast.Inspect(body, func(n ast.Node) bool {
				g, ok := n.(*ast.GoStmt)
				if !ok {
					return true
				}
				if lit, ok := g.Call.Fun.(*ast.FuncLit); ok && calls(lit.Body, name, "Fatal", "Fatalf", "FailNow", "Skip", "Skipf", "SkipNow") {
					t.Errorf("%s: a goroutine stops the test through %s; report to the test's goroutine, or call %s.Error (Best Practices, Don't call t.Fatal from separate goroutines)", where(g), name, name)
				}
				return true
			})
			return true
		})
	}
}

// TestSubtestNamesHaveNoSlash holds Style Decisions, "Subtest names": a
// slash, which go test's -run reads as a level of subtest, has no place in
// one.
func TestSubtestNamesHaveNoSlash(t *testing.T) {
	for _, f := range tests(t) {
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) != 2 {
				return true
			}
			if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Run" {
				if lit, ok := call.Args[0].(*ast.BasicLit); ok {
					if s, err := strconv.Unquote(lit.Value); err == nil && strings.Contains(s, "/") {
						t.Errorf("%s: the subtest %q has a slash in its name (Style Decisions, Subtest names)", where(lit), s)
					}
				}
			}
			return true
		})
	}
}
