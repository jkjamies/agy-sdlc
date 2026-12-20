package turn

import (
	"strings"
	"testing"

	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

func TestGroupDuplicateChecksAndCheckList(t *testing.T) {
	t.Parallel()
	checks := []task.Check{
		{ID: "C1", Name: "test (ubuntu-latest)", Summary: "exit 1", Text: "2026-12-20T10:00:01Z FAIL TestAuth /home/runner/work/repo/repo/auth.go"},
		{ID: "C2", Name: "test (macos-latest)", Summary: "exit 1", Text: "2026-12-20T10:01:02Z FAIL TestAuth /home/runner/work/other/other/auth.go"},
		{ID: "C3", Name: "empty-a"},
		{ID: "C4", Name: "empty-b"},
		{ID: "C5", Name: "lint", Summary: "unused import", Text: "foo.go:3"},
	}
	groups := GroupDuplicateChecks(checks)
	if len(groups) != 4 {
		t.Fatalf("got %d groups, want 4: %+v", len(groups), groups)
	}
	if len(groups[0].Members) != 2 {
		t.Fatalf("expected C1+C2 grouped, got %+v", groups[0])
	}
	out, clipped := CheckList(checks, map[string]string{"C1": "/tmp/c1.log"})
	if clipped {
		t.Fatal("unexpectedly clipped")
	}
	if !strings.Contains(out, "C1, C2: test (ubuntu-latest) [+1 identical: test (macos-latest)]") {
		t.Fatalf("CheckList missing dedupe header:\n%s", out)
	}
	if !strings.Contains(out, "C5: lint\n") {
		t.Fatalf("unique check format changed:\n%s", out)
	}
}
