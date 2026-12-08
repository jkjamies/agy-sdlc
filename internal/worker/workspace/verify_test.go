package workspace

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

func TestLoadCheckpointSanitizesVerifyState(t *testing.T) {
	dir := t.TempDir()
	tk := task.Task{
		ID:      "KW-120",
		Kind:    task.KindNew,
		Repo:    "demo",
		BaseRef: "main",
		Ticket:  task.Ticket{Source: task.SourceGitHub, Key: "#120", Title: "Verify"},
	}
	cfg := repoconfig.Config{Name: "demo", CloneURL: "git@github.com:o/demo.git", BaseBranch: "main"}.WithDefaults()
	synthSecret := "gh" + "p_" + strings.Repeat("A", 36)
	validDigest := strings.Repeat("a", 64)
	res := task.Result{
		TaskID:            tk.ID,
		Repo:              tk.Repo,
		Ticket:            tk.Ticket,
		Outcome:           task.NeedsHuman,
		Reason:            "verify bugs remained",
		Patch:             "change.patch",
		PatchVerified:     true,
		VerifiesUsed:      2,
		VerifyPatchDigest: validDigest,
		VerifySummary: &task.VerifySummary{
			Status:    task.VerifyStatusBugs,
			RunID:     "run-120",
			ReportURL: "https://evil.example.com/phish",
			Summary:   "Found runtime bug",
			Bugs: []task.VerifyBugSummary{{
				Scenario: "checkout",
				Severity: "high",
				Title:    "Leaked " + synthSecret,
				Detail:   "Broken flow",
			}},
			DeclinedBugs: []task.VerifyBugSummary{{Title: "Declined item"}},
			Blockers:     []task.VerifyBlockerSummary{{Reason: "Missing seed"}},
		},
	}
	b, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, layout.ResultFile), b, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "change.patch"), []byte("diff --git a/x b/x\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	cp, err := LoadCheckpoint(dir, tk, cfg)
	if err != nil {
		t.Fatalf("LoadCheckpoint() = %v", err)
	}
	if cp.VerifiesUsed != 2 || cp.VerifyPatchDigest != validDigest || cp.VerifySummary == nil {
		t.Fatalf("fixture KW-120: LoadCheckpoint() verifies=%d digest_match=%v summary_present=%v", cp.VerifiesUsed, cp.VerifyPatchDigest == validDigest, cp.VerifySummary != nil)
	}
	if cp.VerifySummary.ReportURL != "" {
		t.Fatalf("foreign ReportURL not stripped: %q", cp.VerifySummary.ReportURL)
	}
	if len(cp.VerifySummary.Bugs) != 1 || strings.Contains(cp.VerifySummary.Bugs[0].Title, synthSecret) || cp.VerifySummary.Bugs[0].Title != "[credential withheld]" {
		t.Fatalf("fixture KW-120: Bugs not scrubbed (count=%d, redacted=%v)", len(cp.VerifySummary.Bugs), len(cp.VerifySummary.Bugs) == 1 && cp.VerifySummary.Bugs[0].Title == "[credential withheld]")
	}
	if cp.Source != "CodeRabbit Verify" || !strings.Contains(cp.Report, "unresolved runtime bugs") {
		t.Fatalf("checkpointReport = %q / %q", cp.Source, cp.Report)
	}
	if got := sanitizeVerifyDigest("not-a-digest"); got != "" {
		t.Fatalf("sanitizeVerifyDigest(bad) = %q", got)
	}
	if got := sanitizeVerifyDigest(strings.Repeat("G", 64)); got != "" {
		t.Fatalf("sanitizeVerifyDigest(non-hex) = %q", got)
	}
	if sanitizeVerifySummary(nil) != nil {
		t.Fatal("sanitizeVerifySummary(nil) != nil")
	}
}

func TestSanitizeVerifySummaryScrubsSplitCredentials(t *testing.T) {
	splitCtrl := "gh" + "p_\x1b" + strings.Repeat("B", 36)
	splitFormat := "gh" + "p_\u202e" + strings.Repeat("C", 36)
	got := sanitizeVerifySummary(&task.VerifySummary{
		Status:  task.VerifyStatusBugs,
		Summary: "prefix " + splitCtrl,
		Reason:  strings.Repeat("p", 450) + splitFormat,
		Bugs: []task.VerifyBugSummary{{
			Title:  splitFormat,
			Detail: "safe detail",
		}},
	})
	if got == nil {
		t.Fatal("sanitizeVerifySummary(split) = nil")
	}
	if got.Summary != "[credential withheld]" {
		t.Fatalf("Summary with control-split credential not withheld (redacted=%v)", got.Summary == "[credential withheld]")
	}
	if got.Reason != "[credential withheld]" {
		t.Fatalf("Reason with format-split credential past clip limit not withheld (redacted=%v)", got.Reason == "[credential withheld]")
	}
	if len(got.Bugs) != 1 || got.Bugs[0].Title != "[credential withheld]" || got.Bugs[0].Detail != "safe detail" {
		t.Fatalf("Bug with split credential not scrubbed cleanly (count=%d, title_redacted=%v, detail=%q)", len(got.Bugs), len(got.Bugs) == 1 && got.Bugs[0].Title == "[credential withheld]", got.Bugs[0].Detail)
	}
}
