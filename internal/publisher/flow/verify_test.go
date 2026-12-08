package flow

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

func TestPublishUnresolvedVerifyBugsHoldsDraftAndEscalates(t *testing.T) {
	t.Parallel()
	f := &fakeGitHub{t: t}
	ac, cfg, dirs := appOn(t, f)
	tk := task.Task{
		ID:      "KW-1",
		Kind:    task.KindNew,
		Repo:    "kw",
		BaseRef: "main",
		Ticket:  task.Ticket{Source: "jira", Key: "KW-1", Title: "Checkout fix"},
		Issued:  issued,
	}
	writeResult(t, dirs.out(tk.ID), task.Result{
		TaskID:       tk.ID,
		Outcome:      task.ReadyForPR,
		AgentSummary: "updated checkout",
		BaseSHA:      sha,
		Patch:        "change.patch",
		ReviewsUsed:  1,
		VerifiesUsed: 2,
		VerifySummary: &task.VerifySummary{
			Status:          task.VerifyStatusBugs,
			RunID:           "run-42",
			ScenariosTotal:  1,
			ScenariosFailed: 1,
			Bugs: []task.VerifyBugSummary{{
				Severity: "high",
				Scenario: "Checkout",
				Title:    "500 on submit",
				Detail:   "Server returned 500",
			}},
		},
	})
	if err := os.MkdirAll(filepath.Dir(dirs.record(tk.ID)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(dirs.record(tk.ID), Published{Commit: sha, Branch: "agy/KW-1", Issued: issued}); err != nil {
		t.Fatal(err)
	}
	p, err := Publish(context.Background(), ac, tk, cfg, dirs)
	if err != nil || p.PR != 7 || !p.Draft || !p.Labeled || !p.HandedOff || p.ReviewRequested || p.VerifyBugs == "" {
		t.Fatalf("Publish() = %+v, %v", p, err)
	}
	if body := f.body("POST /repos/o/r/pulls"); !strings.Contains(body, "CodeRabbit Verify") || !strings.Contains(body, `"draft":true`) {
		t.Fatalf("PR body missing CodeRabbit Verify or draft: %s", body)
	}
	if held, err := dirs.held("kw", 7); err != nil || !held {
		t.Fatalf("held = %v, %v; expected PR held for owner", held, err)
	}
	if _, err := Publish(context.Background(), ac, tk, cfg, dirs); !errors.Is(err, ErrAlreadyPublished) {
		t.Fatalf("second Publish() = %v, want ErrAlreadyPublished", err)
	}
}

func TestPublishUnresolvedVerifyBugsRejectsNoPR(t *testing.T) {
	t.Parallel()
	f := &fakeGitHub{t: t}
	ac, cfg, dirs := appOn(t, f)
	tk := task.Task{
		ID:      "KW-2",
		Kind:    task.KindNew,
		NoPR:    true,
		Repo:    "kw",
		BaseRef: "main",
		Ticket:  task.Ticket{Source: "schedule", Key: "KW-2", Title: "Nightly"},
		Issued:  issued,
	}
	writeResult(t, dirs.out(tk.ID), task.Result{
		TaskID:       tk.ID,
		Outcome:      task.ReadyForPR,
		AgentSummary: "updated",
		BaseSHA:      sha,
		Patch:        "change.patch",
		VerifySummary: &task.VerifySummary{
			Status: task.VerifyStatusBugs,
			Bugs: []task.VerifyBugSummary{{
				Severity: "high",
				Title:    "Still broken",
			}},
		},
	})
	if _, err := Publish(context.Background(), ac, tk, cfg, dirs); err == nil || !strings.Contains(err.Error(), "unresolved CodeRabbit Verify findings") {
		t.Fatalf("Publish(NoPR) = %v, want unresolved verify error", err)
	}
}

func TestNewPRHoldMessageCombinations(t *testing.T) {
	t.Parallel()
	res := task.Result{
		BypassedFindings: []task.BypassedFinding{{Severity: "major", File: "a.go", Title: "Issue"}},
		ProtectedFiles:   []string{"AGENTS.md"},
		VerifySummary:    &task.VerifySummary{Status: task.VerifyStatusBugs, Bugs: []task.VerifyBugSummary{{Severity: "high", Title: "Bug"}}},
	}
	why, details := newPRHoldMessage(res, true, true, true)
	if !strings.Contains(why, "bypassed") || !strings.Contains(why, "Verify") || !strings.Contains(why, "review-held") {
		t.Fatalf("three-way why = %q", why)
	}
	if !strings.Contains(details, "Unresolved CodeRabbit Verify bugs:") || !strings.Contains(details, "Modified review-held files:") {
		t.Fatalf("three-way details = %q", details)
	}
	why2, _ := newPRHoldMessage(res, false, true, true)
	if !strings.Contains(why2, "CodeRabbit Verify") || !strings.Contains(why2, "review-held") {
		t.Fatalf("two-way why = %q", why2)
	}
}

func TestLeftAndProgressReadAndScrubVerifyFields(t *testing.T) {
	t.Parallel()
	f := &fakeGitHub{t: t}
	_, _, dirs := appOn(t, f)
	outDir := dirs.out("KW-55")
	if err := os.MkdirAll(filepath.Join(outDir, "logs"), 0o700); err != nil {
		t.Fatal(err)
	}
	synTok := "gh" + "p_" + strings.Repeat("c", 36)
	if err := os.WriteFile(filepath.Join(outDir, "logs", "verify-1.ndjson"), []byte(`{"type":"complete","command":"verify","status":"passed"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeResult(t, outDir, task.Result{
		TaskID:        "KW-55",
		Outcome:       task.ReadyForPR,
		VerifiesUsed:  1,
		VerifySeconds: 12.5,
		VerifySummary: &task.VerifySummary{
			Status:          task.VerifyStatusBugs,
			RunID:           "run-55",
			ReportURL:       "https://evil.example/bad",
			Summary:         "Failed with " + synTok,
			ScenariosTotal:  1,
			ScenariosFailed: 1,
			Bugs:            []task.VerifyBugSummary{{Severity: "HIGH", Scenario: "Checkout", Title: "500"}},
			DeclinedBugs:    []task.VerifyBugSummary{{Severity: "LOW", Scenario: "UI", Title: "Skip"}},
			Blockers:        []task.VerifyBlockerSummary{{Scenario: "Auth", Title: "Missing key", Reason: "secret " + synTok}},
		},
	})
	left, err := dirs.Left("KW-55")
	if err != nil {
		t.Fatalf("Left() error = %v", err)
	}
	if left.VerifiesUsed != 1 || left.VerifySeconds != 12.5 || left.VerifySummary == nil {
		t.Fatalf("fixture KW-55: Left() verifies=%d seconds=%v summary_present=%v", left.VerifiesUsed, left.VerifySeconds, left.VerifySummary != nil)
	}
	if left.VerifySummary.ReportURL != "" {
		t.Fatal("fixture KW-55: Left() retained untrusted VerifySummary.ReportURL")
	}
	if strings.Contains(left.VerifySummary.Summary, synTok) {
		t.Fatal("fixture KW-55: Left() retained synthetic token in VerifySummary.Summary")
	}
	if len(left.VerifySummary.Blockers) != 1 || strings.Contains(left.VerifySummary.Blockers[0].Reason, synTok) {
		t.Fatalf("fixture KW-55: Left() blockers=%d or retained synthetic token in VerifySummary.Blockers", len(left.VerifySummary.Blockers))
	}
	if !strings.Contains(left.VerifyLog, `"verify"`) {
		t.Fatal("fixture KW-55: Left() did not load VerifyLog")
	}

	progDir := dirs.out("KW-56")
	if err := os.MkdirAll(progDir, 0o700); err != nil {
		t.Fatal(err)
	}
	wantProg := task.Progress{
		TaskID:        "KW-56",
		Stage:         string(task.StageVerify),
		VerifiesUsed:  1,
		MaxVerifies:   2,
		VerifyAttempt: 1,
		VerifyPhase:   "running",
		VerifyMessage: "Checking flow",
		VerifySeconds: 9.5,
	}
	if err := writeJSON(filepath.Join(progDir, "progress.json"), wantProg); err != nil {
		t.Fatal(err)
	}
	prog, ok, err := dirs.Progress("KW-56")
	if err != nil || !ok || prog.Stage != string(task.StageVerify) || prog.VerifiesUsed != 1 || prog.MaxVerifies != 2 || prog.VerifyAttempt != 1 || prog.VerifyPhase != "running" {
		t.Fatalf("Progress() = %+v, %v, %v", prog, ok, err)
	}
}
