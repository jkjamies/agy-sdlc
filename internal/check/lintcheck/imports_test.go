package lintcheck

import (
	"fmt"
	"go/ast"
	"go/parser"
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
	protoImport
	sideEffectImport
)

var importKinds = []string{"the standard library's", "other packages'", "Protocol Buffer packages'", "side effects'"}

// importKind is which group an import belongs in: a generated Protocol
// Buffer package's, named with pb at the end or with a path that ends in
// _proto; the standard library's, whose paths' first elements have no dot;
// every other's; or, imported with _, for its side effects.
func importKind(imp *ast.ImportSpec) int {
	if imp.Name != nil && imp.Name.Name == "_" {
		return sideEffectImport
	}
	p, _ := strconv.Unquote(imp.Path.Value)
	name := path.Base(p)
	if imp.Name != nil {
		name = imp.Name.Name
	}
	first, _, _ := strings.Cut(p, "/")
	switch {
	case strings.HasSuffix(name, "pb") || strings.HasSuffix(path.Base(p), "_proto"):
		return protoImport
	case strings.Contains(first, "."):
		return otherImport
	}
	return standardImport
}

// groupingProblems says where f's imports break Style Decisions, "Import
// grouping": the standard library's packages, then the others, then
// generated Protocol Buffer packages, which may sit among the others too,
// then those imported for their side effects, each a group of its own.
func groupingProblems(f *ast.File) []string {
	var problems []string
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
			switch starts := i == 0 || fset.Position(start).Line > end+1; {
			case starts && kind <= group:
				problems = append(problems, fmt.Sprintf("%s: a group of %s imports after one of %s; the standard library's first, then the others, then Protocol Buffer packages', then side effects', a group each (Style Decisions, Import grouping)",
					where(imp), importKinds[kind], importKinds[group]))
			case starts:
				group = kind
			case kind != group && (kind != protoImport || group != otherImport):
				problems = append(problems, fmt.Sprintf("%s: %s in a group of %s imports; a group each (Style Decisions, Import grouping)", where(imp), imp.Path.Value, importKinds[group]))
			}
			end = fset.Position(imp.End()).Line
		}
	}
	return problems
}

// TestImportsAreGroupedStandardFirst holds Style Decisions, "Import
// grouping", as groupingProblems reads it.
func TestImportsAreGroupedStandardFirst(t *testing.T) {
	for _, f := range everything(t) {
		for _, p := range groupingProblems(f) {
			t.Error(p)
		}
	}
}

// uninformative is a path's last element that doesn't say its package's
// name, as a major version's v2 doesn't.
var uninformative = regexp.MustCompile(`^v[0-9]+$|[^A-Za-z0-9_]`)

// needlessRename reports whether imp is renamed where Style Decisions,
// "Import renaming", doesn't call for it. names counts the file's imports
// by their paths' last elements. A rename is called for to tell two
// imports of one name apart, or a package whose path doesn't say its name;
// to give a generated Protocol Buffer package a name without underscores,
// with pb at the end; or, with pkg at the end, to keep a package's name
// clear of a local variable's, as urlpkg does for net/url.
func needlessRename(imp *ast.ImportSpec, names map[string]int) bool {
	if imp.Name == nil || imp.Name.Name == "_" || imp.Name.Name == "." {
		return false
	}
	p, _ := strconv.Unquote(imp.Path.Value)
	base, name := path.Base(p), imp.Name.Name
	switch {
	case names[base] > 1, uninformative.MatchString(base):
	case strings.Contains(base, "_") && strings.HasSuffix(name, "pb") && !strings.Contains(name, "_"):
	case name == base+"pkg":
	default:
		return true
	}
	return false
}

// importNames counts f's imports by their paths' last elements.
func importNames(f *ast.File) map[string]int {
	names := map[string]int{}
	for _, imp := range f.Imports {
		p, _ := strconv.Unquote(imp.Path.Value)
		names[path.Base(p)]++
	}
	return names
}

// TestNoImportIsRenamedButForACollision holds Style Decisions, "Import
// renaming", as needlessRename reads it.
func TestNoImportIsRenamedButForACollision(t *testing.T) {
	for _, f := range everything(t) {
		names := importNames(f)
		for _, imp := range f.Imports {
			if needlessRename(imp, names) {
				t.Errorf("%s: %s is renamed %s, with no other import of its name (Style Decisions, Import renaming)", where(imp), imp.Path.Value, imp.Name.Name)
			}
		}
	}
}

// TestTheImportRulesTakeWhatTheGuideAllows checks the two rules on imports
// the module itself doesn't have, as the guide allows and forbids them.
func TestTheImportRulesTakeWhatTheGuideAllows(t *testing.T) {
	parse := func(imports string) *ast.File {
		t.Helper()
		f, err := parser.ParseFile(fset, "snippet.go", "package snippet\n\nimport (\n"+imports+")\n", parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	for imports, want := range map[string]int{
		"\t\"fmt\"\n\n\t\"example.com/other\"\n\n\tfoopb \"example.com/foo_go_proto\"\n\n\t_ \"example.com/plugin\"\n": 0,
		"\t\"fmt\"\n\n\t\"example.com/other\"\n\tfoopb \"example.com/foo_go_proto\"\n":                                 0,
		"\tfoopb \"example.com/foo_go_proto\"\n\n\t\"example.com/other\"\n":                                            1,
		"\t\"example.com/other\"\n\t\"fmt\"\n":                                                                         1,
	} {
		if got := groupingProblems(parse(imports)); len(got) != want {
			t.Errorf("grouping of\n%s: %q; want %d problems", imports, got, want)
		}
	}
	for imp, want := range map[string]bool{
		`foosvcpb "example.com/foo_service_go_proto"`: false,
		`foo_pb "example.com/foo_go_proto"`:           true,
		`urlpkg "net/url"`:                            false,
		`str "strings"`:                               true,
		`genai "google.golang.org/genai/v2"`:          false,
	} {
		f := parse("\t" + imp + "\n")
		if got := needlessRename(f.Imports[0], importNames(f)); got != want {
			t.Errorf("needlessRename(%s) = %v, want %v", imp, got, want)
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
