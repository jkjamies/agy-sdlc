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
