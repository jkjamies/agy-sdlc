package flow

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jkjamies/agy-sdlc/internal/platform/queue"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

func TestDirsProgressChecksOutStageFirstAndRedactsSecrets(t *testing.T) {
	t.Parallel()
	d := dirsFor(t)
	now := time.Now().UTC().Truncate(time.Second)

	// Missing progress degrades cleanly.
	if _, ok, err := d.Progress("KW-50"); err != nil || ok {
		t.Fatalf("missing Progress() = (%v, %v), want false, nil", ok, err)
	}
	if _, _, err := d.Progress("../bad"); err == nil {
		t.Fatal("expected error for invalid task ID")
	}

	// Finished result in out/ alongside a staged Continue run in out.stage/.
	base := d.Outputs.For("KW-50")
	writeResult(t, base.Out, failedRun("KW-50"))
	stageOut := filepath.Join(base.State, "out.stage")
	writeOut(t, base.Out, map[string]string{
		"progress.json": `{"task_id":"KW-50","stage":"cloning"}`,
	})
	idx := 264
	stageProg := task.Progress{
		TaskID:         "KW-50",
		Repo:           "demo",
		Resume:         true,
		StartedAt:      now.Add(-40 * time.Minute),
		UpdatedAt:      now,
		MaxDuration:    3 * time.Hour,
		Round:          2,
		MaxRounds:      4,
		ReviewsUsed:    1,
		CheckFixes:     1,
		MaxCheckFixes:  4,
		TotalTokens:    4200,
		MaxTokens:      100000,
		Stage:          task.StageAgent,
		AgentReason:    `fixing check "vet"`,
		StepIndex:      &idx,
		StepTool:       "edit_file",
		StepBreadcrumb: "step 264 edit_file main.go [active]",
		ActiveLog:      "logs/agent-2.steps.log",
		Rounds: []task.RoundSummary{
			{N: 1, AgentSeconds: 12.5, Tokens: 1000, Verdict: "check vet failed"},
		},
	}
	b, err := json.Marshal(stageProg)
	if err != nil {
		t.Fatal(err)
	}
	writeOut(t, stageOut, map[string]string{
		"progress.json":          string(b),
		"logs/agent-2.steps.log": "[+1.0s] step 1 read_file a.go\n[+2.0s] step 2 edit_file main.go\n",
	})

	got, ok, err := d.Progress("KW-50")
	if err != nil || !ok {
		t.Fatalf("Progress() = (%+v, %v, %v)", got, ok, err)
	}
	if got.SourceDir != "out.stage" || !got.Resume || got.Round != 2 || got.StepTool != "edit_file" {
		t.Fatalf("Progress() = %+v", got)
	}
	if len(got.Rounds) != 1 || got.Rounds[0].Verdict != "check vet failed" || !strings.Contains(got.ActiveTail, "step 2 edit_file") {
		t.Fatalf("Progress() rounds/tail = %+v, %q", got.Rounds, got.ActiveTail)
	}

	// Secret scanning redacts credentials in progress fields and active tails.
	leak := "ghp_" + strings.Repeat("a1B2", 9)
	stageProg.AgentReason = "token=" + leak
	stageProg.ReviewFindings = []task.ProgressFinding{{Severity: "major", File: "x.go", Line: 3, Title: "bad " + leak}}
	b2, err := json.Marshal(stageProg)
	if err != nil {
		t.Fatal(err)
	}
	writeOut(t, stageOut, map[string]string{
		"progress.json":          string(b2),
		"logs/agent-2.steps.log": "secret=" + leak + "\n",
	})
	redacted, ok, err := d.Progress("KW-50")
	if err != nil || !ok {
		t.Fatalf("Progress(secret) = %v, %v", ok, err)
	}
	if redacted.AgentReason != leftWithheld || redacted.ActiveTail != leftWithheld || redacted.ReviewFindings[0].Title != leftWithheld {
		t.Fatalf("secret not withheld: %+v", redacted)
	}

	// Symlink progress.json is refused.
	outside := filepath.Join(t.TempDir(), "secret.json")
	if err := os.WriteFile(outside, []byte(`{"task_id":"KW-51","stage":"cloning"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	linkOut := d.Outputs.For("KW-51").Out
	if err := os.MkdirAll(linkOut, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(linkOut, "progress.json")); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := d.Progress("KW-51"); err != nil || ok {
		t.Fatalf("Progress(symlink) = (%v, %v), want false, nil", ok, err)
	}
}

func TestDirsPlanProgressAndQueueHelpers(t *testing.T) {
	t.Parallel()
	d := dirsFor(t)
	now := time.Now().UTC().Truncate(time.Second)
	idx := 5
	pp := task.PlanProgress{
		RecordID:       "KW-9",
		Stage:          "triaging",
		StartedAt:      now.Add(-time.Minute),
		UpdatedAt:      now,
		StepLog:        "kw-9-triage.steps.log",
		StepIndex:      &idx,
		StepTool:       "read_file",
		StepBreadcrumb: "step 5 read_file go.mod",
	}
	b, err := json.Marshal(pp)
	if err != nil {
		t.Fatal(err)
	}
	plansDir := filepath.Join(d.Outputs.State, "plans")
	writeOut(t, plansDir, map[string]string{
		"kw-9.progress.json":    string(b),
		"kw-9-triage.steps.log": "[+1.0s] step 5 read_file go.mod\n",
	})
	got, ok, err := d.PlanProgress("KW-9")
	if err != nil || !ok {
		t.Fatalf("PlanProgress() = (%+v, %v, %v)", got, ok, err)
	}
	if got.Stage != "triaging" || got.StepTool != "read_file" || !strings.Contains(got.Steps, "read_file go.mod") {
		t.Fatalf("PlanProgress() = %+v", got)
	}

	snap := queue.Snapshot{
		Pending: []queue.Entry{{TaskID: "kw-1", Since: now}},
		Claimed: []queue.Entry{{TaskID: "kw-2-r2", Since: now, Seen: now}},
	}
	if id := ActiveTaskID(ActiveRecord{RecordID: "KW-1", State: "queued", TaskID: "KW-1"}, snap); id != "KW-1" {
		t.Fatalf("ActiveTaskID(Queued) = %q", id)
	}
	if id := ActiveTaskID(ActiveRecord{RecordID: "KW-2", State: "fixing", PR: 14, TaskID: "KW-2"}, snap); id != "KW-2-r2" {
		t.Fatalf("ActiveTaskID(Fixing) = %q", id)
	}
	if st := TaskQueueStatus("KW-2-r2", snap); st != QueueClaimed {
		t.Fatalf("TaskQueueStatus(claimed) = %q", st)
	}
	if st := TaskQueueStatus("KW-1", snap); st != QueueWaiting {
		t.Fatalf("TaskQueueStatus(waiting) = %q", st)
	}
	if st := TaskQueueStatus("KW-99", snap); st != QueueUnknown {
		t.Fatalf("TaskQueueStatus(unknown) = %q", st)
	}
	if st := TaskQueueStatus("", snap); st != QueueUnknown {
		t.Fatalf("TaskQueueStatus(empty) = %q", st)
	}
}

func TestDirsProgressBranchesAndActiveTaskID(t *testing.T) {
	t.Parallel()
	d := dirsFor(t)
	now := time.Now().UTC().Truncate(time.Second)

	// ActiveTaskID branches across Queued, Fixing, and other states.
	if got := ActiveTaskID(ActiveRecord{RecordID: "KW-1", State: "queued"}, queue.Snapshot{}); got != "KW-1" {
		t.Fatalf("ActiveTaskID(Queued empty Task.ID) = %q", got)
	}
	snap := queue.Snapshot{
		Pending: []queue.Entry{
			{TaskID: "unrelated"},
			{TaskID: "kw-3-r4"},
			{TaskID: "demo-pr22-r5"},
		},
	}
	if got := ActiveTaskID(ActiveRecord{RecordID: "KW-3", State: "fixing"}, snap); got != "KW-3-r4" {
		t.Fatalf("ActiveTaskID(Fixing pending id-r) = %q", got)
	}
	if got := ActiveTaskID(ActiveRecord{RecordID: "KW-4", State: "fixing", PR: 22}, snap); got != "" {
		t.Fatalf("ActiveTaskID(Fixing no repo/pr match) = %q", got)
	}
	recPR := ActiveRecord{RecordID: "KW-4", State: "fixing", PR: 22, Repo: "demo"}
	if got := ActiveTaskID(recPR, snap); got != "demo-pr22-r5" {
		t.Fatalf("ActiveTaskID(Fixing pending repo-pr) = %q", got)
	}
	if got := ActiveTaskID(ActiveRecord{RecordID: "KW-5", State: "fixing", TaskID: "LEGACY-1"}, queue.Snapshot{}); got != "LEGACY-1" {
		t.Fatalf("ActiveTaskID(Fixing Task.ID fallback) = %q", got)
	}
	if got := ActiveTaskID(recPR, queue.Snapshot{}); got != "demo-pr22-r1" {
		t.Fatalf("ActiveTaskID(Fixing repo-pr fallback) = %q", got)
	}
	gheRound := task.RoundTaskID("demo", "https://ghe.example.com", "acme", "svc", 22, 3)
	ghRound := task.RoundTaskID("demo", "https://github.com", "acme", "svc", 22, 4)
	scopedSnap := queue.Snapshot{Pending: []queue.Entry{{TaskID: gheRound}, {TaskID: ghRound}}}
	recGHE := ActiveRecord{RecordID: "KW-4", State: "fixing", PR: 22, Repo: "demo", PRURL: "https://ghe.example.com/acme/svc/pull/22"}
	if got := ActiveTaskID(recGHE, scopedSnap); got != gheRound {
		t.Fatalf("ActiveTaskID(Fixing scoped GHE) = %q, want %q", got, gheRound)
	}
	if got := ActiveTaskID(recGHE, queue.Snapshot{}); got != task.RoundTaskID("demo", "https://ghe.example.com", "acme", "svc", 22, 1) {
		t.Fatalf("ActiveTaskID(Fixing scoped GHE fallback) = %q", got)
	}
	recBadRepo := ActiveRecord{RecordID: "KW-4", State: "fixing", PR: 22, Repo: "BadRepo"}
	if got := ActiveTaskID(recBadRepo, snap); got != "" {
		t.Fatalf("ActiveTaskID(Fixing invalid repo) = %q", got)
	}
	if got := ActiveTaskID(ActiveRecord{RecordID: "KW-6", State: "published"}, snap); got != "" {
		t.Fatalf("ActiveTaskID(Published) = %q", got)
	}

	// Standard out/ fallback with rounds, review summary, >maxLeftFindings, and long active log tail.
	findings := make([]task.ProgressFinding, 0, maxLeftFindings+5)
	for range maxLeftFindings + 5 {
		findings = append(findings, task.ProgressFinding{Severity: "minor", File: "a.go", Line: 1, Title: "f"})
	}
	prog := task.Progress{
		TaskID:    "KW-52",
		Repo:      "demo",
		StartedAt: now.Add(-time.Minute),
		UpdatedAt: now,
		Round:     2,
		Stage:     "review",
		Rounds: []task.RoundSummary{
			{N: 1, AgentSeconds: 5, Tokens: 100, Review: &task.Review{Seconds: 2, Clean: false, Blocking: 1, BySeverity: map[string]int{"high": 1}}},
		},
		ReviewCounts:   map[string]int{"minor": 2, "info": 0},
		ReviewFindings: findings,
		ActiveLog:      "logs/review-2.ndjson",
	}
	pb, err := json.Marshal(prog)
	if err != nil {
		t.Fatal(err)
	}
	longLine := strings.Repeat("a", 200) + "\n"
	longLog := strings.Repeat(longLine, 100) // >16 KiB to exercise ActiveTailCut
	base52 := d.Outputs.For("KW-52")
	writeOut(t, base52.Out, map[string]string{
		"progress.json":        string(pb),
		"logs/review-2.ndjson": longLog,
	})
	got, ok, err := d.Progress("KW-52")
	if err != nil || !ok {
		t.Fatalf("Progress(out) = (%+v, %v, %v)", got, ok, err)
	}
	if got.SourceDir != "out" || !got.ActiveTailCut || len(got.ReviewFindings) != maxLeftFindings {
		t.Fatalf("Progress(out) = %+v", got)
	}
	if len(got.Rounds) != 1 || got.Rounds[0].Review == nil || got.Rounds[0].Review.BySeverity["high"] != 1 {
		t.Fatalf("Rounds = %+v", got.Rounds)
	}

	// Finished result.json without out.stage supersedes out/progress.json.
	base53 := d.Outputs.For("KW-53")
	writeResult(t, base53.Out, failedRun("KW-53"))
	writeOut(t, base53.Out, map[string]string{"progress.json": `{"task_id":"KW-53","stage":"cloning"}`})
	if _, ok, err := d.Progress("KW-53"); err != nil || ok {
		t.Fatalf("Progress(finished result.json) = (%v, %v), want false, nil", ok, err)
	}

	// Corrupt progress.json returns error, scrubbing credential-shaped parse errors.
	base54 := d.Outputs.For("KW-54")
	writeOut(t, base54.Out, map[string]string{"progress.json": "{not-json"})
	if _, _, err := d.Progress("KW-54"); err == nil {
		t.Fatal("expected error on corrupt progress.json")
	}
	leak := strings.Join([]string{"gh", "p_"}, "") + strings.Repeat("a1B2", 9)
	writeOut(t, base54.Out, map[string]string{"progress.json": `{"started_at":"` + leak + `"}`})
	if _, _, err := d.Progress("KW-54"); err == nil || strings.Contains(err.Error(), leak) || !strings.Contains(err.Error(), leftWithheld) {
		t.Fatalf("Progress(credential-shaped timestamp) = %v, want withheld error", err)
	}

	// PlanProgress error & edge cases.
	if _, _, err := d.PlanProgress("../bad"); err == nil {
		t.Fatal("expected error for invalid record ID in PlanProgress")
	}
	if _, ok, err := d.PlanProgress("KW-999"); err != nil || ok {
		t.Fatalf("PlanProgress(missing) = (%v, %v), want false, nil", ok, err)
	}
	plansDir := filepath.Join(d.Outputs.State, "plans")
	writeOut(t, plansDir, map[string]string{
		"kw-10.progress.json":  "{bad",
		"kw-11.progress.json":  `{"record_id":"KW-11","stage":"planning","step_log":"kw-11-plan.steps.log"}`,
		"kw-11-plan.steps.log": longLog,
	})
	if _, _, err := d.PlanProgress("KW-10"); err == nil {
		t.Fatal("expected error for corrupt plan progress json")
	}
	writeOut(t, plansDir, map[string]string{"kw-10.progress.json": `{"updated_at":"` + leak + `"}`})
	if _, _, err := d.PlanProgress("KW-10"); err == nil || strings.Contains(err.Error(), leak) || !strings.Contains(err.Error(), leftWithheld) {
		t.Fatalf("PlanProgress(credential-shaped timestamp) = %v, want withheld error", err)
	}
	gotPlan, ok, err := d.PlanProgress("KW-11")
	if err != nil || !ok || len(gotPlan.Steps) == 0 || len(gotPlan.Steps) > len(longLog) {
		t.Fatalf("PlanProgress(long log) = (%+v, %v, %v)", gotPlan, ok, err)
	}
}

func TestDirsProgressCarriesAndClampsUsageBreakdowns(t *testing.T) {
	t.Parallel()
	d := dirsFor(t)
	now := time.Now().UTC().Truncate(time.Second)
	prog := task.Progress{
		TaskID:        "KW-55",
		Repo:          "demo",
		StartedAt:     now.Add(-time.Minute),
		UpdatedAt:     now,
		Round:         2,
		Stage:         task.StageAgent,
		TotalTokens:   1500,
		Usage:         task.Usage{Input: 1000, Output: 500, Thinking: -4, CacheRead: 9000},
		RoundTokens:   300,
		RoundUsage:    task.Usage{Input: -2, Output: 300, Thinking: 100, CacheRead: 1200},
		LastStepUsage: &task.Usage{Input: -3, Output: 40, Thinking: 10, CacheRead: 200},
		Rounds: []task.RoundSummary{
			{
				N:      1,
				Tokens: 1200,
				Usage:  task.Usage{Input: 1000, Output: -9, Thinking: 50, CacheRead: 7800},
			},
		},
	}
	b, err := json.Marshal(prog)
	if err != nil {
		t.Fatal(err)
	}
	writeOut(t, d.Outputs.For("KW-55").Out, map[string]string{"progress.json": string(b)})

	got, ok, err := d.Progress("KW-55")
	if err != nil || !ok {
		t.Fatalf("Progress() = (%+v, %v, %v)", got, ok, err)
	}
	wantUsage := task.Usage{Input: 1000, Output: 500, Thinking: 0, CacheRead: 9000}
	wantRoundUsage := task.Usage{Input: 0, Output: 300, Thinking: 100, CacheRead: 1200}
	wantLastStep := task.Usage{Input: 0, Output: 40, Thinking: 10, CacheRead: 200}
	wantR1Usage := task.Usage{Input: 1000, Output: 0, Thinking: 50, CacheRead: 7800}
	if got.Usage != wantUsage || got.RoundTokens != 300 || got.RoundUsage != wantRoundUsage || got.LastStepUsage == nil || *got.LastStepUsage != wantLastStep || len(got.Rounds) != 1 || got.Rounds[0].Usage != wantR1Usage {
		t.Fatalf("Progress usage mismatch = %+v", got)
	}
}

func TestDirsProgressCarriesEnrichedCheckpointFields(t *testing.T) {
	t.Parallel()
	d := dirsFor(t)
	now := time.Now().UTC().Truncate(time.Second)
	issued := now.Add(-5 * time.Minute)
	tok := "ghp_" + strings.Repeat("a1B2", 9)
	prog := task.Progress{
		TaskID:        "KW-56",
		Issued:        issued,
		Repo:          "demo",
		Mode:          "continue",
		Model:         task.Model{ID: "gemini-3.8-pro", Label: "Pro " + tok, Effort: "high"},
		StartedAt:     issued,
		UpdatedAt:     now,
		Round:         2,
		Stage:         task.StageReview,
		ReviewsUsed:   1,
		ReviewStats:   task.ReviewStats{CLIReviews: 1, Major: 2, Minor: -3},
		TotalTokens:   1400,
		Usage:         task.Usage{Input: 1100, Output: 300},
		AgentSeconds:  25.5,
		CheckSeconds:  -4,
		ReviewSeconds: 12.25,
	}
	b, err := json.Marshal(prog)
	if err != nil {
		t.Fatal(err)
	}
	writeOut(t, d.Outputs.For("KW-56").Out, map[string]string{"progress.json": string(b)})

	got, ok, err := d.Progress("KW-56")
	if err != nil || !ok {
		t.Fatalf("Progress() = (%+v, %v, %v)", got, ok, err)
	}
	if !got.Issued.Equal(issued) || got.Mode != "continue" || got.Model.ID != "gemini-3.8-pro" || got.Model.Effort != "high" {
		t.Fatalf("Progress metadata = %+v", got)
	}
	if strings.Contains(got.Model.Label, tok) || got.Model.Label != leftWithheld {
		t.Fatalf("Progress Model.Label did not withhold credential: %q", got.Model.Label)
	}
	if got.ReviewStats != (task.ReviewStats{CLIReviews: 1, Major: 2, Minor: 0}) || got.AgentSeconds != 25.5 || got.CheckSeconds != 0 || got.ReviewSeconds != 12.25 {
		t.Fatalf("Progress review stats / phase seconds = %+v", got)
	}
}

func TestDirsProgressScrubsAndBoundsAddressing(t *testing.T) {
	t.Parallel()
	d := dirsFor(t)
	tok := "gh" + "p_" + strings.Repeat("a1B2", 9)
	splitTok := "gh" + "p_\u202e" + strings.Repeat("a1B2", 9)
	splitMultilineKey := "MHcC" + "AQEEI\u202e" + "AAAA\nBBBBCCCCDDDDEEEEFFFF"
	pad := strings.Repeat("x", 220)
	longDetailPad := strings.Repeat("d", task.MaxProgressDetailRunes+200)
	items := make([]task.ProgressItem, 0, task.MaxProgressAddressing+10)
	items = append(items,
		task.ProgressItem{
			Kind:     " BLOCKING ",
			Severity: " Major ",
			Where:    "pkg/a.go:10\nextra",
			Summary:  pad + tok + " secret",
			Detail:   longDetailPad + "\n" + tok,
		},
		task.ProgressItem{
			Kind:     "kind-" + tok,
			Severity: "sev-" + tok,
			Where:    pad + "tail",
			Summary:  "first line\nsecond line",
			Detail:   "\n  - line 1\u202e\x1b\r\n\t- line 2\n\n",
		},
		task.ProgressItem{
			Kind:     "thread",
			Severity: splitTok,
			Where:    pad + splitTok,
			Summary:  "token " + splitTok,
			Detail:   "notes\n" + splitMultilineKey,
		},
	)
	for i := range task.MaxProgressAddressing + 8 {
		items = append(items, task.ProgressItem{
			Kind:    "check",
			Where:   fmt.Sprintf("ci/job-%02d", i),
			Summary: fmt.Sprintf("summary %02d", i),
			Detail:  longDetailPad,
		})
	}
	b, err := json.Marshal(task.Progress{TaskID: "KW-57", Stage: task.StageAgent, Addressing: items})
	if err != nil {
		t.Fatal(err)
	}
	writeOut(t, d.Outputs.For("KW-57").Out, map[string]string{"progress.json": string(b)})

	got, ok, err := d.Progress("KW-57")
	if err != nil || !ok {
		t.Fatalf("Progress() = (%+v, %v, %v)", got, ok, err)
	}
	if len(got.Addressing) != task.MaxProgressAddressing {
		t.Fatalf("len(Addressing) = %d; want %d", len(got.Addressing), task.MaxProgressAddressing)
	}
	first := got.Addressing[0]
	if first.Kind != "blocking" || first.Severity != "major" || first.Where != "pkg/a.go:10 extra" || first.Summary != leftWithheld || first.Detail != leftWithheld {
		t.Fatalf("Addressing[0] = %+v", first)
	}
	second := got.Addressing[1]
	if second.Kind != leftWithheld || second.Severity != leftWithheld || utf8.RuneCountInString(second.Where) > task.MaxProgressItemRunes || second.Summary != "first line second line" || second.Detail != "  - line 1\n\t- line 2" {
		t.Fatalf("Addressing[1] = %+v", second)
	}
	third := got.Addressing[2]
	if third.Kind != "thread" || third.Severity != leftWithheld || third.Where != leftWithheld || third.Summary != leftWithheld || third.Detail != leftWithheld {
		t.Fatalf("Addressing[2] = %+v, want split credential withheld across fields", third)
	}
	totalDetailRunes := 0
	for i, it := range got.Addressing {
		dn := utf8.RuneCountInString(it.Detail)
		if utf8.RuneCountInString(it.Where) > task.MaxProgressItemRunes || utf8.RuneCountInString(it.Summary) > task.MaxProgressItemRunes || dn > task.MaxProgressDetailRunes {
			t.Fatalf("item %d exceeded rune cap: %+v", i, it)
		}
		totalDetailRunes += dn
	}
	if totalDetailRunes > task.MaxProgressDetailTotalRunes {
		t.Fatalf("total Detail runes = %d; want <= %d", totalDetailRunes, task.MaxProgressDetailTotalRunes)
	}
	if got.Addressing[len(got.Addressing)-1].Detail != "" {
		t.Fatalf("final item Detail = %q; want empty once aggregate cap spent", got.Addressing[len(got.Addressing)-1].Detail)
	}
}
