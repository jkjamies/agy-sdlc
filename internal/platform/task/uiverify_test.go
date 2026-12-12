package task

import (
	"testing"

	"github.com/jkjamies/agy-sdlc/internal/platform/uiverify"
)

func TestTaskValidateVerificationPlan(t *testing.T) {
	base := Task{
		ID:      "APP-1",
		Kind:    KindNew,
		Repo:    "app",
		BaseRef: "main",
		Ticket:  Ticket{Source: SourceJira, Key: "APP-1", Title: "Fix login"},
	}
	base.VerificationPlan = &uiverify.Plan{
		Summary: "Verify login succeeds.",
		Scenarios: []uiverify.Scenario{{
			ID:       "V1",
			Title:    "Sign in",
			Kind:     uiverify.ScenarioHappyPath,
			Steps:    []string{"Tap Sign In"},
			Expected: []string{"Home visible"},
		}},
	}
	if err := base.Validate(); err != nil {
		t.Fatalf("valid VerificationPlan failed: %v", err)
	}
	base.VerificationPlan.Scenarios = nil
	if err := base.Validate(); err == nil {
		t.Fatal("expected invalid VerificationPlan error")
	}
}
