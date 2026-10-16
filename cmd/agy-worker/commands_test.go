package main

import (
	"os"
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

func TestTheRunbookListsEveryCommandAndNoOther(t *testing.T) {
	names := documented(t, "**`agy-worker`.**")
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
		if !strings.HasPrefix(name, "-") && !strings.Contains(usage, name) {
			t.Errorf("the usage doesn't name %s", name)
		}
	}
}
