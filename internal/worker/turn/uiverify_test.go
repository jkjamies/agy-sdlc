package turn

import (
	"strings"
	"testing"

	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/platform/uiverify"
)

func TestBriefIncludesFencedVerificationGoals(t *testing.T) {
	p := Prompts{Fence: func(label string) string { return label + "-FIXED" }}
	tk := task.Task{
		ID:      "APP-1",
		Kind:    task.KindNew,
		Repo:    "app",
		BaseRef: "main",
		Ticket:  task.Ticket{Key: "APP-1", Title: "Fix login", Body: "Login fails"},
		Plan:    "Update login handler.",
		VerificationPlan: &uiverify.Plan{
			Summary: "Verify login succeeds.",
			Scenarios: []uiverify.Scenario{{
				ID:       "V1",
				Title:    "Sign in",
				Kind:     uiverify.ScenarioHappyPath,
				Steps:    []string{"Tap Sign In"},
				Expected: []string{"Home visible"},
			}},
		},
	}
	brief := p.Brief(tk, repoconfig.Config{Name: "app"}, "/work/app", nil)
	for _, want := range []string{"<<<VERIFICATION-GOALS-FIXED", "V1 [happy_path]: Sign in", "VERIFICATION-GOALS-FIXED>>>"} {
		if !strings.Contains(brief, want) {
			t.Errorf("Brief missing %q:\n%s", want, brief)
		}
	}
}
