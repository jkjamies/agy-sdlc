package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// documented are the commands a runbook table names, between the line
// that starts it and the next blank line after its rows: the first word in
// backticks of each part of each row's first cell, as in "`login` /
// `logout`".
func documented(t *testing.T, startsAt string) map[string]bool {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "okf", "tooling", "operations.md"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(b)
	i := strings.Index(text, startsAt)
	if i < 0 {
		t.Fatalf("the runbook has no %q", startsAt)
	}
	names := map[string]bool{}
	rows := false
	for _, line := range strings.Split(text[i:], "\n")[1:] {
		if !strings.HasPrefix(line, "|") {
			if rows && strings.TrimSpace(line) == "" {
				break
			}
			continue
		}
		rows = true
		cell := strings.Split(line, " | ")[0]
		for _, m := range regexp.MustCompile("`([a-z][a-z-]*)").FindAllStringSubmatch(cell, -1) {
			names[m[1]] = true
		}
	}
	return names
}

// documentedSubcommands are the subcommands of cmd a runbook table names in
// its first cell, as in "`repo set ...`" or "`repo issues|coderabbit ...`".
func documentedSubcommands(t *testing.T, startsAt, cmd string) map[string]bool {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "okf", "tooling", "operations.md"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(b)
	i := strings.Index(text, startsAt)
	if i < 0 {
		t.Fatalf("the runbook has no %q", startsAt)
	}
	re := regexp.MustCompile("`" + regexp.QuoteMeta(cmd) + `\s+([a-z][a-z-|\\]*)`)
	subs := map[string]bool{}
	rows := false
	for _, line := range strings.Split(text[i:], "\n")[1:] {
		if !strings.HasPrefix(line, "|") {
			if rows && strings.TrimSpace(line) == "" {
				break
			}
			continue
		}
		rows = true
		cell := strings.Split(line, " | ")[0]
		for _, m := range re.FindAllStringSubmatch(cell, -1) {
			for _, part := range strings.Split(strings.ReplaceAll(m[1], `\|`, "|"), "|") {
				if part != "" {
					subs[part] = true
				}
			}
		}
	}
	return subs
}

func TestTheRunbookListsEveryCommandAndNoOther(t *testing.T) {
	names := documented(t, "**`agy-orchestrator`.**")
	for name := range commands() {
		if !strings.HasPrefix(name, "-") && !names[name] {
			t.Errorf("%s is a command the runbook's Commands table doesn't list", name)
		}
	}
	for name := range names {
		if _, ok := commands()[name]; !ok {
			t.Errorf("the runbook's Commands table lists %s, which isn't a command", name)
		}
	}
	for name := range commands() {
		if !strings.HasPrefix(name, "-") && !strings.Contains(usageText, name) {
			t.Errorf("the usage doesn't name %s", name)
		}
	}

	repoSubs := documentedSubcommands(t, "**`agy-orchestrator`.**", "repo")
	for sub := range repoCommands() {
		if !repoSubs[sub] {
			t.Errorf("repo %s is a subcommand the runbook's Commands table doesn't list", sub)
		}
		if !strings.Contains(usageText, sub) {
			t.Errorf("the usage doesn't name repo %s", sub)
		}
		if !strings.Contains(repoUsage, "repo "+sub) {
			t.Errorf("repoUsage doesn't name repo %s", sub)
		}
	}
	for sub := range repoSubs {
		if _, ok := repoCommands()[sub]; !ok {
			t.Errorf("the runbook's Commands table lists repo %s, which isn't a repo subcommand", sub)
		}
	}

	acctSubs := documentedSubcommands(t, "**`agy-orchestrator`.**", "account")
	for sub := range accountCommands() {
		if !acctSubs[sub] {
			t.Errorf("account %s is a subcommand the runbook's Commands table doesn't list", sub)
		}
		if !strings.Contains(accountUsage, "account "+sub) {
			t.Errorf("accountUsage doesn't name account %s", sub)
		}
	}
	for sub := range acctSubs {
		if _, ok := accountCommands()[sub]; !ok {
			t.Errorf("the runbook's Commands table lists account %s, which isn't an account subcommand", sub)
		}
	}
}

func TestLaunchctlRunsItsArgvAndNoShell(t *testing.T) {
	// The real one, before any test replaces it: a program and its words,
	// never a command line.
	truePath, err := exec.LookPath("true")
	if err != nil {
		t.Skip("no true here")
	}
	if out, err := launchctl([]string{truePath, "a b; echo no"}); err != nil || len(out) != 0 {
		t.Errorf("launchctl(true) = %q, %v", out, err)
	}
	if _, err := launchctl([]string{"/nonexistent/launchctl"}); err == nil {
		t.Error("launchctl of a missing program succeeded")
	}
}
