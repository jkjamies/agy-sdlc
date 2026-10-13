package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jkjamies/agy-sdlc/internal/app"
	"github.com/jkjamies/agy-sdlc/internal/repoconfig"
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
}

func TestJiraSourceIsBuiltFromItsTokenFile(t *testing.T) {
	token := writeFile(t, "jira-token", "tok", 0o600)
	c := config{Label: "AGY", Jira: &jiraConfig{BaseURL: "https://x.atlassian.net", Email: "me@x.com", TokenFile: token, Projects: map[string]string{"KW": "kodalitywasm"}}}
	srcs, err := sources(c, app.Config{}, func(string) (repoconfig.Config, error) { return repoconfig.Config{}, nil })(context.Background())
	if err != nil || len(srcs) != 1 {
		t.Fatalf("sources() = %v, %v", srcs, err)
	}
	j, ok := srcs[0].(tickets.Jira)
	// base64("me@x.com:tok")
	if !ok || j.Auth != "Basic bWVAeC5jb206dG9r" || j.Projects["KW"] != "kodalitywasm" || j.Label != "AGY" {
		t.Fatalf("source = %#v", srcs[0])
	}
}
