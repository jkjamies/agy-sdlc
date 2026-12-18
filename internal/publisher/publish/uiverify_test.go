package publish

import (
	"strings"
	"testing"

	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/platform/uiverify"
)

func TestBodyIncludesAutomatedUIVerificationSection(t *testing.T) {
	tk := task.Task{
		ID:     "UI-42",
		Kind:   task.KindNew,
		Repo:   "demo",
		Ticket: task.Ticket{Source: task.SourceGitHub, Key: "#42", Title: "Fix login button"},
	}
	leak := "ghp_" + strings.Repeat("1", 36)
	res := task.Result{
		TaskID:  "UI-42",
		Outcome: task.ReadyForPR,
		Rounds: []task.Round{{
			N:      1,
			Checks: []task.CheckResult{{Name: "test", OK: true, Seconds: 2}},
		}},
		UIVerification: &uiverify.Result{
			Provider: uiverify.ProviderMaestro,
			Platform: uiverify.PlatformIOS,
			Phase:    uiverify.PhaseVerify,
			Status:   uiverify.StatusPassedWithDeviation,
			Summary:  "Login works with key " + leak + " redacted",
			Criteria: []uiverify.CriterionVerdict{
				{
					ID:       "V1",
					Status:   uiverify.StatusPassed,
					Observed: "Reached @octocat home screen " + strings.Repeat("x", 240),
				},
				{
					ID:        "V2",
					Status:    uiverify.StatusPassedWithDeviation,
					Observed:  "Toast shown on banner instead of modal",
					Deviation: "Button label updated to Sign In Now",
				},
			},
		},
	}

	got := Body(tk, res, nil, nil, 3, false)
	for _, want := range []string{
		"#### Automated agent UI verification",
		"not a human approval or sign-off",
		"passed_with_deviation",
		"| ` V1 ` | ` passed ` |",
		"| ` V2 ` | ` passed_with_deviation ` |",
		"**Deviations from upfront plan:**",
		"Button label updated to Sign In Now",
		"kept on the local dashboard only",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("UI verification body fixture missing %q", want)
		}
	}
	if strings.Contains(got, leak) {
		t.Error("UI verification body fixture leaked synthetic GitHub token")
	}
	if strings.Contains(got, "@octocat") {
		t.Error("UI verification body fixture did not defuse @mention")
	}
	if err := CheckOutgoing(got); err != nil {
		t.Errorf("UI verification body fixture failed CheckOutgoing: %v", err)
	}

	// Untrusted result.json with credential-bearing metadata/IDs must be scrubbed too.
	dirty := res
	dirty.UIVerification = &uiverify.Result{
		Provider: "maestro " + leak,
		Platform: "ios " + leak,
		Status:   "status " + leak,
		Criteria: []uiverify.CriterionVerdict{{
			ID:        "V1-" + leak,
			Status:    uiverify.StatusPassedWithDeviation,
			Observed:  "ok",
			Deviation: "minor diff",
		}},
	}
	dirtyBody := Body(tk, dirty, nil, nil, 3, false)
	if strings.Contains(dirtyBody, leak) {
		t.Error("dirty UI verification metadata fixture leaked synthetic GitHub token")
	}
	if err := CheckOutgoing(dirtyBody); err != nil {
		t.Errorf("dirty UI verification metadata fixture failed CheckOutgoing: %v", err)
	}
}

func TestQuestionsPlanNoteWithVerification(t *testing.T) {
	vp := &uiverify.Plan{
		Summary: "Verify @admin checkout screen.",
		Scenarios: []uiverify.Scenario{{
			ID:            "V1",
			Title:         "Complete checkout",
			Kind:          uiverify.ScenarioHappyPath,
			Preconditions: []string{"Logged out"},
			Steps:         []string{"Tap Pay"},
			Expected:      []string{"Confirmation shown"},
		}},
		Notes: []string{"Test account exists"},
	}
	note, ok := QuestionsPlanNoteWithVerification("Please approve.", []string{"Use modal? (Recommended: yes)"}, "Add modal.", vp)
	if !ok {
		t.Fatal("QuestionsPlanNoteWithVerification returned ok=false")
	}
	for _, want := range []string{"Open questions:", "Draft plan:", "Proposed verification plan:", "V1 [happy_path]: Complete checkout", "Test account exists"} {
		if !strings.Contains(note, want) {
			t.Errorf("note missing %q:\n%s", want, note)
		}
	}
	if strings.Contains(note, "@admin") {
		t.Errorf("QuestionsPlanNoteWithVerification did not defuse @admin:\n%s", note)
	}

	plain, ok := QuestionsPlanNoteWithVerification("Please approve.", nil, "Add modal.", nil)
	if !ok || strings.Contains(plain, "Proposed verification plan:") {
		t.Fatalf("nil vp should match QuestionsPlanNote: ok=%v\n%s", ok, plain)
	}

	bad := &uiverify.Plan{Summary: "Invalid without scenarios"}
	if _, ok := QuestionsPlanNoteWithVerification("Please approve.", nil, "Add modal.", bad); ok {
		t.Fatal("expected ok=false for invalid verification plan")
	}

	secret := &uiverify.Plan{
		Summary: "Use ghp_" + strings.Repeat("a", 36),
		Scenarios: []uiverify.Scenario{{
			ID: "V1", Title: "x", Kind: uiverify.ScenarioHappyPath, Steps: []string{"a"}, Expected: []string{"b"},
		}},
	}
	if _, ok := QuestionsPlanNoteWithVerification("Please approve.", nil, "Add modal.", secret); ok {
		t.Fatal("expected ok=false for credential-bearing verification plan")
	}
	if uiverify.MaxFormattedPlanBytes > MaxPlan {
		t.Fatalf("uiverify.MaxFormattedPlanBytes (%d) exceeds publish.MaxPlan (%d)", uiverify.MaxFormattedPlanBytes, MaxPlan)
	}
}
