package page

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
)

func TestAPISetupReviewProviderAndReviewModel(t *testing.T) {
	t.Parallel()
	f := newFixture()
	sf := &setupFake{
		state: SetupState{
			Repos: []RepoState{
				{
					Name:                  "api",
					ReviewProvider:        "agy",
					CodeRabbitPROff:       true,
					CodeRabbitMinSeverity: "major",
				},
				{
					Name:          "legacy-off",
					CodeRabbitOff: true,
				},
				{
					Name:              "standard-cr",
					ReviewProvider:    "coderabbit",
					CodeRabbitDeepOff: true,
				},
				{
					Name: "default-cr",
				},
			},
			Agent: AgentModelState{
				Default:       "gemini-4-neon-high",
				Review:        "gemini-4-neon-medium",
				BuiltinReview: "gemini-4-neon-high",
			},
		},
	}
	f.withSetup(sf, true)

	// Verify RepoState view helpers across every review provider state.
	for _, tc := range []struct {
		r        RepoState
		provider string
		label    string
		cls      string
		crLabel  string
		crClass  string
		other    bool
	}{
		{RepoState{}, "coderabbit", "Review: CodeRabbit", "ok", "CodeRabbit: Deep", "ok", false},
		{RepoState{ReviewProvider: "coderabbit", CodeRabbitDeepOff: true}, "coderabbit", "Review: CodeRabbit", "warn", "CodeRabbit: Standard", "warn", true},
		{RepoState{ReviewProvider: "agy"}, "agy", "Review: AGY", "brand", "Review: Adversarial AGY", "brand", true},
		{RepoState{ReviewProvider: "off"}, "off", "Review: Off (drafts)", "warn", "CodeRabbit: Off (drafts)", "warn", true},
		{RepoState{ReviewProvider: "off", CodeRabbitVerify: true}, "off", "Review: Off (drafts)", "warn", "CodeRabbit: Off (drafts)", "warn", true},
		{RepoState{CodeRabbitOff: true}, "off", "Review: Off (drafts)", "warn", "CodeRabbit: Off (drafts)", "warn", true},
		{RepoState{CodeRabbitOff: true, CodeRabbitVerify: true}, "off", "Review: Off (drafts)", "warn", "CodeRabbit: Verify only (drafts)", "warn", true},
		{RepoState{CodeRabbitPROff: true}, "coderabbit", "Review: CodeRabbit", "ok", "CodeRabbit: Deep", "ok", true},
		{RepoState{CodeRabbitMinSeverity: "major"}, "coderabbit", "Review: CodeRabbit", "ok", "CodeRabbit: Deep", "ok", true},
	} {
		if got := tc.r.EffectiveReviewProvider(); got != tc.provider {
			t.Errorf("%+v EffectiveReviewProvider() = %q, want %q", tc.r, got, tc.provider)
		}
		if got := tc.r.ReviewLabel(); got != tc.label {
			t.Errorf("%+v ReviewLabel() = %q, want %q", tc.r, got, tc.label)
		}
		if got := tc.r.ReviewClass(); got != tc.cls {
			t.Errorf("%+v ReviewClass() = %q, want %q", tc.r, got, tc.cls)
		}
		if got := tc.r.CodeRabbitLabel(); got != tc.crLabel {
			t.Errorf("%+v CodeRabbitLabel() = %q, want %q", tc.r, got, tc.crLabel)
		}
		if got := tc.r.CodeRabbitClass(); got != tc.crClass {
			t.Errorf("%+v CodeRabbitClass() = %q, want %q", tc.r, got, tc.crClass)
		}
		if got := tc.r.OtherSetUp(); got != tc.other {
			t.Errorf("%+v OtherSetUp() = %v, want %v", tc.r, got, tc.other)
		}
	}

	// GET /api/setup exposes reviewProvider, codeRabbitPrOff, codeRabbitMinSeverity, reviewLabel, reviewClass, and agent.review/builtinReview.
	wGet := f.get(t, "/"+testKey+"/api/setup")
	if wGet.Code != http.StatusOK {
		t.Fatalf("GET setup = %d: %s", wGet.Code, wGet.Body.String())
	}
	var got apiSetupResponse
	if err := json.Unmarshal(wGet.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal setup: %v", err)
	}
	if got.Agent.Review != "gemini-4-neon-medium" || got.Agent.BuiltinReview != "gemini-4-neon-high" {
		t.Fatalf("Agent = %+v, want review + builtinReview", got.Agent)
	}
	if len(got.Repos) != 4 || got.Repos[0].ReviewProvider != "agy" || !got.Repos[0].CodeRabbitPROff || got.Repos[0].CodeRabbitMinSeverity != "major" || got.Repos[0].ReviewLabel != "Review: AGY" {
		t.Fatalf("Repos[0] = %+v", got.Repos[0])
	}

	// Nil callbacks return 404 Not Found.
	f.page.Setup.ReviewProvider = nil
	f.page.Setup.CodeRabbitPR = nil
	f.page.Setup.CodeRabbitMinSeverity = nil
	if w := f.apiPost(t, "/"+testKey+"/api/setup/review-provider", map[string]any{"repo": "api", "provider": "agy"}, nil); w.Code != http.StatusNotFound {
		t.Fatalf("nil ReviewProvider = %d; want 404", w.Code)
	}
	if w := f.apiPost(t, "/"+testKey+"/api/setup/coderabbit-pr", map[string]any{"repo": "api", "on": false}, nil); w.Code != http.StatusNotFound {
		t.Fatalf("nil CodeRabbitPR = %d; want 404", w.Code)
	}
	if w := f.apiPost(t, "/"+testKey+"/api/setup/coderabbit-min-severity", map[string]any{"repo": "api", "severity": "major"}, nil); w.Code != http.StatusNotFound {
		t.Fatalf("nil CodeRabbitMinSeverity = %d; want 404", w.Code)
	}

	// Bad JSON returns 400.
	if w := f.apiPost(t, "/"+testKey+"/api/setup/review-provider", "{", nil); w.Code != http.StatusBadRequest {
		t.Fatalf("bad review-provider json = %d; want 400", w.Code)
	}
	if w := f.apiPost(t, "/"+testKey+"/api/setup/coderabbit-min-severity", "{", nil); w.Code != http.StatusBadRequest {
		t.Fatalf("bad coderabbit-min-severity json = %d; want 400", w.Code)
	}

	// Wire callbacks and verify happy paths.
	var gotProviderRepo, gotProvider string
	var gotPRRepo string
	var gotPROn bool
	var gotSevRepo, gotSev string
	f.page.Setup.ReviewProvider = func(repo, provider string) (string, error) {
		gotProviderRepo, gotProvider = repo, provider
		return "Updated review provider.", nil
	}
	f.page.Setup.CodeRabbitPR = func(repo string, on bool) (string, error) {
		gotPRRepo, gotPROn = repo, on
		return "Updated PR review.", nil
	}
	f.page.Setup.CodeRabbitMinSeverity = func(repo, severity string) (string, error) {
		gotSevRepo, gotSev = repo, severity
		return "Updated min severity.", nil
	}

	if w := f.apiPost(t, "/"+testKey+"/api/setup/review-provider", map[string]any{"repo": " api ", "provider": " agy "}, nil); w.Code != http.StatusOK {
		t.Fatalf("POST review-provider = %d: %s", w.Code, w.Body.String())
	}
	if gotProviderRepo != "api" || gotProvider != "agy" {
		t.Fatalf("ReviewProvider got (%q, %q)", gotProviderRepo, gotProvider)
	}
	if w := f.apiPost(t, "/"+testKey+"/api/setup/coderabbit-pr", map[string]any{"repo": "api", "on": false}, nil); w.Code != http.StatusOK {
		t.Fatalf("POST coderabbit-pr = %d: %s", w.Code, w.Body.String())
	}
	if gotPRRepo != "api" || gotPROn {
		t.Fatalf("CodeRabbitPR got (%q, %v)", gotPRRepo, gotPROn)
	}
	if w := f.apiPost(t, "/"+testKey+"/api/setup/coderabbit-min-severity", map[string]any{"repo": "api", "severity": "major"}, nil); w.Code != http.StatusOK {
		t.Fatalf("POST coderabbit-min-severity = %d: %s", w.Code, w.Body.String())
	}
	if gotSevRepo != "api" || gotSev != "major" {
		t.Fatalf("CodeRabbitMinSeverity got (%q, %q)", gotSevRepo, gotSev)
	}

	wM := f.apiPost(t, "/"+testKey+"/api/setup/agent-model", map[string]any{
		"default": "gemini-4",
		"review":  "gemini-4-neon-high",
	}, nil)
	if wM.Code != http.StatusOK || len(sf.agents) != 1 || sf.agents[0].Review != "gemini-4-neon-high" {
		t.Fatalf("POST agent-model = %d agents=%+v", wM.Code, sf.agents)
	}
}

func TestWorkflowWorkerAdversarialAgyCaptions(t *testing.T) {
	t.Parallel()
	row := Row{}
	row.Reason = "every check passed and the post-fix adversarial agy audit was clean"
	if got := doneReviewCaption(row, store.Run{}, true, nil); got != "fixed" {
		t.Fatalf("doneReviewCaption(pruned agy post-fix) = %q, want fixed", got)
	}
	left := &RunLeft{
		Reason: "every check passed and the post-fix adversarial agy audit was clean",
		Rounds: []RoundSummary{{N: 1, Verdict: "1 blocking findings"}, {N: 2, Verdict: "clean"}},
	}
	if got := doneReviewCaption(Row{}, store.Run{}, true, left); got != "fixed" {
		t.Fatalf("doneReviewCaption(left agy post-fix) = %q, want fixed", got)
	}
	holdRow := Row{}
	holdRow.Reason = "every check passed, but the post-fix adversarial agy audit still found 1 blocking issue(s)"
	if !stoppedAtWorkerReview(holdRow, nil) {
		t.Fatal("stoppedAtWorkerReview(post-fix agy hold) = false, want true")
	}
}
