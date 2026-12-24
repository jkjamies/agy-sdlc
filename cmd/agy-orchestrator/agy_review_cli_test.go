package main

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/doctor"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
)

func TestModelReviewAndRepoReviewProviderCLIAndDoctor(t *testing.T) {
	e, _ := setupEnv(t, "")
	flags := cliFlags(e)

	// 1. model set --review sets and describes agent_model.review.
	if code, err := modelCmd(append([]string{"set", "--review", "gemini-4-neon-medium"}, flags...)); code != 0 || err != nil {
		t.Fatalf("model set --review = %d, %v", code, err)
	}
	m, ok := agentModelIn(t, e.orchPath)
	if !ok || m.Review != "gemini-4-neon-medium" {
		t.Fatalf("AgentModel = %+v (ok=%v), want Review=gemini-4-neon-medium", m, ok)
	}
	if desc := describeAgentModel(m); !strings.Contains(desc, "Adversarial review uses gemini-4-neon-medium.") {
		t.Fatalf("describeAgentModel = %q, missing review model", desc)
	}

	// 2. repo set --review-provider agy|off|coderabbit and mutual exclusion with --coderabbit.
	if code, err := repoCmd(append([]string{"set", "demo", "--review-provider", "agy"}, flags...)); code != 0 || err != nil {
		t.Fatalf("repo set --review-provider agy = %d, %v", code, err)
	}
	c, err := loadConfig(e.orchPath)
	if err != nil {
		t.Fatalf("loadConfig = %v", err)
	}
	if len(c.GitHub) == 0 || c.GitHub[0].ReviewProvider != repoconfig.ReviewProviderAgy || c.GitHub[0].CodeRabbitOff {
		t.Fatalf("github[0] after agy = %+v", c.GitHub)
	}

	if code, err := repoCmd(append([]string{"set", "demo", "--review-provider", "off"}, flags...)); code != 0 || err != nil {
		t.Fatalf("repo set --review-provider off = %d, %v", code, err)
	}
	c, _ = loadConfig(e.orchPath)
	if c.GitHub[0].ReviewProvider != repoconfig.ReviewProviderOff || c.GitHub[0].CodeRabbitOff {
		t.Fatalf("github[0] after off = %+v", c.GitHub[0])
	}

	if code, err := repoCmd(append([]string{"set", "demo", "--review-provider", "coderabbit"}, flags...)); code != 0 || err != nil {
		t.Fatalf("repo set --review-provider coderabbit = %d, %v", code, err)
	}
	c, _ = loadConfig(e.orchPath)
	if c.GitHub[0].ReviewProvider != "" || c.GitHub[0].CodeRabbitOff {
		t.Fatalf("github[0] after coderabbit = %+v, want default cleared", c.GitHub[0])
	}

	if code, err := repoCmd(append([]string{"set", "demo", "--review-provider", "agy", "--coderabbit=false"}, flags...)); code == 0 || err == nil || !strings.Contains(err.Error(), "say two things") {
		t.Fatalf("mutually exclusive flags = %d, %v; want say two things error", code, err)
	}
	if code, err := repoCmd(append([]string{"set", "demo", "--review-provider", "bogus"}, flags...)); code == 0 || err == nil {
		t.Fatalf("invalid review-provider succeeded: %d, %v", code, err)
	}

	// 3. doctor does not require CodeRabbit CLI when every repo uses review_provider "agy".
	b, _ := json.Marshal(map[string]any{
		"github": []map[string]any{{
			"repo":            "agy-only",
			"clone_url":       "https://github.com/o/r.git",
			"base_branch":     "main",
			"review_provider": "agy",
			"checks":          []map[string]any{{"name": "t", "command": []string{"/bin/true"}}},
		}},
	})
	if err := os.WriteFile(e.orchPath, b, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", t.TempDir())
	res := e.codeRabbitChecks(t.Context())
	if len(res) != 1 || res[0].Status != doctor.OK {
		t.Fatalf("codeRabbitChecks(agy-only) = %+v, want OK without coderabbit CLI", res)
	}
}
