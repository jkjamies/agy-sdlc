package lintcheck

import (
	"go/ast"
	"go/token"
	"strconv"
	"strings"
	"testing"
	"unicode"
)

// properNouns may start an error string capitalized: names, as the guide
// allows, that the module's errors begin with.
var properNouns = map[string]bool{
	"Jira": true, "GitHub": true, "App": true, "CodeRabbit": true, "Seatbelt": true, "Atlassian": true,
	"Chrome": true, "Gemini": true, "Ollama": true, "Go": true, "Antigravity": true, "Teams": true,
}

// errorText is the literal message an errors.New or fmt.Errorf call starts
// with, and whether the call is one.
func errorText(call *ast.CallExpr) (string, bool) {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || len(call.Args) == 0 {
		return "", false
	}
	pkg, ok := sel.X.(*ast.Ident)
	if !ok || !(pkg.Name == "errors" && sel.Sel.Name == "New" || pkg.Name == "fmt" && sel.Sel.Name == "Errorf") {
		return "", false
	}
	lit, ok := call.Args[0].(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", false
	}
	s, err := strconv.Unquote(lit.Value)
	return s, err == nil
}

// TestErrorStringsAreLowerCaseAndEndBare holds Style Decisions, "Error
// strings": not capitalized, unless they begin with a proper noun, an
// acronym or an exported name, and not ending in punctuation.
func TestErrorStringsAreLowerCaseAndEndBare(t *testing.T) {
	for _, f := range sources(t) {
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			s, ok := errorText(call)
			if !ok || s == "" {
				return true
			}
			if strings.ContainsAny(s[len(s)-1:], ".!?:;,\n") {
				t.Errorf("%s: the error %q ends in punctuation (Style Decisions, Error strings)", where(call), s)
			}
			word, _, _ := strings.Cut(s, " ")
			word = strings.TrimSuffix(word, "'s")
			r := []rune(word)
			if len(r) > 0 && unicode.IsUpper(r[0]) && !properNouns[word] && !acronymOrName(word) {
				t.Errorf("%s: the error %q starts capitalized (Style Decisions, Error strings)", where(call), s)
			}
			return true
		})
	}
}

// acronymOrName reports whether word is an acronym, all capitals, or a
// mixed-case name, such as an exported identifier, which may start an
// error string capitalized.
func acronymOrName(word string) bool {
	word = strings.TrimRight(word, "'s,.:;")
	upper, lowerThenUpper := true, false
	for i, r := range word {
		if unicode.IsLower(r) {
			upper = false
		}
		if i > 0 && unicode.IsUpper(r) {
			lowerThenUpper = true
		}
	}
	return upper || lowerThenUpper
}

// TestNoElseAfterAReturn holds Style Decisions, "Indent error flow": a
// branch that returns leaves the rest unindented, with no else.
func TestNoElseAfterAReturn(t *testing.T) {
	for _, f := range everything(t) {
		ast.Inspect(f, func(n ast.Node) bool {
			ifs, ok := n.(*ast.IfStmt)
			if !ok || ifs.Else == nil || len(ifs.Body.List) == 0 {
				return true
			}
			if _, ok := ifs.Body.List[len(ifs.Body.List)-1].(*ast.ReturnStmt); ok {
				if _, chained := ifs.Else.(*ast.IfStmt); !chained {
					t.Errorf("%s: an else after a branch that returns (Style Decisions, Indent error flow)", where(ifs.Else))
				}
			}
			return true
		})
	}
}

// sentinel reports whether e names an error value, as ErrNotExist,
// os.ErrNotExist and errSlow do, and err doesn't.
func sentinel(e ast.Expr) bool {
	var name string
	switch e := e.(type) {
	case *ast.Ident:
		name = e.Name
	case *ast.SelectorExpr:
		name = e.Sel.Name
	}
	return len(name) > 3 && (strings.HasPrefix(name, "Err") || strings.HasPrefix(name, "err")) && unicode.IsUpper(rune(name[3]))
}

// TestWrappedErrorsComeLast holds Best Practices, "Placement of %w in
// errors": an error wraps another at its end, as "...: %w", so its text
// reads as its chain does; but a sentinel error, a category, may come
// first, as "%w: ...".
func TestWrappedErrorsComeLast(t *testing.T) {
	for _, f := range sources(t) {
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			format, ok := errorText(call)
			if !ok || !strings.Contains(format, "%w") || strings.HasSuffix(format, "%w") {
				return true
			}
			if strings.HasPrefix(format, "%w") && len(call.Args) > 1 && sentinel(call.Args[1]) {
				return true
			}
			t.Errorf("%s: %q wraps its error before its end; put %%w last, or first for a sentinel error (Best Practices, Placement of %%w in errors)", where(call), format)
			return true
		})
	}
}

// TestOnlyMainPanics holds Style Decisions, "Don't panic": an error is
// returned, never panicked, and a library has nothing else to do with
// one. A main may stop its program, as Best Practices' "Program checks and
// panics" has it.
func TestOnlyMainPanics(t *testing.T) {
	for _, f := range sources(t) {
		if f.Name.Name == "main" {
			continue
		}
		ast.Inspect(f, func(n ast.Node) bool {
			if call, ok := n.(*ast.CallExpr); ok {
				if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "panic" {
					t.Errorf("%s: panic in a library; return the error (Style Decisions, Don't panic)", where(call))
				}
			}
			return true
		})
	}
}
