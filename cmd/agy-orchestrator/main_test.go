package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jkjamies/agy-sdlc/internal/app"
	"github.com/jkjamies/agy-sdlc/internal/models"
	"github.com/jkjamies/agy-sdlc/internal/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/store"
	"github.com/jkjamies/agy-sdlc/internal/tickets"
)

func writeFile(t *testing.T, name, body string, mode os.FileMode) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, mode); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestConfigDefaultsAndValidation(t *testing.T) {
	c, err := loadConfig(writeFile(t, "o.json", `{"github":[{"repo":"kodalitywasm"}]}`, 0o600))
	if err != nil {
		t.Fatal(err)
	}
	if c.Label != "AGY" || c.Every != "2m" || c.MaxAttempts != 3 {
		t.Fatalf("defaults not applied: %+v", c)
	}
	if c, _ := loadConfig(writeFile(t, "o.json", `{"github":[{"repo":"x"}],"label":"   "}`, 0o600)); c.Label != "AGY" {
		t.Fatalf("a blank label must default, got %q", c.Label)
	}
	for name, body := range map[string]string{
		"no sources":      `{}`,
		"incomplete jira": `{"jira":{"base_url":"https://x.atlassian.net"}}`,
		"bad interval":    `{"github":[{"repo":"x"}],"every":"soon"}`,
		"not json":        `{`,
	} {
		if _, err := loadConfig(writeFile(t, "o.json", body, 0o600)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestSecretsMustBePrivate(t *testing.T) {
	if _, err := readSecret(writeFile(t, "token", "abc\n", 0o644)); err == nil || !strings.Contains(err.Error(), "chmod 600") {
		t.Fatalf("readSecret() = %v; a token other users can read must be refused", err)
	}
	if got, err := readSecret(writeFile(t, "token", "abc\n", 0o600)); err != nil || got != "abc" {
		t.Fatalf("readSecret() = %q, %v", got, err)
	}
	if _, err := readSecret(writeFile(t, "token", "  \n", 0o600)); err == nil {
		t.Fatal("an empty token must be refused")
	}
}

func TestJiraSourceIsBuiltFromItsTokenFile(t *testing.T) {
	token := writeFile(t, "jira-token", "tok", 0o600)
	c := config{Label: "AGY", Jira: &jiraConfig{BaseURL: "https://x.atlassian.net", Email: "me@x.com", TokenFile: token, Projects: map[string]string{"KW": "kodalitywasm"}}}
	srcs, err := sources(c, app.Config{}, func(string) (repoconfig.Config, error) { return repoconfig.Config{}, nil })(context.Background())
	if err != nil || len(srcs) != 1 {
		t.Fatalf("sources() = %v, %v", srcs, err)
	}
	j, ok := srcs[0].(*tickets.Jira)
	// base64("me@x.com:tok")
	if !ok || j.Auth != "Basic bWVAeC5jb206dG9r" || j.Projects["KW"] != "kodalitywasm" || j.Label != "AGY" {
		t.Fatalf("source = %#v", srcs[0])
	}
}

func TestListPrintsNoControlCharacters(t *testing.T) {
	got := printable("ok \x1b]8;;https://evil.example\x1b\\click\x1b]8;;\x1b\\ \x1b[2J done\u009b")
	if strings.ContainsAny(got, "\x1b\u009b") {
		t.Fatalf("printable() = %q", got)
	}
}

func TestStateAndOutputsMustBeSeparate(t *testing.T) {
	root := t.TempDir()
	e := &env{stateRoot: filepath.Join(root, "out", "own"), outputs: filepath.Join(root, "out")}
	if _, err := e.dirs(); err == nil {
		t.Fatal("the orchestrator's state inside the worker's outputs was accepted")
	}
	e = &env{stateRoot: filepath.Join(root, "own"), outputs: filepath.Join(root, "out")}
	if d, err := e.dirs(); err != nil || d.Own != filepath.Join(root, "own") {
		t.Fatalf("dirs() = %+v, %v", d, err)
	}
}

func TestApprovalPolicy(t *testing.T) {
	rec := func(kind, risk string) store.Record { return store.Record{Kind: kind, Risk: risk} }
	// Without models there is no kind or risk to judge, so no approval step.
	if (config{}).needsApproval() != nil {
		t.Fatal("approval without models must be off unless asked for")
	}
	withModels := config{Models: &models.Config{Provider: "ollama", Fast: "a", Strong: "b"}}
	needs := withModels.needsApproval()
	if needs == nil || needs(rec("docs", "low")) || !needs(rec("feature", "low")) || !needs(rec("docs", "medium")) {
		t.Fatal("with models, only the default skip list goes ahead unasked")
	}
	off := false
	withModels.Approval.Required = &off
	if withModels.needsApproval() != nil {
		t.Fatal("required: false must turn approval off")
	}
	on := true
	custom := config{Approval: approval{Required: &on, Skip: []string{" Feature:Low "}}}
	if n := custom.needsApproval(); n(rec("feature", "low")) || !n(rec("docs", "low")) {
		t.Fatal("a custom skip list replaces the default")
	}
}
