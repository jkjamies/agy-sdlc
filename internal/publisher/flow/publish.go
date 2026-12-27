// Package flow is what the commands do on GitHub, as functions the CLI and
// the orchestrator share: publishing a result, and planning a fix round.
package flow

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/app"
	"github.com/jkjamies/agy-sdlc/internal/platform/coderabbit"
	"github.com/jkjamies/agy-sdlc/internal/platform/githubapp"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/lock"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/platform/uiverify"
	"github.com/jkjamies/agy-sdlc/internal/publisher/publish"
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
	// PRAuthor, when non-nil, optionally drafts a crisp PR title, summary, and
	// filled repo PR template body on KindNew pull requests. Errors or invalid
	// outputs fail open gracefully to deterministic publish.Title / publish.Body.
	PRAuthor func(ctx context.Context, req publish.AuthorRequest) (publish.AuthoredPR, error)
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
	// Draft says the new pull request opened as a draft. Human reviewers are
	// requested later by Step 2 once CodeRabbit review and checks settle on
	// Ready; ReviewRequested is retained for legacy published records.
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
	// UIUnverified summarizes why local UI verification ended unverifiable in
	// gate mode: then the pull request goes to the owner, and a draft stays one
	// until the owner verifies it in preview/staging and makes it ready.
	UIUnverified string   `json:"ui_unverified,omitempty"`
	Problems     []string `json:"problems,omitempty"` // what failed in the last attempt
	// Issued names the run this publishes, by when its task was issued.
	Issued             time.Time           `json:"issued,omitzero"`
	ReviewStats        task.ReviewStats    `json:"review_stats,omitzero"`
	ReviewDispositions []ReviewDisposition `json:"review_dispositions,omitempty"`
}

type publishRun struct {
	ac     app.Config
	cfg    repoconfig.Config
	dirs   Dirs
	t      task.Task
	owner  string
	repo   string
	out    string
	marker string
	sess   app.Session
	client githubapp.Client
	tok    string
}

type publishHolds struct {
	unreviewed    bool
	bypassed      bool
	protectedHeld bool
	uiUnverified  bool
	answerOnly    bool
}

type newPRText struct {
	title     string
	body      string
	readyBody string
	findings  []coderabbit.Finding
	authored  *publish.AuthoredPR
}

func (r *publishRun) prPath(number int) string {
	return r.dirs.prPath(r.cfg.Name, number, r.ac.Web, r.owner, r.repo)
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
	owner, repo, err := app.GitHubRepoFor(cfg.FullName, cfg.CloneURL, ac.Web)
	if err != nil {
		return Published{}, err
	}
	if t.Kind == task.KindResolve && t.PR != nil && t.PR.Number > 0 {
		releasePR, err := lock.AcquireWait(ctx, dirs.locks(), fmt.Sprintf("pr-%s-%d", cfg.Name, t.PR.Number))
		if err != nil {
			return Published{}, err
		}
		defer releasePR()
		if err := checkPRAccount(dirs.prPath(cfg.Name, t.PR.Number, ac.Web, owner, repo), ac.AccountID); err != nil {
			return Published{}, err
		}
	}
	release, err := lock.Acquire(dirs.locks(), "task-"+t.ID)
	if err != nil {
		return Published{}, err
	}
	defer release()
	out := dirs.out(t.ID)
	marker := dirs.record(t.ID)
	p, err := loadPublishRecord(marker, t, owner, repo, ac.Web)
	if err != nil {
		return p, err
	}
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
		if err := ensureResolvePROpen(ctx, client, owner, repo, t); err != nil {
			return p, err
		}
	}
	r := &publishRun{
		ac: ac, cfg: cfg, dirs: dirs, t: t,
		owner: owner, repo: repo, out: out, marker: marker,
		sess: s, client: client, tok: tok,
	}
	switch {
	case t.Kind == task.KindResolve && res.Outcome == task.NeedsHuman:
		return r.publishNeedsHuman(ctx, res, p)
	case !res.Outcome.Publishable():
		return p, fmt.Errorf("%s is %s, not ready for a pull request: %s", t.ID, res.Outcome, res.Reason)
	}
	res.ReviewSkippedReason = normalizeReviewSkippedReason(t, res.ReviewSkippedReason)
	holds, err := preparePublishHolds(t, cfg, &res, &p)
	if err != nil {
		return p, err
	}
	prText, err := prepareNewPRText(ac, cfg, t, res, out, holds.unreviewed, holds.uiUnverified)
	if err != nil {
		return p, err
	}
	if p.Commit == "" && !holds.answerOnly {
		if err := r.pushChange(ctx, &res, &holds, &prText, &p); err != nil {
			return p, err
		}
	}
	if t.NoPR {
		return p, saveProblems(marker, p)
	}
	if t.Kind == task.KindNew {
		return r.publishNewPR(ctx, res, holds, prText, p)
	}
	return r.publishResolve(ctx, res, holds, p)
}

func loadPublishRecord(marker string, t task.Task, owner, repo, web string) (Published, error) {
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
	if err := p.check(t, owner, repo, web); err != nil {
		return Published{}, fmt.Errorf("%s: %w", marker, err)
	}
	if len(p.Problems) == 0 && p.done(t) {
		return p, fmt.Errorf("%w: %s; see %s", ErrAlreadyPublished, t.ID, marker)
	}
	p.Issued, p.Problems = t.Issued, nil
	return p, nil
}

func ensureResolvePROpen(ctx context.Context, client githubapp.Client, owner, repo string, t task.Task) error {
	if t.PR == nil || t.PR.Number <= 0 {
		return fmt.Errorf("%s has no pull request", t.ID)
	}
	st, err := prState(ctx, client, owner, repo, t.PR.Number)
	if err != nil {
		return err
	}
	if st != PROpen {
		return fmt.Errorf("%w: %s/%s#%d is %s", ErrPRNotOpen, owner, repo, t.PR.Number, st)
	}
	return nil
}

func (r *publishRun) publishNeedsHuman(ctx context.Context, res task.Result, p Published) (Published, error) {
	p.PR = r.t.PR.Number
	prPath := r.prPath(p.PR)
	if !p.HandedOff {
		held, err := heldAt(prPath)
		if err != nil {
			return p, err
		}
		handoff := publish.Handoff(res.Reason, openThreads(r.t, res, r.owner, r.repo))
		if err := publish.Escalate(ctx, r.client, r.owner, r.repo, r.t.PR.Number, r.ac.CapLabel, r.ac.Owner, handoff, held); err != nil {
			p.Problems = append(p.Problems, "hand off: "+err.Error())
		} else {
			p.HandedOff = true
		}
	}
	if p.HandedOff {
		var commentIDs []int64
		for _, c := range r.t.PR.Comments {
			if c.CommentID > 0 && !c.Truncated {
				commentIDs = append(commentIDs, c.CommentID)
			}
		}
		if len(commentIDs) > 0 && !p.CommentsAnswered {
			if err := setAnsweredComments(prPath, commentIDs, r.t.PR.SkippedCommentID); err != nil {
				p.Problems = append(p.Problems, "record the comments answered: "+err.Error())
			} else {
				p.CommentsAnswered = true
			}
		}
		var disps []ReviewDisposition
		for _, th := range r.t.PR.Threads {
			if th.ByCodeRabbit {
				disps = append(disps, ReviewDisposition{
					Key:     dispositionKey(r.t, th),
					Verdict: task.VerdictNeedsPerson,
				})
			}
		}
		tallyThreadDispositions(prPath, &p, disps)
	}
	return p, saveResolvePublished(r.marker, prPath, &p)
}

func preparePublishHolds(t task.Task, cfg repoconfig.Config, res *task.Result, p *Published) (publishHolds, error) {
	if res.MergeParent != "" && (t.Kind != task.KindResolve || t.PR.BaseSHA == "") {
		return publishHolds{}, fmt.Errorf("%s names unexpected merge parent %q", t.ID, res.MergeParent)
	}
	if t.Kind == task.KindResolve && t.PR.BaseSHA != "" && res.MergeParent != t.PR.BaseSHA {
		return publishHolds{}, fmt.Errorf("%s merged %q, not the task's base %s", t.ID, res.MergeParent, t.PR.BaseSHA)
	}
	unreviewed := res.Outcome == task.Unreviewed
	if unreviewed && res.Patch == "" && res.MergeParent == "" {
		// An unreviewed change always has its patch. Refused here, before
		// anything is recorded, held or posted for it.
		return publishHolds{}, fmt.Errorf("%s is unreviewed, but its result names no patch, which an unreviewed change always has", t.ID)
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
		return publishHolds{}, fmt.Errorf("%s modifies review-held files (%s) and cannot push without a pull request", t.ID, scrubPaths(res.ProtectedFiles))
	}
	bypassed := !unreviewed && res.HasBypassedBlocking()
	if t.NoPR && bypassed {
		return publishHolds{}, fmt.Errorf("%s has bypassed blocking CodeRabbit findings and cannot push without a pull request", t.ID)
	}
	if bypassed {
		p.Bypassed = oneLine(publish.BypassedSummary(res.BypassedFindings), maxUnreviewed)
	}
	protectedHeld := len(res.ProtectedFiles) > 0
	if protectedHeld {
		p.Protected = oneLine(publish.ProtectedSummary(res.ProtectedFiles), maxUnreviewed)
	}
	uiGate := cfg.UIVerify != nil && cfg.UIVerify.Enabled() && cfg.UIVerify.EffectiveMode(uiverify.ModeGate) == uiverify.ModeGate
	uiUnverified := p.UIUnverified != ""
	if uiGate && res.UIVerification != nil {
		switch res.UIVerification.Status {
		case uiverify.StatusPassed:
		case uiverify.StatusPassedWithDeviation:
			if cfg.UIVerify.StrictDeviations {
				return publishHolds{}, fmt.Errorf("%s passed UI verification with deviations while strict_deviations is enabled and cannot be published", t.ID)
			}
		case uiverify.StatusFailed:
			return publishHolds{}, fmt.Errorf("%s failed UI verification and cannot be published", t.ID)
		case uiverify.StatusUnverifiable:
			uiUnverified = true
			summary := strings.TrimSpace(res.UIVerification.Summary)
			if summary == "" {
				summary = "local UI verification could not complete"
			}
			p.UIUnverified = oneLine(publish.Scrub(summary), maxUnreviewed)
		default:
			return publishHolds{}, fmt.Errorf("%s has unknown UI verification status %q and cannot be published", t.ID, res.UIVerification.Status)
		}
	}
	if t.NoPR && uiUnverified {
		return publishHolds{}, fmt.Errorf("%s has unverifiable UI verification and cannot push without a pull request", t.ID)
	}
	return publishHolds{unreviewed: unreviewed, bypassed: bypassed, protectedHeld: protectedHeld, uiUnverified: uiUnverified, answerOnly: answerOnly}, nil
}

func normalizeReviewSkippedReason(t task.Task, reason string) string {
	switch reason {
	case task.ReviewSkippedLowRisk:
		if t.Kind == task.KindNew && !t.NoPR && t.Risk == task.RiskLow {
			return reason
		}
	case task.ReviewSkippedResolve:
		if t.Kind == task.KindResolve {
			return reason
		}
	}
	return ""
}

func prepareNewPRText(ac app.Config, cfg repoconfig.Config, t task.Task, res task.Result, out string, unreviewed, uiUnverified bool) (newPRText, error) {
	var txt newPRText
	if t.Kind == task.KindNew && !t.NoPR {
		res.ReviewSkippedReason = normalizeReviewSkippedReason(t, res.ReviewSkippedReason)
		if !unreviewed && res.ReviewSkippedReason == "" {
			var err error
			if txt.findings, err = reviewFindings(out, res); err != nil {
				return txt, fmt.Errorf("read the review's findings: %w", err)
			}
		}
		txt.title = publish.Title(t)
		txt.body = publish.BodyWithOptions(t, res, publish.BodyOptions{
			NonBlocking:  txt.findings,
			Blocking:     cfg.BlockingSeverities,
			MaxRounds:    ac.MaxRounds,
			Draft:        true,
			UIUnverified: uiUnverified,
		})
		txt.readyBody = publish.BodyWithOptions(t, res, publish.BodyOptions{
			NonBlocking:  txt.findings,
			Blocking:     cfg.BlockingSeverities,
			MaxRounds:    ac.MaxRounds,
			Draft:        false,
			UIUnverified: uiUnverified,
		})
	}
	// Checked on every attempt, since a resumed one opens the pull request too.
	if err := publish.CheckOutgoing(txt.title, txt.body, txt.readyBody); err != nil {
		return txt, err
	}
	return txt, nil
}

func (r *publishRun) pushChange(ctx context.Context, res *task.Result, holds *publishHolds, txt *newPRText, p *Published) error {
	ch, err := changeForWeb(ctx, r.client, r.t, *res, r.out, r.owner, r.repo, r.ac.Web, r.cfg)
	if err != nil {
		return err
	}
	if err := publish.CheckOutgoing(ch.Message); err != nil {
		return err
	}
	bot, err := r.sess.Bot(ctx, r.client)
	if err != nil {
		return err
	}
	me, err := r.sess.Me()
	if err != nil {
		return err
	}
	var author publish.Account
	author, ch.Message = authorship(r.sess.CommitAuthor(), bot, me, ch.Message)
	var templates []publish.PRTemplate
	var diffStat string
	var onBaseClone func(repoDir, baseSHA string)
	_, authorEnabled := r.cfg.EffectivePRAuthorModel()
	if r.t.Kind == task.KindNew && !r.t.NoPR && r.dirs.PRAuthor != nil && authorEnabled {
		onBaseClone = func(repoDir, baseSHA string) {
			templates = discoverPRTemplatesAtBase(ctx, repoDir, baseSHA)
			diffStat = collectDiffStat(ctx, repoDir, baseSHA)
		}
	}
	pushed, err := pushWithGuards(ctx, r.client, r.tok, author, me, ch, r.dirs, r.ac.Web, r.cfg.Name, r.t, r.owner, r.repo, holds.unreviewed, holds.bypassed, holds.protectedHeld, holds.uiUnverified, onBaseClone)
	if err != nil {
		return err
	}
	p.Branch, p.Commit, p.Files, p.HeldFiles, p.CleanMerge = ch.Branch, pushed.SHA, pushed.Files, pushed.Held, pushed.CleanMerge
	addedHeld := false
	for _, f := range pushed.Held {
		if !slices.Contains(res.ProtectedFiles, f) {
			res.ProtectedFiles = append(res.ProtectedFiles, f)
			addedHeld = true
		}
	}
	slices.Sort(res.ProtectedFiles)
	if len(res.ProtectedFiles) > 0 {
		holds.protectedHeld = true
		p.Protected = oneLine(publish.ProtectedSummary(res.ProtectedFiles), maxUnreviewed)
	}
	// Record the push before anything else can fail. The record isn't
	// done until the steps after it are, so a crash from here on is
	// resumed by the next publish.
	if err := writeJSON(r.marker, *p); err != nil {
		return fmt.Errorf("pushed %s to %s, but recording it failed: %w", p.Commit, p.Branch, err)
	}
	if r.applyPRAuthoring(ctx, *res, txt, holds.uiUnverified, pushed.Files, templates, diffStat) {
		return nil
	}
	if addedHeld && r.t.Kind == task.KindNew && !r.t.NoPR {
		txt.body = publish.BodyWithOptions(r.t, *res, publish.BodyOptions{
			NonBlocking:  txt.findings,
			Blocking:     r.cfg.BlockingSeverities,
			MaxRounds:    r.ac.MaxRounds,
			Draft:        true,
			UIUnverified: holds.uiUnverified,
			Authored:     txt.authored,
		})
		txt.readyBody = publish.BodyWithOptions(r.t, *res, publish.BodyOptions{
			NonBlocking:  txt.findings,
			Blocking:     r.cfg.BlockingSeverities,
			MaxRounds:    r.ac.MaxRounds,
			Draft:        false,
			UIUnverified: holds.uiUnverified,
			Authored:     txt.authored,
		})
		if err := publish.CheckOutgoing(txt.body, txt.readyBody); err != nil {
			return err
		}
	}
	return nil
}

func (r *publishRun) applyPRAuthoring(ctx context.Context, res task.Result, txt *newPRText, uiUnverified bool, files []string, templates []publish.PRTemplate, diffStat string) bool {
	authorModel, authorEnabled := r.cfg.EffectivePRAuthorModel()
	if r.t.Kind != task.KindNew || r.t.NoPR || r.dirs.PRAuthor == nil || !authorEnabled {
		return false
	}
	var tplPtr *publish.PRTemplate
	if tpl, ok := publish.SelectPRTemplate(templates, r.t.TriageKind, r.cfg.PRTemplate); ok {
		tplPtr = &tpl
	}
	req := publish.AuthorRequest{
		Model:        authorModel,
		TicketKey:    r.t.Ticket.Key,
		TicketSource: r.t.Ticket.Source,
		TicketTitle:  r.t.Ticket.Title,
		TriageKind:   r.t.TriageKind,
		AgentSummary: res.AgentSummary,
		FilesChanged: files,
		DiffStat:     diffStat,
		Template:     tplPtr,
	}
	authored, aerr := r.dirs.PRAuthor(ctx, req)
	if aerr != nil {
		return false
	}
	if publish.CheckOutgoing(authored.Title, authored.Summary, authored.TemplateBody) != nil {
		return false
	}
	clean := publish.SanitizeAuthoredPR(authored)
	candTitle := publish.TitleWithOverride(r.t, clean.Title)
	candBody := publish.BodyWithOptions(r.t, res, publish.BodyOptions{
		NonBlocking:  txt.findings,
		Blocking:     r.cfg.BlockingSeverities,
		MaxRounds:    r.ac.MaxRounds,
		Draft:        true,
		UIUnverified: uiUnverified,
		Authored:     &clean,
	})
	candReady := publish.BodyWithOptions(r.t, res, publish.BodyOptions{
		NonBlocking:  txt.findings,
		Blocking:     r.cfg.BlockingSeverities,
		MaxRounds:    r.ac.MaxRounds,
		Draft:        false,
		UIUnverified: uiUnverified,
		Authored:     &clean,
	})
	if publish.CheckOutgoing(candTitle, candBody, candReady) != nil {
		return false
	}
	txt.title, txt.body, txt.readyBody = candTitle, candBody, candReady
	txt.authored = &clean
	return true
}

func (r *publishRun) publishNewPR(ctx context.Context, res task.Result, holds publishHolds, txt newPRText, p Published) (Published, error) {
	if p.PR == 0 {
		opened, err := r.openOrAdoptPR(ctx, holds, txt, p.Branch)
		if err != nil {
			p.Problems = append(p.Problems, err.Error())
			return p, saveProblems(r.marker, p)
		}
		p.PR, p.URL, p.Draft = opened.Number, opened.URL, opened.Draft
		if err := writeJSON(r.marker, p); err != nil {
			return p, fmt.Errorf("opened %s, but recording it failed: %w", p.URL, err)
		}
	}
	origin := normalizeWebOrigin(r.ac.Web)
	fullName := prFullName(r.owner, r.repo)
	if r.t.Risk != "" || r.ac.AccountID != "" || origin != "" || fullName != "" {
		releasePR, err := lock.AcquireWait(ctx, r.dirs.locks(), fmt.Sprintf("pr-%s-%d", r.cfg.Name, p.PR))
		if err != nil {
			p.Problems = append(p.Problems, "lock pull request for metadata: "+err.Error())
			return p, saveProblems(r.marker, p)
		}
		err = setPRMetaFor(r.prPath(p.PR), r.t.Risk, r.ac.AccountID, origin, fullName)
		releasePR()
		if err != nil {
			p.Problems = append(p.Problems, "record pull request metadata: "+err.Error())
			return p, saveProblems(r.marker, p)
		}
	}
	if !p.Labeled {
		if err := publish.AddLabel(ctx, r.client, r.owner, r.repo, p.PR, publish.AgentLabel); err != nil {
			p.Problems = append(p.Problems, err.Error())
			return p, saveProblems(r.marker, p)
		}
		p.Labeled = true
	}
	if (holds.unreviewed || holds.bypassed || holds.protectedHeld || holds.uiUnverified) && !p.HandedOff {
		if err := r.escalateNewPRHold(ctx, res, holds, &p); err != nil {
			return p, err
		}
	}
	return p, saveProblems(r.marker, p)
}

func (r *publishRun) openOrAdoptPR(ctx context.Context, holds publishHolds, txt newPRText, branch string) (publish.Opened, error) {
	// A crash after opening the pull request but before recording it
	// leaves it open: adopt it rather than fail to open a second one.
	opened, found, err := publish.FindPR(ctx, r.client, r.owner, r.repo, branch)
	if err != nil {
		return publish.Opened{}, err
	}
	if !found {
		pr := publish.PR{Owner: r.owner, Repo: r.repo, Head: branch, Base: r.t.BaseRef, Title: txt.title, Body: txt.body, Draft: true}
		return openDraftOrReady(ctx, r.client, pr, txt.readyBody, !holds.protectedHeld)
	}
	if holds.protectedHeld && !opened.Draft {
		if _, err := publish.EnsureDraftState(ctx, r.client, r.owner, r.repo, opened.Number); err != nil {
			return publish.Opened{}, err
		}
		opened.Draft = true
	}
	return opened, nil
}

func (r *publishRun) escalateNewPRHold(ctx context.Context, res task.Result, holds publishHolds, p *Published) error {
	// No review covers it, or it holds bypassed/protected/unverified-UI changes,
	// so it goes to the owner, and asks no one else. The hold is recorded first,
	// in the publisher's own state: it keeps the draft from going ready, which
	// only the owner does now.
	if err := setUnreviewed(r.prPath(p.PR)); err != nil {
		return err
	}
	var handoff string
	if holds.unreviewed {
		why := "No CodeRabbit review covers this change, so it waits for its owner"
		if p.Draft {
			why += ", and stays a draft until they make it ready"
		}
		detail := why + ". The worker says: " + res.Reason
		if len(res.ProtectedFiles) > 0 {
			detail += "\n\nModified review-held files:\n" + publish.ProtectedSummary(res.ProtectedFiles)
		}
		if holds.uiUnverified && p.UIUnverified != "" {
			detail += "\n\nLocal UI verification was unverifiable:\n" + p.UIUnverified
		}
		handoff = publish.Handoff(detail, nil)
	} else {
		why, details := newPRHoldMessage(res, p.UIUnverified, holds.bypassed, holds.protectedHeld, holds.uiUnverified)
		if p.Draft || holds.protectedHeld {
			why += ", and stays a draft until they review it and make it ready"
		}
		handoff = publish.Handoff(why+":\n\n"+details, nil)
	}
	var escErr error
	if holds.protectedHeld {
		escErr = publish.EscalateDraft(ctx, r.client, r.owner, r.repo, p.PR, r.ac.CapLabel, r.ac.Owner, handoff)
	} else {
		escErr = publish.Escalate(ctx, r.client, r.owner, r.repo, p.PR, r.ac.CapLabel, r.ac.Owner, handoff, true)
	}
	if escErr != nil {
		p.Problems = append(p.Problems, "hand off: "+escErr.Error())
		return saveProblems(r.marker, *p)
	}
	if holds.protectedHeld {
		p.Draft = true
	}
	p.HandedOff = true
	return nil
}

func (r *publishRun) publishResolve(ctx context.Context, res task.Result, holds publishHolds, p Published) (Published, error) {
	p.PR = r.t.PR.Number
	prPath := r.prPath(p.PR)
	if (holds.unreviewed || holds.bypassed || holds.protectedHeld || holds.uiUnverified) && !holds.answerOnly {
		if err := setUnreviewed(prPath); err != nil {
			return p, err
		}
	}
	if res.MergeParent != "" && p.Commit != "" {
		if err := finishSyncRecord(prPath, r.t, res, p.Commit, p.CleanMerge); err != nil {
			p.Problems = append(p.Problems, "record base sync: "+err.Error())
			return p, saveProblems(r.marker, p)
		}
	} else if p.Commit != "" {
		if err := finishRoundRecord(prPath, r.t.PR.Round); err != nil {
			p.Problems = append(p.Problems, "record round: "+err.Error())
			return p, saveProblems(r.marker, p)
		}
	}
	held, err := heldAt(prPath)
	if err != nil {
		return p, err
	}
	answerThreads(ctx, r.client, r.ac, r.owner, r.repo, r.t, res, held, prPath, &p)
	if holds.answerOnly && p.Answered {
		if err := finishRoundRecord(prPath, r.t.PR.Round); err != nil {
			p.Answered = false
			p.Problems = append(p.Problems, "record round: "+err.Error())
			return p, saveResolvePublished(r.marker, prPath, &p)
		}
	}
	return p, saveResolvePublished(r.marker, prPath, &p)
}

func newPRHoldMessage(res task.Result, uiSummary string, bypassed, protectedHeld, uiUnverified bool) (why, details string) {
	var reasons []string
	var sections []string
	if bypassed {
		reasons = append(reasons, "blocking CodeRabbit CLI findings were bypassed")
		sections = append(sections, publish.BypassedSummary(res.BypassedFindings))
	}
	if protectedHeld {
		reasons = append(reasons, "review-held files were modified")
		prefix := ""
		if len(sections) > 0 {
			prefix = "Modified review-held files:\n"
		}
		sections = append(sections, prefix+publish.ProtectedSummary(res.ProtectedFiles))
	}
	if uiUnverified {
		reasons = append(reasons, "local UI verification was unverifiable")
		summary := uiSummary
		if summary == "" {
			summary = "local UI verification could not complete"
		}
		prefix := ""
		if len(sections) > 0 {
			prefix = "Local UI verification unverifiable:\n"
		}
		sections = append(sections, prefix+summary)
	}
	switch len(reasons) {
	case 0:
		why = "This change requires manual review, so it waits for its owner"
	case 1:
		r := reasons[0]
		why = strings.ToUpper(r[:1]) + r[1:] + ", so it waits for its owner"
	case 2:
		r := reasons[0]
		why = strings.ToUpper(r[:1]) + r[1:] + " and " + reasons[1] + ", so it waits for its owner"
	default:
		r := reasons[0]
		why = strings.ToUpper(r[:1]) + r[1:] + ", " + strings.Join(reasons[1:len(reasons)-1], ", ") + ", and " + reasons[len(reasons)-1] + ", so it waits for its owner"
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
	owner, repo, err := app.GitHubRepoFor(cfg.FullName, cfg.CloneURL, ac.Web)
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
	if err := p.check(t, owner, repo, ac.Web); err != nil {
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
	owner, repo, err := app.GitHubRepoFor(cfg.FullName, cfg.CloneURL, ac.Web)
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
	owner, repo, err := app.GitHubRepoFor(cfg.FullName, cfg.CloneURL, ac.Web)
	if err != nil {
		return err
	}
	held, err := dirs.heldFor(cfg.Name, number, ac.Web, owner, repo)
	if err != nil {
		return err
	}
	w, _, err := app.NewSession(ac).Client(ctx)
	if err != nil {
		return err
	}
	return publish.Escalate(ctx, w, owner, repo, number, ac.CapLabel, ac.Owner, publish.Handoff(why, nil), held)
}
