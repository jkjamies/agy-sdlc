package flow

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jkjamies/agy-sdlc/internal/platform/task"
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
	return task.Result{TaskID: id, Repo: "demo", Ticket: task.Ticket{Source: "jira", Key: id, Title: "Fix parser", Body: "Handle edge case."},
		Outcome: task.NeedsHuman, Reason: "the checks failed", AgentSummary: "Fixed the parser.", Patch: "change.patch",
		Rounds: []task.Round{
			{N: 1, Checks: []task.CheckResult{{Name: "test", Log: "logs/round-1-test.log"}}},
			{N: 2, Checks: []task.CheckResult{{Name: "build", OK: true, Seconds: 12, Log: "logs/round-2-build.log"}, {Name: "test", Seconds: 41, Log: "logs/round-2-test.log"}},
				Review: &task.Review{Log: "review-2.ndjson"}},
		}}
}

func TestLeftIsWhatTheLastRunLeft(t *testing.T) {
	t.Parallel()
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
		Patch: "diff --git a/x b/x\n+fixed\n", PatchAt: filepath.Join(out, "change.patch"),
		Rounds: []RoundSummary{
			{N: 1, Checks: []LeftCheck{{Name: "test"}}},
			{N: 2, Checks: []LeftCheck{{Name: "build", OK: true, Seconds: 12}, {Name: "test", Seconds: 41}}, Review: &LeftReview{}},
		}}
	if !reflect.DeepEqual(l, want) {
		t.Fatalf("Left() = %+v\nwant %+v", l, want)
	}
	// A run that passed its checks, with no review or patch, left only
	// how it ended.
	started := time.Date(2026, 11, 21, 16, 0, 0, 0, time.UTC)
	finished := started.Add(3 * time.Minute)
	writeResult(t, out, task.Result{TaskID: "KW-12", StartedAt: started, FinishedAt: finished, Outcome: task.ReadyForPR, Rounds: []task.Round{{N: 1, Checks: []task.CheckResult{{Name: "build", OK: true}}}}})
	if l, err := d.Left("KW-12"); err != nil || !l.StartedAt.Equal(started) || !l.FinishedAt.Equal(finished) || l.Failed != "" || l.Tail != "" || l.Patch != "" || l.Findings != nil || l.Missing != nil {
		t.Fatalf("Left() = %+v, %v", l, err)
	}
}

func TestLeftCutsWhatItShows(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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

func TestLeftIncludesAgentStepsWhenNoCheckFailedAndWithholdsSecrets(t *testing.T) {
	t.Parallel()
	d := dirsFor(t)
	out := d.out("KW-14")
	res := task.Result{
		TaskID:  "KW-14",
		Outcome: task.Failed,
		Reason:  "agent run untrusted: agy stalled for 20m0s without output",
		Rounds:  []task.Round{{N: 1, AgentLog: "logs/agent-1.steps.log"}},
	}
	writeResult(t, out, res)
	writeOut(t, out, map[string]string{
		"logs/agent-1.steps.log": strings.Repeat("[+1.0s] step read_file \"a.go\"\n", maxLeftTail) + "[+1200.0s] result stalled=20m0s\n",
	})
	l, err := d.Left("KW-14")
	if err != nil {
		t.Fatal(err)
	}
	if len(l.Steps) > maxLeftTail || !strings.HasPrefix(l.Steps, "[+1.0s] step") || !strings.HasSuffix(l.Steps, "stalled=20m0s\n") {
		t.Fatalf("Steps len = %d, content = %q", len(l.Steps), l.Steps)
	}
	if l.StepsAt != filepath.Join(out, "logs", "agent-1.steps.log") {
		t.Fatalf("StepsAt = %q", l.StepsAt)
	}

	leak := "ghp_" + strings.Repeat("a1B2", 9)
	writeOut(t, out, map[string]string{
		"logs/agent-1.steps.log": "[+1.0s] step \"" + leak + "\"\n",
	})
	l, err = d.Left("KW-14")
	if err != nil {
		t.Fatal(err)
	}
	if l.Steps != leftWithheld || strings.Contains(fmt.Sprintf("%+v", l), leak) {
		t.Fatalf("Steps = %q, want withheld", l.Steps)
	}

	if err := os.Remove(filepath.Join(out, "logs", "agent-1.steps.log")); err != nil {
		t.Fatal(err)
	}
	l, err = d.Left("KW-14")
	if err != nil || l.Steps != "" || !slices.Contains(l.Missing, "the agent's step log") {
		t.Fatalf("missing step log: Left() = %+v, %v", l, err)
	}

	res.Outcome = task.ReadyForPR
	writeResult(t, out, res)
	writeOut(t, out, map[string]string{"logs/agent-1.steps.log": "[+1.0s] init\n"})
	l, err = d.Left("KW-14")
	if err != nil || l.Steps != "" || l.StepsAt != "" {
		t.Fatalf("publishable run should omit agent step log: %+v, %v", l, err)
	}
}

func TestHasPatchChecksRegularNonEmptySavedPatch(t *testing.T) {
	t.Parallel()
	d := dirsFor(t)
	scope := task.Task{
		ID:     "KW-12",
		Kind:   task.KindNew,
		Repo:   "demo",
		Ticket: task.Ticket{Source: "jira", Key: "KW-12", Title: "Fix parser", Body: "Handle edge case."},
	}
	if err := d.HasPatch(task.Task{ID: "../bad"}); err == nil {
		t.Fatal("HasPatch accepted unsafe task ID")
	}
	if err := d.HasPatch(scope); err == nil || !strings.Contains(err.Error(), "use retry") {
		t.Fatalf("HasPatch without outputs = %v", err)
	}

	out := d.out("KW-12")
	if err := os.MkdirAll(out, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := d.HasPatch(scope); err == nil || !strings.Contains(err.Error(), "missing or unreadable") {
		t.Fatalf("HasPatch without result.json = %v", err)
	}
	writeResult(t, out, task.Result{TaskID: "OTHER-1", Outcome: task.NeedsHuman, Patch: "change.patch"})
	if err := d.HasPatch(scope); err == nil || !strings.Contains(err.Error(), "OTHER-1") {
		t.Fatalf("HasPatch with mismatched TaskID = %v", err)
	}
	writeResult(t, out, task.Result{TaskID: "KW-12", Outcome: task.NeedsHuman, Reason: "no edits"})
	if err := d.HasPatch(scope); err == nil || !strings.Contains(err.Error(), "no saved patch") {
		t.Fatalf("HasPatch without Patch field = %v", err)
	}
	writeOut(t, out, map[string]string{"change.patch": "diff --git a/x b/x\n+ok\n"})
	writeResult(t, out, task.Result{TaskID: "KW-12", Outcome: task.NeedsHuman, Patch: "change.patch"})
	if err := d.HasPatch(scope); err == nil || !strings.Contains(err.Error(), "earlier repository or ticket scope") {
		t.Fatalf("HasPatch with unscoped result = %v", err)
	}

	writeResult(t, out, failedRun("KW-12"))
	otherRepo := scope
	otherRepo.Repo = "other"
	if err := d.HasPatch(otherRepo); err == nil || !strings.Contains(err.Error(), "earlier repository or ticket scope") {
		t.Fatalf("HasPatch with mismatched repo = %v", err)
	}
	editedTicket := scope
	editedTicket.Ticket.Body = "Updated ticket body."
	if err := d.HasPatch(editedTicket); err == nil || !strings.Contains(err.Error(), "earlier repository or ticket scope") {
		t.Fatalf("HasPatch with edited ticket = %v", err)
	}

	if err := os.Remove(filepath.Join(out, "change.patch")); err != nil {
		t.Fatal(err)
	}
	if err := d.HasPatch(scope); err == nil || !strings.Contains(err.Error(), "missing") {
		t.Fatalf("HasPatch with missing change.patch = %v", err)
	}

	writeOut(t, out, map[string]string{"change.patch": ""})
	if err := d.HasPatch(scope); err == nil || !strings.Contains(err.Error(), "empty") {
		t.Fatalf("HasPatch with empty change.patch = %v", err)
	}

	_ = os.Remove(filepath.Join(out, "change.patch"))
	if err := os.Symlink("result.json", filepath.Join(out, "change.patch")); err != nil {
		t.Fatal(err)
	}
	if err := d.HasPatch(scope); err == nil || !strings.Contains(err.Error(), "use retry") {
		t.Fatalf("HasPatch with symlink change.patch = %v", err)
	}

	_ = os.Remove(filepath.Join(out, "change.patch"))
	if err := syscall.Mkfifo(filepath.Join(out, "change.patch"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := d.HasPatch(scope); err == nil || !strings.Contains(err.Error(), "use retry") {
		t.Fatalf("HasPatch with FIFO change.patch = %v", err)
	}

	_ = os.Remove(filepath.Join(out, "change.patch"))
	writeOut(t, out, map[string]string{"change.patch": "diff --git a/x b/x\n+ok\n"})
	if err := d.HasPatch(scope); err != nil {
		t.Fatalf("HasPatch with valid change.patch = %v", err)
	}
	lowerScope := scope
	lowerScope.ID = "kw-12"
	if err := d.HasPatch(lowerScope); err != nil {
		t.Fatalf("HasPatch with case-folded ID = %v", err)
	}
}

func TestLeftSumsAndClampsUsageAcrossRounds(t *testing.T) {
	t.Parallel()
	d := dirsFor(t)
	out := d.out("KW-13")
	res := task.Result{
		TaskID:  "KW-13",
		Outcome: task.ReadyForPR,
		Rounds: []task.Round{
			{N: 1, Tokens: 1200, Usage: task.Usage{Input: 1000, Output: 200, Thinking: 50, CacheRead: 4000}},
			{N: 2, Tokens: 400, Usage: task.Usage{Input: -10, Output: 400, Thinking: 120, CacheRead: 6000}},
		},
	}
	writeResult(t, out, res)
	l, err := d.Left("KW-13")
	if err != nil {
		t.Fatal(err)
	}
	wantTotal := task.Usage{Input: 1000, Output: 600, Thinking: 170, CacheRead: 10000}
	wantR2 := task.Usage{Input: 0, Output: 400, Thinking: 120, CacheRead: 6000}
	if l.Usage != wantTotal || len(l.Rounds) != 2 || l.Rounds[1].Usage != wantR2 {
		t.Fatalf("Left usage = %+v (rounds %+v)", l.Usage, l.Rounds)
	}
}

func TestPassesReadsArchivedPassesWithConfinementAndRedaction(t *testing.T) {
	t.Parallel()
	d := dirsFor(t)
	if _, err := d.Passes("../bad"); err == nil {
		t.Fatal("Passes accepted unsafe task ID")
	}
	if got, err := d.Passes("KW-20"); err != nil || len(got) != 0 {
		t.Fatalf("Passes(missing) = %+v, %v", got, err)
	}

	attemptsDir := filepath.Join(d.Outputs.For("KW-20").State, "attempts")
	p1 := filepath.Join(attemptsDir, "0001")
	p2 := filepath.Join(attemptsDir, "0002")
	writeResult(t, p1, task.Result{
		TaskID: "KW-20", Mode: "implementing", Outcome: task.Failed, Reason: "tests failed",
		Rounds: []task.Round{{N: 1, Checks: []task.CheckResult{{Name: "test", OK: false, Seconds: 4, Log: "logs/round-1-test.log"}}, Verdict: "check test failed"}},
	})
	writeOut(t, p1, map[string]string{"logs/round-1-test.log": "--- FAIL: TestA\n"})

	leak := "ghp_" + strings.Repeat("a1B2", 9)
	writeResult(t, p2, task.Result{
		TaskID: "KW-20", Mode: "continue", Outcome: task.Failed, Reason: "agent run untrusted: agy stalled",
		Rounds: []task.Round{{N: 1, AgentLog: "logs/agent-1.steps.log", Verdict: "agent run untrusted: agy stalled"}},
	})
	writeOut(t, p2, map[string]string{"logs/agent-1.steps.log": "[+1.0s] token=" + leak + "\n"})

	outside := t.TempDir()
	writeResult(t, outside, task.Result{TaskID: "KW-20", Outcome: task.ReadyForPR})
	if err := os.Symlink(outside, filepath.Join(attemptsDir, "0003")); err != nil {
		t.Fatal(err)
	}

	passes, err := d.Passes("KW-20")
	if err != nil {
		t.Fatalf("Passes() = %v", err)
	}
	if len(passes) != 2 || passes[0].Seq != 1 || passes[1].Seq != 2 {
		t.Fatalf("Passes() = %+v; want 2 passes (skipping symlink 0003)", passes)
	}
	if passes[0].Left.Mode != "implementing" || passes[0].Left.Failed != "test" || !strings.Contains(passes[0].Left.Tail, "FAIL: TestA") {
		t.Fatalf("pass 1 = %+v", passes[0].Left)
	}
	if passes[1].Left.Mode != "continue" || passes[1].Left.Steps != leftWithheld || strings.Contains(fmt.Sprintf("%+v", passes[1]), leak) {
		t.Fatalf("pass 2 did not withhold credential: %+v", passes[1].Left)
	}
}

func TestLatestAttemptResultMatchesIssuedAndConfinesSymlinks(t *testing.T) {
	t.Parallel()
	d := dirsFor(t)
	if _, _, err := d.LatestAttemptResult("../bad", time.Time{}); err == nil {
		t.Fatal("LatestAttemptResult accepted unsafe task ID")
	}
	if _, ok, err := d.LatestAttemptResult("KW-25", time.Now()); err != nil || ok {
		t.Fatalf("LatestAttemptResult(missing) = %v, %v; want false, nil", ok, err)
	}

	t1 := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)
	t2 := t1.Add(10 * time.Minute)
	attemptsDir := filepath.Join(d.Outputs.For("KW-25").State, "attempts")
	writeResult(t, filepath.Join(attemptsDir, "0001"), task.Result{
		TaskID: "KW-25", Issued: t1, Mode: "implementing", Outcome: task.NeedsHuman, TotalTokens: 500, FinishedAt: t1.Add(time.Minute),
	})
	writeResult(t, filepath.Join(attemptsDir, "0002"), task.Result{
		TaskID: "KW-25", Issued: t2, Mode: "continue", Outcome: task.Failed, TotalTokens: 900, FinishedAt: t2.Add(time.Minute),
	})
	outside := t.TempDir()
	writeResult(t, outside, task.Result{
		TaskID: "KW-25", Issued: t2, Mode: "continue", Outcome: task.ReadyForPR, TotalTokens: 9999, FinishedAt: t2.Add(2 * time.Minute),
	})
	if err := os.Symlink(outside, filepath.Join(attemptsDir, "0003")); err != nil {
		t.Fatal(err)
	}
	// In-root attempt symlink pointing inside attemptsDir must also be skipped independently of os.Root confinement.
	inRootAttemptTarget := filepath.Join(attemptsDir, "real-target")
	writeResult(t, inRootAttemptTarget, task.Result{
		TaskID: "KW-25", Issued: t2, Mode: "continue", Outcome: task.ReadyForPR, TotalTokens: 7777, FinishedAt: t2.Add(3 * time.Minute),
	})
	if err := os.Symlink("real-target", filepath.Join(attemptsDir, "0004")); err != nil {
		t.Fatal(err)
	}

	got, ok, err := d.LatestAttemptResult("KW-25", t2)
	if err != nil || !ok || got.TotalTokens != 900 || got.Mode != "continue" {
		t.Fatalf("LatestAttemptResult(t2) = %+v, %v, %v; want 0002 (skipping outside and in-root symlinks 0003/0004)", got, ok, err)
	}
	if passes, perr := d.Passes("KW-25"); perr != nil || len(passes) != 2 {
		t.Fatalf("Passes(KW-25) = %+v, %v; want 2 real passes (skipping outside and in-root symlinks)", passes, perr)
	}
	if _, ok, err := d.LatestAttemptResult("KW-25", t2.Add(time.Hour)); err != nil || ok {
		t.Fatalf("LatestAttemptResult(unmatched issued) = %v, %v; want false, nil", ok, err)
	}

	// Keep searching past a newer archived result lacking FinishedAt to find an older countable match.
	zeroFinDir := filepath.Join(d.Outputs.For("KW-26").State, "attempts")
	writeResult(t, filepath.Join(zeroFinDir, "0001"), task.Result{
		TaskID: "KW-26", Issued: t2, Mode: "continue", Outcome: task.Failed, TotalTokens: 850, FinishedAt: t2.Add(time.Minute),
	})
	writeResult(t, filepath.Join(zeroFinDir, "0002"), task.Result{
		TaskID: "KW-26", Issued: t2, Mode: "continue", Outcome: task.Failed, TotalTokens: 1400,
	})
	gotZeroFin, ok, err := d.LatestAttemptResult("KW-26", t2)
	if err != nil || !ok || gotZeroFin.TotalTokens != 850 {
		t.Fatalf("LatestAttemptResult(zero FinishedAt in newest) = %+v, %v, %v; want fallback to 0001 (850 tokens)", gotZeroFin, ok, err)
	}

	// Symlinked task directory and symlinked attempts directory must both be refused,
	// both when escaping outside the root and when staying inside the root.
	escapeDir := t.TempDir()
	writeResult(t, filepath.Join(escapeDir, "attempts", "0001"), task.Result{
		TaskID: "KW-SYM-TASK", Issued: t2, Outcome: task.ReadyForPR, TotalTokens: 123, FinishedAt: t2.Add(time.Minute),
	})
	if err := os.MkdirAll(d.Outputs.State, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(escapeDir, d.Outputs.For("KW-SYM-TASK").State); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Passes("KW-SYM-TASK"); err == nil {
		t.Fatal("Passes followed outside-root symlinked task directory")
	}
	if _, _, err := d.LatestAttemptResult("KW-SYM-TASK", t2); err == nil {
		t.Fatal("LatestAttemptResult followed outside-root symlinked task directory")
	}

	inRootTaskTarget := filepath.Join(d.Outputs.State, "kw-real-task")
	writeResult(t, filepath.Join(inRootTaskTarget, "attempts", "0001"), task.Result{
		TaskID: "KW-SYM-INROOT-TASK", Issued: t2, Outcome: task.ReadyForPR, TotalTokens: 321, FinishedAt: t2.Add(time.Minute),
	})
	if err := os.Symlink("kw-real-task", d.Outputs.For("KW-SYM-INROOT-TASK").State); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Passes("KW-SYM-INROOT-TASK"); err == nil {
		t.Fatal("Passes followed in-root symlinked task directory")
	}
	if _, _, err := d.LatestAttemptResult("KW-SYM-INROOT-TASK", t2); err == nil {
		t.Fatal("LatestAttemptResult followed in-root symlinked task directory")
	}

	symAttTask := d.Outputs.For("KW-SYM-ATT").State
	if err := os.MkdirAll(symAttTask, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(escapeDir, "attempts"), filepath.Join(symAttTask, "attempts")); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Passes("KW-SYM-ATT"); err == nil {
		t.Fatal("Passes followed outside-root symlinked attempts directory")
	}
	if _, _, err := d.LatestAttemptResult("KW-SYM-ATT", t2); err == nil {
		t.Fatal("LatestAttemptResult followed outside-root symlinked attempts directory")
	}

	symAttInRoot := d.Outputs.For("KW-SYM-INROOT-ATT").State
	writeResult(t, filepath.Join(symAttInRoot, "real-attempts", "0001"), task.Result{
		TaskID: "KW-SYM-INROOT-ATT", Issued: t2, Outcome: task.ReadyForPR, TotalTokens: 456, FinishedAt: t2.Add(time.Minute),
	})
	if err := os.Symlink("real-attempts", filepath.Join(symAttInRoot, "attempts")); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Passes("KW-SYM-INROOT-ATT"); err == nil {
		t.Fatal("Passes followed in-root symlinked attempts directory")
	}
	if _, _, err := d.LatestAttemptResult("KW-SYM-INROOT-ATT", t2); err == nil {
		t.Fatal("LatestAttemptResult followed in-root symlinked attempts directory")
	}
}
