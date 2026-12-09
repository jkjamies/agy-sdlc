package lintcheck

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// fset holds the positions of every file sources parses.
var fset = token.NewFileSet()

// where is a node's place, as its file's path from the module's root and
// its line.
func where(n ast.Node) string {
	p := fset.Position(n.Pos())
	if root, err := filepath.Abs(filepath.Join("..", "..", "..")); err == nil {
		if rel, err := filepath.Rel(root, p.Filename); err == nil {
			return rel + ":" + strconv.Itoa(p.Line)
		}
	}
	return p.String()
}

// sources are the module's Go files, but tests, by their paths from its
// root, parsed.
func sources(t *testing.T) map[string]*ast.File { return parsed(t, false) }

// tests are the module's test files, by their paths from its root, parsed.
func tests(t *testing.T) map[string]*ast.File { return parsed(t, true) }

// everything is the module's Go files, tests too.
func everything(t *testing.T) map[string]*ast.File {
	all := sources(t)
	for path, f := range tests(t) {
		all[path] = f
	}
	return all
}

func parsed(t *testing.T, tests bool) map[string]*ast.File {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]*ast.File{}
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if name := d.Name(); path != root && (strings.HasPrefix(name, ".") || name == "testdata" || name == "node_modules") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") != tests {
			return nil
		}
		f, err := parser.ParseFile(fset, path, nil, parser.ParseComments)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		files[rel] = f
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// This package's own file is among them only when the walk was the module's.
	self := filepath.Join("internal", "check", "lintcheck", "doc.go")
	if tests {
		self = filepath.Join("internal", "check", "lintcheck", "lint_test.go")
	}
	if files[self] == nil {
		t.Fatalf("the walk of %s found no %s: it didn't walk the module", root, self)
	}
	return files
}

// execCall is the os/exec function a call is, Command or CommandContext,
// under whatever name the file imports os/exec as; "" for any other call.
func execCall(f *ast.File, call *ast.CallExpr) string {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return ""
	}
	id, ok := sel.X.(*ast.Ident)
	if !ok {
		return ""
	}
	for _, imp := range f.Imports {
		if path, _ := strconv.Unquote(imp.Path.Value); path == "os/exec" {
			name := "exec"
			if imp.Name != nil {
				name = imp.Name.Name
			}
			if id.Name == name && (sel.Sel.Name == "Command" || sel.Sel.Name == "CommandContext") {
				return sel.Sel.Name
			}
		}
	}
	return ""
}

// shells are programs that would parse a command line of their own.
var shells = map[string]bool{"sh": true, "bash": true, "zsh": true, "dash": true, "/bin/sh": true, "/bin/bash": true, "/bin/zsh": true, "/usr/bin/env": true}

// TestEveryProgramStartsWithAContextAndNoShell holds the Go conventions'
// rule: every program starts with exec.CommandContext and an argv list,
// never through a shell, so no untrusted text is parsed by one and every
// one can be stopped.
func TestEveryProgramStartsWithAContextAndNoShell(t *testing.T) {
	for path, f := range sources(t) {
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			switch execCall(f, call) {
			case "Command":
				t.Errorf("%s: exec.Command; start it with exec.CommandContext, so it can be stopped", path)
			case "CommandContext":
				if len(call.Args) > 1 {
					if lit, ok := call.Args[1].(*ast.BasicLit); ok && lit.Kind == token.STRING {
						if prog, _ := strconv.Unquote(lit.Value); shells[prog] {
							t.Errorf("%s: starts %s, a shell, which would parse a command line of its own: start the program itself, from an argv list", path, prog)
						}
					}
				}
			}
			return true
		})
	}
}

const maxSourceFileLines = 1000

func countLines(data []byte) int {
	if len(data) == 0 {
		return 0
	}
	n := bytes.Count(data, []byte{'\n'})
	if data[len(data)-1] != '\n' {
		n++
	}
	return n
}

func exceedsMaxSourceLines(f *ast.File, data []byte, limit int) (int, bool) {
	if ast.IsGenerated(f) {
		return 0, false
	}
	n := countLines(data)
	return n, n > limit
}

// TestNoSourceFileExceedsMaxLines holds the Go conventions' hard upper bound
// on non-test Go source files: at most 1,000 lines, so files decompose by
// responsibility before growing back into monoliths. Generated files and test
// files are exempt.
func TestNoSourceFileExceedsMaxLines(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	srcs := sources(t)
	paths := make([]string, 0, len(srcs))
	for path := range srcs {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	for _, path := range paths {
		data, err := os.ReadFile(filepath.Join(root, path))
		if err != nil {
			t.Fatalf("%s: read: %v", path, err)
		}
		if n, exceeded := exceedsMaxSourceLines(srcs[path], data, maxSourceFileLines); exceeded {
			t.Errorf("%s: %d lines exceeds the %d-line limit; split into cohesive sibling files by responsibility (Go conventions, Structure, file size, and data models)", path, n, maxSourceFileLines)
		}
	}
}

func TestExceedsMaxSourceLines(t *testing.T) {
	makeSrc := func(header string, totalLines int) []byte {
		var buf bytes.Buffer
		lines := 0
		if header != "" {
			buf.WriteString(header)
			buf.WriteByte('\n')
			lines++
		}
		buf.WriteString("package p\n")
		lines++
		for lines < totalLines {
			buf.WriteByte('\n')
			lines++
		}
		return buf.Bytes()
	}
	cases := []struct {
		name     string
		header   string
		lines    int
		wantOver bool
	}{
		{name: "at limit", lines: 1000, wantOver: false},
		{name: "over limit", lines: 1001, wantOver: true},
		{name: "generated over limit", header: "// Code generated by tool. DO NOT EDIT.", lines: 1001, wantOver: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			data := makeSrc(tc.header, tc.lines)
			f, err := parser.ParseFile(token.NewFileSet(), "test.go", data, parser.ParseComments)
			if err != nil {
				t.Fatalf("parse: %v", err)
			}
			_, got := exceedsMaxSourceLines(f, data, maxSourceFileLines)
			if got != tc.wantOver {
				t.Errorf("exceedsMaxSourceLines(%d lines, header=%q) = %v, want %v", tc.lines, tc.header, got, tc.wantOver)
			}
		})
	}
}

func TestCountLines(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want int
	}{
		{name: "empty", in: "", want: 0},
		{name: "single without newline", in: "package p", want: 1},
		{name: "single with newline", in: "package p\n", want: 1},
		{name: "multiple with trailing newline", in: "a\nb\nc\n", want: 3},
		{name: "multiple without trailing newline", in: "a\nb\nc", want: 3},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := countLines([]byte(tc.in)); got != tc.want {
				t.Errorf("countLines(%q) = %d, want %d", tc.in, got, tc.want)
			}
		})
	}
}
