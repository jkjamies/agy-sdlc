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

	// Distinct filenames under macOS /var/folders/<x>/<y>/T/ must stay separate.
	macGroups := GroupDuplicateChecks([]task.Check{
		{ID: "M1", Name: "test (a)", Summary: "exit 1", Text: "open /var/folders/ab/cd/T/config-alpha.json: no such file"},
		{ID: "M2", Name: "test (b)", Summary: "exit 1", Text: "open /var/folders/xy/zw/T/config-beta.json: no such file"},
	})
	if len(macGroups) != 2 {
		t.Fatalf("distinct /var/folders files falsely collapsed: %+v", macGroups)
	}

	// Empty-Text generic summaries collapse matrix legs of the same job, not unrelated jobs.
	sumGroups := GroupDuplicateChecks([]task.Check{
		{ID: "S1", Name: "test (ubuntu)", Summary: "exit 1"},
		{ID: "S2", Name: "test (macos)", Summary: "exit 1"},
		{ID: "S3", Name: "lint (go)", Summary: "exit 1"},
	})
	if len(sumGroups) != 2 || len(sumGroups[0].Members) != 2 || sumGroups[1].Primary.ID != "S3" {
		t.Fatalf("empty-Text generic summary grouping unexpected: %+v", sumGroups)
	}
}
