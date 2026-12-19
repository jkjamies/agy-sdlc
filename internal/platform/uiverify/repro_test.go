package uiverify

import (
	"strings"
	"testing"
)

func TestReproHypothesisLifecycleAndValidation(t *testing.T) {
	var nilHyp *ReproHypothesis
	if nilHyp.Clone() != nil || !nilHyp.Equal(nil) {
		t.Fatal("unexpected nil ReproHypothesis helper behavior")
	}
	nilHyp.Normalize()

	h := &ReproHypothesis{
		SuspectedPath: "  Login screen sign-in button  ",
		Steps:         []string{" Open Login screen ", "", " Tap Sign In "},
		Expected:      "  Inline validation error appears  ",
		Observed:      "  Spinner runs forever  ",
		Notes:         "  Repro on iPhone 16  ",
	}
	h.Normalize()
	if h.SuspectedPath != "Login screen sign-in button" || len(h.Steps) != 2 || h.Steps[0] != "Open Login screen" {
		t.Fatalf("Normalize = %+v", h)
	}
	if err := h.Validate(); err != nil {
		t.Fatalf("Validate = %v", err)
	}
	cp := h.Clone()
	if !h.Equal(cp) {
		t.Fatal("Clone != original")
	}
	cp.Steps[0] = "Changed"
	if h.Equal(cp) || h.Steps[0] == "Changed" {
		t.Fatal("Clone aliased Steps or Equal missed change")
	}
	if h.Equal(nil) {
		t.Fatal("non-nil Equal(nil) = true")
	}

	txt := h.FormatText()
	for _, want := range []string{"Suspected surface:", "Suggested reproduction steps:", "1. Open Login screen", "Expected (fixed) behavior:", "Reported buggy behavior:", "Notes:"} {
		if !strings.Contains(txt, want) {
			t.Errorf("FormatText missing %q:\n%s", want, txt)
		}
	}

	// Error cases.
	fakeToken := "ghp_" + strings.Repeat("123456", 6)
	badCases := []struct {
		name string
		hyp  ReproHypothesis
	}{
		{"suspected_path control rune", ReproHypothesis{SuspectedPath: "bad\x00path", Steps: []string{"Tap"}}},
		{"suspected_path secret", ReproHypothesis{SuspectedPath: "token " + fakeToken, Steps: []string{"Tap"}}},
		{"too many steps", ReproHypothesis{SuspectedPath: "Login", Steps: make([]string, MaxReproSteps+1)}},
		{"empty step", ReproHypothesis{SuspectedPath: "Login", Steps: []string{"   "}}},
		{"step secret", ReproHypothesis{SuspectedPath: "Login", Steps: []string{"enter " + fakeToken}}},
		{"expected control", ReproHypothesis{SuspectedPath: "Login", Steps: []string{"Tap"}, Expected: "bad\x07"}},
		{"observed oversize", ReproHypothesis{SuspectedPath: "Login", Steps: []string{"Tap"}, Observed: strings.Repeat("a", MaxObservedBytes+1)}},
		{"total oversize", ReproHypothesis{
			SuspectedPath: strings.Repeat("a", 180),
			Expected:      strings.Repeat("b", 480),
			Observed:      strings.Repeat("c", 900),
			Notes:         strings.Repeat("d", 480),
			Steps:         []string{strings.Repeat("e", 350), strings.Repeat("f", 350), strings.Repeat("g", 350), strings.Repeat("h", 350), strings.Repeat("i", 350), strings.Repeat("j", 350), strings.Repeat("k", 350)},
		}},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.hyp.Validate(); err == nil {
				t.Fatalf("%s: expected error, got nil", tc.name)
			}
		})
	}
}

func TestReproResultValidationAndClone(t *testing.T) {
	var nilRes *ReproResult
	if nilRes.Clone() != nil {
		t.Fatal("nil Clone != nil")
	}

	validYAML := "appId: com.example.app\n---\n- launchApp\n- tapOn: Sign In\n- assertVisible: Error\n"
	res := &ReproResult{
		Provider:           ProviderMaestro,
		Platform:           PlatformIOS,
		Phase:              PhaseRepro,
		Status:             ReproStatusReproduced,
		BaseSHA:            "0123456789abcdef0123456789abcdef01234567",
		Summary:            "Reproduced blank-password freeze on base_branch.",
		Observed:           "Submit button remained disabled with spinner.",
		StepsTried:         []string{"Launched app", "Tapped Sign In"},
		FlowPath:           "repro.yaml",
		FlowYAML:           validYAML,
		ReplayConfirmedRed: true,
		ReplayOutput:       "assertVisible: Error FAILED",
		Artifacts: ArtifactManifest{
			Screenshots: []ScreenshotMeta{{Path: "before.png"}, {Path: "after.png"}},
			Flows:       []string{"repro.yaml"},
			Video:       "recording.mp4",
			HarnessLog:  "logs/harness.log",
			StepsLog:    "logs/steps.log",
		},
		Warnings: []string{"minor warning"},
	}
	if err := res.Validate(false); err != nil {
		t.Fatalf("valid ReproResult rejected: %v", err)
	}
	cp := res.Clone()
	cp.StepsTried[0] = "mutated"
	cp.Artifacts.Screenshots[0].Path = "mutated.png"
	cp.Artifacts.Flows[0] = "mutated.yaml"
	cp.Warnings[0] = "mutated"
	if res.StepsTried[0] == "mutated" || res.Artifacts.Screenshots[0].Path == "mutated.png" || res.Artifacts.Flows[0] == "mutated.yaml" || res.Warnings[0] == "mutated" {
		t.Fatal("Clone aliased slice fields")
	}

	// Not reproduced does not require FlowYAML or ReplayConfirmedRed.
	notRepro := ReproResult{
		Status:     ReproStatusNotReproduced,
		Summary:    "Could not trigger freeze on main.",
		StepsTried: []string{"Launched app"},
	}
	if err := notRepro.Validate(false); err != nil {
		t.Fatalf("not_reproduced rejected: %v", err)
	}

	// Failure cases.
	fakeToken := "ghp_" + strings.Repeat("123456", 6)
	badCases := []struct {
		name           string
		mutate         func(*ReproResult)
		allowRunScript bool
	}{
		{"bad status", func(r *ReproResult) { r.Status = "mystery" }, false},
		{"oversize summary", func(r *ReproResult) { r.Summary = strings.Repeat("a", MaxReproSummaryBytes+1) }, false},
		{"secret summary", func(r *ReproResult) { r.Summary = "token " + fakeToken }, false},
		{"reproduced without replay", func(r *ReproResult) { r.ReplayConfirmedRed = false }, false},
		{"reproduced without flow", func(r *ReproResult) { r.FlowYAML = "" }, false},
		{"secret flow", func(r *ReproResult) { r.FlowYAML = "appId: com.x\n---\n- inputText: " + fakeToken + "\n" }, false},
		{"bad flow_path", func(r *ReproResult) { r.FlowPath = "../repro.yaml" }, false},
		{"unsafe runScript flow", func(r *ReproResult) { r.FlowYAML = "appId: com.x\n---\n- runScript: evil.js\n" }, false},
		{"oversize flow", func(r *ReproResult) { r.FlowYAML = strings.Repeat("a", MaxReproFlowBytes+1) }, false},
		{"bad screenshot path", func(r *ReproResult) { r.Artifacts.Screenshots = []ScreenshotMeta{{Path: "../escape.png"}} }, false},
		{"bad flow manifest path", func(r *ReproResult) { r.Artifacts.Flows = []string{"../evil.yaml"} }, false},
		{"bad video path", func(r *ReproResult) { r.Artifacts.Video = "/abs/video.mp4" }, false},
		{"bad harness log", func(r *ReproResult) { r.Artifacts.HarnessLog = "../h.log" }, false},
		{"bad steps log", func(r *ReproResult) { r.Artifacts.StepsLog = "/abs/s.log" }, false},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			cand := res.Clone()
			tc.mutate(cand)
			err := cand.Validate(tc.allowRunScript)
			if err == nil {
				t.Fatalf("%s: expected error, got nil", tc.name)
			}
			if strings.Contains(err.Error(), fakeToken) {
				t.Fatalf("%s: validation error leaked synthetic GitHub token fixture", tc.name)
			}
		})
	}
	// Invalid status and artifact path errors must not echo raw untrusted values.
	leakCand := res.Clone()
	leakCand.Status = fakeToken
	leakCand.FlowPath = "../" + fakeToken
	if err := leakCand.Validate(false); err == nil || strings.Contains(err.Error(), fakeToken) {
		t.Fatalf("invalid status/path validation error missing or leaked synthetic GitHub token fixture (hasErr=%v)", err != nil)
	}

	// Playwright .pw.json repro flows validate cleanly via ValidateFlowForProvider,
	// while unknown providers fail closed without echoing the rejected provider.
	pwRepro := ReproResult{
		Status:             ReproStatusReproduced,
		Summary:            "Active filter showed completed tasks.",
		FlowPath:           "repro.pw.json",
		FlowYAML:           `{"url":"/","viewport":"1280x720","steps":[{"action":"click","locator":{"role":"button","name":"Active"}},{"action":"expect_visible","locator":{"text":"Fix checkout totals"}}]}`,
		ReplayConfirmedRed: true,
	}
	if err := pwRepro.Validate(false); err != nil {
		t.Fatalf("valid Playwright ReproResult rejected: %v", err)
	}
	if err := ValidateFlowForProvider(ProviderPlaywright, `{"url":"/","steps":[{"action":"eval"}]}`, false); err == nil {
		t.Fatal("expected unsupported Playwright action to fail ValidateFlowForProvider")
	}
	if err := ValidateFlowForProvider(fakeToken, pwRepro.FlowYAML, false); err == nil || strings.Contains(err.Error(), fakeToken) {
		t.Fatalf("unknown provider validation failed or leaked fixture (hasErr=%v)", err != nil)
	}
}
