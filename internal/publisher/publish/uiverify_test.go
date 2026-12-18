package publish

import (
	"strings"
	"testing"

	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/platform/uiverify"
)

func TestBodyIncludesAutomatedUIVerificationSection(t *testing.T) {
	synthToken := strings.Join([]string{"ghp", strings.Repeat("1234567890", 3) + "123456"}, "_")
	tk := task.Task{
		ID:     "UI-42",
		Kind:   task.KindNew,
		Repo:   "demo",
		Ticket: task.Ticket{Source: task.SourceGitHub, Key: "#42", Title: "Fix login button"},
	}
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
			Summary:  "Login works with key " + synthToken + " redacted",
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

	res.UIVerification.ReproReplayStatus = uiverify.ReplayStatusPassed
	res.UIVerification.ReproReplaySummary = "repro.yaml passed (Red -> Green) for @octocat"

	got := Body(tk, res, nil, nil, 3, false)
	for _, want := range []string{
		"#### Automated agent UI verification",
		"not a human approval or sign-off",
		"passed_with_deviation",
		"Bug reproduction replay (Red → Green)",
		"| ` V1 ` | ` passed ` |",
		"| ` V2 ` | ` passed_with_deviation ` |",
		"**Deviations from upfront plan:**",
		"Button label updated to Sign In Now",
		"kept on the local dashboard only",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("Body missing %q in:\n%s", want, got)
		}
	}
	if strings.Contains(got, synthToken) {
		t.Errorf("Body leaked secret token:\n%s", got)
	}
	if strings.Contains(got, "@octocat") {
		t.Errorf("Body did not defuse @mention:\n%s", got)
	}
}

func TestReproNotReproducedNote(t *testing.T) {
	synthToken := strings.Join([]string{"ghp", strings.Repeat("1234567890", 3) + "123456"}, "_")
	noteBoth := ReproNotReproducedNote("main", "0123456789abcdef0123456789abcdef01234567",
		[]string{"Opened login", "Tapped @owner Sign In"},
		"Worked fine with "+synthToken, 2, true)
	for _, want := range []string{
		"0123456789ab",
		"**Steps tried:**",
		"**Observed behavior:**",
		"2 screenshot(s) and a screen recording",
		"cannot be reliably scanned for secrets",
		"Retry repro",
		"Plan without repro",
	} {
		if !strings.Contains(noteBoth, want) {
			t.Errorf("noteBoth missing %q:\n%s", want, noteBoth)
		}
	}
	if strings.Contains(noteBoth, synthToken[:10]) || strings.Contains(noteBoth, "@owner") {
		t.Errorf("noteBoth leaked secret or raw mention:\n%s", noteBoth)
	}

	noteShots := ReproNotReproducedNote("", "", nil, "", 3, false)
	if !strings.Contains(noteShots, "3 screenshot(s) are saved") {
		t.Errorf("noteShots unexpected:\n%s", noteShots)
	}
	noteVid := ReproNotReproducedNote("release", "abc", nil, "", 0, true)
	if !strings.Contains(noteVid, "a screen recording is saved") {
		t.Errorf("noteVid unexpected:\n%s", noteVid)
	}
	noteNone := ReproNotReproducedNote("main", "", nil, "", 0, false)
	if !strings.Contains(noteNone, "Any reproduction artifacts stay on your local dashboard") {
		t.Errorf("noteNone unexpected:\n%s", noteNone)
	}
}

func TestQuestionsPlanNoteWithVerification(t *testing.T) {
	plan := &uiverify.Plan{
		Summary: "Verify @admin login flow",
		Scenarios: []uiverify.Scenario{{
			ID:            "V1",
			Title:         "Sign in happy path",
			Kind:          uiverify.ScenarioHappyPath,
			Preconditions: []string{"Logged out"},
			Steps:         []string{"Launch app", "Tap Sign In"},
			Expected:      []string{"Dashboard is shown"},
		}},
		Notes: []string{"Test account exists"},
	}
	got, ok := QuestionsPlanNoteWithVerification("Implement login", []string{"Which OAuth provider?"}, "<!-- marker -->", plan)
	if !ok {
		t.Fatal("QuestionsPlanNoteWithVerification returned ok=false")
	}
	for _, want := range []string{
		"Proposed verification plan",
		"V1",
		"Sign in happy path",
		"Dashboard is shown",
		"Test account exists",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("QuestionsPlanNoteWithVerification missing %q in:\n%s", want, got)
		}
	}
	if strings.Contains(got, "@admin") {
		t.Errorf("QuestionsPlanNoteWithVerification did not defuse @admin:\n%s", got)
	}
	if bare, _ := QuestionsPlanNoteWithVerification("Implement login", nil, "<!-- marker -->", nil); strings.Contains(bare, "Proposed verification plan") {
		t.Errorf("unexpected verification section for nil plan:\n%s", bare)
	}
}
