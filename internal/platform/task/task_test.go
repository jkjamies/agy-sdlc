package task

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jkjamies/agy-sdlc/internal/platform/ctxbundle"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/uiverify"
)

func TestLoadAppliesDefaults(t *testing.T) {
	p := filepath.Join(t.TempDir(), "t.json")
	if err := os.WriteFile(p, []byte(`{"id":"T-1","repo":"r","base_ref":"main","ticket":{"key":"T-1","title":"x"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if got.Kind != KindNew || got.Budget.CheckFixes() != DefaultCheckFixes || time.Duration(got.Budget.AgentTimeout) != 20*time.Minute {
		t.Fatalf("defaults not applied: %+v", got)
	}
}

func TestValidate(t *testing.T) {
	two, eleven := 2, 11
	ok := Task{ID: "T-1", Kind: KindNew, Repo: "r", BaseRef: "main", Ticket: Ticket{Title: "x"}, Budget: Budget{MaxCheckFixes: &two}}
	if err := ok.Validate(); err != nil {
		t.Fatalf("valid task rejected: %v", err)
	}
	resumed := ok
	resumed.Resume = true
	resumed.Context = &ctxbundle.Bundle{Version: 1, RecordID: "T-1", Items: []ctxbundle.Item{{ID: "discussion-1", Kind: "discussion", Source: "discussion", Body: "Questions asked:\n1. Which port?\n\nOwner's reply:\n8080"}}}
	if err := resumed.Validate(); err != nil {
		t.Fatalf("valid resumed task rejected: %v", err)
	}
	bad := []Task{
		func() Task { t := ok; t.ID = "../escape"; return t }(), // the ID becomes a directory name
		func() Task { t := ok; t.Repo = ""; return t }(),
		func() Task { t := ok; t.Ticket = Ticket{}; return t }(),
		func() Task { t := ok; t.Budget.MaxCheckFixes = &eleven; return t }(),
		func() Task { t := ok; t.Budget.MinorThreshold = &eleven; return t }(),
		func() Task { t := ok; t.Kind = KindResolve; return t }(),           // a resolve task needs its pull request
		func() Task { t := ok; t.PR = &PullRequest{Number: 1}; return t }(), // and only resolve tasks have one
		func() Task { t := ok; t.Risk = "critical"; return t }(),            // unknown triage risk
	}
	for _, risk := range []string{"", RiskLow, RiskMedium, RiskHigh} {
		good := ok
		good.Risk = risk
		if err := good.Validate(); err != nil {
			t.Errorf("valid risk %q rejected: %v", risk, err)
		}
	}
	for i, b := range bad {
		if err := b.Validate(); err == nil {
			t.Errorf("case %d: invalid task accepted: %+v", i, b)
		}
	}
}

func TestBudgetDefaultsAndLimits(t *testing.T) {
	var b Budget
	if b.Tokens() != 7_500_000 || b.ResetContext() != DefaultResetContextTokens || b.CheckFixes() != 5 || b.Minors() != 3 || b.Duration() != 3*time.Hour || b.MaxRounds() != 12 || b.Validate() != nil {
		t.Fatalf("an empty budget = tokens %d, resetContext %d, checkFixes %d, minors %d, maxRounds %d, %v",
			b.Tokens(), b.ResetContext(), b.CheckFixes(), b.Minors(), b.MaxRounds(), b.Validate())
	}
	i64 := func(v int64) *int64 { return &v }
	for _, c := range []struct {
		b  Budget
		ok bool
	}{
		{Budget{MaxTokens: 10_000}, true},
		{Budget{MaxTokens: 75_000_000}, true},
		{Budget{MaxTokens: 9_999}, false},
		{Budget{MaxTokens: 75_000_001}, false},
		{Budget{MaxTokens: -1}, false},
		{Budget{ResetContextTokens: i64(0)}, true},
		{Budget{ResetContextTokens: i64(25_000)}, true},
		{Budget{ResetContextTokens: i64(1_000_000)}, true},
		{Budget{ResetContextTokens: i64(-1)}, false},
		{Budget{ResetContextTokens: i64(24_999)}, false},
		{Budget{ResetContextTokens: i64(1_000_001)}, false},
		{Budget{AgentTimeout: Duration(-time.Second)}, false},
		{Budget{AgentTimeout: Duration(2 * time.Hour)}, true},
		{Budget{AgentTimeout: Duration(2*time.Hour + time.Second)}, false},
		{Budget{MaxDuration: Duration(10 * time.Minute)}, true},
		{Budget{MaxDuration: Duration(12 * time.Hour)}, true},
		{Budget{MaxDuration: Duration(9 * time.Minute)}, false},
		{Budget{MaxDuration: Duration(13 * time.Hour)}, false},
		{Budget{MaxDuration: Duration(-time.Minute)}, false},
	} {
		if err := c.b.Validate(); (err == nil) != c.ok {
			t.Errorf("Validate(%+v) = %v, want ok %v", c.b, err, c.ok)
		}
	}
	// A task is checked with its budget.
	task := Task{ID: "T-1", Kind: KindNew, Repo: "r", BaseRef: "main", Ticket: Ticket{Title: "x"}, Budget: Budget{MaxTokens: 1}}
	if err := task.Validate(); err == nil {
		t.Fatal("a task with an out-of-range budget was accepted")
	}
	// Round context fields serialize when set and omit when zero.
	rd := Round{N: 2, ContextReset: true, ContextTokens: 92_500}
	raw, err := json.Marshal(rd)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"context_reset":true`) || !strings.Contains(string(raw), `"context_tokens":92500`) {
		t.Fatalf("Round marshal = %s", raw)
	}
	var decoded Round
	if err := json.Unmarshal(raw, &decoded); err != nil || !decoded.ContextReset || decoded.ContextTokens != 92_500 {
		t.Fatalf("Round unmarshal = %+v, %v", decoded, err)
	}
	emptyRaw, err := json.Marshal(Round{N: 1})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(emptyRaw), "context_reset") || strings.Contains(string(emptyRaw), "context_tokens") {
		t.Fatalf("zero Round serialized context fields: %s", emptyRaw)
	}
}

func TestExplicitZeroCheckFixesIsKept(t *testing.T) {
	p := filepath.Join(t.TempDir(), "t.json")
	body := `{"id":"T-1","repo":"r","base_ref":"main","ticket":{"title":"x"},"budget":{"max_check_fixes":0}}`
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if got.Budget.CheckFixes() != 0 {
		t.Fatalf("CheckFixes() = %d, want the explicit 0 kept", got.Budget.CheckFixes())
	}
}

func TestValidateResolve(t *testing.T) {
	sha := "0123456789abcdef0123456789abcdef01234567"
	baseSHA := "fedcba9876543210fedcba9876543210fedcba98"
	thread := Thread{ID: "T1", CommentID: 9, Path: "a.ts", Asks: []Ask{{Author: "jkjamies", Body: "rename"}}}
	ok := Task{ID: "kw-pr7-r1", Kind: KindResolve, Repo: "r", BaseRef: "main", Ticket: Ticket{Title: "KW-1: x"},
		PR: &PullRequest{Number: 7, HeadRef: "agy/KW-1", HeadSHA: sha, Round: 1, Threads: []Thread{thread}}}
	if err := ok.Validate(); err != nil {
		t.Fatalf("valid resolve task rejected: %v", err)
	}
	with := func(f func(p *PullRequest)) Task {
		t := ok
		pr := *ok.PR
		pr.Threads = append([]Thread{}, ok.PR.Threads...)
		f(&pr)
		t.PR = &pr
		return t
	}
	// A round can be for failing checks, owner comments, or base sync alone, or combined with threads.
	check := Check{ID: "C1", Name: "e2e", Summary: "1 failed"}
	prComment := PRComment{ID: "P1", CommentID: 42, Author: "jkjamies", Body: "also update AGENTS.md"}
	for name, good := range map[string]Task{
		"checks alone":         with(func(p *PullRequest) { p.Threads, p.Checks = nil, []Check{check} }),
		"threads and checks":   with(func(p *PullRequest) { p.Checks = []Check{check} }),
		"comments alone":       with(func(p *PullRequest) { p.Threads, p.Comments = nil, []PRComment{prComment} }),
		"threads and comments": with(func(p *PullRequest) { p.Comments = []PRComment{prComment} }),
		"base sync alone":      with(func(p *PullRequest) { p.Threads, p.BaseSHA = nil, baseSHA }),
		"threads and sync":     with(func(p *PullRequest) { p.BaseSHA = baseSHA }),
	} {
		if err := good.Validate(); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	bad := map[string]Task{
		"short sha":                    with(func(p *PullRequest) { p.HeadSHA = sha[:8] }),
		"short base sha":               with(func(p *PullRequest) { p.BaseSHA = baseSHA[:8] }),
		"same head and base sha":       with(func(p *PullRequest) { p.BaseSHA = sha }),
		"no round":                     with(func(p *PullRequest) { p.Round = 0 }),
		"no threads or checks":         with(func(p *PullRequest) { p.Threads = nil }),
		"a check with a thread's ID":   with(func(p *PullRequest) { p.Checks = []Check{{ID: "T1", Name: "e2e"}} }),
		"a check with no name":         with(func(p *PullRequest) { p.Checks = []Check{{ID: "C1", Name: " "}} }),
		"two checks with one ID":       with(func(p *PullRequest) { p.Checks = []Check{check, check} }),
		"a comment with a thread's ID": with(func(p *PullRequest) { p.Comments = []PRComment{{ID: "T1", CommentID: 1, Body: "x"}} }),
		"a comment with no ID":         with(func(p *PullRequest) { p.Comments = []PRComment{{CommentID: 1, Body: "x"}} }),
		"a comment with bad commentID": with(func(p *PullRequest) { p.Comments = []PRComment{{ID: "P1", CommentID: 0, Body: "x"}} }),
		"a comment with blank body":    with(func(p *PullRequest) { p.Comments = []PRComment{{ID: "P1", CommentID: 1, Body: "  "}} }),
		"duplicate thread":             with(func(p *PullRequest) { p.Threads = append(p.Threads, thread) }),
		"nothing asked":                with(func(p *PullRequest) { p.Threads[0].Asks = nil }),
		"no comment":                   with(func(p *PullRequest) { p.Threads[0].CommentID = 0 }),
	}
	for name, b := range bad {
		if err := b.Validate(); err == nil {
			t.Errorf("%s: invalid resolve task accepted", name)
		}
	}
	resumed := ok
	resumed.Resume = true
	if err := resumed.Validate(); err == nil || !strings.Contains(err.Error(), "only new tasks can resume") {
		t.Fatalf("resolve task with resume: Validate() = %v", err)
	}
}

func TestAnAnswerIsAVerdictOrNeedsAPerson(t *testing.T) {
	for verdict, want := range map[string]string{
		VerdictFixed:       VerdictFixed,
		VerdictInvalid:     VerdictInvalid,
		VerdictNeedsPerson: VerdictNeedsPerson,
		"":                 VerdictNeedsPerson,
		"maybe":            VerdictNeedsPerson,
	} {
		if got := (ThreadOutcome{Verdict: verdict}).Answer(); got != want {
			t.Errorf("Answer() of %q = %q, want %q", verdict, got, want)
		}
	}
}

func TestOnlyAReadyOrUnreviewedChangeGoesUp(t *testing.T) {
	for o, want := range map[Outcome]bool{ReadyForPR: true, Unreviewed: true, NeedsHuman: false, Failed: false, "merged": false} {
		if got := o.Publishable(); got != want {
			t.Errorf("%s.Publishable() = %v, want %v", o, got, want)
		}
	}
}

func TestAModelIsNamedSoAgyCantReadAFlag(t *testing.T) {
	for name, want := range map[string]bool{"gemini-3.8-flash-high": true, "gemini-4-argon-high": true, "gpt-oss-120b-medium": true,
		"-x": false, "--sandbox=false": false, "": false, "two words": false, strings.Repeat("a", 101): false} {
		if got := ValidModel(name); got != want {
			t.Errorf("ValidModel(%q) = %v, want %v", name, got, want)
		}
	}
	b := Budget{Model: "--sandbox=false"}
	if err := b.Validate(); err == nil || !strings.Contains(err.Error(), "isn't a model's name") {
		t.Fatalf("Validate() = %v", err)
	}
	for _, m := range []string{DefaultModel, DefaultPlanModel, DefaultHydratorModel} {
		if b.Model = m; b.Validate() != nil {
			t.Fatalf("Validate(%q) = %v", m, b.Validate())
		}
	}
}

func TestBranchOnlyScheduledTaskValidation(t *testing.T) {
	good := Task{
		ID:             "SCHED-kt-to-go-20261105",
		Kind:           KindNew,
		Repo:           "kodalitywasm",
		BaseRef:        "main",
		Ticket:         Ticket{Source: "schedule:kt-to-go", Key: "SCHED-kt-to-go-20261105", Title: "Migrate package"},
		NoPR:           true,
		ScheduleBranch: "agy/sched-kt-to-go",
	}
	if err := good.Validate(); err != nil {
		t.Fatalf("good.Validate() = %v", err)
	}
	resolveWithNoPR := good
	resolveWithNoPR.Kind = KindResolve
	if err := resolveWithNoPR.Validate(); err == nil {
		t.Fatalf("expected error for resolve task with NoPR")
	}
	badBranch := good
	badBranch.ScheduleBranch = "main"
	if err := badBranch.Validate(); err == nil {
		t.Fatalf("expected error for non-agy ScheduleBranch")
	}
	withScheduleBranchNoFlag := good
	withScheduleBranchNoFlag.NoPR = false
	if err := withScheduleBranchNoFlag.Validate(); err == nil {
		t.Fatalf("expected error for ScheduleBranch without NoPR")
	}
}

func TestTaskRepoConfigDefaultsAndValidation(t *testing.T) {
	p := filepath.Join(t.TempDir(), "t.json")
	raw := `{"id":"T-1","repo":"demo","base_ref":"main","ticket":{"title":"x"},"repo_config":{"clone_url":"git@github.com:o/demo.git","base_branch":"main","checks":[{"name":"t","command":["true"]}]}}`
	if err := os.WriteFile(p, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := Load(p)
	if err != nil || got.RepoConfig.Name != "demo" || len(got.RepoConfig.BlockingSeverities) == 0 {
		t.Fatalf("Load() = %+v, %v", got, err)
	}
	got.RepoConfig.Name = "other"
	if err := got.Validate(); err == nil || !strings.Contains(err.Error(), "does not match repo") {
		t.Fatalf("Validate() with mismatched repo_config.name = %v", err)
	}
	got.RepoConfig.Name = "demo"
	got.RepoConfig.BaseBranch = ""
	if err := got.Validate(); err == nil || !strings.Contains(err.Error(), "repo_config") {
		t.Fatalf("Validate() with invalid repo_config = %v", err)
	}
}

func TestResultMatchesScope(t *testing.T) {
	tk := Task{
		ID:     "KW-12",
		Kind:   KindNew,
		Repo:   "demo",
		Ticket: Ticket{Source: "jira", Key: "KW-12", Title: "Fix parser", Body: "Handle edge case."},
	}
	res := Result{TaskID: "kw-12", Repo: "DEMO", Ticket: tk.Ticket}
	if !res.MatchesScope(tk) {
		t.Fatalf("MatchesScope() = false on matching scope: res=%+v tk=%+v", res, tk)
	}
	for _, bad := range []Result{
		{TaskID: "OTHER-1", Repo: "demo", Ticket: tk.Ticket},
		{TaskID: "KW-12", Repo: "", Ticket: tk.Ticket},
		{TaskID: "KW-12", Repo: "other", Ticket: tk.Ticket},
		{TaskID: "KW-12", Repo: "demo", Ticket: Ticket{Source: "github", Key: "KW-12", Title: "Fix parser", Body: "Handle edge case."}},
		{TaskID: "KW-12", Repo: "demo", Ticket: Ticket{Source: "jira", Key: "KW-99", Title: "Fix parser", Body: "Handle edge case."}},
		{TaskID: "KW-12", Repo: "demo", Ticket: Ticket{Source: "jira", Key: "KW-12", Title: "Edited title", Body: "Handle edge case."}},
		{TaskID: "KW-12", Repo: "demo", Ticket: Ticket{Source: "jira", Key: "KW-12", Title: "Fix parser", Body: "Edited body."}},
	} {
		if bad.MatchesScope(tk) {
			t.Errorf("MatchesScope() = true on mismatched result %+v", bad)
		}
	}
	if (Result{BypassedFindings: []BypassedFinding{{Severity: "minor", Blocking: false}}}).HasBypassedBlocking() {
		t.Fatal("HasBypassedBlocking() = true for non-blocking bypassed finding")
	}
	if !(Result{BypassedFindings: []BypassedFinding{{Severity: "major", Blocking: true}}}).HasBypassedBlocking() {
		t.Fatal("HasBypassedBlocking() = false for blocking bypassed finding")
	}
	if (Result{}).HasProtectedFiles() {
		t.Fatal("HasProtectedFiles() = true on empty ProtectedFiles")
	}
	if !(Result{ProtectedFiles: []string{"AGENTS.md"}}).HasProtectedFiles() {
		t.Fatal("HasProtectedFiles() = false when ProtectedFiles is non-empty")
	}
}

func TestResolveTaskCheckTextRoundTrip(t *testing.T) {
	p := filepath.Join(t.TempDir(), "resolve.json")
	raw := `{"id":"R-1","kind":"resolve","repo":"demo","base_ref":"main","ticket":{"title":"x"},"pr":{"number":9,"head_ref":"agy/r-1","head_sha":"0123456789abcdef0123456789abcdef01234567","round":1,"checks":[{"id":"C1","name":"test","summary":"1 failed","text":"full check output"}]}}`
	if err := os.WriteFile(p, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := Load(p)
	if err != nil {
		t.Fatalf("Load() = %v", err)
	}
	if len(got.PR.Checks) != 1 || got.PR.Checks[0].Text != "full check output" {
		t.Fatalf("Checks = %+v", got.PR.Checks)
	}
}

func TestSummarizeRoundsAndProgressRoundTrip(t *testing.T) {
	if got := SummarizeRounds(nil); got != nil {
		t.Fatalf("SummarizeRounds(nil) = %+v, want nil", got)
	}
	rounds := []Round{
		{
			N:            1,
			AgentSeconds: 12.5,
			Tokens:       500,
			Usage:        Usage{Input: 300, Output: 200},
			Checks:       []CheckResult{{Name: "test", OK: true, Seconds: 4.2, Log: "logs/round-1-test.log"}},
			Review:       &Review{Clean: true, Blocking: 0, BySeverity: map[string]int{"minor": 1}, Log: "logs/review-1.ndjson", Seconds: 8.1},
			Verdict:      "clean",
		},
	}
	sum := SummarizeRounds(rounds)
	if len(sum) != 1 || sum[0].Review == nil || sum[0].Review.BySeverity["minor"] != 1 {
		t.Fatalf("SummarizeRounds() = %+v", sum)
	}
	// Cloned slices and maps must not alias the source round.
	rounds[0].Checks[0].OK = false
	rounds[0].Review.BySeverity["minor"] = 99
	if !sum[0].Checks[0].OK || sum[0].Review.BySeverity["minor"] != 1 {
		t.Fatalf("SummarizeRounds() aliased source: %+v", sum[0])
	}
	now := time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC)
	stepIdx := 12
	prog := Progress{
		TaskID:         "KW-1",
		Repo:           "demo",
		Resume:         true,
		Stage:          StageAgent,
		Round:          1,
		MaxRounds:      10,
		AgentReason:    `fixing check "vet"`,
		StepIndex:      &stepIdx,
		StepState:      "ACTIVE",
		StepTool:       "edit_file",
		StepTarget:     "main.go",
		StepBreadcrumb: "[+1.0s] step 12 edit_file main.go [active]",
		Rounds:         sum,
		StartedAt:      now,
		UpdatedAt:      now,
		MaxDuration:    3 * time.Hour,
		TotalTokens:    500,
		MaxTokens:      7_500_000,
		Usage:          Usage{Input: 300, Output: 200, Thinking: 50, CacheRead: 900},
		RoundTokens:    200,
		RoundUsage:     Usage{Input: 120, Output: 80, Thinking: 20, CacheRead: 400},
		LastStepUsage:  &Usage{Input: 40, Output: 10, Thinking: 5, CacheRead: 100},
	}
	raw, err := json.Marshal(prog)
	if err != nil {
		t.Fatal(err)
	}
	var got Progress
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, prog) {
		t.Fatalf("Progress round-trip = %+v\nwant %+v", got, prog)
	}

	res := Result{
		Rounds: []Round{
			{N: 1, Usage: Usage{Input: 100, Output: 40, Thinking: 10, CacheRead: 300}},
			{N: 2, Usage: Usage{Input: -5, Output: 20, Thinking: -2, CacheRead: 50}},
		},
	}
	wantUsage := Usage{Input: 100, Output: 60, Thinking: 10, CacheRead: 350}
	if gotUsage := res.Usage(); gotUsage != wantUsage {
		t.Fatalf("Result.Usage() = %+v, want %+v", gotUsage, wantUsage)
	}
	if emptyUsage := (Result{}).Usage(); emptyUsage != (Usage{}) {
		t.Fatalf("empty Result.Usage() = %+v, want zero", emptyUsage)
	}
}

func TestReviewStatsAndNormalizeSeverity(t *testing.T) {
	cases := map[string]string{
		"CRITICAL":   "critical",
		" Critical ": "critical",
		"Major":      "major",
		"minor":      "minor",
		"nitpick":    "nitpick",
		"Trivial":    "nitpick",
		"INFO":       "nitpick",
		"unknown":    "nitpick",
		"":           "nitpick",
	}
	for raw, want := range cases {
		if got := NormalizeSeverity(raw); got != want {
			t.Errorf("NormalizeSeverity(%q) = %q, want %q", raw, got, want)
		}
	}

	var empty ReviewStats
	if empty.HasActivity() {
		t.Fatal("empty ReviewStats.HasActivity() = true")
	}
	if empty.TotalRuns() != 0 {
		t.Fatalf("empty TotalRuns() = %d, want 0", empty.TotalRuns())
	}

	var stats ReviewStats
	stats.CLIReviews = 2
	stats.PRReviews = 1
	stats.AddSeverity("CRITICAL", 1)
	stats.AddSeverity("major", 2)
	stats.AddSeverity("minor", 3)
	stats.AddSeverity("trivial", 4)
	stats.AddSeverity("major", 0)
	stats.Accepted = 3
	stats.Rejected = 2
	stats.Escalated = 1
	if stats.TotalRuns() != 3 {
		t.Fatalf("TotalRuns() = %d, want 3", stats.TotalRuns())
	}
	if !stats.HasActivity() {
		t.Fatal("HasActivity() = false on populated ReviewStats")
	}
	var merged ReviewStats
	merged.Add(stats)
	merged.Add(ReviewStats{PRReviews: 1, Escalated: 1})
	want := ReviewStats{
		CLIReviews: 2,
		PRReviews:  2,
		Critical:   1,
		Major:      2,
		Minor:      3,
		Nitpick:    4,
		Accepted:   3,
		Rejected:   2,
		Escalated:  2,
	}
	if !reflect.DeepEqual(merged, want) {
		t.Fatalf("merged = %+v, want %+v", merged, want)
	}
}

func TestPassModeAndPreCheckInfraFailure(t *testing.T) {
	modeCases := []struct {
		name string
		tk   Task
		want string
	}{
		{name: "implementing", tk: Task{Kind: KindNew}, want: "implementing"},
		{name: "continue", tk: Task{Kind: KindNew, Resume: true}, want: "continue"},
		{name: "fix round numbered", tk: Task{Kind: KindResolve, PR: &PullRequest{Round: 3}}, want: "fix round 3"},
		{name: "fix round unnumbered", tk: Task{Kind: KindResolve}, want: "fix round"},
	}
	for _, tc := range modeCases {
		if got := tc.tk.PassMode(); got != tc.want {
			t.Errorf("%s: PassMode() = %q, want %q", tc.name, got, tc.want)
		}
	}

	infraCases := []struct {
		name    string
		reason  string
		res     Result
		haveRes bool
		want    bool
	}{
		{name: "saved patch reason", reason: "stage saved patch: error", haveRes: false, want: false},
		{name: "no result non-patch", reason: "worker lock timeout", haveRes: false, want: true},
		{name: "zero rounds checkout error", reason: "checkout: dial tcp timeout", res: Result{Reason: "checkout: dial tcp timeout"}, haveRes: true, want: true},
		{name: "zero rounds saved patch in result", reason: "failed", res: Result{Reason: "saved patch unavailable"}, haveRes: true, want: false},
		{name: "final round ran checks", reason: "agent run untrusted: stall", res: Result{Rounds: []Round{{N: 1, Checks: []CheckResult{{Name: "test", OK: false}}}}}, haveRes: true, want: false},
		{name: "final round ran review", reason: "agent: crash", res: Result{Rounds: []Round{{N: 1, Review: &Review{Clean: false}}}}, haveRes: true, want: false},
		{name: "final round stall pre-check", reason: "agent run untrusted: agy stalled for 20m0s without output", res: Result{Rounds: []Round{{N: 1}}}, haveRes: true, want: true},
		{name: "final round agent error pre-check", reason: "agent: exit status 1", res: Result{Rounds: []Round{{N: 1}}}, haveRes: true, want: true},
		{name: "final round verdict agent failed", reason: "failed", res: Result{Rounds: []Round{{N: 1, Verdict: "agent failed to run"}}}, haveRes: true, want: true},
		{name: "final round verdict continuation failed", reason: "failed", res: Result{Rounds: []Round{{N: 1, Verdict: "continuation failed"}}}, haveRes: true, want: true},
		{name: "final round non-infra failure", reason: "agent exited 2", res: Result{Reason: "agent exited 2", Rounds: []Round{{N: 1, Verdict: "bad patch"}}}, haveRes: true, want: false},
	}
	for _, tc := range infraCases {
		if got := IsPreCheckInfraFailure(tc.reason, tc.res, tc.haveRes); got != tc.want {
			t.Errorf("%s: IsPreCheckInfraFailure() = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestPlanTargetsValidationCleaningAndBackwardCompatibility(t *testing.T) {
	// CleanTargetPath and ValidTargetPath accept clean repo-relative paths and reject escapes.
	for _, tc := range []struct {
		raw       string
		wantClean string
		wantOK    bool
		wantValid bool
	}{
		{raw: "main.go", wantClean: "main.go", wantOK: true, wantValid: true},
		{raw: "internal/worker/run/run.go", wantClean: "internal/worker/run/run.go", wantOK: true, wantValid: true},
		{raw: "./new.go", wantClean: "new.go", wantOK: true, wantValid: false},
		{raw: "./internal/foo.go", wantClean: "internal/foo.go", wantOK: true, wantValid: false},
		{raw: "  internal/foo.go  ", wantClean: "internal/foo.go", wantOK: true, wantValid: false},
		{raw: "", wantOK: false},
		{raw: "   ", wantOK: false},
		{raw: ".", wantOK: false},
		{raw: "./", wantOK: false},
		{raw: "./ new.go", wantOK: false},
		{raw: "dir/new.go /.", wantOK: false},
		{raw: "/etc/passwd", wantOK: false},
		{raw: "~/secret", wantOK: false},
		{raw: "-flag.go", wantOK: false},
		{raw: "./-flag.go", wantOK: false},
		{raw: "./~home.go", wantOK: false},
		{raw: "../escape.go", wantOK: false},
		{raw: "a/../b.go", wantOK: false},
		{raw: "a//b.go", wantOK: false},
		{raw: "a/b/", wantOK: false},
		{raw: `a\b.go`, wantOK: false},
		{raw: ".git/config", wantOK: false},
		{raw: "sub/.GIT/hooks", wantOK: false},
		{raw: "sub/.git./x", wantOK: false},
		{raw: "sub/.git /x", wantOK: false},
		{raw: "a\nb.go", wantOK: false},
		{raw: "a\x00b.go", wantOK: false},
		{raw: "a\x1bb.go", wantOK: false},
		{raw: strings.Repeat("a", MaxPlanTargetPath+1), wantOK: false},
	} {
		got, ok := CleanTargetPath(tc.raw)
		if ok != tc.wantOK || got != tc.wantClean {
			t.Errorf("CleanTargetPath(%q) = %q, %v; want %q, %v", tc.raw, got, ok, tc.wantClean, tc.wantOK)
		}
		if ok && !ValidTargetPath(got) {
			t.Errorf("CleanTargetPath(%q) returned noncanonical %q rejected by ValidTargetPath", tc.raw, got)
		}
		if v := ValidTargetPath(tc.raw); v != tc.wantValid {
			t.Errorf("ValidTargetPath(%q) = %v; want %v", tc.raw, v, tc.wantValid)
		}
	}

	// Drift classification helper.
	for drift, want := range map[PlanTargetDrift]bool{
		DriftUnchanged:       false,
		DriftPlannedNew:      false,
		DriftModified:        true,
		DriftDeleted:         true,
		DriftCreatedUpstream: true,
	} {
		if got := drift.Drifted(); got != want {
			t.Errorf("PlanTargetDrift(%q).Drifted() = %v; want %v", drift, got, want)
		}
	}

	// ClonePlanTargets deep-copies Symbols and EqualPlanTargets compares value equality.
	shaA := strings.Repeat("a", 40)
	shaB := strings.Repeat("b", 40)
	orig := []PlanTarget{{Path: "a.go", BlobSHA: shaA, Symbols: []string{"Foo", "Bar"}, Why: "update"}}
	cloned := ClonePlanTargets(orig)
	if !EqualPlanTargets(orig, cloned) {
		t.Fatalf("EqualPlanTargets(orig, cloned) = false")
	}
	cloned[0].Symbols[0] = "Mutated"
	if orig[0].Symbols[0] != "Foo" || EqualPlanTargets(orig, cloned) {
		t.Fatalf("ClonePlanTargets aliased Symbols slice: orig=%+v cloned=%+v", orig, cloned)
	}
	if ClonePlanTargets(nil) != nil {
		t.Fatal("ClonePlanTargets(nil) != nil")
	}

	// Backward compatibility: omitting PlanBaseSHA and PlanTargets validates and omits in JSON.
	base := Task{ID: "T-1", Kind: KindNew, Repo: "r", BaseRef: "main", Ticket: Ticket{Title: "x"}}
	if err := base.Validate(); err != nil {
		t.Fatalf("base.Validate() = %v", err)
	}
	rawEmpty, err := json.Marshal(base)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawEmpty), "plan_base_sha") || strings.Contains(string(rawEmpty), "plan_targets") {
		t.Fatalf("omitted plan target fields serialized: %s", rawEmpty)
	}

	// Valid task with PlanBaseSHA and existing + planned-new targets.
	withTargets := base
	withTargets.PlanBaseSHA = shaA
	withTargets.PlanTargets = []PlanTarget{
		{Path: "a.go", BlobSHA: shaB, Symbols: []string{"Foo"}, Why: "modify Foo"},
		{Path: "new.go", Symbols: []string{"NewHelper"}, Why: "add helper"},
	}
	if err := withTargets.Validate(); err != nil {
		t.Fatalf("withTargets.Validate() = %v", err)
	}
	rawFull, err := json.Marshal(withTargets)
	if err != nil {
		t.Fatal(err)
	}
	var decoded Task
	if err := json.Unmarshal(rawFull, &decoded); err != nil || decoded.PlanBaseSHA != shaA || !EqualPlanTargets(decoded.PlanTargets, withTargets.PlanTargets) {
		t.Fatalf("round-trip decoded = %+v, %v", decoded, err)
	}

	// Validation rejections.
	tooMany := make([]PlanTarget, MaxPlanTargets+1)
	for i := range tooMany {
		tooMany[i] = PlanTarget{Path: fmt.Sprintf("f%d.go", i)}
	}
	tooManySyms := make([]string, MaxPlanTargetSymbols+1)
	for i := range tooManySyms {
		tooManySyms[i] = "Sym"
	}
	longSym := strings.Repeat("s", MaxPlanTargetSymbol+1)
	longWhy := strings.Repeat("w", MaxPlanTargetWhy+1)
	badTargets := func(ts ...PlanTarget) Task {
		tk := base
		tk.PlanTargets = ts
		return tk
	}
	badBaseSHA := base
	badBaseSHA.PlanBaseSHA = "abc"
	for name, bad := range map[string]Task{
		"short plan_base_sha": badBaseSHA,
		"too many targets":    badTargets(tooMany...),
		"invalid path":        badTargets(PlanTarget{Path: "../x.go"}),
		"duplicate path":      badTargets(PlanTarget{Path: "a.go"}, PlanTarget{Path: "a.go"}),
		"bad blob sha":        badTargets(PlanTarget{Path: "a.go", BlobSHA: "notsha"}),
		"too many symbols":    badTargets(PlanTarget{Path: "a.go", Symbols: tooManySyms}),
		"empty symbol":        badTargets(PlanTarget{Path: "a.go", Symbols: []string{"  "}}),
		"control char symbol": badTargets(PlanTarget{Path: "a.go", Symbols: []string{"Foo\nBar"}}),
		"oversized symbol":    badTargets(PlanTarget{Path: "a.go", Symbols: []string{longSym}}),
		"oversized why":       badTargets(PlanTarget{Path: "a.go", Why: longWhy}),
		"control char why":    badTargets(PlanTarget{Path: "a.go", Why: "bad\nwhy"}),
	} {
		if err := bad.Validate(); err == nil {
			t.Errorf("%s: invalid task accepted", name)
		}
	}
}

func TestProgressAddressingSerializationAndClipping(t *testing.T) {
	t.Parallel()
	emptyProg := Progress{TaskID: "KW-1", Stage: StageAgent}
	emptyRaw, err := json.Marshal(emptyProg)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(emptyRaw), `"addressing"`) {
		t.Fatalf("empty Addressing serialized in JSON: %s", emptyRaw)
	}

	prog := Progress{
		TaskID: "KW-1",
		Stage:  StageAgent,
		Addressing: []ProgressItem{
			{Kind: "blocking", Severity: "major", Where: "main.go:12", Summary: "Fix nil dereference"},
			{Kind: "thread", Where: "ui.go:4", Summary: "alice: rename variable…", Detail: "alice: rename variable\n\nbob: also update tests"},
		},
	}
	raw, err := json.Marshal(prog)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"addressing":[`) {
		t.Fatalf("populated Addressing missing from JSON: %s", raw)
	}
	if strings.Contains(string(raw), `"Fix nil dereference","detail"`) {
		t.Fatalf("empty Detail serialized in JSON: %s", raw)
	}
	if !strings.Contains(string(raw), `"detail":"alice: rename variable\n\nbob: also update tests"`) {
		t.Fatalf("populated Detail missing from JSON: %s", raw)
	}
	var decoded Progress
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(decoded.Addressing, prog.Addressing) {
		t.Fatalf("Addressing round-trip = %+v, want %+v", decoded.Addressing, prog.Addressing)
	}

	if got := ClipProgressFirstLine("  \n\tfirst\u202e\x1b line\r\nsecond line  ", MaxProgressItemRunes); got != "first line…" {
		t.Fatalf("ClipProgressFirstLine(multiline) = %q, want %q", got, "first line…")
	}
	if got := ClipProgressFirstLine("  \n\tfirst\u202e\x1b line\r\n   \n\u202e\x1b", MaxProgressItemRunes); got != "first line" {
		t.Fatalf("ClipProgressFirstLine(trailing blank) = %q, want %q", got, "first line")
	}
	if got := ClipProgressFirstLine("abcd\nefgh", 4); got != "abc…" {
		t.Fatalf("ClipProgressFirstLine(exact cap multiline) = %q, want %q", got, "abc…")
	}
	if got := ClipProgressFirstLine("abc…\nefgh", 4); got != "abc…" {
		t.Fatalf("ClipProgressFirstLine(existing ellipsis) = %q, want %q", got, "abc…")
	}
	if got := ClipProgressFirstLine("abcd\nefgh", 1); got != "…" {
		t.Fatalf("ClipProgressFirstLine(1 multiline) = %q, want ellipsis", got)
	}
	if got := ClipProgressFirstLine("   \n   ", MaxProgressItemRunes); got != "" {
		t.Fatalf("ClipProgressFirstLine(blank) = %q, want empty", got)
	}
	if got := ClipProgressFirstLine("abc", 0); got != "" {
		t.Fatalf("ClipProgressFirstLine(0) = %q, want empty", got)
	}
	if got := ClipProgressLine("abcdef", 1); got != "…" {
		t.Fatalf("ClipProgressLine(1) = %q, want ellipsis", got)
	}
	longRunes := strings.Repeat("é", MaxProgressItemRunes+25)
	clipped := ClipProgressLine(longRunes, MaxProgressItemRunes)
	if utf8.RuneCountInString(clipped) != MaxProgressItemRunes || !strings.HasSuffix(clipped, "…") {
		t.Fatalf("ClipProgressLine rune count = %d, clipped = %q", utf8.RuneCountInString(clipped), clipped)
	}

	if got := ClipProgressDetail("  \n\t\r\n  - item 1\u202e\x1b  \r\n\t- item 2\r- item 3\xff  \n\n  ", MaxProgressDetailRunes); got != "  - item 1\n\t- item 2\n- item 3" {
		t.Fatalf("ClipProgressDetail(multiline) = %q", got)
	}
	if got := ClipProgressDetail("   single line   ", MaxProgressDetailRunes); got != "single line" {
		t.Fatalf("ClipProgressDetail(single) = %q, want %q", got, "single line")
	}
	if got := ClipProgressDetail("  \n\t\u202e\x1b\n  ", MaxProgressDetailRunes); got != "" {
		t.Fatalf("ClipProgressDetail(blank) = %q, want empty", got)
	}
	if got := ClipProgressDetail("abc", 0); got != "" {
		t.Fatalf("ClipProgressDetail(0) = %q, want empty", got)
	}
	if got := ClipProgressDetail("abcdef", 1); got != "…" {
		t.Fatalf("ClipProgressDetail(1) = %q, want ellipsis", got)
	}
	longDetail := strings.Repeat("é", MaxProgressDetailRunes+50)
	clippedDetail := ClipProgressDetail(longDetail, MaxProgressDetailRunes)
	if utf8.RuneCountInString(clippedDetail) != MaxProgressDetailRunes || !strings.HasSuffix(clippedDetail, "…") {
		t.Fatalf("ClipProgressDetail rune count = %d, clipped = %q", utf8.RuneCountInString(clippedDetail), clippedDetail)
	}
	if MaxProgressAddressing != 50 || MaxProgressItemRunes != 160 || MaxProgressDetailRunes != 4096 || MaxProgressDetailTotalRunes != 64*1024 {
		t.Fatalf("bounds = (%d, %d, %d, %d), want (50, 160, 4096, 65536)", MaxProgressAddressing, MaxProgressItemRunes, MaxProgressDetailRunes, MaxProgressDetailTotalRunes)
	}
}

func TestTaskQuestionsValidationAndRoundTrip(t *testing.T) {
	t.Parallel()
	base := Task{ID: "T-1", Kind: KindNew, Repo: "r", BaseRef: "main", Ticket: Ticket{Title: "x"}}
	emptyRaw, err := json.Marshal(base)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(emptyRaw), `"questions"`) {
		t.Fatalf("empty Questions serialized in JSON: %s", emptyRaw)
	}

	good := base
	good.Questions = []string{"Return 401 on expiry? (Recommended: yes)", "Log expired attempts? (Recommended: no)"}
	if err := good.Validate(); err != nil {
		t.Fatalf("good.Validate() = %v", err)
	}
	raw, err := json.Marshal(good)
	if err != nil {
		t.Fatal(err)
	}
	var decoded Task
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(decoded.Questions, good.Questions) {
		t.Fatalf("decoded.Questions = %v, want %v", decoded.Questions, good.Questions)
	}

	tooMany := make([]string, MaxQuestions+1)
	for i := range tooMany {
		tooMany[i] = fmt.Sprintf("Question %d? (Recommended: yes)", i+1)
	}
	for name, qs := range map[string][]string{
		"too many questions": tooMany,
		"blank question":     {"Valid?", "   "},
		"oversized total":    {strings.Repeat("a", MaxQuestionsBytes+1)},
	} {
		bad := base
		bad.Questions = qs
		if err := bad.Validate(); err == nil {
			t.Errorf("%s: invalid Questions accepted", name)
		}
	}
}

func TestValidateContext(t *testing.T) {
	t.Parallel()
	base := Task{ID: "T-1", Kind: KindNew, Repo: "r", BaseRef: "main", Ticket: Ticket{Title: "x"}}
	good := base
	good.Context = &ctxbundle.Bundle{
		Version:  1,
		RecordID: "T-1",
		Items:    []ctxbundle.Item{{ID: "c1", Kind: "comment", Body: "hello"}},
	}
	if err := good.Validate(); err != nil {
		t.Fatalf("good.Validate() = %v", err)
	}
	bad := base
	bad.Context = &ctxbundle.Bundle{
		Version:     1,
		Attachments: []ctxbundle.Attachment{{Name: "a.png", Kind: "image", SHA256: strings.Repeat("a", 64)}},
	}
	if err := bad.Validate(); err == nil {
		t.Fatal("missing RecordID with attachment accepted")
	}
	oversized := base
	oversized.Context = &ctxbundle.Bundle{
		Version:  1,
		RecordID: "T-1",
		Items:    []ctxbundle.Item{{ID: "big", Kind: "comment", Body: strings.Repeat("x", ctxbundle.MaxInlineJSONBytes+1)}},
	}
	if err := oversized.Validate(); err == nil {
		t.Fatal("oversized Context accepted")
	}
}

func TestValidatePlaywrightReproFlow(t *testing.T) {
	t.Parallel()
	pwFlow := "{\n  \"url\": \"/\",\n  \"viewport\": \"1280x720\",\n  \"steps\": [\n    {\"action\": \"click\", \"locator\": {\"role\": \"button\", \"name\": \"Active\"}},\n    {\"action\": \"expect_visible\", \"locator\": {\"text\": \"Fix checkout totals\"}}\n  ]\n}"
	base := Task{
		ID:        "T-PW-1",
		Kind:      KindNew,
		Repo:      "web",
		BaseRef:   "main",
		Ticket:    Ticket{Title: "Fix Active filter"},
		ReproFlow: pwFlow,
		RepoConfig: repoconfig.Config{
			Name: "web",
			UIVerify: &repoconfig.UIVerifyConfig{
				Provider: uiverify.ProviderPlaywright,
				Platform: uiverify.PlatformWeb,
				URL:      "http://127.0.0.1:$AGY_TARGET_PORT",
			},
		},
	}
	if err := base.Validate(); err != nil {
		t.Fatalf("valid Playwright ReproFlow rejected: %v", err)
	}

	badAction := base
	badAction.ReproFlow = `{"url":"/","steps":[{"action":"eval"}]}`
	if err := badAction.Validate(); err == nil {
		t.Fatal("invalid Playwright ReproFlow action accepted")
	}

	// Maestro-configured task must still reject Playwright JSON in ReproFlow.
	maestroTask := base
	maestroTask.RepoConfig.UIVerify = &repoconfig.UIVerifyConfig{
		Provider: uiverify.ProviderMaestro,
		Platform: uiverify.PlatformIOS,
		AppID:    "com.example.app",
	}
	if err := maestroTask.Validate(); err == nil {
		t.Fatal("Maestro task unexpectedly accepted Playwright JSON ReproFlow")
	}
}

func TestUsageBudgetTokens(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		u    Usage
		want int64
	}{
		{"zero", Usage{}, 0},
		{"no cache", Usage{Input: 1000, Output: 250, Thinking: 100}, 1250},
		{"weighted cache", Usage{Input: 1000, Output: 250, CacheRead: 5000}, 1750},
		{"negative clamped", Usage{Input: -5, Output: 200, CacheRead: -100}, 200},
	}
	for _, tc := range cases {
		if got := tc.u.BudgetTokens(); got != tc.want {
			t.Errorf("%s: BudgetTokens() = %d, want %d", tc.name, got, tc.want)
		}
	}
}
