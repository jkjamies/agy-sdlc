// Package run executes one task. It checks out the repo, lets the agent make
// the change, verifies it with the repo's own checks and a CodeRabbit review,
// and sends failures back to the same agent conversation a bounded number of
// times. The agent only edits; every decision about the change is made here.
package run

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/agy"
	"github.com/jkjamies/agy-sdlc/internal/coderabbit"
	"github.com/jkjamies/agy-sdlc/internal/gitx"
	"github.com/jkjamies/agy-sdlc/internal/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/task"
)

// Agent makes the change.
type Agent interface {
	Run(ctx context.Context, dir, prompt, conversationID string) (agy.Run, error)
}

// Reviewer reviews the working tree against a base commit.
type Reviewer interface {
	Review(ctx context.Context, dir, baseSHA string) (coderabbit.Result, error)
}

// Deps are the effects the loop needs. Tests replace them.
type Deps struct {
	Agent    Agent
	Reviewer Reviewer
	Clone    func(ctx context.Context, url, branch, dir string) error
	HeadSHA  func(ctx context.Context, dir string) (string, error)
	Changed  func(ctx context.Context, dir string) ([]string, error)
	Patch    func(ctx context.Context, dir, base string) ([]byte, []string, error)
	Exec     func(ctx context.Context, dir string, env, argv []string, log io.Writer) error
	Now      func() time.Time
}

// DefaultDeps wires the real git, process and clock implementations.
func DefaultDeps(agent Agent, reviewer Reviewer) Deps {
	return Deps{
		Agent:    agent,
		Reviewer: reviewer,
		Clone:    gitx.Clone,
		HeadSHA:  gitx.HeadSHA,
		Changed:  gitx.Changed,
		Patch:    gitx.Patch,
		Exec:     execCommand,
		Now:      time.Now,
	}
}

const (
	defaultCheckTimeout = 10 * time.Minute
	logTailBytes        = 8 * 1024
)

// Execute runs t in <workRoot>/<t.ID>, writes result.json, the patch and the
// logs to <workRoot>/<t.ID>/out, and returns the result.
func Execute(ctx context.Context, t task.Task, cfg repoconfig.Config, workRoot string, d Deps) task.Result {
	r := &runner{t: t, cfg: cfg, d: d}
	r.res = task.Result{TaskID: t.ID, StartedAt: d.Now()}
	taskDir := filepath.Join(workRoot, t.ID)
	r.out = filepath.Join(taskDir, "out")
	r.checkout = filepath.Join(taskDir, "repo")

	if err := os.RemoveAll(taskDir); err != nil {
		return r.finish(task.Failed, "clear work directory: "+err.Error())
	}
	if err := os.MkdirAll(filepath.Join(r.out, "logs"), 0o700); err != nil {
		return r.finish(task.Failed, "create work directory: "+err.Error())
	}
	return r.execute(ctx)
}

type runner struct {
	t        task.Task
	cfg      repoconfig.Config
	d        Deps
	res      task.Result
	out      string
	checkout string
}

func (r *runner) execute(ctx context.Context) task.Result {
	if err := r.d.Clone(ctx, r.cfg.CloneURL, r.t.BaseRef, r.checkout); err != nil {
		return r.finish(task.Failed, "checkout: "+err.Error())
	}
	base, err := r.d.HeadSHA(ctx, r.checkout)
	if err != nil {
		return r.finish(task.Failed, "read base commit: "+err.Error())
	}
	r.res.BaseSHA = base

	for i, argv := range r.cfg.Setup {
		if err := r.exec(ctx, argv, defaultCheckTimeout, fmt.Sprintf("setup-%d.log", i+1)); err != nil {
			return r.finish(task.Failed, fmt.Sprintf("setup `%s`: %v", strings.Join(argv, " "), err))
		}
	}

	prompt := Brief(r.t, r.cfg, r.checkout, r.instructionFiles())
	conversation := ""
	rounds := r.t.Budget.MaxFixRounds + 1
	for n := 1; n <= rounds; n++ {
		round := task.Round{N: n}
		next, end := r.round(ctx, &round, prompt, &conversation)
		r.res.Rounds = append(r.res.Rounds, round)
		if end != nil {
			if end.withPatch {
				return r.finishWithPatch(ctx, end.outcome, end.reason)
			}
			return r.finish(end.outcome, end.reason)
		}
		prompt = next
	}
	return r.finishWithPatch(ctx, task.NeedsHuman,
		fmt.Sprintf("the change still failed verification after %d fix rounds", r.t.Budget.MaxFixRounds))
}

// ending is how a round ended the task. withPatch packages the working tree
// so a person can inspect what the agent did.
type ending struct {
	outcome   task.Outcome
	reason    string
	withPatch bool
}

func stop(o task.Outcome, reason string) *ending { return &ending{outcome: o, reason: reason} }
func stopWithPatch(o task.Outcome, reason string) *ending {
	return &ending{outcome: o, reason: reason, withPatch: true}
}

// round runs the agent once and verifies the result. It returns the next
// prompt, or how the task ended. The caller records the round either way.
func (r *runner) round(ctx context.Context, round *task.Round, prompt string, conversation *string) (string, *ending) {
	// Keep exactly what the agent was told, for audit and debugging.
	r.writeLog(fmt.Sprintf("prompt-%d.txt", round.N), []byte(prompt))
	started := r.d.Now()
	run, err := r.d.Agent.Run(ctx, r.checkout, prompt, *conversation)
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
	round.Tokens = run.Envelope.Usage.TotalTokens
	r.res.TotalTokens += round.Tokens
	if run.Envelope.ConversationID != "" {
		*conversation = run.Envelope.ConversationID
	}
	if run.Report.Summary != "" {
		r.res.AgentSummary = run.Report.Summary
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

	changed, err := r.d.Changed(ctx, r.checkout)
	if err != nil {
		round.Verdict = "could not read the working tree"
		return "", stop(task.Failed, "read changes: "+err.Error())
	}
	round.FilesChanged = changed
	if hits := r.cfg.Protected(changed); len(hits) > 0 {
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
		return "", stop(task.NeedsHuman, "the agent finished without changing anything")
	}

	if failed, tail := r.checks(ctx, round); failed != nil {
		round.Verdict = fmt.Sprintf("check %s failed", failed.Name)
		return CheckFeedback(*failed, tail), nil
	}

	started = r.d.Now()
	review, err := r.d.Reviewer.Review(ctx, r.checkout, r.res.BaseSHA)
	r.res.ReviewsUsed++
	logName := fmt.Sprintf("review-%d.ndjson", round.N)
	r.writeLog(logName, review.Raw)
	summary := &task.Review{Log: "logs/" + logName, Seconds: r.d.Now().Sub(started).Seconds()}
	round.Review = summary
	if err != nil {
		round.Verdict = "review failed to run"
		return "", stop(task.Failed, "review: "+err.Error())
	}
	if why := review.Incomplete(); why != "" {
		// Not the agent's fault: the review itself can't be trusted, so it is
		// not fed back as something to fix.
		summary.Incomplete = why
		round.Verdict = "review incomplete"
		return "", stop(task.Failed, "CodeRabbit review incomplete: "+why)
	}
	blocking := review.Blocking(r.cfg.Blocking)
	summary.Blocking = len(blocking)
	summary.BySeverity = review.BySeverity()
	summary.Clean = len(blocking) == 0
	if summary.Clean {
		round.Verdict = "clean"
		return "", stopWithPatch(task.ReadyForPR, "every check passed and the CodeRabbit review was clean")
	}
	round.Verdict = fmt.Sprintf("%d blocking findings", len(blocking))
	return ReviewFeedback(blocking), nil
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

func (r *runner) exec(ctx context.Context, argv []string, timeout time.Duration, logName string) error {
	f, err := os.OpenFile(filepath.Join(r.out, "logs", logName), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return r.d.Exec(ctx, r.checkout, envList(r.cfg.Env), argv, f)
}

func (r *runner) tail(logName string) string {
	b, err := os.ReadFile(filepath.Join(r.out, "logs", logName))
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
		if _, err := os.Stat(filepath.Join(r.checkout, f)); err == nil {
			present = append(present, f)
		}
	}
	return present
}

func (r *runner) writeLog(name string, b []byte) {
	_ = os.WriteFile(filepath.Join(r.out, "logs", name), b, 0o600)
}

// finishWithPatch packages the working tree as change.patch before finishing,
// so a person can inspect what the agent did whatever the outcome.
func (r *runner) finishWithPatch(ctx context.Context, o task.Outcome, reason string) task.Result {
	patch, files, err := r.d.Patch(ctx, r.checkout, r.res.BaseSHA)
	switch {
	case err != nil:
		reason += "; packaging the patch failed: " + err.Error()
		if o == task.ReadyForPR {
			o = task.Failed
		}
	case len(patch) == 0 && o == task.ReadyForPR:
		o, reason = task.Failed, "the verified change produced an empty patch"
	case len(patch) > 0:
		if werr := os.WriteFile(filepath.Join(r.out, "change.patch"), patch, 0o600); werr != nil {
			reason += "; writing the patch failed: " + werr.Error()
			if o == task.ReadyForPR {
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
	if b, err := json.MarshalIndent(r.res, "", "  "); err == nil {
		_ = os.WriteFile(filepath.Join(r.out, "result.json"), append(b, '\n'), 0o600)
	}
	return r.res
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

// execCommand runs argv without a shell, in its own process group, so a
// timeout also stops anything it started, such as a preview server.
func execCommand(ctx context.Context, dir string, env, argv []string, log io.Writer) error {
	if len(argv) == 0 {
		return errors.New("empty command")
	}
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir = dir
	cmd.Env = append(cmd.Environ(), env...)
	var buf bytes.Buffer
	if log == nil {
		log = &buf
	}
	cmd.Stdout, cmd.Stderr = log, log
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 10 * time.Second
	return cmd.Run()
}
