package workspace

import (
	"context"
	"strings"
	"testing"

	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
)

func TestEnsureSeedCommitUsesFetchSeedFn(t *testing.T) {
	t.Parallel()
	seedSHA := strings.Repeat("a", 40)
	curSHA := strings.Repeat("b", 40)
	var gotURL, gotRef, gotSeed, gotCur string
	w := &Workspace{
		Config: repoconfig.Config{CloneURL: "https://github.com/owner/repo.git"},
		FetchSeedFn: func(_ context.Context, cloneURL, baseRef, seedBaseSHA, currentBaseSHA string) error {
			gotURL, gotRef, gotSeed, gotCur = cloneURL, baseRef, seedBaseSHA, currentBaseSHA
			return nil
		},
	}
	if err := w.EnsureSeedCommit(context.Background(), "main", seedSHA, curSHA); err != nil {
		t.Fatalf("EnsureSeedCommit: %v", err)
	}
	if gotURL != "https://github.com/owner/repo.git" || gotRef != "main" || gotSeed != seedSHA || gotCur != curSHA {
		t.Fatalf("FetchSeedFn got (%q, %q, %q, %q)", gotURL, gotRef, gotSeed, gotCur)
	}
}
