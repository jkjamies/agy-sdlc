package page

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

func TestVerifyStageProgressAndLeftRendering(t *testing.T) {
	t.Parallel()
	f := newFixture()
	rec := record("KW-9", store.Queued, "Verify feature", "running")
	rec.Task = task.Task{ID: "KW-9", Issued: now.Add(-5 * time.Minute)}
	rec.Runs = []store.Run{{
		TaskID:        "KW-9",
		Issued:        now.Add(-5 * time.Minute),
		FinishedAt:    now.Add(-time.Minute),
		Stage:         store.StageRun,
		Rounds:        1,
		VerifyRuns:    1,
		VerifySeconds: 30,
		Outcome:       "ready_for_pr",
	}}
	f.recs = []store.Record{rec}
	f.page.Progress = func(string) (RunProgress, bool, error) {
		return RunProgress{
			TaskID:        "KW-9",
			Issued:        now.Add(-5 * time.Minute),
			StartedAt:     now.Add(-4 * time.Minute),
			UpdatedAt:     now.Add(-10 * time.Second),
			Round:         1,
			Stage:         string(task.StageVerify),
			VerifiesUsed:  1,
			MaxVerifies:   2,
			VerifyAttempt: 1,
			VerifyPhase:   "running",
			VerifyMessage: "Checking checkout flow",
			VerifySeconds: 20,
		}, true, nil
	}
	f.page.Left = func(string) (RunLeft, error) {
		return RunLeft{
			TaskID:        "KW-9",
			Outcome:       "ready_for_pr",
			VerifiesUsed:  1,
			VerifySeconds: 30,
			VerifyLogAt:   "/tmp/out/logs/verify-1.ndjson",
			VerifySummary: &task.VerifySummary{
				Status:           task.VerifyStatusBugs,
				RunID:            "run-77",
				ScenariosTotal:   2,
				ScenariosPassed:  1,
				ScenariosFailed:  1,
				ScenariosBlocked: 0,
				Summary:          "Checkout failed",
				Reason:           "1 unresolved bug",
				Bugs: []task.VerifyBugSummary{{
					Severity: "high",
					Scenario: "Checkout",
					Title:    "500 error",
					Detail:   "checkout.go:10",
				}},
				Blockers: []task.VerifyBlockerSummary{{
					Scenario: "OAuth",
					Title:    "No test account",
					Reason:   "Seed data missing",
				}},
			},
		}, nil
	}

	key := "/" + testKey + "/"
	leftBody := f.get(t, key+"record/KW-9/left").Body.String()
	for _, want := range []string{
		"verify #1",
		"Checking checkout flow",
		"Verifies",
		"1 / 2",
		"CodeRabbit Verify",
		"run-77",
		"https://app.coderabbit.ai/verify/activity",
		"Checkout",
		"500 error",
		"No test account",
		"/tmp/out/logs/verify-1.ndjson",
	} {
		if !strings.Contains(leftBody, want) {
			t.Errorf("GET left missing %q:\n%s", want, leftBody)
		}
	}

	recBody := f.get(t, key+"record/KW-9").Body.String()
	if !strings.Contains(recBody, `<th scope="col">Verifies</th>`) || !strings.Contains(recBody, "verify #1") {
		t.Errorf("GET record missing verify status/column:\n%s", recBody)
	}

	usageW := f.get(t, key+"usage")
	if usageW.Code != http.StatusOK || !strings.Contains(usageW.Body.String(), `<th scope="col">Verifies</th>`) || !strings.Contains(usageW.Body.String(), `<th scope="col">Verifying</th>`) {
		t.Errorf("GET usage = %d, missing Verifies/Verifying columns", usageW.Code)
	}
}

func TestBuildMultiPassViewIncludesVerifySeconds(t *testing.T) {
	t.Parallel()
	runs := []store.Run{
		{Stage: store.StagePlan, Outcome: "planned", Rounds: 1, AgentSeconds: 10, CheckSeconds: 5, ReviewSeconds: 5, VerifySeconds: 20},
		{TaskID: "KW-9", Stage: store.StageRun, Outcome: "ready_for_pr", Rounds: 1, AgentSeconds: 10, CheckSeconds: 10, ReviewSeconds: 10, VerifySeconds: 30},
	}
	mp := buildMultiPassView(now, Row{}, runs, mergeWorkerPasses(runs, nil), nil)
	if mp.TotalDuration != "1m 40s" {
		t.Fatalf("TotalDuration = %q, want %q", mp.TotalDuration, "1m 40s")
	}
	if len(mp.Items) != 2 || mp.Items[0].Took != "40s" || mp.Items[1].Took != "1m" {
		t.Fatalf("Items = %+v, want stage Took=40s and worker Took=1m", mp.Items)
	}
}
