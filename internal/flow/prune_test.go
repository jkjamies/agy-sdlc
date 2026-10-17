package flow

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jkjamies/agy-sdlc/internal/run"
	"github.com/jkjamies/agy-sdlc/internal/store"
	"github.com/jkjamies/agy-sdlc/internal/task"
)

func TestPruneClearsAFinishedRecordsFilesAndNothingElse(t *testing.T) {
	d := Dirs{Outputs: run.Layout{Work: t.TempDir(), State: t.TempDir()}, Own: t.TempDir()}
	write := func(path string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	outside := filepath.Join(t.TempDir(), "keep")
	write(outside)
	// KW-12's first task, and fix rounds 1 and 12 of its pull request, #7.
	for _, id := range []string{"kw-12", "kodalitywasm-pr7-r1", "kodalitywasm-pr7-r12"} {
		write(filepath.Join(d.Outputs.State, id, "out", "result.json"))
		write(filepath.Join(d.Outputs.State, id, "git", "HEAD"))
		write(filepath.Join(d.Own, "published", id+".json"))
	}
	write(filepath.Join(d.Own, "tasks", "kodalitywasm-pr7-r12.json"))
	write(filepath.Join(d.Own, "tasks", "kodalitywasm-pr7-r12.attempts.json"))
	write(filepath.Join(d.Own, "prs", "kodalitywasm-7.json"))
	// Another pull request's round, a name no round has, and a link out.
	keep := []string{filepath.Join(d.Outputs.State, "kodalitywasm-pr8-r1", "out", "result.json"),
		filepath.Join(d.Outputs.State, "kodalitywasm-pr7-rx", "out", "result.json"), filepath.Join(d.Own, "prs", "kodalitywasm-8.json")}
	for _, p := range keep {
		write(p)
	}
	if err := os.Symlink(filepath.Dir(outside), filepath.Join(d.Outputs.State, "kodalitywasm-pr7-r3")); err != nil {
		t.Fatal(err)
	}
	// Its kept runs name round 12 alone: the rest are found by name.
	rec := store.Record{ID: "KW-12", State: store.Merged, PR: 7, Task: task.Task{ID: "kodalitywasm-pr7-r12", Repo: "kodalitywasm"},
		Runs: []store.Run{{TaskID: "kodalitywasm-pr7-r12"}}}
	cleared, err := d.Prune(rec)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"kw-12", "kodalitywasm-pr7-r1", "kodalitywasm-pr7-r12"} {
		for _, p := range []string{filepath.Join(d.Outputs.State, id), filepath.Join(d.Own, "published", id+".json")} {
			if _, err := os.Lstat(p); !os.IsNotExist(err) {
				t.Errorf("%s is still there", p)
			}
		}
	}
	for _, p := range []string{filepath.Join(d.Own, "tasks", "kodalitywasm-pr7-r12.attempts.json"), filepath.Join(d.Own, "prs", "kodalitywasm-7.json")} {
		if _, err := os.Lstat(p); !os.IsNotExist(err) {
			t.Errorf("%s is still there", p)
		}
	}
	for _, p := range append(keep, outside) {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("%s was cleared: %v", p, err)
		}
	}
	// The link went, as a link, and what it pointed at stays.
	if _, err := os.Lstat(filepath.Join(d.Outputs.State, "kodalitywasm-pr7-r3")); !os.IsNotExist(err) {
		t.Error("the link is still there")
	}
	// What it says it cleared is under the two roots alone.
	if len(cleared) == 0 {
		t.Error("cleared nothing")
	}
	for _, p := range cleared {
		if !strings.HasPrefix(p, d.Own+string(filepath.Separator)) && !strings.HasPrefix(p, d.Outputs.State+string(filepath.Separator)) {
			t.Errorf("cleared %s, outside the roots", p)
		}
	}
	// Again, there is nothing left to clear.
	if again, err := d.Prune(rec); err != nil || len(again) != 0 {
		t.Errorf("Prune() again = %v, %v", again, err)
	}
}

func TestPruneTouchesOnlyNamesATaskCanHave(t *testing.T) {
	parent := t.TempDir()
	d := Dirs{Outputs: run.Layout{State: filepath.Join(parent, "outputs")}, Own: filepath.Join(parent, "own")}
	// Beside the outputs root, which a run's ID of "../outside" would reach.
	beside := filepath.Join(parent, "outside")
	if err := os.MkdirAll(beside, 0o700); err != nil {
		t.Fatal(err)
	}
	rec := store.Record{ID: "KW-12", State: store.Merged, Task: task.Task{ID: "../outside"}, Runs: []store.Run{{TaskID: "../outside"}, {TaskID: "/etc"}}}
	if _, err := d.Prune(rec); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(beside); err != nil {
		t.Fatalf("a folder beside the outputs root went: %v", err)
	}
}

func TestPruneTakesOnlyAbsoluteRoots(t *testing.T) {
	for _, d := range []Dirs{{Own: t.TempDir()}, {Outputs: run.Layout{State: t.TempDir()}}, {Own: "own", Outputs: run.Layout{State: "out"}}} {
		if _, err := d.Prune(store.Record{ID: "KW-12"}); err == nil {
			t.Errorf("Prune() with roots %q and %q = nil", d.Own, d.Outputs.State)
		}
	}
}
