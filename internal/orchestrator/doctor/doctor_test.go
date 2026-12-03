package doctor

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAProgramIsFoundOnThePathOrSaysHowToGetIt(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	if r := Program("git", "install git", false); r.Status != OK || r.Detail != filepath.Join(bin, "git") {
		t.Fatalf("Program(git) = %+v", r)
	}
	if r := Program("coderabbit", "install it", false); r.Status != Fail || r.Fix != "install it" {
		t.Fatalf("Program(coderabbit) = %+v; a missing program fails, with its fix", r)
	}
	if r := Program("terminal-notifier", "brew install terminal-notifier", true); r.Status != Warn {
		t.Fatalf("Program(terminal-notifier) = %+v; an optional one only warns", r)
	}
}

func TestTheFrameworksFoldersArePrivateAndChecksRun(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if r := Private(dir); r.Status != OK {
		t.Fatalf("Private(700) = %+v", r)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if r := Private(dir); r.Status != Warn || !strings.Contains(r.Fix, "chmod 700") || r.Name != "folder" {
		t.Fatalf("Private(755) = %+v", r)
	}
	if r := Private(filepath.Join(dir, "missing")); r.Status != OK {
		t.Fatalf("Private(missing) = %+v; it will be made private", r)
	}
	file := filepath.Join(dir, "file.txt")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if r := Private(file); r.Status != Fail || !strings.Contains(r.Detail, "not a directory") {
		t.Fatalf("Private(file) = %+v", r)
	}
	if r := Private(filepath.Join(file, "child")); r.Status != Fail {
		t.Fatalf("Private(non-dir parent) = %+v", r)
	}
	if os.Getuid() != 0 {
		if r := Private("/"); r.Status != Fail || !strings.Contains(r.Detail, "another user") {
			t.Fatalf("Private(/) = %+v", r)
		}
	}
	// A link sends what goes there elsewhere, however private its target.
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	if r := Private(link); r.Status != Fail || !strings.Contains(r.Detail, "link") {
		t.Fatalf("Private(link) = %+v", r)
	}
	if !Failed([]Result{{Status: OK}, {Status: Fail}}) || Failed([]Result{{Status: Warn}}) {
		t.Fatal("Failed() counts fails alone")
	}
	if !Inside("/a/b/c", "/a/b") || Inside("/a/bc", "/a/b") {
		t.Fatal("Inside() unexpected")
	}
	if foldFor("darwin", "/Users/Me") != "/users/me" || foldFor("linux", "/Users/Me") != "/Users/Me" {
		t.Fatal("foldFor() unexpected")
	}
	got := Run(context.Background(), nil, CheckerFunc(func(context.Context) []Result {
		return []Result{{Name: "rt", Status: OK, Detail: "ready"}}
	}))
	if len(got) != 1 || got[0].Name != "rt" || got[0].Status != OK {
		t.Fatalf("Run() = %+v", got)
	}
}
