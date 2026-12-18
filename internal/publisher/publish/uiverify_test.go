package publish

import (
	"strings"
	"testing"

	"github.com/jkjamies/agy-sdlc/internal/platform/uiverify"
)

func TestQuestionsPlanNoteWithVerification(t *testing.T) {
	vp := &uiverify.Plan{
		Summary: "Verify checkout screen.",
		Scenarios: []uiverify.Scenario{{
			ID:       "V1",
			Title:    "Complete checkout",
			Kind:     uiverify.ScenarioHappyPath,
			Steps:    []string{"Tap Pay"},
			Expected: []string{"Confirmation shown"},
		}},
	}
	note, ok := QuestionsPlanNoteWithVerification("Please approve.", []string{"Use modal? (Recommended: yes)"}, "Add modal.", vp)
	if !ok {
		t.Fatal("QuestionsPlanNoteWithVerification returned ok=false")
	}
	for _, want := range []string{"Open questions:", "Draft plan:", "Proposed verification plan:", "V1 [happy_path]: Complete checkout"} {
		if !strings.Contains(note, want) {
			t.Errorf("note missing %q:\n%s", want, note)
		}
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
