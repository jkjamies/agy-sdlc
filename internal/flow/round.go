package flow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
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
	// Promoted means a draft went ready for review, with the owner asked.
	Promoted bool
	// Asked means CodeRabbit was asked to review a draft's head.
	Asked  bool
	Reason string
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
const (
	reviewGrace  = 30 * time.Minute
	reviewSettle = 2 * time.Minute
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

	s, err := app.NewSession(ac, owner, repo)
	if err != nil {
		return p, err
	}
	reader, _, err := s.Client(ctx, map[string]string{"contents": "read", "pull_requests": "read", "issues": "read"})
	if err != nil {
		return p, err
	}
	bot, err := s.Bot(ctx, reader)
	if err != nil {
		return p, err
	}
	pr, err := resolve.Fetch(ctx, reader, owner, repo, number, ac.CapLabel)
	if err != nil {
		return p, err
	}
	now := time.Now()
	recPath := dirs.pr(cfg.Name, number)
	rec, err := headSeen(recPath, pr.HeadSHA, now)
	if err != nil {
		return p, err
	}
	policy := resolve.Policy{
		Bot: bot.Login, Reviewers: append([]string{ac.Owner}, ac.ReviewBots...), FollowUps: []string{ac.Owner},
		Owner: ac.Owner, MaxRounds: ac.MaxRounds, CapLabel: ac.CapLabel, BranchPrefix: publish.BranchPrefix,
		HandoffMarker: publish.HandoffMarker, ReadyMarker: publish.ReadyMarker(pr.HeadSHA),
		ReviewBot: resolve.ReviewBotFrom(ac.ReviewBots), HeadSeen: rec.At, Grace: reviewGrace, Settle: reviewSettle, Now: now,
		AskMarker: publish.AskMarker(pr.HeadSHA), AskedAt: rec.AskedAt,
	}
	// CodeRabbit skips the App's pull requests, opened by a bot, unless asked.
	policy.AskReview = policy.ReviewBot != ""
	// Installation tokens last an hour, so each write gets a fresh one.
	// Making a draft ready, which promoting and handing off can do, takes
	// Contents write as well: GitHub refuses the mutation without it.
	writer := func(perms map[string]string) (githubapp.Client, error) {
		c, _, err := s.Client(ctx, perms)
		return c, err
	}
	commenting := map[string]string{"pull_requests": "write", "issues": "write"}
	readier := func() (publish.GraphQL, error) {
		return writer(map[string]string{"contents": "write", "pull_requests": "write"})
	}
	handOff := func(why string) (Plan, error) {
		// Recorded first: the label it adds stops the resolver deciding
		// again, so a handoff cut short is finished from the record.
		if err := setHandoff(recPath, why); err != nil {
			return p, err
		}
		w, err := writer(commenting)
		if err != nil {
			return p, acting(err)
		}
		if err := publish.Escalate(ctx, w, readier, owner, repo, number, ac.CapLabel, ac.Owner, publish.Handoff(why, nil)); err != nil {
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
	if !d.Act && !d.Cap && !d.Promote && !d.Ask {
		return p, nil
	}
	if d.Ask {
		body := publish.AskCodeRabbit(pr.HeadSHA)
		if err := publish.CheckOutgoing(body); err != nil {
			return p, err
		}
		w, err := writer(commenting)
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
		w, err := writer(commenting)
		if err != nil {
			return p, acting(err)
		}
		if err := promote(ctx, w, readier, owner, repo, pr, ac.Owner, d); err != nil {
			return p, acting(err)
		}
		p.Promoted, p.Reason = true, "ready for review: "+d.Reason
		return p, nil
	}
	if d.Cap {
		return handOff(d.Reason)
	}

	t := resolveTask(cfg, pr, d)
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
		w, err := writer(commenting)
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

// promote takes a draft out of draft and asks the owner to review it, with
// a note saying why. The note is checked before anything is written. Taking
// it out of draft comes last, since only a draft is promoted: a step that
// failed after it went ready would never be tried again. Asking twice is
// harmless, and the note goes out once per head: a retry finds the one an
// earlier try posted.
func promote(ctx context.Context, w githubapp.Client, ready publish.Readier, owner, repo string, pr resolve.PR, reviewer string, d resolve.Decision) error {
	body := publish.ReadyNote(pr.HeadSHA, d.Note)
	if err := publish.CheckOutgoing(body); err != nil {
		return err
	}
	if err := publish.RequestReview(ctx, w, owner, repo, pr.Number, []string{reviewer}); err != nil {
		return err
	}
	if !d.Noted {
		if err := publish.Comment(ctx, w, owner, repo, pr.Number, body); err != nil {
			return err
		}
	}
	g, err := ready()
	if err != nil {
		return err
	}
	return publish.MarkReady(ctx, g, pr.ID)
}

// prRecord is the publisher's own state for one pull request: when the
// resolver first saw its head and asked CodeRabbit to review it, and a
// handoff it started and hasn't finished. A draft's wait for CodeRabbit
// counts from that first sight: no date on a commit says when it was
// pushed, and whoever made the commit set its dates.
type prRecord struct {
	HeadSHA string    `json:"head_sha"`
	At      time.Time `json:"at"`
	AskedAt time.Time `json:"asked_at,omitzero"`
	Handoff string    `json:"handoff,omitempty"`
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
	r.HeadSHA, r.At, r.AskedAt = head, now, time.Time{}
	return r, writePRRecord(path, r)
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
func resolveTask(cfg repoconfig.Config, pr resolve.PR, d resolve.Decision) task.Task {
	t := task.Task{
		ID:      fmt.Sprintf("%s-pr%d-r%d", cfg.Name, pr.Number, d.Seq),
		Kind:    task.KindResolve,
		Repo:    cfg.Name,
		BaseRef: pr.BaseRef,
		Ticket: task.Ticket{Source: "github-pr", Key: strings.TrimPrefix(pr.HeadRef, publish.BranchPrefix),
			URL: pr.URL, Title: pr.Title, Body: pr.Body},
		Budget: task.Budget{AgentTimeout: task.Duration(20 * time.Minute)},
		PR:     &task.PullRequest{Number: pr.Number, HeadRef: pr.HeadRef, HeadSHA: pr.HeadSHA, Round: d.Seq},
	}
	for i, th := range d.Threads {
		tt := task.Thread{ID: fmt.Sprintf("T%d", i+1), NodeID: th.ID, CommentID: th.Root().DatabaseID, Path: th.Path, Line: th.Line}
		for _, c := range th.Pending {
			tt.Asks = append(tt.Asks, task.Ask{Author: c.Author, Body: c.Body})
		}
		t.PR.Threads = append(t.PR.Threads, tt)
	}
	return t
}
