package planner

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/agy"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/uiverify"
)

func TestAgyPlannerVerificationPlanRequiredWhenEnabled(t *testing.T) {
	remote, _ := makeRemoteRepo(t)
	root := t.TempDir()
	ly, err := layout.New(filepath.Join(root, "work"), filepath.Join(root, "state"))
	if err != nil {
		t.Fatal(err)
	}
	var sawPrompt, sawSchema string

	newPlanner := func(reply string, uiEnabled bool) *Agy {
		var uv *repoconfig.UIVerifyConfig
		if uiEnabled {
			uv = &repoconfig.UIVerifyConfig{
				Provider: uiverify.ProviderMaestro,
				Platform: uiverify.PlatformIOS,
				AppID:    "com.example.app",
			}
		}
		return &Agy{
			Layout: ly,
			Repos: func(name string) (repoconfig.Config, error) {
				return repoconfig.Config{
					Name:       name,
					CloneURL:   "file://" + remote,
					BaseBranch: "main",
					UIVerify:   uv,
				}, nil
			},
			Run: func(_ context.Context, _, prompt, _, schemaPath string, _ time.Duration, _ bool) (agy.Run, error) {
				sawPrompt = prompt
				b, _ := os.ReadFile(schemaPath)
				sawSchema = string(b)
				return agy.Run{
					Envelope: agy.Envelope{
						Status:           "SUCCESS",
						StructuredOutput: json.RawMessage(reply),
						Usage:            &agy.Usage{InputTokens: 10, OutputTokens: 5, TotalTokens: 15},
					},
				}, nil
			},
		}
	}

	validReply := `{"plan":"Update login screen.","questions":[],"verification_plan":{"summary":"Verify login.","scenarios":[{"id":"V1","title":"Sign in","kind":"happy_path","steps":["Tap Sign In"],"expected":["Home visible"]}]}}`
	in := Input{
		ID:        "APP-1",
		Key:       "APP-1",
		Title:     "Fix login",
		Repo:      "app",
		Kind:      "bugfix",
		Risk:      "medium",
		PriorPlan: "Old draft",
		PriorVerificationPlan: &uiverify.Plan{
			Summary: "Old verify",
			Scenarios: []uiverify.Scenario{{
				ID:       "V1",
				Title:    "Old check",
				Kind:     uiverify.ScenarioHappyPath,
				Steps:    []string{"Open app"},
				Expected: []string{"Loaded"},
			}},
		},
	}

	res, _, err := newPlanner(validReply, true).TargetPlanStage(context.Background(), in)
	if err != nil {
		t.Fatalf("TargetPlanStage = %v", err)
	}
	if res.VerificationPlan == nil || len(res.VerificationPlan.Scenarios) != 1 || res.VerificationPlan.Scenarios[0].ID != "V1" {
		t.Fatalf("VerificationPlan = %+v", res.VerificationPlan)
	}
	if !strings.Contains(sawSchema, `"verification_plan"`) {
		t.Fatalf("expected verification_plan in schema:\n%s", sawSchema)
	}
	if !strings.Contains(sawPrompt, "UI verification enabled (maestro on ios)") || !strings.Contains(sawPrompt, "PRIOR-VERIFICATION-") {
		t.Fatalf("expected verification instructions and PRIOR-VERIFICATION fence in prompt:\n%s", sawPrompt)
	}

	// Missing verification_plan when enabled must fail.
	missingReply := `{"plan":"Update login screen.","questions":[]}`
	if _, _, err := newPlanner(missingReply, true).TargetPlanStage(context.Background(), in); err == nil {
		t.Fatal("expected error when verification_plan missing on ui_verify repo")
	}

	// TriageStage uses triage schema and does not require verification_plan even when ui_verify is enabled.
	triageReply := `{"workable":true,"kind":"bugfix","risk":"medium","reason":"clear"}`
	tr, _, err := newPlanner(triageReply, true).TriageStage(context.Background(), in)
	if err != nil || !tr.Workable || tr.Kind != "bugfix" {
		t.Fatalf("TriageStage = %+v, %v", tr, err)
	}
	if strings.Contains(sawSchema, `"verification_plan"`) {
		t.Fatal("did not expect verification_plan in triage schema")
	}

	// Disabled repo keeps legacy schema and nil VerificationPlan.
	resOff, _, err := newPlanner(missingReply, false).TargetPlanStage(context.Background(), in)
	if err != nil || resOff.VerificationPlan != nil {
		t.Fatalf("disabled TargetPlanStage = %+v, %v", resOff, err)
	}
	if strings.Contains(sawSchema, `"verification_plan"`) {
		t.Fatal("did not expect verification_plan in schema when ui_verify is off")
	}

	// Malformed JSON and invalid verification_plan payload fail parseVerificationPlan.
	if _, err := parseVerificationPlan("not json", true); err == nil {
		t.Fatal("parseVerificationPlan accepted malformed JSON")
	}
	if _, err := parseVerificationPlan(`{"verification_plan":{"summary":"","scenarios":[]}}`, true); err == nil {
		t.Fatal("parseVerificationPlan accepted invalid verification_plan")
	}
}

func TestAgyPlannerTriageReproAndBugReproPlanContext(t *testing.T) {
	remote, _ := makeRemoteRepo(t)
	root := t.TempDir()
	ly, err := layout.New(filepath.Join(root, "work"), filepath.Join(root, "state"))
	if err != nil {
		t.Fatal(err)
	}
	reproDir := t.TempDir()
	png := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 1, 2, 3, 4}
	jpg := []byte{0xff, 0xd8, 0xff, 0xe0, 1, 2}
	if err := os.WriteFile(filepath.Join(reproDir, "bug.png"), png, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(reproDir, "bug.jpg"), jpg, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(reproDir, "bad.txt"), []byte("not image"), 0o600); err != nil {
		t.Fatal(err)
	}

	var sawPrompt, sawSchema string
	newPlanner := func(reply string, reproEnabled bool) *Agy {
		return &Agy{
			Layout: ly,
			Repos: func(name string) (repoconfig.Config, error) {
				return repoconfig.Config{
					Name:       name,
					CloneURL:   "file://" + remote,
					BaseBranch: "main",
					UIVerify: &repoconfig.UIVerifyConfig{
						Provider:      uiverify.ProviderMaestro,
						Platform:      uiverify.PlatformIOS,
						AppID:         "com.example.app",
						ReproduceBugs: reproEnabled,
					},
				}, nil
			},
			Run: func(_ context.Context, _, prompt, _, schemaPath string, _ time.Duration, _ bool) (agy.Run, error) {
				sawPrompt = prompt
				b, _ := os.ReadFile(schemaPath)
				sawSchema = string(b)
				return agy.Run{
					Envelope: agy.Envelope{
						Status:           "SUCCESS",
						StructuredOutput: json.RawMessage(reply),
					},
				}, nil
			},
		}
	}

	triageReply := `{"workable":true,"kind":"bugfix","risk":"medium","reason":"UI bug","needs_ui_repro":true,"repro_hypothesis":{"suspected_path":"Login","steps":["Open login","Tap Sign In"],"expected":"Error shown","observed":"Freezes"}}`
	in := Input{ID: "APP-2", Key: "APP-2", Title: "Login freezes", Repo: "app"}
	tr, _, err := newPlanner(triageReply, true).TriageStage(context.Background(), in)
	if err != nil || !tr.NeedsUIRepro || tr.ReproHypothesis == nil || tr.ReproHypothesis.SuspectedPath != "Login" {
		t.Fatalf("TriageStage(repro on) = %+v, %v", tr, err)
	}
	if !strings.Contains(sawSchema, `"needs_ui_repro"`) || !strings.Contains(sawPrompt, "Pre-planning UI bug reproduction is enabled") {
		t.Fatalf("expected repro schema & instructions:\nschema=%s\nprompt=%s", sawSchema, sawPrompt)
	}

	// Disabled reproduce_bugs ignores needs_ui_repro cleanly.
	trOff, _, err := newPlanner(triageReply, false).TriageStage(context.Background(), in)
	if err != nil || trOff.NeedsUIRepro || trOff.ReproHypothesis != nil {
		t.Fatalf("TriageStage(repro off) = %+v, %v", trOff, err)
	}

	// TargetPlanStage stages 0400 repro screenshots and fences BUG-REPRO in prompt.
	planReply := `{"plan":"Fix blank password guard.","questions":[],"verification_plan":{"summary":"Verify login.","scenarios":[{"id":"V1","title":"Blank password","kind":"bug_repro","steps":["Tap Sign In"],"expected":["Inline error"]}]}}`
	planIn := Input{
		ID:               "APP-2",
		Key:              "APP-2",
		Title:            "Login freezes",
		Repo:             "app",
		Kind:             "bugfix",
		Risk:             "medium",
		ReproBaseSHA:     "0123456789abcdef",
		ReproSummary:     "Reproduced freeze on main.",
		ReproObserved:    "Spinner stayed stuck.",
		ReproFlow:        "appId: com.example.app\n---\n- launchApp\n",
		ReproDir:         reproDir,
		ReproScreenshots: []string{"bug.png", "bug.jpg", "../escape.png", "bad.txt", "missing.png"},
	}
	res, _, err := newPlanner(planReply, true).TargetPlanStage(context.Background(), planIn)
	if err != nil || res.Plan == "" {
		t.Fatalf("TargetPlanStage with BUG-REPRO = %+v, %v", res, err)
	}
	for _, want := range []string{"BUG-REPRO-", "Reproduced freeze on main.", "Spinner stayed stuck.", "appId: com.example.app", "repro-01-bug.png", "repro-02-bug.jpg"} {
		if !strings.Contains(sawPrompt, want) {
			t.Errorf("plan prompt missing %q:\n%s", want, sawPrompt)
		}
	}

	// Secret scrubbing in formatBugReproForPlan.
	scrubbed := formatBugReproForPlan(Input{
		ReproSummary:  "token ghp_123456789012345678901234567890123456",
		ReproObserved: "token ghp_123456789012345678901234567890123456",
		ReproFlow:     "token ghp_123456789012345678901234567890123456",
	})
	if strings.Contains(scrubbed, "ghp_123456") || !strings.Contains(scrubbed, "withheld") {
		t.Fatalf("formatBugReproForPlan leaked secret:\n%s", scrubbed)
	}
	if dir, shots := stagePlanReproScreenshots(t.TempDir(), []string{"missing.png"}); dir != "" || len(shots) != 0 {
		t.Fatalf("expected empty stage on missing files, got %q %v", dir, shots)
	}
	if dir, shots := stagePlanReproScreenshots(filepath.Join(t.TempDir(), "no-such-dir"), []string{"a.png"}); dir != "" || len(shots) != 0 {
		t.Fatalf("expected empty stage on missing root, got %q %v", dir, shots)
	}
	badMagicDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(badMagicDir, "fake.png"), []byte("not-a-png"), 0o600); err != nil {
		t.Fatal(err)
	}
	if dir, shots := stagePlanReproScreenshots(badMagicDir, []string{"fake.png"}); dir != "" || len(shots) != 0 {
		t.Fatalf("expected empty stage on bad magic, got %q %v", dir, shots)
	}
	capDir := t.TempDir()
	capPNG := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0, 0, 0}
	var many []string
	for i := range uiverify.MaxReproScreenshots + 2 {
		name := "shot-" + string(rune('a'+i)) + ".png"
		if err := os.WriteFile(filepath.Join(capDir, name), capPNG, 0o600); err != nil {
			t.Fatal(err)
		}
		many = append(many, name)
	}
	stageCapDir, stagedCap := stagePlanReproScreenshots(capDir, many)
	if stageCapDir != "" {
		defer os.RemoveAll(stageCapDir)
	}
	if len(stagedCap) != uiverify.MaxReproScreenshots {
		t.Fatalf("stagedCap = %d, want %d", len(stagedCap), uiverify.MaxReproScreenshots)
	}
	if hasImageMagic([]byte("abc"), ".gif") {
		t.Fatal("hasImageMagic accepted .gif")
	}
}
