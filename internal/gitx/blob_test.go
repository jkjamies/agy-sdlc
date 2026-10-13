package gitx

import (
	"context"
	"testing"
)

func TestBlob(t *testing.T) {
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
