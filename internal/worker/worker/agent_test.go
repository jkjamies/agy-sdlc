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

	"github.com/jkjamies/agy-sdlc/internal/platform/agentrt"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/lock"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/worker/seatbelt"
)

type stubAgent struct {
	spec agentrt.AgentSpec
}

func (a stubAgent) Run(context.Context, string, string, string) (agentrt.Run, error) {
	return agentrt.Run{}, nil
}

func (a stubAgent) Resolve(context.Context, string) (agentrt.Model, error) {
	return agentrt.Model{}, nil
}

func stubFactory(spec agentrt.AgentSpec) (agentrt.Agent, error) {
	if spec.Slots < 1 || spec.Slot < 1 || spec.Slot > spec.Slots {
		return nil, errors.New("invalid slot")
	}
	return stubAgent{spec: spec}, nil
}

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
	w := Worker{Layout: testLayout(t), Sandbox: true, NewAgent: stubFactory}
	cfg := repoconfig.Config{Model: "repo-model", Env: map[string]string{"A": "1", "B": "two"}}
	// The task's model, then the repo's, then the default.
	for _, c := range []struct {
		taskModel, cfgModel, want string
	}{{"task-model", "repo-model", "task-model"}, {"", "repo-model", "repo-model"}, {"", "", task.DefaultModel}} {
		cfg.Model = c.cfgModel
		ag, err := w.newAgent(task.Task{Kind: task.KindNew, Budget: task.Budget{Model: c.taskModel, AgentTimeout: task.Duration(7 * time.Minute)}}, cfg, 1, MaxConcurrency, nil)
		if err != nil {
			t.Fatal(err)
		}
		spec := ag.(stubAgent).spec
		if spec.Model() != c.want || !spec.Sandbox || time.Duration(spec.Task.Budget.AgentTimeout) != 7*time.Minute {
			t.Errorf("newAgent() = %+v; want model %s", spec, c.want)
		}
	}
	ag, err := w.newAgent(task.Task{Kind: task.KindNew}, cfg, 1, MaxConcurrency, nil)
	if err != nil {
		t.Fatal(err)
	}
	spec := ag.(stubAgent).spec
	if spec.Config.Env["A"] != "1" || spec.Config.Env["B"] != "two" {
		t.Errorf("the agent's env = %v", spec.Config.Env)
	}
	if b, err := os.ReadFile(spec.SchemaPath); err != nil || string(b) != agentrt.ReportSchema || filepath.Base(spec.SchemaPath) != "slot-1-agent-report.json" {
		t.Errorf("a change's schema = %s, %v", spec.SchemaPath, err)
	}
	// A fix round reports by the resolve schema.
	ag, err = w.newAgent(task.Task{Kind: task.KindResolve}, cfg, 1, MaxConcurrency, nil)
	if err != nil {
		t.Fatal(err)
	}
	spec = ag.(stubAgent).spec
	if b, err := os.ReadFile(spec.SchemaPath); err != nil || string(b) != agentrt.ResolveSchema || filepath.Base(spec.SchemaPath) != "slot-1-agent-report-resolve.json" {
		t.Errorf("a fix round's schema = %s, %v", spec.SchemaPath, err)
	}
	if info, err := os.Stat(filepath.Dir(spec.SchemaPath)); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("the schemas' folder = %v, %v; want it private", info, err)
	}
	// Missing NewAgent factory fails closed.
	wNoFactory := Worker{Layout: testLayout(t)}
	if _, err := wNoFactory.newAgent(task.Task{Kind: task.KindNew}, cfg, 1, MaxConcurrency, nil); err == nil {
		t.Fatal("newAgent() with nil NewAgent succeeded, want error")
	}
	// Unwritable schemas directory and schema file paths return errors.
	badDirLayout := testLayout(t)
	if err := os.WriteFile(filepath.Join(badDirLayout.State, "schemas"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := (Worker{Layout: badDirLayout, NewAgent: stubFactory}).newAgent(task.Task{Kind: task.KindNew}, cfg, 1, MaxConcurrency, nil); err == nil {
		t.Fatal("newAgent() with file at schemas path succeeded, want error")
	}
	badFileLayout := testLayout(t)
	if err := os.MkdirAll(filepath.Join(badFileLayout.State, "schemas", "slot-1-agent-report.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := (Worker{Layout: badFileLayout, NewAgent: stubFactory}).newAgent(task.Task{Kind: task.KindNew}, cfg, 1, MaxConcurrency, nil); err == nil {
		t.Fatal("newAgent() with directory at schema file path succeeded, want error")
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
