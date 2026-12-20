// Package turn assembles agent prompts, executes agy turns with per-turn
// wall-clock ceilings, handles bounded continuation retries and single
// soft-denial recovery, and tracks per-conversation token deltas. It trusts
// nothing the agent reports: the caller verifies the working tree after every
// turn.
package turn

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/agy"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

// Agent makes the change, and says which model it makes it with.
type Agent interface {
	Run(ctx context.Context, dir, prompt, conversationID string) (agy.Run, error)
	Resolve(ctx context.Context, dir string) (agy.Model, error)
}

// turnAgent is implemented by Agent adapters (such as agy.Runner) that stream
// live step breadcrumbs and accept a per-turn wall-clock ceiling.
type turnAgent interface {
	RunTurn(ctx context.Context, dir, prompt, conversationID string, maxDuration time.Duration, steps io.Writer) (agy.Run, error)
}

// turnOptsAgent is implemented by Agent adapters (such as agy.Runner) that
// accept RunTurnOpts with live step and token progress callbacks.
type turnOptsAgent interface {
	RunTurnOpts(ctx context.Context, dir, prompt, conversationID string, opts agy.TurnOpts) (agy.Run, error)
}

// MaxContinuations is the most in-round continuation retries after transient
// mid-turn failures before the round fails.
const MaxContinuations = 3

var continuationBackoff = [MaxContinuations]time.Duration{
	5 * time.Second,
	15 * time.Second,
	45 * time.Second,
}

// Outcome is the result of running one agent round, including any bounded
// continuation retries and optional soft-denial recovery.
type Outcome struct {
	Run                 agy.Run
	Summary             string
	Threads             []agy.ThreadReport
	HasThreads          bool
	LastContextTokens   int64
	TimeBudgetExceeded  bool
	TimeBudgetReason    string
	TokenBudgetExceeded bool
	TokenBudgetReason   string
	FailReason          string
	Canceled            bool
}

// Runner executes agy turns for one task against a checkout directory.
type Runner struct {
	Agent      Agent
	Task       task.Task
	Config     repoconfig.Config
	Checkout   string
	StateDir   string
	OutDir     string
	StartedAt  time.Time
	Now        func() time.Time
	Sleep      func(ctx context.Context, d time.Duration) error
	Prompts    func() Prompts
	TreeIntact func(ctx context.Context) bool
	Usage      *UsageTracker

	TotalTokens    func() int64
	BudgetTokens   func() int64
	OnBeginRound   func(n int, conv, logRel string)
	OnProgress     func(force bool, fn func(*task.Progress))
	OnStepProgress func(tp agy.TurnProgress, conv string, baseUsage map[string]agy.Usage)
	OnTurnRecorded func(delta agy.Usage, hasDelta bool, conv string)
	OnClearIntra   func()
}

// ResolveModel asks agy which model the rounds run on, in the task's state
// directory rather than the checkout so nothing the repository holds is read.
// An error is logged to model.log and never stops a run.
func (r *Runner) ResolveModel(ctx context.Context) *task.Model {
	m, err := r.Agent.Resolve(ctx, r.StateDir)
	if err != nil {
		r.writeLog("model.log", []byte(err.Error()+"\n"))
		return nil
	}
	return &task.Model{ID: m.ID, Label: m.Label, Effort: m.Effort}
}

// FollowUp appends the resolve or sync reminder to a fix-round prompt when the
// task kind calls for one.
func (r *Runner) FollowUp(prompt string) string {
	return FollowUp(r.Task, prompt)
}

// RunRound executes one agent turn with its prompt, bounded continuation
// retries, and at most one soft-denial recovery turn. It updates round's
// timing, status, token usage, and denied-tool records in place.
func (r *Runner) RunRound(ctx context.Context, round *task.Round, prompt string, conversation *string) Outcome {
	started := r.now()
	rem, reason := r.Ceiling(started)
	if reason != "" {
		round.Verdict = "time budget spent"
		return Outcome{TimeBudgetExceeded: true, TimeBudgetReason: reason}
	}
	r.writeLog(fmt.Sprintf("prompt-%d.txt", round.N), []byte(prompt))
	stepName := fmt.Sprintf("agent-%d.steps.log", round.N)
	stepFile, serr := r.openLog(stepName)
	var stepWriter io.Writer
	if serr == nil {
		stepWriter = stepFile
		defer stepFile.Close()
		round.AgentLog = layout.LogsDir + "/" + stepName
		if round.ContextReset {
			_, _ = fmt.Fprintf(stepFile, "--- context-reset fresh conversation (context_tokens >= reset_context_tokens=%d) ---\n", r.Task.Budget.ResetContext())
		}
	}
	if r.OnBeginRound != nil {
		r.OnBeginRound(round.N, *conversation, round.AgentLog)
	}
	rem, reason = r.Ceiling(r.now())
	if reason != "" {
		round.Verdict = "time budget spent"
		return Outcome{TimeBudgetExceeded: true, TimeBudgetReason: reason}
	}
	remTokens, tokReason := r.TokenCeiling()
	if tokReason != "" {
		round.Verdict = "token budget spent"
		return Outcome{TokenBudgetExceeded: true, TokenBudgetReason: tokReason}
	}
	res, err := r.callAgent(ctx, prompt, *conversation, rem, remTokens, stepWriter)
	round.AgentSeconds = r.now().Sub(started).Seconds()
	r.writeLog(fmt.Sprintf("agent-%d.json", round.N), res.Stdout)
	r.writeLog(fmt.Sprintf("agent-%d.stderr.log", round.N), []byte(res.Stderr))
	if err != nil {
		r.clearIntra()
		round.Verdict = "agent failed to run"
		return Outcome{Run: res, FailReason: "agent: " + err.Error()}
	}
	out := Outcome{Run: res}
	r.recordTurn(round, res, conversation, &out)
	if res.TokenBudgetExceeded {
		round.Verdict = "token budget spent"
		out.TokenBudgetExceeded = true
		out.TokenBudgetReason = fmt.Sprintf("the agent exceeded the task's %d token budget mid-turn (%s)", r.Task.Budget.Tokens(), res.Problem())
		return out
	}

	consecStalls := 0
	if res.Stalled > 0 {
		consecStalls = 1
	}
	for cont := 1; cont <= MaxContinuations && r.canContinue(ctx, res); cont++ {
		nextRun, budgetReason, tokStopReason, cerr := r.continueTurn(ctx, round, cont, continuationBackoff[cont-1], conversation, stepFile, stepWriter, &out)
		if cerr != nil {
			if ctx.Err() != nil {
				return Outcome{Run: res, Canceled: true}
			}
			round.Verdict = "continuation failed"
			out.FailReason = cerr.Error()
			return out
		}
		if budgetReason != "" {
			out.TimeBudgetExceeded = true
			out.TimeBudgetReason = budgetReason
			return out
		}
		if tokStopReason != "" {
			out.TokenBudgetExceeded = true
			out.TokenBudgetReason = tokStopReason
			return out
		}
		res = nextRun
		out.Run = res
		if res.Stalled == 0 {
			consecStalls = 0
			continue
		}
		consecStalls++
		if consecStalls >= 2 {
			break
		}
	}
	if r.canRecoverDenial(ctx, res) {
		recStart := r.now()
		rem, reason = r.Ceiling(recStart)
		if reason != "" {
			round.Verdict = "time budget spent"
			out.TimeBudgetExceeded = true
			out.TimeBudgetReason = reason
			return out
		}
		remTokens, _ := r.TokenCeiling()
		denied := slices.Clone(res.Denied)
		deniedDetails := slices.Clone(res.DeniedDetails)
		recPrompt := r.FollowUp(r.prompts().DenialRecovery(denied, deniedDetails, r.Checkout, r.Config, prompt))
		r.writeLog(fmt.Sprintf("prompt-%d-denial.txt", round.N), []byte(recPrompt))
		recName := fmt.Sprintf("agent-%d-denial.steps.log", round.N)
		recSteps, rerr := r.openLog(recName)
		recWriter := stepWriter
		recLog := round.AgentLog
		if rerr == nil {
			defer recSteps.Close()
			recWriter = recSteps
			recLog = layout.LogsDir + "/" + recName
			if stepFile != nil {
				_, _ = fmt.Fprintf(stepFile, "--- denial-recovery conversation=%s denied=%s ---\n", *conversation, strings.Join(denied, ","))
				recWriter = io.MultiWriter(stepFile, recSteps)
			}
		}
		r.updateProgress(true, func(p *task.Progress) {
			p.AgentReason = "recovering after tool denial"
			p.ActiveLog = recLog
		})
		rem, reason = r.Ceiling(r.now())
		if reason != "" {
			round.Verdict = "time budget spent"
			out.TimeBudgetExceeded = true
			out.TimeBudgetReason = reason
			return out
		}
		res, err = r.callAgent(ctx, recPrompt, *conversation, rem, remTokens, recWriter)
		round.AgentSeconds += r.now().Sub(recStart).Seconds()
		r.writeLog(fmt.Sprintf("agent-%d-denial.json", round.N), res.Stdout)
		r.writeLog(fmt.Sprintf("agent-%d-denial.stderr.log", round.N), []byte(res.Stderr))
		if err != nil {
			r.clearIntra()
			round.Verdict = "agent failed to run"
			out.Run = res
			out.FailReason = "agent: " + err.Error()
			return out
		}
		out.Run = res
		r.recordTurn(round, res, conversation, &out)
	}

	if res.TimedOut > 0 {
		round.Verdict = "time budget spent"
		out.TimeBudgetExceeded = true
		out.TimeBudgetReason = fmt.Sprintf("the run exceeded its %s time budget (%s)", r.Task.Budget.Duration(), res.Problem())
		return out
	}
	if res.TokenBudgetExceeded {
		round.Verdict = "token budget spent"
		out.TokenBudgetExceeded = true
		out.TokenBudgetReason = fmt.Sprintf("the agent exceeded the task's %d token budget mid-turn (%s)", r.Task.Budget.Tokens(), res.Problem())
		return out
	}
	if problem := res.Problem(); problem != "" {
		round.Verdict = "agent run untrusted: " + problem
		fail := round.Verdict
		if len(res.Denied) > 0 {
			fail += "; agy denied " + strings.Join(res.Denied, ", ")
		}
		out.FailReason = fail
		return out
	}
	return out
}

// TokenCeiling returns the remaining effective budget tokens before a turn
// starts, or a non-empty stop reason once the task's max_tokens is spent.
func (r *Runner) TokenCeiling() (int64, string) {
	budget := r.Task.Budget.Tokens()
	spent := r.budgetTokens()
	if rem := budget - spent; rem > 0 {
		return rem, ""
	}
	return 0, fmt.Sprintf("the agent used %d tokens, and the task's budget is %d", spent, budget)
}

// Ceiling returns the remaining wall-clock budget before a turn starts, or a
// non-empty stop reason once the task's max_duration has been spent.
func (r *Runner) Ceiling(now time.Time) (time.Duration, string) {
	budget := r.Task.Budget.Duration()
	took := now.Sub(r.StartedAt)
	if rem := budget - took; rem > 0 {
		return rem, ""
	}
	return 0, fmt.Sprintf("the run exceeded its %s time budget (%s elapsed)", budget, took.Round(time.Second))
}

func (r *Runner) continueTurn(ctx context.Context, round *task.Round, cont int, backoff time.Duration, conversation *string, stepFile *os.File, stepWriter io.Writer, out *Outcome) (agy.Run, string, string, error) {
	rem, reason := r.Ceiling(r.now())
	if reason != "" {
		round.Verdict = "time budget spent"
		return agy.Run{}, reason, "", nil
	}
	remTokens, tokReason := r.TokenCeiling()
	if tokReason != "" {
		round.Verdict = "token budget spent"
		return agy.Run{}, "", tokReason, nil
	}
	if backoff >= rem {
		round.Verdict = "time budget spent"
		budget := r.Task.Budget.Duration()
		took := r.now().Sub(r.StartedAt)
		return agy.Run{}, fmt.Sprintf("the run exceeded its %s time budget (%s elapsed)", budget, took.Round(time.Second)), "", nil
	}
	if backoff > 0 {
		if err := r.sleep(ctx, backoff); err != nil {
			return agy.Run{}, "", "", err
		}
	}
	contStart := r.now()
	rem, reason = r.Ceiling(contStart)
	if reason != "" {
		round.Verdict = "time budget spent"
		return agy.Run{}, reason, "", nil
	}
	contPrompt := r.FollowUp(r.prompts().Continuation())
	r.writeLog(fmt.Sprintf("prompt-%d-cont-%d.txt", round.N, cont), []byte(contPrompt))
	contName := fmt.Sprintf("agent-%d-cont-%d.steps.log", round.N, cont)
	contSteps, cerr := r.openLog(contName)
	contWriter := stepWriter
	contLog := round.AgentLog
	if cerr == nil {
		defer contSteps.Close()
		contWriter = contSteps
		contLog = layout.LogsDir + "/" + contName
		if stepFile != nil {
			_, _ = fmt.Fprintf(stepFile, "--- continuation conversation=%s turn=%d ---\n", *conversation, cont)
			contWriter = io.MultiWriter(stepFile, contSteps)
		}
	}
	r.updateProgress(true, func(p *task.Progress) {
		p.AgentReason = fmt.Sprintf("continuing stalled turn %d", cont)
		p.ActiveLog = contLog
	})
	rem, reason = r.Ceiling(r.now())
	if reason != "" {
		round.Verdict = "time budget spent"
		return agy.Run{}, reason, "", nil
	}
	nextRun, err := r.callAgent(ctx, contPrompt, *conversation, rem, remTokens, contWriter)
	round.AgentSeconds += r.now().Sub(contStart).Seconds()
	r.writeLog(fmt.Sprintf("agent-%d-cont-%d.json", round.N, cont), nextRun.Stdout)
	r.writeLog(fmt.Sprintf("agent-%d-cont-%d.stderr.log", round.N, cont), []byte(nextRun.Stderr))
	if err != nil {
		r.clearIntra()
		return agy.Run{}, "", "", fmt.Errorf("agent: %w", err)
	}
	r.recordTurn(round, nextRun, conversation, out)
	if nextRun.TokenBudgetExceeded {
		round.Verdict = "token budget spent"
		return nextRun, "", fmt.Sprintf("the agent exceeded the task's %d token budget mid-turn (%s)", r.Task.Budget.Tokens(), nextRun.Problem()), nil
	}
	return nextRun, "", "", nil
}

func (r *Runner) canContinue(ctx context.Context, res agy.Run) bool {
	transient := res.ExitCode != 0 || res.Envelope.Status == "ERROR" || res.Stalled > 0
	if !transient || res.TimedOut > 0 || res.TokenBudgetExceeded || len(res.Denied) > 0 || res.Envelope.ConversationID == "" {
		return false
	}
	if r.budgetTokens() >= r.Task.Budget.Tokens() || r.now().Sub(r.StartedAt) >= r.Task.Budget.Duration() {
		return false
	}
	if r.TreeIntact == nil {
		return true
	}
	return r.TreeIntact(ctx)
}

func (r *Runner) canRecoverDenial(ctx context.Context, res agy.Run) bool {
	noOutput := !res.Envelope.HasStructuredOutput()
	ok := res.ExitCode == 0 && res.Stalled == 0 && res.TimedOut == 0 && !res.TokenBudgetExceeded && res.Envelope.Status == "SUCCESS"
	if !ok || !noOutput || len(res.Denied) == 0 || res.Envelope.ConversationID == "" || res.Envelope.Usage == nil {
		return false
	}
	if r.budgetTokens() >= r.Task.Budget.Tokens() || r.now().Sub(r.StartedAt) >= r.Task.Budget.Duration() {
		return false
	}
	if r.TreeIntact == nil {
		return true
	}
	return r.TreeIntact(ctx)
}

func (r *Runner) callAgent(ctx context.Context, prompt, conv string, maxDur time.Duration, maxTokens int64, steps io.Writer) (agy.Run, error) {
	if ta, ok := r.Agent.(turnOptsAgent); ok {
		var baseUsage map[string]agy.Usage
		if r.Usage != nil {
			baseUsage = r.Usage.Snapshot()
		}
		return ta.RunTurnOpts(ctx, r.Checkout, prompt, conv, agy.TurnOpts{
			MaxDuration: maxDur,
			MaxTokens:   maxTokens,
			Steps:       steps,
			OnProgress: func(tp agy.TurnProgress) {
				if r.OnStepProgress != nil {
					r.OnStepProgress(tp, conv, baseUsage)
				}
			},
		})
	}
	if ta, ok := r.Agent.(turnAgent); ok {
		return ta.RunTurn(ctx, r.Checkout, prompt, conv, maxDur, steps)
	}
	return r.Agent.Run(ctx, r.Checkout, prompt, conv)
}

func (r *Runner) recordTurn(round *task.Round, res agy.Run, conversation *string, out *Outcome) {
	if res.Envelope.ConversationID != "" {
		round.ConversationID = res.Envelope.ConversationID
		*conversation = res.Envelope.ConversationID
	}
	round.AgentStatus = res.Envelope.Status
	round.AgentOutcome = res.Report.Outcome
	round.DeniedTools = appendUnique(round.DeniedTools, res.Denied...)
	if res.ContextTokens > 0 {
		round.ContextTokens = res.ContextTokens
		out.LastContextTokens = res.ContextTokens
	}
	var delta agy.Usage
	hasDelta := false
	if u := res.Envelope.Usage; u != nil {
		hasDelta = true
		if r.Usage == nil {
			r.Usage = &UsageTracker{}
		}
		convID := res.Envelope.ConversationID
		if convID == "" {
			convID = *conversation
		}
		if res.UsageIsTurnDelta {
			delta = r.Usage.AddDelta(convID, *u)
		} else {
			delta = r.Usage.Delta(convID, res.Envelope.NumTurns, *u)
		}
		deltaUsage := TaskUsageFromAgy(delta)
		round.Tokens += delta.TotalTokens
		round.Usage = AddTaskUsage(round.Usage, deltaUsage)
	}
	if r.OnTurnRecorded != nil {
		r.OnTurnRecorded(delta, hasDelta, *conversation)
	}
	if res.Report.Summary != "" {
		out.Summary = res.Report.Summary
	}
	if res.Envelope.Status == "SUCCESS" && res.Problem() == "" {
		out.Threads = slices.Clone(res.Report.Threads)
		out.HasThreads = true
	}
}

func (r *Runner) prompts() Prompts {
	if r.Prompts != nil {
		return r.Prompts()
	}
	return Prompts{}
}

func (r *Runner) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

func (r *Runner) sleep(ctx context.Context, d time.Duration) error {
	if r.Sleep != nil {
		return r.Sleep(ctx, d)
	}
	tm := time.NewTimer(d)
	defer tm.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-tm.C:
		return nil
	}
}

func (r *Runner) totalTokens() int64 {
	if r.TotalTokens != nil {
		return r.TotalTokens()
	}
	return 0
}

func (r *Runner) budgetTokens() int64 {
	if r.BudgetTokens != nil {
		return r.BudgetTokens()
	}
	return r.totalTokens()
}

func (r *Runner) updateProgress(force bool, fn func(*task.Progress)) {
	if r.OnProgress != nil {
		r.OnProgress(force, fn)
	}
}

func (r *Runner) clearIntra() {
	if r.OnClearIntra != nil {
		r.OnClearIntra()
	}
}

func (r *Runner) openLog(name string) (*os.File, error) {
	return os.OpenFile(filepath.Join(r.OutDir, layout.LogsDir, name), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, layout.FileMode)
}

func (r *Runner) writeLog(name string, b []byte) {
	if r.OutDir == "" {
		return
	}
	_ = os.WriteFile(filepath.Join(r.OutDir, layout.LogsDir, name), b, layout.FileMode)
}

func appendUnique(dst []string, more ...string) []string {
	for _, s := range more {
		if !slices.Contains(dst, s) {
			dst = append(dst, s)
		}
	}
	return dst
}
