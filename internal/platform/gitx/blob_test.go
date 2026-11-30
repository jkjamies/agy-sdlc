package gitx

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestBlob(t *testing.T) {
	t.Parallel()
	r, base := newRepo(t)
	ctx := context.Background()
	got, err := r.Blob(ctx, base, ".github/ci.yml")
	if err != nil || string(got) != "on: push\n" {
		t.Fatalf("Blob() = %q, %v", got, err)
	}
	// A path that isn't a file at base reads as nothing, not an error.
	for _, p := range []string{"missing.txt", ".github"} {
		if got, err := r.Blob(ctx, base, p); err != nil || got != nil {
			t.Errorf("Blob(%q) = %q, %v; want nil, nil", p, got, err)
		}
	}
}

func TestBlobTakesPathsLiterally(t *testing.T) {
	t.Parallel()
	r, base := newRepo(t)
	ctx := context.Background()
	// ":/ci.yml" is pathspec magic for "ci.yml from the top"; as a literal
	// name it doesn't exist at base, and neither does a glob.
	for _, p := range []string{":/.github/ci.yml", ":(glob)**/ci.yml", ".github/*.yml"} {
		if got, err := r.Blob(ctx, base, p); err != nil || got != nil {
			t.Errorf("Blob(%q) = %q, %v; want nil, nil", p, got, err)
		}
	}
}

func TestTargetBlobsResolvesFilesDistinguishesNonBlobsAndHandlesTreeOverlap(t *testing.T) {
	t.Parallel()
	r, _ := newRepo(t)
	ctx := context.Background()

	// Create regular file, executable file, nested file, symlink, and submodule (gitlink).
	writeFile(t, filepath.Join(r.WorkTree, "pkg", "main.go"), "package pkg\n")
	writeFile(t, filepath.Join(r.WorkTree, "pkg", "nested", "deep.go"), "package nested\n")
	execPath := filepath.Join(r.WorkTree, "pkg", "run.sh")
	writeFile(t, execPath, "#!/bin/sh\nexit 0\n")
	if err := os.Chmod(execPath, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("main.go", filepath.Join(r.WorkTree, "pkg", "link.go")); err != nil {
		t.Fatal(err)
	}
	mustGit(t, r.WorkTree, "add", "-A")
	// Add a gitlink (mode 160000) directly to the index without requiring network or submodules.
	fakeCommit := "0123456789abcdef0123456789abcdef01234567"
	mustGit(t, r.WorkTree, "update-index", "--add", "--cacheinfo", "160000,"+fakeCommit+",vendor/submod")
	mustGit(t, r.WorkTree, "commit", "-q", "-m", "fixture")
	head, err := r.HeadSHA(ctx)
	if err != nil {
		t.Fatal(err)
	}

	// Empty and invalid-only inputs return an empty map without error.
	if empty, err := r.TargetBlobs(ctx, head, []string{"", "bad\x00path"}); err != nil || len(empty) != 0 {
		t.Fatalf("TargetBlobs(empty) = %+v, %v; want empty, nil", empty, err)
	}

	// Query overlapping directory + nested directory + children + symlink + submodule + absent + literal magic.
	queried := []string{
		"pkg",
		"pkg/main.go",
		"pkg/main.go", // duplicate
		"pkg/run.sh",
		"pkg/link.go",
		"pkg/nested",
		"pkg/nested/deep.go",
		"pkg/missing.go",
		"vendor/submod",
		":/.github/ci.yml",
		":(glob)**/main.go",
		"pkg/*.go",
	}
	got, err := r.TargetBlobs(ctx, head, queried)
	if err != nil {
		t.Fatalf("TargetBlobs() = %v", err)
	}
	for _, wantBlob := range []string{"pkg/main.go", "pkg/run.sh", "pkg/nested/deep.go"} {
		e := got[wantBlob]
		if e.Kind != TargetBlob || !isHex40(e.BlobSHA) {
			t.Errorf("TargetBlobs[%q] = %+v; want TargetBlob with 40-hex SHA", wantBlob, e)
		}
	}
	for _, wantNonBlob := range []string{"pkg", "pkg/nested", "pkg/link.go", "vendor/submod"} {
		e := got[wantNonBlob]
		if e.Kind != TargetNonBlob || e.BlobSHA != "" {
			t.Errorf("TargetBlobs[%q] = %+v; want TargetNonBlob with empty SHA", wantNonBlob, e)
		}
	}
	for _, wantAbsent := range []string{"pkg/missing.go", ":/.github/ci.yml", ":(glob)**/main.go", "pkg/*.go"} {
		if e := got[wantAbsent]; e.Kind != TargetAbsent || e.BlobSHA != "" {
			t.Errorf("TargetBlobs[%q] = %+v; want TargetAbsent", wantAbsent, e)
		}
	}
	if e, leaked := got["vendor"]; leaked {
		t.Errorf("TargetBlobs leaked unrequested parent dir vendor: %+v", e)
	}
	if _, err := r.TargetBlobs(ctx, "0000000000000000000000000000000000000000", []string{"pkg/main.go"}); err == nil {
		t.Fatal("TargetBlobs(bad rev) succeeded, want error")
	}
	if isHex40("short") || isHex40("0123456789ABCDEF0123456789abcdef01234567") {
		t.Fatal("isHex40 accepted invalid SHA")
	}
}
