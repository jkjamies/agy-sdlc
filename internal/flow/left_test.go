package flow

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/jkjamies/agy-sdlc/internal/task"
)

// writeOut writes files, by their names under out.
func writeOut(t *testing.T, out string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		p := filepath.Join(out, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// failedRun is a result whose last round's test check failed, after a
// build that passed, with a review and a patch.
func failedRun(id string) task.Result {
	return task.Result{TaskID: id, Outcome: task.NeedsHuman, Reason: "the checks failed", AgentSummary: "Fixed the parser.", Patch: "change.patch",
		Rounds: []task.Round{
			{N: 1, Checks: []task.CheckResult{{Name: "test", Log: "logs/round-1-test.log"}}},
			{N: 2, Checks: []task.CheckResult{{Name: "build", OK: true, Seconds: 12, Log: "logs/round-2-build.log"}, {Name: "test", Seconds: 41, Log: "logs/round-2-test.log"}},
				Review: &task.Review{Log: "review-2.ndjson"}},
		}}
}

func TestLeftIsWhatTheLastRunLeft(t *testing.T) {
	d := dirsFor(t)
	out := d.out("KW-12")
	writeResult(t, out, failedRun("KW-12"))
	writeOut(t, out, map[string]string{
		"change.patch":           "diff --git a/x b/x\n+fixed\n",
		"logs/round-1-test.log":  "an earlier round's",
		"logs/round-2-build.log": "built",
		"logs/round-2-test.log":  "--- FAIL: TestParse\n\xffbad byte\n",
		"logs/review-2.ndjson": `{"type":"finding","severity":" Major ","fileName":"x.go","startLine":3,"title":"off by one"}` + "\n" +
			// A finding with no title says what it is in its first line.
			`{"type":"finding","severity":"minor","fileName":"y.go","comment":"\n  Rename it.\nIt reads better."}` + "\n" +
			`{"type":"finding","severity":"minor","fileName":"z.go","codegenInstructions":"Handle nil.\nThen return."}` + "\n" +
			`{"type":"complete","status":"review_completed","findings":2}` + "\n",
	})
	l, err := d.Left("KW-12")
	if err != nil {
		t.Fatal(err)
	}
	want := Left{TaskID: "KW-12", Outcome: string(task.NeedsHuman), Reason: "the checks failed", Summary: "Fixed the parser.",
		Checks: []LeftCheck{{Name: "build", OK: true, Seconds: 12}, {Name: "test", Seconds: 41}},
		Failed: "test", Tail: "--- FAIL: TestParse\n�bad byte\n", TailAt: filepath.Join(out, "logs", "round-2-test.log"),
		Findings: []LeftFinding{{Severity: "major", File: "x.go", Line: 3, Title: "off by one"}, {Severity: "minor", File: "y.go", Title: "Rename it."},
			{Severity: "minor", File: "z.go", Title: "Handle nil."}},
		Patch: "diff --git a/x b/x\n+fixed\n", PatchAt: filepath.Join(out, "change.patch")}
	if !reflect.DeepEqual(l, want) {
		t.Fatalf("Left() = %+v\nwant %+v", l, want)
	}
	// A run that passed its checks, with no review or patch, left only
	// how it ended.
	writeResult(t, out, task.Result{TaskID: "KW-12", Outcome: task.ReadyForPR, Rounds: []task.Round{{N: 1, Checks: []task.CheckResult{{Name: "build", OK: true}}}}})
	if l, err := d.Left("KW-12"); err != nil || l.Failed != "" || l.Tail != "" || l.Patch != "" || l.Findings != nil || l.Missing != nil {
		t.Fatalf("Left() = %+v, %v", l, err)
	}
}

func TestLeftCutsWhatItShows(t *testing.T) {
	d := dirsFor(t)
	out := d.out("KW-12")
	res := failedRun("KW-12")
	res.Reason = strings.Repeat("é", maxLeftText+10)
	writeResult(t, out, res)
	var findings strings.Builder
	for i := range maxLeftFindings + 50 {
		fmt.Fprintf(&findings, `{"type":"finding","severity":"minor","fileName":"f%d.go","title":"t"}`+"\n", i)
	}
	// Lines whose length doesn't divide the sizes, so each cut lands in a
	// line.
	writeOut(t, out, map[string]string{
		"change.patch":          strings.Repeat("+abcd\n", maxLeftPatch),
		"logs/round-2-test.log": strings.Repeat("a line\n", maxLeftTail) + "THE END\n",
		"logs/review-2.ndjson":  findings.String(),
	})
	l, err := d.Left("KW-12")
	if err != nil {
		t.Fatal(err)
	}
	// The end of a log, where a failure says what it was, from a line's
	// start.
	if len(l.Tail) > maxLeftTail || len(l.Tail) < maxLeftTail-7 || !strings.HasPrefix(l.Tail, "a line\n") || !strings.HasSuffix(l.Tail, "THE END\n") {
		t.Errorf("tail of %d bytes: %q…%q", len(l.Tail), l.Tail[:min(len(l.Tail), 10)], l.Tail[max(0, len(l.Tail)-10):])
	}
	// The start of a patch, to a line's end, with the cut said.
	if len(l.Patch) != maxLeftPatch-maxLeftPatch%6 || !strings.HasSuffix(l.Patch, "+abcd\n") || !l.PatchCut || l.PatchAt == "" {
		t.Errorf("patch of %d bytes, cut %v, at %q", len(l.Patch), l.PatchCut, l.PatchAt)
	}
	if len(l.Findings) != maxLeftFindings || l.Findings[0].File != "f0.go" {
		t.Errorf("%d findings, the first %+v", len(l.Findings), l.Findings[0])
	}
	if n := utf8.RuneCountInString(l.Reason); n != maxLeftText {
		t.Errorf("a reason of %d characters", n)
	}
	// With no line end in reach, a cut is where the size says.
	writeOut(t, out, map[string]string{
		"change.patch":          strings.Repeat("x", maxLeftPatch+10),
		"logs/round-2-test.log": strings.Repeat("x", maxLeftTail+10),
	})
	if l, err = d.Left("KW-12"); err != nil || len(l.Patch) != maxLeftPatch || len(l.Tail) != maxLeftTail {
		t.Errorf("a patch of %d bytes and a tail of %d, %v", len(l.Patch), len(l.Tail), err)
	}
}

func TestLeftWithholdsWhatLooksLikeACredential(t *testing.T) {
	leak := "ghp_" + strings.Repeat("a1B2", 9)
	d := dirsFor(t)
	out := d.out("KW-12")
	res := failedRun("KW-12")
	res.Reason, res.AgentSummary, res.Rounds[1].Checks[0].Name = "pushed with "+leak, "used "+leak, "build "+leak
	writeResult(t, out, res)
	writeOut(t, out, map[string]string{
		"change.patch":          "+token = " + leak + "\n",
		"logs/round-2-test.log": "line one\ntoken=" + leak + "\nline three",
		"logs/review-2.ndjson":  `{"type":"finding","severity":"major","fileName":"x.go","title":"a token: ` + leak + `"}` + "\n",
	})
	l, err := d.Left("KW-12")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(fmt.Sprintf("%+v", l), leak) {
		t.Fatalf("Left() holds the credential: %+v", l)
	}
	for name, got := range map[string]string{"reason": l.Reason, "summary": l.Summary, "a check's name": l.Checks[0].Name, "the log's end": l.Tail,
		"patch": l.Patch, "finding": l.Findings[0].Title} {
		if got != leftWithheld {
			t.Errorf("%s = %q; want it withheld", name, got)
		}
	}
	// Where the patch and the log are, the owner can still look.
	if l.PatchAt != filepath.Join(out, "change.patch") || l.TailAt != filepath.Join(out, "logs", "round-2-test.log") || l.PatchCut {
		t.Errorf("PatchAt = %q, TailAt = %q, PatchCut %v", l.PatchAt, l.TailAt, l.PatchCut)
	}
	// A private key spans lines, and its lines alone don't look like one,
	// so a log is withheld whole.
	key := "-----BEGIN " + "PRIVATE KEY-----\nbodyOfTheKeyAlone\n-----END " + "PRIVATE KEY-----\n"
	writeOut(t, out, map[string]string{"logs/round-2-test.log": "line one\n" + key + "line three\n"})
	if l, err := d.Left("KW-12"); err != nil || l.Tail != leftWithheld {
		t.Errorf("a log with a private key: %q, %v", l.Tail, err)
	}
}

func TestLeftReadsNoLinkAndNothingOutside(t *testing.T) {
	outside := t.TempDir()
	writeOut(t, outside, map[string]string{"secret": "SENTINEL", "round-2-test.log": "SENTINEL"})
	link := func(t *testing.T, at, to string) {
		t.Helper()
		if err := os.RemoveAll(at); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(to, at); err != nil {
			t.Fatal(err)
		}
	}
	setup := func(t *testing.T) (Dirs, string) {
		t.Helper()
		d := dirsFor(t)
		out := d.out("KW-12")
		writeResult(t, out, failedRun("KW-12"))
		writeOut(t, out, map[string]string{"logs/round-2-test.log": "FAIL", "logs/review-2.ndjson": `{"type":"complete"}` + "\n"})
		return d, out
	}
	missing := func(t *testing.T, d Dirs, want ...string) Left {
		t.Helper()
		l, err := d.Left("KW-12")
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(fmt.Sprintf("%+v", l), "SENTINEL") {
			t.Fatalf("Left() read outside: %+v", l)
		}
		for _, w := range want {
			if !slices.Contains(l.Missing, w) {
				t.Errorf("Missing = %q; want %q in it", l.Missing, w)
			}
		}
		return l
	}
	// Each file a link out.
	d, out := setup(t)
	link(t, filepath.Join(out, "change.patch"), filepath.Join(outside, "secret"))
	link(t, filepath.Join(out, "logs", "round-2-test.log"), filepath.Join(outside, "secret"))
	link(t, filepath.Join(out, "logs", "review-2.ndjson"), filepath.Join(outside, "secret"))
	missing(t, d, "the patch", "the log of test", "the review's log")
	// A link to a file of the outputs' own, which os.Root would follow, is
	// a link still.
	d, out = setup(t)
	link(t, filepath.Join(out, "change.patch"), "result.json")
	if l := missing(t, d, "the patch"); l.Patch != "" {
		t.Errorf("read a patch through a link: %q", l.Patch)
	}
	// The logs directory a link out.
	d, out = setup(t)
	link(t, filepath.Join(out, "logs"), outside)
	missing(t, d, "the log of test", "the review's log")
	// A result naming files elsewhere names only those of its own outputs,
	// by their base names: the check's log is its own.
	d, out = setup(t)
	res := failedRun("KW-12")
	res.Patch = filepath.Join(outside, "secret")
	res.Rounds[1].Checks[1].Log = filepath.Join(outside, "round-2-test.log")
	res.Rounds[1].Review.Log = "../../secret"
	writeResult(t, out, res)
	if l := missing(t, d, "the patch", "the review's log"); l.Tail != "FAIL" {
		t.Errorf("tail %q; want the outputs' own log", l.Tail)
	}
	// A result that is a link is none.
	d, out = setup(t)
	link(t, filepath.Join(out, "result.json"), filepath.Join(outside, "secret"))
	if l, err := d.Left("KW-12"); err == nil {
		t.Fatalf("Left() = %+v through a linked result", l)
	}
}

func TestLeftIsOnlyATasksOwn(t *testing.T) {
	d := dirsFor(t)
	for _, id := range []string{"../x", "", "KW-12/../../x"} {
		if _, err := d.Left(id); err == nil {
			t.Errorf("Left(%q) = nil", id)
		}
	}
	if _, err := d.Left("KW-12"); err == nil {
		t.Error("Left() of a task with no outputs = nil")
	}
	out := d.out("KW-12")
	writeResult(t, out, failedRun("KW-13"))
	if _, err := d.Left("KW-12"); err == nil || !strings.Contains(err.Error(), "KW-13") {
		t.Errorf("Left() of another task's result = %v", err)
	}
	writeOut(t, out, map[string]string{"result.json": "{"})
	if _, err := d.Left("KW-12"); err == nil {
		t.Error("Left() of a result that doesn't parse = nil")
	}
}
