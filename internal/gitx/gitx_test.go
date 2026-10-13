package gitx

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
)

func gitIn(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
}

func TestChangedSeesBothSidesOfAMove(t *testing.T) {
	dir := t.TempDir()
	gitIn(t, dir, "init", "-q", "-b", "main")
	if err := os.MkdirAll(filepath.Join(dir, ".github"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".github", "ci.yml"), []byte("on: push\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitIn(t, dir, "add", "-A")
	gitIn(t, dir, "commit", "-q", "-m", "base")
	ctx := context.Background()

	// The agent can't stage, so its move shows up as a deletion plus a new file.
	if err := os.Rename(filepath.Join(dir, ".github", "ci.yml"), filepath.Join(dir, "my file.yml")); err != nil {
		t.Fatal(err)
	}
	got, err := Changed(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(got, ".github/ci.yml") || !slices.Contains(got, "my file.yml") {
		t.Fatalf("unstaged move: Changed() = %v", got)
	}

	// A staged rename is reported as one entry naming both paths.
	gitIn(t, dir, "add", "-A")
	got, err = Changed(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(got, ".github/ci.yml") || !slices.Contains(got, "my file.yml") {
		t.Fatalf("staged rename: Changed() = %v", got)
	}

	head, err := HeadSHA(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	patch, files, err := Patch(ctx, dir, head)
	if err != nil || len(patch) == 0 || !slices.Contains(files, "my file.yml") {
		t.Fatalf("Patch() = %d bytes, %v, %v", len(patch), files, err)
	}
}
