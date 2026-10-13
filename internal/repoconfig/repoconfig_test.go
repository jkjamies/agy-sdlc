package repoconfig

import (
	"reflect"
	"testing"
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
