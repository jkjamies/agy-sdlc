// Package flow is what the commands do on GitHub, as functions the CLI and
// the orchestrator share: publishing a result, and planning a fix round.
package flow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/app"
	"github.com/jkjamies/agy-sdlc/internal/platform/coderabbit"
	"github.com/jkjamies/agy-sdlc/internal/platform/githubapp"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/lock"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/publisher/publish"
	"github.com/jkjamies/agy-sdlc/internal/publisher/resolve"
)

// Dirs says where publishing reads and writes.
//
// Outputs is the worker's state root, holding results, patches and logs.
// Publishing only reads it, and trusts none of it: code the agent wrote ran
// as the user that writes it.
//
// Own is the publisher's own state: its records of what it did, the fix
// rounds it planned, its locks and its scratch clones. Nothing the worker
// runs can write it when the publisher has a user of its own, and nothing
// the publisher acts on comes from anywhere else.
type Dirs struct {
	Outputs layout.Layout
	Own     string
}

func (d Dirs) out(id string) string { return d.Outputs.For(id).Out }
func (d Dirs) locks() string        { return filepath.Join(d.Own, layout.LocksDir) }
func (d Dirs) tasks() string        { return filepath.Join(d.Own, "tasks") }
func (d Dirs) pr(repo string, number int) string {
	return filepath.Join(d.Own, "prs", fmt.Sprintf("%s-%d.json", strings.ToLower(repo), number))
}
func (d Dirs) record(id string) string {
	return filepath.Join(d.Own, "published", strings.ToLower(id)+".json")
}

// ErrAlreadyPublished comes back, with the record, from publishing a task
// whose every step is done. A caller retrying after a crash can take it as
// success.
var ErrAlreadyPublished = errors.New("already published")

// ErrPRNotOpen comes back from publishing a resolve task when its pull
// request has already merged or closed on GitHub.
var ErrPRNotOpen = errors.New("pull request is not open")

// ReviewDisposition records one deduplicated CodeRabbit PR review thread
// outcome key ("<nodeID>:<round>") and verdict for a published resolve round.
type ReviewDisposition struct {
	Key     string `json:"key"`
	Verdict string `json:"verdict"`
}

// Published is what publishing a task did, saved in the publisher's own
// state one step at a time. The next publish redoes only the steps
// that haven't happened; once all have, it refuses to publish again. Each
// step is a field of its own, so a crash between two steps leaves a record
// that says exactly what's missing. A record is for one run of its task,
// the one issued at Issued.
type Published struct {
	PR         int      `json:"pr,omitempty"`
	URL        string   `json:"url,omitempty"`
	Branch     string   `json:"branch,omitempty"`
	Commit     string   `json:"commit,omitempty"`
	Files      []string `json:"files,omitempty"`
	HeldFiles  []string `json:"held_files,omitempty"`
	CleanMerge bool     `json:"clean_merge,omitempty"`
	// Draft says the new pull request opened as a draft, which asks for
	// review when it goes ready. One that opened ready, where the repository
	// can't have drafts, asks as it opens, and ReviewRequested says it has.
	Draft           bool     `json:"draft,omitempty"`
	Labeled         bool     `json:"labeled,omitempty"` // the agent-authored label is on
	ReviewRequested bool     `json:"review_requested,omitempty"`
	Replied         []string `json:"replied,omitempty"` // threads answered by the agent's verdict
	// ChecksAnswered says the comment answering the round's failing checks
	// went up.
	ChecksAnswered bool `json:"checks_answered,omitempty"`
	// CommentsAnswered says the comment answering the round's top-level owner
	// pull request comments went up.
	CommentsAnswered bool     `json:"comments_answered,omitempty"`
	Resolved         []string `json:"resolved,omitempty"`   // bots' threads resolved once fixed
	Answered         bool     `json:"answered,omitempty"`   // every fixed thread was answered, and any handoff made
	HandedOff        bool     `json:"handed_off,omitempty"` // the pull request went to a person
	// Unreviewed is why no CodeRabbit review covers the change, as the
	// worker says, for one that went up unreviewed: then the pull request
	// goes to the owner, and a draft stays one.
	Unreviewed string `json:"unreviewed,omitempty"`
	// Bypassed summarizes blocking CodeRabbit CLI findings bypassed or
	// marked needs_person for manual review: then the pull request goes to
	// the owner, and a draft stays one until the owner reviews it.
	Bypassed string `json:"bypassed,omitempty"`
	// Protected summarizes review-held repository paths modified by the
	// change: then the pull request goes to the owner, and a draft stays one
	// until the owner reviews it.
	Protected string `json:"protected,omitempty"`
	// VerifyBugs summarizes unresolved CodeRabbit CLI Verify bugs left after
	// the local verify pass: then the pull request goes to the owner and stays
	// a draft until the owner reviews it.
	VerifyBugs string   `json:"verify_bugs,omitempty"`
	Problems   []string `json:"problems,omitempty"` // what failed in the last attempt
	// Issued names the run this publishes, by when its task was issued.
	Issued             time.Time           `json:"issued,omitzero"`
	ReviewStats        task.ReviewStats    `json:"review_stats,omitzero"`
	ReviewDispositions []ReviewDisposition `json:"review_dispositions,omitempty"`
}

// Publish puts a task's result on GitHub in the owner's name. A verified
// change is pushed and then opened as a pull request, or for a resolve task,
// answered thread by thread. A resolve task that needs a person hands its
// pull request to the owner, and so does an unreviewed change, which no
// CodeRabbit review covers: then a draft stays one, for the owner to make
// ready. Nothing in the worker's output is taken on trust: the change must
// sit on the base branch, and the patch and every text are checked again.
func Publish(ctx context.Context, ac app.Config, t task.Task, cfg repoconfig.Config, dirs Dirs) (Published, error) {
	cfg = cfg.WithDefaults()
	if t.Kind == task.KindResolve && t.PR != nil && t.PR.Number > 0 {
		releasePR, err := lock.AcquireWait(ctx, dirs.locks(), fmt.Sprintf("pr-%s-%d", cfg.Name, t.PR.Number))
		if err != nil {
			return Published{}, err
		}
		defer releasePR()
	}
	release, err := lock.Acquire(dirs.locks(), "task-"+t.ID)
	if err != nil {
		return Published{}, err
	}
	defer release()
	owner, repo, err := app.GitHubRepo(cfg.CloneURL)
	if err != nil {
		return Published{}, err
	}
	out := dirs.out(t.ID)
	marker := dirs.record(t.ID)
	if err := os.MkdirAll(filepath.Dir(marker), layout.DirMode); err != nil {
		return Published{}, err
	}
	p, err := readPublished(marker)
	if err != nil {
		return p, err
	}
	// A record is for one run of its task, named by when the task was
	// issued, which only the orchestrator and the resolver set. So another
	// run starts it over, done or not, before anything in it counts: one
	// the owner retried, or a fix round planned again under the same ID
	// after a handoff that pushed nothing. What an earlier run did is not
	// this run's. If its branch is still on GitHub, this run's push fails
	// and names it.
	if !p.Issued.Equal(t.Issued) {
		p = Published{}
	}
	// The record is the publisher's own, but it decides what is pushed,
	// opened and replied, so it must still say only what this publisher
	// could have written for this task.
	if err := p.check(t, owner, repo); err != nil {
		return Published{}, fmt.Errorf("%s: %w", marker, err)
	}
	if len(p.Problems) == 0 && p.done(t) {
		return p, fmt.Errorf("%w: %s; see %s", ErrAlreadyPublished, t.ID, marker)
	}
	p.Issued, p.Problems = t.Issued, nil

	res, err := readResult(out, t)
	if err != nil {
		return p, err
	}

	s := app.NewSession(ac)
	client, tok, err := s.Client(ctx)
	if err != nil {
		return p, err
	}
	if t.Kind == task.KindResolve {
		if t.PR == nil || t.PR.Number <= 0 {
			return p, fmt.Errorf("%s has no pull request", t.ID)
		}
		state, err := prState(ctx, client, owner, repo, t.PR.Number)
		if err != nil {
			return p, err
		}
		if state != PROpen {
			return p, fmt.Errorf("%w: %s/%s#%d is %s", ErrPRNotOpen, owner, repo, t.PR.Number, state)
		}
	}

	switch {
	case t.Kind == task.KindResolve && res.Outcome == task.NeedsHuman:
		p.PR = t.PR.Number
		prPath := dirs.pr(cfg.Name, p.PR)
		if !p.HandedOff {
			held, err := dirs.held(cfg.Name, p.PR)
			if err != nil {
				return p, err
			}
			handoff := publish.Handoff(res.Reason, openThreads(t, res, owner, repo))
			if err := publish.Escalate(ctx, client, owner, repo, t.PR.Number, ac.CapLabel, ac.Owner, handoff, held); err != nil {
				p.Problems = append(p.Problems, "hand off: "+err.Error())
			} else {
				p.HandedOff = true
			}
		}
		if p.HandedOff {
			var commentIDs []int64
			for _, c := range t.PR.Comments {
				if c.CommentID > 0 && !c.Truncated {
					commentIDs = append(commentIDs, c.CommentID)
				}
			}
			if len(commentIDs) > 0 && !p.CommentsAnswered {
				if err := setAnsweredComments(prPath, commentIDs, t.PR.SkippedCommentID); err != nil {
					p.Problems = append(p.Problems, "record the comments answered: "+err.Error())
				} else {
					p.CommentsAnswered = true
				}
			}
			var disps []ReviewDisposition
			for _, th := range t.PR.Threads {
				if th.ByCodeRabbit {
					disps = append(disps, ReviewDisposition{
						Key:     dispositionKey(t, th),
						Verdict: task.VerdictNeedsPerson,
					})
				}
			}
			tallyThreadDispositions(prPath, &p, disps)
		}
		return p, saveResolvePublished(marker, prPath, &p)
	case !res.Outcome.Publishable():
		return p, fmt.Errorf("%s is %s, not ready for a pull request: %s", t.ID, res.Outcome, res.Reason)
	}
	if res.MergeParent != "" && (t.Kind != task.KindResolve || t.PR.BaseSHA == "") {
		return p, fmt.Errorf("%s names unexpected merge parent %q", t.ID, res.MergeParent)
	}
	if t.Kind == task.KindResolve && t.PR.BaseSHA != "" && res.MergeParent != t.PR.BaseSHA {
		return p, fmt.Errorf("%s merged %q, not the task's base %s", t.ID, res.MergeParent, t.PR.BaseSHA)
	}
	unreviewed := res.Outcome == task.Unreviewed
	if unreviewed && res.Patch == "" && res.MergeParent == "" {
		// An unreviewed change always has its patch. Refused here, before
		// anything is recorded, held or posted for it.
		return p, fmt.Errorf("%s is unreviewed, but its result names no patch, which an unreviewed change always has", t.ID)
	}
	if unreviewed {
		p.Unreviewed = oneLine(publish.Scrub(res.Reason), maxUnreviewed)
	}
	answerOnly := t.Kind == task.KindResolve && res.Patch == "" && res.MergeParent == "" && p.Commit == ""
	if answerOnly {
		res.ProtectedFiles = nil
	} else {
		res.ProtectedFiles = cfg.Held(res.ProtectedFiles)
		// Keep holds already recorded at push time even if repo config changed before retry.
		for _, f := range p.HeldFiles {
			if f != "" && !slices.Contains(res.ProtectedFiles, f) {
				res.ProtectedFiles = append(res.ProtectedFiles, f)
			}
		}
		slices.Sort(res.ProtectedFiles)
	}
	if t.NoPR && len(res.ProtectedFiles) > 0 {
		return p, fmt.Errorf("%s modifies review-held files (%s) and cannot push without a pull request", t.ID, scrubPaths(res.ProtectedFiles))
	}
	bypassed := !unreviewed && res.HasBypassedBlocking()
	if t.NoPR && bypassed {
		return p, fmt.Errorf("%s has bypassed blocking CodeRabbit findings and cannot push without a pull request", t.ID)
	}
	if bypassed {
		p.Bypassed = oneLine(publish.BypassedSummary(res.BypassedFindings), maxUnreviewed)
	}
	protectedHeld := len(res.ProtectedFiles) > 0
	if protectedHeld {
		p.Protected = oneLine(publish.ProtectedSummary(res.ProtectedFiles), maxUnreviewed)
	}
	verifyHeld := res.HasUnresolvedVerifyBugs()
	if t.NoPR && verifyHeld {
		return p, fmt.Errorf("%s has unresolved CodeRabbit Verify findings and cannot push without a pull request", t.ID)
	}
	if verifyHeld {
		p.VerifyBugs = oneLine(publish.VerifySummaryText(res.VerifySummary), maxUnreviewed)
	}

	// A new pull request's body, for a draft and for one that opens ready.
	var title, body, readyBody string
	var findings []coderabbit.Finding
	if t.Kind == task.KindNew && !t.NoPR {
		if !unreviewed {
			if findings, err = reviewFindings(out, res); err != nil {
				return p, fmt.Errorf("read the review's findings: %w", err)
			}
		}
		title = publish.Title(t)
		body = publish.Body(t, res, findings, cfg.BlockingSeverities, ac.MaxRounds, true)
		readyBody = publish.Body(t, res, findings, cfg.BlockingSeverities, ac.MaxRounds, false)
	}
	// Checked on every attempt, since a resumed one opens the pull request too.
	if err := publish.CheckOutgoing(title, body, readyBody); err != nil {
		return p, err
	}
	if p.Commit == "" && !answerOnly {
		change, err := change(ctx, client, t, res, out, owner, repo, cfg)
		if err != nil {
			return p, err
		}
		if err := publish.CheckOutgoing(change.Message); err != nil {
			return p, err
		}
		bot, err := s.Bot(ctx, client)
		if err != nil {
			return p, err
		}
		me, err := s.Me()
		if err != nil {
			return p, err
		}
		var author publish.Account
		author, change.Message = authorship(s.CommitAuthor(), bot, me, change.Message)
		pushed, err := pushWithGuards(ctx, client, tok, author, me, change, dirs, cfg.Name, t, owner, repo, unreviewed, bypassed, protectedHeld)
		if err != nil {
			return p, err
		}
		p.Branch, p.Commit, p.Files, p.HeldFiles, p.CleanMerge = change.Branch, pushed.SHA, pushed.Files, pushed.Held, pushed.CleanMerge
		addedHeld := false
		for _, f := range pushed.Held {
			if !slices.Contains(res.ProtectedFiles, f) {
				res.ProtectedFiles = append(res.ProtectedFiles, f)
				addedHeld = true
			}
		}
		slices.Sort(res.ProtectedFiles)
		if len(res.ProtectedFiles) > 0 {
			protectedHeld = true
			p.Protected = oneLine(publish.ProtectedSummary(res.ProtectedFiles), maxUnreviewed)
		}
		// Record the push before anything else can fail. The record isn't
		// done until the steps after it are, so a crash from here on is
		// resumed by the next publish.
		if err := writeJSON(marker, p); err != nil {
			return p, fmt.Errorf("pushed %s to %s, but recording it failed: %w", p.Commit, p.Branch, err)
		}
		if addedHeld && t.Kind == task.KindNew && !t.NoPR {
			body = publish.Body(t, res, findings, cfg.BlockingSeverities, ac.MaxRounds, true)
			readyBody = publish.Body(t, res, findings, cfg.BlockingSeverities, ac.MaxRounds, false)
			if err := publish.CheckOutgoing(body, readyBody); err != nil {
				return p, err
			}
		}
	}
	if t.NoPR {
		return p, saveProblems(marker, p)
	}

	if t.Kind == task.KindNew {
		if p.PR == 0 {
			// A crash after opening the pull request but before recording it
			// leaves it open: adopt it rather than fail to open a second one.
			opened, found, err := publish.FindPR(ctx, client, owner, repo, p.Branch)
			if err == nil && !found {
				opened, err = openDraftOrReady(ctx, client, publish.PR{
					Owner: owner, Repo: repo, Head: p.Branch, Base: t.BaseRef, Title: title, Body: body, Draft: true,
				}, readyBody, !protectedHeld)
			} else if err == nil && protectedHeld && !opened.Draft {
				if _, derr := publish.EnsureDraftState(ctx, client, owner, repo, opened.Number); derr != nil {
					err = derr
				} else {
					opened.Draft = true
				}
			}
			if err != nil {
				p.Problems = append(p.Problems, err.Error())
				return p, saveProblems(marker, p)
			}
			p.PR, p.URL, p.Draft = opened.Number, opened.URL, opened.Draft
			if err := writeJSON(marker, p); err != nil {
				return p, fmt.Errorf("opened %s, but recording it failed: %w", p.URL, err)
			}
		}
		if !p.Labeled {
			if err := publish.AddLabel(ctx, client, owner, repo, p.PR, publish.AgentLabel); err != nil {
				p.Problems = append(p.Problems, err.Error())
				return p, saveProblems(marker, p)
			}
			p.Labeled = true
		}
		if p.Commit != "" && !unreviewed && !bypassed && !protectedHeld && !verifyHeld {
			if err := setPublishedHead(dirs.pr(cfg.Name, p.PR), p.Commit); err != nil {
				p.Problems = append(p.Problems, "record published head: "+err.Error())
				return p, saveProblems(marker, p)
			}
		}
		switch {
		case unreviewed && !p.HandedOff:
			// No review covers it, so it goes to the owner, and asks no one
			// else. The hold is recorded first, in the publisher's own
			// state: it keeps the draft from going ready, which only the
			// owner does now.
			if err := setUnreviewed(dirs.pr(cfg.Name, p.PR)); err != nil {
				return p, err
			}
			why := "No CodeRabbit review covers this change, so it waits for its owner"
			if p.Draft {
				why += ", and stays a draft until they make it ready"
			}
			detail := why + ". The worker says: " + res.Reason
			if verifyHeld {
				detail += "\n\nUnresolved CodeRabbit Verify bugs:\n" + publish.VerifySummaryText(res.VerifySummary)
			}
			if len(res.ProtectedFiles) > 0 {
				detail += "\n\nModified review-held files:\n" + publish.ProtectedSummary(res.ProtectedFiles)
			}
			handoff := publish.Handoff(detail, nil)
			var escErr error
			if protectedHeld {
				escErr = publish.EscalateDraft(ctx, client, owner, repo, p.PR, ac.CapLabel, ac.Owner, handoff)
			} else {
				escErr = publish.Escalate(ctx, client, owner, repo, p.PR, ac.CapLabel, ac.Owner, handoff, true)
			}
			if escErr != nil {
				p.Problems = append(p.Problems, "hand off: "+escErr.Error())
				return p, saveProblems(marker, p)
			}
			if protectedHeld {
				p.Draft = true
			}
			p.HandedOff = true
		case (bypassed || protectedHeld || verifyHeld) && !p.HandedOff:
			if err := setUnreviewed(dirs.pr(cfg.Name, p.PR)); err != nil {
				return p, err
			}
			why, details := newPRHoldMessage(res, bypassed, verifyHeld, protectedHeld)
			if p.Draft || protectedHeld {
				why += ", and stays a draft until they review it and make it ready"
			}
			handoff := publish.Handoff(why+":\n\n"+details, nil)
			var escErr error
			if protectedHeld {
				escErr = publish.EscalateDraft(ctx, client, owner, repo, p.PR, ac.CapLabel, ac.Owner, handoff)
			} else {
				escErr = publish.Escalate(ctx, client, owner, repo, p.PR, ac.CapLabel, ac.Owner, handoff, true)
			}
			if escErr != nil {
				p.Problems = append(p.Problems, "hand off: "+escErr.Error())
				return p, saveProblems(marker, p)
			}
			if protectedHeld {
				p.Draft = true
			}
			p.HandedOff = true
		case !unreviewed && !bypassed && !protectedHeld && !verifyHeld && !p.Draft && !p.ReviewRequested:
			if err := publish.RequestReview(ctx, client, owner, repo, p.PR, cfg.ReviewersBut(ac.Owner)); err != nil {
				p.Problems = append(p.Problems, err.Error())
				return p, saveProblems(marker, p)
			}
			p.ReviewRequested = true
		}
	} else {
		p.PR = t.PR.Number
		prPath := dirs.pr(cfg.Name, p.PR)
		if (unreviewed || bypassed || protectedHeld) && !answerOnly {
			if err := setUnreviewed(prPath); err != nil {
				return p, err
			}
		}
		if res.MergeParent != "" && p.Commit != "" {
			if err := finishSyncRecord(prPath, t, res, p.Commit, p.CleanMerge); err != nil {
				p.Problems = append(p.Problems, "record base sync: "+err.Error())
				return p, saveProblems(marker, p)
			}
		} else if p.Commit != "" {
			if err := finishRoundRecord(prPath, t.PR.Round); err != nil {
				p.Problems = append(p.Problems, "record round: "+err.Error())
				return p, saveProblems(marker, p)
			}
			if !unreviewed && !bypassed && !protectedHeld {
				if err := setPublishedHead(prPath, p.Commit); err != nil {
					p.Problems = append(p.Problems, "record published head: "+err.Error())
					return p, saveProblems(marker, p)
				}
			}
		}
		held, err := dirs.held(cfg.Name, p.PR)
		if err != nil {
			return p, err
		}
		answerThreads(ctx, client, ac, owner, repo, t, res, held, prPath, &p)
		if answerOnly && p.Answered {
			if err := finishRoundRecord(prPath, t.PR.Round); err != nil {
				p.Answered = false
				p.Problems = append(p.Problems, "record round: "+err.Error())
				return p, saveResolvePublished(marker, prPath, &p)
			}
		}
	}
	if t.Kind == task.KindResolve {
		return p, saveResolvePublished(marker, dirs.pr(cfg.Name, p.PR), &p)
	}
	return p, saveProblems(marker, p)
}

func newPRHoldMessage(res task.Result, bypassed, verifyHeld, protectedHeld bool) (why, details string) {
	var reasons []string
	var sections []string
	if bypassed {
		reasons = append(reasons, "blocking CodeRabbit CLI findings were bypassed")
		sections = append(sections, publish.BypassedSummary(res.BypassedFindings))
	}
	if verifyHeld {
		reasons = append(reasons, "CodeRabbit Verify reported unresolved runtime bugs")
		sec := publish.VerifySummaryText(res.VerifySummary)
		if len(sections) > 0 {
			sec = "Unresolved CodeRabbit Verify bugs:\n" + sec
		}
		sections = append(sections, sec)
	}
	if protectedHeld {
		reasons = append(reasons, "review-held files were modified")
		sec := publish.ProtectedSummary(res.ProtectedFiles)
		if len(sections) > 0 {
			sec = "Modified review-held files:\n" + sec
		}
		sections = append(sections, sec)
	}
	switch {
	case bypassed && !verifyHeld && !protectedHeld:
		why = "Blocking CodeRabbit CLI findings were bypassed for manual review, so it waits for its owner"
	case verifyHeld && !bypassed && !protectedHeld:
		why = "CodeRabbit Verify reported unresolved runtime bugs for manual review, so it waits for its owner"
	case protectedHeld && !bypassed && !verifyHeld:
		why = "This change modifies review-held files that require manual review, so it waits for its owner"
	case len(reasons) == 2:
		why = strings.ToUpper(reasons[0][:1]) + reasons[0][1:] + " and " + reasons[1] + ", so it waits for its owner"
	default:
		why = strings.ToUpper(reasons[0][:1]) + reasons[0][1:] + ", " + strings.Join(reasons[1:len(reasons)-1], ", ") + ", and " + reasons[len(reasons)-1] + ", so it waits for its owner"
	}
	return why, strings.Join(sections, "\n\n")
}

// PublishedPR reports any open pull request number and URL already recorded or
// opened on GitHub for the current run of t.
func PublishedPR(ctx context.Context, ac app.Config, t task.Task, cfg repoconfig.Config, dirs Dirs) (int, string, error) {
	if t.Kind != task.KindNew || t.NoPR || t.ID == "" {
		return 0, "", nil
	}
	release, err := lock.Acquire(dirs.locks(), "task-"+t.ID)
	if err != nil {
		return 0, "", err
	}
	defer release()
	owner, repo, err := app.GitHubRepo(cfg.CloneURL)
	if err != nil {
		return 0, "", err
	}
	marker := dirs.record(t.ID)
	p, err := readPublished(marker)
	if err != nil {
		return 0, "", err
	}
	if !p.Issued.Equal(t.Issued) {
		return 0, "", nil
	}
	if err := p.check(t, owner, repo); err != nil {
		return 0, "", fmt.Errorf("%s: %w", marker, err)
	}
	if p.PR > 0 {
		return p.PR, p.URL, nil
	}
	if p.Commit == "" {
		return 0, "", nil
	}
	branch := p.Branch
	if branch == "" {
		branch = publish.BranchFor(t.Ticket.Key)
	}
	client, _, err := app.NewSession(ac).Client(ctx)
	if err != nil {
		return 0, "", err
	}
	opened, found, err := publish.FindPR(ctx, client, owner, repo, branch)
	if err != nil {
		return 0, "", err
	}
	if !found {
		return 0, "", nil
	}
	return opened.Number, opened.URL, nil
}

// open opens a new pull request as a draft: review comes once CodeRabbit
// has had its say, when the resolver makes it ready. A repository that
// can't have drafts gets one ready from the start, with readyBody, which
// says it asks for review at once.
func open(ctx context.Context, client publish.API, pr publish.PR, readyBody string) (publish.Opened, error) {
	return openDraftOrReady(ctx, client, pr, readyBody, true)
}

func openDraftOrReady(ctx context.Context, client publish.API, pr publish.PR, readyBody string, allowReady bool) (publish.Opened, error) {
	opened, err := publish.OpenPR(ctx, client, pr)
	if pr.Draft && allowReady && publish.NoDrafts(err) {
		pr.Body, pr.Draft = readyBody, false
		opened, err = publish.OpenPR(ctx, client, pr)
	}
	return opened, err
}

func pushWithGuards(ctx context.Context, client publish.GraphQL, tok string, author, me publish.Account, change publish.Change, dirs Dirs, repoName string, t task.Task, owner, repo string, unreviewed, bypassed, protectedHeld bool) (publish.Pushed, error) {
	var wasHeld, setHold bool
	var draftedID string
	prPath := ""
	if t.Kind == task.KindResolve {
		prPath = dirs.pr(repoName, t.PR.Number)
		var err error
		wasHeld, err = dirs.held(repoName, t.PR.Number)
		if err != nil {
			return publish.Pushed{}, err
		}
	}
	switch {
	case t.NoPR:
		change.BeforePush = func(held []string) error {
			if len(held) == 0 {
				return nil
			}
			return fmt.Errorf("%s modifies review-held files (%s) and cannot push without a pull request", t.ID, scrubPaths(held))
		}
	case t.Kind == task.KindResolve:
		change.BeforePush = func(held []string) error {
			needsDraft := len(held) > 0 || protectedHeld
			if !unreviewed && !bypassed && !needsDraft {
				return nil
			}
			if err := setUnreviewed(prPath); err != nil {
				return err
			}
			setHold = true
			if needsDraft {
				id, derr := publish.EnsureDraftState(ctx, client, owner, repo, t.PR.Number)
				if derr != nil {
					if !wasHeld {
						_ = clearUnreviewed(prPath)
					}
					setHold = false
					return derr
				}
				draftedID = id
			}
			return nil
		}
	}
	scratch, err := os.MkdirTemp(dirs.Own, "publish-")
	if err != nil {
		return publish.Pushed{}, err
	}
	defer os.RemoveAll(scratch)
	pushed, err := publish.Push(ctx, tok, author, me, change, scratch)
	if err != nil {
		if setHold && !wasHeld && (errors.Is(err, publish.ErrBranchMoved) || errors.Is(err, publish.ErrPushRejected)) {
			_ = clearUnreviewed(prPath)
		}
		if draftedID != "" && t.PR != nil {
			return publish.Pushed{}, fmt.Errorf("pull request #%d was converted to draft before the failed push and remains a draft until retried or restored by the owner: %w", t.PR.Number, err)
		}
		return publish.Pushed{}, err
	}
	return pushed, nil
}

// authorship is whom a commit names as its author, and its message. The
// App's bot authors the agent's commits and the owner commits them, so the
// work is plainly the agent's under the owner's name. With mode "owner", for
// push rules that accept only people's addresses, the owner authors them
// too, and the bot is credited in a Co-authored-by trailer, in the trailer
// block the message ends with.
func authorship(mode string, bot, owner publish.Account, message string) (publish.Account, string) {
	if bot.Login == "" {
		return owner, message
	}
	if mode != "owner" {
		return bot, message
	}
	return owner, strings.TrimRight(message, "\n") + "\nCo-authored-by: " + bot.Login + " <" + bot.Email() + ">\n"
}

// change is the verified patch and where it goes. For a new task the parent
// must be a commit on the base branch, and for a 2-parent resolve merge the
// second parent must match the task's BaseSHA and sit on the base branch, so
// a doctored result can't bring in commits whose changes weren't checked.
func change(ctx context.Context, client githubapp.Client, t task.Task, res task.Result, out, owner, repo string, cfg repoconfig.Config) (publish.Change, error) {
	var patch []byte
	if res.Patch != "" {
		var err error
		patch, err = os.ReadFile(filepath.Join(out, filepath.Base(res.Patch)))
		if err != nil {
			return publish.Change{}, err
		}
	} else if res.MergeParent == "" {
		return publish.Change{}, errors.New("result.json names no patch")
	}
	protectedFn := cfg.Protected
	var heldFn func([]string) []string
	if t.NoPR {
		protectedFn = func(paths []string) []string {
			out := append(slices.Clone(cfg.Protected(paths)), cfg.Held(paths)...)
			slices.Sort(out)
			return slices.Compact(out)
		}
	} else {
		heldFn = cfg.Held
	}
	ch := publish.Change{Owner: owner, Repo: repo, Patch: patch, Protected: protectedFn, Held: heldFn}
	if t.Kind == task.KindResolve {
		if res.BaseSHA != t.PR.HeadSHA {
			return ch, fmt.Errorf("the fix was made on %s, not on the pull request's head %s", res.BaseSHA, t.PR.HeadSHA)
		}
		if t.PR.BaseSHA != "" {
			if res.MergeParent != t.PR.BaseSHA {
				return ch, fmt.Errorf("the merge parent %q is not the task's base %s", res.MergeParent, t.PR.BaseSHA)
			}
			on, err := publish.OnBranch(ctx, client, owner, repo, t.BaseRef, res.MergeParent)
			if err != nil {
				return ch, err
			}
			if !on {
				return ch, fmt.Errorf("the merge parent %s is not on %s", res.MergeParent, t.BaseRef)
			}
			ch.MergeParent = res.MergeParent
		} else if res.MergeParent != "" {
			return ch, fmt.Errorf("unexpected merge parent %q", res.MergeParent)
		}
		ch.Parent, ch.Branch = t.PR.HeadSHA, t.PR.HeadRef
		if ch.MergeParent != "" && t.PR.IsPureSync() {
			ch.Message = publish.SyncMessage(t, t.PR.Number, t.PR.Round, t.BaseRef)
		} else {
			ch.Message = publish.FixMessage(t, t.PR.Number, t.PR.Round)
		}
		ch.AdoptedBranch = !strings.HasPrefix(t.PR.HeadRef, publish.BranchPrefix)
		return ch, nil
	}
	on, err := publish.OnBranch(ctx, client, owner, repo, t.BaseRef, res.BaseSHA)
	if err != nil {
		return ch, err
	}
	if !on {
		return ch, fmt.Errorf("the change was made on %s, which is not on %s", res.BaseSHA, t.BaseRef)
	}
	ch.Parent, ch.Message = res.BaseSHA, publish.CommitMessage(t)
	if t.NoPR {
		ch.Branch = t.ScheduleBranch
		if ch.Branch == "" {
			ch.Branch = publish.BranchFor(t.Ticket.Key)
		}
		ch.NewBranch = t.BaseRef != ch.Branch
	} else {
		ch.Branch, ch.NewBranch = publish.BranchFor(t.Ticket.Key), true
	}
	return ch, nil
}

// answerThreads answers each of a fix round's threads by the agent's
// verdict: a fix with the fixing commit, resolving the thread when a bot
// started it; a mistaken thread with the agent's reason; and one that needs
// a person with its question, after which the pull request goes to the
// owner for those. An unreviewed fix, which no CodeRabbit review covers,
// sends it to the owner too, and held keeps a draft one. Thread and comment
// IDs come from the task, never from the worker's result, and a thread the
// result doesn't answer needs a person. It marks the record answered once
// every step has succeeded.
func answerThreads(ctx context.Context, client githubapp.Client, ac app.Config, owner, repo string, t task.Task, res task.Result, held bool, prPath string, p *Published) {
	failures := len(p.Problems)
	defer func() { p.Answered = len(p.Problems) == failures }()
	outcomes := map[string]task.ThreadOutcome{}
	for _, o := range res.Threads {
		outcomes[o.ID] = o
	}
	replied, resolved := set(p.Replied), set(p.Resolved)
	var needs []publish.Open
	var disps []ReviewDisposition
	for _, th := range t.PR.Threads {
		o, ok := outcomes[th.ID]
		verdict := o.Answer()
		switch {
		case !ok:
			verdict, o.Note = task.VerdictNeedsPerson, "the agent did not answer this thread"
		case verdict == task.VerdictFixed && p.Commit == "":
			verdict, o.Note = task.VerdictNeedsPerson, "the agent said it fixed this thread, but nothing was pushed"
		}
		if verdict == task.VerdictNeedsPerson {
			needs = append(needs, openThread(t, th, o.Note, owner, repo))
		}
		if !replied[th.ID] {
			var body string
			switch verdict {
			case task.VerdictFixed:
				body = publish.FixedReply(p.Commit, o.Note)
			case task.VerdictInvalid:
				body = publish.DeclinedReply(o.Note)
			default:
				body = publish.QuestionReply(o.Note)
			}
			if err := publish.Reply(ctx, client, owner, repo, t.PR.Number, th.CommentID, body); err != nil {
				p.Problems = append(p.Problems, fmt.Sprintf("reply on %s: %v", th.ID, err))
				continue
			}
			p.Replied = append(p.Replied, th.ID)
		}
		if th.ByCodeRabbit {
			disps = append(disps, ReviewDisposition{Key: dispositionKey(t, th), Verdict: verdict})
		}
		if verdict == task.VerdictFixed && th.ByBot && !resolved[th.ID] {
			if err := publish.ResolveThread(ctx, client, th.NodeID); err != nil {
				p.Problems = append(p.Problems, fmt.Sprintf("resolve %s: %v", th.ID, err))
				continue
			}
			p.Resolved = append(p.Resolved, th.ID)
		}
	}
	tallyThreadDispositions(prPath, p, disps)
	checkAnswers, checkNames, checkNeeds := collectCheckAnswers(owner, repo, t, res, p)
	commentAnswers, commentIDs, hasTruncated, commentNeeds := collectCommentAnswers(owner, repo, t, res, p)
	needs = append(needs, checkNeeds...)
	needs = append(needs, commentNeeds...)

	unreviewed := res.Outcome == task.Unreviewed
	bypassed := !unreviewed && res.HasBypassedBlocking()
	protectedHeld := res.HasProtectedFiles()
	needHandoff := len(needs) > 0 || unreviewed || bypassed || protectedHeld

	onlyTruncatedComments := len(commentIDs) == 0 && hasTruncated
	if onlyTruncatedComments {
		p.CommentsAnswered = true
	}
	wantChecks := len(checkAnswers) > 0 && !p.ChecksAnswered
	wantComments := len(commentAnswers) > 0 && !onlyTruncatedComments && !p.CommentsAnswered

	if needHandoff {
		if !p.HandedOff {
			if !reconcilePostedRoundReply(ctx, client, ac, owner, repo, t, commentIDs, checkNames, &wantComments, &wantChecks, p) {
				reconcileRoundRecords(prPath, t, checkNames, commentIDs, p)
				return
			}
			var inclChecks []publish.CheckAnswer
			if wantChecks {
				inclChecks = checkAnswers
			}
			var inclComments []publish.CommentAnswer
			if wantComments {
				inclComments = commentAnswers
			}
			why := roundHandoffWhy(t, res, p, needs, unreviewed, bypassed, protectedHeld)
			body := publish.RoundHandoff(why, t.PR.HeadSHA, p.Commit, inclChecks, inclComments, needs)
			if err := publish.CheckOutgoing(body); err != nil {
				p.Problems = append(p.Problems, "hand off: "+err.Error())
				reconcileRoundRecords(prPath, t, checkNames, commentIDs, p)
				return
			}
			var escErr error
			if protectedHeld && p.Commit != "" {
				escErr = publish.EscalateDraft(ctx, client, owner, repo, t.PR.Number, ac.CapLabel, ac.Owner, body)
			} else {
				escErr = publish.Escalate(ctx, client, owner, repo, t.PR.Number, ac.CapLabel, ac.Owner, body, held || bypassed || protectedHeld)
			}
			if escErr != nil {
				p.Problems = append(p.Problems, "hand off: "+escErr.Error())
			} else {
				p.HandedOff = true
				if len(checkAnswers) > 0 {
					p.ChecksAnswered = true
				}
				if len(commentAnswers) > 0 {
					p.CommentsAnswered = true
				}
			}
		}
		reconcileRoundRecords(prPath, t, checkNames, commentIDs, p)
		return
	}

	if wantChecks || wantComments {
		if !reconcilePostedRoundReply(ctx, client, ac, owner, repo, t, commentIDs, checkNames, &wantComments, &wantChecks, p) {
			reconcileRoundRecords(prPath, t, checkNames, commentIDs, p)
			return
		}
		if wantChecks || wantComments {
			var inclChecks []publish.CheckAnswer
			if wantChecks {
				inclChecks = checkAnswers
			}
			var inclComments []publish.CommentAnswer
			if wantComments {
				inclComments = commentAnswers
			}
			body := publish.RoundReply(t.PR.HeadSHA, p.Commit, inclChecks, inclComments)
			if err := publish.CheckOutgoing(body); err != nil {
				p.Problems = append(p.Problems, "answer the round: "+err.Error())
				reconcileRoundRecords(prPath, t, checkNames, commentIDs, p)
				return
			}
			if err := publish.Comment(ctx, client, owner, repo, t.PR.Number, body); err != nil {
				p.Problems = append(p.Problems, "answer the round: "+err.Error())
			} else {
				if wantChecks {
					p.ChecksAnswered = true
				}
				if wantComments {
					p.CommentsAnswered = true
				}
			}
		}
	}
	reconcileRoundRecords(prPath, t, checkNames, commentIDs, p)
}

func roundHandoffWhy(t task.Task, res task.Result, p *Published, needs []publish.Open, unreviewed, bypassed, protectedHeld bool) string {
	// What the round answered: its threads, its failing checks, its top-level PR comments, or a pure base sync.
	pureSync := len(t.PR.Threads) == 0 && len(t.PR.Checks) == 0 && len(t.PR.Comments) == 0
	every := roundItemsLabel(t.PR)
	var why string
	switch {
	case pureSync && unreviewed:
		why = fmt.Sprintf("The agent pushed %s to sync with %s, but no CodeRabbit review covers that change, so it waits for the owner. The worker says: %s", p.Commit, t.BaseRef, res.Reason)
		if len(res.ProtectedFiles) > 0 {
			why += "\n\nModified review-held files:\n" + publish.ProtectedSummary(res.ProtectedFiles)
		}
	case pureSync && bypassed && protectedHeld:
		why = fmt.Sprintf("The agent pushed %s to sync with %s, bypassed blocking CodeRabbit CLI findings, and modified review-held files for manual review, so it waits for the owner.\n\n%s\n\nModified review-held files:\n%s",
			p.Commit, t.BaseRef, publish.BypassedSummary(res.BypassedFindings), publish.ProtectedSummary(res.ProtectedFiles))
	case pureSync && bypassed:
		why = fmt.Sprintf("The agent pushed %s to sync with %s, and bypassed blocking CodeRabbit CLI findings for manual review, so it waits for the owner.\n\n%s", p.Commit, t.BaseRef, publish.BypassedSummary(res.BypassedFindings))
	case pureSync && protectedHeld:
		why = fmt.Sprintf("The agent pushed %s to sync with %s, and modified review-held files that require manual review, so it waits for the owner.\n\n%s", p.Commit, t.BaseRef, publish.ProtectedSummary(res.ProtectedFiles))
	case unreviewed:
		why = fmt.Sprintf("The agent pushed %s and answered %s, but no CodeRabbit review covers that change, so it waits for the owner.", p.Commit, every)
		if len(needs) > 0 {
			why += fmt.Sprintf(" %d need the owner's decision.", len(needs))
		}
		why += " The worker says: " + res.Reason
		if len(res.ProtectedFiles) > 0 {
			why += "\n\nModified review-held files:\n" + publish.ProtectedSummary(res.ProtectedFiles)
		}
	case bypassed && protectedHeld:
		why = fmt.Sprintf("The agent pushed %s and answered %s, bypassed blocking CodeRabbit CLI findings, and modified review-held files for manual review, so it waits for the owner.", p.Commit, every)
		if len(needs) > 0 {
			why += fmt.Sprintf(" %d also need the owner's decision.", len(needs))
		}
		why += "\n\n" + publish.BypassedSummary(res.BypassedFindings) + "\n\nModified review-held files:\n" + publish.ProtectedSummary(res.ProtectedFiles)
	case bypassed:
		why = fmt.Sprintf("The agent pushed %s and answered %s, and bypassed blocking CodeRabbit CLI findings for manual review, so it waits for the owner.", p.Commit, every)
		if p.Commit == "" {
			why = fmt.Sprintf("The agent answered %s, and bypassed blocking CodeRabbit CLI findings for manual review, so it waits for the owner.", every)
		}
		if len(needs) > 0 {
			why += fmt.Sprintf(" %d also need the owner's decision.", len(needs))
		}
		why += "\n\n" + publish.BypassedSummary(res.BypassedFindings)
	case protectedHeld:
		why = fmt.Sprintf("The agent pushed %s and answered %s, and modified review-held files that require manual review, so it waits for the owner.", p.Commit, every)
		if len(needs) > 0 {
			why += fmt.Sprintf(" %d also need the owner's decision.", len(needs))
		}
		why += "\n\n" + publish.ProtectedSummary(res.ProtectedFiles)
	case p.Commit != "":
		why = fmt.Sprintf("The agent pushed %s and answered %s, and %d need the owner's decision.", p.Commit, every, len(needs))
	default:
		why = fmt.Sprintf("The agent answered %s, and %d need the owner's decision.", every, len(needs))
	}
	return why
}

func reconcileRoundRecords(prPath string, t task.Task, checkNames []string, commentIDs []int64, p *Published) {
	if p.ChecksAnswered && len(checkNames) > 0 {
		if err := setAnswered(prPath, t.PR.HeadSHA, checkNames); err != nil {
			// The comment's markers still say so.
			p.Problems = append(p.Problems, "record the checks answered: "+err.Error())
		}
	}
	if p.CommentsAnswered && len(commentIDs) > 0 {
		if err := setAnsweredComments(prPath, commentIDs, t.PR.SkippedCommentID); err != nil {
			// The comment's markers still say so.
			p.Problems = append(p.Problems, "record the comments answered: "+err.Error())
		}
	}
}

func roundItemsLabel(pr *task.PullRequest) string {
	var parts []string
	if len(pr.Threads) > 0 {
		parts = append(parts, "thread")
	}
	if len(pr.Checks) > 0 {
		parts = append(parts, "failing check")
	}
	if len(pr.Comments) > 0 {
		parts = append(parts, "pull request comment")
	}
	switch len(parts) {
	case 0:
		return "item"
	case 1:
		return "every " + parts[0]
	case 2:
		return "every " + parts[0] + " and " + parts[1]
	default:
		return "every " + strings.Join(parts[:len(parts)-1], ", ") + ", and " + parts[len(parts)-1]
	}
}

// maxUnreviewed bounds the worker's reason a record keeps for a change that
// went up unreviewed.
const maxUnreviewed = 500

// oneLine is s on one line, cut to n characters: the worker's text, which
// the record keeps and the orchestrator reads back.
func oneLine(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		s = string(r[:n])
	}
	return s
}

func set(xs []string) map[string]bool {
	m := map[string]bool{}
	for _, x := range xs {
		m[x] = true
	}
	return m
}

// openThreads lists every one of the task's threads with the agent's note,
// for a handoff of a round that needs a person as a whole.
func openThreads(t task.Task, res task.Result, owner, repo string) []publish.Open {
	notes := map[string]string{}
	for _, o := range append(append(append([]task.ThreadOutcome{}, res.Threads...), res.FailedChecks...), res.PRComments...) {
		notes[o.ID] = o.Note
	}
	var open []publish.Open
	for _, th := range t.PR.Threads {
		note, ok := notes[th.ID]
		if !ok {
			note = "the agent did not answer this thread"
		}
		open = append(open, openThread(t, th, note, owner, repo))
	}
	for _, c := range t.PR.Checks {
		note, ok := notes[c.ID]
		if !ok {
			note = "the agent did not answer this check"
		}
		open = append(open, openCheck(t, c, note, owner, repo))
	}
	for _, c := range t.PR.Comments {
		note, ok := notes[c.ID]
		switch {
		case c.Truncated:
			note = "the comment exceeded the queue size limit and was truncated, so it needs the owner's review"
		case !ok:
			note = "the agent did not answer this comment"
		}
		open = append(open, openComment(t, c, note, owner, repo))
	}
	return open
}

// collectCheckAnswers maps the round's failing checks (using IDs and names
// from the task, never from the result) to answers, check names, and open
// handoff items. A fix nothing was pushed for, or a check the result doesn't
// answer, needs a person.
func collectCheckAnswers(owner, repo string, t task.Task, res task.Result, p *Published) ([]publish.CheckAnswer, []string, []publish.Open) {
	if len(t.PR.Checks) == 0 {
		return nil, nil, nil
	}
	outcomes := map[string]task.ThreadOutcome{}
	for _, o := range res.FailedChecks {
		outcomes[o.ID] = o
	}
	var needs []publish.Open
	var answers []publish.CheckAnswer
	var names []string
	for _, c := range t.PR.Checks {
		o, ok := outcomes[c.ID]
		verdict := o.Answer()
		switch {
		case !ok:
			verdict, o.Note = task.VerdictNeedsPerson, "the agent did not answer this check"
		case verdict == task.VerdictFixed && p.Commit == "":
			verdict, o.Note = task.VerdictNeedsPerson, "the agent said it fixed this check, but nothing was pushed"
		}
		if verdict == task.VerdictNeedsPerson {
			needs = append(needs, openCheck(t, c, o.Note, owner, repo))
		}
		answers, names = append(answers, publish.CheckAnswer{Name: c.Name, Verdict: verdict, Note: o.Note}), append(names, c.Name)
	}
	return answers, names, needs
}

// collectCommentAnswers maps the round's top-level owner pull request comments
// (using IDs from the task, never from the result) to answers, positive
// non-truncated comment IDs, whether any comment was truncated, and open
// handoff items.
func collectCommentAnswers(owner, repo string, t task.Task, res task.Result, p *Published) ([]publish.CommentAnswer, []int64, bool, []publish.Open) {
	if len(t.PR.Comments) == 0 {
		return nil, nil, false, nil
	}
	outcomes := map[string]task.ThreadOutcome{}
	for _, o := range res.PRComments {
		outcomes[o.ID] = o
	}
	var needs []publish.Open
	var answers []publish.CommentAnswer
	var ids []int64
	hasTruncated := false
	for _, c := range t.PR.Comments {
		o, ok := outcomes[c.ID]
		verdict := o.Answer()
		switch {
		case c.Truncated:
			hasTruncated = true
			verdict, o.Note = task.VerdictNeedsPerson, "the comment exceeded the queue size limit and was truncated, so it needs the owner's review"
		case !ok:
			verdict, o.Note = task.VerdictNeedsPerson, "the agent did not answer this comment"
		case verdict == task.VerdictFixed && p.Commit == "":
			verdict, o.Note = task.VerdictNeedsPerson, "the agent said it fixed this comment, but nothing was pushed"
		}
		if verdict == task.VerdictNeedsPerson {
			needs = append(needs, openComment(t, c, o.Note, owner, repo))
		}
		var u string
		if c.CommentID > 0 {
			u = fmt.Sprintf("https://github.com/%s/%s/pull/%d#issuecomment-%d", owner, repo, t.PR.Number, c.CommentID)
			if !c.Truncated {
				ids = append(ids, c.CommentID)
			}
		}
		answers = append(answers, publish.CommentAnswer{CommentID: c.CommentID, URL: u, Verdict: verdict, Note: o.Note, OmitMarker: c.Truncated})
	}
	return answers, ids, hasTruncated, needs
}

func scrubPaths(paths []string) string {
	out := make([]string, len(paths))
	for i, p := range paths {
		out[i] = publish.Scrub(p)
	}
	return strings.Join(out, ", ")
}

func reconcilePostedRoundReply(ctx context.Context, client githubapp.Client, ac app.Config, owner, repo string, t task.Task, commentIDs []int64, checkNames []string, wantComments, wantChecks *bool, p *Published) bool {
	needComments := *wantComments && len(commentIDs) > 0
	needChecks := *wantChecks && len(checkNames) > 0
	if !needComments && !needChecks {
		return true
	}
	pr, err := resolve.Fetch(ctx, client, owner, repo, t.PR.Number, ac.CapLabel)
	if err != nil {
		p.Problems = append(p.Problems, "check answered round replies: "+err.Error())
		return false
	}
	policy := resolve.Policy{
		Owner:         ac.Owner,
		AgentMarker:   publish.AgentMarker,
		CommentMarker: publish.CommentMarker,
		CheckMarker: func(name string) string {
			return publish.CheckMarker(t.PR.HeadSHA, name)
		},
	}
	if needComments && resolve.CommentsAnswered(pr, policy, commentIDs) {
		*wantComments = false
		p.CommentsAnswered = true
	}
	if needChecks && resolve.ChecksAnswered(pr, policy, checkNames) {
		*wantChecks = false
		p.ChecksAnswered = true
	}
	return true
}

func openComment(t task.Task, c task.PRComment, note, owner, repo string) publish.Open {
	url := fmt.Sprintf("https://github.com/%s/%s/pull/%d", owner, repo, t.PR.Number)
	loc := "pull request comment"
	if c.CommentID > 0 {
		url = fmt.Sprintf("%s#issuecomment-%d", url, c.CommentID)
		loc = fmt.Sprintf("comment %d", c.CommentID)
	}
	return publish.Open{URL: url, Location: loc, Note: note}
}

// openCheck is a failing check the agent left to the owner, for a handoff,
// linked to the pull request's checks: the link the CI gives is its own.
func openCheck(t task.Task, c task.Check, note, owner, repo string) publish.Open {
	return publish.Open{URL: fmt.Sprintf("https://github.com/%s/%s/pull/%d/checks", owner, repo, t.PR.Number), Location: "the check " + c.Name, Note: note}
}

// openThread is one thread for a handoff, linked by numbers from the task.
func openThread(t task.Task, th task.Thread, note, owner, repo string) publish.Open {
	return publish.Open{
		URL:      fmt.Sprintf("https://github.com/%s/%s/pull/%d#discussion_r%d", owner, repo, t.PR.Number, th.CommentID),
		Location: location(th), Note: note,
	}
}

func location(th task.Thread) string {
	if th.Line > 0 {
		return fmt.Sprintf("%s:%d", th.Path, th.Line)
	}
	return th.Path
}

// Result reads the result of the task with id from the worker's outputs,
// for what its run used. Like everything there, it is the worker's claim.
func (d Dirs) Result(id string) (task.Result, error) {
	return readResult(d.out(id), task.Task{ID: id})
}

// readResult reads a task's result.json and checks that it belongs to the
// task.
func readResult(out string, t task.Task) (task.Result, error) {
	b, err := os.ReadFile(filepath.Join(out, layout.ResultFile))
	if err != nil {
		return task.Result{}, err
	}
	return parseResult(b, t)
}

// parseResult reads result.json's contents, b, and checks that they belong
// to the task.
func parseResult(b []byte, t task.Task) (task.Result, error) {
	var res task.Result
	if err := json.Unmarshal(b, &res); err != nil {
		return res, fmt.Errorf("parse result.json: %w", err)
	}
	if res.TaskID != t.ID {
		return res, fmt.Errorf("result.json is for task %s, not %s", res.TaskID, t.ID)
	}
	return res, nil
}

// reviewFindings reads the findings of the latest review that ran on the
// change. A final settlement turn that left the working tree unchanged has no
// review of its own, so the last round with a review log holds them.
func reviewFindings(out string, res task.Result) ([]coderabbit.Finding, error) {
	for i := len(res.Rounds) - 1; i >= 0; i-- {
		if res.Rounds[i].Review == nil || res.Rounds[i].Review.Log == "" {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(out, layout.LogsDir, filepath.Base(res.Rounds[i].Review.Log)))
		if err != nil {
			return nil, err
		}
		return coderabbit.Parse(raw).Findings, nil
	}
	return nil, nil
}

// readPublished reads the record at path. One that doesn't parse says
// nothing: what json fills in before the error was never checked.
func readPublished(path string) (Published, error) {
	var p Published
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return p, nil
	}
	if err != nil {
		return p, err
	}
	if err := json.Unmarshal(b, &p); err != nil {
		return Published{}, fmt.Errorf("parse %s: %w", path, err)
	}
	return p, nil
}

// done reports whether every step of publishing t has happened: a handoff
// without a push, or a push followed by an open, labeled pull request that
// is a draft or has asked for review, or, unreviewed, has gone to the owner,
// or every thread of a fix round answered, with or without a push.
func (p Published) done(t task.Task) bool {
	switch {
	case t.Kind == task.KindResolve && p.Answered:
		return true
	case p.Commit == "":
		return p.HandedOff
	case t.NoPR:
		return true
	case t.Kind == task.KindNew && (p.Unreviewed != "" || p.Bypassed != "" || p.Protected != "" || p.VerifyBugs != ""):
		return p.PR != 0 && p.Labeled && p.HandedOff
	case t.Kind == task.KindNew:
		return p.PR != 0 && p.Labeled && (p.Draft || p.ReviewRequested)
	default:
		return p.Answered
	}
}

// saveProblems records p, and turns its problems into the error.
func saveProblems(path string, p Published) error {
	err := writeJSON(path, p)
	if len(p.Problems) > 0 {
		return errors.Join(fmt.Errorf("these steps failed and run again on the next publish: %s", strings.Join(p.Problems, "; ")), err)
	}
	return err
}

// writeJSON writes v through a new temporary file and a rename. The
// temporary file is created fresh, never opened by a known name, so a file
// or link planted where it would go can't redirect the write.
func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), layout.TempFilePattern)
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, werr := f.Write(append(b, '\n'))
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Rename(tmp, path)
	}
	if werr != nil {
		_ = os.Remove(tmp)
	}
	return werr
}

var (
	fullSHA = regexp.MustCompile(`^[0-9a-f]{40}$`)
	prURL   = regexp.MustCompile(`^https://github\.com/([A-Za-z0-9_.-]+)/([A-Za-z0-9_.-]+)/pull/([0-9]+)$`)
)

// check refuses a record that says anything this publisher couldn't have
// written for t: a commit that isn't a full SHA, a branch other than the
// task's, another pull request, a URL elsewhere, or a thread the task
// doesn't have.
func (p Published) check(t task.Task, owner, repo string) error {
	if p.Commit != "" && !fullSHA.MatchString(p.Commit) {
		return fmt.Errorf("the recorded commit %q is not a full SHA", p.Commit)
	}
	branch := publish.BranchFor(t.Ticket.Key)
	if t.Kind == task.KindResolve {
		branch = t.PR.HeadRef
	} else if t.NoPR && t.ScheduleBranch != "" {
		branch = t.ScheduleBranch
	}
	if p.Branch != "" && p.Branch != branch {
		return fmt.Errorf("the recorded branch %q is not %q", p.Branch, branch)
	}
	if p.PR < 0 || (t.Kind == task.KindResolve && p.PR != 0 && p.PR != t.PR.Number) {
		return fmt.Errorf("the recorded pull request #%d is not this task's", p.PR)
	}
	if p.URL != "" {
		m := prURL.FindStringSubmatch(p.URL)
		if m == nil || !strings.EqualFold(m[1], owner) || !strings.EqualFold(m[2], repo) || m[3] != strconv.Itoa(p.PR) {
			return fmt.Errorf("the recorded URL %q is not pull request #%d in %s/%s", p.URL, p.PR, owner, repo)
		}
	}
	if len(p.Replied)+len(p.Resolved) > 0 {
		ids := map[string]bool{}
		if t.PR != nil {
			for _, th := range t.PR.Threads {
				ids[th.ID] = true
			}
		}
		for _, id := range append(append([]string{}, p.Replied...), p.Resolved...) {
			if !ids[id] {
				return fmt.Errorf("the record answered a thread %q the task doesn't have", id)
			}
		}
	}
	return nil
}

// PRState is where a pull request stands on GitHub.
type PRState string

// The states a pull request can be in.
const (
	PROpen   PRState = "open"
	PRMerged PRState = "merged"
	PRClosed PRState = "closed"
)

// State reads whether a pull request is open, merged or closed.
func State(ctx context.Context, ac app.Config, cfg repoconfig.Config, number int) (PRState, error) {
	owner, repo, err := app.GitHubRepo(cfg.CloneURL)
	if err != nil {
		return "", err
	}
	client, _, err := app.NewSession(ac).Client(ctx)
	if err != nil {
		return "", err
	}
	return prState(ctx, client, owner, repo, number)
}

func prState(ctx context.Context, client publish.API, owner, repo string, number int) (PRState, error) {
	var pr struct {
		State  string `json:"state"`
		Merged bool   `json:"merged"`
	}
	if err := client.Do(ctx, "GET", fmt.Sprintf("/repos/%s/%s/pulls/%d", owner, repo, number), nil, &pr); err != nil {
		return "", fmt.Errorf("read %s/%s#%d: %w", owner, repo, number, err)
	}
	switch {
	case pr.Merged:
		return PRMerged, nil
	case pr.State == "closed":
		return PRClosed, nil
	}
	return PROpen, nil
}

// HandOff labels a pull request for a person, assigns it to the owner and
// says why, for a caller that decided to stop, such as after fix rounds that
// keep failing. A draft that holds a change no CodeRabbit review covers
// stays one.
func HandOff(ctx context.Context, ac app.Config, cfg repoconfig.Config, dirs Dirs, number int, why string) error {
	owner, repo, err := app.GitHubRepo(cfg.CloneURL)
	if err != nil {
		return err
	}
	held, err := dirs.held(cfg.Name, number)
	if err != nil {
		return err
	}
	w, _, err := app.NewSession(ac).Client(ctx)
	if err != nil {
		return err
	}
	return publish.Escalate(ctx, w, owner, repo, number, ac.CapLabel, ac.Owner, publish.Handoff(why, nil), held)
}

func dispositionKey(t task.Task, th task.Thread) string {
	id := th.NodeID
	if id == "" {
		id = th.ID
	}
	return fmt.Sprintf("%s:%d", id, t.PR.Round)
}

func tallyThreadDispositions(prPath string, p *Published, items []ReviewDisposition) {
	if len(items) == 0 {
		return
	}
	seen, err := readCountedDispositions(prPath)
	if err != nil {
		p.Problems = append(p.Problems, "read counted dispositions: "+err.Error())
		return
	}
	for _, d := range p.ReviewDispositions {
		seen[d.Key] = true
	}
	for _, item := range items {
		if item.Key == "" || seen[item.Key] {
			continue
		}
		seen[item.Key] = true
		p.ReviewDispositions = append(p.ReviewDispositions, item)
		switch item.Verdict {
		case task.VerdictFixed:
			p.ReviewStats.Accepted++
		case task.VerdictInvalid:
			p.ReviewStats.Rejected++
		default:
			p.ReviewStats.Escalated++
		}
	}
}

func saveResolvePublished(marker, prPath string, p *Published) error {
	writeErr := writeJSON(marker, *p)
	if writeErr == nil && prPath != "" && len(p.ReviewDispositions) > 0 {
		keys := make([]string, 0, len(p.ReviewDispositions))
		for _, d := range p.ReviewDispositions {
			if d.Key != "" {
				keys = append(keys, d.Key)
			}
		}
		if err := recordCountedDispositions(prPath, keys); err != nil {
			p.Problems = append(p.Problems, "record counted dispositions: "+err.Error())
			writeErr = writeJSON(marker, *p)
		}
	}
	if len(p.Problems) > 0 {
		return errors.Join(fmt.Errorf("these steps failed and run again on the next publish: %s", strings.Join(p.Problems, "; ")), writeErr)
	}
	return writeErr
}
