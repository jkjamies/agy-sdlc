package task

import (
	"testing"

	"github.com/jkjamies/agy-sdlc/internal/platform/uiverify"
)

func TestResultUsageIncludesVerifyUsageAndHold(t *testing.T) {
	res := Result{
		TaskID: "UI-1",
		Rounds: []Round{{
			N:     1,
			Usage: Usage{Input: 100, Output: 20},
		}},
		VerifyUsage: Usage{Input: 300, Output: 50, Thinking: 10, CacheRead: 40},
		UIVerification: &uiverify.Result{
			Status: uiverify.StatusFailed,
		},
	}
	u := res.Usage()
	if u.Input != 400 || u.Output != 70 || u.Thinking != 10 || u.CacheRead != 40 {
		t.Fatalf("Usage() = %+v", u)
	}
	if !res.HasUIVerificationHold() {
		t.Fatal("HasUIVerificationHold() = false for failed status, want true")
	}
	res.UIVerification.Status = uiverify.StatusUnverifiable
	if !res.HasUIVerificationHold() {
		t.Fatal("HasUIVerificationHold() = false for unverifiable status, want true")
	}
	res.UIVerification.Status = uiverify.StatusPassed
	if res.HasUIVerificationHold() {
		t.Fatal("HasUIVerificationHold() = true for passed status, want false")
	}
	res.UIVerification = nil
	if res.HasUIVerificationHold() {
		t.Fatal("HasUIVerificationHold() = true for nil result, want false")
	}
}

func TestTaskValidateVerifyModel(t *testing.T) {
	tk := Task{
		ID:          "UI-2",
		Kind:        KindNew,
		Repo:        "demo",
		BaseRef:     "main",
		VerifyModel: "gemini-4-hydrogen-high",
		Ticket:      Ticket{Source: SourceManual, Key: "UI-2", Title: "Verify"},
	}
	if err := tk.Validate(); err != nil {
		t.Fatalf("valid VerifyModel rejected: %v", err)
	}
	tk.VerifyModel = "bad model with spaces!"
	if err := tk.Validate(); err == nil {
		t.Fatal("invalid VerifyModel accepted, want error")
	}
	tk.VerifyModel = "gemini-4-hydrogen-high"
	tk.VerificationPlan = &uiverify.Plan{Summary: "missing scenarios"}
	if err := tk.Validate(); err == nil {
		t.Fatal("invalid VerificationPlan accepted, want error")
	}
	tk.VerificationPlan = nil
	tk.VerifierConfig = &uiverify.GlobalConfig{MCPServer: "maestro-local"}
	if err := tk.Validate(); err != nil {
		t.Fatalf("valid VerifierConfig rejected: %v", err)
	}
	tk.VerifierConfig = &uiverify.GlobalConfig{MCPServer: "bad server!"}
	if err := tk.Validate(); err == nil {
		t.Fatal("invalid VerifierConfig accepted, want error")
	}
	tk.VerifierConfig = nil
	tk.Kind = KindResolve
	tk.PR = &PullRequest{
		Number:  7,
		HeadRef: "agy/demo",
		HeadSHA: "1111111111111111111111111111111111111111",
		BaseSHA: "2222222222222222222222222222222222222222",
		Round:   1,
	}
	if !tk.PR.IsPureSync() {
		t.Fatal("base-sync-only resolve PR IsPureSync = false, want true")
	}
}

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
