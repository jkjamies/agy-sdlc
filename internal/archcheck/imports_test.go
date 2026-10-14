package archcheck

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
)

const module = "github.com/jkjamies/agy-sdlc"

// llmPackages are the only packages that may import ADK or genai. The
// worker runs agent-written code and must link neither, so the dependency
// tree that comes with them stays out of its binary.
var llmPackages = map[string]bool{module + "/internal/models": true, module + "/internal/triage": true}

// platforms are the systems the binaries are built for: the worker's Mac,
// and the Linux that CI and Cloud Run use. Files for one system can import
// what another's don't.
var platforms = []string{"darwin", "linux"}

// pkg is what go list says about a package.
type pkg struct {
	ImportPath string
	Standard   bool
	Imports    []string
}

var (
	listed   = map[string][]pkg{}
	listedMu sync.Mutex
)

// list asks the go command which packages a build of patterns uses on one
// system, with their dependencies. It sees what the compiler sees, so no
// directory name, link or third-party module can hide an import from it.
func list(t *testing.T, goos string, patterns ...string) []pkg {
	t.Helper()
	key := goos + " " + strings.Join(patterns, " ")
	listedMu.Lock()
	defer listedMu.Unlock()
	if pkgs, ok := listed[key]; ok {
		return pkgs
	}
	gocmd, err := exec.LookPath("go")
	if err != nil {
		t.Fatalf("the architecture tests need the go command: %v", err)
	}
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(gocmd, append([]string{"list", "-deps", "-json=ImportPath,Standard,Imports"}, patterns...)...)
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "GOOS="+goos, "GOFLAGS=-mod=readonly", "GOWORK=off")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list %s for %s: %v\n%s", strings.Join(patterns, " "), goos, err, stderr.String())
	}
	var pkgs []pkg
	for dec := json.NewDecoder(bytes.NewReader(out)); dec.More(); {
		var p pkg
		if err := dec.Decode(&p); err != nil {
			t.Fatal(err)
		}
		pkgs = append(pkgs, p)
	}
	if len(pkgs) == 0 {
		t.Fatalf("go list %s for %s found no packages", strings.Join(patterns, " "), goos)
	}
	listed[key] = pkgs
	return pkgs
}

func inModule(path string) bool { return path == module || strings.HasPrefix(path, module+"/") }

func isLLM(path string) bool {
	for _, p := range []string{"google.golang.org/adk", "google.golang.org/genai"} {
		if path == p || strings.HasPrefix(path, p+"/") {
			return true
		}
	}
	return false
}

func TestOnlyTheLLMLayerImportsADKOrGenai(t *testing.T) {
	for _, goos := range platforms {
		for _, p := range list(t, goos, "./...") {
			if !inModule(p.ImportPath) || llmPackages[p.ImportPath] {
				continue
			}
			for _, imp := range p.Imports {
				if isLLM(imp) {
					t.Errorf("%s: %s imports %s; only %v may", goos, p.ImportPath, imp, keys(llmPackages))
				}
			}
		}
	}
}

// TestTheWorkerLinksOnlyTheStandardLibraryAndThisModule holds the worker to
// what it can be audited against: no third-party code at all, and none of
// the module's LLM layer.
func TestTheWorkerLinksOnlyTheStandardLibraryAndThisModule(t *testing.T) {
	for _, goos := range platforms {
		pkgs := list(t, goos, "./cmd/agy-worker")
		for _, p := range pkgs {
			switch {
			case p.Standard:
			case llmPackages[p.ImportPath] || !inModule(p.ImportPath):
				t.Errorf("%s: cmd/agy-worker links %s, through %s", goos, p.ImportPath, strings.Join(chain(pkgs, module+"/cmd/agy-worker", p.ImportPath), " → "))
			}
		}
	}
}

func TestNothingImportsACommand(t *testing.T) {
	for _, goos := range platforms {
		for _, p := range list(t, goos, "./...") {
			for _, imp := range p.Imports {
				if strings.HasPrefix(imp, module+"/cmd/") {
					t.Errorf("%s: %s imports the command %s", goos, p.ImportPath, imp)
				}
			}
		}
	}
}

// chain is one import path from one package to another, for the message.
func chain(pkgs []pkg, from, to string) []string {
	imports := map[string][]string{}
	for _, p := range pkgs {
		imports[p.ImportPath] = p.Imports
	}
	prev := map[string]string{from: ""}
	for queue := []string{from}; len(queue) > 0; queue = queue[1:] {
		cur := queue[0]
		if cur == to {
			var path []string
			for at := to; at != ""; at = prev[at] {
				path = append([]string{at}, path...)
			}
			return path
		}
		for _, next := range imports[cur] {
			if _, seen := prev[next]; !seen {
				prev[next] = cur
				queue = append(queue, next)
			}
		}
	}
	return []string{from, "?", to}
}

func keys(m map[string]bool) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
