package archcheck

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

const module = "github.com/jkjamies/agy-sdlc"

// llmPackages are the only packages that may import ADK or genai. The
// worker runs agent-written code and must link neither, so the dependency
// tree that comes with them stays out of its binary.
var llmPackages = map[string]bool{"internal/models": true, "internal/triage": true}

// imports reads every non-test Go file in the module and returns each
// package's imports, keyed by its path relative to the module root.
func imports(t *testing.T) map[string]map[string]bool {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]map[string]bool{}
	fset := token.NewFileSet()
	err = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && (d.Name() == ".git" || d.Name() == "docs" || d.Name() == "okf" || d.Name() == "bin") {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(fset, p, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, filepath.Dir(p))
		pkg := filepath.ToSlash(rel)
		if out[pkg] == nil {
			out[pkg] = map[string]bool{}
		}
		for _, imp := range f.Imports {
			path, _ := strconv.Unquote(imp.Path.Value)
			out[pkg][path] = true
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestOnlyTheLLMLayerImportsADKOrGenai(t *testing.T) {
	for pkg, imps := range imports(t) {
		for imp := range imps {
			if (strings.HasPrefix(imp, "google.golang.org/adk") || strings.HasPrefix(imp, "google.golang.org/genai")) && !llmPackages[pkg] {
				t.Errorf("%s imports %s; only %v may", pkg, imp, keys(llmPackages))
			}
		}
	}
}

// TestTheWorkerNeverLinksTheLLMLayer follows the worker's imports inside the
// module, transitively.
func TestTheWorkerNeverLinksTheLLMLayer(t *testing.T) {
	all := imports(t)
	seen := map[string]bool{}
	var walk func(pkg string, path []string)
	walk = func(pkg string, path []string) {
		if seen[pkg] {
			return
		}
		seen[pkg] = true
		if llmPackages[pkg] {
			t.Errorf("cmd/agy-worker reaches %s through %s", pkg, strings.Join(append(path, pkg), " → "))
			return
		}
		for imp := range all[pkg] {
			if rel, ok := strings.CutPrefix(imp, module+"/"); ok {
				walk(rel, append(path, pkg))
			}
		}
	}
	if _, ok := all["cmd/agy-worker"]; !ok {
		t.Fatal("no cmd/agy-worker package found")
	}
	walk("cmd/agy-worker", nil)
}

func TestNothingImportsACommand(t *testing.T) {
	for pkg, imps := range imports(t) {
		for imp := range imps {
			if strings.HasPrefix(imp, module+"/cmd/") {
				t.Errorf("%s imports the command %s", pkg, imp)
			}
		}
	}
}

func keys(m map[string]bool) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
