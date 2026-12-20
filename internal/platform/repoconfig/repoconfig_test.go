package repoconfig

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"
)

const sampleConfig = `{
  "name": "kodalitywasm",
  "clone_url": "git@github.com:jkjamies/KodalityWasm.git",
  "base_branch": "main",
  "setup": [["npm", "ci", "--no-fund", "--no-audit"]],
  "checks": [
    { "name": "check", "command": ["npm", "run", "check"], "timeout": "10m" },
    { "name": "okf", "command": ["npm", "run", "okf"], "timeout": "5m", "agent_may_run": true }
  ],
  "instruction_files": ["AGENTS.md", "CLAUDE.md", "GEMINI.md"],
  "protected_paths": [".github/", ".agents/", ".coderabbit.yaml", "**/CODEOWNERS", ".claude/settings.json", ".claude/hooks/"],
  "blocking_severities": ["critical", "major"],
  "model": "gemini-3.8-flash-high",
  "budget": { "max_check_fixes": 2, "max_tokens": 2000000, "agent_timeout": "20m", "max_duration": "2h" }
}`

func TestParseAndMethods(t *testing.T) {
	c, err := Parse([]byte(sampleConfig), "kodalitywasm")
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
	c, err := Parse([]byte(sampleConfig), "kodalitywasm")
	if err != nil {
		t.Fatal(err)
	}
	if c.Budget.Tokens() != 2_000_000 || c.Budget.CheckFixes() != 2 || c.Budget.MaxRounds() != 6 || c.Budget.Duration() != 2*time.Hour {
		t.Fatalf("budget = %+v", c.Budget)
	}
	var def Budget
	if def.Tokens() != 7_500_000 || def.ResetContext() != DefaultResetContextTokens || def.CheckFixes() != 5 || def.Minors() != 3 || def.Duration() != 3*time.Hour || def.MaxRounds() != 12 {
		t.Fatalf("default Budget = tokens %d, resetContext %d, checkFixes %d, minors %d, duration %s, maxRounds %d",
			def.Tokens(), def.ResetContext(), def.CheckFixes(), def.Minors(), def.Duration(), def.MaxRounds())
	}
	zero := 0
	zero64 := int64(0)
	explicit := Budget{MaxCheckFixes: &zero, MinorThreshold: &zero, ResetContextTokens: &zero64}
	if explicit.CheckFixes() != 0 || explicit.Minors() != 0 || explicit.ResetContext() != 0 {
		t.Fatalf("explicit zero overrides = checkFixes %d, minors %d, resetContext %d", explicit.CheckFixes(), explicit.Minors(), explicit.ResetContext())
	}
	if err := explicit.Validate(); err != nil {
		t.Fatalf("explicit zero reset_context_tokens rejected: %v", err)
	}
	base := Config{CloneURL: "git@github.com:o/r.git", BaseBranch: "main", Checks: []Check{{Name: "t", Command: Command{"true"}}},
		BlockingSeverities: []string{"major"}}
	for name, b := range map[string]string{
		"tokens too low":        `{"max_tokens": 5}`,
		"tokens above ceiling":  `{"max_tokens": 75000001}`,
		"reset context neg":     `{"reset_context_tokens": -1}`,
		"reset context too low": `{"reset_context_tokens": 24999}`,
		"reset context high":    `{"reset_context_tokens": 1000001}`,
		"check fixes negative":  `{"max_check_fixes": -1}`,
		"check fixes too high":  `{"max_check_fixes": 11}`,
		"minors negative":       `{"minor_threshold": -1}`,
		"minors too high":       `{"minor_threshold": 11}`,
		"agent timeout high":    `{"agent_timeout": "3h"}`,
		"duration too short":    `{"max_duration": "5m"}`,
		"a model in it":         `{"model": "x"}`,
	} {
		c := base
		if err := json.Unmarshal([]byte(b), &c.Budget); err != nil {
			t.Fatal(err)
		}
		if err := c.Validate(); err == nil {
			t.Errorf("%s: budget %s accepted", name, b)
		}
	}
	ten := 10
	minReset := int64(25_000)
	maxReset := int64(1_000_000)
	atFloor := base
	atFloor.Budget = Budget{ResetContextTokens: &minReset}
	if err := atFloor.Validate(); err != nil || atFloor.Budget.ResetContext() != 25_000 {
		t.Fatalf("25k reset_context_tokens floor rejected: %v", err)
	}
	atCeiling := base
	atCeiling.Budget = Budget{MaxCheckFixes: &ten, MinorThreshold: &ten, MaxTokens: 75_000_000, ResetContextTokens: &maxReset}
	if err := atCeiling.Validate(); err != nil {
		t.Fatalf("75M / 1M reset ceiling rejected: %v", err)
	}
	if err := base.Validate(); err != nil {
		t.Fatalf("a config without a budget takes the defaults: %v", err)
	}
}

func TestTheSpendCap(t *testing.T) {
	var s Spend
	if s.Tokens() != 75_000_000 || s.Reviews() != 60 || s.Validate() != nil {
		t.Fatalf("an empty spend cap = %d tokens, %d reviews, %v", s.Tokens(), s.Reviews(), s.Validate())
	}
	for _, c := range []struct {
		s  Spend
		ok bool
	}{
		{Spend{MaxTokens: 10_000}, true},
		{Spend{MaxTokens: 300_000_000}, true},
		{Spend{MaxTokens: 9_999}, false},
		{Spend{MaxTokens: 300_000_001}, false},
		{Spend{MaxReviews: 200}, true},
		{Spend{MaxReviews: 201}, false},
		{Spend{MaxReviews: -1}, false},
	} {
		if err := c.s.Validate(); (err == nil) != c.ok {
			t.Errorf("Validate(%+v) = %v, want ok %v", c.s, err, c.ok)
		}
	}
	base := Config{CloneURL: "git@github.com:o/r.git", BaseBranch: "main", Checks: []Check{{Name: "t", Command: Command{"true"}}},
		BlockingSeverities: []string{"major"}, Spend: Spend{MaxReviews: 201}}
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
	typo := strings.Replace(sampleConfig, `"max_tokens"`, `"max_token"`, 1)
	if _, err := Parse([]byte(typo), "kodalitywasm"); err == nil || !strings.Contains(err.Error(), "max_token") {
		t.Fatalf("Parse() = %v; a misspelled key must not fall back to the default unnoticed", err)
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
	// opens them there, these are the protected and held files.
	c := Config{ProtectedPaths: []string{".github/", ".claude/settings.json"}, InstructionFiles: []string{"AGENTS.md"}}
	hardIn := []string{".GitHub/workflows/x.yml", ".Claude/Settings.json"}
	if got := c.Protected(hardIn); !reflect.DeepEqual(got, hardIn) {
		t.Fatalf("Protected() = %v, want all of %v", got, hardIn)
	}
	heldIn := []string{".CodeRabbit.yaml", ".CODERABBIT.YML", "agents.md", "docs/codeowners", ".Agents/skills/a/SKILL.md"}
	if got := c.Held(heldIn); !reflect.DeepEqual(got, heldIn) {
		t.Fatalf("Held() = %v, want all of %v", got, heldIn)
	}
}

func TestParseRejectsUnsafeNames(t *testing.T) {
	if _, err := Parse([]byte(sampleConfig), "../etc"); err == nil {
		t.Fatal("a repo name with a path separator must be rejected")
	}
}

func TestReviewerConfigAndDefaultHeldPathsAreAlwaysHeldUnlessHardProtected(t *testing.T) {
	c := Config{}.WithDefaults()
	if got := c.Protected([]string{".coderabbit.yml", ".coderabbit.yaml", "AGENTS.md", ".agents/skills/x.md", "CODEOWNERS"}); len(got) != 0 {
		t.Fatalf("Protected() = %v, want none hard-blocked under defaults", got)
	}
	wantHeld := []string{".coderabbit.yml", ".coderabbit.yaml", "AGENTS.md", ".agents/skills/x.md", "CODEOWNERS"}
	if got := c.Held(append(append([]string{}, wantHeld...), "src/x.ts", ".github/workflows/ci.yml")); !reflect.DeepEqual(got, wantHeld) {
		t.Fatalf("Held() = %v, want %v", got, wantHeld)
	}
	if !IsAlwaysHeld([]string{".coderabbit.yaml"}) || IsAlwaysHeld([]string{"AGENTS.md"}) {
		t.Fatal("IsAlwaysHeld() returned unexpected result")
	}
	if patternCoveredByProtected("**/CODEOWNERS", []string{".github/"}) {
		t.Fatal("patternCoveredByProtected unexpectedly matched wildcard under dir prefix")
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
	for _, bad := range []string{"", "  ", "two\nlines", "a\x1b[2Jcheck", strings.Repeat("é", MaxCheckName+1)} {
		c := base
		c.IgnoreChecks = []string{bad}
		if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "ignore_checks") {
			t.Errorf("Validate() with ignore_checks %q = %v", bad, err)
		}
	}
}

func TestEachProtectedAndHeldPathIsListedOnce(t *testing.T) {
	// Explicit ProtectedPaths win over held defaults and are deduplicated case-insensitively.
	c := Config{
		ProtectedPaths:   []string{".github/", ".GITHUB/", ".CodeRabbit.yaml", "CLAUDE.md"},
		InstructionFiles: []string{"CLAUDE.md", "AGENTS.md", "agents.md"},
	}
	wantHard := []string{".github/", ".CodeRabbit.yaml", "CLAUDE.md"}
	if got := c.AllProtected(); !reflect.DeepEqual(got, wantHard) {
		t.Fatalf("AllProtected() = %v, want %v", got, wantHard)
	}
	wantHeld := []string{"AGENTS.md", "CODEOWNERS", "docs/CODEOWNERS", ".agents/", ".coderabbit.yml"}
	if got := c.AllHeld(); !reflect.DeepEqual(got, wantHeld) {
		t.Fatalf("AllHeld() = %v, want %v", got, wantHeld)
	}
	if got := c.Held([]string{"CLAUDE.md", ".coderabbit.yaml", "AGENTS.md"}); !reflect.DeepEqual(got, []string{"AGENTS.md"}) {
		t.Fatalf("Held() with hard override = %v, want [AGENTS.md]", got)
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
	if c, err := Parse([]byte(sampleConfig), "kodalitywasm"); err != nil || c.SandboxChecks {
		t.Fatalf("Parse() = %v, sandbox_checks %v; off unless the config sets it", err, c.SandboxChecks)
	}
	on := strings.Replace(sampleConfig, `"model"`, `"sandbox_checks": true, "model"`, 1)
	if c, err := Parse([]byte(on), "kodalitywasm"); err != nil || !c.SandboxChecks {
		t.Fatalf("Parse() = %v, sandbox_checks %v", err, c.SandboxChecks)
	}
}

func TestCodeRabbitVerifyDefaultsOffAndParses(t *testing.T) {
	c, err := Parse([]byte(sampleConfig), "kodalitywasm")
	if err != nil || c.CodeRabbitVerify {
		t.Fatalf("Parse() = %v, coderabbit_verify %v; off unless set", err, c.CodeRabbitVerify)
	}
	if b, err := json.Marshal(c); err != nil || strings.Contains(string(b), "coderabbit_verify") {
		t.Fatalf("Marshal(default) = %s, %v; false omits coderabbit_verify", b, err)
	}
	on := strings.Replace(sampleConfig, `"model"`, `"coderabbit_verify": true, "model"`, 1)
	c, err = Parse([]byte(on), "kodalitywasm")
	if err != nil || !c.CodeRabbitVerify {
		t.Fatalf("Parse(coderabbit_verify) = %v, coderabbit_verify %v", err, c.CodeRabbitVerify)
	}
}

func TestCodeRabbitDeepOffDefaultsFalseAndParses(t *testing.T) {
	c, err := Parse([]byte(sampleConfig), "kodalitywasm")
	if err != nil || c.CodeRabbitDeepOff {
		t.Fatalf("Parse() = %v, coderabbit_deep_off %v; false (--deep on) unless set", err, c.CodeRabbitDeepOff)
	}
	if b, err := json.Marshal(c); err != nil || strings.Contains(string(b), "coderabbit_deep_off") {
		t.Fatalf("Marshal(default) = %s, %v; false omits coderabbit_deep_off", b, err)
	}
	off := strings.Replace(sampleConfig, `"model"`, `"coderabbit_deep_off": true, "model"`, 1)
	c, err = Parse([]byte(off), "kodalitywasm")
	if err != nil || !c.CodeRabbitDeepOff {
		t.Fatalf("Parse(coderabbit_deep_off) = %v, coderabbit_deep_off %v", err, c.CodeRabbitDeepOff)
	}
	if b, err := json.Marshal(c); err != nil || !strings.Contains(string(b), `"coderabbit_deep_off":true`) {
		t.Fatalf("Marshal(deep_off) = %s, %v; want coderabbit_deep_off:true", b, err)
	}
	both := strings.Replace(sampleConfig, `"model"`, `"coderabbit_off": true, "coderabbit_deep_off": true, "model"`, 1)
	c, err = Parse([]byte(both), "kodalitywasm")
	if err != nil || !c.CodeRabbitOff || !c.CodeRabbitDeepOff {
		t.Fatalf("Parse(coderabbit_off+deep_off) = %v, off=%v deep_off=%v", err, c.CodeRabbitOff, c.CodeRabbitDeepOff)
	}
}

func TestCodeRabbitPROffAndMinSeverity(t *testing.T) {
	c, err := Parse([]byte(sampleConfig), "kodalitywasm")
	if err != nil || c.CodeRabbitPROff || c.CodeRabbitMinSeverity != "" {
		t.Fatalf("Parse(default) = %v, pr_off=%v min_severity=%q", err, c.CodeRabbitPROff, c.CodeRabbitMinSeverity)
	}
	if b, err := json.Marshal(c); err != nil || strings.Contains(string(b), "coderabbit_pr_off") || strings.Contains(string(b), "coderabbit_min_severity") {
		t.Fatalf("Marshal(default) = %s, %v; empty/false omit fields", b, err)
	}
	prOff := strings.Replace(sampleConfig, `"model"`, `"coderabbit_pr_off": true, "model"`, 1)
	c, err = Parse([]byte(prOff), "kodalitywasm")
	if err != nil || !c.CodeRabbitPROff {
		t.Fatalf("Parse(coderabbit_pr_off) = %v, pr_off=%v", err, c.CodeRabbitPROff)
	}
	for _, sev := range []string{"", "minor", "major", "critical"} {
		if !ValidMinSeverity(sev) {
			t.Errorf("ValidMinSeverity(%q) = false, want true", sev)
		}
		raw := strings.Replace(sampleConfig, `"model"`, `"coderabbit_min_severity": "`+sev+`", "model"`, 1)
		if got, err := Parse([]byte(raw), "kodalitywasm"); err != nil || got.CodeRabbitMinSeverity != sev {
			t.Errorf("Parse(min_severity=%q) = %q, %v", sev, got.CodeRabbitMinSeverity, err)
		}
	}
	for _, bad := range []string{"nitpick", "trivial", "MAJOR", "high", "all"} {
		if ValidMinSeverity(bad) {
			t.Errorf("ValidMinSeverity(%q) = true, want false", bad)
		}
		raw := strings.Replace(sampleConfig, `"model"`, `"coderabbit_min_severity": "`+bad+`", "model"`, 1)
		if _, err := Parse([]byte(raw), "kodalitywasm"); err == nil || !strings.Contains(err.Error(), "coderabbit_min_severity") {
			t.Errorf("Parse(min_severity=%q) = %v; want coderabbit_min_severity error", bad, err)
		}
	}
}

func TestTheModelIsAModelsName(t *testing.T) {
	for model, ok := range map[string]bool{"gemini-4-argon": true, "": true, "--sandbox=false": false, "two words": false} {
		var m map[string]any
		if err := json.Unmarshal([]byte(sampleConfig), &m); err != nil {
			t.Fatal(err)
		}
		m["model"] = model
		b, _ := json.Marshal(m)
		if _, err := Parse(b, "kodalitywasm"); (err == nil) != ok {
			t.Errorf("model %q: Parse() = %v", model, err)
		}
	}
}

func TestInferToolchainAndDefaults(t *testing.T) {
	preset, setup, checks, err := InferToolchain("auto", map[string]bool{"package.json": true, "pnpm-lock.yaml": true}, map[string]string{"lint": "x", "test": "y"})
	if err != nil || preset != "node" || len(setup) != 1 || setup[0][0] != "pnpm" || len(checks) != 2 {
		t.Fatalf("InferToolchain(node) = %s, %v, %v, %v", preset, setup, checks, err)
	}
	for _, tc := range []struct {
		file, wantPreset string
		pm               string
	}{
		{"go.mod", "go", ""},
		{"gradlew", "gradle", ""},
		{"Package.swift", "swift", ""},
		{"README.md", "none", ""},
	} {
		p, _, _, err := InferToolchain("", map[string]bool{tc.file: true}, nil)
		if err != nil || p != tc.wantPreset {
			t.Fatalf("InferToolchain(%s) = %s, %v; want %s", tc.file, p, err, tc.wantPreset)
		}
	}
	if _, _, _, err := InferToolchain("unknown", nil, nil); err == nil {
		t.Fatal("expected error for unknown preset")
	}
	for _, lf := range []string{"yarn.lock", "bun.lock", "package-lock.json", "none"} {
		if pm, cmd := NodeInstall(map[string]bool{lf: true}); pm == "" || len(cmd) == 0 {
			t.Fatalf("NodeInstall(%s) = %s, %v", lf, pm, cmd)
		}
	}
	taken := map[string]bool{}
	if n1 := FreeName("org-a/Svc", taken); n1 != "svc" {
		t.Fatalf("FreeName(1) = %s, want svc", n1)
	}
	if n2 := FreeName("org-b/Svc", taken); n2 != "org-b-svc" {
		t.Fatalf("FreeName(2) = %s, want org-b-svc", n2)
	}
	taken["org-c-svc"] = true
	if n3 := FreeName("org-c/Svc", taken); n3 != "svc-2" {
		t.Fatalf("FreeName(3) = %s, want svc-2", n3)
	}
	longRepo := strings.Repeat("a", 64)
	taken[longRepo] = true
	taken[ConfigName("org-d-"+longRepo)] = true
	if n4 := FreeName("org-d/"+longRepo, taken); n4 != strings.Repeat("a", 62)+"-2" {
		t.Fatalf("FreeName(long) = %s, want 62 a's + -2", n4)
	}
	cfg := (Config{Name: "svc", CloneURL: "git@github.com:o/svc.git", BaseBranch: "main", Checks: []Check{{Name: "t", Command: Command{"true"}}}}).WithDefaults()
	if err := cfg.Validate(); err != nil || len(cfg.InstructionFiles) == 0 || len(cfg.ProtectedPaths) == 0 || len(cfg.BlockingSeverities) == 0 {
		t.Fatalf("WithDefaults() = %+v, %v", cfg, err)
	}
	cfgCopilot := Config{
		InstructionFiles: []string{"AGENTS.md", ".github/copilot-instructions.md", ".github/prompts/"},
		ProtectedPaths:   []string{".github/"},
	}
	for _, h := range cfgCopilot.AllHeld() {
		if strings.HasPrefix(h, ".github/") {
			t.Fatalf("AllHeld() included ProtectedPaths-covered %q: %v", h, cfgCopilot.AllHeld())
		}
	}
	// Hard-protecting a single child file under .agents/ must keep .agents/ in AllHeld()
	// so sibling files under .agents/ stay review-held, while Held() still excludes the child.
	cfgPartial := Config{ProtectedPaths: []string{".agents/secret.md"}}
	foundAgents := false
	for _, h := range cfgPartial.AllHeld() {
		if h == ".agents/" {
			foundAgents = true
		}
	}
	if !foundAgents {
		t.Fatalf("AllHeld() dropped .agents/ when only child file was hard-protected: %v", cfgPartial.AllHeld())
	}
	if got := cfgPartial.Held([]string{".agents/secret.md", ".agents/guide.md"}); len(got) != 1 || got[0] != ".agents/guide.md" {
		t.Fatalf("Held(partial .agents/) = %v, want [.agents/guide.md]", got)
	}
	// Hard-protecting the whole .agents/ directory or **/CODEOWNERS removes that held pattern.
	cfgFull := Config{ProtectedPaths: []string{".agents/", "**/CODEOWNERS"}}
	for _, h := range cfgFull.AllHeld() {
		if h == ".agents/" || h == "**/CODEOWNERS" {
			t.Fatalf("AllHeld() retained fully hard-protected %q: %v", h, cfgFull.AllHeld())
		}
	}
	cfgMultiWild := Config{InstructionFiles: []string{"./CONTRIBUTING.md"}, ProtectedPaths: []string{"**/policy/GUARD.txt", "**/secret-dir/"}}
	gotMulti := cfgMultiWild.Protected([]string{"policy/guard.txt", "a/b/Policy/Guard.txt", "other/GUARD.txt", "secret-dir/a.txt", "x/Secret-Dir/b.txt"})
	if strings.Join(gotMulti, ",") != "policy/guard.txt,a/b/Policy/Guard.txt,secret-dir/a.txt,x/Secret-Dir/b.txt" {
		t.Fatalf("Protected(multi-segment **/) = %v", gotMulti)
	}
	if gotHeldDot := cfgMultiWild.Held([]string{"CONTRIBUTING.md"}); strings.Join(gotHeldDot, ",") != "CONTRIBUTING.md" {
		t.Fatalf("Held(./CONTRIBUTING.md) = %v, want [CONTRIBUTING.md]", gotHeldDot)
	}
}

func TestAccountAndFullNameValidation(t *testing.T) {
	base := Config{
		CloneURL:           "git@github.com:o/r.git",
		BaseBranch:         "main",
		Checks:             []Check{{Name: "t", Command: Command{"true"}}},
		BlockingSeverities: []string{"major"},
		Account:            "alice-acme-app",
		FullName:           "o/r",
	}
	if err := base.Validate(); err != nil {
		t.Fatalf("Validate(valid account/full_name) = %v", err)
	}
	for _, good := range []string{"a", "0", "alice-token", "a1-b2-c3", strings.Repeat("a", 32)} {
		if !ValidAccountID(good) {
			t.Errorf("ValidAccountID(%q) = false, want true", good)
		}
	}
	for _, bad := range []string{"", "-lead", "Alice", "alice_app", "a/b", "../x", strings.Repeat("a", 33)} {
		if ValidAccountID(bad) {
			t.Errorf("ValidAccountID(%q) = true, want false", bad)
		}
		c := base
		c.Account = bad
		if bad != "" {
			if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "account") {
				t.Errorf("Validate(account=%q) = %v", bad, err)
			}
		}
	}
	for _, bad := range []string{"noslash", "/r", "o/", "o/r/extra", "o/r with space", "o/.."} {
		c := base
		c.FullName = bad
		if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "full_name") {
			t.Errorf("Validate(full_name=%q) = %v", bad, err)
		}
	}
}

func TestPRAuthorAndTemplateValidation(t *testing.T) {
	base := Config{
		CloneURL:           "git@github.com:o/r.git",
		BaseBranch:         "main",
		Checks:             []Check{{Name: "t", Command: Command{"true"}}},
		BlockingSeverities: []string{"major"},
	}

	if m, ok := base.EffectivePRAuthorModel(); !ok || m != DefaultPRAuthorModel {
		t.Fatalf("EffectivePRAuthorModel(default) = %q, %v", m, ok)
	}
	off := base
	off.PRAuthor = "OFF"
	if m, ok := off.EffectivePRAuthorModel(); ok || m != "" {
		t.Fatalf("EffectivePRAuthorModel(off) = %q, %v", m, ok)
	}
	custom := base
	custom.PRAuthor = "  gemini-custom  "
	if m, ok := custom.EffectivePRAuthorModel(); !ok || m != "gemini-custom" {
		t.Fatalf("EffectivePRAuthorModel(custom) = %q, %v", m, ok)
	}
	badAuthor := base
	badAuthor.PRAuthor = "bad\nmodel"
	if err := badAuthor.Validate(); err == nil {
		t.Fatal("Validate(bad pr_author) succeeded, want error")
	}

	for _, good := range []string{"", "bug_fix.md", ".github/PULL_REQUEST_TEMPLATE/feature.md"} {
		c := base
		c.PRTemplate = good
		if err := c.Validate(); err != nil {
			t.Errorf("Validate(pr_template=%q) = %v", good, err)
		}
	}
	for _, bad := range []string{"/abs.md", `dir\tpl.md`, "../escape.md", "a/../b.md", "bad\x00.md", strings.Repeat("a", 201)} {
		c := base
		c.PRTemplate = bad
		if err := c.Validate(); err == nil {
			t.Errorf("Validate(pr_template=%q) succeeded, want error", bad)
		}
	}
}
