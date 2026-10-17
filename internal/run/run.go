// Package run executes one task. It checks out the repo, lets the agent make
// the change, verifies it with the repo's own checks and a CodeRabbit review,
// unless the repo config turns the review off, and sends failures back to the
// same agent conversation a bounded number of times. The agent only edits;
// every decision about the change is made here.
package run

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/agy"
	"github.com/jkjamies/agy-sdlc/internal/coderabbit"
	"github.com/jkjamies/agy-sdlc/internal/gitx"
	"github.com/jkjamies/agy-sdlc/internal/proc"
	"github.com/jkjamies/agy-sdlc/internal/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/secretscan"
	"github.com/jkjamies/agy-sdlc/internal/task"
)

// Agent makes the change, and says which model it makes it with.
type Agent interface {
	Run(ctx context.Context, dir, prompt, conversationID string) (agy.Run, error)
	Resolve(ctx context.Context, dir string) (agy.Model, error)
}

// Reviewer reviews the working tree against a base commit. env points it at
// the checkout's trusted git directory.
type Reviewer interface {
	Review(ctx context.Context, dir, baseSHA string, env ...string) (coderabbit.Result, error)
}

// Deps are the effects the loop needs. Tests replace them.
type Deps struct {
	Agent    Agent
	Reviewer Reviewer
	Clone    func(ctx context.Context, url, branch string, repo gitx.Repo) error
	Exec     func(ctx context.Context, dir string, env, argv []string, log io.Writer) error
	Now      func() time.Time
	// Sleep waits out a review the CLI refused for its rate limit; nil
	// waits for real.
	Sleep func(ctx context.Context, d time.Duration) error
	// Sandbox wraps a setup command or a check to run in the Seatbelt
	// sandbox, for a repo whose config asks for it; nil where there is
	// none, and then such a repo's run fails rather than run them bare.
	Sandbox func(argv []string) ([]string, error)
	// Fence makes the marker that fences each piece of untrusted text in a
	// prompt; nil for a random one, which every run but a test's has.
	Fence func(label string) string
}

// DefaultDeps wires the real git, process and clock implementations.
func DefaultDeps(agent Agent, reviewer Reviewer) Deps {
	return Deps{Agent: agent, Reviewer: reviewer, Clone: gitx.Clone, Exec: execCommand, Now: time.Now}
}

// How a refused review is waited out: at most this many times, each for the
// wait the CLI states plus a margin, since its waits are rounded.
const (
	maxReviewWaits   = 3
	reviewWaitMargin = 10 * time.Second
)

// Layout says where a task's files go. Work holds only checkouts, which agy is
// allowed to write. State holds each checkout's git directory and the task's
// outputs, which agy must not be able to write.
type Layout struct {
	Work  string
	State string
	// KeepCheckout leaves a task's checkout and git directory in place after
	// its run, for debugging. By default they go once the result is written.
	KeepCheckout bool
}

// NewLayout makes both roots, resolves them to absolute real paths, and
// refuses any arrangement where one is inside the other: agy may write the work
// root, so the state root must be out of its reach. Any error fails closed.
func NewLayout(work, state string) (Layout, error) {
	var abs [2]string
	for i, p := range []string{work, state} {
		if p == "" {
			return Layout{}, errors.New("work and state roots are required")
		}
		if err := os.MkdirAll(p, 0o700); err != nil {
			return Layout{}, err
		}
		a, err := filepath.Abs(p)
		if err != nil {
			return Layout{}, err
		}
		if abs[i], err = filepath.EvalSymlinks(a); err != nil {
			return Layout{}, err
		}
	}
	switch overlap, err := Overlap(abs[1], abs[0]); {
	case err != nil:
		return Layout{}, err
	case overlap:
		return Layout{}, fmt.Errorf("state root %s and work root %s must be separate: agy can write the work root", abs[1], abs[0])
	}
	return Layout{Work: abs[0], State: abs[1]}, nil
}

// Overlap reports whether directories a and b, which must both exist, are
// one directory or one holds the other (Within).
func Overlap(a, b string) (bool, error) {
	in, err := Within(a, b)
	if err != nil || in {
		return in, err
	}
	return Within(b, a)
}

// Within reports whether path is dir or inside it. It goes by what the
// paths name, not how they are spelled: path's ancestors, both as written
// and with links resolved, are matched against dir by identity. So no link,
// mount, firmlink or difference of case on a case-insensitive disk hides
// one inside the other, and the root holds everything. path needn't exist,
// and is judged by its nearest ancestor that does; dir must exist.
func Within(path, dir string) (bool, error) {
	d, err := os.Stat(dir)
	if err != nil {
		return false, err
	}
	// Not filepath.Abs, which cleans away a ".." before the links ahead of
	// it are resolved, where the system resolves them first.
	p := path
	if !filepath.IsAbs(p) {
		wd, err := os.Getwd()
		if err != nil {
			return false, err
		}
		p = wd + string(filepath.Separator) + p
	}
	// A part of path that doesn't exist can't be a link, and holds nothing.
	for {
		if _, err := os.Stat(p); err == nil {
			break
		} else if !errors.Is(err, fs.ErrNotExist) {
			return false, err
		}
		parent := filepath.Dir(p)
		if parent == p {
			return false, nil
		}
		p = parent
	}
	resolved, err := filepath.EvalSymlinks(p)
	if err != nil {
		return false, err
	}
	for _, s := range []string{filepath.Clean(p), resolved} {
		for {
			// Cleaned, a spelling can name a part that doesn't exist, as
			// "a/link/../b" names a/b.
			info, err := os.Stat(s)
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				return false, err
			}
			if err == nil && os.SameFile(info, d) {
				return true, nil
			}
			parent := filepath.Dir(s)
			if parent == s {
				break
			}
			s = parent
		}
	}
	return false, nil
}

// Paths are one task's directories.
type Paths struct {
	Checkout string
	State    string // the task's own, holding GitDir and Out
	GitDir   string
	Out      string
}

// For returns the directories for a task ID. Names are lowercased because
// macOS file systems are usually case-insensitive.
func (l Layout) For(id string) Paths {
	name := strings.ToLower(id)
	return Paths{
		Checkout: filepath.Join(l.Work, name),
		State:    filepath.Join(l.State, name),
		GitDir:   filepath.Join(l.State, name, "git"),
		Out:      filepath.Join(l.State, name, "out"),
	}
}

const (
	defaultCheckTimeout = 10 * time.Minute
	logTailBytes        = 8 * 1024
	// cloneTimeout bounds the clone. A connection that dies mid-clone, as
	// one can while the Mac sleeps, would otherwise hold the worker, and
	// every task queued behind it, for good.
	cloneTimeout = 10 * time.Minute
)

// Execute runs t and writes result.json, the patch and the logs to its output
// directory. The error is non-nil only if result.json could not be written.
func Execute(ctx context.Context, t task.Task, cfg repoconfig.Config, layout Layout, d Deps) (task.Result, error) {
	p := layout.For(t.ID)
	r := &runner{t: t, cfg: cfg, d: d, p: p, repo: gitx.Repo{GitDir: p.GitDir, WorkTree: p.Checkout}, cloneTimeout: cloneTimeout}
	r.res = task.Result{TaskID: t.ID, StartedAt: d.Now()}

	for _, dir := range []string{p.Checkout, p.State} {
		if err := os.RemoveAll(dir); err != nil {
			return r.finish(task.Failed, "clear old task files: "+err.Error()), r.writeErr
		}
	}
	if err := os.MkdirAll(filepath.Join(p.Out, "logs"), 0o700); err != nil {
		return r.finish(task.Failed, "create output directory: "+err.Error()), r.writeErr
	}
	res := r.execute(ctx)
	if !layout.KeepCheckout {
		// Publishing reads only the outputs, so the checkout, about 230 MB
		// for KodalityWasm once npm ci has run, and its git directory go
		// now. A removal that fails is left to the next run's clean start.
		os.RemoveAll(p.Checkout)
		os.RemoveAll(p.GitDir)
	}
	return res, r.writeErr
}

// prompts builds the run's prompts with its deps' fences, or random ones.
func (r *runner) prompts() prompts { return prompts{fence: r.d.Fence} }

type runner struct {
	t         task.Task
	cfg       repoconfig.Config
	d         Deps
	p         Paths
	repo      gitx.Repo
	res       task.Result
	protected map[string]string  // fingerprints of protected files after setup
	threads   []agy.ThreadReport // the agent's latest answers to a resolve task's threads
	writeErr  error

	cloneTimeout time.Duration // cloneTimeout, which tests shorten
}

func (r *runner) execute(ctx context.Context) task.Result {
	// A repo that asks for its setup and checks to be sandboxed gets that
	// for every one of them, or no run at all: a failure here mustn't reach
	// the agent as a check it failed.
	if r.cfg.SandboxChecks {
		if r.d.Sandbox == nil {
			return r.finish(task.Failed, "the repo config asks for sandbox_checks, and the Seatbelt sandbox is macOS's alone")
		}
		commands := append([]repoconfig.Command{}, r.cfg.Setup...)
		for _, ch := range r.cfg.Checks {
			commands = append(commands, ch.Command)
		}
		for _, argv := range commands {
			if _, err := r.d.Sandbox(argv); err != nil {
				return r.finish(task.Failed, "sandbox_checks: "+err.Error())
			}
		}
	}
	// A resolve task works on the pull request's branch, from the commit its
	// threads were read at.
	branch := r.t.BaseRef
	if r.t.PR != nil {
		branch = r.t.PR.HeadRef
	}
	if err := r.clone(ctx, branch); err != nil {
		return r.finish(task.Failed, "checkout: "+err.Error())
	}
	base, err := r.repo.HeadSHA(ctx)
	if err != nil {
		return r.finish(task.Failed, "read base commit: "+err.Error())
	}
	r.res.BaseSHA = base
	if r.t.PR != nil && base != r.t.PR.HeadSHA {
		return r.finish(task.Failed, fmt.Sprintf("%s is at %s, not at %s where its threads were read; read them again",
			branch, short(base), short(r.t.PR.HeadSHA)))
	}

	for i, argv := range r.cfg.Setup {
		if err := r.exec(ctx, argv, defaultCheckTimeout, fmt.Sprintf("setup-%d.log", i+1)); err != nil {
			return r.finish(task.Failed, fmt.Sprintf("setup `%s`: %v", strings.Join(argv, " "), err))
		}
	}
	// Fingerprint protected paths after setup, straight off disk, so later
	// changes are caught even where git can't see them.
	if r.protected, err = snapshot(r.p.Checkout, r.cfg.AllProtected()); err != nil {
		return r.finish(task.Failed, "fingerprint protected paths: "+err.Error())
	}

	r.res.Model = r.model(ctx)
	prompt := r.prompts().brief(r.t, r.cfg, r.p.Checkout, r.instructionFiles())
	if r.t.Kind == task.KindResolve {
		prompt = r.prompts().resolveBrief(r.t, r.cfg, r.p.Checkout, r.instructionFiles())
	}
	conversation := ""
	rounds := r.t.Budget.FixRounds() + 1
	for n := 1; n <= rounds; n++ {
		if spent, budget := r.res.TotalTokens, r.t.Budget.Tokens(); n > 1 && spent >= budget {
			return r.finishWithPatch(ctx, ending{outcome: task.NeedsHuman,
				reason: fmt.Sprintf("the agent used %d tokens, and the task's budget is %d, so fix round %d didn't start", spent, budget, n-1)})
		}
		if took, budget := r.d.Now().Sub(r.res.StartedAt), r.t.Budget.Duration(); n > 1 && took >= budget {
			return r.finishWithPatch(ctx, ending{outcome: task.NeedsHuman,
				reason: fmt.Sprintf("the run took %s, and the task's budget is %s, so fix round %d didn't start",
					took.Round(time.Second), budget, n-1)})
		}
		round := task.Round{N: n}
		next, end := r.round(ctx, &round, prompt, &conversation)
		r.res.Rounds = append(r.res.Rounds, round)
		if ctx.Err() != nil {
			return r.finish(task.Failed, "canceled: "+ctx.Err().Error())
		}
		if end != nil {
			if end.withPatch {
				return r.finishWithPatch(ctx, *end)
			}
			return r.finish(end.outcome, end.reason)
		}
		prompt = next
	}
	return r.finishWithPatch(ctx, ending{outcome: task.NeedsHuman,
		reason: fmt.Sprintf("the change still failed verification after %d fix rounds", r.t.Budget.FixRounds())})
}

// ending is how a round ended the task. withPatch packages the working tree
// so a person can inspect what the agent did. A publishable ending carries
// the exact patch that was verified, what the review saw or, unreviewed,
// what the checks passed, so the tree is never packaged again after it.
type ending struct {
	outcome   task.Outcome
	reason    string
	withPatch bool
	patch     []byte
	files     []string
}

func stop(o task.Outcome, reason string) *ending { return &ending{outcome: o, reason: reason} }
func stopWithPatch(o task.Outcome, reason string) *ending {
	return &ending{outcome: o, reason: reason, withPatch: true}
}

// model asks agy which model the rounds run on, for the result, in the
// task's own directory rather than the checkout, so nothing the repository
// holds is read for it. It never stops a run: without an answer the result
// names no model, and model.log says why.
func (r *runner) model(ctx context.Context) *task.Model {
	m, err := r.d.Agent.Resolve(ctx, r.p.State)
	if err != nil {
		r.writeLog("model.log", []byte(err.Error()+"\n"))
		return nil
	}
	return &task.Model{ID: m.ID, Label: m.Label, Effort: m.Effort}
}

// round runs the agent once and verifies the result. It returns the next
// prompt, or how the task ended. The caller records the round either way.
func (r *runner) round(ctx context.Context, round *task.Round, prompt string, conversation *string) (string, *ending) {
	// Keep exactly what the agent was told, for audit and debugging.
	r.writeLog(fmt.Sprintf("prompt-%d.txt", round.N), []byte(prompt))
	started := r.d.Now()
	run, err := r.d.Agent.Run(ctx, r.p.Checkout, prompt, *conversation)
	round.AgentSeconds = r.d.Now().Sub(started).Seconds()
	r.writeLog(fmt.Sprintf("agent-%d.json", round.N), run.Stdout)
	r.writeLog(fmt.Sprintf("agent-%d.stderr.log", round.N), []byte(run.Stderr))
	if err != nil {
		round.Verdict = "agent failed to run"
		return "", stop(task.Failed, "agent: "+err.Error())
	}
	round.ConversationID = run.Envelope.ConversationID
	round.AgentStatus = run.Envelope.Status
	round.AgentOutcome = run.Report.Outcome
	round.DeniedTools = run.Denied
	if u := run.Envelope.Usage; u != nil {
		round.Tokens = u.TotalTokens
		round.Usage = task.Usage{Input: u.InputTokens, Output: u.OutputTokens, Thinking: u.ThinkingTokens, CacheRead: u.CacheReadTokens}
	}
	r.res.TotalTokens += round.Tokens
	if run.Envelope.ConversationID != "" {
		*conversation = run.Envelope.ConversationID
	}
	if run.Report.Summary != "" {
		r.res.AgentSummary = run.Report.Summary
	}
	if len(run.Report.Threads) > 0 {
		r.threads = run.Report.Threads
	}
	if problem := run.Problem(); problem != "" {
		round.Verdict = "agent run untrusted: " + problem
		reason := round.Verdict
		if len(run.Denied) > 0 {
			// In testing, one denied command was enough to end the turn with
			// no output, so the denial is usually the real cause.
			reason += "; agy denied " + strings.Join(run.Denied, ", ")
		}
		return "", stop(task.Failed, reason)
	}

	// The agent's git is read-only, so HEAD must not have moved. If it did,
	// the agent committed or switched branches, and the run can't be trusted.
	head, err := r.repo.HeadSHA(ctx)
	if err != nil {
		round.Verdict = "could not read HEAD"
		return "", stop(task.Failed, "read HEAD: "+err.Error())
	}
	if head != r.res.BaseSHA {
		round.Verdict = "agent moved HEAD"
		return "", stopWithPatch(task.NeedsHuman, "the agent moved HEAD from "+short(r.res.BaseSHA)+" to "+short(head)+"; it must not commit or switch branches")
	}
	changed, hits, err := r.inspect(ctx)
	if err != nil {
		round.Verdict = "could not read the working tree"
		return "", stop(task.Failed, "read changes: "+err.Error())
	}
	round.FilesChanged = changed
	if len(hits) > 0 {
		round.Verdict = "changed protected paths"
		return "", stopWithPatch(task.NeedsHuman, "the agent changed protected paths: "+strings.Join(hits, ", "))
	}
	if run.Report.Outcome == "blocked" {
		round.Verdict = "agent reported the ticket blocked"
		return "", stopWithPatch(task.NeedsHuman,
			"the agent reported the ticket blocked: "+strings.Join(run.Report.OpenQuestions, "; "))
	}
	if len(changed) == 0 {
		round.Verdict = "no change"
		if len(run.Denied) > 0 {
			// Nothing changed because agy refused a tool: a permissions
			// problem with this machine, not a judgment call about the ticket.
			return "", stop(task.Failed, "agy denied "+strings.Join(run.Denied, ", ")+" and nothing changed")
		}
		if r.t.Kind == task.KindResolve {
			// A fix round may rightly change nothing: every thread it was
			// asked about was mistaken, or needs a person to decide. Its
			// answers go up as they are, and publishing replies to each
			// thread and hands off only what needs a person.
			round.Verdict = "threads answered without a change"
			return "", stop(task.ReadyForPR, "the agent answered every thread without changing anything")
		}
		return "", stop(task.NeedsHuman, "the agent finished without changing anything")
	}

	failed, tail := r.checks(ctx, round)
	if ctx.Err() != nil {
		return "", nil // the caller reports the cancellation
	}
	// The checks just ran code the agent may have written. Anything it wrote
	// into a protected path ends the task here.
	changed, hits, err = r.inspect(ctx)
	if err != nil {
		round.Verdict = "could not read the working tree"
		return "", stop(task.Failed, "read changes after checks: "+err.Error())
	}
	if len(hits) > 0 {
		round.Verdict = "checks changed protected paths"
		return "", stopWithPatch(task.NeedsHuman, "running the checks changed protected paths: "+strings.Join(hits, ", "))
	}
	if failed != nil {
		round.Verdict = fmt.Sprintf("check %s failed", failed.Name)
		return r.followUp(r.prompts().checkFeedback(*failed, tail)), nil
	}

	// A symlink can point anywhere, and the review could follow one out of
	// the repository when it uploads the change.
	if links := symlinks(r.p.Checkout, changed); len(links) > 0 {
		round.Verdict = "symlinks in the change"
		return "", stopWithPatch(task.NeedsHuman, "the change adds symlinks, which the worker refuses because they can point outside the repository: "+strings.Join(links, ", "))
	}
	// The review sends the change to CodeRabbit, so this is the last point
	// where a credential can be stopped from leaving the machine. The patch
	// isn't written either, since it would hold the credential.
	found, err := r.secrets(ctx, changed)
	if err != nil {
		round.Verdict = "could not scan the change"
		return "", stop(task.Failed, "scan for credentials: "+err.Error())
	}
	if len(found) > 0 {
		round.Verdict = "credential in the change"
		return "", stop(task.NeedsHuman, "the change adds what looks like a credential, so it goes no further than this machine: "+strings.Join(found, "; "))
	}

	// With the review off, what the checks passed goes up unreviewed, as a
	// draft for the owner.
	if r.cfg.CodeRabbitOff {
		patch, files, err := r.repo.Patch(ctx, r.res.BaseSHA)
		if err != nil {
			round.Verdict = "could not package the change"
			return "", stop(task.Failed, "package the change: "+err.Error())
		}
		round.Verdict = "passed its checks, with CodeRabbit off"
		return "", unreviewed("every check passed; the repo config turns the CodeRabbit review off", patch, files)
	}

	// Every review counts against CodeRabbit's hourly quota, so the task's
	// own share of it is checked before one starts.
	if spent := r.t.Budget.Reviews(); r.res.ReviewsUsed >= spent {
		round.Verdict = "review budget spent"
		return "", stopWithPatch(task.NeedsHuman,
			fmt.Sprintf("the change passed its checks, but the task's budget of CodeRabbit reviews, %d, is spent", spent))
	}

	// Package the change now, so what gets published is exactly what the
	// review saw.
	patch, files, err := r.repo.Patch(ctx, r.res.BaseSHA)
	if err != nil {
		round.Verdict = "could not package the change"
		return "", stop(task.Failed, "package the change: "+err.Error())
	}

	started = r.d.Now()
	review, err := r.review(ctx)
	if _, refused := review.RateLimited(); !refused {
		r.res.ReviewsUsed++
	}
	logName := fmt.Sprintf("review-%d.ndjson", round.N)
	r.writeLog(logName, review.Raw)
	summary := &task.Review{Log: "logs/" + logName, Seconds: r.d.Now().Sub(started).Seconds()}
	round.Review = summary
	// A review that fails to run or to finish is not the agent's fault, and
	// says nothing about the change, so it isn't fed back as something to
	// fix. The change passed its checks, so it goes up unreviewed, as a
	// draft for the owner, as long as the tree held still while the review
	// tried: otherwise the checks don't cover it either.
	moved := "the working tree changed after the checks, while the CodeRabbit review was trying to run, so nothing covers the change"
	if err != nil {
		round.Verdict = "review failed to run"
		if end := r.settled(ctx, round, patch, moved); end != nil {
			return "", end
		}
		return "", unreviewed("every check passed, but the CodeRabbit review failed to run: "+err.Error(), patch, files)
	}
	if why := review.Incomplete(); why != "" {
		summary.Incomplete = why
		round.Verdict = "review incomplete"
		if end := r.settled(ctx, round, patch, moved); end != nil {
			return "", end
		}
		return "", unreviewed("every check passed, but the CodeRabbit review didn't finish: "+why, patch, files)
	}
	blocking := review.Blocking(r.cfg.Blocking)
	summary.Blocking = len(blocking)
	summary.BySeverity = review.BySeverity()
	summary.Clean = len(blocking) == 0
	if summary.Clean {
		// A process a check left behind could have changed the tree while
		// the review ran. Then the review doesn't cover what would ship.
		if end := r.settled(ctx, round, patch, "the working tree changed while CodeRabbit was reviewing it, so the review doesn't cover the change"); end != nil {
			return "", end
		}
		round.Verdict = "clean"
		return "", &ending{outcome: task.ReadyForPR, reason: "every check passed and the CodeRabbit review was clean",
			withPatch: true, patch: patch, files: files}
	}
	round.Verdict = fmt.Sprintf("%d blocking findings", len(blocking))
	return r.followUp(r.prompts().reviewFeedback(blocking)), nil
}

// unreviewed ends a task whose change passed its checks with no CodeRabbit
// review to cover it, for reason. It carries the patch the checks passed,
// which goes up as a draft for the owner.
func unreviewed(reason string, patch []byte, files []string) *ending {
	return &ending{outcome: task.Unreviewed, reason: reason, withPatch: true, patch: patch, files: files}
}

// settled ends the task, or returns nil when the tree is still what was
// packaged as patch, with no protected path changed. why says what a tree
// that moved means for the change.
func (r *runner) settled(ctx context.Context, round *task.Round, patch []byte, why string) *ending {
	after, _, err := r.repo.Patch(ctx, r.res.BaseSHA)
	if err != nil {
		round.Verdict = "could not package the change"
		return stop(task.Failed, "package the change after review: "+err.Error())
	}
	_, hits, err := r.inspect(ctx)
	if err != nil {
		round.Verdict = "could not read the working tree"
		return stop(task.Failed, "read changes after review: "+err.Error())
	}
	if !bytes.Equal(after, patch) || len(hits) > 0 {
		round.Verdict = "tree changed during review"
		return stopWithPatch(task.NeedsHuman, why)
	}
	return nil
}

// review runs the CodeRabbit review. When the account has used its reviews
// for now, the CLI refuses one, marks the refusal recoverable and says how
// long to wait. Then the review waits that long and tries again, up to
// maxReviewWaits times, as long as the wait keeps the run within its time
// budget. A refusal costs no review, and failing the run instead would make
// a retry repeat all the agent's work. The log holds every attempt.
func (r *runner) review(ctx context.Context) (coderabbit.Result, error) {
	var raw []byte
	for waits := 0; ; waits++ {
		res, err := r.d.Reviewer.Review(ctx, r.p.Checkout, r.res.BaseSHA, r.repo.Env()...)
		if len(raw) > 0 && !bytes.HasSuffix(raw, []byte("\n")) {
			raw = append(raw, '\n')
		}
		raw = append(raw, res.Raw...)
		res.Raw = raw
		wait, refused := res.RateLimited()
		if err != nil || !refused || waits == maxReviewWaits {
			return res, err
		}
		wait += reviewWaitMargin
		if r.d.Now().Sub(r.res.StartedAt)+wait > r.t.Budget.Duration() {
			return res, nil
		}
		if err := r.sleep(ctx, wait); err != nil {
			return res, err
		}
	}
}

func (r *runner) sleep(ctx context.Context, d time.Duration) error {
	if r.d.Sleep != nil {
		return r.d.Sleep(ctx, d)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// followUp adds what every fix-round prompt of a resolve task needs.
func (r *runner) followUp(prompt string) string {
	if r.t.Kind == task.KindResolve {
		return prompt + ThreadReminder
	}
	return prompt
}

// secrets lists the changed files that gained a credential, comparing each
// file on disk with its version at base.
func (r *runner) secrets(ctx context.Context, changed []string) ([]string, error) {
	var found []string
	for _, p := range changed {
		after, ok, err := readTreeFile(r.p.Checkout, p)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		before, err := r.repo.Blob(ctx, r.res.BaseSHA, p)
		if err != nil {
			return nil, err
		}
		if rules := secretscan.Added(before, after); len(rules) > 0 {
			found = append(found, p+" ("+strings.Join(rules, ", ")+")")
		}
	}
	return found, nil
}

// symlinks lists the changed paths that are symlinks in the checkout.
func symlinks(root string, changed []string) []string {
	var links []string
	for _, p := range changed {
		if info, err := os.Lstat(filepath.Join(root, filepath.FromSlash(p))); err == nil && info.Mode()&fs.ModeSymlink != 0 {
			links = append(links, p)
		}
	}
	return links
}

// readTreeFile reads a file in the checkout, or a symlink's target, without
// following links. ok is false when nothing scannable is there.
func readTreeFile(root, rel string) (b []byte, ok bool, err error) {
	abs := filepath.Join(root, filepath.FromSlash(rel))
	info, err := os.Lstat(abs)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, false, nil
	case err != nil:
		return nil, false, err
	case info.Mode()&fs.ModeSymlink != 0:
		target, err := os.Readlink(abs)
		return []byte(target), err == nil, err
	case info.Mode().IsRegular():
		b, err := os.ReadFile(abs)
		return b, err == nil, err
	}
	return nil, false, nil
}

// threadOutcomes pairs each of a resolve task's threads with the agent's
// latest answer to it. The answer is the agent's claim, so a thread needs a
// person when the agent never answered it, gave a verdict it doesn't have,
// turned it down without saying why, or says it fixed it in a run that
// changed nothing.
func (r *runner) threadOutcomes() []task.ThreadOutcome {
	out := make([]task.ThreadOutcome, 0, len(r.t.PR.Threads))
	for _, th := range r.t.PR.Threads {
		o := r.outcome(th.ID, "thread")
		o.CommentID = th.CommentID
		out = append(out, o)
	}
	return out
}

// checkOutcomes pairs each of a resolve task's failing checks with the
// agent's latest answer to it, as threadOutcomes does threads.
func (r *runner) checkOutcomes() []task.ThreadOutcome {
	var out []task.ThreadOutcome
	for _, c := range r.t.PR.Checks {
		out = append(out, r.outcome(c.ID, "check"))
	}
	return out
}

// outcome is the agent's latest answer to the thread or check id, of kind.
func (r *runner) outcome(id, kind string) task.ThreadOutcome {
	var a agy.ThreadReport
	ok := false
	for _, answer := range r.threads {
		if answer.ID == id {
			a, ok = answer, true
		}
	}
	o := task.ThreadOutcome{ID: id, Verdict: a.Verdict, Note: a.Note}
	switch {
	case !ok:
		o.Verdict, o.Note = task.VerdictNeedsPerson, "the agent did not answer this "+kind
	case a.Verdict != task.VerdictFixed && a.Verdict != task.VerdictInvalid && a.Verdict != task.VerdictNeedsPerson:
		o.Verdict, o.Note = task.VerdictNeedsPerson, "the agent's answer to this "+kind+" was not one it may give"
	case a.Verdict == task.VerdictFixed && r.res.Patch == "":
		o.Verdict, o.Note = task.VerdictNeedsPerson, "the agent said it fixed this "+kind+", but the run changed nothing"
	case a.Verdict != task.VerdictFixed && strings.TrimSpace(a.Note) == "":
		o.Verdict, o.Note = task.VerdictNeedsPerson, "the agent turned this "+kind+" down without saying why"
	}
	return o
}

// inspect lists what changed against base and which of it is protected, by
// git and by the on-disk fingerprints together.
func (r *runner) inspect(ctx context.Context) (changed, protected []string, err error) {
	if changed, err = r.repo.Changed(ctx, r.res.BaseSHA); err != nil {
		return nil, nil, err
	}
	now, err := snapshot(r.p.Checkout, r.cfg.AllProtected())
	if err != nil {
		return nil, nil, err
	}
	seen := map[string]bool{}
	for _, p := range append(r.cfg.Protected(changed), differences(r.protected, now)...) {
		if !seen[p] {
			seen[p] = true
			protected = append(protected, p)
		}
	}
	sort.Strings(protected)
	return changed, protected, nil
}

// checks runs the repo checks in order and stops at the first failure.
func (r *runner) checks(ctx context.Context, round *task.Round) (*repoconfig.Check, string) {
	for _, ch := range r.cfg.Checks {
		timeout := time.Duration(ch.Timeout)
		if timeout == 0 {
			timeout = defaultCheckTimeout
		}
		logName := fmt.Sprintf("round-%d-%s.log", round.N, ch.Name)
		started := r.d.Now()
		err := r.exec(ctx, ch.Command, timeout, logName)
		round.Checks = append(round.Checks, task.CheckResult{
			Name: ch.Name, OK: err == nil, Seconds: r.d.Now().Sub(started).Seconds(), Log: "logs/" + logName,
		})
		if err != nil {
			failed := ch
			return &failed, r.tail(logName)
		}
	}
	return nil, ""
}

// clone checks out branch, and gives up once it has taken cloneTimeout.
func (r *runner) clone(ctx context.Context, branch string) error {
	errSlow := fmt.Errorf("the clone took longer than %s", r.cloneTimeout)
	ctx, cancel := context.WithTimeoutCause(ctx, r.cloneTimeout, errSlow)
	defer cancel()
	err := r.d.Clone(ctx, r.cfg.CloneURL, branch, r.repo)
	if err != nil && errors.Is(context.Cause(ctx), errSlow) {
		return fmt.Errorf("%w: %v", errSlow, err)
	}
	return err
}

// exec runs a setup command or a check with a scrubbed environment, pointed
// at the trusted git directory.
func (r *runner) exec(ctx context.Context, argv []string, timeout time.Duration, logName string) error {
	f, err := os.OpenFile(filepath.Join(r.p.Out, "logs", logName), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	env := proc.CleanEnv(append(envList(r.cfg.Env), r.repo.Env()...)...)
	if r.cfg.SandboxChecks {
		// execute made sure it can, before anything ran.
		wrapped, err := r.d.Sandbox(argv)
		if err != nil {
			return err
		}
		argv = wrapped
	}
	return r.d.Exec(ctx, r.p.Checkout, env, argv, f)
}

func (r *runner) tail(logName string) string {
	b, err := os.ReadFile(filepath.Join(r.p.Out, "logs", logName))
	if err != nil {
		return "(log unavailable)"
	}
	if len(b) > logTailBytes {
		b = b[len(b)-logTailBytes:]
	}
	return string(b)
}

func (r *runner) instructionFiles() []string {
	var present []string
	for _, f := range r.cfg.InstructionFiles {
		if info, err := os.Lstat(filepath.Join(r.p.Checkout, f)); err == nil && info.Mode().IsRegular() {
			present = append(present, f)
		}
	}
	return present
}

func (r *runner) writeLog(name string, b []byte) {
	_ = os.WriteFile(filepath.Join(r.p.Out, "logs", name), b, 0o600)
}

// finishWithPatch writes change.patch before finishing, so a person can
// inspect what the agent did whatever the outcome. A publishable ending
// brings the patch that was verified; any other packages the tree as it is
// now.
func (r *runner) finishWithPatch(ctx context.Context, end ending) task.Result {
	o, reason := end.outcome, end.reason
	if ctx.Err() != nil {
		return r.finish(task.Failed, "canceled: "+ctx.Err().Error())
	}
	patch, files, err := end.patch, end.files, error(nil)
	if patch == nil {
		patch, files, err = r.repo.Patch(ctx, r.res.BaseSHA)
	}
	if err == nil && len(patch) > 0 {
		// The patch stays on this machine, but it still mustn't hold a
		// credential: nothing the worker writes should.
		found, serr := r.secrets(ctx, files)
		switch {
		case serr != nil:
			err = fmt.Errorf("scan for credentials: %w", serr)
		case len(found) > 0:
			if o.Publishable() {
				o = task.NeedsHuman
			}
			return r.finish(o, reason+"; the patch was not written, because the change adds what looks like a credential: "+strings.Join(found, "; "))
		}
	}
	switch {
	case err != nil:
		reason += "; packaging the patch failed: " + err.Error()
		if o.Publishable() {
			o = task.Failed
		}
	case len(patch) == 0 && o.Publishable():
		o, reason = task.Failed, "the verified change produced an empty patch"
	case len(patch) > 0:
		// The patch is what gets published, so check it last of all.
		if hits := r.cfg.Protected(files); len(hits) > 0 && o.Publishable() {
			o, reason = task.NeedsHuman, "the patch touches protected paths: "+strings.Join(hits, ", ")
		}
		if links := symlinks(r.p.Checkout, files); len(links) > 0 && o.Publishable() {
			o, reason = task.NeedsHuman, "the patch adds symlinks: "+strings.Join(links, ", ")
		}
		if werr := writeAtomic(filepath.Join(r.p.Out, "change.patch"), patch); werr != nil {
			reason += "; writing the patch failed: " + werr.Error()
			if o.Publishable() {
				o = task.Failed
			}
		} else {
			r.res.Patch = "change.patch"
			r.res.FilesChanged = files
		}
	}
	return r.finish(o, reason)
}

func (r *runner) finish(o task.Outcome, reason string) task.Result {
	r.res.Outcome, r.res.Reason, r.res.FinishedAt = o, reason, r.d.Now()
	if r.t.PR != nil {
		r.res.Threads, r.res.FailedChecks = r.threadOutcomes(), r.checkOutcomes()
	}
	b, err := json.MarshalIndent(r.res, "", "  ")
	if err == nil {
		err = writeAtomic(filepath.Join(r.p.Out, "result.json"), append(b, '\n'))
	}
	r.writeErr = err
	return r.res
}

// writeAtomic writes through a temporary file and a rename, so a reader never
// sees a half-written result.
func writeAtomic(path string, b []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+"-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, werr := f.Write(b)
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Chmod(tmp, 0o600)
	}
	if werr == nil {
		werr = os.Rename(tmp, path)
	}
	if werr != nil {
		_ = os.Remove(tmp)
	}
	return werr
}

// snapshot fingerprints every file under the protected directories, and each
// protected file, straight off disk. Git alone can't be trusted for this: an
// agent can hide a file from it with a .gitignore. "**/name" patterns are left
// to the git-based check and the final check on the patch.
func snapshot(root string, patterns []string) (map[string]string, error) {
	fp := map[string]string{}
	add := func(abs string) error {
		rel, err := filepath.Rel(root, abs)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		info, err := os.Lstat(abs)
		if err != nil {
			return err
		}
		switch {
		case info.Mode()&fs.ModeSymlink != 0:
			target, err := os.Readlink(abs)
			if err != nil {
				return err
			}
			fp[rel] = "link:" + target
		case info.Mode().IsRegular():
			b, err := os.ReadFile(abs)
			if err != nil {
				return err
			}
			sum := sha256.Sum256(b)
			fp[rel] = "file:" + hex.EncodeToString(sum[:])
		default:
			fp[rel] = "other:" + info.Mode().String()
		}
		return nil
	}
	for _, pattern := range patterns {
		if strings.HasPrefix(pattern, "**/") {
			continue
		}
		abs := filepath.Join(root, filepath.FromSlash(strings.TrimSuffix(pattern, "/")))
		info, err := os.Lstat(abs)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			if err := add(abs); err != nil {
				return nil, err
			}
			continue
		}
		err = filepath.WalkDir(abs, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				return nil
			}
			return add(path)
		})
		if err != nil {
			return nil, err
		}
	}
	return fp, nil
}

// differences lists the paths that were added, removed or changed.
func differences(before, after map[string]string) []string {
	var out []string
	for p, v := range after {
		if before[p] != v {
			out = append(out, p)
		}
	}
	for p := range before {
		if _, ok := after[p]; !ok {
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return out
}

func short(sha string) string {
	if len(sha) > 8 {
		return sha[:8]
	}
	return sha
}

func envList(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	env := make([]string, 0, len(keys))
	for _, k := range keys {
		env = append(env, k+"="+m[k])
	}
	return env
}

// execCommand runs argv without a shell, in its own process group. A timeout
// kills the whole group, and so does a normal exit, so nothing a check started
// (a preview server, say) outlives it.
func execCommand(ctx context.Context, dir string, env, argv []string, log io.Writer) error {
	if len(argv) == 0 {
		return errors.New("empty command")
	}
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir = dir
	cmd.Env = env
	if log == nil {
		log = io.Discard
	}
	cmd.Stdout, cmd.Stderr = log, log
	proc.Group(cmd, 10*time.Second)
	err := cmd.Run()
	proc.KillGroup(cmd)
	return err
}
