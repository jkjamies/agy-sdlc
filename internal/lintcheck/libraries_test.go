package lintcheck

import (
	"go/ast"
	"go/token"
	"strings"
	"testing"
)

// isContext reports whether a parameter's type is context.Context.
func isContext(e ast.Expr) bool {
	sel, ok := e.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	pkg, ok := sel.X.(*ast.Ident)
	return ok && pkg.Name == "context" && sel.Sel.Name == "Context"
}

// TestAContextComesFirst holds Style Decisions, "Contexts": a function
// that takes a context.Context takes it as its first parameter.
func TestAContextComesFirst(t *testing.T) {
	for _, f := range everything(t) {
		ast.Inspect(f, func(n ast.Node) bool {
			var ft *ast.FuncType
			name := "a function literal"
			switch n := n.(type) {
			case *ast.FuncDecl:
				ft, name = n.Type, n.Name.Name
			case *ast.FuncLit:
				ft = n.Type
			default:
				return true
			}
			i := 0
			for _, field := range ft.Params.List {
				count := max(len(field.Names), 1)
				if isContext(field.Type) && i > 0 {
					t.Errorf("%s: %s takes its context.Context after %d other parameters; first (Style Decisions, Contexts)", where(field), name, i)
				}
				i += count
			}
			return true
		})
	}
}

// TestNoContextIsKeptInAStruct holds Style Decisions, "Contexts": a
// context is passed to each call that needs it, never kept in a struct.
func TestNoContextIsKeptInAStruct(t *testing.T) {
	for _, f := range sources(t) {
		ast.Inspect(f, func(n ast.Node) bool {
			if st, ok := n.(*ast.StructType); ok {
				for _, field := range st.Fields.List {
					if isContext(field.Type) {
						t.Errorf("%s: a struct keeps a context.Context; pass it to the calls that need it (Style Decisions, Contexts)", where(field))
					}
				}
			}
			return true
		})
	}
}

// TestFlagsAreForMains holds Style Decisions, "Flags": flags are defined in
// a main package alone; a library is configured through its own API.
func TestFlagsAreForMains(t *testing.T) {
	for _, f := range sources(t) {
		for _, imp := range f.Imports {
			if imp.Path.Value == `"flag"` && f.Name.Name != "main" {
				t.Errorf("%s: a library imports flag; take what it needs through its API (Style Decisions, Flags)", where(imp))
			}
		}
	}
}

// TestNoMathRand holds Style Decisions, "crypto/rand": randomness comes
// from crypto/rand. The guide forbids math/rand for keys, even throwaway
// ones; the module forbids it everywhere, as a prompt's fence and a key are
// alike easy to take for throwaway.
func TestNoMathRand(t *testing.T) {
	for _, f := range everything(t) {
		for _, imp := range f.Imports {
			if imp.Path.Value == `"math/rand"` || imp.Path.Value == `"math/rand/v2"` {
				t.Errorf("%s: imports %s; use crypto/rand (Style Decisions, crypto/rand)", where(imp), imp.Path.Value)
			}
		}
	}
}

// TestNoLibrarySwapsAPackageVariableInItsTests holds Best Practices,
// "Global state": a library keeps no package-level variable that its
// tests replace, which ties its tests to one another; what a test changes
// is a field of the value that uses it. A program's main may: the guide
// leaves a binary's state to it.
func TestNoLibrarySwapsAPackageVariableInItsTests(t *testing.T) {
	vars := map[string]map[string]bool{} // directory → its package-level variables
	for path, f := range sources(t) {
		if f.Name.Name == "main" {
			continue
		}
		dir := path[:strings.LastIndex(path, "/")+1]
		for _, d := range f.Decls {
			if g, ok := d.(*ast.GenDecl); ok && g.Tok == token.VAR {
				for _, spec := range g.Specs {
					for _, n := range spec.(*ast.ValueSpec).Names {
						if vars[dir] == nil {
							vars[dir] = map[string]bool{}
						}
						vars[dir][n.Name] = true
					}
				}
			}
		}
	}
	for path, f := range tests(t) {
		dir := path[:strings.LastIndex(path, "/")+1]
		ast.Inspect(f, func(n ast.Node) bool {
			if a, ok := n.(*ast.AssignStmt); ok && a.Tok == token.ASSIGN {
				for _, l := range a.Lhs {
					if id, ok := l.(*ast.Ident); ok && id.Name != "_" && vars[dir][id.Name] {
						t.Errorf("%s: replaces %s%s, a package-level variable; make it a field of the value that uses it (Best Practices, Global state)", where(id), dir, id.Name)
					}
				}
			}
			return true
		})
	}
}
