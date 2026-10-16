package archcheck

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// never are links some packages must never make, through anything they
// link, each with why: what the Security standard says, held by the
// compiler's own view of the build.
var never = []struct {
	pkgs, links []string
	why         string
}{
	{
		pkgs:  []string{"internal/agy", "internal/run", "internal/worker"},
		links: []string{"internal/githubapp", "internal/githubauth", "internal/app", "internal/publish", "internal/flow"},
		why:   "the agent, its run and the worker's loop never hold GitHub access: the worker reads the tree, and only the orchestrator, or a person by hand, publishes",
	},
	{
		pkgs:  []string{"internal/page"},
		links: []string{"internal/githubapp", "internal/githubauth", "internal/app", "internal/gitx", "internal/agy", "internal/run", "internal/proc", "os/exec"},
		why:   "the page acts only through the functions serve gives it: it reaches no GitHub, runs no git, agent or program, of itself",
	},
	{
		pkgs:  []string{"internal/task", "internal/store", "internal/queue", "internal/repoconfig", "internal/ghname"},
		links: []string{"internal/proc", "os/exec"},
		why:   "the data packages start no program",
	},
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
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(gocmd, "list", "-json=ImportPath,TestGoFiles,XTestGoFiles", "./...")
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "GOFLAGS=-mod=readonly", "GOWORK=off")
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
		self = self || p.ImportPath == module+"/internal/archcheck"
		if len(p.TestGoFiles)+len(p.XTestGoFiles) == 0 {
			t.Errorf("%s has no tests: every package is tested, so the coverage gate measures it", p.ImportPath)
		}
	}
	if !self {
		t.Fatalf("go list, in %s, didn't list %s/internal/archcheck: it didn't list the module's packages", root, module)
	}
}
