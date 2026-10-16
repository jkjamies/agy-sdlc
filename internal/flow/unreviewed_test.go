package flow

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jkjamies/agy-sdlc/internal/task"
)

// notFound is the worker's reason when the CodeRabbit CLI couldn't start.
const notFound = "every check passed, but the CodeRabbit review failed to run: start coderabbit: executable file not found"

// publishUnreviewed publishes an unreviewed result of a new task's run, its
// change already pushed, over rec. again publishes it once more, as the
// next pass would.
func publishUnreviewed(t *testing.T, f *fakeGitHub, rec Published) (p Published, dirs Dirs, again func() (Published, error), err error) {
	t.Helper()
	ac, cfg, dirs := appOn(t, f)
	tk := task.Task{ID: "KW-1", Kind: task.KindNew, Repo: "kw", BaseRef: "main", Ticket: task.Ticket{Source: "jira", Key: "KW-1", Title: "Greet"}, Issued: issued}
	writeResult(t, dirs.out(tk.ID), task.Result{TaskID: tk.ID, Outcome: task.Unreviewed, Reason: notFound, AgentSummary: "greeted",
		BaseSHA: sha, Patch: "change.patch"})
	rec.Commit, rec.Branch, rec.Issued = sha, "agy/KW-1", issued
	if err := os.MkdirAll(filepath.Dir(dirs.record(tk.ID)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(dirs.record(tk.ID), rec); err != nil {
		t.Fatal(err)
	}
	again = func() (Published, error) { return Publish(context.Background(), ac, tk, cfg, dirs) }
	p, err = again()
	return p, dirs, again, err
}

func TestAnUnreviewedChangeOpensAsADraftForItsOwner(t *testing.T) {
	f := &fakeGitHub{t: t}
	p, dirs, again, err := publishUnreviewed(t, f, Published{})
	if err != nil || p.PR != 7 || !p.Draft || !p.Labeled || !p.HandedOff || p.ReviewRequested || p.Unreviewed != notFound {
		t.Fatalf("Publish() = %+v, %v", p, err)
	}
	// It opens a draft, labels it the agent's, then hands it to the owner:
	// their label, the assignment and why. Nothing readies it, and no one
	// else is asked to review it.
	want := "POST /repos/o/r/pulls|POST /repos/o/r/issues/7/labels|POST /repos/o/r/issues/7/labels|POST /repos/o/r/issues/7/assignees|POST /repos/o/r/issues/7/comments"
	if got := strings.Join(f.writes(), "|"); got != want {
		t.Fatalf("writes = %v, want %v", got, want)
	}
	if body := f.body("POST /repos/o/r/pulls"); !strings.Contains(body, "No CodeRabbit review covers this change") || !strings.Contains(body, `"draft":true`) {
		t.Fatalf("opened %s", body)
	}
	if notes := f.commentBodies(); len(notes) != 1 || !strings.Contains(notes[0], "stays a draft until they make it ready") || !strings.Contains(notes[0], "executable file not found") {
		t.Fatalf("comments = %q", notes)
	}
	if held, err := dirs.held("kw", 7); err != nil || !held {
		t.Fatalf("held = %v, %v; the publisher's own record holds the draft for the owner", held, err)
	}
	if _, err := again(); !errors.Is(err, ErrAlreadyPublished) {
		t.Fatalf("publishing again: %v; every step is done", err)
	}
}

func TestTheRecordKeepsTheReasonOnALineAndShort(t *testing.T) {
	if got := oneLine("a\n\tb  c", 10); got != "a b c" {
		t.Errorf("oneLine() = %q", got)
	}
	if got := oneLine(strings.Repeat("é", 600), maxUnreviewed); len([]rune(got)) != maxUnreviewed {
		t.Errorf("oneLine() kept %d characters, want %d", len([]rune(got)), maxUnreviewed)
	}
}

func TestWithoutDraftsAnUnreviewedChangeAsksOnlyItsOwner(t *testing.T) {
	f := &fakeGitHub{t: t, noDrafts: true}
	p, _, _, err := publishUnreviewed(t, f, Published{})
	if err != nil || p.Draft || p.ReviewRequested || !p.HandedOff {
		t.Fatalf("Publish() = %+v, %v", p, err)
	}
	want := "POST /repos/o/r/pulls|POST /repos/o/r/pulls|POST /repos/o/r/issues/7/labels|POST /repos/o/r/issues/7/labels|POST /repos/o/r/issues/7/assignees|POST /repos/o/r/issues/7/comments"
	if got := strings.Join(f.writes(), "|"); got != want {
		t.Fatalf("writes = %v, want %v; the repository's reviewers aren't asked", got, want)
	}
	if notes := f.commentBodies(); len(notes) != 1 || !strings.Contains(notes[0], "waits for its owner") || strings.Contains(notes[0], "stays a draft") {
		t.Fatalf("comments = %q", notes)
	}
}

func TestAnUnreviewedHandoffThatFailedIsMadeByTheNextPass(t *testing.T) {
	f := &fakeGitHub{t: t, failOn: "/issues/7/assignees"}
	p, _, again, err := publishUnreviewed(t, f, Published{})
	if err == nil || p.PR != 7 || !p.Labeled || p.HandedOff {
		t.Fatalf("Publish() = %+v, %v; the handoff is a step of its own", p, err)
	}
	f.failOn = ""
	if p, err = again(); err != nil || !p.HandedOff {
		t.Fatalf("Publish() = %+v, %v", p, err)
	}
	opened := 0
	for _, w := range f.writes() {
		if w == "POST /repos/o/r/pulls" {
			opened++
		}
	}
	if opened != 1 {
		t.Fatalf("writes = %v; it hands off the draft it opened, and opens no other", f.writes())
	}
}

func TestAnUnreviewedFixGoesToTheOwnerAndKeepsTheDraft(t *testing.T) {
	f := &fakeGitHub{t: t}
	ac, cfg, dirs := appOn(t, f)
	pr, d := decision()
	tk := resolveTask(ac, cfg, pr, d)
	tk.Issued = issued
	// Its fix is pushed already, as rec records, so the threads are left.
	if err := os.MkdirAll(filepath.Dir(dirs.record(tk.ID)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(dirs.record(tk.ID), Published{Commit: sha, Branch: "agy/KW-1", Issued: issued}); err != nil {
		t.Fatal(err)
	}
	writeResult(t, dirs.out(tk.ID), task.Result{TaskID: tk.ID, Outcome: task.Unreviewed, BaseSHA: sha, Patch: "change.patch",
		Reason:  "every check passed; the repo config turns the CodeRabbit review off",
		Threads: []task.ThreadOutcome{{ID: "T1", CommentID: 41, Verdict: task.VerdictFixed, Note: "renamed"}}})
	p, err := Publish(context.Background(), ac, tk, cfg, dirs)
	if err != nil || !p.Answered || !p.HandedOff || strings.Join(p.Replied, ",") != "T1" {
		t.Fatalf("Publish() = %+v, %v", p, err)
	}
	want := "POST /repos/o/r/pulls/7/comments/41/replies|POST /repos/o/r/issues/7/labels|POST /repos/o/r/issues/7/assignees|POST /repos/o/r/issues/7/comments"
	if got := strings.Join(f.writes(), "|"); got != want {
		t.Fatalf("writes = %v, want %v; it answers the thread, then hands off without readying anything", got, want)
	}
	if notes := f.commentBodies(); len(notes) != 1 || !strings.Contains(notes[0], "no CodeRabbit review covers that change") || !strings.Contains(notes[0], "turns the CodeRabbit review off") {
		t.Fatalf("comments = %q", notes)
	}
	if held, err := dirs.held("kw", 7); err != nil || !held {
		t.Fatalf("held = %v, %v", held, err)
	}
}

func TestAnUnreviewedFixWithNoPatchIsRefused(t *testing.T) {
	// The worker never writes one, but its result is only a claim: an
	// unreviewed fix that names no patch would answer threads as fixed,
	// with nothing pushed.
	f := &fakeGitHub{t: t}
	ac, cfg, dirs := appOn(t, f)
	pr, d := decision()
	tk := resolveTask(ac, cfg, pr, d)
	tk.Issued = issued
	writeResult(t, dirs.out(tk.ID), task.Result{TaskID: tk.ID, Outcome: task.Unreviewed, BaseSHA: sha,
		Reason:  "every check passed; the repo config turns the CodeRabbit review off",
		Threads: []task.ThreadOutcome{{ID: "T1", CommentID: 41, Verdict: task.VerdictFixed, Note: "renamed"}}})
	if _, err := Publish(context.Background(), ac, tk, cfg, dirs); err == nil || !strings.Contains(err.Error(), "names no patch") {
		t.Fatalf("Publish() = %v; an unreviewed result needs its patch", err)
	}
	if w := f.writes(); len(w) != 0 {
		t.Fatalf("writes = %v; nothing reaches GitHub", w)
	}
	// Nor is the pull request held for a change that never went up.
	if held, err := dirs.held("kw", 7); err != nil || held {
		t.Fatalf("held = %v, %v; a refused result holds nothing", held, err)
	}
}

func TestAReadyChangeWithNoPatchIsRefused(t *testing.T) {
	// The same claim from a ready result: there is nothing to push, so
	// nothing is pushed, opened or posted.
	f := &fakeGitHub{t: t}
	ac, cfg, dirs := appOn(t, f)
	tk := task.Task{ID: "KW-1", Kind: task.KindNew, Repo: "kw", BaseRef: "main", Ticket: task.Ticket{Source: "jira", Key: "KW-1", Title: "Greet"}, Issued: issued}
	writeResult(t, dirs.out(tk.ID), task.Result{TaskID: tk.ID, Outcome: task.ReadyForPR, AgentSummary: "greeted", BaseSHA: sha})
	if _, err := Publish(context.Background(), ac, tk, cfg, dirs); err == nil || !strings.Contains(err.Error(), "names no patch") {
		t.Fatalf("Publish() = %v; a change needs its patch", err)
	}
	if w := f.writes(); len(w) != 0 {
		t.Fatalf("writes = %v; nothing reaches GitHub", w)
	}
}

func TestTheOrchestratorsHandoffKeepsAHeldDraft(t *testing.T) {
	f := &fakeGitHub{t: t, pr: draftOnGitHub()}
	ac, cfg, dirs := appOn(t, f)
	if err := setUnreviewed(dirs.pr("kw", 7)); err != nil {
		t.Fatal(err)
	}
	if err := HandOff(context.Background(), ac, cfg, dirs, 7, "Fix round 2 failed 3 times."); err != nil {
		t.Fatal(err)
	}
	want := "POST /repos/o/r/issues/7/labels|POST /repos/o/r/issues/7/assignees|POST /repos/o/r/issues/7/comments"
	if got := strings.Join(f.writes(), "|"); got != want {
		t.Fatalf("writes = %v, want %v", got, want)
	}
}

func TestARoundNeverReadiesAHeldDraft(t *testing.T) {
	// CodeRabbit reviewed the head long ago, and nothing is left to fix: a
	// draft that wasn't held would go ready now.
	f := &fakeGitHub{t: t, pr: draftOnGitHub(reviewedSummary())}
	plan, dirs := planOn(t, f)
	if err := setUnreviewed(dirs.pr("kw", 7)); err != nil {
		t.Fatal(err)
	}
	if p, err := plan(); err != nil || !p.Asked || p.Promoted {
		t.Fatalf("PlanRound() = %+v, %v; CodeRabbit is asked about the head, for the owner to read", p, err)
	}
	p, err := plan()
	if err != nil || p.Asked || p.Promoted || !strings.Contains(p.Reason, "until the owner makes it ready") {
		t.Fatalf("PlanRound() = %+v, %v; it stays a draft for the owner", p, err)
	}
	if w := f.writes(); len(w) != 1 || w[0] != "POST /repos/o/r/issues/7/comments" {
		t.Fatalf("writes = %v; the ask alone", w)
	}
}

func TestWithCodeRabbitOffARoundAsksItNothing(t *testing.T) {
	f := &fakeGitHub{t: t, pr: draftOnGitHub()}
	ac, cfg, dirs := appOn(t, f)
	cfg.CodeRabbitOff = true
	if err := setUnreviewed(dirs.pr("kw", 7)); err != nil {
		t.Fatal(err)
	}
	p, err := PlanRound(context.Background(), ac, cfg, dirs, 7)
	if err != nil || p.Asked || p.Promoted || len(f.writes()) != 0 {
		t.Fatalf("PlanRound() = %+v, %v, writes %v", p, err, f.writes())
	}
}
