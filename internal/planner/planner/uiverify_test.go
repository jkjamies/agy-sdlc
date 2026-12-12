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

	// Combined triage+plan parses verification_plan when workable and ignores it when unworkable.
	combReply := `{"workable":true,"kind":"bugfix","risk":"medium","reason":"clear","plan":"Fix it.","questions":[],"verification_plan":{"summary":"Verify fix.","scenarios":[{"id":"V1","title":"Repro fixed","kind":"bug_repro","steps":["Tap save"],"expected":["Saved"]}]}}`
	comb, _, err := newPlanner(combReply, true).TriageAndPlanStage(context.Background(), in)
	if err != nil || comb.VerificationPlan == nil || comb.VerificationPlan.Scenarios[0].Kind != uiverify.ScenarioBugRepro {
		t.Fatalf("TriageAndPlanStage = %+v, %v", comb, err)
	}
	unworkable := `{"workable":false,"kind":"other","risk":"low","reason":"ops","plan":"","questions":[]}`
	combUnwork, _, err := newPlanner(unworkable, true).TriageAndPlanStage(context.Background(), in)
	if err != nil || combUnwork.Triage.Workable || combUnwork.VerificationPlan != nil {
		t.Fatalf("unworkable TriageAndPlanStage = %+v, %v", combUnwork, err)
	}

	// Disabled repo keeps legacy schema and nil VerificationPlan.
	resOff, _, err := newPlanner(missingReply, false).TargetPlanStage(context.Background(), in)
	if err != nil || resOff.VerificationPlan != nil {
		t.Fatalf("disabled TargetPlanStage = %+v, %v", resOff, err)
	}
	if strings.Contains(sawSchema, `"verification_plan"`) {
		t.Fatal("did not expect verification_plan in schema when ui_verify is off")
	}
}
