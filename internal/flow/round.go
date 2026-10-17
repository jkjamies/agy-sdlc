package flow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/app"
	"github.com/jkjamies/agy-sdlc/internal/githubapp"
	"github.com/jkjamies/agy-sdlc/internal/lock"
	"github.com/jkjamies/agy-sdlc/internal/publish"
	"github.com/jkjamies/agy-sdlc/internal/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/resolve"
	"github.com/jkjamies/agy-sdlc/internal/task"
)

// maxFailures is how often a fix round may fail on the same commit before
// the pull request goes to a person. A failure leaves nothing on GitHub, so
// without a limit the same failing round would run on every trigger.
const maxFailures = 3

// Plan is what planning a fix round decided.
type Plan struct {
	Owner, Repo string
	Number      int
	Decision    resolve.Decision
	// Task and TaskFile are set when a round was planned.
	Task     *task.Task
	TaskFile string
	// HandedOff means the pull request went to a person instead.
	HandedOff bool
	// Promoted means a draft went ready for review, with the repository's
	// reviewers asked.
	Promoted bool
	// Asked means CodeRabbit was asked to review a draft's head.
	Asked bool
	// Updated means GitHub was asked to update the branch with its base.
	Updated bool
	Reason  string
}

// ErrActing marks a failure while acting on a review's decision on GitHub,
// such as making a draft ready, rather than while reading the pull request.
// Only these count toward handing the pull request to a person: a read that
// fails, as in an outage, is simply tried again on the next pass.
var ErrActing = errors.New("acting on GitHub")

func acting(err error) error { return fmt.Errorf("%w: %w", ErrActing, err) }

// reviewGrace is how long a draft waits for CodeRabbit's review of a new
// head, from when the resolver first saw it, before it goes ready without
// one. reviewSettle is how long CodeRabbit's summary of a review stands
// before the review counts, so the review's threads have landed.
// checkGrace is how long a draft waits for the head's checks to finish,
// from when the resolver first saw it, before it goes ready with some still
// running.
const (
	reviewGrace  = 30 * time.Minute
	reviewSettle = 2 * time.Minute
	checkGrace   = time.Hour
	// updateWait is how long a branch GitHub was asked to update may stay
	// behind at the same head before it goes to a person.
	updateWait = 30 * time.Minute
)

// PlanRound decides whether a pull request's review starts a fix round, and
// plans it as a task file, or hands the pull request to a person. It never
// runs the agent: it needs the App's key to read the pull request and to
// hand it off, and the agent must run as a user that can't read that key.
func PlanRound(ctx context.Context, ac app.Config, cfg repoconfig.Config, dirs Dirs, number int) (Plan, error) {
	owner, repo, err := app.GitHubRepo(cfg.CloneURL)
	if err != nil {
		return Plan{}, err
	}
	p := Plan{Owner: owner, Repo: repo, Number: number}
	locks := dirs.locks()
	// One resolver run at a time per pull request.
	release, err := lock.Acquire(locks, fmt.Sprintf("pr-%s-%d", cfg.Name, number))
	if err != nil {
		return p, err
	}
	defer release()

	// The agent acts as the owner, through the App, with their login.
	s := app.NewSession(ac)
	reader, _, err := s.Client(ctx)
	if err != nil {
		return p, err
	}
	pr, err := resolve.Fetch(ctx, reader, owner, repo, number, ac.CapLabel)
	if err != nil {
		return p, err
	}
	// Reading the head's checks takes the App's Checks and Commit statuses
	// permissions. Without them, or with more checks than are read, the pull
	// request is decided as one with none, as it was before the resolver
	// read them, and doctor says why.
	switch checks, err := resolve.FetchChecks(ctx, reader, owner, repo, number, pr.HeadSHA); {
	case err == nil:
		pr.Checks = checks
	case !githubapp.Forbidden(err) && !errors.Is(err, resolve.ErrChecksUnread):
		return p, err
	}
	now := time.Now()
	// Whether its base requires a branch to be current matters only to one
	// behind it, and reading it can fail like any read: then it is left be.
	requiresCurrent := false
	if strings.EqualFold(pr.MergeState, "BEHIND") {
		if must, err := publish.RequiresCurrent(ctx, reader, owner, repo, pr.BaseRef); err == nil {
			requiresCurrent = must
		}
	}
	recPath := dirs.pr(cfg.Name, number)
	rec, err := headSeen(recPath, pr.HeadSHA, now)
	if err != nil {
		return p, err
	}
	policy := resolve.Policy{
		AgentMarker: publish.AgentMarker, Reviewers: append([]string{ac.Owner}, ac.ReviewBots...), FollowUps: []string{ac.Owner},
		Teammates: teammates(cfg, ac.Owner),
		Owner:     ac.Owner, MaxRounds: ac.MaxRounds, CapLabel: ac.CapLabel, BranchPrefix: publish.BranchPrefix,
		HandoffMarker: publish.HandoffMarker, ReadyMarker: publish.ReadyMarker(pr.HeadSHA),
		ReviewBot: resolve.ReviewBotFrom(ac.ReviewBots), HeadSeen: rec.At, Grace: reviewGrace, Settle: reviewSettle, Now: now,
		AskMarker: publish.AskMarker(pr.HeadSHA), AskedAt: rec.AskedAt,
		IgnoreChecks: cfg.IgnoreChecks, CheckGrace: checkGrace, AnsweredChecks: rec.Answered, RequiresCurrent: requiresCurrent, UpdateAsked: rec.UpdateAsked, UpdateWait: updateWait,
		CheckMarker: func(name string) string { return publish.CheckMarker(pr.HeadSHA, name) },
	}
	// CodeRabbit doesn't review a draft unless asked, and with the review
	// off, the agent never asks it to.
	policy.AskReview = policy.ReviewBot != "" && !cfg.CodeRabbitOff
	// A pull request that holds a change no CodeRabbit review covers stays
	// a draft until the owner makes it ready.
	policy.Held = rec.Unreviewed
	// Each write takes the login's token afresh, renewed if it's due.
	writer := func() (githubapp.Client, error) {
		c, _, err := s.Client(ctx)
		return c, err
	}
	handOff := func(why string) (Plan, error) {
		// Recorded first: the label it adds stops the resolver deciding
		// again, so a handoff cut short is finished from the record.
		if err := setHandoff(recPath, why); err != nil {
			return p, err
		}
		w, err := writer()
		if err != nil {
			return p, acting(err)
		}
		if err := publish.Escalate(ctx, w, owner, repo, number, ac.CapLabel, ac.Owner, publish.Handoff(why, nil), rec.Unreviewed); err != nil {
			return p, acting(err)
		}
		if err := setHandoff(recPath, ""); err != nil {
			return p, err
		}
		p.HandedOff, p.Reason = true, why
		return p, nil
	}
	pending, err := pendingHandoff(recPath)
	if err != nil {
		return p, err
	}
	if pending != "" {
		if resolve.Unfinished(pr, policy) {
			return handOff(pending)
		}
		// It finished but for its record, or no longer applies: the label
		// never went on or came off, the owner reviewed since, or the pull
		// request closed. Decide afresh.
		if err := setHandoff(recPath, ""); err != nil {
			return p, err
		}
	}
	d := resolve.Decide(pr, policy)
	p.Decision, p.Reason = d, d.Reason
	if !d.Act && !d.Cap && !d.Promote && !d.Ask && !d.Update {
		return p, nil
	}
	if d.Update {
		w, err := writer()
		if err != nil {
			return p, acting(err)
		}
		if err := publish.UpdateBranch(ctx, w, owner, repo, number, pr.HeadSHA); err != nil {
			return p, acting(fmt.Errorf("update the branch with %s: %w", pr.BaseRef, err))
		}
		p.Updated = true
		return p, setUpdateAsked(recPath, now)
	}
	if d.Ask {
		body := publish.AskCodeRabbit(pr.HeadSHA)
		if err := publish.CheckOutgoing(body); err != nil {
			return p, err
		}
		w, err := writer()
		if err != nil {
			return p, acting(err)
		}
		if err := publish.Comment(ctx, w, owner, repo, number, body); err != nil {
			return p, acting(err)
		}
		p.Asked = true
		return p, setAsked(recPath, now)
	}
	if d.Promote {
		w, err := writer()
		if err != nil {
			return p, acting(err)
		}
		if err := promote(ctx, w, owner, repo, pr, cfg.ReviewersBut(ac.Owner), d); err != nil {
			return p, acting(err)
		}
		p.Promoted, p.Reason = true, "ready for review: "+d.Reason
		return p, nil
	}
	if d.Cap {
		return handOff(d.Reason)
	}

	t := resolveTask(ac, cfg, pr, d)
	t.Issued = now
	if err := t.Validate(); err != nil {
		return p, fmt.Errorf("resolve task: %w", err)
	}
	releaseTask, err := lock.Acquire(locks, "task-"+t.ID)
	if err != nil {
		return p, err
	}
	defer releaseTask()
	tasks := dirs.tasks()
	if err := os.MkdirAll(tasks, 0o700); err != nil {
		return p, err
	}
	name := strings.ToLower(t.ID)
	attemptsPath := filepath.Join(tasks, name+".attempts.json")
	a, err := countFailure(attemptsPath, dirs.out(t.ID), t)
	if err != nil {
		return p, err
	}
	if d.Unlabel && a.Failures > 0 {
		// The owner's review restarts the round: earlier failures don't count.
		a = attempts{HeadSHA: t.PR.HeadSHA, Counted: a.Counted}
		if err := writeJSON(attemptsPath, a); err != nil {
			return p, err
		}
	}
	if a.Failures >= maxFailures {
		return handOff(fmt.Sprintf("Fix round %d failed %d times on %s. The last failure: %s", t.PR.Round, a.Failures, pr.HeadSHA, a.Reason))
	}
	if d.Unlabel {
		w, err := writer()
		if err != nil {
			return p, acting(err)
		}
		if err := publish.Unlabel(ctx, w, owner, repo, number, ac.CapLabel); err != nil {
			return p, acting(fmt.Errorf("take the %s label off: %w", ac.CapLabel, err))
		}
	}
	taskFile := filepath.Join(tasks, name+".json")
	if err := writeJSON(taskFile, t); err != nil {
		return p, err
	}
	p.Task, p.TaskFile = &t, taskFile
	return p, nil
}

// promote takes a draft out of draft and asks the repository's reviewers
// to review it, with a note saying why. The note is checked before anything
// is written. Taking it out of draft comes last, since only a draft is
// promoted: a step that failed after it went ready would never be tried
// again. Asking twice is harmless, and the note goes out once per head: a
// retry finds the one an earlier try posted.
func promote(ctx context.Context, w githubapp.Client, owner, repo string, pr resolve.PR, reviewers []string, d resolve.Decision) error {
	body := publish.ReadyNote(pr.HeadSHA, d.Note)
	if err := publish.CheckOutgoing(body); err != nil {
		return err
	}
	if err := publish.RequestReview(ctx, w, owner, repo, pr.Number, reviewers); err != nil {
		return err
	}
	if !d.Noted {
		if err := publish.Comment(ctx, w, owner, repo, pr.Number, body); err != nil {
			return err
		}
	}
	return publish.MarkReady(ctx, w, pr.ID)
}

// prRecord is the publisher's own state for one pull request: when the
// resolver first saw its head and asked CodeRabbit to review it, a handoff
// it started and hasn't finished, and whether it holds a change no
// CodeRabbit review covers. A draft's wait for CodeRabbit counts from that
// first sight: no date on a commit says when it was pushed, and whoever made
// the commit set its dates.
type prRecord struct {
	HeadSHA string    `json:"head_sha"`
	At      time.Time `json:"at"`
	AskedAt time.Time `json:"asked_at,omitzero"`
	// UpdateAsked is when the publisher asked GitHub to update HeadSHA's
	// branch with its base.
	UpdateAsked time.Time `json:"update_asked,omitzero"`
	Handoff     string    `json:"handoff,omitempty"`
	// Unreviewed is set once the publisher has pushed a change no
	// CodeRabbit review covers, for good: the pull request holds it.
	Unreviewed bool `json:"unreviewed,omitempty"`
	// Answered are the checks, by name, the agent answered on HeadSHA, so
	// none is taken up again on it, though the comment that answered them
	// is no longer among the recent ones.
	Answered []string `json:"answered_checks,omitempty"`
}

func readPRRecord(path string) (prRecord, error) {
	var r prRecord
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return r, nil
	}
	if err != nil {
		return r, err
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return r, fmt.Errorf("parse %s: %w", path, err)
	}
	return r, nil
}

func writePRRecord(path string, r prRecord) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return writeJSON(path, r)
}

// headSeen returns the record for head: when it was first seen, recording
// now if it is new, and when CodeRabbit was asked about it. A time ahead of
// now, left by a clock that went back, starts again from now. A handoff in
// progress carries over to a new head.
func headSeen(path, head string, now time.Time) (prRecord, error) {
	r, err := readPRRecord(path)
	if err != nil {
		return r, err
	}
	if r.HeadSHA == head && !r.At.IsZero() && !r.At.After(now) {
		if r.AskedAt.After(now) {
			r.AskedAt = time.Time{}
		}
		return r, nil
	}
	r.HeadSHA, r.At, r.AskedAt, r.UpdateAsked, r.Answered = head, now, time.Time{}, time.Time{}, nil
	return r, writePRRecord(path, r)
}

// setAnswered records the checks, by name, the agent answered on head, the
// head the record is of.
func setAnswered(path, head string, names []string) error {
	r, err := readPRRecord(path)
	if err != nil || r.HeadSHA != head {
		return err
	}
	for _, name := range names {
		if !slices.ContainsFunc(r.Answered, func(a string) bool { return strings.EqualFold(a, name) }) {
			r.Answered = append(r.Answered, name)
		}
	}
	return writePRRecord(path, r)
}

// setAsked records that CodeRabbit was asked to review the head, at now.
func setAsked(path string, now time.Time) error {
	r, err := readPRRecord(path)
	if err != nil {
		return err
	}
	r.AskedAt = now
	return writePRRecord(path, r)
}

// setUpdateAsked records that GitHub was asked to update the branch of the
// head the record is of.
func setUpdateAsked(path string, now time.Time) error {
	r, err := readPRRecord(path)
	if err != nil {
		return err
	}
	r.UpdateAsked = now
	return writePRRecord(path, r)
}

// setUnreviewed records that the pull request holds a change no
// CodeRabbit review covers.
func setUnreviewed(path string) error {
	r, err := readPRRecord(path)
	if err != nil {
		return err
	}
	r.Unreviewed = true
	return writePRRecord(path, r)
}

// held reports whether a pull request holds a change no CodeRabbit review
// covers, which keeps a draft one for the owner.
func (d Dirs) held(repo string, number int) (bool, error) {
	r, err := readPRRecord(d.pr(repo, number))
	return r.Unreviewed, err
}

// pendingHandoff is why a handoff that started hasn't finished, or "".
func pendingHandoff(path string) (string, error) {
	r, err := readPRRecord(path)
	return r.Handoff, err
}

// setHandoff records why a handoff started, or with "" that it finished.
func setHandoff(path, why string) error {
	r, err := readPRRecord(path)
	if err != nil {
		return err
	}
	r.Handoff = why
	return writePRRecord(path, r)
}

// attempts counts the failed runs of one fix round on one commit.
type attempts struct {
	HeadSHA  string    `json:"head_sha"`
	Failures int       `json:"failures"`
	Counted  time.Time `json:"counted"` // when the last counted failure finished
	Reason   string    `json:"reason"`
}

// countFailure records the round's last result if it failed and hasn't been
// counted yet. A new head commit starts the count again.
func countFailure(path, out string, t task.Task) (attempts, error) {
	var a attempts
	if b, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(b, &a); err != nil {
			return a, fmt.Errorf("parse %s: %w", path, err)
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return a, err
	}
	if a.HeadSHA != t.PR.HeadSHA {
		a = attempts{HeadSHA: t.PR.HeadSHA}
	}
	if res, err := readResult(out, t); err == nil && res.Outcome == task.Failed && res.FinishedAt.After(a.Counted) {
		a.Failures++
		a.Counted, a.Reason = res.FinishedAt, res.Reason
	}
	return a, writeJSON(path, a)
}

// resolveTask turns a decision into a task for the worker. The task is
// numbered by the round's place in the pull request's life, so a later round
// never reuses an earlier round's directories. Threads get short IDs the
// agent can answer by.
// teammates are the repo config's reviewers who are people, not teams,
// other than the owner: a thread one of them starts counts once the owner
// or CodeRabbit backs it.
func teammates(cfg repoconfig.Config, owner string) []string {
	var out []string
	for _, r := range cfg.ReviewersBut(owner) {
		if !strings.Contains(r, "/") {
			out = append(out, r)
		}
	}
	return out
}

// roleOf is the role an asker has on the pull request, which the agent
// weighs their word by.
func roleOf(c resolve.Comment, owner string, bots, mates []string) string {
	login := strings.TrimSuffix(c.Author, "[bot]")
	has := func(list []string) bool {
		for _, l := range list {
			if strings.EqualFold(strings.TrimSuffix(l, "[bot]"), login) {
				return true
			}
		}
		return false
	}
	// A person can't pass for a bot, nor a bot for a person, whatever the
	// login says.
	bot := c.AuthorType == "Bot"
	switch {
	case !bot && strings.EqualFold(login, owner):
		return task.RoleOwner
	case bot && has(bots):
		return task.RoleReviewBot
	case !bot && has(mates):
		return task.RoleTeammate
	}
	return task.RoleOther
}

func resolveTask(ac app.Config, cfg repoconfig.Config, pr resolve.PR, d resolve.Decision) task.Task {
	t := task.Task{
		ID:      fmt.Sprintf("%s-pr%d-r%d", cfg.Name, pr.Number, d.Seq),
		Kind:    task.KindResolve,
		Repo:    cfg.Name,
		BaseRef: pr.BaseRef,
		Ticket: task.Ticket{Source: "github-pr", Key: strings.TrimPrefix(pr.HeadRef, publish.BranchPrefix),
			URL: pr.URL, Title: pr.Title, Body: pr.Body},
		Budget: cfg.Budget,
		PR:     &task.PullRequest{Number: pr.Number, HeadRef: pr.HeadRef, HeadSHA: pr.HeadSHA, Round: d.Seq},
	}
	t.ApplyDefaults()
	mates := teammates(cfg, ac.Owner)
	for i, th := range d.Threads {
		tt := task.Thread{ID: fmt.Sprintf("T%d", i+1), NodeID: th.ID, CommentID: th.Root().DatabaseID, Path: th.Path, Line: th.Line,
			ByBot: th.Root().AuthorType == "Bot", Endorsed: th.Endorsed}
		for _, c := range th.Pending {
			tt.Asks = append(tt.Asks, task.Ask{Author: c.Author, Role: roleOf(c, ac.Owner, ac.ReviewBots, mates), Body: c.Body})
		}
		t.PR.Threads = append(t.PR.Threads, tt)
	}
	for i, c := range d.Checks {
		t.PR.Checks = append(t.PR.Checks, task.Check{ID: fmt.Sprintf("C%d", i+1), Name: c.Name, Summary: cutRunes(c.Summary, maxCheckSummary)})
	}
	return t
}

// maxCheckSummary bounds what a failing check says of itself, in its task.
const maxCheckSummary = 4000
