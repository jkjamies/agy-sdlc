package flow

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/app"
	"github.com/jkjamies/agy-sdlc/internal/platform/githubapp"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/lock"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/publisher/publish"
	"github.com/jkjamies/agy-sdlc/internal/publisher/resolve"
)

type roundRunner struct {
	ac      app.Config
	cfg     repoconfig.Config
	dirs    Dirs
	locks   string
	owner   string
	repo    string
	number  int
	recPath string
	sess    app.Session
	reader  resolve.GraphQL
	now     time.Time
}

// writer takes the login's token afresh, renewed if it's due.
func (rr *roundRunner) writer(ctx context.Context) (githubapp.Client, error) {
	c, _, err := rr.sess.Client(ctx)
	return c, err
}

func (rr *roundRunner) complete(p Plan) (Plan, error) {
	if err := recordObservedPRTelemetry(rr.recPath, p.ReviewTelemetry); err != nil {
		return p, err
	}
	return p, nil
}

func (rr *roundRunner) handOff(ctx context.Context, p Plan, why string, held bool) (Plan, error) {
	// Recorded first: the label it adds stops the resolver deciding
	// again, so a handoff cut short is finished from the record.
	if err := setHandoff(rr.recPath, why); err != nil {
		return p, err
	}
	w, err := rr.writer(ctx)
	if err != nil {
		return p, acting(err)
	}
	if err := publish.Escalate(ctx, w, rr.owner, rr.repo, rr.number, rr.ac.CapLabel, rr.ac.Owner, publish.Handoff(why, nil), held); err != nil {
		return p, acting(err)
	}
	if err := setHandoff(rr.recPath, ""); err != nil {
		return p, err
	}
	p.HandedOff, p.Reason = true, why
	return rr.complete(p)
}

func (rr *roundRunner) reconcilePendingHandoff(ctx context.Context, p Plan, pr resolve.PR, policy resolve.Policy, held bool) (Plan, bool, error) {
	pending, err := pendingHandoff(rr.recPath)
	if err != nil {
		return p, false, err
	}
	if pending == "" {
		return p, false, nil
	}
	if resolve.Unfinished(pr, policy) {
		p.HumanReview = resolve.EvaluateHumanReview(pr, policy, resolve.Decision{Cap: true})
		p, err = rr.handOff(ctx, p, pending, held)
		return p, true, err
	}
	// It finished but for its record, or no longer applies: the label
	// never went on or came off, the owner reviewed since, or the pull
	// request closed. Decide afresh.
	if err := setHandoff(rr.recPath, ""); err != nil {
		return p, false, err
	}
	return p, false, nil
}

func (rr *roundRunner) executeDecision(ctx context.Context, p Plan, pr resolve.PR, rec prRecord, policy resolve.Policy, d resolve.Decision, opts RoundOptions) (Plan, error) {
	if d.Unlabel && !d.Act && !d.Cap {
		if err := rr.unlabelPR(ctx, &p); err != nil {
			return p, err
		}
	}
	switch {
	case d.Ask || d.AskVerify:
		return rr.postCodeRabbitAsks(ctx, p, pr, d)
	case d.MarkReady:
		return rr.markPRReady(ctx, p, pr, d)
	case d.HandOffReview:
		return rr.promotePRReview(ctx, p, pr, d)
	case d.Cap:
		return rr.handOff(ctx, p, capHandoffWhy(d, rr.owner, rr.repo, rr.number), rec.Unreviewed)
	case d.Act:
		return rr.planResolveTask(ctx, p, pr, rec, policy, d, opts)
	default:
		return rr.complete(p)
	}
}

func (rr *roundRunner) unlabelPR(ctx context.Context, p *Plan) error {
	w, err := rr.writer(ctx)
	if err != nil {
		return acting(err)
	}
	if err := publish.Unlabel(ctx, w, rr.owner, rr.repo, rr.number, rr.ac.CapLabel); err != nil {
		return acting(fmt.Errorf("take the %s label off: %w", rr.ac.CapLabel, err))
	}
	p.Unlabeled = true
	return nil
}

func (rr *roundRunner) postCodeRabbitAsks(ctx context.Context, p Plan, pr resolve.PR, d resolve.Decision) (Plan, error) {
	if d.Ask {
		if err := rr.postCodeRabbitAsk(ctx, &p, publish.AskCodeRabbit(pr.HeadSHA), setAsked); err != nil {
			return p, err
		}
	}
	if d.AskVerify {
		if err := rr.postCodeRabbitAsk(ctx, &p, publish.AskCodeRabbitVerify(pr.HeadSHA), setVerifyAsked); err != nil {
			return p, err
		}
	}
	return rr.complete(p)
}

func (rr *roundRunner) postCodeRabbitAsk(ctx context.Context, p *Plan, body string, save func(string, time.Time) error) error {
	if err := publish.CheckOutgoing(body); err != nil {
		return err
	}
	w, err := rr.writer(ctx)
	if err != nil {
		return acting(err)
	}
	if err := publish.Comment(ctx, w, rr.owner, rr.repo, rr.number, body); err != nil {
		return acting(err)
	}
	p.Asked = true
	return save(rr.recPath, rr.now)
}

func (rr *roundRunner) markPRReady(ctx context.Context, p Plan, pr resolve.PR, d resolve.Decision) (Plan, error) {
	w, err := rr.writer(ctx)
	if err != nil {
		return p, acting(err)
	}
	// Recorded first: if MarkReady succeeds on GitHub before a local
	// error or crash, the next pass still sees the Ready transition time
	// rather than losing the Ready-phase grace window; if MarkReady fails
	// and the pull request stays a draft, the next retry overwrites it.
	if err := setReadyAt(rr.recPath, rr.now); err != nil {
		return p, err
	}
	if err := publish.MarkReady(ctx, w, pr.ID); err != nil {
		return p, acting(err)
	}
	p.MarkedReady, p.Reason = true, d.Reason
	return rr.complete(p)
}

func (rr *roundRunner) promotePRReview(ctx context.Context, p Plan, pr resolve.PR, d resolve.Decision) (Plan, error) {
	w, err := rr.writer(ctx)
	if err != nil {
		return p, acting(err)
	}
	if err := handOffReview(ctx, w, rr.owner, rr.repo, pr, rr.cfg.ReviewersBut(rr.ac.Owner), d); err != nil {
		return p, acting(err)
	}
	p.Promoted, p.Reason = true, "ready for review: "+d.Reason
	if err := setReadyHandedOff(rr.recPath); err != nil {
		return p, err
	}
	return rr.complete(p)
}

func (rr *roundRunner) planResolveTask(ctx context.Context, p Plan, pr resolve.PR, rec prRecord, policy resolve.Policy, d resolve.Decision, opts RoundOptions) (Plan, error) {
	full := rr.cfg.WithDefaults()
	if err := full.Validate(); err != nil {
		return p, fmt.Errorf("repo config %s: %w", rr.cfg.Name, err)
	}
	t := resolveTask(rr.ac, full, pr, d)
	t.Issued = rr.now
	if err := t.Validate(); err != nil {
		return p, fmt.Errorf("resolve task: %w", err)
	}
	releaseTask, err := lock.Acquire(rr.locks, "task-"+t.ID)
	if err != nil {
		return p, err
	}
	defer releaseTask()
	tasks := rr.dirs.tasks()
	if err := os.MkdirAll(tasks, layout.DirMode); err != nil {
		return p, err
	}
	name := strings.ToLower(t.ID)
	attemptsPath := filepath.Join(tasks, name+".attempts.json")
	a, err := countFailure(attemptsPath, rr.dirs.out(t.ID), t)
	if err != nil {
		return p, err
	}
	syncBase := ""
	if pureSyncTask(t) {
		syncBase = t.PR.BaseSHA
	}
	if d.Unlabel && a.Failures > 0 {
		// The owner's review restarts the round: earlier failures don't count.
		a = attempts{HeadSHA: t.PR.HeadSHA, BaseSHA: syncBase, Counted: a.Counted}
		if err := writeJSON(attemptsPath, a); err != nil {
			return p, err
		}
	}
	if a.Failures >= maxFailures {
		if pureSyncTask(t) {
			return rr.handOff(ctx, p, fmt.Sprintf("Base sync %d failed %d times on %s with %s (%s). The last failure: %s",
				t.PR.Round, a.Failures, pr.HeadSHA, pr.BaseRef, t.PR.BaseSHA, a.Reason), rec.Unreviewed)
		}
		return rr.handOff(ctx, p, fmt.Sprintf("Fix round %d failed %d times on %s. The last failure: %s", t.PR.Round, a.Failures, pr.HeadSHA, a.Reason), rec.Unreviewed)
	}
	if rr.reader != nil && len(d.Checks) > 0 {
		if err := resolve.HydrateCheckLogs(ctx, rr.reader, rr.owner, rr.repo, d.Checks); err != nil {
			return p, err
		}
		t = resolveTask(rr.ac, full, pr, d)
		t.Issued = rr.now
	}
	if d.Unlabel {
		if err := rr.unlabelPR(ctx, &p); err != nil {
			return p, err
		}
	}
	headReviewed := !pr.IsDraft && resolve.HeadReviewed(pr, policy.ReviewBot, rr.now, reviewSettle)
	if err := recordPlannedRound(rr.recPath, pr.HeadSHA, pr.IsDraft, headReviewed, t.ID, d, opts.Sync); err != nil {
		return p, err
	}
	taskFile := filepath.Join(tasks, name+".json")
	if err := writeJSON(taskFile, t); err != nil {
		return p, err
	}
	p.Task, p.TaskFile = &t, taskFile
	return rr.complete(p)
}

// handOffReview completes Step 2 on a ready pull request: checks the ready
// note before anything is written, requests the repository's reviewers, and
// posts the ready note. Requesting reviewers runs before posting the note so
// a retry after a partial failure never posts duplicate notes.
func handOffReview(ctx context.Context, w githubapp.Client, owner, repo string, pr resolve.PR, reviewers []string, d resolve.Decision) error {
	body := publish.ReadyNote(pr.HeadSHA, d.Note)
	if err := publish.CheckOutgoing(body); err != nil {
		return err
	}
	if err := publish.RequestReview(ctx, w, owner, repo, pr.Number, reviewers); err != nil {
		return err
	}
	return publish.Comment(ctx, w, owner, repo, pr.Number, body)
}

func capHandoffWhy(d resolve.Decision, owner, repo string, number int) string {
	if len(d.Comments) == 0 {
		return d.Reason
	}
	var b strings.Builder
	b.WriteString(d.Reason)
	b.WriteString(". Unanswered owner comments:")
	for _, c := range d.Comments {
		snippet := oneLine(publish.Scrub(c.Body), 120)
		if c.DatabaseID > 0 {
			fmt.Fprintf(&b, "\n- https://github.com/%s/%s/pull/%d#issuecomment-%d: %s", owner, repo, number, c.DatabaseID, snippet)
		} else {
			fmt.Fprintf(&b, "\n- comment: %s", snippet)
		}
	}
	return b.String()
}
