package worker

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/agy"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/lock"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/worker/seatbelt"
)

func testLayout(t *testing.T) layout.Layout {
	t.Helper()
	root := t.TempDir()
	l, err := layout.New(filepath.Join(root, "work"), filepath.Join(root, "state"))
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func TestTheAgentRunsWithTheTasksModelAndSchemaAndTheReposEnv(t *testing.T) {
	t.Parallel()
	w := Worker{Layout: testLayout(t), Sandbox: true}
	cfg := repoconfig.Config{Model: "repo-model", Env: map[string]string{"A": "1", "B": "two"}}
	// The task's model, then the repo's, then the default.
	for _, c := range []struct {
		taskModel, cfgModel, want string
	}{{"task-model", "repo-model", "task-model"}, {"", "repo-model", "repo-model"}, {"", "", task.DefaultModel}} {
		cfg.Model = c.cfgModel
		r, err := w.agent(task.Task{Kind: task.KindNew, Budget: task.Budget{Model: c.taskModel, AgentTimeout: task.Duration(7 * time.Minute)}}, cfg, 1, MaxConcurrency)
		if err != nil {
			t.Fatal(err)
		}
		if r.Model != c.want || r.Bin != "agy" || !r.Sandbox || r.Timeout != 7*time.Minute {
			t.Errorf("agent() = %+v; want model %s", r, c.want)
		}
	}
	r, err := w.agent(task.Task{Kind: task.KindNew}, cfg, 1, MaxConcurrency)
	if err != nil {
		t.Fatal(err)
	}
	env := slices.Clone(r.Env)
	slices.Sort(env)
	if !slices.Equal(env, []string{"A=1", "B=two"}) {
		t.Errorf("the agent's env = %q", env)
	}
	if b, err := os.ReadFile(r.SchemaPath); err != nil || string(b) != agy.ReportSchema || filepath.Base(r.SchemaPath) != "slot-1-agent-report.json" {
		t.Errorf("a change's schema = %s, %v", r.SchemaPath, err)
	}
	// A fix round reports by the resolve schema.
	r, err = w.agent(task.Task{Kind: task.KindResolve}, cfg, 1, MaxConcurrency)
	if err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(r.SchemaPath); err != nil || string(b) != agy.ResolveSchema || filepath.Base(r.SchemaPath) != "slot-1-agent-report-resolve.json" {
		t.Errorf("a fix round's schema = %s, %v", r.SchemaPath, err)
	}
	if info, err := os.Stat(filepath.Dir(r.SchemaPath)); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("the schemas' folder = %v, %v; want it private", info, err)
	}
}

func TestExecuteRefusesWhenAllAgentSlotsAreBusy(t *testing.T) {
	t.Parallel()
	w := Worker{Layout: testLayout(t)}
	for i := 1; i <= MaxConcurrency; i++ {
		slot, rel, err := lock.AcquireSlot(w.locks(), "agent", MaxConcurrency)
		if err != nil || slot != i {
			t.Fatalf("AcquireSlot(%d) = %d, %v", i, slot, err)
		}
		t.Cleanup(rel)
	}
	if _, err := w.Execute(context.Background(), task.Task{ID: "t1"}, repoconfig.Config{}); !errors.Is(err, lock.ErrBusy) || !strings.Contains(err.Error(), "agent slots are busy") {
		t.Fatalf("Execute() with all agent slots held = %v", err)
	}
}

func TestTheSandboxKeepsTheChecksFromTheOwnersSecrets(t *testing.T) {
	t.Parallel()
	if !seatbelt.Available() {
		t.Skip("no Seatbelt here")
	}
	secret := filepath.Join(t.TempDir(), "github-user.json")
	w := Worker{Layout: testLayout(t), Secrets: []string{secret}, MoreSecrets: func() ([]string, error) { return []string{"/more/secret"}, nil }}
	wrap, err := w.sandboxForSlot(1, MaxConcurrency)
	if err != nil || wrap == nil {
		t.Fatalf("sandboxForSlot() = %v, nil %v", err, wrap == nil)
	}
	argv, err := wrap([]string{"npm", "test"})
	if err != nil || !strings.HasSuffix(argv[0], "sandbox-exec") || !slices.Contains(argv, "npm") {
		t.Fatalf("the sandboxed command = %q, %v", argv, err)
	}
	joined := strings.Join(argv, " ")
	if !strings.Contains(joined, secret) || !strings.Contains(joined, "/more/secret") {
		t.Errorf("the sandbox's profile leaves out a secret: %s", joined)
	}
}
