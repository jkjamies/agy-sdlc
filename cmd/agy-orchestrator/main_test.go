package main

import (
	"context"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"testing"
	"time"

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
		"unknown key":     `{"github":[{"repo":"x"}],"approval":{"skips":[]}}`,
		"skip typo":       `{"github":[{"repo":"x"}],"approval":{"skip":["doc:low"]}}`,
		"skip no risk":    `{"github":[{"repo":"x"}],"approval":{"skip":["docs"]}}`,
		"two values":      `{"github":[{"repo":"x"}]} {}`,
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
	// Joined errors keep their lines, and lose their escapes.
	if got := printableLines("KW-1: a\x1b[2J\nKW-2: b"); got != "KW-1: a[2J\nKW-2: b" {
		t.Fatalf("printableLines() = %q", got)
	}
}

func TestApproveCommand(t *testing.T) {
	root := t.TempDir()
	flags := []string{"--state", filepath.Join(root, "own"), "--outputs", filepath.Join(root, "out")}
	table := store.Dir{Root: filepath.Join(root, "own", "table")}
	rec := store.Record{ID: "KW-12", State: store.Planned, Ticket: tickets.Ticket{Key: "KW-12", URL: "https://x.atlassian.net/browse/KW-12"}}
	if err := table.Put(rec); err != nil {
		t.Fatal(err)
	}
	if code, err := approveCmd(append(flags, "--id", "KW-12")); code == 0 || err == nil {
		t.Fatal("approved a record that isn't waiting for approval")
	}
	rec.State, rec.AskedAt = store.Approval, time.Now()
	if err := table.Put(rec); err != nil {
		t.Fatal(err)
	}
	if code, err := approveCmd(append(flags, "--id", "KW-12")); code != 0 || err != nil {
		t.Fatalf("approve = %d, %v", code, err)
	}
	if got, _, _ := table.Get("KW-12"); !got.ApprovedLocally {
		t.Fatalf("record = %+v", got)
	}
	if code, err := approveCmd(flags); code == 0 || err == nil {
		t.Fatal("--id must be required")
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
	// A ticket can talk triage into any kind and risk, so nothing skips
	// approval unless the owner lists it.
	if needs == nil || !needs(rec("docs", "low")) || !needs(rec("deps", "low")) || !needs(rec("feature", "high")) {
		t.Fatal("with models and no skip list, everything waits for approval")
	}
	off := false
	withModels.Approval.Required = &off
	if withModels.needsApproval() != nil {
		t.Fatal("required: false must turn approval off")
	}
	on := true
	custom := config{Approval: approval{Required: &on, Skip: []string{" Feature:Low "}}}
	if n := custom.needsApproval(); n(rec("feature", "low")) || !n(rec("docs", "low")) {
		t.Fatal("a skip list lets only what it names go ahead unasked")
	}
}

func TestTheWorkerSocketKeepsOutputsPrivate(t *testing.T) {
	me, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	g, err := user.LookupGroupId(me.Gid)
	if err != nil {
		t.Fatal(err)
	}
	short, err := os.MkdirTemp("/tmp", "agyo-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(short) })
	root := t.TempDir()
	e := &env{stateRoot: filepath.Join(root, "own"), outputs: filepath.Join(root, "outputs"), queueDir: filepath.Join(root, "queue")}
	stop, err := e.serveWorker(filepath.Join(short, "worker.sock"), g.Name)
	if err != nil {
		t.Fatal(err)
	}
	stop()
	if info, err := os.Stat(e.outputs); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("outputs: %v, %v; want a 700 directory", info.Mode(), err)
	}
	// Outputs other users can reach could be the worker's own, or planted.
	if err := os.Chmod(e.outputs, 0o750); err != nil {
		t.Fatal(err)
	}
	if _, err := e.serveWorker(filepath.Join(short, "worker2.sock"), g.Name); err == nil {
		t.Fatal("outputs readable by the group were accepted")
	}
	if err := os.Chmod(e.outputs, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := e.serveWorker(filepath.Join(short, "worker3.sock"), ""); err == nil {
		t.Fatal("a worker socket without a group was served")
	}
}
