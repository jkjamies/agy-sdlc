package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/doctor"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/page"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/platform/queue"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/publisher/flow"
)

func TestRepoSetAndApplyRepoLimitsMaxVerifies(t *testing.T) {
	t.Parallel()
	var b repoconfig.Budget
	var sp repoconfig.Spend
	if err := applyRepoLimits(page.RepoForm{MaxVerifies: "0"}, &b, &sp); err != nil {
		t.Fatalf("applyRepoLimits(0) error = %v", err)
	}
	if b.MaxVerifies == nil || *b.MaxVerifies != 0 {
		t.Fatalf("MaxVerifies = %v, want 0", b.MaxVerifies)
	}
	var rs page.RepoState
	fillRepoOverrideState(&rs, githubRepo{Budget: b})
	if rs.MaxVerifies != "0" {
		t.Fatalf("RepoState.MaxVerifies = %q, want 0", rs.MaxVerifies)
	}
	if err := applyRepoLimits(page.RepoForm{MaxVerifies: "4"}, &b, &sp); err == nil {
		t.Fatal("applyRepoLimits(4) succeeded, want error")
	}
	if err := applyRepoLimits(page.RepoForm{MaxVerifies: ""}, &b, &sp); err != nil || b.MaxVerifies != nil {
		t.Fatalf("applyRepoLimits(empty) = %v, %v; want nil", err, b.MaxVerifies)
	}
}

func TestShowDescribesVerifyProgressAndLeftDetails(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	prog := flow.Progress{
		TaskID:        "T-1",
		StartedAt:     now.Add(-time.Minute),
		UpdatedAt:     now,
		Round:         1,
		Stage:         string(task.StageVerify),
		VerifiesUsed:  1,
		MaxVerifies:   2,
		VerifyAttempt: 1,
		VerifyPhase:   "running",
		VerifyMessage: "Testing login",
		VerifySeconds: 15,
	}
	out := describeProgressPassFor(store.Record{ID: "T-1"}, prog, queue.Snapshot{}, now, 1)
	for _, want := range []string{"Verify attempt: #1 (running): Testing login", "verifies:    1 / 2"} {
		if !strings.Contains(out, want) {
			t.Errorf("describeProgressPassFor missing %q:\n%s", want, out)
		}
	}
	left := flow.Left{
		TaskID:        "T-1",
		Outcome:       "ready_for_pr",
		VerifiesUsed:  2,
		VerifySeconds: 45,
		VerifyLogAt:   "/tmp/verify-2.ndjson",
		VerifySummary: &task.VerifySummary{
			Status:          task.VerifyStatusBugs,
			RunID:           "run-9",
			ReportURL:       "https://app.coderabbit.ai/verify/runs/run-9",
			ScenariosTotal:  1,
			ScenariosFailed: 1,
			Summary:         "Login failed",
			Reason:          "1 unresolved bug",
			Bugs:            []task.VerifyBugSummary{{Severity: "high", Scenario: "Login", Title: "401"}},
			Blockers:        []task.VerifyBlockerSummary{{Scenario: "Seed", Title: "Missing fixture"}},
		},
	}
	desc := describeLeft("T-1", store.Run{TaskID: "T-1", FinishedAt: now}, left)
	for _, want := range []string{"CodeRabbit Verify:", "runs: 2 (45s)", "status: bugs", "run_id: run-9", "bug [high] Login: 401", "blocker Seed: Missing fixture", "log: /tmp/verify-2.ndjson"} {
		if !strings.Contains(desc, want) {
			t.Errorf("describeLeft missing %q:\n%s", want, desc)
		}
	}
	pl := pageLeft(left)
	if pl.VerifiesUsed != 2 || pl.VerifySummary == nil || pl.VerifySummary.RunID != "run-9" {
		t.Fatalf("pageLeft = %+v", pl)
	}

	// Multi-pass fallback duration sums include VerifySeconds for stage and unarchived worker runs.
	runs := []store.Run{
		{Stage: store.StagePlan, Outcome: "planned", Rounds: 1, AgentSeconds: 10, CheckSeconds: 5, ReviewSeconds: 5, VerifySeconds: 20},
		{TaskID: "T-1", Stage: store.StageRun, Outcome: "ready_for_pr", Rounds: 1, AgentSeconds: 10, CheckSeconds: 10, ReviewSeconds: 10, VerifySeconds: 30},
	}
	gotMP := describeMultiPass(store.Record{ID: "T-1"}, runs, nil, nil, now)
	if !strings.Contains(gotMP, "1m40s") {
		t.Errorf("describeMultiPass fallback duration missing VerifySeconds (want 1m40s):\n%s", gotMP)
	}
}

type fakeCodeRabbitCLI struct {
	AuthOut        string `json:"auth_out"`
	AuthCode       int    `json:"auth_code"`
	VerifyHelpOut  string `json:"verify_help_out"`
	VerifyHelpErr  string `json:"verify_help_err"`
	VerifyHelpCode int    `json:"verify_help_code"`
}

func runFakeCodeRabbitCLI(args []string) int {
	var fixturePath string
	if filepath.IsAbs(os.Args[0]) {
		p := filepath.Join(filepath.Dir(os.Args[0]), "coderabbit.fixture.json")
		if _, err := os.Stat(p); err == nil {
			fixturePath = p
		}
	}
	if fixturePath == "" {
		for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
			p := filepath.Join(dir, "coderabbit.fixture.json")
			if _, err := os.Stat(p); err == nil {
				fixturePath = p
				break
			}
		}
	}
	if fixturePath == "" {
		return 1
	}
	b, err := os.ReadFile(fixturePath)
	if err != nil {
		return 1
	}
	var fix fakeCodeRabbitCLI
	if err := json.Unmarshal(b, &fix); err != nil {
		return 1
	}
	if len(args) >= 1 && args[0] == "auth" {
		fmt.Print(fix.AuthOut)
		return fix.AuthCode
	}
	if len(args) >= 2 && args[0] == "verify" && args[1] == "--help" {
		fmt.Print(fix.VerifyHelpOut)
		fmt.Fprint(os.Stderr, fix.VerifyHelpErr)
		return fix.VerifyHelpCode
	}
	return 1
}

func writeFakeCodeRabbitFixture(t *testing.T, binDir string, fix fakeCodeRabbitCLI) {
	t.Helper()
	raw, err := json.Marshal(fix)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(binDir, "coderabbit.fixture.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestDoctorCodeRabbitChecksVerifySupportWhenReviewOff(t *testing.T) {
	dir := t.TempDir()
	binDir := filepath.Join(dir, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(exe, filepath.Join(binDir, "coderabbit")); err != nil {
		t.Fatal(err)
	}
	writeFakeCodeRabbitFixture(t, binDir, fakeCodeRabbitCLI{
		AuthOut:       "{\"authenticated\":true}\n",
		VerifyHelpOut: "Usage: coderabbit verify --agent --base-commit <sha>\n",
	})
	t.Setenv("PATH", binDir+":"+os.Getenv("PATH"))
	orchPath := filepath.Join(dir, "orchestrator.json")
	cfgJSON := `{"github":[{"repo":"demo","off":true,"clone_url":"git@github.com:o/demo.git","base_branch":"main","coderabbit_off":true,"coderabbit_verify":true}]}`
	if err := os.WriteFile(orchPath, []byte(cfgJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	e := &env{orchPath: orchPath}
	rs := e.codeRabbitChecks(context.Background())
	if len(rs) != 3 || rs[2].Name != "coderabbit verify" || rs[2].Status != doctor.OK {
		t.Fatalf("codeRabbitChecks = %+v; want 3 OK results including coderabbit verify", rs)
	}
	// Unsupported verify subcommand reports a failing coderabbit verify check.
	writeFakeCodeRabbitFixture(t, binDir, fakeCodeRabbitCLI{
		AuthOut:        "{\"authenticated\":true}\n",
		VerifyHelpErr:  "unknown command verify\n",
		VerifyHelpCode: 1,
	})
	rsOld := e.codeRabbitChecks(context.Background())
	if len(rsOld) != 3 || rsOld[2].Name != "coderabbit verify" || rsOld[2].Status != doctor.Fail {
		t.Fatalf("codeRabbitChecks(old CLI) = %+v; want failing coderabbit verify", rsOld)
	}
}
