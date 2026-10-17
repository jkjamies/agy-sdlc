package repoconfig

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestLoadsShippedConfigs(t *testing.T) {
	c, err := Load("../../config/repos", "kodalitywasm")
	if err != nil {
		t.Fatal(err)
	}
	if got := c.AgentChecks(); !reflect.DeepEqual(got, []string{"npm run okf"}) {
		t.Fatalf("AgentChecks() = %v", got)
	}
	if !c.Blocking("MAJOR") || c.Blocking("minor") {
		t.Fatal("severity matching should be case-insensitive and limited to the configured set")
	}
}

func TestTheBudgetComesFromTheConfig(t *testing.T) {
	c, err := Load("../../config/repos", "kodalitywasm")
	if err != nil {
		t.Fatal(err)
	}
	if c.Budget.Tokens() != 2_000_000 || c.Budget.Reviews() != 3 || c.Budget.FixRounds() != 2 || c.Budget.Duration() != 2*time.Hour {
		t.Fatalf("budget = %+v", c.Budget)
	}
	base := Config{CloneURL: "git@github.com:o/r.git", BaseBranch: "main", Checks: []Check{{Name: "t", Command: Command{"true"}}},
		BlockingSeverities: []string{"major"}}
	for name, b := range map[string]string{
		"tokens out of range":  `{"max_tokens": 5}`,
		"reviews out of range": `{"max_reviews": 9}`,
		"a model in it":        `{"model": "x"}`,
	} {
		c := base
		if err := json.Unmarshal([]byte(b), &c.Budget); err != nil {
			t.Fatal(err)
		}
		if err := c.Validate(); err == nil {
			t.Errorf("%s: budget %s accepted", name, b)
		}
	}
	if err := base.Validate(); err != nil {
		t.Fatalf("a config without a budget takes the defaults: %v", err)
	}
}

func TestTheSpendCap(t *testing.T) {
	var s Spend
	if s.Tokens() != 10_000_000 || s.Reviews() != 15 || s.Validate() != nil {
		t.Fatalf("an empty spend cap = %d tokens, %d reviews, %v", s.Tokens(), s.Reviews(), s.Validate())
	}
	for _, c := range []struct {
		s  Spend
		ok bool
	}{
		{Spend{MaxTokens: 10_000}, true},
		{Spend{MaxTokens: 9_999}, false},
		{Spend{MaxTokens: 200_000_001}, false},
		{Spend{MaxReviews: 60}, true},
		{Spend{MaxReviews: 61}, false},
		{Spend{MaxReviews: -1}, false},
	} {
		if err := c.s.Validate(); (err == nil) != c.ok {
			t.Errorf("Validate(%+v) = %v, want ok %v", c.s, err, c.ok)
		}
	}
	base := Config{CloneURL: "git@github.com:o/r.git", BaseBranch: "main", Checks: []Check{{Name: "t", Command: Command{"true"}}},
		BlockingSeverities: []string{"major"}, Spend: Spend{MaxReviews: 99}}
	if err := base.Validate(); err == nil {
		t.Fatal("a config with an out-of-range spend cap was accepted")
	}
	// A cap below one run's budget couldn't stop anything in time.
	base.Spend = Spend{MaxTokens: 1_000_000}
	if err := base.Validate(); err == nil || !strings.Contains(err.Error(), "at least one run's budget") {
		t.Fatalf("Validate() = %v; a spend cap below the run budget must be refused", err)
	}
}

func TestAMisspelledKeyIsRefused(t *testing.T) {
	shipped, err := os.ReadFile("../../config/repos/kodalitywasm.json")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	typo := strings.Replace(string(shipped), `"max_tokens"`, `"max_token"`, 1)
	if typo == string(shipped) {
		t.Fatal("the shipped config has no max_tokens to misspell")
	}
	if err := os.WriteFile(filepath.Join(dir, "kodalitywasm.json"), []byte(typo), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(dir, "kodalitywasm"); err == nil || !strings.Contains(err.Error(), "max_token") {
		t.Fatalf("Load() = %v; a misspelled key must not fall back to the default unnoticed", err)
	}
}

func TestProtected(t *testing.T) {
	c := Config{ProtectedPaths: []string{".github/", "**/CODEOWNERS", ".coderabbit.yaml", ".claude/hooks/"}}
	got := c.Protected([]string{
		".github/workflows/check.yml", // under a protected directory
		"docs/CODEOWNERS",             // basename anywhere
		"CODEOWNERS",
		".coderabbit.yaml", // exact file
		"./.claude/hooks/session-start.sh",
		"src/github/x.ts",           // not .github/
		".coderabbit.yaml.bak",      // not the exact file
		"src/styles/global.css",     // ordinary file
		".claude/skills/a/SKILL.md", // .claude/ itself is not protected
	})
	want := []string{".github/workflows/check.yml", "docs/CODEOWNERS", "CODEOWNERS", ".coderabbit.yaml", ".claude/hooks/session-start.sh"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Protected() = %v, want %v", got, want)
	}
}

func TestProtectedIgnoresCase(t *testing.T) {
	// macOS file systems are usually case-insensitive, so to anything that
	// opens them there, these are the protected files.
	c := Config{ProtectedPaths: []string{".github/", "**/CODEOWNERS", ".claude/settings.json"}}
	in := []string{".CodeRabbit.yaml", ".CODERABBIT.YML", ".GitHub/workflows/x.yml", "docs/codeowners", ".Claude/Settings.json"}
	if got := c.Protected(in); !reflect.DeepEqual(got, in) {
		t.Fatalf("Protected() = %v, want all of %v", got, in)
	}
}

func TestLoadRejectsUnsafeNames(t *testing.T) {
	if _, err := Load("../../config/repos", "../etc"); err == nil {
		t.Fatal("a repo name with a path separator must be rejected")
	}
}

func TestReviewerConfigIsAlwaysProtected(t *testing.T) {
	c := Config{} // nothing configured
	if got := c.Protected([]string{".coderabbit.yml", ".coderabbit.yaml", "src/x.ts"}); len(got) != 2 {
		t.Fatalf("Protected() = %v; CodeRabbit's config files are protected in every repo", got)
	}
}

func TestReviewersAreLoginsOrTeamsAndNeverTheOwner(t *testing.T) {
	base := Config{CloneURL: "git@github.com:o/r.git", BaseBranch: "main", Checks: []Check{{Name: "t", Command: Command{"true"}}},
		BlockingSeverities: []string{"major"}, Reviewers: []string{"teammate", "teammate_acme", "o/reviewers", "JKJamies"}}
	if err := base.Validate(); err != nil {
		t.Fatalf("Validate() = %v", err)
	}
	if got := base.ReviewersBut("jkjamies"); !reflect.DeepEqual(got, []string{"teammate", "teammate_acme", "o/reviewers"}) {
		t.Fatalf("ReviewersBut() = %v; GitHub won't ask a pull request's author", got)
	}
	for _, bad := range []string{"", "-lead", "a b", "o/", "o/t/x", "@o/reviewers", "@teammate", "teammate_", "team_mate_acme", strings.Repeat("a", 40)} {
		c := base
		c.Reviewers = []string{bad}
		if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "reviewers") {
			t.Errorf("Validate() with reviewer %q = %v", bad, err)
		}
	}
}

func TestChecksToIgnoreAreNamesOfALine(t *testing.T) {
	base := Config{CloneURL: "git@github.com:o/r.git", BaseBranch: "main", Checks: []Check{{Name: "t", Command: Command{"true"}}},
		BlockingSeverities: []string{"major"}, IgnoreChecks: []string{"e2e (ubuntu-latest)", "Vercel – Preview", "codecov/patch"}}
	if err := base.Validate(); err != nil {
		t.Fatalf("Validate() = %v", err)
	}
	for _, bad := range []string{"", "  ", "two\nlines", "a\x1b[2Jcheck", strings.Repeat("é", maxCheckName+1)} {
		c := base
		c.IgnoreChecks = []string{bad}
		if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "ignore_checks") {
			t.Errorf("Validate() with ignore_checks %q = %v", bad, err)
		}
	}
}

func TestEachProtectedPathIsListedOnce(t *testing.T) {
	// A repo may list a path the framework always protects, or one of its
	// instruction files.
	c := Config{ProtectedPaths: []string{".github/", ".CodeRabbit.yaml", "CLAUDE.md"}, InstructionFiles: []string{"CLAUDE.md", "AGENTS.md"}}
	want := []string{".github/", ".CodeRabbit.yaml", "CLAUDE.md", "AGENTS.md", ".coderabbit.yml"}
	if got := c.AllProtected(); !reflect.DeepEqual(got, want) {
		t.Fatalf("AllProtected() = %v, want %v", got, want)
	}
}

func TestAConfigHoldsNoTokenInItsCloneURL(t *testing.T) {
	base := Config{BaseBranch: "main", Checks: []Check{{Name: "t", Command: Command{"true"}}}, BlockingSeverities: []string{"major"}}
	for url, ok := range map[string]bool{
		"git@github.com:o/r.git":                           true,
		"ssh://git@github.com/o/r.git":                     true,
		"https://github.com/o/r.git":                       true,
		"file:///srv/r.git":                                true,
		"https://x-access-token:s3cret@github.com/o/r.git": false,
		"https://s3cret@github.com/o/r.git":                false,
		"HTTP://s3cret@example.com/r.git":                  false,
		"ssh://git:s3cret@github.com/o/r.git":              false,
	} {
		c := base
		c.CloneURL = url
		err := c.Validate()
		if (err == nil) != ok {
			t.Errorf("clone_url %s: %v, want ok %v", url, err, ok)
		}
		if err != nil && strings.Contains(err.Error(), "s3cret") {
			t.Errorf("clone_url %s: the error quotes the token: %v", url, err)
		}
	}
}

func TestSandboxingTheChecksIsTheRepoConfigsChoice(t *testing.T) {
	shipped, err := os.ReadFile("../../config/repos/kodalitywasm.json")
	if err != nil {
		t.Fatal(err)
	}
	if c, err := Load("../../config/repos", "kodalitywasm"); err != nil || c.SandboxChecks {
		t.Fatalf("Load() = %v, sandbox_checks %v; off unless the config sets it", err, c.SandboxChecks)
	}
	dir := t.TempDir()
	on := strings.Replace(string(shipped), `"model"`, `"sandbox_checks": true, "model"`, 1)
	if err := os.WriteFile(filepath.Join(dir, "kodalitywasm.json"), []byte(on), 0o600); err != nil {
		t.Fatal(err)
	}
	if c, err := Load(dir, "kodalitywasm"); err != nil || !c.SandboxChecks {
		t.Fatalf("Load() = %v, sandbox_checks %v", err, c.SandboxChecks)
	}
}

func TestTheModelIsAModelsName(t *testing.T) {
	shipped, err := os.ReadFile("../../config/repos/kodalitywasm.json")
	if err != nil {
		t.Fatal(err)
	}
	for model, ok := range map[string]bool{"gemini-4-argon": true, "": true, "--sandbox=false": false, "two words": false} {
		var m map[string]any
		if err := json.Unmarshal(shipped, &m); err != nil {
			t.Fatal(err)
		}
		m["model"] = model
		b, _ := json.Marshal(m)
		if _, err := Parse(b, "kodalitywasm"); (err == nil) != ok {
			t.Errorf("model %q: Parse() = %v", model, err)
		}
	}
}
