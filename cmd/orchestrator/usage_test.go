package main

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/tickets"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/usage"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

func TestUsagePrintsWhatTheWorkUsed(t *testing.T) {
	root := t.TempDir()
	flags := []string{"--state", filepath.Join(root, "own"), "--outputs", filepath.Join(root, "out")}
	if out, code, err := printed(t, usageCmd, flags...); code != 0 || err != nil || !strings.Contains(out, "no run finished") || !strings.Contains(out, "no run counted yet") {
		t.Fatalf("usage with no records = %d, %v, printing:\n%s", code, err, out)
	}
	rec := store.Record{ID: "KW-1", State: store.Merged, Ticket: tickets.Ticket{Key: "KW-1", Repo: "kodalitywasm\x1b[2J"}}
	rec.AddRun(store.Run{FinishedAt: time.Now().Add(-time.Hour), Model: task.Model{ID: "gemini-4-argon"}, Rounds: 2, ReviewStats: task.ReviewStats{CLIReviews: 1},
		Usage: task.Usage{Input: 1234567, Output: 7346}, AgentSeconds: 125})
	if err := (store.Dir{Root: filepath.Join(root, "own", "table")}).Put(rec); err != nil {
		t.Fatal(err)
	}
	out, code, err := printed(t, usageCmd, flags...)
	if code != 0 || err != nil {
		t.Fatalf("usage = %d, %v", code, err)
	}
	for _, want := range []string{"The last 7 days:", "The last 30 days, by repo:", "All time, since records kept a total:", "every run", "gemini-4-argon",
		"1,234,567", "7,346", "2m5s", "kodalitywasm[2J"} {
		if !strings.Contains(out, want) {
			t.Errorf("usage lacks %q, printing:\n%s", want, out)
		}
	}
	if strings.Contains(out, "\x1b") {
		t.Errorf("usage printed a control character: %q", out)
	}
	if code, err := usageCmd(append(flags, "extra")); code == 0 || err == nil {
		t.Error("usage with an argument = nil")
	}
}

func TestUsagePrintsStageRepoAndPullRequestBreakdowns(t *testing.T) {
	root := t.TempDir()
	flags := []string{"--state", filepath.Join(root, "own"), "--outputs", filepath.Join(root, "out")}
	table := store.Dir{Root: filepath.Join(root, "own", "table")}
	now := time.Now().UTC()

	rec1 := store.Record{
		ID: "KW-1", State: store.Dropped, PR: 12,
		Ticket:  tickets.Ticket{Key: "KW-1", Repo: "demo"},
		Created: now.Add(-48 * time.Hour), Updated: now.Add(-24 * time.Hour),
		History: []store.Event{{At: now.Add(-48 * time.Hour), To: store.Published, Why: "opened"}},
	}
	rec1.AddRun(store.Run{Stage: "triage", FinishedAt: now.Add(-48 * time.Hour), Model: task.Model{ID: "fast"}, Rounds: 1, Usage: task.Usage{Input: 100, Output: 10}})
	rec1.AddRun(store.Run{Stage: "plan", FinishedAt: now.AddDate(0, 0, -45), Model: task.Model{ID: "archive-model"}, Rounds: 1, Usage: task.Usage{Input: 250, Output: 25}})

	rec2 := store.Record{
		ID: "PR-12", State: store.Merged, PR: 12,
		Ticket:  tickets.Ticket{Key: "PR-12", Repo: "Demo"},
		Created: now.Add(-10 * time.Hour), Updated: now.Add(-2 * time.Hour),
		History: []store.Event{{At: now.Add(-2 * time.Hour), To: store.Merged, Why: "merged"}},
	}
	rec2.AddRun(store.Run{TaskID: "PR-12-1", Stage: "fix", FinishedAt: now.Add(-3 * time.Hour), Model: task.Model{ID: "strong"}, Rounds: 1, Usage: task.Usage{Input: 500, Output: 50}})

	noPR := store.Record{
		ID: "SCHED-1", State: store.Merged, NoPR: true, PR: 0,
		Ticket:  tickets.Ticket{Key: "SCHED-1", Repo: "demo"},
		Created: now.Add(-2 * time.Hour), Updated: now.Add(-time.Hour),
	}

	for _, r := range []store.Record{rec1, rec2, noPR} {
		if err := table.Put(r); err != nil {
			t.Fatal(err)
		}
	}

	out, code, err := printed(t, usageCmd, flags...)
	if code != 0 || err != nil {
		t.Fatalf("usage = %d, %v", code, err)
	}
	for _, want := range []string{
		"The last 7 days, by stage:", "triage", "fix",
		"All time, since records kept a total:", "All time, by repo:", "All time, by stage:",
		"Pull requests, all time:", "every repo",
		"Pull request activity:", "last 7 days (every repo)", "last 30 days (every repo)",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("usage lacks %q:\n%s", want, out)
		}
	}
	allTimeStart := strings.Index(out, "All time, since records kept a total:")
	if allTimeStart < 0 {
		t.Fatalf("usage lacks All time section:\n%s", out)
	}
	allTimeOut := out[allTimeStart:]
	for _, want := range []string{"archive-model", "strong", "fast", "All time, by stage:", "plan", "fix", "triage"} {
		if !strings.Contains(allTimeOut, want) {
			t.Errorf("All time CLI output lacks %q:\n%s", want, allTimeOut)
		}
	}
	// Deduplicated PR count must be 1 total, 1 merged (excluding NoPR and double-counting PR #12).
	norm := strings.Join(strings.Fields(out), " ")
	if !strings.Contains(norm, "every repo 1 1 0 0") {
		t.Errorf("unexpected deduplicated PR row in:\n%s", out)
	}
}

func TestUsagePrintsCodeRabbitReviewsBreakdown(t *testing.T) {
	root := t.TempDir()
	flags := []string{"--state", filepath.Join(root, "own"), "--outputs", filepath.Join(root, "out")}
	table := store.Dir{Root: filepath.Join(root, "own", "table")}
	now := time.Now().UTC()

	rec := store.Record{
		ID:     "KW-70",
		State:  store.Merged,
		PR:     70,
		Ticket: tickets.Ticket{Key: "KW-70", Repo: "alpha"},
	}
	rec.AddRun(store.Run{
		TaskID:      "KW-70",
		Stage:       "run",
		FinishedAt:  now.Add(-2 * time.Hour),
		Model:       task.Model{ID: "gemini-4-pro"},
		Rounds:      2,
		Usage:       task.Usage{Input: 400, Output: 80},
		ReviewStats: task.ReviewStats{CLIReviews: 2, Critical: 1, Major: 2, Accepted: 2},
	})
	rec.AddPRReviewStats(now.Add(-time.Hour), task.ReviewStats{PRReviews: 1, Minor: 3, Nitpick: 1, Rejected: 2, Escalated: 1}, "")
	rec.SyncPRReviewSeen([]string{"s1"}, []string{"t1"}, nil)
	if err := table.Put(rec); err != nil {
		t.Fatal(err)
	}

	out, code, err := printed(t, usageCmd, flags...)
	if code != 0 || err != nil {
		t.Fatalf("usage = %d, %v", code, err)
	}
	norm := strings.Join(strings.Fields(out), " ")
	for _, want := range []string{
		"All time, since records kept a total:",
		"All time, by stage:",
		"CodeRabbit reviews, the last 7 days:",
		"CodeRabbit reviews, the last 30 days:",
		"CodeRabbit reviews, all time:",
		"cli pr total critical major minor nitpick accepted rejected escalated",
		"overall 2 1 3 1 2 3 1 2 2 1",
		"repo: alpha 2 1 3 1 2 3 1 2 2 1",
	} {
		if !strings.Contains(norm, want) {
			t.Errorf("usage output missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "model: ") {
		t.Errorf("usage output unexpectedly included per-model CodeRabbit rows:\n%s", out)
	}
}

func TestDescribeUsageTicketsAndRecordsReconciliation(t *testing.T) {
	now := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)
	empty := describeUsage(usage.Of(nil, now))
	if !strings.Contains(empty, "Tickets and records: none tracked yet.\n\nPull requests: none addressed yet.") {
		t.Fatalf("empty describeUsage = \n%s", empty)
	}

	var recs []store.Record
	mergedAt := now.Add(-48 * time.Hour)
	for i := 1; i <= 20; i++ {
		recs = append(recs, store.Record{
			ID:      fmt.Sprintf("EX-%d", i),
			State:   store.Merged,
			PR:      i,
			Ticket:  tickets.Ticket{Key: fmt.Sprintf("EX-%d", i), Repo: "acme/one"},
			History: []store.Event{{From: store.Verified, To: store.Merged, At: mergedAt}},
			Updated: mergedAt,
		})
	}
	closedAt := now.Add(-24 * time.Hour)
	recs = append(recs, store.Record{
		ID:      "EX-21",
		State:   store.Closed,
		PR:      0,
		Ticket:  tickets.Ticket{Key: "EX-21", Repo: "acme/one"},
		History: []store.Event{{From: store.Queued, To: store.Closed, At: closedAt}},
		Updated: closedAt,
	})
	declinedAt := now.Add(-15 * 24 * time.Hour)
	recs = append(recs, store.Record{
		ID:      "EX-22",
		State:   store.Declined,
		PR:      0,
		Ticket:  tickets.Ticket{Key: "EX-22"},
		History: []store.Event{{From: store.Approval, To: store.Declined, At: declinedAt}},
		Updated: declinedAt,
	})
	recs = append(recs, store.Record{
		ID:      "EX-23",
		State:   store.Dropped,
		Ticket:  tickets.Ticket{Key: "EX-23", Repo: "bad\x1b[2Jrepo"},
		History: []store.Event{{From: store.Waiting, To: store.Dropped, At: now.Add(-2 * time.Hour)}},
	})

	out := describeUsage(usage.Of(recs, now))
	if strings.Contains(out, "\x1b") {
		t.Fatalf("describeUsage printed control character:\n%q", out)
	}
	recStart := strings.Index(out, "Tickets and records, all time:")
	actStart := strings.Index(out, "Ticket activity:")
	prStart := strings.Index(out, "Pull requests, all time:")
	if recStart < 0 || actStart <= recStart || prStart <= actStart {
		t.Fatalf("unexpected section order (rec=%d, act=%d, pr=%d):\n%s", recStart, actStart, prStart, out)
	}

	recNorm := strings.Join(strings.Fields(out[recStart:prStart]), " ")
	for _, want := range []string{
		"total done merged closed declined open pr active",
		"every repo 23 22 20 1 1 0 1",
		"acme/one 21 21 20 1 0 0 0",
		"unrouted 1 1 0 0 1 0 0",
		"bad[2Jrepo 1 0 0 0 0 0 1",
		"finished merged closed declined",
		"last 7 days (every repo) 21 20 1 0",
		"last 7 days, acme/one 21 20 1 0",
		"last 30 days (every repo) 22 20 1 1",
		"last 30 days, unrouted 1 0 0 1",
	} {
		if !strings.Contains(recNorm, want) {
			t.Errorf("Tickets and records CLI output missing %q:\n%s", want, out[recStart:prStart])
		}
	}

	prNorm := strings.Join(strings.Fields(out[prStart:]), " ")
	if !strings.Contains(prNorm, "every repo 20 20 0 0") {
		t.Errorf("Pull requests CLI output missing reconciled totals:\n%s", out[prStart:])
	}
}
