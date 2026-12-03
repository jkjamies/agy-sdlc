package archcheck

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/proc"
)

const module = "github.com/jkjamies/agy-sdlc"

// llmPackages are the only packages that may import ADK or genai. The
// agy-worker runs agent-written code and must link neither, so the dependency
// tree that comes with them stays out of its binary.
var llmPackages = map[string]bool{
	module + "/internal/agent/adk":     true,
	module + "/internal/agent/adk/mcp": true,
	module + "/internal/agent/models":  true,
}

func isAuth(path string) bool {
	return path == "cloud.google.com/go/auth" || strings.HasPrefix(path, "cloud.google.com/go/auth/")
}

func isMCP(path string) bool {
	return path == "github.com/modelcontextprotocol/go-sdk" || strings.HasPrefix(path, "github.com/modelcontextprotocol/go-sdk/")
}

// platforms are the systems the binaries are built for: the worker's Mac,
// and the Linux that CI and Cloud Run use. Files for one system can import
// what another's don't.
var platforms = []string{"darwin", "linux"}

// pkg is what go list says about a package.
type pkg struct {
	ImportPath   string
	Name         string
	Standard     bool
	Imports      []string
	TestImports  []string
	XTestImports []string
}

var (
	listed    = map[string][]pkg{}
	stdListed = map[string]map[string]bool{}
	listedMu  sync.Mutex
)

func standardPackages(t *testing.T, goos string, pkgs []pkg) map[string]bool {
	t.Helper()
	listedMu.Lock()
	cached := stdListed[goos]
	listedMu.Unlock()
	if cached == nil {
		gocmd, err := exec.LookPath("go")
		if err != nil {
			t.Fatalf("the architecture tests need the go command: %v", err)
		}
		root, err := filepath.Abs(filepath.Join("..", "..", ".."))
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, gocmd, "list", "std")
		proc.Group(cmd, 5*time.Second)
		cmd.Dir = root
		cmd.Env = goEnv("GOOS="+goos, "GOFLAGS=-mod=readonly", "GOWORK=off")
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("go list std for %s: %v\n%s", goos, err, stderr.String())
		}
		cached = map[string]bool{"C": true}
		for _, line := range strings.Fields(string(out)) {
			cached[line] = true
		}
		listedMu.Lock()
		stdListed[goos] = cached
		listedMu.Unlock()
	}
	std := make(map[string]bool, len(cached))
	for k, v := range cached {
		std[k] = v
	}
	for _, p := range pkgs {
		if p.Standard {
			std[p.ImportPath] = true
		}
	}
	return std
}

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
	root, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, gocmd, append([]string{"list", "-deps", "-json=ImportPath,Name,Standard,Imports,TestImports,XTestImports"}, patterns...)...)
	proc.Group(cmd, 5*time.Second)
	cmd.Dir = root
	cmd.Env = goEnv("GOOS="+goos, "GOFLAGS=-mod=readonly", "GOWORK=off")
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

func goEnv(extra ...string) []string {
	var kv []string
	for _, k := range []string{"GOMODCACHE", "GOCACHE", "GOPATH", "GOPROXY", "GOTOOLCHAIN"} {
		if v, ok := os.LookupEnv(k); ok {
			kv = append(kv, k+"="+v)
		}
	}
	kv = append(kv, extra...)
	return proc.CleanEnv(kv...)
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
		pkgs := list(t, goos, "./...")
		std := standardPackages(t, goos, pkgs)
		for _, p := range pkgs {
			if !inModule(p.ImportPath) {
				continue
			}
			for _, imp := range allImports(p) {
				if std[imp] || inModule(imp) {
					continue
				}
				if llmPackages[p.ImportPath] && isLLM(imp) {
					continue
				}
				if p.ImportPath == module+"/internal/agent/models" && isAuth(imp) {
					continue
				}
				if p.ImportPath == module+"/internal/agent/adk/mcp" && isMCP(imp) {
					continue
				}
				t.Errorf("%s: %s imports %s; only %v may import ADK or genai, only internal/agent/models may import cloud.google.com/go/auth, only internal/agent/adk/mcp may import github.com/modelcontextprotocol/go-sdk, and no package may import any other third-party module", goos, p.ImportPath, imp, keys(llmPackages))
			}
		}
	}
	for _, req := range directRequires(t, filepath.Join("..", "..", "..", "go.mod")) {
		if req != "google.golang.org/adk/v2" && req != "google.golang.org/genai" && req != "cloud.google.com/go/auth" && req != "github.com/modelcontextprotocol/go-sdk" {
			t.Errorf("go.mod directly requires %s; only google.golang.org/adk/v2, google.golang.org/genai, cloud.google.com/go/auth, and github.com/modelcontextprotocol/go-sdk are allowed", req)
		}
	}
	for _, req := range directRequires(t, filepath.Join("..", "..", "..", "scripts", "okf", "go.mod")) {
		if req != "gopkg.in/yaml.v3" {
			t.Errorf("scripts/okf/go.mod directly requires %s; only gopkg.in/yaml.v3 is allowed", req)
		}
	}
}

func directRequires(t *testing.T, path string) []string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	inBlock := false
	for _, raw := range strings.Split(string(b), "\n") {
		indirect := strings.Contains(raw, "// indirect")
		line, _, _ := strings.Cut(raw, "//")
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		switch {
		case fields[0] == "require" && len(fields) >= 2 && fields[1] == "(":
			inBlock = true
		case inBlock && fields[0] == ")":
			inBlock = false
		case fields[0] == "require" && len(fields) >= 2 && !indirect:
			out = append(out, fields[1])
		case inBlock && !indirect:
			out = append(out, fields[0])
		}
	}
	return out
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
		pkgs := list(t, goos, "./...")
		std := standardPackages(t, goos, pkgs)
		for _, p := range pkgs {
			if !inModule(p.ImportPath) {
				continue
			}
			rel := strings.TrimPrefix(p.ImportPath, module+"/")
			switch {
			case strings.HasPrefix(rel, "cmd/"), strings.HasPrefix(rel, "tools/"):
				if p.Name != "main" {
					t.Errorf("%s: %s is package %s; commands and tools must be package main", goos, p.ImportPath, p.Name)
				}
			case strings.HasPrefix(rel, "internal/"):
				if p.Name == "main" {
					t.Errorf("%s: %s is package main; internal packages are libraries", goos, p.ImportPath)
				}
				if !hasAnyPrefix(rel, "internal/platform/", "internal/agent/", "internal/hydrator/", "internal/planner/", "internal/worker/", "internal/validator/", "internal/publisher/", "internal/orchestrator/", "internal/check/") {
					t.Errorf("%s: %s is outside internal/platform/, internal/agent/, internal/hydrator/, internal/planner/, internal/worker/, internal/validator/, internal/publisher/, internal/orchestrator/ and internal/check/", goos, p.ImportPath)
				}
			case rel == "scripts", strings.HasPrefix(rel, "scripts/"):
				if p.Name == "main" {
					t.Errorf("%s: %s is package main; scripts packages are libraries", goos, p.ImportPath)
				}
			default:
				t.Errorf("%s: %s is outside cmd/, internal/, scripts/ and tools/", goos, p.ImportPath)
			}
			for _, imp := range allImports(p) {
				if strings.HasPrefix(imp, module+"/cmd/") || strings.HasPrefix(imp, module+"/tools/") {
					t.Errorf("%s: %s imports the command or tool %s", goos, p.ImportPath, imp)
				}
				if strings.HasPrefix(rel, "tools/") && !std[imp] {
					t.Errorf("%s: %s imports %s; tools use only the standard library", goos, p.ImportPath, imp)
				}
			}
		}
	}
}

func allImports(p pkg) []string {
	out := make([]string, 0, len(p.Imports)+len(p.TestImports)+len(p.XTestImports))
	out = append(out, p.Imports...)
	out = append(out, p.TestImports...)
	out = append(out, p.XTestImports...)
	return out
}

func hasAnyPrefix(s string, prefixes ...string) bool {
	for _, prefix := range prefixes {
		if strings.HasPrefix(s, prefix) {
			return true
		}
	}
	return false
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
