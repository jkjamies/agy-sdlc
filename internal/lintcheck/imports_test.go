package lintcheck

import (
	"go/ast"
	"go/token"
	"path"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// The kinds of import, in the order of their groups.
const (
	standardImport = iota
	otherImport
	sideEffectImport
)

var importKinds = []string{"the standard library's", "other packages'", "side effects'"}

// importKind is which group an import belongs in: the standard library's,
// whose paths' first elements have no dot; every other's; or, imported
// with _, for its side effects.
func importKind(imp *ast.ImportSpec) int {
	if imp.Name != nil && imp.Name.Name == "_" {
		return sideEffectImport
	}
	p, _ := strconv.Unquote(imp.Path.Value)
	if first, _, _ := strings.Cut(p, "/"); strings.Contains(first, ".") {
		return otherImport
	}
	return standardImport
}

// TestImportsAreGroupedStandardFirst holds Style Decisions, "Import
// grouping": the standard library's packages, then the others, then those
// imported for their side effects, each a group of its own.
func TestImportsAreGroupedStandardFirst(t *testing.T) {
	for _, f := range everything(t) {
		group, end := -1, 0 // the kind of the group so far, and its last line
		for _, d := range f.Decls {
			g, ok := d.(*ast.GenDecl)
			if !ok || g.Tok != token.IMPORT {
				continue
			}
			for i, spec := range g.Specs {
				imp := spec.(*ast.ImportSpec)
				start := imp.Pos()
				if imp.Doc != nil {
					start = imp.Doc.Pos()
				}
				kind := importKind(imp)
				// A blank line, or another import declaration, starts a group.
				if i == 0 || fset.Position(start).Line > end+1 {
					if kind <= group {
						t.Errorf("%s: a group of %s imports after one of %s; the standard library's first, then the others, then side effects', a group each (Style Decisions, Import grouping)", where(imp), importKinds[kind], importKinds[group])
					}
					group = max(group, kind)
				} else if kind != group {
					t.Errorf("%s: %s in a group of %s imports; a group each (Style Decisions, Import grouping)", where(imp), imp.Path.Value, importKinds[group])
				}
				end = fset.Position(imp.End()).Line
			}
		}
	}
}

// TestNoImportIsRenamedButForACollision holds Style Decisions, "Import
// renaming": a package is imported under its own name, unless another
// import in the file has that name too, or its path doesn't say it, as a
// major version's v2 doesn't.
func TestNoImportIsRenamedButForACollision(t *testing.T) {
	uninformative := regexp.MustCompile(`^v[0-9]+$|[^A-Za-z0-9_]`)
	for _, f := range everything(t) {
		names := map[string]int{} // each import's own name → how many have it
		for _, imp := range f.Imports {
			p, _ := strconv.Unquote(imp.Path.Value)
			names[path.Base(p)]++
		}
		for _, imp := range f.Imports {
			if imp.Name == nil || imp.Name.Name == "_" || imp.Name.Name == "." {
				continue
			}
			p, _ := strconv.Unquote(imp.Path.Value)
			if base := path.Base(p); names[base] < 2 && !uninformative.MatchString(base) {
				t.Errorf("%s: %s is renamed %s, with no other import of its name (Style Decisions, Import renaming)", where(imp), imp.Path.Value, imp.Name.Name)
			}
		}
	}
}

// TestBlankImportsAreForMainsAndTests holds Style Decisions, Import "blank":
// a package imported for its side effects is imported by a main package or
// a test, never a library, but embed, by a file that embeds.
func TestBlankImportsAreForMainsAndTests(t *testing.T) {
	for _, f := range sources(t) {
		if f.Name.Name == "main" {
			continue
		}
		embeds := false
		for _, c := range f.Comments {
			for _, l := range c.List {
				embeds = embeds || strings.HasPrefix(l.Text, "//go:embed ")
			}
		}
		for _, imp := range f.Imports {
			if imp.Name != nil && imp.Name.Name == "_" && !(imp.Path.Value == `"embed"` && embeds) {
				t.Errorf("%s: a library imports %s for its side effects; only a main package or a test may (Style Decisions, Import \"blank\")", where(imp), imp.Path.Value)
			}
		}
	}
}

// TestNoDotImports holds Style Decisions, Import "dot": never import a
// package's names into a file's own, which hides where they come from.
func TestNoDotImports(t *testing.T) {
	for _, f := range everything(t) {
		for _, imp := range f.Imports {
			if imp.Name != nil && imp.Name.Name == "." {
				t.Errorf("%s: imports %s with a dot (Style Decisions, Import \"dot\")", where(imp), imp.Path.Value)
			}
		}
	}
}
