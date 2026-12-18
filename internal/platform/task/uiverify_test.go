package task

import (
	"strings"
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

func TestKindReproTaskAndResultUsage(t *testing.T) {
	reproTask := Task{
		ID:      "UI-3-repro",
		Kind:    KindRepro,
		Repo:    "demo",
		BaseRef: "main",
		BaseSHA: "0123456789abcdef0123456789abcdef01234567",
		Ticket:  Ticket{Source: SourceManual, Key: "UI-3", Title: "Login freezes"},
		ReproHypothesis: &uiverify.ReproHypothesis{
			SuspectedPath: "Login screen sign-in button",
			Steps:         []string{"Open login", "Tap sign in"},
		},
	}
	if reproTask.PassMode() != "reproducing" {
		t.Fatalf("PassMode() = %q, want reproducing", reproTask.PassMode())
	}
	if err := reproTask.Validate(); err != nil {
		t.Fatalf("valid KindRepro rejected: %v", err)
	}

	// KindRepro rejections.
	bad := reproTask
	bad.PR = &PullRequest{Number: 1, HeadRef: "agy/x", HeadSHA: "0123456789abcdef0123456789abcdef01234567", Round: 1}
	if err := bad.Validate(); err == nil {
		t.Fatal("KindRepro with PR accepted")
	}
	bad = reproTask
	bad.NoPR = true
	if err := bad.Validate(); err == nil {
		t.Fatal("KindRepro with NoPR accepted")
	}
	bad = reproTask
	bad.Resume = true
	if err := bad.Validate(); err == nil {
		t.Fatal("KindRepro with Resume accepted")
	}
	bad = reproTask
	bad.MirrorKey = "mirror-key"
	bad.BaseSHA = ""
	if err := bad.Validate(); err == nil {
		t.Fatal("mirrored KindRepro without BaseSHA accepted")
	}
	bad = reproTask
	bad.ReproHypothesis = &uiverify.ReproHypothesis{SuspectedPath: "bad\x00path"}
	if err := bad.Validate(); err == nil {
		t.Fatal("KindRepro with invalid ReproHypothesis accepted")
	}

	// Coding task with repro context validation.
	coding := Task{
		ID:               "UI-3",
		Kind:             KindNew,
		Repo:             "demo",
		BaseRef:          "main",
		Ticket:           Ticket{Source: SourceManual, Key: "UI-3", Title: "Login freezes"},
		ReproFlow:        "appId: com.example.app\n---\n- launchApp\n- assertVisible: Error\n",
		ReproSummary:     "Reproduced freeze on main.",
		ReproScreenshots: []string{"after.png"},
	}
	if err := coding.Validate(); err != nil {
		t.Fatalf("valid coding task with repro context rejected: %v", err)
	}
	badCoding := coding
	badCoding.ReproFlow = "appId: com.example.app\n---\n- runScript: evil.js\n"
	if err := badCoding.Validate(); err == nil {
		t.Fatal("coding task with unsafe runScript ReproFlow accepted")
	}
	badCoding = coding
	badCoding.ReproFlow = string(make([]byte, uiverify.MaxReproFlowBytes+1))
	if err := badCoding.Validate(); err == nil {
		t.Fatal("coding task with oversize ReproFlow accepted")
	}
	badCoding = coding
	fakeToken := "ghp_" + strings.Repeat("123456", 6)
	badCoding.ReproFlow = "appId: com.example.app\n---\n- inputText: " + fakeToken + "\n"
	if err := badCoding.Validate(); err == nil {
		t.Fatal("coding task with secret in ReproFlow accepted")
	}
	badCoding = coding
	badCoding.ReproSummary = "leaked " + fakeToken
	if err := badCoding.Validate(); err == nil {
		t.Fatal("coding task with secret in ReproSummary accepted")
	}
	badCoding = coding
	badCoding.ReproSummary = string(make([]byte, uiverify.MaxReproSummaryBytes+1))
	if err := badCoding.Validate(); err == nil {
		t.Fatal("coding task with oversize ReproSummary accepted")
	}
	badCoding = coding
	badCoding.ReproScreenshots = []string{"../" + fakeToken}
	if err := badCoding.Validate(); err == nil || strings.Contains(err.Error(), fakeToken) {
		t.Fatalf("coding task with escaping ReproScreenshots accepted or leaked fixture (hasErr=%v)", err != nil)
	}
	badCoding = coding
	badCoding.ReproScreenshots = make([]string, uiverify.MaxReproScreenshots+1)
	if err := badCoding.Validate(); err == nil {
		t.Fatal("coding task with too many ReproScreenshots accepted")
	}

	// Result.Usage includes ReproUsage.
	res := Result{
		TaskID:     "UI-3-repro",
		ReproUsage: Usage{Input: 120, Output: 40, Thinking: 5, CacheRead: 10},
	}
	u := res.Usage()
	if u.Input != 120 || u.Output != 40 || u.Thinking != 5 || u.CacheRead != 10 {
		t.Fatalf("Result.Usage() = %+v", u)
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
