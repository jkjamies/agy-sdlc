package lintcheck

import (
	"go/ast"
	"go/token"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
	"unicode"
)

// TestReceiversAreShortAndTheSameInEveryMethod holds Style Decisions,
// "Receiver names": short, usually one or two letters, the same in every
// method of a type, and never an underscore: an unused one goes unnamed.
func TestReceiversAreShortAndTheSameInEveryMethod(t *testing.T) {
	const short = 2
	names := map[string]map[string]bool{} // package dir and type → names
	for path, f := range sources(t) {
		dir := path[:strings.LastIndex(path, "/")+1]
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Recv == nil || len(fn.Recv.List) == 0 || len(fn.Recv.List[0].Names) == 0 {
				continue
			}
			typ := fn.Recv.List[0].Type
			if star, ok := typ.(*ast.StarExpr); ok {
				typ = star.X
			}
			id, ok := typ.(*ast.Ident)
			if !ok {
				continue
			}
			n := fn.Recv.List[0].Names[0]
			switch {
			case n.Name == "_":
				t.Errorf("%s: %s names its receiver _; leave an unused one unnamed (Style Decisions, Receiver names)", where(n), fn.Name.Name)
				continue
			case len(n.Name) > short:
				t.Errorf("%s: %s's receiver is %s; one or two letters (Style Decisions, Receiver names)", where(n), fn.Name.Name, n.Name)
			}
			key := dir + id.Name
			if names[key] == nil {
				names[key] = map[string]bool{}
			}
			names[key][n.Name] = true
		}
	}
	for key, set := range names {
		if len(set) > 1 {
			list := make([]string, 0, len(set))
			for n := range set {
				list = append(list, n)
			}
			sort.Strings(list)
			t.Errorf("%s's methods name their receiver %s; one name in all of them (Style Decisions, Receiver names)", key, strings.Join(list, ", "))
		}
	}
}

// initialisms are the guide's examples, and more of the kind, which an
// identifier writes in one case: ID or id, never Id.
var initialisms = regexp.MustCompile(`(?:^|[a-z0-9])(Id|Url|Uri|Http|Https|Json|Api|Html|Sql|Xml|Ssh|Tls|Dns|Ip|Utf8|Uuid|Cpu|Eof)(?:$|[A-Z0-9_])`)

// declared calls each for every name a file declares: its functions,
// types, constants and variables, fields, parameters and results, and
// what := and a range define.
func declared(f *ast.File, each func(*ast.Ident)) {
	ast.Inspect(f, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncDecl:
			each(n.Name)
		case *ast.TypeSpec:
			each(n.Name)
		case *ast.ValueSpec:
			for _, id := range n.Names {
				each(id)
			}
		case *ast.Field:
			for _, id := range n.Names {
				each(id)
			}
		case *ast.AssignStmt:
			if n.Tok == token.DEFINE {
				for _, l := range n.Lhs {
					if id, ok := l.(*ast.Ident); ok {
						each(id)
					}
				}
			}
		case *ast.RangeStmt:
			if n.Tok == token.DEFINE {
				for _, e := range []ast.Expr{n.Key, n.Value} {
					if id, ok := e.(*ast.Ident); ok {
						each(id)
					}
				}
			}
		}
		return true
	})
}

// TestInitialismsKeepOneCase holds Style Decisions, "Initialisms": an
// initialism is all one case in a name, as URL or url, never Url.
func TestInitialismsKeepOneCase(t *testing.T) {
	for _, f := range everything(t) {
		declared(f, func(id *ast.Ident) {
			if m := initialisms.FindStringSubmatch(id.Name); m != nil {
				t.Errorf("%s: %s writes %s in mixed case (Style Decisions, Initialisms)", where(id), id.Name, m[1])
			}
		})
	}
}

// TestNamesHaveNoUnderscores holds Style Decisions, "Underscores": a name
// is MixedCaps, but a test's, a benchmark's, an example's or a fuzz
// target's, in a test file.
func TestNamesHaveNoUnderscores(t *testing.T) {
	testFunc := regexp.MustCompile(`^(Test|Benchmark|Example|Fuzz)`)
	for path, f := range everything(t) {
		declared(f, func(id *ast.Ident) {
			if id.Name == "_" || !strings.Contains(id.Name, "_") {
				return
			}
			if strings.HasSuffix(path, "_test.go") && testFunc.MatchString(id.Name) {
				return
			}
			t.Errorf("%s: %s has an underscore; write it in MixedCaps (Style Decisions, Underscores)", where(id), id.Name)
		})
	}
}

// TestPackageNamesAreOneLowerCaseWord holds Style Decisions, "Package
// names": lower case, with no underscore, a test's _test package aside, and
// Best Practices, "Util packages": named for what it provides, never util,
// helper or common.
func TestPackageNamesAreOneLowerCaseWord(t *testing.T) {
	vague := map[string]bool{"util": true, "utils": true, "helper": true, "helpers": true, "common": true, "misc": true, "base": true, "shared": true}
	seen := map[string]bool{}
	for path, f := range everything(t) {
		// Once a package: its files all say the same.
		key := path[:strings.LastIndex(path, "/")+1] + f.Name.Name
		if seen[key] {
			continue
		}
		seen[key] = true
		name := strings.TrimSuffix(f.Name.Name, "_test")
		for _, r := range name {
			if !unicode.IsLower(r) && !unicode.IsDigit(r) {
				t.Errorf("%s: package %s is not one lower-case word (Style Decisions, Package names)", where(f.Name), f.Name.Name)
				break
			}
		}
		if vague[name] {
			t.Errorf("%s: package %s says nothing of what it provides (Best Practices, Util packages)", where(f.Name), f.Name.Name)
		}
	}
}

// TestNoConstantHasAKPrefix holds Style Decisions, "Constant names": a
// constant is MixedCaps, named for its role, with no k prefix.
func TestNoConstantHasAKPrefix(t *testing.T) {
	kPrefix := regexp.MustCompile(`^[kK][A-Z]`)
	for _, f := range everything(t) {
		ast.Inspect(f, func(n ast.Node) bool {
			if g, ok := n.(*ast.GenDecl); ok && g.Tok == token.CONST {
				for _, spec := range g.Specs {
					for _, id := range spec.(*ast.ValueSpec).Names {
						if kPrefix.MatchString(id.Name) {
							t.Errorf("%s: the constant %s has a k prefix (Style Decisions, Constant names)", where(id), id.Name)
						}
					}
				}
			}
			return true
		})
	}
}

// TestGettersHaveNoGet holds Style Decisions, "Getters": a function or
// method is named for what it gets, Counts and not GetCounts, unless what
// it does is a get, as an HTTP GET is.
func TestGettersHaveNoGet(t *testing.T) {
	get := regexp.MustCompile(`^[Gg]et[A-Z]`)
	for _, f := range sources(t) {
		for _, d := range f.Decls {
			if fn, ok := d.(*ast.FuncDecl); ok && get.MatchString(fn.Name.Name) {
				t.Errorf("%s: %s; name it for what it gets (Style Decisions, Getters)", where(fn.Name), fn.Name.Name)
			}
		}
	}
}

// words splits a MixedCaps name into its words, as HTTPServer into HTTP
// and Server.
func words(name string) []string {
	r := []rune(name)
	var out []string
	start := 0
	for i := 1; i < len(r); i++ {
		afterLower := unicode.IsLower(r[i-1]) || unicode.IsDigit(r[i-1])
		endsAcronym := unicode.IsUpper(r[i-1]) && i+1 < len(r) && unicode.IsLower(r[i+1])
		if unicode.IsUpper(r[i]) && (afterLower || endsAcronym) {
			out = append(out, string(r[start:i]))
			start = i
		}
	}
	return append(out, string(r[start:]))
}

// repeats reports whether an exported name begins with the words of its
// package's name, and more follow, as QueueItem in queue does, or is New
// and its package's name, as NewQueue.
func repeats(pkg, name string) bool {
	w := words(name)
	constructor := len(w) > 1 && w[0] == "New"
	if constructor {
		w = w[1:]
	}
	joined := ""
	for i, word := range w {
		joined += strings.ToLower(word)
		if joined == pkg {
			return constructor || i < len(w)-1
		}
		if !strings.HasPrefix(pkg, joined) {
			return false
		}
	}
	return false
}

// TestNoExportedNameRepeatsItsPackage holds Style Decisions, "Package vs.
// exported symbol name", and Best Practices, "Function and method names": a
// package's name is in sight wherever its names are used, so they don't
// repeat it, as queue.QueueItem would, and its own type's constructor is
// New. A type named for the package, as queue.Queue, is the exception.
func TestNoExportedNameRepeatsItsPackage(t *testing.T) {
	for _, f := range sources(t) {
		pkg := f.Name.Name
		if pkg == "main" {
			continue
		}
		check := func(id *ast.Ident) {
			if ast.IsExported(id.Name) && repeats(pkg, id.Name) {
				t.Errorf("%s: %s.%s repeats its package's name (Style Decisions, Package vs. exported symbol name)", where(id), pkg, id.Name)
			}
		}
		for _, d := range f.Decls {
			switch d := d.(type) {
			case *ast.FuncDecl:
				if d.Recv == nil {
					check(d.Name)
				}
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					switch s := spec.(type) {
					case *ast.TypeSpec:
						check(s.Name)
					case *ast.ValueSpec:
						for _, id := range s.Names {
							check(id)
						}
					}
				}
			}
		}
	}
}

// builtins are the predeclared names a declaration mustn't hide.
var builtins = map[string]bool{
	"append": true, "cap": true, "clear": true, "close": true, "complex": true, "copy": true, "delete": true, "error": true,
	"imag": true, "len": true, "make": true, "max": true, "min": true, "new": true, "panic": true, "print": true,
	"println": true, "real": true, "recover": true, "string": true, "byte": true, "rune": true, "any": true,
}

// TestNoNameHidesAnImportOrABuiltin holds Best Practices, "Shadowing": a
// name declared in a function doesn't take a package's name, which the
// function then can't reach, as url hides net/url. The guide names the
// standard library's packages; the rule holds any the file imports, and in
// any scope, where the guide allows a very small one. A builtin's name is
// the module's own rule, for the same reason.
func TestNoNameHidesAnImportOrABuiltin(t *testing.T) {
	for _, f := range everything(t) {
		imported := map[string]bool{}
		for _, imp := range f.Imports {
			name := ""
			if imp.Name != nil {
				name = imp.Name.Name
			} else if p, err := strconv.Unquote(imp.Path.Value); err == nil {
				name = p[strings.LastIndex(p, "/")+1:]
			}
			imported[name] = true
		}
		hides := func(id *ast.Ident) {
			switch {
			case id == nil || id.Name == "_":
			case builtins[id.Name]:
				t.Errorf("%s: %s hides the builtin (the module's rule, beside Best Practices, Shadowing)", where(id), id.Name)
			case imported[id.Name]:
				t.Errorf("%s: %s hides the package it imports (Best Practices, Shadowing)", where(id), id.Name)
			}
		}
		// Within functions: the compiler refuses a top-level name that is
		// an import's.
		for _, d := range f.Decls {
			if fn, ok := d.(*ast.FuncDecl); ok {
				for _, list := range []*ast.FieldList{fn.Recv, fn.Type.Params, fn.Type.Results} {
					fieldNames(list, hides)
				}
				if fn.Body != nil {
					locals(fn.Body, hides)
				}
			}
		}
	}
}

// fieldNames calls each for every name in a field list, as a function's
// parameters.
func fieldNames(list *ast.FieldList, each func(*ast.Ident)) {
	if list == nil {
		return
	}
	for _, field := range list.List {
		for _, n := range field.Names {
			each(n)
		}
	}
}

// locals calls each for every name a function body declares.
func locals(body *ast.BlockStmt, each func(*ast.Ident)) {
	ast.Inspect(body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.AssignStmt:
			if n.Tok == token.DEFINE {
				for _, l := range n.Lhs {
					if id, ok := l.(*ast.Ident); ok {
						each(id)
					}
				}
			}
		case *ast.RangeStmt:
			if n.Tok == token.DEFINE {
				for _, e := range []ast.Expr{n.Key, n.Value} {
					if id, ok := e.(*ast.Ident); ok {
						each(id)
					}
				}
			}
		case *ast.ValueSpec:
			for _, id := range n.Names {
				each(id)
			}
		case *ast.FuncLit:
			fieldNames(n.Type.Params, each)
			fieldNames(n.Type.Results, each)
		}
		return true
	})
}

// TestErrorValuesAreNamedErr holds the module's rule, which is the standard
// library's, as in os.ErrInvalid: a package's error values are named
// ErrXxx, or errXxx when unexported. Best Practices names its sentinel
// errors so, and points to Go Tip #106, "Error Naming Conventions".
func TestErrorValuesAreNamedErr(t *testing.T) {
	for _, f := range sources(t) {
		for _, d := range f.Decls {
			g, ok := d.(*ast.GenDecl)
			if !ok || g.Tok != token.VAR {
				continue
			}
			for _, spec := range g.Specs {
				vs := spec.(*ast.ValueSpec)
				for i, v := range vs.Values {
					call, ok := v.(*ast.CallExpr)
					if !ok || i >= len(vs.Names) {
						continue
					}
					if _, isErr := errorText(call); isErr {
						if n := vs.Names[i].Name; !strings.HasPrefix(n, "Err") && !strings.HasPrefix(n, "err") && n != "_" {
							t.Errorf("%s: the error value %s; name it ErrXxx, or errXxx (the module's rule)", where(vs.Names[i]), n)
						}
					}
				}
			}
		}
	}
}
