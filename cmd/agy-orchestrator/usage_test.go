package main

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/store"
	"github.com/jkjamies/agy-sdlc/internal/task"
	"github.com/jkjamies/agy-sdlc/internal/tickets"
)

func TestUsagePrintsWhatTheWorkUsed(t *testing.T) {
	root := t.TempDir()
	flags := []string{"--state", filepath.Join(root, "own"), "--outputs", filepath.Join(root, "out")}
	if out, code, err := printed(t, usageCmd, flags...); code != 0 || err != nil || !strings.Contains(out, "no run finished") || !strings.Contains(out, "no run counted yet") {
		t.Fatalf("usage with no records = %d, %v, printing:\n%s", code, err, out)
	}
	rec := store.Record{ID: "KW-1", State: store.Merged, Ticket: tickets.Ticket{Key: "KW-1", Repo: "kodalitywasm\x1b[2J"}}
	rec.AddRun(store.Run{FinishedAt: time.Now().Add(-time.Hour), Model: task.Model{ID: "gemini-4-argon"}, Rounds: 2, Reviews: 1,
		Usage: task.Usage{Input: 1234567, Output: 7346}, AgentSeconds: 125})
	if err := (store.Dir{Root: filepath.Join(root, "own", "table")}).Put(rec); err != nil {
		t.Fatal(err)
	}
	out, code, err := printed(t, usageCmd, flags...)
	if code != 0 || err != nil {
		t.Fatalf("usage = %d, %v", code, err)
	}
	for _, want := range []string{"The last 7 days:", "The last 30 days, by repo:", "All time, since records kept a total:", "every run", "gemini-4-argon",
		"1,234,567", "7,346", "2m5s", "kodalitywasm[2J"} {
		if !strings.Contains(out, want) {
			t.Errorf("usage lacks %q, printing:\n%s", want, out)
		}
	}
	if strings.Contains(out, "\x1b") {
		t.Errorf("usage printed a control character: %q", out)
	}
	if code, err := usageCmd(append(flags, "extra")); code == 0 || err == nil {
		t.Error("usage with an argument = nil")
	}
}
