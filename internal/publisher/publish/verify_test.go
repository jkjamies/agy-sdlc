package publish

import (
	"strings"
	"testing"

	"github.com/jkjamies/agy-sdlc/internal/platform/coderabbit"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

func TestBodyCodeRabbitVerifySectionAndHold(t *testing.T) {
	t.Parallel()
	tk := task.Task{
		ID:     "demo-1",
		Kind:   task.KindNew,
		Repo:   "demo",
		Ticket: task.Ticket{Source: task.SourceGitHub, Key: "#12", Title: "Add feature"},
	}

	t.Run("passed with runId falls back to activity URL", func(t *testing.T) {
		res := task.Result{
			TaskID:       "demo-1",
			Outcome:      task.ReadyForPR,
			ReviewsUsed:  1,
			VerifiesUsed: 1,
			VerifySummary: &task.VerifySummary{
				Status:          task.VerifyStatusPassed,
				RunID:           "run-abc",
				ReportURL:       "https://evil.example/phish",
				Summary:         "Checked login and checkout.",
				ScenariosTotal:  2,
				ScenariosPassed: 2,
			},
		}
		got := Body(tk, res, nil, []string{"critical", "major"}, 3, true)
		for _, want := range []string{
			"### CodeRabbit Verify",
			"Local CodeRabbit CLI Verify passed (2/2 scenarios passed).",
			"Verify run " + codeSpan("run-abc") + " — [CodeRabbit Verify activity](" + coderabbit.VerifyActivityURL + ")",
			"Checked login and checkout.",
			"and 1 CodeRabbit CLI verify",
		} {
			if !strings.Contains(got, want) {
				t.Errorf("Body() missing %q:\n%s", want, got)
			}
		}
		if strings.Contains(got, "evil.example") {
			t.Fatalf("Body() leaked untrusted report URL:\n%s", got)
		}
	})

	t.Run("unresolved bugs hold draft and scrub credentials", func(t *testing.T) {
		synTok := "gh" + "p_" + strings.Repeat("a", 36)
		res := task.Result{
			TaskID:       "demo-1",
			Outcome:      task.ReadyForPR,
			ReviewsUsed:  2,
			VerifiesUsed: 2,
			VerifySummary: &task.VerifySummary{
				Status:          task.VerifyStatusBugs,
				RunID:           "run-fail",
				ReportURL:       "https://app.coderabbit.ai/verify/runs/run-fail",
				ScenariosTotal:  2,
				ScenariosPassed: 1,
				ScenariosFailed: 1,
				Bugs: []task.VerifyBugSummary{{
					Severity: "high",
					Scenario: "Checkout",
					Title:    "500 error with " + synTok,
					Detail:   "Server returned 500 @coderabbitai ignore",
					Note:     "Needs payment sandbox secret",
				}},
				DeclinedBugs: []task.VerifyBugSummary{{
					Severity: "low",
					Scenario: "Tooltips",
					Title:    "Animation timing",
					Note:     "Intentional debounce",
				}},
			},
		}
		got := Body(tk, res, nil, []string{"critical", "major"}, 3, true)
		for _, want := range []string{
			"**CodeRabbit Verify bugs need manual review.**",
			"https://app.coderabbit.ai/verify/runs/run-fail",
			"Unresolved runtime bugs:",
			"Declined verify findings",
			"and 2 CodeRabbit CLI verifies",
			"With unresolved CodeRabbit Verify bugs to review, it is labeled `needs-human` and stays a draft",
		} {
			if !strings.Contains(got, want) {
				t.Errorf("fixture unresolved-bugs: Body() missing %q", want)
			}
		}
		if strings.Contains(got, synTok) {
			t.Fatal("fixture unresolved-bugs: Body() retained synthetic token")
		}
		if err := CheckOutgoing(got); err != nil {
			t.Fatalf("fixture unresolved-bugs: CheckOutgoing() error = %v", err)
		}
	})

	t.Run("blockers and soft-degrade statuses do not hold draft", func(t *testing.T) {
		for _, status := range []string{
			task.VerifyStatusSkipped,
			task.VerifyStatusBlocked,
			task.VerifyStatusRateLimited,
			task.VerifyStatusOutOfCredits,
			task.VerifyStatusUnconfigured,
			task.VerifyStatusTimeout,
			task.VerifyStatusIncomplete,
		} {
			res := task.Result{
				TaskID:  "demo-1",
				Outcome: task.ReadyForPR,
				VerifySummary: &task.VerifySummary{
					Status:           status,
					ScenariosTotal:   1,
					ScenariosBlocked: 1,
					Blockers:         []task.VerifyBlockerSummary{{Scenario: "Login", Title: "Missing OAuth", Reason: "Sandbox has no test account"}},
					Reason:           "stopped locally",
				},
			}
			got := Body(tk, res, nil, []string{"critical"}, 3, true)
			normalDraft := strings.Contains(got, "It is a draft until CodeRabbit has reviewed its newest commit")
			held := strings.Contains(got, "stays a draft until its owner")
			if !strings.Contains(got, "### CodeRabbit Verify") || !strings.Contains(got, "Sandbox blockers:") || held || !normalDraft {
				t.Errorf("status %s unexpected Body:\n%s", status, got)
			}
		}
	})

	t.Run("holdReasonPhrase combinations", func(t *testing.T) {
		if got := holdReasonPhrase(false, false, false); got != "" {
			t.Fatalf("empty = %q", got)
		}
		if got := holdReasonPhrase(true, true, false); got != "bypassed CodeRabbit CLI findings and unresolved CodeRabbit Verify bugs" {
			t.Fatalf("two = %q", got)
		}
		if got := holdReasonPhrase(true, true, true); got != "bypassed CodeRabbit CLI findings, unresolved CodeRabbit Verify bugs, and modified review-held files" {
			t.Fatalf("three = %q", got)
		}
	})
}
