package lintcheck

import (
	"go/ast"
	"go/token"
	"regexp"
	"testing"
)

// line is the line a position is on.
func line(p token.Pos) int { return fset.Position(p).Line }

// TestSignaturesKeepToOneLine holds Style Decisions, "Function
// formatting": a function's or method's signature stays on one line, which
// a long one doesn't break.
func TestSignaturesKeepToOneLine(t *testing.T) {
	for _, f := range everything(t) {
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok {
				continue
			}
			end := fn.Type.End()
			if fn.Body != nil {
				end = fn.Body.Lbrace
			}
			if line(fn.Type.Func) != line(end) {
				t.Errorf("%s: %s's signature spans lines %d to %d; one line (Style Decisions, Function formatting)", where(fn.Name), fn.Name.Name, line(fn.Type.Func), line(end))
			}
		}
	}
}

// TestConditionsKeepToOneLine holds Style Decisions, "Conditionals and
// loops": an if, a switch and a case stay on one line each, which a long
// condition doesn't break.
func TestConditionsKeepToOneLine(t *testing.T) {
	for _, f := range everything(t) {
		ast.Inspect(f, func(n ast.Node) bool {
			var from, to token.Pos
			what := ""
			switch n := n.(type) {
			case *ast.IfStmt:
				from, to, what = n.If, n.Body.Lbrace, "an if"
			case *ast.SwitchStmt:
				from, to, what = n.Switch, n.Body.Lbrace, "a switch"
			case *ast.TypeSwitchStmt:
				from, to, what = n.Switch, n.Body.Lbrace, "a switch"
			case *ast.CaseClause:
				from, to, what = n.Case, n.Colon, "a case"
			default:
				return true
			}
			if line(from) != line(to) {
				t.Errorf("%s: %s spans lines %d to %d; one line (Style Decisions, Conditionals and loops)", where(n), what, line(from), line(to))
			}
			return true
		})
	}
}

// TestNoBreakEndsASwitchCase holds Style Decisions, "switch and break": a
// case ends of itself, so a break without a label at its end is redundant.
func TestNoBreakEndsASwitchCase(t *testing.T) {
	for _, f := range everything(t) {
		ast.Inspect(f, func(n ast.Node) bool {
			var body *ast.BlockStmt
			switch n := n.(type) {
			case *ast.SwitchStmt:
				body = n.Body
			case *ast.TypeSwitchStmt:
				body = n.Body
			default:
				return true
			}
			for _, c := range body.List {
				list := c.(*ast.CaseClause).Body
				if len(list) == 0 {
					continue
				}
				if b, ok := list[len(list)-1].(*ast.BranchStmt); ok && b.Tok == token.BREAK && b.Label == nil {
					t.Errorf("%s: a break ends a case, which ends of itself (Style Decisions, switch and break)", where(b))
				}
			}
			return true
		})
	}
}

// TestAnyForTheEmptyInterface holds Style Decisions, "Use any": the empty
// interface is written any.
func TestAnyForTheEmptyInterface(t *testing.T) {
	for _, f := range everything(t) {
		ast.Inspect(f, func(n ast.Node) bool {
			if it, ok := n.(*ast.InterfaceType); ok && (it.Methods == nil || len(it.Methods.List) == 0) {
				t.Errorf("%s: interface{}; write any (Style Decisions, Use any)", where(it))
			}
			return true
		})
	}
}

// TestMustIsForStartup holds Style Decisions, "Must functions": a MustXxx,
// which stops the program when it fails, is called as the program starts,
// in a package-level variable's value, init or main, never where an error
// could be handled.
func TestMustIsForStartup(t *testing.T) {
	must := regexp.MustCompile(`^[Mm]ust[A-Z]?`)
	for _, f := range sources(t) {
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Body == nil || fn.Recv == nil && (fn.Name.Name == "init" || fn.Name.Name == "main") {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				var name string
				switch fun := call.Fun.(type) {
				case *ast.Ident:
					name = fun.Name
				case *ast.SelectorExpr:
					name = fun.Sel.Name
				}
				if must.MatchString(name) {
					t.Errorf("%s: %s calls %s, which stops the program; handle the error, or call it as the program starts (Style Decisions, Must functions)", where(call), fn.Name.Name, name)
				}
				return true
			})
		}
	}
}

// TestNewVariablesAreDeclaredShort holds Best Practices, "Initialization":
// a new variable given a value other than its zero is declared with :=,
// not var, unless var names a type the value wouldn't have of itself.
func TestNewVariablesAreDeclaredShort(t *testing.T) {
	for _, f := range everything(t) {
		ast.Inspect(f, func(n ast.Node) bool {
			ds, ok := n.(*ast.DeclStmt)
			if !ok {
				return true
			}
			if g, ok := ds.Decl.(*ast.GenDecl); ok && g.Tok == token.VAR {
				for _, spec := range g.Specs {
					if vs := spec.(*ast.ValueSpec); vs.Type == nil && len(vs.Values) > 0 {
						t.Errorf("%s: var %s = …; declare it with := (Best Practices, Initialization)", where(vs), vs.Names[0].Name)
					}
				}
			}
			return true
		})
	}
}
