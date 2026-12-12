package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/page"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/tickets"
	"github.com/jkjamies/agy-sdlc/internal/platform/queue"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/publisher/flow"
)

// leftOutputs writes what a failed run of task id leaves in e's outputs,
// and says where.
func leftOutputs(t *testing.T, e *env, id string) string {
	t.Helper()
	dirs, err := e.dirs()
	if err != nil {
		t.Fatal(err)
	}
	out := dirs.Outputs.For(id).Out
	res := task.Result{TaskID: id, Outcome: task.NeedsHuman, Reason: "the checks failed", AgentSummary: "Fixed the parser.", Patch: "change.patch",
		Rounds: []task.Round{{N: 1, Checks: []task.CheckResult{{Name: "build", OK: true, Seconds: 12.4, Log: "logs/round-1-build.log"}, {Name: "test", Seconds: 41, Log: "logs/round-1-test.log"}},
			Review: &task.Review{Log: "review-1.ndjson"}}}}
	b, _ := json.Marshal(res)
	for name, body := range map[string]string{
		"result.json": string(b),
		// The worker's text, which could drive a terminal.
		"change.patch":          "diff --git a/x.go b/x.go\n+\tindented\x1b[31m\n",
		"logs/round-1-test.log": "--- FAIL: TestParse\x1b]0;title\x07\n",
		"logs/review-1.ndjson":  `{"type":"finding","severity":"major","fileName":"x.go","startLine":3,"title":"off by one"}` + "\n",
	} {
		p := filepath.Join(out, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return out
}

func TestShowAndThePageShowWhatARunLeft(t *testing.T) {
	e, o, q, table := pageEnv(t)
	finished := time.Date(2026, 10, 16, 15, 4, 0, 0, time.UTC)
	rec := store.Record{ID: "KW-3", State: store.Waiting, Ticket: tickets.Ticket{Key: "KW-3", Repo: "demo"},
		Runs: []store.Run{{TaskID: "KW-3", FinishedAt: finished}}}
	if err := table.Put(rec); err != nil {
		t.Fatal(err)
	}
	out := leftOutputs(t, e, "KW-3")
	flags := append(cliFlags(e), "--outputs", e.outputs, "--queue", filepath.Join(t.TempDir(), "queue"))
	got, code, err := printed(t, showCmd, append([]string{"kw-3"}, flags...)...)
	if code != 0 || err != nil {
		t.Fatalf("show = %d, %v", code, err)
	}
	for _, want := range []string{
		"KW-3's last run, of KW-3, finished " + finished.Local().Format("2006-01-02 15:04") + ".",
		"Outcome: needs_human\n", "Why: the checks failed\n", "The agent's summary: Fixed the parser.\n",
		"  passed  build, in 12s\n", "  FAILED  test, in 41s\n",
		"The end of test's log, at " + filepath.Join(out, "logs", "round-1-test.log") + ":\n--- FAIL: TestParse]0;title\n",
		"  major     x.go:3  off by one\n",
		// The patch last, its tabs kept.
		"The patch, whole at " + filepath.Join(out, "change.patch") + ":\ndiff --git a/x.go b/x.go\n+\tindented[31m\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("show lacks %q, printing:\n%s", want, got)
		}
	}
	if strings.ContainsAny(got, "\x1b\x07") {
		t.Errorf("show printed the worker's control characters: %q", got)
	}
	// The page reads the same outputs.
	stop, err := e.startPage("127.0.0.1:0", o, q, &passStatus{}, make(chan func() bool, 1), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	link, err := readSecret(filepath.Join(e.stateRoot, pageURLFile))
	if err != nil {
		t.Fatal(err)
	}
	if code, body := get(t, link+"api/records/KW-3", ""); code != http.StatusOK || !strings.Contains(body, "the checks failed") || !strings.Contains(body, "x.go:3") {
		t.Fatalf("GET what KW-3 left = %d:\n%s", code, body)
	}
}

func TestShowSaysWhyItHasNothingToShow(t *testing.T) {
	e, _, _, table := pageEnv(t)
	for _, r := range []store.Record{
		{ID: "KW-3", State: store.Waiting, Ticket: tickets.Ticket{Key: "KW-3"}},
		{ID: "KW-4", State: store.Waiting, Ticket: tickets.Ticket{Key: "KW-4"}, Runs: []store.Run{{TaskID: "KW-4"}}},
	} {
		if err := table.Put(r); err != nil {
			t.Fatal(err)
		}
	}
	flags := append(cliFlags(e), "--outputs", e.outputs, "--queue", filepath.Join(t.TempDir(), "queue"))
	for name, c := range map[string]struct {
		args []string
		want string
	}{
		"no ID":             {nil, showUsage},
		"two IDs":           {[]string{"KW-3", "KW-4"}, showUsage},
		"no such record":    {[]string{"KW-99"}, "no record KW-99"},
		"no record's ID":    {[]string{"../x"}, "record ID"},
		"no run yet":        {[]string{"KW-3"}, "KW-3 has no finished run to show yet"},
		"no outputs":        {[]string{"KW-4"}, "what KW-4's last run left can't be read"},
		"a flag show lacks": {[]string{"KW-3", "--patch"}, "not defined: -patch"},
	} {
		if code, err := showCmd(append(c.args, flags...)); code == 0 || err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: show = %d, %v; want %q", name, code, err, c.want)
		}
	}
}

func TestThePageGetsAllThatShowPrints(t *testing.T) {
	l := flow.Left{
		TaskID:  "KW-3",
		Outcome: "needs_human",
		Reason:  "r",
		Summary: "s",
		Rounds: []flow.RoundSummary{{
			N:      1,
			Checks: []flow.LeftCheck{{Name: "test", Seconds: 41.5}},
			Failed: "test",
			Tail:   "t",
			TailAt: "/x/logs/round-1-test.log",
			Review: &flow.LeftReview{
				Seconds:  12,
				Blocking: 1,
				Findings: []flow.LeftFinding{
					{Severity: "major", File: "x.go", Title: "off", Line: 3},
					{Severity: "major", File: "q.go", Title: "Question: check?", Line: 9, Question: true},
				},
			},
		}},
		Steps:    "st",
		StepsAt:  "/x/logs/agent-1.steps.log",
		Patch:    "p",
		PatchCut: true,
		PatchAt:  "/x/change.patch",
		Missing:  []string{"the review's log"},
	}
	want := page.RunLeft{
		TaskID:  "KW-3",
		Outcome: "needs_human",
		Reason:  "r",
		Summary: "s",
		Rounds: []page.RoundSummary{{
			N:      1,
			Checks: []page.LeftCheck{{Name: "test", Took: 41500 * time.Millisecond}},
			Failed: "test",
			Tail:   "t",
			TailAt: "/x/logs/round-1-test.log",
			Review: &page.LeftReview{
				Seconds:  12,
				Blocking: 1,
				Findings: []page.LeftFinding{
					{Severity: "major", File: "x.go", Title: "off", Line: 3},
					{Severity: "major", File: "q.go", Title: "Question: check?", Line: 9, Question: true},
				},
			},
		}},
		Steps:    "st",
		StepsAt:  "/x/logs/agent-1.steps.log",
		Patch:    "p",
		PatchCut: true,
		PatchAt:  "/x/change.patch",
		Missing:  []string{"the review's log"},
	}
	if got := pageLeft(l); !reflect.DeepEqual(got, want) {
		t.Fatalf("pageLeft() = %+v\nwant %+v", got, want)
	}
}

func TestShowPrintsAgentStepsAndWithholdsSecrets(t *testing.T) {
	e, o, q, table := pageEnv(t)
	finished := time.Date(2026, 10, 16, 16, 0, 0, 0, time.UTC)
	rec := store.Record{ID: "KW-8", State: store.Waiting, Ticket: tickets.Ticket{Key: "KW-8", Repo: "demo"},
		Runs: []store.Run{{TaskID: "KW-8", FinishedAt: finished}}}
	if err := table.Put(rec); err != nil {
		t.Fatal(err)
	}
	dirs, err := e.dirs()
	if err != nil {
		t.Fatal(err)
	}
	out := dirs.Outputs.For("KW-8").Out
	if err := os.MkdirAll(filepath.Join(out, "logs"), 0o700); err != nil {
		t.Fatal(err)
	}
	resBytes, _ := json.Marshal(task.Result{
		TaskID: "KW-8", Outcome: task.Failed, Reason: "agent run untrusted: agy stalled for 20m0s without output",
		Rounds: []task.Round{{N: 1, AgentLog: "logs/agent-1.steps.log"}},
	})
	if err := os.WriteFile(filepath.Join(out, "result.json"), resBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	stepPath := filepath.Join(out, "logs", "agent-1.steps.log")
	if err := os.WriteFile(stepPath, []byte("[+0.1s] init\n[+1200.0s] result stalled=20m0s\x1b[31m\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	flags := append(cliFlags(e), "--outputs", e.outputs, "--queue", filepath.Join(t.TempDir(), "queue"))
	got, code, err := printed(t, showCmd, append([]string{"kw-8"}, flags...)...)
	if code != 0 || err != nil {
		t.Fatalf("show = %d, %v", code, err)
	}
	wantStep := "The end of the agent's step log, at " + stepPath + ":\n[+0.1s] init\n[+1200.0s] result stalled=20m0s[31m\n"
	if !strings.Contains(got, wantStep) || strings.Contains(got, "\x1b") {
		t.Fatalf("show step output:\n%s\nwant %q", got, wantStep)
	}

	leak := "ghp_" + strings.Repeat("a1B2", 9)
	if err := os.WriteFile(stepPath, []byte("[+0.1s] step \""+leak+"\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, code, err = printed(t, showCmd, append([]string{"kw-8"}, flags...)...)
	if code != 0 || err != nil {
		t.Fatalf("show with secret = %d, %v", code, err)
	}
	if strings.Contains(got, leak) || !strings.Contains(got, "(withheld: it looked like it held a credential)") {
		t.Fatalf("show leaked or omitted withheld notice:\n%s", got)
	}

	stop, err := e.startPage("127.0.0.1:0", o, q, &passStatus{}, make(chan func() bool, 1), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	link, err := readSecret(filepath.Join(e.stateRoot, pageURLFile))
	if err != nil {
		t.Fatal(err)
	}
	if code, body := get(t, link+"api/records/KW-8", ""); code != http.StatusOK || strings.Contains(body, leak) || !strings.Contains(body, "withheld: it looked like it held a credential") {
		t.Fatalf("GET api/records/KW-8 redaction check failed: status=%d leaked=%v withheldNotice=%v", code, strings.Contains(body, leak), strings.Contains(body, "withheld: it looked like it held a credential"))
	}
}

func TestListAndShowLiveProgressAndMultiRoundHistory(t *testing.T) {
	e, o, q, table := pageEnv(t)
	now := time.Now().UTC().Truncate(time.Second)
	for _, rec := range []store.Record{
		{ID: "KW-10", State: store.Queued, Updated: now, Ticket: tickets.Ticket{Key: "KW-10", Repo: "demo"}, Task: task.Task{ID: "KW-10"}, Reason: "approved by the owner; handed to the worker"},
		{ID: "KW-11", State: store.Fixing, PR: 14, Updated: now, Ticket: tickets.Ticket{Key: "KW-11", Repo: "demo"}, Task: task.Task{ID: "KW-11-r2"}, Reason: "handed to the worker, continuing from the last run's patch"},
		{ID: "KW-12", State: store.Found, Updated: now, Ticket: tickets.Ticket{Key: "KW-12", Repo: "demo"}, Reason: "found"},
		{ID: "KW-13", State: store.Waiting, Updated: now, Ticket: tickets.Ticket{Key: "KW-13", Repo: "demo"}, Runs: []store.Run{{TaskID: "KW-13", FinishedAt: now}}},
	} {
		if err := table.Put(rec); err != nil {
			t.Fatal(err)
		}
	}
	dirs, err := e.dirs()
	if err != nil {
		t.Fatal(err)
	}

	// Claim KW-10 and KW-11-r2 in queue.
	if err := q.Push(task.Task{ID: "KW-10", Kind: task.KindNew, Repo: "demo"}); err != nil {
		t.Fatal(err)
	}
	if _, _, ok, err := q.Claim(); err != nil || !ok {
		t.Fatalf("Claim KW-10 = %v, %v", ok, err)
	}
	if err := q.Push(task.Task{ID: "KW-11-r2", Kind: task.KindResolve, Repo: "demo"}); err != nil {
		t.Fatal(err)
	}
	if _, _, ok, err := q.Claim(); err != nil || !ok {
		t.Fatalf("Claim KW-11-r2 = %v, %v", ok, err)
	}

	stepAgent := 264
	p10 := task.Progress{
		TaskID: "KW-10", Repo: "demo", StartedAt: now.Add(-41 * time.Minute), UpdatedAt: now.Add(-73 * time.Second),
		MaxDuration: 3 * time.Hour, Round: 4, MaxRounds: 5, ReviewsUsed: 1, CheckFixes: 1, MaxCheckFixes: 4,
		TotalTokens: 12000, MaxTokens: 100000, Usage: task.Usage{Input: 10000, Output: 2000}, Stage: task.StageAgent, AgentReason: `fixing check "vet"`,
		StepIndex: &stepAgent, StepTool: "edit_file", StepBreadcrumb: "step 264 edit_file main.go",
		ActiveLog: "logs/agent-4.steps.log",
		Rounds:    []task.RoundSummary{{N: 1, AgentSeconds: 30, Tokens: 3000, Usage: task.Usage{Input: 2500, Output: 500}, Verdict: "check vet failed"}},
	}
	b10, _ := json.Marshal(p10)
	out10 := dirs.Outputs.For("KW-10").Out
	if err := os.MkdirAll(filepath.Join(out10, "logs"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(out10, "progress.json"), b10, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(out10, "logs", "agent-4.steps.log"), []byte("[+1.0s] step 264 edit_file main.go\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Continue run staged in out.stage for KW-11-r2.
	p11 := task.Progress{
		TaskID: "KW-11-r2", Repo: "demo", Resume: true, StartedAt: now.Add(-10 * time.Minute), UpdatedAt: now.Add(-10 * time.Minute),
		MaxDuration: 3 * time.Hour, Round: 5, ReviewsUsed: 1, TotalTokens: 4000, MaxTokens: 100000, Usage: task.Usage{Input: 3500, Output: 500},
		Stage: task.StageReview, ReviewAttempt: 2, ActiveLog: "logs/review-5.ndjson",
		ReviewFindings: []task.ProgressFinding{{Severity: "major", File: "x.go", Line: 7, Title: "nil check"}},
	}
	b11, _ := json.Marshal(p11)
	stage11 := filepath.Join(dirs.Outputs.For("KW-11-r2").State, "out.stage")
	if err := os.MkdirAll(filepath.Join(stage11, "logs"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stage11, "progress.json"), b11, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stage11, "logs", "review-5.ndjson"), []byte(`{"type":"finding"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Live PlanProgress for KW-12.
	stepPlan := 5
	pp12 := task.PlanProgress{
		RecordID: "KW-12", Stage: "triaging", StartedAt: now.Add(-time.Minute), UpdatedAt: now,
		StepLog: "kw-12-triage.steps.log", StepIndex: &stepPlan, StepTool: "read_file", StepBreadcrumb: "step 5 read_file go.mod",
	}
	b12, _ := json.Marshal(pp12)
	plansDir := filepath.Join(dirs.Outputs.State, "plans")
	if err := os.MkdirAll(plansDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(plansDir, "kw-12.progress.json"), b12, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(plansDir, "kw-12-triage.steps.log"), []byte("[+1.0s] step 5 read_file go.mod\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Finished multi-round output for KW-13.
	out13 := dirs.Outputs.For("KW-13").Out
	if err := os.MkdirAll(out13, 0o700); err != nil {
		t.Fatal(err)
	}
	res13, _ := json.Marshal(task.Result{
		TaskID: "KW-13", Outcome: task.NeedsHuman, Reason: "minor fixes",
		Rounds: []task.Round{
			{N: 1, AgentSeconds: 12, Verdict: "check vet failed"},
			{N: 2, AgentSeconds: 20, Verdict: "review complete"},
		},
	})
	if err := os.WriteFile(filepath.Join(out13, "result.json"), res13, 0o600); err != nil {
		t.Fatal(err)
	}

	flags := append(cliFlags(e), "--outputs", e.outputs, "--queue", filepath.Join(t.TempDir(), "queue"))
	listOut, code, err := printed(t, listCmd, flags...)
	if code != 0 || err != nil {
		t.Fatalf("list = %d, %v", code, err)
	}
	for _, want := range []string{
		`round 4 · agent step 264 edit_file`,
		`fixing check "vet"`,
		`round 5 · review #2`,
		`/3h · continue`,
		`1 finding(s)`,
		`triaging · step 5 read_file`,
	} {
		if !strings.Contains(listOut, want) {
			t.Errorf("list missing %q:\n%s", want, listOut)
		}
	}
	if strings.Contains(listOut, "approved by the owner; handed to the worker") {
		t.Errorf("list showed static handoff note instead of live progress:\n%s", listOut)
	}

	// show KW-10 succeeds without a finished run and shows budgets, rounds, tail.
	show10, code, err := printed(t, showCmd, append([]string{"KW-10"}, flags...)...)
	if code != 0 || err != nil {
		t.Fatalf("show KW-10 = %d, %v", code, err)
	}
	for _, want := range []string{"Current run of KW-10", "Budgets:", "tokens:      12000 / 100000", "Rounds (1..N):", "step 264 edit_file main.go"} {
		if !strings.Contains(show10, want) {
			t.Errorf("show KW-10 missing %q:\n%s", want, show10)
		}
	}

	// show KW-12 renders active planning pass.
	show12, code, err := printed(t, showCmd, append([]string{"KW-12"}, flags...)...)
	if code != 0 || err != nil {
		t.Fatalf("show KW-12 = %d, %v", code, err)
	}
	if !strings.Contains(show12, "Current planning pass of KW-12") || !strings.Contains(show12, "read_file go.mod") {
		t.Errorf("show KW-12 unexpected:\n%s", show12)
	}

	// show KW-13 prints finished Rounds (1..N) timeline.
	show13, code, err := printed(t, showCmd, append([]string{"KW-13"}, flags...)...)
	if code != 0 || err != nil {
		t.Fatalf("show KW-13 = %d, %v", code, err)
	}
	if !strings.Contains(show13, "Rounds (1..N):") || !strings.Contains(show13, "round 1 ") || !strings.Contains(show13, "round 2 ") {
		t.Errorf("show KW-13 missing Rounds (1..N):\n%s", show13)
	}

	// show falls back to live planning progress when a record has prior Runs without result.json.
	rec14 := store.Record{
		ID: "KW-14", State: store.Triaged, Updated: now, Ticket: tickets.Ticket{Key: "KW-14", Repo: "demo"},
		Runs: []store.Run{{TaskID: "KW-14", FinishedAt: now}},
	}
	if err := table.Put(rec14); err != nil {
		t.Fatal(err)
	}
	b14, err := json.Marshal(task.PlanProgress{RecordID: "KW-14", Stage: "planning", StartedAt: now.Add(-time.Minute), UpdatedAt: now})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(plansDir, "kw-14.progress.json"), b14, 0o600); err != nil {
		t.Fatal(err)
	}
	show14, code, err := printed(t, showCmd, append([]string{"KW-14"}, flags...)...)
	if code != 0 || err != nil {
		t.Fatalf("show KW-14 = %d, %v", code, err)
	}
	if !strings.Contains(show14, "Current planning pass of KW-14") {
		t.Errorf("show KW-14 unexpected:\n%s", show14)
	}

	// Verify startPage wires Progress & PlanProgress callbacks.
	stop, err := e.startPage("127.0.0.1:0", o, q, &passStatus{}, make(chan func() bool, 1), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	link, err := readSecret(filepath.Join(e.stateRoot, pageURLFile))
	if err != nil {
		t.Fatal(err)
	}
	if code, body := get(t, link+"api/records/KW-11", ""); code != http.StatusOK || !strings.Contains(body, "out.stage (Continue)") || !strings.Contains(body, "nil check") {
		t.Fatalf("GET api/records/KW-11 = %d:\n%s", code, body)
	}
	if code, body := get(t, link+"api/records/KW-12", ""); code != http.StatusOK || !strings.Contains(body, `"livePlan"`) {
		t.Fatalf("GET api/records/KW-12 = %d:\n%s", code, body)
	}
}

func TestShowSelectsLatestWorkerRunIgnoringTrailingStageRuns(t *testing.T) {
	e, _, _, table := pageEnv(t)
	finished := time.Date(2026, 10, 16, 15, 4, 0, 0, time.UTC)
	rec := store.Record{
		ID: "KW-3", State: store.Waiting, Ticket: tickets.Ticket{Key: "KW-3", Repo: "demo"},
		Runs: []store.Run{
			{TaskID: "KW-3", Stage: "run", FinishedAt: finished},
			{Stage: "plan", FinishedAt: finished.Add(time.Minute)},
		},
	}
	if err := table.Put(rec); err != nil {
		t.Fatal(err)
	}
	_ = leftOutputs(t, e, "KW-3")
	flags := append(cliFlags(e), "--outputs", e.outputs, "--queue", filepath.Join(t.TempDir(), "queue"))
	got, code, err := printed(t, showCmd, append([]string{"KW-3"}, flags...)...)
	if code != 0 || err != nil || !strings.Contains(got, "Fixed the parser.") {
		t.Fatalf("showCmd with trailing stage run = %d, %v:\n%s", code, err, got)
	}
}

func TestShowPrintsCodeRabbitReviewsTable(t *testing.T) {
	e, _, _, table := pageEnv(t)
	finished := time.Date(2026, 10, 16, 15, 4, 0, 0, time.UTC)
	stats := task.ReviewStats{
		CLIReviews: 2,
		PRReviews:  1,
		Critical:   1,
		Major:      2,
		Minor:      3,
		Nitpick:    4,
		Accepted:   5,
		Rejected:   2,
		Escalated:  1,
	}
	rec := store.Record{
		ID: "KW-9", State: store.Merged, Ticket: tickets.Ticket{Key: "KW-9", Repo: "demo"},
		Runs:  []store.Run{{TaskID: "KW-9", Stage: "run", FinishedAt: finished, ReviewStats: task.ReviewStats{CLIReviews: 2}}},
		Total: store.Total{Runs: 1, ReviewStats: stats},
	}
	if err := table.Put(rec); err != nil {
		t.Fatal(err)
	}
	_ = leftOutputs(t, e, "KW-9")
	flags := append(cliFlags(e), "--outputs", e.outputs, "--queue", filepath.Join(t.TempDir(), "queue"))
	got, code, err := printed(t, showCmd, append([]string{"KW-9"}, flags...)...)
	if code != 0 || err != nil {
		t.Fatalf("showCmd = %d, %v", code, err)
	}
	norm := strings.Join(strings.Fields(got), " ")
	for _, want := range []string{
		"CodeRabbit reviews:",
		"cli pr total critical major minor nitpick accepted rejected escalated",
		"KW-9 2 1 3 1 2 3 4 5 2 1",
		"Fixed the parser.",
	} {
		if !strings.Contains(norm, want) {
			t.Errorf("showCmd missing %q:\n%s", want, got)
		}
	}

	// PR-only record without finished worker runs still shows CodeRabbit reviews.
	prRec := store.Record{
		ID:     "PR-10",
		State:  store.Published,
		PR:     10,
		Ticket: tickets.Ticket{Key: "o/r#10", Repo: "demo"},
		Total:  store.Total{ReviewStats: task.ReviewStats{PRReviews: 2, Major: 1}},
	}
	if err := table.Put(prRec); err != nil {
		t.Fatal(err)
	}
	gotPR, code, err := printed(t, showCmd, append([]string{"PR-10"}, flags...)...)
	if code != 0 || err != nil {
		t.Fatalf("showCmd PR-only = %d, %v", code, err)
	}
	if !strings.Contains(strings.Join(strings.Fields(gotPR), " "), "PR-10 0 2 2 0 1 0 0 0 0 0") {
		t.Errorf("showCmd PR-only output unexpected:\n%s", gotPR)
	}

	// Combined CLI and PR structured ReviewStats render in one table row.
	mixedRec := store.Record{
		ID:     "MIX-11",
		State:  store.Published,
		PR:     11,
		Ticket: tickets.Ticket{Key: "o/r#11", Repo: "demo"},
		Total: store.Total{
			ReviewStats: task.ReviewStats{CLIReviews: 5, PRReviews: 1, Major: 2, Accepted: 1},
		},
	}
	if err := table.Put(mixedRec); err != nil {
		t.Fatal(err)
	}
	gotMixed, code, err := printed(t, showCmd, append([]string{"MIX-11"}, flags...)...)
	if code != 0 || err != nil {
		t.Fatalf("showCmd mixed = %d, %v", code, err)
	}
	if !strings.Contains(strings.Join(strings.Fields(gotMixed), " "), "MIX-11 5 1 6 0 2 0 0 1 0 0") {
		t.Errorf("showCmd mixed output unexpected:\n%s", gotMixed)
	}

	// Record with ReviewStats on kept Runs (and zero Total.ReviewStats) falls back to summing Runs.
	runsOnlyRec := store.Record{
		ID:     "RUN-12",
		State:  store.Merged,
		PR:     12,
		Ticket: tickets.Ticket{Key: "RUN-12", Repo: "demo"},
		Runs:   []store.Run{{Stage: "run", ReviewStats: task.ReviewStats{CLIReviews: 4}}},
	}
	if err := table.Put(runsOnlyRec); err != nil {
		t.Fatal(err)
	}
	gotRunsOnly, code, err := printed(t, showCmd, append([]string{"RUN-12"}, flags...)...)
	if code != 0 || err != nil {
		t.Fatalf("showCmd runs-only = %d, %v", code, err)
	}
	if !strings.Contains(strings.Join(strings.Fields(gotRunsOnly), " "), "RUN-12 4 0 4 0 0 0 0 0 0 0") {
		t.Errorf("showCmd runs-only output unexpected:\n%s", gotRunsOnly)
	}
}

func TestShowPrintsRetryCooldownWithAndWithoutFinishedRun(t *testing.T) {
	e, _, _, table := pageEnv(t)
	flags := append(cliFlags(e), "--outputs", e.outputs, "--queue", filepath.Join(t.TempDir(), "queue"))
	nextRetry := time.Now().UTC().Add(10 * time.Minute)

	// Queued record in cooldown before any finished run.
	recQueued := store.Record{
		ID:         "KW-21",
		State:      store.Queued,
		Ticket:     tickets.Ticket{Key: "KW-21", Repo: "demo"},
		RetryAfter: nextRetry,
		Reason:     "agy exited 1: failed\x1b[31m to start",
	}
	if err := table.Put(recQueued); err != nil {
		t.Fatal(err)
	}
	gotQueued, code, err := printed(t, showCmd, append([]string{"KW-21"}, flags...)...)
	if code != 0 || err != nil {
		t.Fatalf("showCmd KW-21 = %d, %v", code, err)
	}
	if strings.Contains(gotQueued, "\x1b") {
		t.Errorf("showCmd KW-21 kept control char:\n%q", gotQueued)
	}
	for _, want := range []string{"KW-21 is waiting on retry cooldown: retrying in ", "Why: agy exited 1: failed[31m to start"} {
		if !strings.Contains(gotQueued, want) {
			t.Errorf("showCmd KW-21 missing %q:\n%s", want, gotQueued)
		}
	}

	// Published record in fix-round cooldown alongside a prior finished run.
	finished := time.Date(2026, 10, 16, 15, 4, 0, 0, time.UTC)
	recPub := store.Record{
		ID:         "KW-22",
		State:      store.Published,
		PR:         7,
		Ticket:     tickets.Ticket{Key: "KW-22", Repo: "demo"},
		RetryAfter: nextRetry,
		Reason:     "fix round failed",
		Runs:       []store.Run{{TaskID: "KW-22", FinishedAt: finished}},
	}
	if err := table.Put(recPub); err != nil {
		t.Fatal(err)
	}
	leftOutputs(t, e, "KW-22")
	gotPub, code, err := printed(t, showCmd, append([]string{"KW-22"}, flags...)...)
	if code != 0 || err != nil {
		t.Fatalf("showCmd KW-22 = %d, %v", code, err)
	}
	for _, want := range []string{"KW-22 is waiting on retry cooldown: retrying in ", "Why: fix round failed", "KW-22's last run"} {
		if !strings.Contains(gotPub, want) {
			t.Errorf("showCmd KW-22 missing %q:\n%s", want, gotPub)
		}
	}
}

func TestShowUsageBreakdownAndLegacyFallback(t *testing.T) {
	nowTime := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	run := store.Run{TaskID: "KW-21", FinishedAt: nowTime}

	prog := flow.Progress{
		TaskID:        "KW-21",
		Stage:         task.StageAgent,
		Round:         2,
		MaxRounds:     4,
		TotalTokens:   1200,
		MaxTokens:     100000,
		Usage:         task.Usage{Input: 1000, Output: 200, Thinking: 50, CacheRead: 9000},
		RoundTokens:   300,
		RoundUsage:    task.Usage{Input: 250, Output: 50, CacheRead: 0},
		LastStepUsage: &task.Usage{Input: 100, Output: 25, Thinking: 5, CacheRead: 500},
		Rounds: []flow.RoundSummary{
			{N: 1, AgentSeconds: 12, Tokens: 900, Usage: task.Usage{Input: 750, Output: 150, Thinking: 50, CacheRead: 9000}, Verdict: "check vet failed"},
		},
	}
	snap := queue.Snapshot{Claimed: []queue.Entry{{TaskID: "KW-21", Since: nowTime}}}
	gotProg := describeProgress("KW-21", prog, snap, nowTime)
	for _, want := range []string{
		"Last step: in 100 / out 25 (5 thinking) / cache 500 (83.3%)",
		"tokens:      1200 / 100000 (in 1000 / out 200 (50 thinking) / cache 9000 (90.0%))",
		"round 1   agent   12s  in 750 / out 150 (50 thinking) / cache 9000 (92.3%)",
		"round 2   active stage=agent  in 250 / out 50 / cache 0",
	} {
		if !strings.Contains(gotProg, want) {
			t.Errorf("describeProgress missing %q:\n%s", want, gotProg)
		}
	}

	pageProg := pageProgress(prog)
	if pageProg.Usage != prog.Usage || pageProg.RoundTokens != 300 || pageProg.RoundUsage != prog.RoundUsage || pageProg.LastStepUsage == nil || *pageProg.LastStepUsage != *prog.LastStepUsage || pageProg.Rounds[0].Usage != prog.Rounds[0].Usage {
		t.Fatalf("pageProgress mismatch = %+v", pageProg)
	}

	// Round 2 active row with zero RoundUsage does not copy cumulative live Usage,
	// and rounds without structured Usage render "tokens -".
	progR2Zero := flow.Progress{
		TaskID: "KW-21",
		Stage:  task.StageCloning,
		Round:  2,
		Usage:  task.Usage{Input: 750, Output: 150, CacheRead: 9000},
		Rounds: []flow.RoundSummary{{N: 1}},
	}
	gotR2Zero := describeProgress("KW-21", progR2Zero, snap, nowTime)
	if !strings.Contains(gotR2Zero, "round 1   agent    0s  tokens -") || !strings.Contains(gotR2Zero, "round 2   active stage=cloning  tokens -") {
		t.Errorf("describeProgress round 2 isolation unexpected:\n%s", gotR2Zero)
	}

	// Finished run breakdown from top-level Usage and round-summed Usage.
	leftWithUsage := flow.Left{
		TaskID:  "KW-21",
		Outcome: "needs_human",
		Usage:   task.Usage{Input: 1000, Output: 200, Thinking: 50, CacheRead: 9000},
		Rounds: []flow.RoundSummary{
			{N: 1, AgentSeconds: 10, Usage: task.Usage{Input: 1000, Output: 200, Thinking: 50, CacheRead: 9000}, Verdict: "failed"},
		},
	}
	gotLeft := describeLeft("KW-21", run, leftWithUsage)
	if !strings.Contains(gotLeft, "Tokens: in 1000 / out 200 (50 thinking) / cache 9000 (90.0%)") {
		t.Errorf("describeLeft missing usage summary:\n%s", gotLeft)
	}
	if pl := pageLeft(leftWithUsage); pl.Usage != leftWithUsage.Usage || pl.Rounds[0].Usage != leftWithUsage.Rounds[0].Usage {
		t.Fatalf("pageLeft usage mismatch = %+v", pl)
	}

	leftRoundSum := flow.Left{
		TaskID:  "KW-21",
		Outcome: "needs_human",
		Rounds: []flow.RoundSummary{
			{N: 1, Usage: task.Usage{Input: 1000, Output: 200}},
			{N: 2, Usage: task.Usage{Input: 600, Output: 200}},
		},
	}
	gotRoundSumLeft := describeLeft("KW-21", run, leftRoundSum)
	if !strings.Contains(gotRoundSumLeft, "Tokens: in 1600 / out 400 / cache 0") || !strings.Contains(gotRoundSumLeft, "in 1000 / out 200 / cache 0") {
		t.Errorf("describeLeft round-summed usage unexpected:\n%s", gotRoundSumLeft)
	}
}

func TestShowPrintsMultiPassSummaryActiveHeaderAndPastPasses(t *testing.T) {
	e, _, q, table := pageEnv(t)
	now := time.Now().UTC().Truncate(time.Second)
	rec := store.Record{
		ID:     "KW-55",
		State:  store.Queued,
		Ticket: tickets.Ticket{Key: "KW-55", Repo: "demo"},
		Task:   task.Task{ID: "KW-55", Kind: task.KindNew, Resume: true},
		Runs: []store.Run{
			{Stage: "plan", FinishedAt: now.Add(-20 * time.Minute), Outcome: "planned", Rounds: 1, AgentSeconds: 8},
			{TaskID: "KW-55", Stage: "run", Mode: "implementing", FinishedAt: now.Add(-10 * time.Minute), Outcome: string(task.Failed), Rounds: 1, AgentSeconds: 30},
		},
	}
	if err := table.Put(rec); err != nil {
		t.Fatal(err)
	}
	dirs, err := e.dirs()
	if err != nil {
		t.Fatal(err)
	}
	if err := q.Push(task.Task{ID: "KW-55", Kind: task.KindNew, Repo: "demo", Resume: true}); err != nil {
		t.Fatal(err)
	}
	if _, _, ok, err := q.Claim(); err != nil || !ok {
		t.Fatalf("Claim = %v, %v", ok, err)
	}
	// Write archived pass 1 and latest out/ plus live out.stage/progress.json for pass 2.
	p1Dir := filepath.Join(dirs.Outputs.For("KW-55").State, "attempts", "0001")
	if err := os.MkdirAll(filepath.Join(p1Dir, "logs"), 0o700); err != nil {
		t.Fatal(err)
	}
	p1Res, _ := json.Marshal(task.Result{
		TaskID: "KW-55", Mode: "implementing", Outcome: task.Failed, Reason: "unit tests failed",
		StartedAt: now.Add(-12 * time.Minute), FinishedAt: now.Add(-10 * time.Minute),
		Rounds: []task.Round{{N: 1, AgentSeconds: 30, Tokens: 1000, Checks: []task.CheckResult{{Name: "test", OK: false, Seconds: 4, Log: "logs/round-1-test.log"}}, Verdict: "check test failed"}},
	})
	if err := os.WriteFile(filepath.Join(p1Dir, "result.json"), p1Res, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p1Dir, "logs", "round-1-test.log"), []byte("--- FAIL: TestPass1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	leftOutputs(t, e, "KW-55")
	stageDir := filepath.Join(dirs.Outputs.For("KW-55").State, "out.stage")
	if err := os.MkdirAll(stageDir, 0o700); err != nil {
		t.Fatal(err)
	}
	progBytes, _ := json.Marshal(task.Progress{
		TaskID: "KW-55", Repo: "demo", Resume: true, Mode: "continue", Stage: task.StageAgent,
		Round: 2, MaxRounds: 5, StartedAt: now.Add(-2 * time.Minute), UpdatedAt: now, MaxDuration: 30 * time.Minute,
		StepBreadcrumb: "step 4 edit_file handler.go",
		RoundTokens:    600, RoundUsage: task.Usage{Input: 500, Output: 100},
		TotalTokens: 1600, Usage: task.Usage{Input: 1300, Output: 300},
	})
	if err := os.WriteFile(filepath.Join(stageDir, "progress.json"), progBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	flags := append(cliFlags(e), "--outputs", e.outputs, "--queue", e.queueDir)
	got, code, err := printed(t, showCmd, append([]string{"KW-55"}, flags...)...)
	if code != 0 || err != nil {
		t.Fatalf("showCmd = %d, %v", code, err)
	}
	for _, want := range []string{
		"Active pass: Pass 2 · Round 2 (continue)",
		"Round tokens: in 500 / out 100 / cache 0",
		"Multi-pass summary for KW-55:",
		"Past passes:",
		"Pass 1 (KW-55, implementing, outcome=failed):",
		"--- FAIL: TestPass1",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("showCmd multi-pass missing %q:\n%s", want, got)
		}
	}
}

func TestShowMultiPassResetAndFallbackBranches(t *testing.T) {
	now := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	pl := pagePassLeft(flow.PassLeft{Seq: 2, Left: flow.Left{TaskID: "KW-1", Mode: "continue", Outcome: "failed"}})
	if pl.Seq != 2 || pl.Left.Mode != "continue" {
		t.Fatalf("pagePassLeft = %+v", pl)
	}

	// currentShowRuns with zero-time reset and non-zero reset filtering.
	zeroReset := store.Record{
		History: []store.Event{{From: store.Waiting, To: store.Found, Why: "reset by the owner"}},
		Runs:    []store.Run{{TaskID: "KW-1", FinishedAt: now}},
	}
	if runs, hasReset, _ := currentShowRuns(zeroReset); !hasReset || len(runs) != 0 {
		t.Fatalf("currentShowRuns(zero reset) = %+v, %v", runs, hasReset)
	}
	resetRec := store.Record{
		ID:      "KW-56",
		State:   store.Queued,
		Task:    task.Task{ID: "KW-56"},
		History: []store.Event{{At: now.Add(-time.Hour), From: store.Waiting, To: store.Found, Why: "reset by the owner"}},
		Runs: []store.Run{
			{TaskID: "KW-56", FinishedAt: now.Add(-2 * time.Hour), Outcome: "failed"},
			{Stage: "triage", FinishedAt: now.Add(-30 * time.Minute), Outcome: "workable", Rounds: 1, AgentSeconds: 4},
			{TaskID: "KW-56", FinishedAt: now.Add(-20 * time.Minute), Outcome: "failed", Rounds: 1, AgentSeconds: 15, Usage: task.Usage{Input: 100, Output: 20}},
			{TaskID: "KW-56", FinishedAt: now.Add(-10 * time.Minute), Outcome: "failed", Rounds: 1, AgentSeconds: 25, Usage: task.Usage{Input: 200, Output: 40}},
		},
	}
	filteredRuns, hasReset, resetAt := currentShowRuns(resetRec)
	if !hasReset || len(filteredRuns) != 3 || resetAt.IsZero() {
		t.Fatalf("currentShowRuns(reset) = %d, %v, %v", len(filteredRuns), hasReset, resetAt)
	}

	// describeMultiPass: single pass without archives -> empty; fallback from runs without archives; live without explicit Mode.
	if got := describeMultiPass(store.Record{ID: "KW-1"}, []store.Run{{TaskID: "KW-1"}}, nil, nil, now); got != "" {
		t.Fatalf("single-pass without archives = %q, want empty", got)
	}
	gotFallback := describeMultiPass(resetRec, filteredRuns, nil, &flow.Progress{StartedAt: now.Add(-time.Minute), Round: 1, Resume: false}, now)
	for _, want := range []string{"Multi-pass summary for KW-56: 4 passes", "Pass 1", "implementing", "Pass 2", "continue", "Pass 3"} {
		if !strings.Contains(gotFallback, want) {
			t.Errorf("describeMultiPass fallback missing %q:\n%s", want, gotFallback)
		}
	}
	gotArchived := describeMultiPass(resetRec, filteredRuns, []flow.PassLeft{
		{Seq: 1, Left: flow.Left{TaskID: "KW-56", Outcome: "failed", Reason: "err1", Steps: "step tail 1"}},
		{Seq: 2, Left: flow.Left{TaskID: "KW-56", Outcome: "failed", Reason: "err2", Rounds: []flow.RoundSummary{{N: 1, Checks: []flow.LeftCheck{{Name: "vet", OK: false}}, Failed: "vet", Tail: "vet failed"}}}},
	}, &flow.Progress{StartedAt: now.Add(-time.Minute), Round: 0, Resume: true}, now)
	for _, want := range []string{"Pass 1 (KW-56, implementing, outcome=failed):", "step tail 1", "Pass 2 (KW-56, continue, outcome=failed):", "vet failed"} {
		if !strings.Contains(gotArchived, want) {
			t.Errorf("describeMultiPass archived missing %q:\n%s", want, gotArchived)
		}
	}

	// describeProgressPass with Round 0 + empty Mode.
	gotP0 := describeProgressPass("KW-56", flow.Progress{TaskID: "KW-56", Stage: task.StageCloning, Resume: true}, queue.Snapshot{}, now, 2)
	if !strings.Contains(gotP0, "Active pass: Pass 2 · cloning (continue)") {
		t.Errorf("describeProgressPass round 0 = %s", gotP0)
	}

	// loadShowPasses filtering pre-reset and tie-breaking by Seq.
	e, _, _, _ := pageEnv(t)
	dirs, err := e.dirs()
	if err != nil {
		t.Fatal(err)
	}
	attemptsDir := filepath.Join(dirs.Outputs.For("KW-56").State, "attempts")
	for _, item := range []struct {
		seq string
		fin time.Time
	}{
		{"0001", now.Add(-2 * time.Hour)},
		{"0002", now.Add(-15 * time.Minute)},
		{"0003", now.Add(-15 * time.Minute)},
	} {
		dir := filepath.Join(attemptsDir, item.seq)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(task.Result{TaskID: "KW-56", Outcome: task.Failed, FinishedAt: item.fin})
		if err := os.WriteFile(filepath.Join(dir, "result.json"), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	loaded := loadShowPasses(dirs, resetRec, filteredRuns, true, resetAt)
	if len(loaded) != 2 || loaded[0].Seq != 2 || loaded[1].Seq != 3 {
		t.Fatalf("loadShowPasses = %+v; want seq 2, 3", loaded)
	}

	// Fixing progress without explicit Mode uses fix round mode in both header and overview.
	fixRec := store.Record{ID: "KW-57", State: store.Fixing, Task: task.Task{ID: "KW-57-r2", Kind: task.KindResolve, PR: &task.PullRequest{Round: 2}}}
	fixProg := flow.Progress{TaskID: "KW-57-r2", Stage: task.StageAgent, Round: 1, StartedAt: now.Add(-time.Minute), Usage: task.Usage{Input: 250, Output: 50}}
	gotFixHdr := describeProgressPassFor(fixRec, fixProg, queue.Snapshot{}, now, 2)
	if !strings.Contains(gotFixHdr, "Active pass: Pass 2 · Round 1 (fix round 2)") {
		t.Errorf("fix header = %s", gotFixHdr)
	}
	gotFixMP := describeMultiPass(fixRec, []store.Run{{TaskID: "KW-57", FinishedAt: now.Add(-time.Hour), Outcome: "failed", Rounds: 1, Usage: task.Usage{Input: 200, Output: 50}}}, nil, &fixProg, now)
	if !strings.Contains(gotFixMP, "fix round 2") || !strings.Contains(gotFixMP, "in 450 / out 100 / cache 0") {
		t.Errorf("fix multi-pass = %s", gotFixMP)
	}

	// Execution-identity reconciliation skips duplicate live snapshot while keeping distinct continuations, and merge retains unarchived runs.
	tStart := now.Add(-5 * time.Minute)
	sameArch := []flow.PassLeft{{Seq: 2, Left: flow.Left{TaskID: "KW-56", StartedAt: tStart, FinishedAt: now.Add(-4 * time.Minute), Outcome: "failed", Rounds: []flow.RoundSummary{{N: 1, Usage: task.Usage{Input: 320, Output: 80}}}}}}
	if !liveMatchesArchivedPass(flow.Progress{TaskID: "KW-56", StartedAt: tStart}, sameArch) {
		t.Fatal("liveMatchesArchivedPass(same) = false, want true")
	}
	if liveMatchesArchivedPass(flow.Progress{TaskID: "KW-56", StartedAt: tStart.Add(time.Minute)}, sameArch) {
		t.Fatal("liveMatchesArchivedPass(newer continuation) = true, want false")
	}
	gotReconciled := describeMultiPass(resetRec, []store.Run{
		{TaskID: "KW-56", FinishedAt: now.Add(-30 * time.Minute), Outcome: "failed", Rounds: 1, Usage: task.Usage{Input: 150, Output: 50}},
		{TaskID: "KW-56", FinishedAt: now.Add(-4 * time.Minute), Outcome: "failed", Rounds: 1, Usage: task.Usage{Input: 320, Output: 80}},
	}, sameArch, &flow.Progress{TaskID: "KW-56", StartedAt: tStart, Round: 1, Usage: task.Usage{Input: 320, Output: 80}}, now)
	if !strings.Contains(gotReconciled, "2 passes, 2 rounds") || !strings.Contains(gotReconciled, "in 470 / out 130 / cache 0") {
		t.Errorf("reconciled+merged multi-pass unexpected:\n%s", gotReconciled)
	}

	// When latest out/ is unreadable but archived passes exist, showCmd reports the error and still prints archived history.
	e2, _, _, table2 := pageEnv(t)
	dirs2, err := e2.dirs()
	if err != nil {
		t.Fatal(err)
	}
	recArchOnly := store.Record{
		ID:     "KW-58",
		State:  store.Waiting,
		Ticket: tickets.Ticket{Key: "KW-58", Repo: "demo"},
		Runs:   []store.Run{{TaskID: "KW-58", FinishedAt: now.Add(-5 * time.Minute), Outcome: "failed", Rounds: 1}},
	}
	if err := table2.Put(recArchOnly); err != nil {
		t.Fatal(err)
	}
	a1 := filepath.Join(dirs2.Outputs.For("KW-58").State, "attempts", "0001")
	if err := os.MkdirAll(a1, 0o700); err != nil {
		t.Fatal(err)
	}
	resBytes, _ := json.Marshal(task.Result{TaskID: "KW-58", Mode: "implementing", Outcome: task.Failed, Reason: "archived err", FinishedAt: now.Add(-5 * time.Minute), Rounds: []task.Round{{N: 1, Tokens: 500}}})
	if err := os.WriteFile(filepath.Join(a1, "result.json"), resBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	flags2 := append(cliFlags(e2), "--outputs", e2.outputs, "--queue", filepath.Join(t.TempDir(), "queue"))
	gotArchOnly, code, err := printed(t, showCmd, append([]string{"KW-58"}, flags2...)...)
	if code != 0 || err != nil {
		t.Fatalf("showCmd archive fallback = %d, %v", code, err)
	}
	for _, want := range []string{"Latest run output for KW-58 could not be read:", "Multi-pass summary for KW-58:", "Pass 1 (KW-58, implementing, outcome=failed):"} {
		if !strings.Contains(gotArchOnly, want) {
			t.Errorf("showCmd archive fallback missing %q:\n%s", want, gotArchOnly)
		}
	}

	// Retry cooldown with unreadable latest out/ still prints archived pass diagnostics.
	recCooldownArch := store.Record{
		ID:         "KW-59",
		State:      store.Queued,
		Ticket:     tickets.Ticket{Key: "KW-59", Repo: "demo"},
		RetryAfter: time.Now().UTC().Add(10 * time.Minute),
		Reason:     "retrying after failed pass",
		Runs:       []store.Run{{TaskID: "KW-59", FinishedAt: now.Add(-5 * time.Minute), Outcome: "failed", Rounds: 1}},
	}
	if err := table2.Put(recCooldownArch); err != nil {
		t.Fatal(err)
	}
	aCool := filepath.Join(dirs2.Outputs.For("KW-59").State, "attempts", "0001")
	if err := os.MkdirAll(aCool, 0o700); err != nil {
		t.Fatal(err)
	}
	coolRes, _ := json.Marshal(task.Result{
		TaskID: "KW-59", Mode: "implementing", Outcome: task.Failed, Reason: "cooldown archived err",
		FinishedAt: now.Add(-5 * time.Minute), Rounds: []task.Round{{N: 1, Tokens: 400}},
	})
	if err := os.WriteFile(filepath.Join(aCool, "result.json"), coolRes, 0o600); err != nil {
		t.Fatal(err)
	}
	gotCoolArch, code, err := printed(t, showCmd, append([]string{"KW-59"}, flags2...)...)
	if code != 0 || err != nil {
		t.Fatalf("showCmd cooldown+archive = %d, %v", code, err)
	}
	for _, want := range []string{
		"KW-59 is waiting on retry cooldown: retrying in ",
		"Multi-pass summary for KW-59:",
		"Pass 1 (KW-59, implementing, outcome=failed):",
		"Why: cooldown archived err",
	} {
		if !strings.Contains(gotCoolArch, want) {
			t.Errorf("showCmd cooldown+archive missing %q:\n%s", want, gotCoolArch)
		}
	}

	// Newer uncollected pass B in out/ does not render under pass A's finish time.
	finA := now.Add(-20 * time.Minute)
	finB := now.Add(-2 * time.Minute)
	recMismatch := store.Record{
		ID:     "KW-60",
		State:  store.Queued,
		Ticket: tickets.Ticket{Key: "KW-60", Repo: "demo"},
		Task:   task.Task{ID: "KW-60"},
		Runs:   []store.Run{{TaskID: "KW-60", FinishedAt: finA, Outcome: "failed", Rounds: 1}},
	}
	if err := table2.Put(recMismatch); err != nil {
		t.Fatal(err)
	}
	archA := filepath.Join(dirs2.Outputs.For("KW-60").State, "attempts", "0001")
	if err := os.MkdirAll(archA, 0o700); err != nil {
		t.Fatal(err)
	}
	resA, _ := json.Marshal(task.Result{
		TaskID: "KW-60", Mode: "implementing", Outcome: task.Failed, Reason: "pass A failure",
		FinishedAt: finA, Rounds: []task.Round{{N: 1, Tokens: 200}},
	})
	if err := os.WriteFile(filepath.Join(archA, "result.json"), resA, 0o600); err != nil {
		t.Fatal(err)
	}
	outB := dirs2.Outputs.For("KW-60").Out
	if err := os.MkdirAll(outB, 0o700); err != nil {
		t.Fatal(err)
	}
	resB, _ := json.Marshal(task.Result{
		TaskID: "KW-60", Mode: "continue", Outcome: task.ReadyForPR, Reason: "pass B ok",
		FinishedAt: finB, Rounds: []task.Round{{N: 1, Tokens: 300}},
	})
	if err := os.WriteFile(filepath.Join(outB, "result.json"), resB, 0o600); err != nil {
		t.Fatal(err)
	}
	gotMismatch, code, err := printed(t, showCmd, append([]string{"KW-60"}, flags2...)...)
	if code != 0 || err != nil {
		t.Fatalf("showCmd execution mismatch = %d, %v", code, err)
	}
	wantBHeading := "KW-60's latest uncollected run, of KW-60, finished " + finB.Local().Format("2006-01-02 15:04")
	wantAHeading := "KW-60's last run, of KW-60, finished " + finA.Local().Format("2006-01-02 15:04")
	idxB := strings.Index(gotMismatch, wantBHeading)
	idxA := strings.Index(gotMismatch, wantAHeading)
	idxBReason := strings.Index(gotMismatch, "Why: pass B ok")
	idxAReason := strings.Index(gotMismatch, "Why: pass A failure")
	if idxB < 0 || idxA < 0 || idxBReason < 0 || idxAReason < 0 || !(idxB < idxBReason && idxBReason < idxA && idxA < idxAReason) {
		t.Errorf("showCmd execution mismatch paired wrong heading with output:\n%s", gotMismatch)
	}

	// Multi-round pass without top-level Left.Usage sums structured Usage across rounds.
	multiRoundPass := flow.Left{
		TaskID:  "KW-61",
		Outcome: "failed",
		Rounds: []flow.RoundSummary{
			{N: 1, Usage: task.Usage{Input: 250, Output: 50}},
			{N: 2, Usage: task.Usage{Input: 150, Output: 50}},
		},
	}
	gotMultiLeft := describeLeft("KW-61", store.Run{TaskID: "KW-61", FinishedAt: now}, multiRoundPass)
	if !strings.Contains(gotMultiLeft, "Tokens: in 400 / out 100 / cache 0") {
		t.Errorf("describeLeft multi-round structured usage unexpected:\n%s", gotMultiLeft)
	}
	gotMultiMP := describeMultiPass(store.Record{ID: "KW-61"}, nil, []flow.PassLeft{{Seq: 1, Left: multiRoundPass}}, nil, now)
	if !strings.Contains(gotMultiMP, "in 400 / out 100 / cache 0") {
		t.Errorf("describeMultiPass multi-round structured usage unexpected:\n%s", gotMultiMP)
	}
}

func TestShowPageProgressCopiesTelemetryAndDeduplicatesInProgress(t *testing.T) {
	now := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	issued := now.Add(-5 * time.Minute)
	src := flow.Progress{
		TaskID:        "KW-62",
		Issued:        issued,
		Mode:          "continue",
		Model:         task.Model{ID: "gemini-3.8-pro", Label: "Pro", Effort: "high"},
		Stage:         task.StageReview,
		Round:         2,
		StartedAt:     issued,
		UpdatedAt:     now.Add(-10 * time.Second),
		ReviewsUsed:   1,
		ReviewStats:   task.ReviewStats{CLIReviews: 1, Major: 1},
		TotalTokens:   1800,
		Usage:         task.Usage{Input: 1500, Output: 300},
		AgentSeconds:  24,
		CheckSeconds:  11,
		ReviewSeconds: 15,
		Addressing: []task.ProgressItem{
			{Kind: "blocking", Severity: "major", Where: "site.go:9", Summary: "fix\x1b[31m race\nnow"},
			{Kind: "thread", Where: "doc.md:2", Summary: "clarify note"},
		},
	}
	pp := pageProgress(src)
	if !pp.Issued.Equal(issued) || pp.Model != src.Model || pp.ReviewStats != src.ReviewStats || pp.AgentSeconds != 24 || pp.CheckSeconds != 11 || pp.ReviewSeconds != 15 || !reflect.DeepEqual(pp.Addressing, src.Addressing) {
		t.Fatalf("pageProgress dropped enriched telemetry: %+v", pp)
	}
	gotShow := describeProgressPassFor(store.Record{ID: "KW-62"}, src, queue.Snapshot{}, now, 2)
	if !strings.Contains(gotShow, "Addressing in this round:") || !strings.Contains(gotShow, "blocking/major") || !strings.Contains(gotShow, "site.go:9") || strings.Contains(gotShow, "\x1b") || !strings.Contains(gotShow, "thread") {
		t.Fatalf("describeProgressPassFor missing/unsafe Addressing:\n%s", gotShow)
	}
	src.Addressing[0].Summary = "mutated"
	if pp.Addressing[0].Summary == "mutated" {
		t.Fatal("pageProgress shared Addressing slice backing array with source")
	}

	runs := []store.Run{
		{TaskID: "KW-62", FinishedAt: now.Add(-20 * time.Minute), Outcome: "failed", Mode: "implementing", Rounds: 1, Usage: task.Usage{Input: 400, Output: 100}},
		{TaskID: "KW-62", Issued: issued, FinishedAt: now.Add(-10 * time.Second), InProgress: true, Outcome: "running (review)", Mode: "continue", Rounds: 2, Usage: task.Usage{Input: 1500, Output: 300}},
	}
	merged := mergeShowWorkerPasses(runs, nil, &src)
	if len(merged) != 1 {
		t.Fatalf("mergeShowWorkerPasses with live = %d, want 1 (skipping InProgress duplicate)", len(merged))
	}
	mp := describeMultiPass(store.Record{ID: "KW-62", State: store.Queued, Task: task.Task{ID: "KW-62", Resume: true}}, runs, nil, &src, now)
	if !strings.Contains(mp, "Multi-pass summary for KW-62: 2 passes, 3 rounds") || strings.Contains(mp, "Pass 3") {
		t.Fatalf("describeMultiPass duplicated InProgress run:\n%s", mp)
	}

	// Finished archive pass covering the InProgress run is deduplicated and keeps checkpoint telemetry fallback when live is nil.
	arch := []flow.PassLeft{{Seq: 2, Left: flow.Left{TaskID: "KW-62", FinishedAt: now, Outcome: "ready_for_pr", Rounds: []flow.RoundSummary{{N: 1}}}}}
	gotArch := mergeShowWorkerPasses(runs, arch, nil)
	if len(gotArch) != 2 || gotArch[1].run == nil || !gotArch[1].run.InProgress {
		t.Fatalf("mergeShowWorkerPasses with finished archive = %+v, want 2 with InProgress fallback attached", gotArch)
	}
	// Progress missing Issued does not match an InProgress checkpoint by task ID alone.
	zeroLive := src
	zeroLive.Issued = time.Time{}
	if got := mergeShowWorkerPasses(runs, nil, &zeroLive); len(got) != 2 {
		t.Fatalf("mergeShowWorkerPasses with zero-Issued live = %d, want 2", len(got))
	}
}

func TestShowPrintsPerRoundChecksAndReviewHistoryInAscendingOrder(t *testing.T) {
	now := time.Date(2026, 12, 1, 18, 0, 0, 0, time.UTC)
	l := flow.Left{
		TaskID:  "KW-84",
		Outcome: string(task.ReadyForPR),
		Rounds: []flow.RoundSummary{
			{
				N: 1, AgentSeconds: 60,
				Checks: []flow.LeftCheck{{Name: "fmt", OK: true, Seconds: 1}, {Name: "cover", OK: false, Seconds: 24}},
				Failed: "cover", Tail: "--- FAIL: TestR1\x1b[31m\n", TailAt: "/out/logs/round-1-cover.log",
				Verdict: "check cover failed",
			},
			{
				N: 2, AgentSeconds: 45,
				Checks: []flow.LeftCheck{{Name: "fmt", OK: true, Seconds: 1}, {Name: "cover", OK: true, Seconds: 20}},
				Review: &flow.LeftReview{
					Seconds: 90, Blocking: 1,
					Findings: []flow.LeftFinding{
						{Severity: "major", File: "a.go", Line: 10, Title: "Fix race"},
						{Severity: "major", File: "b.go", Line: 20, Title: "Question: Is nil ok?", Question: true},
						{Severity: "", File: "c.go", Title: "Unlabelled"},
					},
				},
				Verdict: "1 blocking finding",
			},
			{
				N: 3, AgentSeconds: 20,
				Checks:  []flow.LeftCheck{{Name: "fmt", OK: true, Seconds: 1}, {Name: "cover", OK: true, Seconds: 19}},
				Review:  &flow.LeftReview{Seconds: 30, Clean: true},
				Verdict: "clean",
			},
		},
	}
	got := describeLeft("KW-84", store.Run{TaskID: "KW-84", FinishedAt: now}, l)
	for _, want := range []string{
		"Checks (1..N):",
		"Round 1 (failed: cover, 1/2 passed):",
		"The end of cover's log, at /out/logs/round-1-cover.log:\n--- FAIL: TestR1[31m\n",
		"Round 2 (passed, 2/2 passed):",
		"Round 3 (latest, passed, 2/2 passed):",
		"Review findings (1..N):",
		"Round 2 (1 blocking):",
		"major     a.go:10  Fix race",
		"question  b.go:20  Question: Is nil ok?",
		"unknown   c.go  Unlabelled",
		"Round 3 (latest, clean):",
		"No findings in this round.",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("describeLeft missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "\x1b") {
		t.Errorf("describeLeft leaked escape sequence:\n%s", got)
	}
	r1Idx := strings.Index(got, "Round 1 (failed: cover")
	r2Idx := strings.Index(got, "Round 2 (passed")
	r3Idx := strings.Index(got, "Round 3 (latest, passed")
	if !(r1Idx > 0 && r1Idx < r2Idx && r2Idx < r3Idx) {
		t.Errorf("show checks not in ascending order: r1=%d r2=%d r3=%d", r1Idx, r2Idx, r3Idx)
	}
	rev2Idx := strings.Index(got, "Round 2 (1 blocking):")
	rev3Idx := strings.Index(got, "Round 3 (latest, clean):")
	if !(rev2Idx > 0 && rev2Idx < rev3Idx) {
		t.Errorf("show review findings not in ascending order: rev2=%d rev3=%d", rev2Idx, rev3Idx)
	}

	// Archived past passes print their own per-round checks and review findings independently.
	archived := []flow.PassLeft{{
		Seq: 1,
		Left: flow.Left{
			TaskID: "KW-84", Mode: "implementing", Outcome: string(task.Failed),
			Rounds: []flow.RoundSummary{
				{N: 1, Checks: []flow.LeftCheck{{Name: "vet", OK: false, Seconds: 2}}, Failed: "vet", Tail: "PAST_VET_FAIL"},
				{N: 2, Review: &flow.LeftReview{Incomplete: "timed out"}},
			},
		},
	}}
	gotMP := describeMultiPass(store.Record{ID: "KW-84"}, nil, archived, nil, now)
	for _, want := range []string{
		"Checks (1..N):",
		"PAST_VET_FAIL",
		"Review findings (1..N):",
		"Round 2 (latest, incomplete: timed out):",
		"Review did not finish.",
	} {
		if !strings.Contains(gotMP, want) {
			t.Errorf("describeMultiPass missing %q:\n%s", want, gotMP)
		}
	}
}

func TestBuildMultiPassSummaryAggregatesPassesAndSkipsDuplicateLive(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	rec := store.Record{ID: "KW-90", State: store.Queued, Task: task.Task{ID: "KW-90", Resume: true}}

	if _, ok := buildMultiPassSummary(rec, []store.Run{{TaskID: "KW-90"}}, nil, nil, now); ok {
		t.Fatal("buildMultiPassSummary(single pass without archives) = true, want false")
	}

	p1Start := now.Add(-15 * time.Minute)
	p1End := now.Add(-10 * time.Minute)
	runs := []store.Run{
		{Stage: "plan", Outcome: "planned", Rounds: 1, AgentSeconds: 10, Usage: task.Usage{Input: 50, Output: 10}},
		{TaskID: "KW-90", Mode: "implementing", FinishedAt: p1End, Outcome: "failed", Rounds: 1, Usage: task.Usage{Input: 100, Output: 20}},
		{TaskID: "KW-90", FinishedAt: now.Add(-5 * time.Minute), Outcome: "failed", Rounds: 2, AgentSeconds: 30, Usage: task.Usage{Input: 200, Output: 40}},
	}
	passes := []flow.PassLeft{
		{Seq: 1, Left: flow.Left{TaskID: "KW-90", StartedAt: p1Start, FinishedAt: p1End, Outcome: "failed", Rounds: []flow.RoundSummary{{N: 1}}}},
	}
	dupLive := &flow.Progress{TaskID: "KW-90", StartedAt: p1Start, Round: 1, Usage: task.Usage{Input: 999}}
	sum, ok := buildMultiPassSummary(rec, runs, passes, dupLive, now)
	if !ok {
		t.Fatal("buildMultiPassSummary = false, want true")
	}
	if sum.totalPasses != 3 || sum.totalRounds != 4 {
		t.Fatalf("totals = %d passes, %d rounds; want 3, 4", sum.totalPasses, sum.totalRounds)
	}
	if sum.totalUsage != (task.Usage{Input: 350, Output: 70}) {
		t.Fatalf("totalUsage = %+v, want {Input:350 Output:70}", sum.totalUsage)
	}
	if len(sum.rows) != 3 || sum.rows[0].label != "plan" || sum.rows[1].mode != "implementing" || sum.rows[2].mode != "continue" {
		t.Fatalf("rows = %+v", sum.rows)
	}
}

func TestMatchShowLeftSeparatesUncollectedAndPreservedOutputs(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	run := store.Run{TaskID: "KW-91", FinishedAt: now.Add(-10 * time.Minute)}
	arch := []flow.PassLeft{{Seq: 1, Left: flow.Left{TaskID: "KW-91", FinishedAt: run.FinishedAt, Reason: "archived"}}}

	// Exact match pairs run with l and leaves separateOut nil.
	runLeft, sep := matchShowLeft(run, flow.Left{TaskID: "KW-91", FinishedAt: run.FinishedAt, Reason: "same"}, arch)
	if runLeft == nil || runLeft.Reason != "same" || sep != nil {
		t.Fatalf("exact match = (%+v, %+v)", runLeft, sep)
	}

	// Newer uncollected output renders separately alongside the archived run output.
	runLeft, sep = matchShowLeft(run, flow.Left{TaskID: "KW-91", FinishedAt: now, Reason: "newer"}, arch)
	if runLeft == nil || runLeft.Reason != "archived" || sep == nil || sep.Reason != "newer" {
		t.Fatalf("newer output = (%+v, %+v)", runLeft, sep)
	}

	// Older output when archive matches the run is omitted from separateOut.
	runLeft, sep = matchShowLeft(run, flow.Left{TaskID: "KW-91", FinishedAt: now.Add(-20 * time.Minute), Reason: "older"}, arch)
	if runLeft == nil || runLeft.Reason != "archived" || sep != nil {
		t.Fatalf("older output with archive = (%+v, %+v)", runLeft, sep)
	}

	// Unmatched output without archive renders as separateOut only.
	runLeft, sep = matchShowLeft(run, flow.Left{TaskID: "KW-91", FinishedAt: now.Add(-20 * time.Minute), Reason: "preserved"}, nil)
	if runLeft != nil || sep == nil || sep.Reason != "preserved" {
		t.Fatalf("unmatched preserved output = (%+v, %+v)", runLeft, sep)
	}
}

func TestPlanDisplayStageAndListDisplayState(t *testing.T) {
	cases := []struct {
		name  string
		state store.State
		stage string
		want  string
	}{
		{"found hydrate", store.Found, store.StageHydrate, task.StageHydrating},
		{"found hydrating", store.Found, " Hydrating ", task.StageHydrating},
		{"found plan", store.Found, store.StagePlan, task.StagePlanning},
		{"found planning", store.Found, task.StagePlanning, task.StagePlanning},
		{"found default triage", store.Found, "triage", task.StageTriaging},
		{"triaged hydrate", store.Triaged, store.StageHydrate, task.StageHydrating},
		{"triaged default plan", store.Triaged, "", task.StagePlanning},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := planDisplayStage(tc.state, tc.stage); got != tc.want {
				t.Errorf("planDisplayStage(%q, %q) = %q, want %q", tc.state, tc.stage, got, tc.want)
			}
		})
	}

	e, _, _, _ := pageEnv(t)
	dirs, err := e.dirs()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	plansDir := filepath.Join(dirs.Outputs.State, "plans")
	if err := os.MkdirAll(plansDir, 0o700); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(task.PlanProgress{RecordID: "KW-92", Stage: store.StageHydrate, StartedAt: now, UpdatedAt: now})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(plansDir, "kw-92.progress.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	rec := store.Record{ID: "KW-92", State: store.Triaged}
	if got := listDisplayState(dirs, queue.Snapshot{}, nil, rec, now); got != task.StageHydrating {
		t.Errorf("listDisplayState(active) = %q, want %q", got, task.StageHydrating)
	}
	if got := listDisplayState(dirs, queue.Snapshot{Paused: true}, nil, rec, now); got != string(store.Triaged) {
		t.Errorf("listDisplayState(paused) = %q, want %q", got, store.Triaged)
	}
}

func TestRenderShowPreservesErrorPrecedenceAndFallbacks(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	rec := store.Record{ID: "KW-93", State: store.Queued}

	var buf bytes.Buffer
	err := renderShow(&buf, &showInput{rec: rec, now: now, progErr: errors.New("bad progress")})
	if err == nil || !strings.Contains(err.Error(), "KW-93's live progress can't be read: bad progress") {
		t.Fatalf("renderShow(progErr) = %v", err)
	}

	buf.Reset()
	err = renderShow(&buf, &showInput{rec: rec, now: now, planErr: errors.New("bad plan")})
	if err == nil || !strings.Contains(err.Error(), "KW-93's live planning progress can't be read: bad plan") {
		t.Fatalf("renderShow(planErr) = %v", err)
	}

	buf.Reset()
	err = renderShow(&buf, &showInput{
		rec:     rec,
		now:     now,
		hasRun:  true,
		leftErr: errors.New("missing result"),
		progErr: errors.New("ignored when hasRun"),
	})
	if err == nil || !strings.Contains(err.Error(), "what KW-93's last run left can't be read: missing result") {
		t.Fatalf("renderShow(hasRun + leftErr + progErr) = %v", err)
	}
}
