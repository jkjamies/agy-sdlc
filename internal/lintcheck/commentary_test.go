package lintcheck

import (
	"go/ast"
	"path/filepath"
	"strings"
	"testing"
)

// TestDocCommentsStartWithTheirName holds Style Decisions, "Doc comments":
// every top-level exported name has one, and a doc comment is a sentence
// that begins with the name, an article allowed first.
func TestDocCommentsStartWithTheirName(t *testing.T) {
	// A sentence that starts with the name: "ReadyForPR means", not
	// "ReadyForPR:", which labels it.
	check := func(name *ast.Ident, doc *ast.CommentGroup) {
		if doc == nil || !ast.IsExported(name.Name) {
			return
		}
		text := strings.TrimSpace(doc.Text())
		for _, article := range []string{"A ", "An ", "The "} {
			text = strings.TrimPrefix(text, article)
		}
		if after, ok := strings.CutPrefix(text, name.Name); !ok || (after != "" && after[0] != ' ' && after[0] != '\'' && after[0] != '(') {
			t.Errorf("%s: the doc comment of %s starts %q, not with a sentence of its name (Style Decisions, Doc comments)", where(name), name.Name, firstWords(text))
		}
	}
	present := func(name *ast.Ident, doc *ast.CommentGroup) {
		if doc == nil && ast.IsExported(name.Name) {
			t.Errorf("%s: %s has no doc comment (Style Decisions, Doc comments)", where(name), name.Name)
		}
	}
	for _, f := range sources(t) {
		for _, d := range f.Decls {
			switch d := d.(type) {
			case *ast.FuncDecl:
				check(d.Name, d.Doc)
				if d.Recv == nil {
					present(d.Name, d.Doc)
				}
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					switch s := spec.(type) {
					case *ast.TypeSpec:
						doc := d.Doc
						if s.Doc != nil || len(d.Specs) > 1 {
							doc = s.Doc
						}
						check(s.Name, doc)
						present(s.Name, doc)
					case *ast.ValueSpec:
						// A group's comment speaks for the group, not each name.
						if s.Doc != nil {
							check(s.Names[0], s.Doc)
						} else if len(d.Specs) == 1 && len(s.Names) == 1 {
							check(s.Names[0], d.Doc)
						}
						for _, id := range s.Names {
							if s.Doc == nil && s.Comment == nil {
								present(id, d.Doc)
							}
						}
					}
				}
			}
		}
	}
}

func firstWords(s string) string {
	if len(s) > 40 {
		return s[:40] + "…"
	}
	return s
}

// TestEveryPackageHasOnePackageComment holds Style Decisions, "Package
// comments": one file of each package has the package's comment, right
// above its package clause, beginning "Package name", or for a program, a
// main package, naming the binary, as "Command agy-worker" does.
func TestEveryPackageHasOnePackageComment(t *testing.T) {
	type pkg struct {
		name      string
		docs      []*ast.File
		firstPath string // the first of its files, by path, to name it by
		first     *ast.File
	}
	pkgs := map[string]*pkg{} // directory → its package
	for path, f := range sources(t) {
		dir := filepath.Dir(path)
		p := pkgs[dir]
		if p == nil {
			p = &pkg{name: f.Name.Name}
			pkgs[dir] = p
		}
		if p.first == nil || path < p.firstPath {
			p.firstPath, p.first = path, f
		}
		if f.Doc != nil {
			p.docs = append(p.docs, f)
		}
	}
	for dir, p := range pkgs {
		if len(p.docs) != 1 {
			t.Errorf("%s: package %s has %d package comments; one, in one of its files (Style Decisions, Package comments)", where(p.first.Name), p.name, len(p.docs))
			continue
		}
		text := p.docs[0].Doc.Text()
		sentence, _, _ := strings.Cut(text, ".")
		switch {
		case p.name == "main" && !strings.Contains(sentence, filepath.Base(dir)):
			t.Errorf("%s: the package comment of %s starts %q, and doesn't name the binary (Style Decisions, Package comments)", where(p.docs[0].Name), dir, firstWords(text))
		case p.name != "main" && !strings.HasPrefix(text, "Package "+p.name+" "):
			t.Errorf("%s: the package comment of %s starts %q, not \"Package %s\" (Style Decisions, Package comments)", where(p.docs[0].Name), p.name, firstWords(text), p.name)
		}
	}
}

// TestNoNakedReturnInALongFunction holds Style Decisions, "Named result
// parameters": a naked return is for a small function alone, where its
// results are in sight. Small is the module's: no more than 25 lines.
func TestNoNakedReturnInALongFunction(t *testing.T) {
	const long = 25
	for _, f := range sources(t) {
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Body == nil || fn.Type.Results == nil || len(fn.Type.Results.List) == 0 || len(fn.Type.Results.List[0].Names) == 0 {
				continue
			}
			lines := fset.Position(fn.Body.Rbrace).Line - fset.Position(fn.Body.Lbrace).Line
			if lines <= long {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				if _, ok := n.(*ast.FuncLit); ok {
					return false
				}
				if r, ok := n.(*ast.ReturnStmt); ok && len(r.Results) == 0 {
					t.Errorf("%s: %s, of %d lines, returns its results bare (Style Decisions, Named result parameters)", where(r), fn.Name.Name, lines)
				}
				return true
			})
		}
	}
}
