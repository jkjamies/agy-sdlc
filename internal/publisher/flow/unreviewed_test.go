package flow

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/app"
	"github.com/jkjamies/agy-sdlc/internal/platform/proc"
	"github.com/jkjamies/agy-sdlc/internal/platform/queue"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/publisher/publish"
	"github.com/jkjamies/agy-sdlc/internal/publisher/resolve"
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
	t.Parallel()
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
	if notes := f.commentBodies(); len(notes) != 1 || !strings.Contains(strings.Join(strings.Fields(notes[0]), " "), "stays a draft until they make it ready") || !strings.Contains(strings.Join(strings.Fields(notes[0]), " "), "executable file not found") {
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
	t.Parallel()
	if got := oneLine("a\n\tb  c", 10); got != "a b c" {
		t.Errorf("oneLine() = %q", got)
	}
	if got := oneLine(strings.Repeat("é", 600), maxUnreviewed); len([]rune(got)) != maxUnreviewed {
		t.Errorf("oneLine() kept %d characters, want %d", len([]rune(got)), maxUnreviewed)
	}
	// A credential straddling maxUnreviewed must be scrubbed before truncation.
	f := &fakeGitHub{t: t}
	ac, cfg, dirs := appOn(t, f)
	tk := task.Task{ID: "KW-1", Kind: task.KindNew, Repo: "kw", BaseRef: "main", Ticket: task.Ticket{Source: "jira", Key: "KW-1", Title: "Greet"}, Issued: issued}
	tok := "ghp_" + strings.Repeat("b", 36)
	straddle := strings.Repeat("x", maxUnreviewed-15) + " " + tok
	writeResult(t, dirs.out(tk.ID), task.Result{TaskID: tk.ID, Outcome: task.Unreviewed, Reason: straddle, AgentSummary: "greeted", BaseSHA: sha, Patch: "change.patch"})
	if err := os.MkdirAll(filepath.Dir(dirs.record(tk.ID)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(dirs.record(tk.ID), Published{Commit: sha, Branch: "agy/KW-1", Issued: issued}); err != nil {
		t.Fatal(err)
	}
	p, err := Publish(context.Background(), ac, tk, cfg, dirs)
	if err != nil {
		t.Fatalf("Publish() = %v", err)
	}
	if strings.Contains(p.Unreviewed, "ghp_") || !strings.Contains(p.Unreviewed, "withheld") {
		t.Fatalf("p.Unreviewed leaked straddling token prefix: %q", p.Unreviewed)
	}
}

func TestWithoutDraftsAnUnreviewedChangeAsksOnlyItsOwner(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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

func TestHeldPathsOpenAsHeldDraftAndOwnerCommentDrivesFollowUpRound(t *testing.T) {
	t.Parallel()
	f := &fakeGitHub{t: t}
	ac, cfg, dirs := appOn(t, f)
	tk := task.Task{ID: "KW-1", Kind: task.KindNew, Repo: "kw", BaseRef: "main", Ticket: task.Ticket{Source: "jira", Key: "KW-1", Title: "Update instructions"}, Issued: issued}
	writeResult(t, dirs.out(tk.ID), task.Result{
		TaskID:         tk.ID,
		Outcome:        task.ReadyForPR,
		AgentSummary:   "updated AGENTS.md",
		BaseSHA:        sha,
		Patch:          "change.patch",
		ProtectedFiles: []string{"AGENTS.md", "src/not-held.go"},
	})

	// Branch-only (NoPR) tasks refuse review-held modifications before touching GitHub,
	// scrubbing any credential-shaped filenames before surfacing them in the error.
	secretHeldFile := ".agents/tok-" + "ghs_" + strings.Repeat("a1B2", 9) + ".md"
	cfgWithAgents := cfg
	writeResult(t, dirs.out(tk.ID), task.Result{
		TaskID:         tk.ID,
		Outcome:        task.ReadyForPR,
		AgentSummary:   "updated AGENTS.md",
		BaseSHA:        sha,
		Patch:          "change.patch",
		ProtectedFiles: []string{"AGENTS.md", secretHeldFile, "src/not-held.go"},
	})
	noPR := tk
	noPR.NoPR = true
	noPRErr := func() error {
		_, err := Publish(context.Background(), ac, noPR, cfgWithAgents, dirs)
		return err
	}()
	if noPRErr == nil || !strings.Contains(noPRErr.Error(), "AGENTS.md") || strings.Contains(noPRErr.Error(), "ghs_") || !strings.Contains(noPRErr.Error(), "withheld") {
		t.Fatalf("Publish(NoPR held with secret filename) = %v; want refusal naming AGENTS.md with secret withheld", noPRErr)
	}
	if len(f.writes()) != 0 {
		t.Fatalf("NoPR refusal wrote to GitHub: %v", f.writes())
	}
	writeResult(t, dirs.out(tk.ID), task.Result{
		TaskID:         tk.ID,
		Outcome:        task.ReadyForPR,
		AgentSummary:   "updated AGENTS.md",
		BaseSHA:        sha,
		Patch:          "change.patch",
		ProtectedFiles: []string{"AGENTS.md", "src/not-held.go"},
	})

	// Normal PR task (with commit already pushed in marker) opens a held Draft PR with needs-human.
	if err := os.MkdirAll(filepath.Dir(dirs.record(tk.ID)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(dirs.record(tk.ID), Published{Commit: sha, Branch: "agy/KW-1", Issued: issued}); err != nil {
		t.Fatal(err)
	}
	pub, err := Publish(context.Background(), ac, tk, cfg, dirs)
	if err != nil || pub.PR != 7 || !pub.Draft || !pub.Labeled || !pub.HandedOff || pub.Protected != "AGENTS.md" {
		t.Fatalf("Publish(held draft) = %+v, %v", pub, err)
	}
	if body := f.body("POST /repos/o/r/pulls"); !strings.Contains(body, "**Review-held files need manual review.**") || !strings.Contains(body, "AGENTS.md") || strings.Contains(body, "not-held.go") {
		t.Fatalf("PR body = %s", body)
	}
	if held, err := dirs.held("kw", 7); err != nil || !held {
		t.Fatalf("held = %v, %v; want true", held, err)
	}

	// Now the PR has needs-human and the initial handoff comment, and the owner posts a top-level comment after it.
	handoffComment := map[string]any{
		"databaseId": 500,
		"author":     map[string]any{"login": "jkjamies", "__typename": "User"},
		"body":       f.commentBodies()[0],
		"createdAt":  "2026-10-13T12:05:00Z",
		"updatedAt":  "2026-10-13T12:05:00Z",
	}
	ownerComment := map[string]any{
		"databaseId": 501,
		"author":     map[string]any{"login": "jkjamies", "__typename": "User"},
		"body":       "Please also mention the test command in AGENTS.md.",
		"createdAt":  "2026-10-13T12:10:00Z",
		"updatedAt":  "2026-10-13T12:10:00Z",
	}
	f.pr = draftOnGitHub(handoffComment, ownerComment)
	f.pr["labels"] = map[string]any{"nodes": []any{map[string]any{"name": ac.CapLabel}}}
	f.calls, f.bodies, f.posted = nil, nil, nil

	plan, err := PlanRound(context.Background(), ac, cfg, dirs, 7)
	if err != nil || plan.Task == nil || !plan.Decision.Unlabel || len(plan.Task.PR.Comments) != 1 {
		t.Fatalf("PlanRound(owner comment) = %+v, %v", plan, err)
	}
	if got := plan.Task.PR.Comments[0]; got.ID != "P1" || got.CommentID != 501 || !strings.Contains(got.Body, "mention the test command") {
		t.Fatalf("planned PRComment = %+v", got)
	}
	if !strings.Contains(strings.Join(f.writes(), "|"), "DELETE /repos/o/r/issues/7/labels/needs-human") {
		t.Fatalf("expected needs-human unlabel, got writes: %v", f.writes())
	}

	// Publish the fix round answering P1 and modifying AGENTS.md again.
	fixTk := *plan.Task
	fixTk.Issued = issued
	nextSHA := strings.Repeat("b", 40)
	if err := writeJSON(dirs.record(fixTk.ID), Published{Commit: nextSHA, Branch: "agy/KW-1", Issued: issued}); err != nil {
		t.Fatal(err)
	}
	writeResult(t, dirs.out(fixTk.ID), task.Result{
		TaskID:         fixTk.ID,
		Outcome:        task.ReadyForPR,
		BaseSHA:        sha,
		Patch:          "change.patch",
		ProtectedFiles: []string{"AGENTS.md"},
		PRComments:     []task.ThreadOutcome{{ID: "P1", CommentID: 501, Verdict: task.VerdictFixed, Note: "added test command to AGENTS.md"}},
	})
	f.calls, f.bodies, f.posted = nil, nil, nil
	f.pull = map[string]any{"state": "open", "merged": false}

	fixPub, err := Publish(context.Background(), ac, fixTk, cfg, dirs)
	if err != nil || !fixPub.CommentsAnswered || !fixPub.Answered || !fixPub.HandedOff || fixPub.Protected != "AGENTS.md" {
		t.Fatalf("Publish(fix round) = %+v, %v", fixPub, err)
	}
	notes := f.commentBodies()
	if len(notes) != 1 || !strings.Contains(notes[0], publish.HandoffMarker) || !strings.Contains(notes[0], "<!-- agy-sdlc:comment-501 -->") || !strings.Contains(notes[0], "addressed in "+nextSHA) {
		t.Fatalf("fix round consolidated handoff = %q", notes)
	}
	if !strings.Contains(strings.Join(strings.Fields(notes[0]), " "), "answered every pull request comment, and modified review-held files") {
		t.Fatalf("fix round handoff = %q", notes)
	}
	rec, err := readPRRecord(dirs.pr("kw", 7))
	if err != nil || rec.OwnerCommentID != 501 || !rec.Unreviewed {
		t.Fatalf("prRecord after fix round = %+v, %v; want OwnerCommentID=501 and Unreviewed=true", rec, err)
	}

	// Even if comment replies scroll out (forget=true) and needs-human is removed, comment 501 is not re-planned.
	f.forget = true
	f.pr = draftOnGitHub(ownerComment)
	f.pr["headRefOid"] = nextSHA
	plan2, err := PlanRound(context.Background(), ac, cfg, dirs, 7)
	if err != nil || plan2.Task != nil {
		t.Fatalf("PlanRound(after watermark) = %+v, %v; want no duplicate task", plan2, err)
	}

	// Adopting an external PR seeds OwnerCommentID past pre-adoption comments.
	adoptDirs := dirsFor(t)
	f.forget = false
	f.pr = draftOnGitHub(ownerComment)
	f.pr["headRefName"] = "feat/manual"
	if _, err := Adopt(context.Background(), ac, cfg, adoptDirs, 7, false); err != nil {
		t.Fatalf("Adopt() error: %v", err)
	}
	adoptedRec, err := readPRRecord(adoptDirs.pr("kw", 7))
	if err != nil || !adoptedRec.Adopted || adoptedRec.OwnerCommentID != 501 {
		t.Fatalf("adopted prRecord = %+v, %v; want Adopted=true and OwnerCommentID=501", adoptedRec, err)
	}
}

func TestHeldPathsEscalationAndCommentHandoffVariants(t *testing.T) {
	t.Parallel()
	f := &fakeGitHub{
		t:    t,
		pull: map[string]any{"state": "open", "merged": false},
		pr:   draftOnGitHub(),
	}
	ac, cfg, dirs := appOn(t, f)

	// 1. New PR with both bypassed blocking findings and review-held files.
	bothTk := task.Task{ID: "KW-2", Kind: task.KindNew, Repo: "kw", BaseRef: "main", Ticket: task.Ticket{Source: "jira", Key: "KW-2", Title: "Greet"}, Issued: issued}
	if err := os.MkdirAll(filepath.Dir(dirs.record("KW-2")), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(dirs.record("KW-2"), Published{Commit: sha, Branch: "agy/KW-2", Issued: issued}); err != nil {
		t.Fatal(err)
	}
	writeResult(t, dirs.out("KW-2"), task.Result{
		TaskID:         "KW-2",
		Outcome:        task.ReadyForPR,
		BaseSHA:        sha,
		Patch:          "change.patch",
		ProtectedFiles: []string{"CODEOWNERS"},
		BypassedFindings: []task.BypassedFinding{{
			Severity: "major", Blocking: true, File: "site.go", StartLine: 4, Title: "Issue", Reason: "needs_person", Occurrences: 1, Note: "owner choice",
		}},
	})
	pBoth, err := Publish(context.Background(), ac, bothTk, cfg, dirs)
	if err != nil || !pBoth.HandedOff || pBoth.Bypassed == "" || pBoth.Protected != "CODEOWNERS" {
		t.Fatalf("Publish(bypassed+held) = %+v, %v", pBoth, err)
	}

	// 2. Unreviewed new PR that also modified review-held files.
	unrevTk := task.Task{ID: "KW-3", Kind: task.KindNew, Repo: "kw", BaseRef: "main", Ticket: task.Ticket{Source: "jira", Key: "KW-3", Title: "Greet"}, Issued: issued}
	if err := os.MkdirAll(filepath.Dir(dirs.record("KW-3")), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(dirs.record("KW-3"), Published{Commit: sha, Branch: "agy/KW-3", Issued: issued}); err != nil {
		t.Fatal(err)
	}
	writeResult(t, dirs.out("KW-3"), task.Result{
		TaskID:         "KW-3",
		Outcome:        task.Unreviewed,
		Reason:         "coderabbit_off",
		BaseSHA:        sha,
		Patch:          "change.patch",
		ProtectedFiles: []string{".coderabbit.yaml"},
	})
	pUnrev, err := Publish(context.Background(), ac, unrevTk, cfg, dirs)
	if err != nil || !pUnrev.HandedOff || pUnrev.Unreviewed == "" || pUnrev.Protected != ".coderabbit.yaml" {
		t.Fatalf("Publish(unreviewed+held) = %+v, %v", pUnrev, err)
	}

	// 3. Resolve round with no push (answerOnly) where P1 claims fixed without a commit,
	// P2 is unanswered, and T1 + C1 + P1/P2 exercise roundItemsLabel and openComment.
	if got := roundItemsLabel(&task.PullRequest{}); got != "item" {
		t.Fatalf("roundItemsLabel(empty) = %q, want item", got)
	}
	if got := roundItemsLabel(&task.PullRequest{Threads: []task.Thread{{ID: "T1"}}, Comments: []task.PRComment{{ID: "P1", CommentID: 1, Body: "x"}}}); got != "every thread and pull request comment" {
		t.Fatalf("roundItemsLabel(2) = %q", got)
	}
	if got := roundItemsLabel(&task.PullRequest{Threads: []task.Thread{{ID: "T1"}}, Checks: []task.Check{{ID: "C1", Name: "ci"}}, Comments: []task.PRComment{{ID: "P1", CommentID: 1, Body: "x"}}}); got != "every thread, failing check, and pull request comment" {
		t.Fatalf("roundItemsLabel(3) = %q", got)
	}

	resTk := task.Task{
		ID:      "kw-pr7-r2",
		Kind:    task.KindResolve,
		Repo:    "kw",
		BaseRef: "main",
		Issued:  issued,
		Ticket:  task.Ticket{Source: "jira", Key: "KW-2", Title: "Greet"},
		PR: &task.PullRequest{
			Number:  7,
			HeadRef: "agy/KW-2",
			HeadSHA: sha,
			Round:   2,
			Threads: []task.Thread{{ID: "T1", CommentID: 10, Path: "site.go", Line: 3, Asks: []task.Ask{{Author: "jkjamies", Body: "why"}}}},
			Checks:  []task.Check{{ID: "C1", Name: "lint", Summary: "failed"}},
			Comments: []task.PRComment{
				{ID: "P1", CommentID: 601, Author: "jkjamies", Body: "fix it"},
				{ID: "P2", CommentID: 602, Author: "jkjamies", Body: "and explain"},
			},
		},
	}
	writeResult(t, dirs.out(resTk.ID), task.Result{
		TaskID:       resTk.ID,
		Outcome:      task.ReadyForPR,
		BaseSHA:      sha,
		Threads:      []task.ThreadOutcome{{ID: "T1", CommentID: 10, Verdict: task.VerdictInvalid, Note: "by design"}},
		FailedChecks: []task.ThreadOutcome{{ID: "C1", Verdict: task.VerdictInvalid, Note: "flaky"}},
		PRComments:   []task.ThreadOutcome{{ID: "P1", CommentID: 601, Verdict: task.VerdictFixed, Note: "claimed fixed without commit"}},
	})
	f.calls, f.bodies, f.posted = nil, nil, nil
	pRes, err := Publish(context.Background(), ac, resTk, cfg, dirs)
	if err != nil || !pRes.ChecksAnswered || !pRes.CommentsAnswered || !pRes.HandedOff {
		t.Fatalf("Publish(answerOnly comments handoff) = %+v, %v", pRes, err)
	}
	if posted := f.commentBodies(); len(posted) != 1 {
		t.Fatalf("posted top-level PR comments = %d, want 1 consolidated RoundHandoff:\n%v", len(posted), posted)
	}
	handoffBody := f.commentBodies()[0]
	for _, want := range []string{
		publish.HandoffMarker,
		publish.CheckMarker(sha, "lint"),
		publish.CommentMarker(601),
		publish.CommentMarker(602),
		"Needs a person:",
		"comment 601",
		"comment 602",
		"every thread, failing check, and pull request comment",
	} {
		if !strings.Contains(handoffBody, want) {
			t.Fatalf("consolidated handoff lacks %q:\n%s", want, handoffBody)
		}
	}
	if strings.Count(handoffBody, "the agent did not answer this comment") != 1 {
		t.Fatalf("consolidated handoff repeated needs_person comment note:\n%s", handoffBody)
	}

	// 4. Whole-round NeedsHuman resolve task includes openComment entries in openThreads.
	nhTk := resTk
	nhTk.ID = "kw-pr7-r3"
	writeResult(t, dirs.out(nhTk.ID), task.Result{
		TaskID:     nhTk.ID,
		Outcome:    task.NeedsHuman,
		Reason:     "blocked on requirement",
		BaseSHA:    sha,
		PRComments: []task.ThreadOutcome{{ID: "P1", CommentID: 601, Verdict: task.VerdictNeedsPerson, Note: "which format?"}},
	})
	f.calls, f.bodies, f.posted = nil, nil, nil
	pNH, err := Publish(context.Background(), ac, nhTk, cfg, dirs)
	if err != nil || !pNH.HandedOff {
		t.Fatalf("Publish(NeedsHuman resolve with comments) = %+v, %v", pNH, err)
	}

	// 5. Pure base-sync resolve rounds touching review-held files (alone, with bypassed findings, and unreviewed).
	baseSHA := strings.Repeat("d", 40)
	mergedSHA := strings.Repeat("e", 40)
	syncBase := task.Task{
		Kind:    task.KindResolve,
		Repo:    "kw",
		BaseRef: "main",
		Issued:  issued,
		Ticket:  task.Ticket{Source: "jira", Key: "KW-2", Title: "Greet"},
		PR:      &task.PullRequest{Number: 7, HeadRef: "agy/KW-2", HeadSHA: sha, BaseSHA: baseSHA, Round: 4},
	}
	bypassItem := task.BypassedFinding{Severity: "major", Blocking: true, File: "site.go", StartLine: 4, Title: "Issue", Reason: "needs_person", Occurrences: 1, Note: "owner"}
	for i, tc := range []task.Result{
		{Outcome: task.ReadyForPR, BaseSHA: sha, MergeParent: baseSHA, ProtectedFiles: []string{"AGENTS.md"}},
		{Outcome: task.ReadyForPR, BaseSHA: sha, MergeParent: baseSHA, ProtectedFiles: []string{"AGENTS.md"}, BypassedFindings: []task.BypassedFinding{bypassItem}},
		{Outcome: task.Unreviewed, Reason: "coderabbit_off", BaseSHA: sha, MergeParent: baseSHA, ProtectedFiles: []string{"AGENTS.md"}},
	} {
		stk := syncBase
		stk.ID = "kw-pr7-sync-" + string(rune('a'+i))
		tc.TaskID = stk.ID
		if err := writeJSON(dirs.record(stk.ID), Published{Commit: mergedSHA, Branch: "agy/KW-2", Issued: issued}); err != nil {
			t.Fatal(err)
		}
		writeResult(t, dirs.out(stk.ID), tc)
		pSync, err := Publish(context.Background(), ac, stk, cfg, dirs)
		if err != nil || !pSync.HandedOff || pSync.Protected != "AGENTS.md" {
			t.Fatalf("Publish(%s) = %+v, %v", stk.ID, pSync, err)
		}
	}

	// 6. Pushed resolve round with bypassed + held + needs-person comment, resumed with CommentsAnswered=true.
	resBoth := resTk
	resBoth.ID = "kw-pr7-r5"
	if err := writeJSON(dirs.record(resBoth.ID), Published{Commit: mergedSHA, Branch: "agy/KW-2", CommentsAnswered: true, Issued: issued}); err != nil {
		t.Fatal(err)
	}
	writeResult(t, dirs.out(resBoth.ID), task.Result{
		TaskID:           resBoth.ID,
		Outcome:          task.ReadyForPR,
		BaseSHA:          sha,
		Patch:            "change.patch",
		ProtectedFiles:   []string{"AGENTS.md"},
		BypassedFindings: []task.BypassedFinding{bypassItem},
		Threads:          []task.ThreadOutcome{{ID: "T1", CommentID: 10, Verdict: task.VerdictInvalid, Note: "ok"}},
		FailedChecks:     []task.ThreadOutcome{{ID: "C1", Verdict: task.VerdictFixed, Note: "fixed"}},
		PRComments:       []task.ThreadOutcome{{ID: "P1", CommentID: 601, Verdict: task.VerdictNeedsPerson, Note: "clarify"}},
	})
	pResBoth, err := Publish(context.Background(), ac, resBoth, cfg, dirs)
	if err != nil || !pResBoth.HandedOff || pResBoth.Protected != "AGENTS.md" || pResBoth.Bypassed == "" {
		t.Fatalf("Publish(resBoth) = %+v, %v", pResBoth, err)
	}

	// 7. setAnsweredComments no-ops on empty or non-advancing IDs.
	if err := setAnsweredComments(dirs.pr("kw", 7), nil, 0); err != nil {
		t.Fatalf("setAnsweredComments(nil) = %v", err)
	}
	if err := setAnsweredComments(dirs.pr("kw", 7), []int64{1}, 0); err != nil {
		t.Fatalf("setAnsweredComments(lower) = %v", err)
	}

	// 8. answerComments deduplicates via existing GitHub comment markers when marker record was lost.
	dedupTk := resTk
	dedupTk.ID = "kw-pr7-r6"
	dedupTk.PR = &task.PullRequest{
		Number:   7,
		HeadRef:  "agy/KW-2",
		HeadSHA:  sha,
		Round:    6,
		Comments: []task.PRComment{{ID: "P1", CommentID: 601, Author: "jkjamies", Body: "also update AGENTS.md"}},
	}
	writeResult(t, dirs.out(dedupTk.ID), task.Result{
		TaskID:     dedupTk.ID,
		Outcome:    task.ReadyForPR,
		BaseSHA:    sha,
		PRComments: []task.ThreadOutcome{{ID: "P1", CommentID: 601, Verdict: task.VerdictInvalid, Note: "already updated"}},
	})
	f.posted = nil
	pDedup, err := Publish(context.Background(), ac, dedupTk, cfg, dirs)
	if err != nil || !pDedup.CommentsAnswered || len(f.posted) != 0 {
		t.Fatalf("Publish(dedup via GitHub markers) = %+v, posted=%d, err=%v", pDedup, len(f.posted), err)
	}

	// 9. Adopt seeds OwnerCommentID only on initial adoption (!agentOpened && !rec.Adopted),
	// preserving it on retries/reconnects (both agentOpened=true and agentOpened=false when Adopted=true).
	f.pr["labels"] = map[string]any{"nodes": []any{}}
	f.pr["comments"] = map[string]any{"nodes": []any{
		map[string]any{
			"databaseId": 800,
			"author":     map[string]any{"login": "jkjamies", "__typename": "User"},
			"body":       "pre-adoption comment",
			"createdAt":  "2026-10-13T12:12:00Z",
			"updatedAt":  "2026-10-13T12:12:00Z",
		},
	}}
	if err := writePRRecord(dirs.pr("kw", 7), prRecord{HeadSHA: sha, Adopted: true, OwnerCommentID: 100}); err != nil {
		t.Fatal(err)
	}
	if _, err := Adopt(context.Background(), ac, cfg, dirs, 7, true); err != nil {
		t.Fatalf("Adopt(agentOpened=true) = %v", err)
	}
	recAfterReconnect, err := readPRRecord(dirs.pr("kw", 7))
	if err != nil || recAfterReconnect.OwnerCommentID != 100 {
		t.Fatalf("OwnerCommentID after agentOpened=true = %d (%v), want 100", recAfterReconnect.OwnerCommentID, err)
	}
	if _, err := Adopt(context.Background(), ac, cfg, dirs, 7, false); err != nil {
		t.Fatalf("Adopt(retry Adopted=true) = %v", err)
	}
	recAfterRetry, err := readPRRecord(dirs.pr("kw", 7))
	if err != nil || recAfterRetry.OwnerCommentID != 100 {
		t.Fatalf("OwnerCommentID after retry Adopted=true = %d (%v), want 100", recAfterRetry.OwnerCommentID, err)
	}
	f.pr["labels"] = map[string]any{"nodes": []any{}}
	if err := writePRRecord(dirs.pr("kw", 7), prRecord{HeadSHA: sha, Adopted: false, OwnerCommentID: 100}); err != nil {
		t.Fatal(err)
	}
	if _, err := Adopt(context.Background(), ac, cfg, dirs, 7, false); err != nil {
		t.Fatalf("Adopt(first-time external) = %v", err)
	}
	recAfterExternal, err := readPRRecord(dirs.pr("kw", 7))
	if err != nil || recAfterExternal.OwnerCommentID <= 100 {
		t.Fatalf("OwnerCommentID after first-time Adopt = %d (%v), want > 100", recAfterExternal.OwnerCommentID, err)
	}

	// 10. PlanRoundWith persists OwnerReviewAt and hands off on MaxRounds cap with unanswered owner comments.
	f.pr["labels"] = map[string]any{"nodes": []any{}}
	f.pr["commits"] = map[string]any{"nodes": []any{
		map[string]any{"commit": map[string]any{"oid": "111", "message": "fix\n\nAgy-Round: 1", "authoredDate": "2026-10-13T12:20:00Z"}},
		map[string]any{"commit": map[string]any{"oid": "222", "message": "fix\n\nAgy-Round: 2", "authoredDate": "2026-10-13T12:21:00Z"}},
		map[string]any{"commit": map[string]any{"oid": "333", "message": "fix\n\nAgy-Round: 3", "authoredDate": "2026-10-13T12:22:00Z"}},
	}}
	f.pr["comments"] = map[string]any{"nodes": []any{
		map[string]any{
			"databaseId": 950,
			"author":     map[string]any{"login": "jkjamies", "__typename": "User"},
			"body":       "please fix this before merging",
			"createdAt":  "2026-10-13T12:15:00Z",
			"updatedAt":  "2026-10-13T12:15:00Z",
		},
	}}
	acCap := ac
	acCap.MaxRounds = 3
	if err := writePRRecord(dirs.pr("kw", 7), prRecord{HeadSHA: sha}); err != nil {
		t.Fatal(err)
	}
	planCap, err := PlanRound(context.Background(), acCap, cfg, dirs, 7)
	if err != nil || !planCap.HandedOff || !strings.Contains(planCap.Reason, "#issuecomment-950: please fix this before merging") {
		t.Fatalf("PlanRound(cap with comment) = %+v, %v", planCap, err)
	}
	recCap, err := readPRRecord(dirs.pr("kw", 7))
	if err != nil || recCap.OwnerReviewAt.IsZero() {
		t.Fatalf("OwnerReviewAt after PlanRound = %v (%v), want non-zero", recCap.OwnerReviewAt, err)
	}
	if err := setOwnerReviewAt(dirs.pr("kw", 7), time.Time{}); err != nil {
		t.Fatalf("setOwnerReviewAt(zero) = %v", err)
	}
	if err := setOwnerReviewAt(dirs.pr("kw", 7), recCap.OwnerReviewAt); err != nil {
		t.Fatalf("setOwnerReviewAt(same) = %v", err)
	}
	if err := setOwnerReviewAt(dirs.pr("kw", 7), issued.Add(-100*365*24*time.Hour)); err != nil {
		t.Fatalf("setOwnerReviewAt(older) = %v", err)
	}
	if got := capHandoffWhy(resolve.Decision{Cap: true, Reason: "cap"}, "o", "r", 7); got != "cap" {
		t.Fatalf("capHandoffWhy(no comments) = %q, want cap", got)
	}
	if got := capHandoffWhy(resolve.Decision{Cap: true, Reason: "cap", Comments: []resolve.Comment{{DatabaseID: 0, Body: "anon"}}}, "o", "r", 7); !strings.Contains(got, "- comment: anon") {
		t.Fatalf("capHandoffWhy(id=0) = %q", got)
	}

	// 11. Consolidated top-level reply & handoff defensive branches: CommentID == 0,
	// CheckOutgoing rejection (handoff and non-handoff), Fetch failure fallback,
	// Comment failure, combined check+comment non-handoff single RoundReply, and retry
	// reconciling prRecord watermarks without reposting.
	cl, _, err := app.NewSession(ac).Client(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	zeroIDTk := dedupTk
	zeroIDTk.PR = &task.PullRequest{
		Number:   7,
		HeadRef:  "agy/KW-2",
		HeadSHA:  sha,
		Round:    7,
		Comments: []task.PRComment{{ID: "P1", CommentID: 0, Author: "jkjamies", Body: "anon"}},
	}
	f.posted = nil
	var pZero Published
	answerThreads(context.Background(), cl, ac, "o", "r", zeroIDTk, task.Result{
		PRComments: []task.ThreadOutcome{{ID: "P1", Verdict: task.VerdictNeedsPerson, Note: "clarify"}},
	}, false, dirs.pr("kw", 7), &pZero)
	if !pZero.CommentsAnswered || !pZero.HandedOff || len(f.posted) != 1 {
		t.Fatalf("answerThreads(CommentID=0) = p=%+v, posted=%d", pZero, len(f.posted))
	}

	pLeak := Published{Commit: "ghs_" + strings.Repeat("a1B2", 9)}
	f.pr["comments"] = map[string]any{"nodes": []any{}}
	answerThreads(context.Background(), cl, ac, "o", "r", dedupTk, task.Result{
		PRComments: []task.ThreadOutcome{{ID: "P1", CommentID: 601, Verdict: task.VerdictFixed, Note: "done"}},
	}, false, dirs.pr("kw", 7), &pLeak)
	if len(pLeak.Problems) == 0 || pLeak.CommentsAnswered {
		t.Fatalf("answerThreads(CheckOutgoing non-handoff) problems=%d answered=%v, want problem", len(pLeak.Problems), pLeak.CommentsAnswered)
	}
	leakHandoffTk := dedupTk
	leakHandoffTk.PR = &task.PullRequest{
		Number:   7,
		HeadRef:  "agy/KW-2",
		HeadSHA:  sha,
		Round:    7,
		Checks:   []task.Check{{ID: "C1", Name: "go", Summary: "failed"}},
		Comments: []task.PRComment{{ID: "P1", CommentID: 601, Author: "jkjamies", Body: "clarify"}},
	}
	pLeakHandoff := Published{Commit: "ghs_" + strings.Repeat("a1B2", 9)}
	answerThreads(context.Background(), cl, ac, "o", "r", leakHandoffTk, task.Result{
		FailedChecks: []task.ThreadOutcome{{ID: "C1", Verdict: task.VerdictFixed, Note: "fixed"}},
		PRComments:   []task.ThreadOutcome{{ID: "P1", CommentID: 601, Verdict: task.VerdictNeedsPerson, Note: "clarify"}},
	}, false, dirs.pr("kw", 7), &pLeakHandoff)
	if len(pLeakHandoff.Problems) == 0 || pLeakHandoff.HandedOff {
		t.Fatalf("answerThreads(CheckOutgoing handoff) problems=%d handedOff=%v, want problem", len(pLeakHandoff.Problems), pLeakHandoff.HandedOff)
	}

	f.posted = nil
	f.failOn = "read"
	var pFetchErr Published
	answerThreads(context.Background(), cl, ac, "o", "r", dedupTk, task.Result{
		PRComments: []task.ThreadOutcome{{ID: "P1", CommentID: 601, Verdict: task.VerdictInvalid, Note: "ok"}},
	}, false, dirs.pr("kw", 7), &pFetchErr)
	var pFetchHandoffErr Published
	answerThreads(context.Background(), cl, ac, "o", "r", dedupTk, task.Result{
		PRComments: []task.ThreadOutcome{{ID: "P1", CommentID: 601, Verdict: task.VerdictNeedsPerson, Note: "clarify"}},
	}, false, dirs.pr("kw", 7), &pFetchHandoffErr)
	f.failOn = ""
	if len(pFetchErr.Problems) == 0 || pFetchErr.CommentsAnswered || len(pFetchHandoffErr.Problems) == 0 || pFetchHandoffErr.HandedOff || len(f.posted) != 0 {
		t.Fatalf("answerThreads(Fetch error defers posting) = nonHandoff:%+v handoff:%+v posted=%d", pFetchErr, pFetchHandoffErr, len(f.posted))
	}

	f.failOn = "POST /repos/o/r/issues/7/comments"
	var pPostErr Published
	f.pr["comments"] = map[string]any{"nodes": []any{}}
	answerThreads(context.Background(), cl, ac, "o", "r", dedupTk, task.Result{
		PRComments: []task.ThreadOutcome{{ID: "P1", CommentID: 601, Verdict: task.VerdictInvalid, Note: "ok"}},
	}, false, dirs.pr("kw", 7), &pPostErr)
	f.failOn = ""
	if len(pPostErr.Problems) == 0 || pPostErr.CommentsAnswered {
		t.Fatalf("answerThreads(post error) = %+v, want problem", pPostErr)
	}

	// Non-handoff round with both checks and comments posts 1 consolidated RoundReply.
	bothOKTk := dedupTk
	bothOKTk.PR = &task.PullRequest{
		Number:   7,
		HeadRef:  "agy/KW-2",
		HeadSHA:  sha,
		Round:    7,
		Checks:   []task.Check{{ID: "C1", Name: "go", Summary: "failed"}},
		Comments: []task.PRComment{{ID: "P1", CommentID: 611, Author: "jkjamies", Body: "fix it"}},
	}
	f.pr["comments"] = map[string]any{"nodes": []any{}}
	f.posted = nil
	pBothOK := Published{Commit: strings.Repeat("a", 40)}
	answerThreads(context.Background(), cl, ac, "o", "r", bothOKTk, task.Result{
		FailedChecks: []task.ThreadOutcome{{ID: "C1", Verdict: task.VerdictFixed, Note: "fixed go test"}},
		PRComments:   []task.ThreadOutcome{{ID: "P1", CommentID: 611, Verdict: task.VerdictFixed, Note: "addressed"}},
	}, false, dirs.pr("kw", 7), &pBothOK)
	if len(pBothOK.Problems) != 0 || !pBothOK.ChecksAnswered || !pBothOK.CommentsAnswered || pBothOK.HandedOff || len(f.posted) != 1 {
		t.Fatalf("answerThreads(checks+comments non-handoff) = %+v, posted=%d", pBothOK, len(f.posted))
	}
	if !strings.Contains(f.posted[0], publish.CheckMarker(sha, "go")) || !strings.Contains(f.posted[0], publish.CommentMarker(611)) {
		t.Fatalf("consolidated RoundReply missing markers:\n%s", f.posted[0])
	}

	// Retrying after a combined RoundReply succeeded but saving Published failed
	// reconciles both CommentsAnswered and ChecksAnswered without posting a second reply.
	pBothRetry := Published{Commit: strings.Repeat("a", 40)}
	answerThreads(context.Background(), cl, ac, "o", "r", bothOKTk, task.Result{
		FailedChecks: []task.ThreadOutcome{{ID: "C1", Verdict: task.VerdictFixed, Note: "fixed go test"}},
		PRComments:   []task.ThreadOutcome{{ID: "P1", CommentID: 611, Verdict: task.VerdictFixed, Note: "addressed"}},
	}, false, dirs.pr("kw", 7), &pBothRetry)
	if len(pBothRetry.Problems) != 0 || !pBothRetry.ChecksAnswered || !pBothRetry.CommentsAnswered || !pBothRetry.Answered || len(f.posted) != 1 {
		t.Fatalf("answerThreads(checks+comments retry after combined post) = %+v, posted=%d", pBothRetry, len(f.posted))
	}

	// When only the comment marker was previously posted (without matching check markers),
	// retry restores CommentsAnswered and still posts the check-only reply.
	partialTk := bothOKTk
	partialTk.PR = &task.PullRequest{
		Number:   7,
		HeadRef:  "agy/KW-2",
		HeadSHA:  sha,
		Round:    7,
		Checks:   []task.Check{{ID: "C1", Name: "go", Summary: "failed"}},
		Comments: []task.PRComment{{ID: "P1", CommentID: 612, Author: "jkjamies", Body: "fix it"}},
	}
	f.pr["comments"] = map[string]any{"nodes": []any{
		map[string]any{
			"databaseId": 970,
			"author":     map[string]any{"login": "jkjamies", "__typename": "User"},
			"body":       publish.CommentMarker(612) + "\n" + publish.AgentMarker + "\naddressed",
			"createdAt":  "2026-10-13T12:10:00Z",
			"updatedAt":  "2026-10-13T12:10:00Z",
		},
	}}
	f.posted = nil
	pPartialRetry := Published{Commit: strings.Repeat("a", 40)}
	answerThreads(context.Background(), cl, ac, "o", "r", partialTk, task.Result{
		FailedChecks: []task.ThreadOutcome{{ID: "C1", Verdict: task.VerdictFixed, Note: "fixed go test"}},
		PRComments:   []task.ThreadOutcome{{ID: "P1", CommentID: 612, Verdict: task.VerdictFixed, Note: "addressed"}},
	}, false, dirs.pr("kw", 7), &pPartialRetry)
	if len(pPartialRetry.Problems) != 0 || !pPartialRetry.ChecksAnswered || !pPartialRetry.CommentsAnswered || !pPartialRetry.Answered || len(f.posted) != 1 {
		t.Fatalf("answerThreads(comment-only prior post) = %+v, posted=%d", pPartialRetry, len(f.posted))
	}
	if !strings.Contains(f.posted[0], publish.CheckMarker(sha, "go")) || strings.Contains(f.posted[0], publish.CommentMarker(612)) {
		t.Fatalf("check-only retry reply had unexpected markers:\n%s", f.posted[0])
	}

	// Retrying a check-only round (wantChecks=true, wantComments=false) after
	// RoundReply succeeded but saving Published failed reconciles ChecksAnswered
	// and prRecord without posting a second reply.
	checkOnlyTk := bothOKTk
	checkOnlyTk.PR = &task.PullRequest{
		Number:  7,
		HeadRef: "agy/KW-2",
		HeadSHA: sha,
		Round:   7,
		Checks:  []task.Check{{ID: "C1", Name: "go", Summary: "failed"}},
	}
	f.pr["comments"] = map[string]any{"nodes": []any{}}
	f.posted = nil
	pCheckOnly := Published{Commit: strings.Repeat("a", 40)}
	answerThreads(context.Background(), cl, ac, "o", "r", checkOnlyTk, task.Result{
		FailedChecks: []task.ThreadOutcome{{ID: "C1", Verdict: task.VerdictFixed, Note: "fixed go test"}},
	}, false, dirs.pr("kw", 7), &pCheckOnly)
	if len(pCheckOnly.Problems) != 0 || !pCheckOnly.ChecksAnswered || pCheckOnly.CommentsAnswered || !pCheckOnly.Answered || len(f.posted) != 1 {
		t.Fatalf("answerThreads(check-only initial) = %+v, posted=%d", pCheckOnly, len(f.posted))
	}
	if err := writePRRecord(dirs.pr("kw", 7), prRecord{HeadSHA: sha}); err != nil {
		t.Fatal(err)
	}
	pCheckOnlyRetry := Published{Commit: strings.Repeat("a", 40)}
	answerThreads(context.Background(), cl, ac, "o", "r", checkOnlyTk, task.Result{
		FailedChecks: []task.ThreadOutcome{{ID: "C1", Verdict: task.VerdictFixed, Note: "fixed go test"}},
	}, false, dirs.pr("kw", 7), &pCheckOnlyRetry)
	recCheckRetry, err := readPRRecord(dirs.pr("kw", 7))
	if err != nil || len(pCheckOnlyRetry.Problems) != 0 || !pCheckOnlyRetry.ChecksAnswered || pCheckOnlyRetry.CommentsAnswered || !pCheckOnlyRetry.Answered || len(f.posted) != 1 || strings.Join(recCheckRetry.Answered, ",") != "go" {
		t.Fatalf("answerThreads(check-only retry) = %+v, posted=%d, rec=%+v, err=%v", pCheckOnlyRetry, len(f.posted), recCheckRetry, err)
	}

	// Retry when CommentsAnswered is already true still retries setAnsweredComments.
	corruptPRPath := filepath.Join(t.TempDir(), "corrupt-pr.json")
	if err := os.WriteFile(corruptPRPath, []byte("{corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	pRetryFail := Published{CommentsAnswered: true}
	answerThreads(context.Background(), cl, ac, "o", "r", dedupTk, task.Result{
		PRComments: []task.ThreadOutcome{{ID: "P1", CommentID: 601, Verdict: task.VerdictInvalid, Note: "ok"}},
	}, false, corruptPRPath, &pRetryFail)
	if len(pRetryFail.Problems) == 0 {
		t.Fatalf("answerThreads(CommentsAnswered retry corrupt) = %+v, want problem", pRetryFail)
	}
	if err := writePRRecord(corruptPRPath, prRecord{HeadSHA: sha, OwnerCommentID: 100}); err != nil {
		t.Fatal(err)
	}
	pRetryOK := Published{CommentsAnswered: true}
	answerThreads(context.Background(), cl, ac, "o", "r", dedupTk, task.Result{
		PRComments: []task.ThreadOutcome{{ID: "P1", CommentID: 601, Verdict: task.VerdictInvalid, Note: "ok"}},
	}, false, corruptPRPath, &pRetryOK)
	recRetryOK, err := readPRRecord(corruptPRPath)
	if err != nil || len(pRetryOK.Problems) != 0 || recRetryOK.OwnerCommentID != 601 {
		t.Fatalf("answerThreads(CommentsAnswered retry ok) = %+v, rec=%+v, err=%v", pRetryOK, recRetryOK, err)
	}

	// 12. Ready PR (isDraft=false) converts back to Draft when a resolve round pushes review-held files,
	// and retries cleanly without duplicate comments if convertPullRequestToDraft fails transiently.
	f.pr = draftOnGitHub()
	f.pr["isDraft"] = false
	f.calls, f.bodies, f.posted = nil, nil, nil
	readyToDraftTk := task.Task{
		ID:      "kw-pr7-r8",
		Kind:    task.KindResolve,
		Repo:    "kw",
		BaseRef: "main",
		Issued:  issued,
		Ticket:  task.Ticket{Source: "jira", Key: "KW-2", Title: "Greet"},
		PR: &task.PullRequest{
			Number:   7,
			HeadRef:  "agy/KW-2",
			HeadSHA:  sha,
			Round:    8,
			Comments: []task.PRComment{{ID: "P1", CommentID: 701, Author: "jkjamies", Body: "update AGENTS.md"}},
		},
	}
	heldCommit := strings.Repeat("c", 40)
	if err := writeJSON(dirs.record(readyToDraftTk.ID), Published{Commit: heldCommit, Branch: "agy/KW-2", Issued: issued}); err != nil {
		t.Fatal(err)
	}
	writeResult(t, dirs.out(readyToDraftTk.ID), task.Result{
		TaskID:         readyToDraftTk.ID,
		Outcome:        task.ReadyForPR,
		BaseSHA:        sha,
		Patch:          "change.patch",
		ProtectedFiles: []string{"AGENTS.md"},
		PRComments:     []task.ThreadOutcome{{ID: "P1", CommentID: 701, Verdict: task.VerdictFixed, Note: "updated AGENTS.md"}},
	})
	f.failOn = "POST /graphql draft"
	pDraftFail, err := Publish(context.Background(), ac, readyToDraftTk, cfg, dirs)
	f.failOn = ""
	if err == nil || pDraftFail.HandedOff || f.pr["isDraft"] != false {
		t.Fatalf("Publish(ready->draft transient failure) = %+v, %v, isDraft=%v; want retryable error before comment", pDraftFail, err, f.pr["isDraft"])
	}
	if len(f.posted) != 0 {
		t.Fatalf("posted comments during failed draft conversion = %d, want 0 (consolidated handoff waits for draft conversion)", len(f.posted))
	}
	pDraftOK, err := Publish(context.Background(), ac, readyToDraftTk, cfg, dirs)
	if err != nil || !pDraftOK.HandedOff || !pDraftOK.CommentsAnswered || f.pr["isDraft"] != true {
		t.Fatalf("Publish(ready->draft retry) = %+v, %v, isDraft=%v; want HandedOff=true, CommentsAnswered=true and isDraft=true", pDraftOK, err, f.pr["isDraft"])
	}
	if !strings.Contains(strings.Join(f.writes(), "|"), "POST /graphql draft") {
		t.Fatalf("expected convertPullRequestToDraft mutation in writes, got: %v", f.writes())
	}
	if len(f.posted) != 1 || !strings.Contains(f.posted[0], publish.HandoffMarker) || !strings.Contains(f.posted[0], publish.CommentMarker(701)) {
		t.Fatalf("posted comments after retry = %d (%v), want 1 consolidated RoundHandoff with CommentMarker(701)", len(f.posted), f.posted)
	}

	// 13. capHandoffWhy scrubs the full comment body BEFORE clipping to 120 runes,
	// including when a credential crosses the 120-rune boundary.
	secretTok := "ghs_" + strings.Repeat("a1B2", 9)
	crossingBody := strings.Repeat("x", 110) + " " + secretTok + " trailing"
	scrubbedWhy := capHandoffWhy(resolve.Decision{
		Cap:    true,
		Reason: "3 fix rounds",
		Comments: []resolve.Comment{
			{DatabaseID: 960, Body: "short " + secretTok},
			{DatabaseID: 961, Body: crossingBody},
		},
	}, "o", "r", 7)
	if strings.Contains(scrubbedWhy, "ghs_") || strings.Contains(scrubbedWhy, "a1B2") || !strings.Contains(scrubbedWhy, "withheld") {
		t.Fatalf("capHandoffWhy leaked credential or fragment across 120-rune boundary: %q", scrubbedWhy)
	}

	// 14. Complete owner comments (> 4,000 runes) stay intact, fitPRComments drops highest-CommentID
	// comments first when exceeding queue.MaxItem, and a single >MaxItem comment sets Truncated=true
	// so publication escalates to the owner without advancing OwnerCommentID or emitting CommentMarker.
	longOwnerAsk := strings.Repeat("a", 6500) + "\nSECOND_ASK: update docs too"
	bigPR := resolve.PR{Number: 7, HeadRef: "agy/KW-2", HeadSHA: sha, BaseRef: "main", URL: "https://github.com/o/r/pull/7", Title: "KW-2"}
	longAskTask := resolveTask(ac, cfg, bigPR, resolve.Decision{
		Act:      true,
		Seq:      8,
		Round:    1,
		Comments: []resolve.Comment{{DatabaseID: 999, Author: "jkjamies", AuthorType: "User", Body: longOwnerAsk}},
	})
	if len(longAskTask.PR.Comments) != 1 || longAskTask.PR.Comments[0].Body != longOwnerAsk || longAskTask.PR.Comments[0].Truncated {
		t.Fatalf("longAskTask comment = %+v, want full intact 6500+ rune body with !Truncated", longAskTask.PR.Comments)
	}

	fourByteChunk := strings.Repeat("😀", 12000)
	var bigChecks []resolve.Check
	for i := range 7 {
		bigChecks = append(bigChecks, resolve.Check{Name: fmt.Sprintf("ci-%d", i+1), Summary: fourByteChunk})
	}
	var bigComments []resolve.Comment
	for i := range 10 {
		bigComments = append(bigComments, resolve.Comment{
			DatabaseID: int64(1001 + i),
			Author:     "jkjamies",
			AuthorType: "User",
			Body:       fourByteChunk,
		})
	}
	bigDec := resolve.Decision{Act: true, Seq: 9, Round: 1, Checks: bigChecks, Comments: bigComments}
	fittedTask := resolveTask(ac, cfg, bigPR, bigDec)
	fittedTask.Issued = issued
	encBytes, err := queue.EncodeItem(queue.Item{Task: fittedTask, Enqueued: issued, Claims: 1})
	if err != nil {
		t.Fatalf("queue.EncodeItem(fittedTask) error: %v", err)
	}
	if len(encBytes) > queue.MaxItem {
		t.Fatalf("encoded queue item = %d bytes, exceeds queue.MaxItem (%d)", len(encBytes), queue.MaxItem)
	}
	if len(fittedTask.PR.Comments) == 0 || len(fittedTask.PR.Comments) >= 10 {
		t.Fatalf("fitted comments count = %d, want 1..9", len(fittedTask.PR.Comments))
	}
	for i, c := range fittedTask.PR.Comments {
		wantID := int64(1001 + i)
		if c.ID != fmt.Sprintf("P%d", i+1) || c.CommentID != wantID || c.Body != fourByteChunk || c.Truncated {
			t.Fatalf("fitted comment[%d] = %+v, want intact P%d and CommentID %d", i, c, i+1, wantID)
		}
	}
	// Answering the kept batch advances OwnerCommentID only to the last kept comment,
	// leaving the omitted trailing comments (..1010) eligible for the next round!
	keptIDs := make([]int64, len(fittedTask.PR.Comments))
	for i, c := range fittedTask.PR.Comments {
		keptIDs[i] = c.CommentID
	}
	lastKept := keptIDs[len(keptIDs)-1]
	splitPRPath := filepath.Join(t.TempDir(), "split-pr.json")
	if err := writePRRecord(splitPRPath, prRecord{HeadSHA: sha}); err != nil {
		t.Fatal(err)
	}
	if err := setAnsweredComments(splitPRPath, keptIDs, 0); err != nil {
		t.Fatal(err)
	}
	splitRec, err := readPRRecord(splitPRPath)
	if err != nil || splitRec.OwnerCommentID != lastKept || !(1010 > splitRec.OwnerCommentID) {
		t.Fatalf("splitRec.OwnerCommentID = %d (err=%v), want %d (< 1010)", splitRec.OwnerCommentID, err, lastKept)
	}

	// Single comment with huge PR body shrinks context PR body first so the comment stays intact (!Truncated).
	hugeBodyPR := bigPR
	hugeBodyPR.Title = ""
	hugeBodyPR.Body = strings.Repeat("x", queue.MaxItem-6000)
	singleDec := resolve.Decision{Act: true, Seq: 10, Round: 1, Comments: []resolve.Comment{bigComments[0]}}
	singleFitted := resolveTask(ac, cfg, hugeBodyPR, singleDec)
	singleFitted.Issued = issued
	singleBytes, err := queue.EncodeItem(queue.Item{Task: singleFitted, Enqueued: issued, Claims: 1})
	if err != nil || len(singleBytes) > queue.MaxItem || len(singleFitted.PR.Comments) != 1 || singleFitted.PR.Comments[0].Body != fourByteChunk || singleFitted.PR.Comments[0].Truncated {
		t.Fatalf("singleFitted len=%d (err=%v), comment=%+v", len(singleBytes), err, singleFitted.PR.Comments)
	}

	// Single comment exceeding queue.MaxItem on its own sets Truncated=true and escalates without marking answered.
	giantComment := resolve.Comment{
		DatabaseID: 2050,
		Author:     "jkjamies",
		AuthorType: "User",
		Body:       strings.Repeat("z", queue.MaxItem+8192),
	}
	truncTask := resolveTask(ac, cfg, hugeBodyPR, resolve.Decision{Act: true, Seq: 11, Round: 1, Comments: []resolve.Comment{giantComment}})
	truncTask.ID = "kw-pr7-r11"
	truncTask.Issued = issued
	if err := truncTask.Validate(); err != nil {
		t.Fatalf("truncTask.Validate() = %v", err)
	}
	truncBytes, err := queue.EncodeItem(queue.Item{Task: truncTask, Enqueued: issued, Claims: 1})
	if err != nil || len(truncBytes) > queue.MaxItem || !truncTask.PR.Comments[0].Truncated {
		t.Fatalf("truncTask len=%d (err=%v), Truncated=%v", len(truncBytes), err, truncTask.PR.Comments[0].Truncated)
	}
	if err := writePRRecord(dirs.pr("kw", 7), prRecord{HeadSHA: sha, OwnerCommentID: 1000}); err != nil {
		t.Fatal(err)
	}
	f.pr = draftOnGitHub()
	f.posted = nil
	writeResult(t, dirs.out(truncTask.ID), task.Result{
		TaskID:     truncTask.ID,
		Outcome:    task.ReadyForPR,
		BaseSHA:    sha,
		PRComments: []task.ThreadOutcome{{ID: "P1", CommentID: 2050, Verdict: task.VerdictInvalid, Note: "answered prefix"}},
	})
	pTrunc, err := Publish(context.Background(), ac, truncTask, cfg, dirs)
	if err != nil || !pTrunc.HandedOff {
		t.Fatalf("Publish(truncated comment) = %+v, %v; want HandedOff", pTrunc, err)
	}
	recAfterTrunc, err := readPRRecord(dirs.pr("kw", 7))
	if err != nil || recAfterTrunc.OwnerCommentID != 1000 {
		t.Fatalf("OwnerCommentID after truncated comment = %d (%v), want unchanged 1000", recAfterTrunc.OwnerCommentID, err)
	}
	for _, postedBody := range f.posted {
		if strings.Contains(postedBody, publish.CommentMarker(2050)) {
			t.Fatalf("truncated comment must never emit CommentMarker(2050):\n%s", postedBody)
		}
	}
	if len(f.posted) != 1 || !strings.Contains(f.posted[0], "exceeded the queue size limit and was truncated") {
		t.Fatalf("expected 1 handoff explaining truncation, got %v", f.posted)
	}
	// Whole-round NeedsHuman also leaves OwnerCommentID unchanged for truncated comments.
	truncNH := truncTask
	truncNH.ID = "kw-pr7-r12"
	f.posted = nil
	writeResult(t, dirs.out(truncNH.ID), task.Result{
		TaskID:  truncNH.ID,
		Outcome: task.NeedsHuman,
		Reason:  "stuck",
	})
	pTruncNH, err := Publish(context.Background(), ac, truncNH, cfg, dirs)
	if err != nil || !pTruncNH.HandedOff {
		t.Fatalf("Publish(truncated NeedsHuman) = %+v, %v", pTruncNH, err)
	}
	recAfterNH, err := readPRRecord(dirs.pr("kw", 7))
	if err != nil || recAfterNH.OwnerCommentID != 1000 {
		t.Fatalf("OwnerCommentID after truncated NeedsHuman = %d (%v), want unchanged 1000", recAfterNH.OwnerCommentID, err)
	}

	// 15. When an earlier standalone-oversized comment (2050) is followed by a normal owner comment (2051),
	// fitPRComments drops 2050 first (SkippedCommentID=2050) so 2051 runs intact, Publish records 2051 in
	// AnsweredCommentIDs without advancing OwnerCommentID past 2050, and the next PlanRound delivers 2050
	// without re-planning 2051 (even if reply comments scrolled out).
	if err := writePRRecord(dirs.pr("kw", 7), prRecord{HeadSHA: sha, OwnerCommentID: 1000}); err != nil {
		t.Fatal(err)
	}
	f.forget = true
	f.pr = draftOnGitHub(
		map[string]any{
			"databaseId": 2050,
			"author":     map[string]any{"login": "jkjamies", "__typename": "User"},
			"body":       giantComment.Body,
			"createdAt":  "2026-10-13T12:30:00Z",
			"updatedAt":  "2026-10-13T12:30:00Z",
		},
		map[string]any{
			"databaseId": 2051,
			"author":     map[string]any{"login": "jkjamies", "__typename": "User"},
			"body":       "please fix the typo in README",
			"createdAt":  "2026-10-13T12:31:00Z",
			"updatedAt":  "2026-10-13T12:31:00Z",
		},
	)
	planOOO, err := PlanRound(context.Background(), ac, cfg, dirs, 7)
	if err != nil || planOOO.Task == nil || len(planOOO.Task.PR.Comments) != 1 {
		t.Fatalf("PlanRound(oversized+normal) = %+v, %v", planOOO, err)
	}
	if got := planOOO.Task.PR.Comments[0]; got.CommentID != 2051 || got.Truncated || planOOO.Task.PR.SkippedCommentID != 2050 {
		t.Fatalf("planned out-of-order comment = %+v, SkippedCommentID=%d; want 2051 intact and SkippedCommentID=2050", got, planOOO.Task.PR.SkippedCommentID)
	}
	oooTk := *planOOO.Task
	oooTk.Issued = issued
	f.posted = nil
	writeResult(t, dirs.out(oooTk.ID), task.Result{
		TaskID:     oooTk.ID,
		Outcome:    task.ReadyForPR,
		BaseSHA:    sha,
		PRComments: []task.ThreadOutcome{{ID: "P1", CommentID: 2051, Verdict: task.VerdictInvalid, Note: "already fixed"}},
	})
	pOOO, err := Publish(context.Background(), ac, oooTk, cfg, dirs)
	if err != nil || !pOOO.CommentsAnswered || !pOOO.Answered {
		t.Fatalf("Publish(out-of-order 2051) = %+v, %v", pOOO, err)
	}
	recOOO, err := readPRRecord(dirs.pr("kw", 7))
	if err != nil || recOOO.OwnerCommentID != 1000 || len(recOOO.AnsweredCommentIDs) != 1 || recOOO.AnsweredCommentIDs[0] != 2051 {
		t.Fatalf("prRecord after out-of-order publish = %+v, %v; want OwnerCommentID=1000 and AnsweredCommentIDs=[2051]", recOOO, err)
	}
	planNext, err := PlanRound(context.Background(), ac, cfg, dirs, 7)
	if err != nil || planNext.Task == nil || len(planNext.Task.PR.Comments) != 1 || planNext.Task.PR.Comments[0].CommentID != 2050 || !planNext.Task.PR.Comments[0].Truncated {
		t.Fatalf("PlanRound(after 2051 answered) = %+v, %v; want only truncated 2050", planNext, err)
	}

	// 16. Review-held changes refuse NoDrafts fallback (both on KindNew open and KindResolve EnsureDraft),
	// and a stale KindResolve push (ErrBranchMoved) leaves a ready PR ready with Unreviewed=false.
	fNoDrafts := &fakeGitHub{t: t, noDrafts: true}
	acNoDrafts, cfgNoDrafts, dirsNoDrafts := appOn(t, fNoDrafts)
	newHeldTk := task.Task{
		ID: "kw-nodrafts-held", Kind: task.KindNew, Repo: "kw", BaseRef: "main", Issued: issued,
		Ticket: task.Ticket{Source: "jira", Key: "KW-99", Title: "Update AGENTS.md"},
	}
	if err := os.MkdirAll(filepath.Dir(dirsNoDrafts.record(newHeldTk.ID)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(dirsNoDrafts.record(newHeldTk.ID), Published{Commit: sha, Branch: "agy/KW-99", Issued: issued}); err != nil {
		t.Fatal(err)
	}
	writeResult(t, dirsNoDrafts.out(newHeldTk.ID), task.Result{
		TaskID: newHeldTk.ID, Outcome: task.ReadyForPR, BaseSHA: sha,
		Patch: "change.patch", FilesChanged: []string{"AGENTS.md"}, ProtectedFiles: []string{"AGENTS.md"},
	})
	if err := os.WriteFile(filepath.Join(dirsNoDrafts.out(newHeldTk.ID), "reviews", "review-1.json"), []byte(`{"findings":[]}`), 0o600); err != nil {
		_ = os.MkdirAll(filepath.Join(dirsNoDrafts.out(newHeldTk.ID), "reviews"), 0o700)
		if err := os.WriteFile(filepath.Join(dirsNoDrafts.out(newHeldTk.ID), "reviews", "review-1.json"), []byte(`{"findings":[]}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	pubHeldNoDraft, err := Publish(context.Background(), acNoDrafts, newHeldTk, cfgNoDrafts, dirsNoDrafts)
	if err == nil || !strings.Contains(err.Error(), "Draft pull requests are not supported") || pubHeldNoDraft.PR != 0 {
		t.Fatalf("Publish(KindNew protectedHeld + noDrafts) = %+v, %v; want draft-refusal error without opening ready PR", pubHeldNoDraft, err)
	}
	if gotWrites := strings.Join(fNoDrafts.writes(), "|"); gotWrites != "POST /repos/o/r/pulls" || !strings.Contains(fNoDrafts.body("POST /repos/o/r/pulls"), `"draft":true`) {
		t.Fatalf("Publish(noDrafts) writes=%q body=%s; want single draft:true open attempt", gotWrites, fNoDrafts.body("POST /repos/o/r/pulls"))
	}
	// If HeldFiles was recorded at push time and AGENTS.md later moves into ProtectedPaths before retry, the hold still survives.
	if err := writeJSON(dirsNoDrafts.record(newHeldTk.ID), Published{Commit: sha, Branch: "agy/KW-99", HeldFiles: []string{"AGENTS.md"}, Issued: issued}); err != nil {
		t.Fatal(err)
	}
	fNoDrafts.noDrafts = false
	cfgHardened := cfgNoDrafts
	cfgHardened.ProtectedPaths = append(append([]string{}, cfgNoDrafts.ProtectedPaths...), "AGENTS.md")
	pubRetryHeld, err := Publish(context.Background(), acNoDrafts, newHeldTk, cfgHardened, dirsNoDrafts)
	if err != nil || !pubRetryHeld.Draft || !pubRetryHeld.HandedOff || pubRetryHeld.Protected != "AGENTS.md" {
		t.Fatalf("Publish(retry after AGENTS.md hardened) = %+v, %v; want held draft with Protected=AGENTS.md", pubRetryHeld, err)
	}
	fNoDrafts.noDrafts = true

	// Ready PR #7 on local bare remote: pushWithGuards refuses noDrafts=true before git push,
	// and leaves PR ready + Unreviewed=false when remote branch moved (ErrBranchMoved).
	bareDir := filepath.Join(t.TempDir(), "remote.git")
	workDir := filepath.Join(t.TempDir(), "work")
	runGit := func(dir string, args ...string) string {
		t.Helper()
		gctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		cmd := exec.CommandContext(gctx, "git", args...)
		cmd.Dir = dir
		cmd.Env = proc.CleanEnv(
			"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.com",
			"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
			"GIT_TERMINAL_PROMPT=0", "GIT_ALLOW_PROTOCOL=file",
		)
		proc.Group(cmd, 5*time.Second)
		out, gerr := cmd.CombinedOutput()
		proc.KillGroup(cmd)
		if gerr != nil {
			t.Fatalf("git %v: %v\n%s", args, gerr, out)
		}
		return strings.TrimSpace(string(out))
	}
	if err := os.MkdirAll(bareDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(bareDir, "init", "-q", "--bare", "--template=", "--initial-branch=main")
	runGit(workDir, "init", "-q", "--template=", "--initial-branch=main")
	runGit(workDir, "remote", "add", "origin", bareDir)
	if err := os.WriteFile(filepath.Join(workDir, "AGENTS.md"), []byte("# Base\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGit(workDir, "add", "AGENTS.md")
	runGit(workDir, "commit", "-q", "-m", "init")
	runGit(workDir, "push", "-q", "origin", "HEAD:main", "HEAD:agy/KW-77")
	branchSHA1 := runGit(workDir, "rev-parse", "HEAD")

	if err := os.WriteFile(filepath.Join(workDir, "AGENTS.md"), []byte("# Round edit\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	heldPatch := []byte(runGit(workDir, "diff", "--binary", branchSHA1) + "\n")
	runGit(workDir, "checkout", "-q", "--", "AGENTS.md")

	clNoDrafts, _, err := app.NewSession(acNoDrafts).Client(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	fNoDrafts.pr = map[string]any{"id": "PR_ready7", "isDraft": false}
	if err := writePRRecord(dirsNoDrafts.pr("kw", 7), prRecord{HeadSHA: branchSHA1, Unreviewed: false}); err != nil {
		t.Fatal(err)
	}
	resHeldRound := task.Task{
		ID: "kw-pr7-r1-nodrafts", Kind: task.KindResolve, Repo: "kw", BaseRef: "main", Issued: issued,
		Ticket: task.Ticket{Key: "7", Title: "PR #7"},
		PR:     &task.PullRequest{Number: 7, HeadRef: "agy/KW-77", HeadSHA: branchSHA1, Round: 1},
	}
	chGuard := publish.Change{
		Owner: "o", Repo: "r", Remote: bareDir, Branch: "agy/KW-77", Parent: branchSHA1,
		Patch: heldPatch, Message: "fix round\n", Protected: cfgNoDrafts.Protected, Held: cfgNoDrafts.Held,
	}
	acct := publish.Account{ID: 1, Login: "jkjamies"}
	if _, err := pushWithGuards(context.Background(), clNoDrafts, "tok", acct, acct, chGuard, dirsNoDrafts, "kw", resHeldRound, "o", "r", false, false, true); err == nil || !publish.NoDrafts(err) {
		t.Fatalf("pushWithGuards(KindResolve protectedHeld + noDrafts) = %v; want EnsureDraft NoDrafts error before push", err)
	}
	if !strings.Contains(strings.Join(fNoDrafts.writes(), "|"), "POST /graphql draft") {
		t.Fatalf("pushWithGuards(noDrafts) writes = %v; want POST /graphql draft attempt", fNoDrafts.writes())
	}
	if gotRef := runGit(bareDir, "rev-parse", "refs/heads/agy/KW-77"); gotRef != branchSHA1 {
		t.Fatalf("bare ref after noDrafts refusal = %s, want %s", gotRef, branchSHA1)
	}
	recAfterNoDraft, err := readPRRecord(dirsNoDrafts.pr("kw", 7))
	if err != nil || recAfterNoDraft.Unreviewed {
		t.Fatalf("prRecord after noDrafts refusal = %+v, %v; want Unreviewed=false", recAfterNoDraft, err)
	}

	// Pre-receive hook rejecting push while remote tip stays at branchSHA1 (ErrPushRejected)
	// clears Unreviewed and leaves the PR safely in draft (since GitHub's readiness mutation
	// accepts no expected head SHA) while reporting that it was converted to draft.
	fNoDrafts.noDrafts = false
	if err := os.MkdirAll(filepath.Join(bareDir, "hooks"), 0o755); err != nil {
		t.Fatal(err)
	}
	hookPath := filepath.Join(bareDir, "hooks", "pre-receive")
	if err := os.WriteFile(hookPath, []byte("#!/bin/sh\necho 'protected branch rule' >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	fNoDrafts.pr = map[string]any{"id": "PR_ready7", "isDraft": false, "headRefOid": branchSHA1}
	_, rejectErr := pushWithGuards(context.Background(), clNoDrafts, "tok", acct, acct, chGuard, dirsNoDrafts, "kw", resHeldRound, "o", "r", false, false, true)
	if !errors.Is(rejectErr, publish.ErrPushRejected) || !strings.Contains(rejectErr.Error(), "converted to draft") {
		t.Fatalf("pushWithGuards(rejected push) = %v; want ErrPushRejected mentioning draft conversion", rejectErr)
	}
	recAfterReject, err := readPRRecord(dirsNoDrafts.pr("kw", 7))
	if err != nil || recAfterReject.Unreviewed || fNoDrafts.pr["isDraft"] != true {
		t.Fatalf("after ErrPushRejected: prRecord=%+v (err=%v), isDraft=%v; want Unreviewed=false and isDraft=true", recAfterReject, err, fNoDrafts.pr["isDraft"])
	}
	fNoDrafts.pr["isDraft"] = false
	if err := os.Remove(hookPath); err != nil {
		t.Fatal(err)
	}

	// Advance remote agy/KW-77 so branchSHA1 is stale -> ErrBranchMoved leaves ready PR untouched and Unreviewed=false.
	if err := os.WriteFile(filepath.Join(workDir, "b.go"), []byte("package main\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGit(workDir, "add", "b.go")
	runGit(workDir, "commit", "-q", "-m", "someone else pushed")
	runGit(workDir, "push", "-q", "origin", "HEAD:agy/KW-77")
	if _, err := pushWithGuards(context.Background(), clNoDrafts, "tok", acct, acct, chGuard, dirsNoDrafts, "kw", resHeldRound, "o", "r", false, false, true); !errors.Is(err, publish.ErrBranchMoved) {
		t.Fatalf("pushWithGuards(stale KindResolve protectedHeld) = %v; want ErrBranchMoved", err)
	}
	recAfterStale, err := readPRRecord(dirsNoDrafts.pr("kw", 7))
	if err != nil || recAfterStale.Unreviewed || fNoDrafts.pr["isDraft"] != false {
		t.Fatalf("after ErrBranchMoved: prRecord=%+v (err=%v), isDraft=%v; want Unreviewed=false and isDraft=false", recAfterStale, err, fNoDrafts.pr["isDraft"])
	}

	// Owner-comment round with piggybacked BaseSHA keeps at least 1 comment under queue.MaxItem instead of becoming IsPureSync.
	syncAndCommentTask := resolveTask(ac, cfg, hugeBodyPR, resolve.Decision{Act: true, BaseSHA: sha, Seq: 15, Round: 1, Comments: []resolve.Comment{giantComment}})
	if syncAndCommentTask.PR.IsPureSync() || len(syncAndCommentTask.PR.Comments) != 1 || !syncAndCommentTask.PR.Comments[0].Truncated {
		t.Fatalf("resolveTask(BaseSHA + giant comment) IsPureSync=%v, Comments=%+v; want 1 truncated comment", syncAndCommentTask.PR.IsPureSync(), syncAndCommentTask.PR.Comments)
	}
}
