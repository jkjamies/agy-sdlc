package uiverify

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func samplePlan() *Plan {
	return &Plan{
		Summary: "Verify the login and error-handling flow.",
		Scenarios: []Scenario{
			{
				ID:            "V1",
				Title:         "Valid login reaches home screen",
				Kind:          ScenarioHappyPath,
				Preconditions: []string{"App launched in signed-out state"},
				Steps:         []string{"Enter valid email and password", "Tap Sign In"},
				Expected:      []string{"Home screen is visible"},
			},
			{
				ID:       "V2",
				Title:    "Invalid password shows inline error",
				Kind:     ScenarioEdgeCase,
				Steps:    []string{"Enter invalid password", "Tap Sign In"},
				Expected: []string{"Inline error message is shown"},
			},
		},
		Notes: []string{"Uses local test account"},
	}
}

func TestPlanValidateNormalizeCloneEqualFormat(t *testing.T) {
	p := samplePlan()
	if err := p.Validate(); err != nil {
		t.Fatalf("samplePlan().Validate() = %v", err)
	}
	cp := p.Clone()
	if !p.Equal(cp) {
		t.Fatal("Clone() not Equal to original")
	}
	cp.Scenarios[0].Steps[0] = "Changed"
	if p.Equal(cp) {
		t.Fatal("Clone() aliased Steps slice")
	}
	var nilPlan *Plan
	if nilPlan.Clone() != nil || !nilPlan.Equal(nil) || nilPlan.Equal(p) {
		t.Fatal("nil Plan Clone/Equal mismatch")
	}
	nilPlan.Normalize()
	cpDiff := p.Clone()
	cpDiff.Scenarios[0].Title = "Other"
	if p.Equal(cpDiff) {
		t.Fatal("Equal matched different scenario title")
	}
	cpPre := p.Clone()
	cpPre.Scenarios[0].Preconditions = nil
	if p.Equal(cpPre) {
		t.Fatal("Equal matched different preconditions")
	}
	cpSum := p.Clone()
	cpSum.Summary = "Different"
	if p.Equal(cpSum) {
		t.Fatal("Equal matched different summary")
	}
	if !ValidMCPServer("maestro") || ValidMCPServer("-bad") {
		t.Fatal("ValidMCPServer mismatch")
	}

	dirty := &Plan{
		Summary: "  Line 1\n\tLine 2\x00 ",
		Scenarios: []Scenario{{
			ID:            " V1 ",
			Title:         " Title\r\nHere ",
			Kind:          " HAPPY_PATH ",
			Preconditions: []string{"  ", " Pre\t1 "},
			Steps:         []string{" Step\n1 "},
			Expected:      []string{" Expect\r1 "},
		}},
		Notes: []string{"", " Note\t1 "},
	}
	dirty.Normalize()
	if err := dirty.Validate(); err != nil {
		t.Fatalf("normalized Validate() = %v", err)
	}
	if dirty.Summary != "Line 1 Line 2" || dirty.Scenarios[0].Kind != ScenarioHappyPath || len(dirty.Notes) != 1 {
		t.Fatalf("Normalize() unexpected result: %+v", dirty)
	}
	text := p.FormatText()
	for _, want := range []string{"V1 [happy_path]: Valid login", "Preconditions:", "1. Enter valid email", "Expect: Home screen", "Notes:"} {
		if !strings.Contains(text, want) {
			t.Errorf("FormatText() missing %q:\n%s", want, text)
		}
	}
}

func TestPlanValidateErrors(t *testing.T) {
	token := "ghp_" + strings.Repeat("a", 36)
	cases := []struct {
		name string
		mod  func(*Plan)
	}{
		{"empty summary", func(p *Plan) { p.Summary = "" }},
		{"summary control", func(p *Plan) { p.Summary = "bad\nline" }},
		{"summary secret", func(p *Plan) { p.Summary = "use " + token }},
		{"too many notes", func(p *Plan) { p.Notes = make([]string, MaxNotes+1) }},
		{"note secret", func(p *Plan) { p.Notes = []string{token} }},
		{"empty note", func(p *Plan) { p.Notes = []string{"  "} }},
		{"no scenarios", func(p *Plan) { p.Scenarios = nil }},
		{"bad id", func(p *Plan) { p.Scenarios[0].ID = "X1" }},
		{"non-sequential id", func(p *Plan) { p.Scenarios = []Scenario{p.Scenarios[0]}; p.Scenarios[0].ID = "V99" }},
		{"out-of-order id", func(p *Plan) { p.Scenarios[0].ID = "V2"; p.Scenarios[1].ID = "V1" }},
		{"dup id", func(p *Plan) { p.Scenarios[1].ID = "V1" }},
		{"empty title", func(p *Plan) { p.Scenarios[0].Title = "" }},
		{"title secret", func(p *Plan) { p.Scenarios[0].Title = token }},
		{"bad kind", func(p *Plan) { p.Scenarios[0].Kind = "unknown" }},
		{"too many preconditions", func(p *Plan) { p.Scenarios[0].Preconditions = make([]string, MaxPreconditions+1) }},
		{"precondition secret", func(p *Plan) { p.Scenarios[0].Preconditions = []string{token} }},
		{"empty precondition", func(p *Plan) { p.Scenarios[0].Preconditions = []string{""} }},
		{"no steps", func(p *Plan) { p.Scenarios[0].Steps = nil }},
		{"step secret", func(p *Plan) { p.Scenarios[0].Steps = []string{token} }},
		{"empty step", func(p *Plan) { p.Scenarios[0].Steps = []string{""} }},
		{"no expected", func(p *Plan) { p.Scenarios[0].Expected = nil }},
		{"expected secret", func(p *Plan) { p.Scenarios[0].Expected = []string{token} }},
		{"empty expected", func(p *Plan) { p.Scenarios[0].Expected = []string{""} }},
		{"oversize formatted under serialized cap", func(p *Plan) {
			p.Scenarios = nil
			for i := 1; i <= MaxScenarios; i++ {
				p.Scenarios = append(p.Scenarios, Scenario{
					ID:       fmt.Sprintf("V%d", i),
					Title:    "Long scenario",
					Kind:     ScenarioHappyPath,
					Steps:    []string{strings.Repeat("s", 160), strings.Repeat("s", 160), strings.Repeat("s", 160)},
					Expected: []string{strings.Repeat("e", 160), strings.Repeat("e", 160), strings.Repeat("e", 160)},
				})
			}
		}},
		{"oversize total", func(p *Plan) {
			p.Scenarios = nil
			for i := 1; i <= MaxScenarios; i++ {
				steps := make([]string, MaxSteps)
				for j := range steps {
					steps[j] = strings.Repeat("x", MaxStepBytes-10)
				}
				p.Scenarios = append(p.Scenarios, Scenario{
					ID:       fmt.Sprintf("V%d", i),
					Title:    "Big scenario",
					Kind:     ScenarioHappyPath,
					Steps:    steps,
					Expected: []string{"ok"},
				})
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := samplePlan()
			tc.mod(p)
			if err := p.Validate(); err == nil {
				t.Fatalf("%s: expected error, got nil", tc.name)
			}
		})
	}
}

func TestGlobalConfigAndLimits(t *testing.T) {
	var def GlobalConfig
	if err := def.Validate(); err != nil {
		t.Fatalf("default GlobalConfig.Validate() = %v", err)
	}
	if def.EffectiveMCPServer() != DefaultMCPServer || def.EffectiveDefaultMode() != ModeGate || def.EffectiveRecordVideo() {
		t.Fatalf("unexpected defaults: %+v", def)
	}
	if def.EffectiveRecordVideoForAttempt(1) || !def.EffectiveRecordVideoForAttempt(2) {
		t.Fatalf("expected failures-only retry video recording when unset")
	}
	tools := def.EffectiveTools("")
	if len(tools) != len(DefaultMaestroTools) || tools[0] != "maestro/list_devices" {
		t.Fatalf("EffectiveTools = %v", tools)
	}
	override := def.EffectiveTools("custom")
	if override[0] != "custom/list_devices" {
		t.Fatalf("EffectiveTools override = %v", override)
	}
	mv, ms, mc, to := def.Limits.EffectiveLimits()
	if mv != DefaultMaxVideoBytes || ms != DefaultMaxScreenshotSize || mc != DefaultMaxScreenshots || to != DefaultTimeout {
		t.Fatalf("EffectiveLimits = %d %d %d %s", mv, ms, mc, to)
	}

	f := false
	tr := true
	if !(GlobalConfig{RecordVideo: &tr}).EffectiveRecordVideoForAttempt(1) {
		t.Fatal("expected explicit RecordVideo=true to record on attempt 1")
	}
	custom := GlobalConfig{
		MCPServer:    "maestro-local",
		AllowedTools: []string{"inspect_screen", "maestro-local/run"},
		RecordVideo:  &f,
		DefaultMode:  ModeAdvisory,
		Limits: Limits{
			MaxVideoBytes:      32 << 20,
			MaxScreenshotBytes: 4 << 20,
			MaxScreenshots:     12,
			DefaultTimeout:     "10m",
		},
	}
	if err := custom.Validate(); err != nil {
		t.Fatalf("custom.Validate() = %v", err)
	}
	if custom.EffectiveRecordVideo() || custom.EffectiveRecordVideoForAttempt(2) || custom.EffectiveDefaultMode() != ModeAdvisory {
		t.Fatal("expected RecordVideo false and advisory mode")
	}
	if got := (GlobalConfig{AllowedTools: []string{"  ", "run"}}).EffectiveTools(""); len(got) != 1 || got[0] != "maestro/run" {
		t.Fatalf("EffectiveTools blank skip = %v", got)
	}
	if got := custom.EffectiveTools(""); len(got) != 2 || got[0] != "maestro-local/inspect_screen" || got[1] != "maestro-local/run" {
		t.Fatalf("custom EffectiveTools = %v", got)
	}
	_, _, _, cto := custom.Limits.EffectiveLimits()
	if cto != 10*time.Minute {
		t.Fatalf("custom timeout = %s", cto)
	}

	bad := GlobalConfig{
		MCPServer:    "-bad",
		AllowedTools: []string{"ok", "ok", "bad/tool/extra"},
		DefaultMode:  "bogus",
		Limits: Limits{
			MaxVideoBytes:      -1,
			MaxScreenshotBytes: 64 << 20,
			MaxScreenshots:     200,
			DefaultTimeout:     "1s",
		},
	}
	if err := bad.Validate(); err == nil {
		t.Fatal("expected invalid GlobalConfig error")
	}
	if err := (GlobalConfig{Limits: Limits{DefaultTimeout: "not-a-duration"}}).Validate(); err == nil {
		t.Fatal("expected invalid duration error")
	}
}

func TestResultValidateAndArtifactPaths(t *testing.T) {
	ok := Result{
		Provider: ProviderMaestro,
		Platform: PlatformIOS,
		Phase:    PhaseVerify,
		Status:   StatusPassedWithDeviation,
		Summary:  "Verified with minor copy difference",
		Criteria: []CriterionVerdict{{
			ID:            "V1",
			Status:        StatusPassedWithDeviation,
			Observed:      "Button reads Continue instead of Next",
			Deviation:     "Label changed from Next to Continue",
			EvidenceFiles: []string{"screenshots/v1.png"},
			ExecutedFlow:  "flows/step-1.yaml",
		}},
		Artifacts: ArtifactManifest{
			Video:       "video.mp4",
			Screenshots: []ScreenshotMeta{{Path: "screenshots/v1.png", CapturedBy: "harness"}},
			Flows:       []string{"flows/step-1.yaml"},
			HarnessLog:  "logs/harness.log",
			StepsLog:    "logs/verify.steps.log",
		},
	}
	if err := ok.Validate(); err != nil {
		t.Fatalf("ok.Validate() = %v", err)
	}

	bad := ok
	bad.Status = "weird"
	bad.Criteria = []CriterionVerdict{
		{ID: "bad", Status: StatusPassedWithDeviation, EvidenceFiles: []string{"../escape.png"}, ExecutedFlow: "/abs.yaml"},
		{ID: "V1", Status: StatusPassed, EvidenceFiles: make([]string, MaxEvidenceFiles+1)},
		{ID: "V1", Status: "nope"},
	}
	bad.Artifacts = ArtifactManifest{
		Video:       "../video.mp4",
		Screenshots: []ScreenshotMeta{{Path: "~/shot.png"}},
		Flows:       []string{"a\\b.yaml"},
		HarnessLog:  "-flag.log",
		StepsLog:    "bad\n.log",
	}
	if err := bad.Validate(); err == nil {
		t.Fatal("expected invalid Result error")
	}
}

func TestValidationErrorsNeverEchoSecrets(t *testing.T) {
	secret := "ghp_" + strings.Repeat("s", 36)
	p := samplePlan()
	p.Scenarios[0].ID = secret
	p.Scenarios[0].Kind = secret
	if err := p.Validate(); err == nil || strings.Contains(err.Error(), secret) {
		t.Fatalf("Plan.Validate leaked secret or succeeded: %v", err)
	}
	g := GlobalConfig{
		MCPServer:    "!" + secret,
		AllowedTools: []string{"bad/" + secret + "/x"},
		DefaultMode:  secret,
		Limits:       Limits{DefaultTimeout: secret},
	}
	if err := g.Validate(); err == nil || strings.Contains(err.Error(), secret) {
		t.Fatalf("GlobalConfig.Validate leaked secret or succeeded: %v", err)
	}
	r := Result{
		Status: secret,
		Criteria: []CriterionVerdict{{
			ID:            secret,
			Status:        secret,
			EvidenceFiles: []string{"../" + secret},
			ExecutedFlow:  "/" + secret,
		}},
		Artifacts: ArtifactManifest{
			Video:       "../" + secret,
			Screenshots: []ScreenshotMeta{{Path: "~/" + secret}},
			Flows:       []string{"a\\" + secret},
			HarnessLog:  "-" + secret,
			StepsLog:    "bad\n" + secret,
		},
	}
	if err := r.Validate(); err == nil || strings.Contains(err.Error(), secret) {
		t.Fatalf("Result.Validate leaked secret or succeeded: %v", err)
	}
	if err := ValidateMaestroYAML("appId: com.example.app\n---\n- runFlow: ../"+secret+"\n", false); err == nil || strings.Contains(err.Error(), secret) {
		t.Fatalf("ValidateMaestroYAML leaked secret or succeeded: %v", err)
	}
}

func TestValidateMaestroYAML(t *testing.T) {
	good := strings.Join([]string{
		"appId: com.example.app",
		"tags: [smoke, auth]",
		"env: { USER: demo }",
		"---",
		"- launchApp",
		"- tapOn: \"Sign In\" # comment",
		"- tapOn: 'It''s OK'",
		"- tapOn: \"Line\\n\\x20\\u0041\\U00000042\"",
		"- inputText: ${EMAIL}",
		"- assertVisible: \"Balance: $10 #ok\"",
		"- takeScreenshot: screenshots/login",
		"- runFlow: { file: sub/checkout.yaml, env: { ITEM: \"Widget: Pro\", QUOTE: 'a''b', ESC: \"a\\\"b\" } }",
		"- runFlow:",
		"    file: sub/confirm.yaml",
		"    env:",
		"      KEY: val",
		"- runFlow:",
		"    sub/inline.yaml",
		"tags2: [[smoke], [auth]]",
		"meta: {}",
		"-",
		"- evalScript: |-",
		"    const x = 1;",
		"",
		"    output.ok = x;",
		"- launchApp",
	}, "\n") + "\n"
	if err := ValidateMaestroYAML(good, false); err != nil {
		t.Fatalf("ValidateMaestroYAML(good) = %v", err)
	}
	withScript := "appId: com.example.app\n---\n- runScript: scripts/seed.js\n"
	if err := ValidateMaestroYAML(withScript, false); err == nil {
		t.Fatal("expected runScript rejection when allowRunScript is false")
	}
	if err := ValidateMaestroYAML(withScript, true); err != nil {
		t.Fatalf("expected runScript allowed when opted in, got %v", err)
	}
	if err := ValidateMaestroYAML("appId: com.example.app\n---\n- runScript: { file: scripts/seed.js }\n", true); err != nil {
		t.Fatalf("expected flow-mapping runScript allowed when opted in, got %v", err)
	}
	for _, bad := range []string{
		"",
		strings.Repeat("a", MaxMaestroYAMLBytes+1),
		"appId: com.example.app\n---\n- runFlow: ../outside.yaml\n",
		"appId: com.example.app\n---\n- takeScreenshot: /tmp/escape\n",
		"appId: com.example.app\n---\n- runFlow:\n    file: ~/secret.yaml\n",
		// Quoted, escaped, and flow-collection bypass forms.
		"appId: com.example.app\n---\n- \"runScript\": scripts/seed.js\n",
		"appId: com.example.app\n---\n- 'runScript': scripts/seed.js\n",
		"appId: com.example.app\n---\n- \"\\u0072unScript\": scripts/seed.js\n",
		"appId: com.example.app\n---\n- {runScript: scripts/seed.js}\n",
		"appId: com.example.app\n---\n- [\"runScript\"]\n",
		"appId: com.example.app\n---\nonFlowStart: [{runScript: scripts/seed.js}]\n",
		"appId: com.example.app\n---\n- runFlow: {file: ../outside.yaml}\n",
		"appId: com.example.app\n---\n- runFlow: {file: \"..\\u002foutside.yaml\"}\n",
		"appId: com.example.app\n---\n- {runFlow: {file: ../outside.yaml}}\n",
		"appId: com.example.app\n---\n- takeScreenshot: {path: ../escape.png}\n",
		"appId: com.example.app\n---\n- runFlow:\n    file:\n      ../outside.yaml\n",
		"appId: com.example.app\n---\n- runFlow: |\n    ../outside.yaml\n",
		"appId: com.example.app\n---\n- runFlow: {\n    file: sub.yaml\n  }\n",
		"appId: com.example.app\n---\n- &a runFlow: sub.yaml\n",
		"appId: com.example.app\n---\n- !!str runFlow: sub.yaml\n",
		"appId: com.example.app\n---\n? runScript\n: scripts/seed.js\n",
		"appId: com.example.app\n---\n- runFlow: file:///etc/passwd\n",
		"appId: com.example.app\n---\n- tapOn: \"unterminated\n",
		"appId: com.example.app\n---\n- tapOn: \"bad\\qescape\"\n",
		"appId: com.example.app\n---\n- tapOn: \"\\x1\"\n",
		"appId: com.example.app\n---\n- tapOn: \"\\xZZ\"\n",
		"appId: com.example.app\n---\n- tapOn: \"a\" trailing\n",
		"appId: com.example.app\n---\n- \"tapOn\" trailing\n",
		"appId: com.example.app\n---\n- tapOn: {a: 1}\n- [1, 2\n",
		"appId: com.example.app\n---\n- tapOn: [1, , 2]\n",
		"appId: com.example.app\n---\n- tapOn: {a: 1}}\n",
		"appId: com.example.app\n---\n- tapOn: [1]]\n",
		"appId: com.example.app\n---\n- tapOn: [1, {a: 2]\n",
		"appId: com.example.app\n---\n- tapOn: {a: [1}\n",
		"appId: com.example.app\n---\n- runFlow: [sub.yaml]\n",
		"appId: com.example.app\n---\n- runFlow:\n    file: {a: b}\n",
		"appId: com.example.app\n---\n- runFlow:\n    file:\n      nested: ../outside.yaml\n",
		"appId: com.example.app\n---\n- runFlow:\n    {file: ../outside.yaml}\n",
		"appId: com.example.app\n---\n- runFlow: {file:../outside.yaml}\n",
		"appId: com.example.app\n---\n%YAML 1.2\n",
		"appId: com.example.app\n---\n- tapOn: \x01bad\n",
		"appId: com.example.app\n---\n- \"runScript\"\n",
		"appId: com.example.app\n---\n- tapOn: }bad\n",
		"appId: com.example.app\n---\n- tapOn: |bad\n- runFlow: |\n",
		"appId: com.example.app\n---\n- takeScreenshot:\n    path: |\n      ../x\n",
		"appId: com.example.app\n---\n- runFlow: {file: |\n",
		"appId: com.example.app\n---\n- [{a: &x 1}]\n",
		"appId: com.example.app\n---\n- tapOn: [\"ok\", \"bad\\q\"]\n",
		"appId: com.example.app\n---\n- tapOn: \"ok\" \t\n- runFlow: \"\\u002e\\u002e/x\"\n",
	} {
		if err := ValidateMaestroYAML(bad, false); err == nil {
			t.Errorf("expected error for YAML %q", bad)
		}
	}
	for _, badOptIn := range []string{
		"appId: com.example.app\n---\n- runScript: ../evil.js\n",
		"appId: com.example.app\n---\n- \"runScript\": {file: ../evil.js}\n",
		"appId: com.example.app\n---\n- runScript:\n    file: /etc/passwd\n",
	} {
		if err := ValidateMaestroYAML(badOptIn, true); err == nil {
			t.Errorf("expected traversal rejection even when allowRunScript is true for %q", badOptIn)
		}
	}
}
