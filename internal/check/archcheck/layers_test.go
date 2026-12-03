package archcheck

import (
	"bytes"
	"context"
	"encoding/json"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/proc"
)

// githubPlatformPackages are the GitHub credential and API adapter packages
// under internal/platform/. Least-privilege rules restrict them to GitHub-aware
// layers (internal/publisher/, internal/orchestrator/ except page, and cmd/).
var githubPlatformPackages = map[string]bool{
	module + "/internal/platform/githubapp":  true,
	module + "/internal/platform/githubauth": true,
	module + "/internal/platform/app":        true,
}

// never are links some packages must never make, through anything they
// link, each with why: what the Security standard says, held by the
// compiler's own view of the build.
var never = []struct {
	pkgs, links []string
	why         string
}{
	{
		pkgs:  []string{"internal/agent/agy", "internal/worker/run", "internal/worker/worker", "internal/worker/workercli", "internal/worker/workspace", "internal/worker/turn", "internal/validator/validator"},
		links: []string{"internal/platform/githubapp", "internal/platform/githubauth", "internal/platform/app", "internal/hydrator/hydrator", "internal/publisher/publish", "internal/publisher/resolve", "internal/publisher/flow", "internal/planner/planner", "internal/agent/models", "internal/agent/adk", "internal/agent/adk/mcp", "internal/agent/agy/mcp", "internal/orchestrator/orchestrator", "internal/orchestrator/doctor", "internal/orchestrator/tickets", "internal/orchestrator/notify"},
		why:   "the agy adapter, run, validator, and worker packages never hold GitHub, hydrator, planner, MCP, ADK, models, doctor, ticket or notification access: the worker reads the tree, and only the orchestrator, or a person by hand, publishes",
	},
	{
		pkgs:  []string{"cmd/agy-worker"},
		links: []string{"internal/agent/agy/mcp", "internal/agent/adk", "internal/agent/adk/mcp", "internal/agent/models", "internal/hydrator/hydrator", "internal/planner/planner", "internal/orchestrator/orchestrator"},
		why:   "agy-worker runs coding tasks and manual publish/resolve only; it never links MCP hydrator code, ADK, models, planner, or orchestrator",
	},
	{
		pkgs:  []string{"internal/agent/adk"},
		links: []string{"internal/platform/githubapp", "internal/platform/githubauth", "internal/platform/app", "internal/hydrator/hydrator", "internal/publisher/publish", "internal/publisher/resolve", "internal/publisher/flow", "internal/planner/planner", "internal/agent/agy", "internal/agent/agy/mcp", "internal/agent/adk/mcp", "internal/worker/run", "internal/worker/worker", "internal/worker/workercli", "internal/worker/workspace", "internal/worker/turn", "internal/validator/validator", "internal/orchestrator/orchestrator", "internal/orchestrator/doctor", "internal/orchestrator/store", "internal/orchestrator/tickets", "internal/orchestrator/notify", "internal/orchestrator/page"},
		why:   "the ADK runtime never links GitHub adapters, MCP hydrator adapters, hydrator, publisher, planner, doctor, worker, validator, or orchestrator packages",
	},
	{
		pkgs:  []string{"internal/agent/agy/mcp", "internal/agent/adk/mcp"},
		links: []string{"internal/platform/githubapp", "internal/platform/githubauth", "internal/platform/app", "internal/hydrator/hydrator", "internal/publisher/publish", "internal/publisher/resolve", "internal/publisher/flow", "internal/planner/planner", "internal/worker/run", "internal/worker/worker", "internal/worker/workercli", "internal/worker/workspace", "internal/worker/turn", "internal/validator/validator", "internal/orchestrator/orchestrator", "internal/orchestrator/doctor", "internal/orchestrator/store", "internal/orchestrator/tickets", "internal/orchestrator/notify", "internal/orchestrator/page"},
		why:   "the runtime MCP subpackages serve Layer 2b hydration only and never link GitHub adapters, hydrator, publisher, planner, doctor, worker, validator, or orchestrator packages",
	},
	{
		pkgs:  []string{"cmd/adk-worker"},
		links: []string{"internal/publisher/publish", "internal/publisher/resolve", "internal/publisher/flow", "internal/platform/githubapp", "internal/platform/githubauth", "internal/platform/app", "internal/agent/agy", "internal/agent/agy/mcp", "internal/agent/adk/mcp", "internal/orchestrator/orchestrator", "github.com/modelcontextprotocol/go-sdk/mcp"},
		why:   "adk-worker executes coding tasks only and never links GitHub credentials, publisher flows, MCP client code, agy, or the orchestrator",
	},
	{
		pkgs:  []string{"internal/worker/run", "internal/worker/worker", "internal/worker/workercli", "internal/worker/workspace", "internal/worker/turn", "internal/validator/validator"},
		links: []string{"internal/agent/agy", "internal/agent/agy/mcp", "internal/agent/adk", "internal/agent/adk/mcp", "internal/agent/models"},
		why:   "the worker and validator depend only on internal/platform/agentrt and never link an agent runtime implementation or model factory",
	},
	{
		pkgs:  []string{"internal/hydrator/hydrator"},
		links: []string{"internal/platform/githubapp", "internal/platform/githubauth", "internal/platform/app", "internal/publisher/publish", "internal/publisher/resolve", "internal/publisher/flow", "internal/planner/planner", "internal/agent/agy", "internal/agent/agy/mcp", "internal/agent/models", "internal/agent/adk", "internal/agent/adk/mcp", "internal/worker/run", "internal/worker/worker", "internal/validator/validator", "internal/orchestrator/orchestrator", "internal/orchestrator/store", "internal/orchestrator/tickets", "internal/orchestrator/notify", "internal/orchestrator/page"},
		why:   "the hydrator is runtime-agnostic, consumes normalized data from the orchestrator, and holds no GitHub credentials or direct links to other modules",
	},
	{
		pkgs:  []string{"internal/planner/planner"},
		links: []string{"internal/platform/githubapp", "internal/platform/githubauth", "internal/platform/app", "internal/hydrator/hydrator", "internal/publisher/publish", "internal/publisher/resolve", "internal/publisher/flow", "internal/agent/agy", "internal/agent/adk", "internal/agent/models", "internal/worker/run", "internal/worker/worker", "internal/validator/validator", "internal/orchestrator/orchestrator", "internal/orchestrator/doctor", "internal/orchestrator/store", "internal/orchestrator/tickets", "internal/orchestrator/notify"},
		why:   "the planner is runtime-agnostic and depends only on stdlib and non-GitHub internal/platform/ packages",
	},
	{
		pkgs:  []string{"internal/orchestrator/doctor"},
		links: []string{"internal/platform/githubapp", "internal/platform/githubauth", "internal/platform/app", "internal/agent/agy", "internal/agent/adk", "internal/agent/models", "internal/hydrator/hydrator", "internal/planner/planner", "internal/publisher/publish", "internal/publisher/resolve", "internal/publisher/flow", "internal/worker/run", "internal/worker/worker", "internal/validator/validator"},
		why:   "doctor is runtime-agnostic and delegates runtime-specific checks through injected Checker implementations",
	},
	{
		pkgs:  []string{"internal/agent/models"},
		links: []string{"internal/platform/githubapp", "internal/platform/githubauth", "internal/platform/app", "internal/hydrator/hydrator", "internal/publisher/publish", "internal/publisher/resolve", "internal/publisher/flow", "internal/agent/adk", "internal/agent/agy", "internal/planner/planner", "internal/worker/run", "internal/worker/worker", "internal/validator/validator", "internal/orchestrator/orchestrator", "internal/orchestrator/doctor", "internal/orchestrator/store", "internal/orchestrator/tickets", "internal/orchestrator/notify"},
		why:   "the model factory never holds GitHub credentials or links the orchestrator, doctor, hydrator, planner, publisher, agent runtimes, worker or validator",
	},
	{
		pkgs:  []string{"internal/orchestrator/page"},
		links: []string{"internal/platform/githubapp", "internal/platform/githubauth", "internal/platform/app", "internal/hydrator/hydrator", "internal/publisher/publish", "internal/publisher/resolve", "internal/publisher/flow", "internal/planner/planner", "internal/agent/models", "internal/agent/adk", "internal/platform/gitx", "internal/agent/agy", "internal/worker/run", "internal/platform/proc", "os/exec"},
		why:   "the page acts only through the functions serve gives it: it reaches no GitHub, runs no git, agent or program, of itself",
	},
	{
		pkgs:  []string{"internal/platform/agentrt", "internal/platform/buildinfo", "internal/platform/ctxbundle", "internal/platform/ghname", "internal/platform/githubapp", "internal/platform/layout", "internal/platform/queue", "internal/platform/repoconfig", "internal/platform/secretscan", "internal/platform/task", "internal/worker/seatbelt", "internal/orchestrator/store", "internal/orchestrator/tickets", "internal/orchestrator/usage"},
		links: []string{"internal/platform/proc", "os/exec"},
		why:   "the data, scanner, sandbox-profile and HTTP client packages start no program",
	},
}

func TestLayerBoundaries(t *testing.T) {
	for _, goos := range platforms {
		pkgs := list(t, goos, "./...")
		std := standardPackages(t, goos, pkgs)
		graph := map[string][]string{}
		for _, p := range pkgs {
			graph[p.ImportPath] = p.Imports
		}
		for _, p := range pkgs {
			if !inModule(p.ImportPath) {
				continue
			}
			rel := strings.TrimPrefix(p.ImportPath, module+"/")
			if strings.HasPrefix(rel, "internal/check/") || rel == "internal/check" {
				continue
			}
			if strings.HasPrefix(rel, "internal/worker/") && rel != "internal/worker/run" {
				for _, imp := range allImports(p) {
					if strings.HasPrefix(imp, module+"/internal/validator/") {
						t.Errorf("%s: %s imports %s directly; only internal/worker/run may import internal/validator/", goos, rel, strings.TrimPrefix(imp, module+"/"))
					}
				}
			}
			if strings.HasPrefix(rel, "internal/orchestrator/") {
				for _, imp := range allImports(p) {
					if strings.HasPrefix(imp, module+"/internal/agent/") || isLLM(imp) {
						t.Errorf("%s: %s imports %s directly; internal/orchestrator/ must not import internal/agent/ or ADK/genai", goos, rel, strings.TrimPrefix(imp, module+"/"))
					}
				}
			}
			for dep, trail := range walkDeps(graph, p) {
				depRel := strings.TrimPrefix(dep, module+"/")
				if dep == module+"/internal/check" || strings.HasPrefix(depRel, "internal/check/") {
					t.Errorf("%s: %s links %s outside internal/check/, through %s", goos, rel, depRel, strings.Join(trail, " → "))
					continue
				}
				switch {
				case strings.HasPrefix(rel, "internal/platform/"):
					if !std[dep] && !strings.HasPrefix(dep, module+"/internal/platform/") {
						t.Errorf("%s: %s may only link stdlib and internal/platform/, links %s through %s", goos, rel, dep, strings.Join(trail, " → "))
					}
					if !githubPlatformPackages[p.ImportPath] && githubPlatformPackages[dep] {
						t.Errorf("%s: non-GitHub platform package %s must not link %s, through %s", goos, rel, depRel, strings.Join(trail, " → "))
					}
				case rel == "internal/agent/agy":
					if !std[dep] && !hasAnyPrefix(dep, module+"/internal/agent/agy", module+"/internal/platform/") {
						t.Errorf("%s: %s may only link stdlib and internal/platform/, links %s through %s", goos, rel, dep, strings.Join(trail, " → "))
					}
					if githubPlatformPackages[dep] {
						t.Errorf("%s: %s must not link GitHub adapter %s, through %s", goos, rel, depRel, strings.Join(trail, " → "))
					}
				case rel == "internal/agent/agy/mcp":
					if !std[dep] && dep != module+"/internal/agent/agy" && !hasAnyPrefix(dep, module+"/internal/agent/agy/mcp", module+"/internal/platform/") {
						t.Errorf("%s: %s may only link stdlib, internal/agent/agy, and internal/platform/, links %s through %s", goos, rel, dep, strings.Join(trail, " → "))
					}
					if githubPlatformPackages[dep] {
						t.Errorf("%s: %s must not link GitHub adapter %s, through %s", goos, rel, depRel, strings.Join(trail, " → "))
					}
				case strings.HasPrefix(rel, "internal/agent/"):
					if !std[dep] && inModule(dep) && !hasAnyPrefix(depRel, "internal/agent/", "internal/platform/") {
						t.Errorf("%s: %s may only link internal/agent/ and internal/platform/ within module, links %s through %s", goos, rel, depRel, strings.Join(trail, " → "))
					}
					if githubPlatformPackages[dep] {
						t.Errorf("%s: %s must not link GitHub adapter %s, through %s", goos, rel, depRel, strings.Join(trail, " → "))
					}
				case strings.HasPrefix(rel, "internal/hydrator/"):
					if !std[dep] && !hasAnyPrefix(dep, module+"/internal/hydrator/", module+"/internal/platform/") {
						t.Errorf("%s: %s may only link stdlib, internal/hydrator/, and internal/platform/, links %s through %s", goos, rel, dep, strings.Join(trail, " → "))
					}
					if githubPlatformPackages[dep] {
						t.Errorf("%s: %s must not link GitHub adapter %s, through %s", goos, rel, depRel, strings.Join(trail, " → "))
					}
				case strings.HasPrefix(rel, "internal/planner/"):
					if !std[dep] && !hasAnyPrefix(dep, module+"/internal/planner/", module+"/internal/platform/") {
						t.Errorf("%s: %s may only link stdlib, internal/planner/, and internal/platform/, links %s through %s", goos, rel, dep, strings.Join(trail, " → "))
					}
					if githubPlatformPackages[dep] {
						t.Errorf("%s: %s must not link GitHub adapter %s, through %s", goos, rel, depRel, strings.Join(trail, " → "))
					}
				case strings.HasPrefix(rel, "internal/validator/"):
					if !std[dep] && !hasAnyPrefix(dep, module+"/internal/validator/", module+"/internal/platform/") {
						t.Errorf("%s: %s may only link stdlib, internal/validator/, and internal/platform/, links %s through %s", goos, rel, dep, strings.Join(trail, " → "))
					}
					if githubPlatformPackages[dep] {
						t.Errorf("%s: %s must not link GitHub adapter %s, through %s", goos, rel, depRel, strings.Join(trail, " → "))
					}
				case strings.HasPrefix(rel, "internal/worker/"):
					allowValidator := strings.HasPrefix(dep, module+"/internal/validator/") && (rel == "internal/worker/run" || ((rel == "internal/worker/worker" || rel == "internal/worker/workercli") && slices.Contains(trail, module+"/internal/worker/run")))
					if !std[dep] && !hasAnyPrefix(dep, module+"/internal/worker/", module+"/internal/platform/") && !allowValidator {
						t.Errorf("%s: %s may only link stdlib, internal/worker/, and internal/platform/, links %s through %s", goos, rel, dep, strings.Join(trail, " → "))
					}
					if githubPlatformPackages[dep] {
						t.Errorf("%s: %s must not link GitHub adapter %s, through %s", goos, rel, depRel, strings.Join(trail, " → "))
					}
				case strings.HasPrefix(rel, "internal/publisher/"):
					if !std[dep] && !hasAnyPrefix(dep, module+"/internal/publisher/", module+"/internal/platform/") {
						t.Errorf("%s: %s may only link stdlib, internal/publisher/, and internal/platform/, links %s through %s", goos, rel, dep, strings.Join(trail, " → "))
					}
				case rel == "internal/orchestrator/doctor":
					if !std[dep] && !hasAnyPrefix(dep, module+"/internal/orchestrator/doctor", module+"/internal/platform/") {
						t.Errorf("%s: %s may only link stdlib and internal/platform/, links %s through %s", goos, rel, dep, strings.Join(trail, " → "))
					}
					if githubPlatformPackages[dep] {
						t.Errorf("%s: %s must not link GitHub adapter %s, through %s", goos, rel, depRel, strings.Join(trail, " → "))
					}
				case strings.HasPrefix(rel, "internal/orchestrator/"):
					if !std[dep] && !hasAnyPrefix(depRel, "internal/orchestrator/", "internal/platform/", "internal/hydrator/", "internal/planner/", "internal/publisher/") {
						t.Errorf("%s: %s may only link stdlib, internal/orchestrator/, internal/platform/, internal/hydrator/, internal/planner/, and internal/publisher/, links %s through %s", goos, rel, depRel, strings.Join(trail, " → "))
					}
					if rel == "internal/orchestrator/page" && (githubPlatformPackages[dep] || hasAnyPrefix(depRel, "internal/agent/", "internal/hydrator/", "internal/publisher/", "internal/planner/")) {
						t.Errorf("%s: %s must not link %s, through %s", goos, rel, depRel, strings.Join(trail, " → "))
					}
				}
			}
		}
	}
}

func walkDeps(graph map[string][]string, start pkg) map[string][]string {
	prev := map[string]string{start.ImportPath: ""}
	var queue []string
	for _, imp := range allImports(start) {
		if _, seen := prev[imp]; !seen {
			prev[imp] = start.ImportPath
			queue = append(queue, imp)
		}
	}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, next := range graph[cur] {
			if _, seen := prev[next]; !seen {
				prev[next] = cur
				queue = append(queue, next)
			}
		}
	}
	out := make(map[string][]string, len(prev)-1)
	for dep := range prev {
		if dep == start.ImportPath {
			continue
		}
		var path []string
		for at := dep; at != ""; at = prev[at] {
			path = append([]string{at}, path...)
		}
		out[dep] = path
	}
	return out
}

func TestNoPackageLinksWhatItMustNot(t *testing.T) {
	for _, goos := range platforms {
		for _, rule := range never {
			for _, p := range rule.pkgs {
				from := module + "/" + p
				pkgs := list(t, goos, "./"+p)
				for _, dep := range pkgs {
					for _, l := range rule.links {
						if dep.ImportPath == l || dep.ImportPath == module+"/"+l {
							t.Errorf("%s: %s links %s, through %s: %s", goos, p, l, strings.Join(chain(pkgs, from, dep.ImportPath), " → "), rule.why)
						}
					}
				}
			}
		}
	}
}

func TestEveryPackageHasTests(t *testing.T) {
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
	cmd := exec.CommandContext(ctx, gocmd, "list", "-json=ImportPath,TestGoFiles,XTestGoFiles", "./...")
	proc.Group(cmd, 5*time.Second)
	cmd.Dir = root
	cmd.Env = goEnv("GOFLAGS=-mod=readonly", "GOWORK=off")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list: %v", err)
	}
	// This package is among them only when go list ran over the module.
	self := false
	for dec := json.NewDecoder(bytes.NewReader(out)); dec.More(); {
		var p struct {
			ImportPath                string
			TestGoFiles, XTestGoFiles []string
		}
		if err := dec.Decode(&p); err != nil {
			t.Fatal(err)
		}
		self = self || p.ImportPath == module+"/internal/check/archcheck"
		if len(p.TestGoFiles)+len(p.XTestGoFiles) == 0 {
			t.Errorf("%s has no tests: every package is tested, so the coverage gate measures it", p.ImportPath)
		}
	}
	if !self {
		t.Fatalf("go list, in %s, didn't list %s/internal/check/archcheck: it didn't list the module's packages", root, module)
	}
}
