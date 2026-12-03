package run

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jkjamies/agy-sdlc/internal/platform/agentrt"
	"github.com/jkjamies/agy-sdlc/internal/platform/coderabbit"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/worker/turn"
)

type progressTurnHookAgent struct {
	base   *fakeAgent
	onCall func(call int, opts agentrt.TurnOpts)
	calls  int
}

func (p *progressTurnHookAgent) Run(ctx context.Context, dir, prompt, conv string) (agentrt.Run, error) {
	return p.base.Run(ctx, dir, prompt, conv)
}

func (p *progressTurnHookAgent) Resolve(ctx context.Context, dir string) (agentrt.Model, error) {
	return p.base.Resolve(ctx, dir)
}

func (p *progressTurnHookAgent) RunTurnOpts(ctx context.Context, dir, prompt, conv string, opts agentrt.TurnOpts) (agentrt.Run, error) {
	p.calls++
	if p.onCall != nil {
		p.onCall(p.calls, opts)
	}
	return p.base.RunTurn(ctx, dir, prompt, conv, opts.MaxDuration, opts.Steps)
}

func readProgressFile(t *testing.T, path string) task.Progress {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read progress %s: %v", path, err)
	}
	var p task.Progress
	if err := json.Unmarshal(b, &p); err != nil {
		t.Fatalf("unmarshal progress %s: %v\n%s", path, err, b)
	}
	return p
}

func TestExecuteProgressLifecycleAndIntraTurnTokens(t *testing.T) {
	t.Parallel()
	tk := newTask()
	tk.Budget.MaxTokens = 5000
	tk.Budget.MaxReviews = 4
	maxCheckFixes := 3
	tk.Budget.MaxCheckFixes = &maxCheckFixes
	root := t.TempDir()
	ly := layout.Layout{Work: filepath.Join(root, "work"), State: filepath.Join(root, "state")}
	outDir := ly.For(tk.ID).Out
	progressPath := filepath.Join(outDir, "progress.json")

	var midTurn1, midTurn2, duringCheck, duringReviewWait, duringReviewRetry task.Progress
	var duringReviewBytes []byte

	agent := &progressTurnHookAgent{
		base: &fakeAgent{t: t, steps: []step{
			{edit: write("site.txt", "v1\n"), outcome: "done", tokens: 100, numTurns: 1},
			{edit: write("site.txt", "v2\n"), outcome: "done", tokens: 150, numTurns: 2},
		}},
		onCall: func(call int, opts agentrt.TurnOpts) {
			idx := 7
			if call == 1 {
				opts.OnProgress(agentrt.TurnProgress{
					ConversationID: "conv-1",
					StepIndex:      &idx,
					StepState:      "active",
					ToolName:       "edit_file",
					Target:         "site.txt",
					Breadcrumb:     "step 7 edit_file site.txt [active]",
					Usage:          &agentrt.Usage{TotalTokens: 45},
				})
				midTurn1 = readProgressFile(t, progressPath)
				return
			}
			idx = 9
			opts.OnProgress(agentrt.TurnProgress{
				ConversationID: "conv-1",
				StepIndex:      &idx,
				StepState:      "active",
				ToolName:       "edit_file",
				Target:         "site.txt",
				Breadcrumb:     "step 9 edit_file site.txt [active]",
				Usage:          &agentrt.Usage{TotalTokens: 130},
			})
			midTurn2 = readProgressFile(t, progressPath)
		},
	}

	rateLimited := `{"type":"finding","severity":"major","fileName":"site.txt","startLine":1,"title":"Check line"}` + "\n" +
		`{"type":"error","errorType":"rate_limit","recoverable":true,"waitTime":"30 seconds"}`
	reviewer := &streamingProgressReviewer{
		onReview: func(attempt int, opts coderabbit.ReviewOpts) (coderabbit.Result, error) {
			if attempt == 1 {
				_, _ = opts.Stream.Write([]byte(rateLimited + "\n"))
				opts.OnEvent(coderabbit.Event{
					Type:    "finding",
					Finding: &coderabbit.Finding{Severity: "major", FileName: "site.txt", StartLine: 1, Title: "Check line"},
				})
				duringReviewBytes, _ = os.ReadFile(filepath.Join(outDir, "logs", "review-2.ndjson"))
				return coderabbit.Parse([]byte(rateLimited)), nil
			}
			if attempt == 2 {
				duringReviewRetry = readProgressFile(t, progressPath)
			}
			_, _ = opts.Stream.Write([]byte(clean + "\n"))
			opts.OnEvent(coderabbit.Event{Type: "complete"})
			return coderabbit.Parse([]byte(clean)), nil
		},
	}

	deps := newDeps(t, agent.base, &fakeReviewer{}, checkScript{fail: map[string][]int{"build": {1}}})
	deps.Agent = agent
	deps.Reviewer = reviewer
	origExec := deps.Exec
	checkCount := 0
	deps.Exec = func(ctx context.Context, dir string, env, argv []string, log io.Writer) error {
		checkCount++
		if checkCount == 2 {
			duringCheck = readProgressFile(t, progressPath)
		}
		return origExec(ctx, dir, env, argv, log)
	}
	deps.Sleep = func(_ context.Context, _ time.Duration) error {
		duringReviewWait = readProgressFile(t, progressPath)
		return nil
	}

	res, err := Execute(context.Background(), tk, config(), ly, deps)
	if err != nil || res.Outcome != task.ReadyForPR {
		t.Fatalf("Execute = %+v, err=%v", res, err)
	}
	if _, err := os.Stat(progressPath); !os.IsNotExist(err) {
		t.Fatalf("expected progress.json removed after completion, stat err=%v", err)
	}
	if res.TotalTokens != 150 {
		t.Fatalf("res.TotalTokens = %d, want 150 without intra-turn double counting", res.TotalTokens)
	}
	if midTurn1.Stage != task.StageAgent || midTurn1.TotalTokens != 45 || midTurn1.StepTool != "edit_file" {
		t.Fatalf("midTurn1 = %+v", midTurn1)
	}
	if midTurn2.Round != 2 || midTurn2.TotalTokens != 130 || midTurn2.AgentReason != `fixing check "build"` || len(midTurn2.Rounds) != 1 {
		t.Fatalf("midTurn2 = %+v", midTurn2)
	}
	if duringCheck.Stage != task.StageChecks || duringCheck.CurrentCheck != "build" || duringCheck.CheckIndex != 1 {
		t.Fatalf("duringCheck = %+v", duringCheck)
	}
	if !strings.Contains(string(duringReviewBytes), "Check line") {
		t.Fatalf("review-2.ndjson was not streamed live: %q", string(duringReviewBytes))
	}
	if duringReviewWait.Stage != task.StageReview || duringReviewWait.ReviewCounts["major"] != 1 || !strings.Contains(duringReviewWait.RateLimitWait, "waiting") {
		t.Fatalf("duringReviewWait = %+v", duringReviewWait)
	}
	if len(duringReviewRetry.ReviewCounts) != 0 || len(duringReviewRetry.ReviewFindings) != 0 || duringReviewRetry.RateLimitWait != "" {
		t.Fatalf("duringReviewRetry retained previous findings or rate-limit wait: %+v", duringReviewRetry)
	}
	if midTurn1.StageStartedAt.IsZero() || duringCheck.StageStartedAt.IsZero() || duringCheck.StageStartedAt.Before(midTurn1.StageStartedAt) || duringReviewWait.StageStartedAt.Before(duringCheck.StageStartedAt) {
		t.Fatalf("StageStartedAt progression invalid: agent=%v check=%v review=%v", midTurn1.StageStartedAt, duringCheck.StageStartedAt, duringReviewWait.StageStartedAt)
	}
}

type streamingProgressReviewer struct {
	attempts int
	onReview func(attempt int, opts coderabbit.ReviewOpts) (coderabbit.Result, error)
}

func (s *streamingProgressReviewer) ReviewWith(_ context.Context, _ string, opts coderabbit.ReviewOpts) (coderabbit.Result, error) {
	s.attempts++
	return s.onReview(s.attempts, opts)
}

func TestExecuteResumeProgressStagesInOutStage(t *testing.T) {
	t.Parallel()
	tk := newTask()
	root := t.TempDir()
	ly := layout.Layout{Work: filepath.Join(root, "work"), State: filepath.Join(root, "state")}

	agent1 := &fakeAgent{t: t, steps: []step{
		{edit: write("site.txt", "seed v1\n"), status: "SUCCESS", noUsage: true, convID: "-"},
	}}
	res1, err := Execute(context.Background(), tk, config(), ly, newDeps(t, agent1, &fakeReviewer{results: []string{clean}}, checkScript{}))
	if err != nil || res1.Outcome != task.Failed {
		t.Fatalf("attempt 1 = %+v, err=%v", res1, err)
	}

	paths := ly.For(tk.ID)
	stageProgressPath := filepath.Join(paths.State, "out.stage", "progress.json")
	outProgressPath := filepath.Join(paths.Out, "progress.json")
	var midStage, midOutErr error
	var midSnap task.Progress

	tk.Resume = true
	agent2 := &progressTurnHookAgent{
		base: &fakeAgent{t: t, steps: []step{
			{edit: write("site.txt", "final v2\n"), outcome: "done"},
		}},
		onCall: func(_ int, opts agentrt.TurnOpts) {
			idx := 2
			opts.OnProgress(agentrt.TurnProgress{ConversationID: "conv-r", StepIndex: &idx, ToolName: "edit_file", Breadcrumb: "step 2 edit_file"})
			midSnap = readProgressFile(t, stageProgressPath)
			_, midStage = os.Stat(stageProgressPath)
			_, midOutErr = os.Stat(outProgressPath)
		},
	}
	deps := newDeps(t, agent2.base, &fakeReviewer{results: []string{clean}}, checkScript{})
	deps.Agent = agent2
	res2, err := Execute(context.Background(), tk, config(), ly, deps)
	if err != nil || res2.Outcome != task.ReadyForPR {
		t.Fatalf("attempt 2 = %+v, err=%v", res2, err)
	}
	if midStage != nil || !os.IsNotExist(midOutErr) {
		t.Fatalf("expected out.stage/progress.json only during resume; stageErr=%v outErr=%v", midStage, midOutErr)
	}
	if !midSnap.Resume || midSnap.AgentReason != "continuing from saved checkpoint" {
		t.Fatalf("resume progress = %+v", midSnap)
	}
	if _, err := os.Stat(outProgressPath); !os.IsNotExist(err) {
		t.Fatalf("expected progress.json removed from committed out/, stat err=%v", err)
	}
}

func TestLiveUsageAndRoundUsageIsolationInProgress(t *testing.T) {
	t.Parallel()
	out := t.TempDir()
	r := newRunner(newTask(), config(), layout.Paths{Out: out}, DefaultDeps(&fakeAgent{t: t}, &fakeReviewer{}))
	r.initProgress()

	readProg := func(t *testing.T) task.Progress {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(out, "progress.json"))
		if err != nil {
			t.Fatalf("read progress.json: %v", err)
		}
		var p task.Progress
		if err := json.Unmarshal(b, &p); err != nil {
			t.Fatalf("unmarshal progress.json: %v", err)
		}
		return p
	}

	step1 := 1
	r.beginRoundProgress(1, "", "logs/agent-1.steps.log")
	r.recordAgentStepProgress(agentrt.TurnProgress{
		ConversationID: "conv-1",
		StepIndex:      &step1,
		ToolName:       "read_file",
		Usage: &agentrt.Usage{
			InputTokens:     1000,
			OutputTokens:    200,
			ThinkingTokens:  50,
			CacheReadTokens: 3000,
			TotalTokens:     1200,
		},
	}, "", map[string]agentrt.Usage{})

	p := readProg(t)
	wantRound1Live := task.Usage{Input: 1000, Output: 200, Thinking: 50, CacheRead: 3000}
	if p.TotalTokens != 1200 || p.RoundTokens != 1200 || p.Usage != wantRound1Live || p.RoundUsage != wantRound1Live {
		t.Fatalf("step 1 progress = %+v", p)
	}

	delta1 := r.usage.Delta("conv-1", 1, agentrt.Usage{
		InputTokens:     1500,
		OutputTokens:    300,
		ThinkingTokens:  80,
		CacheReadTokens: 4000,
		TotalTokens:     1800,
	})
	r.onTurnRecorded(delta1, true, "conv-1")

	p = readProg(t)
	wantTurn1 := task.Usage{Input: 1500, Output: 300, Thinking: 80, CacheRead: 4000}
	if p.TotalTokens != 1800 || p.RoundTokens != 1800 || p.Usage != wantTurn1 || p.RoundUsage != wantTurn1 {
		t.Fatalf("after turn 1 progress = %+v", p)
	}

	// Continuation turn within round 1 computes delta against baseUsage["conv-1"].
	baseCont := r.usage.Snapshot()
	r.recordAgentStepProgress(agentrt.TurnProgress{
		ConversationID: "conv-1",
		Usage: &agentrt.Usage{
			InputTokens:     1800,
			OutputTokens:    400,
			ThinkingTokens:  110,
			CacheReadTokens: 5500,
			TotalTokens:     2200,
		},
	}, "conv-1", baseCont)

	p = readProg(t)
	wantCont := task.Usage{Input: 1800, Output: 400, Thinking: 110, CacheRead: 5500}
	if p.TotalTokens != 2200 || p.RoundTokens != 2200 || p.Usage != wantCont || p.RoundUsage != wantCont {
		t.Fatalf("continuation step progress = %+v", p)
	}

	// Counter reset on any field (with negative clamping) takes cur directly as delta.
	r.recordAgentStepProgress(agentrt.TurnProgress{
		ConversationID: "conv-1",
		Usage: &agentrt.Usage{
			InputTokens:     50,
			OutputTokens:    10,
			ThinkingTokens:  -3,
			CacheReadTokens: 100,
			TotalTokens:     60,
		},
	}, "conv-1", baseCont)
	p = readProg(t)
	wantReset := task.Usage{Input: 1550, Output: 310, Thinking: 80, CacheRead: 4100}
	if p.TotalTokens != 1860 || p.RoundTokens != 1860 || p.Usage != wantReset || p.RoundUsage != wantReset {
		t.Fatalf("reset step progress = %+v", p)
	}

	// Completing continuation turn 2 adds delta into round 1 and run totals.
	delta2 := r.usage.Delta("conv-1", 2, agentrt.Usage{
		InputTokens:     2000,
		OutputTokens:    450,
		ThinkingTokens:  120,
		CacheReadTokens: 6000,
		TotalTokens:     2450,
	})
	r.onTurnRecorded(delta2, true, "conv-1")
	p = readProg(t)
	wantTurn2 := task.Usage{Input: 2000, Output: 450, Thinking: 120, CacheRead: 6000}
	if p.TotalTokens != 2450 || p.RoundTokens != 2450 || p.Usage != wantTurn2 || p.RoundUsage != wantTurn2 {
		t.Fatalf("after turn 2 progress = %+v", p)
	}

	// Round 2 resets round counters while keeping cumulative run usage.
	r.beginRoundProgress(2, "conv-1", "logs/agent-2.steps.log")
	p = readProg(t)
	if p.TotalTokens != 2450 || p.Usage != wantTurn2 || p.RoundTokens != 0 || p.RoundUsage != (task.Usage{}) {
		t.Fatalf("round 2 start progress = %+v", p)
	}

	baseR2 := r.usage.Snapshot()
	r.recordAgentStepProgress(agentrt.TurnProgress{
		ConversationID: "conv-1",
		Usage: &agentrt.Usage{
			InputTokens:     2100,
			OutputTokens:    500,
			ThinkingTokens:  130,
			CacheReadTokens: 7000,
			TotalTokens:     2600,
		},
	}, "conv-1", baseR2)
	p = readProg(t)
	wantRunR2 := task.Usage{Input: 2100, Output: 500, Thinking: 130, CacheRead: 7000}
	wantOnlyR2 := task.Usage{Input: 100, Output: 50, Thinking: 10, CacheRead: 1000}
	if p.TotalTokens != 2600 || p.Usage != wantRunR2 || p.RoundTokens != 150 || p.RoundUsage != wantOnlyR2 {
		t.Fatalf("round 2 live progress = %+v", p)
	}

	r.clearIntraTokens()
	if r.intraTokens != 0 || r.intraUsage != (task.Usage{}) {
		t.Fatalf("clearIntraTokens left intraTokens=%d intraUsage=%+v", r.intraTokens, r.intraUsage)
	}
	r.recordAgentStepProgress(agentrt.TurnProgress{
		ConversationID: "conv-1",
		Usage:          &agentrt.Usage{InputTokens: 2150, OutputTokens: 510, TotalTokens: 2660},
	}, "conv-1", baseR2)
	r.closeProgress()
	if r.intraTokens != 0 || r.intraUsage != (task.Usage{}) {
		t.Fatalf("closeProgress left intraTokens=%d intraUsage=%+v", r.intraTokens, r.intraUsage)
	}
	if _, err := os.Stat(filepath.Join(out, "progress.json")); !os.IsNotExist(err) {
		t.Fatalf("progress.json still exists after closeProgress: %v", err)
	}
}

func TestLiveMultiStepTurnDeltaAccumulationAndLastStepUsage(t *testing.T) {
	t.Parallel()
	out := t.TempDir()
	r := newRunner(newTask(), config(), layout.Paths{Out: out}, DefaultDeps(&fakeAgent{t: t}, &fakeReviewer{}))
	r.initProgress()

	readProg := func(t *testing.T) task.Progress {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(out, "progress.json"))
		if err != nil {
			t.Fatalf("read progress.json: %v", err)
		}
		var p task.Progress
		if err := json.Unmarshal(b, &p); err != nil {
			t.Fatalf("unmarshal progress.json: %v", err)
		}
		return p
	}

	// Turn 1 completes on conv-1 with 22,127 in / 722 out.
	r.beginRoundProgress(1, "", "logs/agent-1.steps.log")
	delta1 := r.usage.Delta("conv-1", 1, agentrt.Usage{
		InputTokens:  22127,
		OutputTokens: 722,
		TotalTokens:  22849,
	})
	r.onTurnRecorded(delta1, true, "conv-1")

	// Resumed Turn 2 streams accumulated TurnDelta=true step updates with separate LastStepUsage.
	baseTurn2 := r.usage.Snapshot()
	step1 := 1
	r.recordAgentStepProgress(agentrt.TurnProgress{
		ConversationID: "conv-1",
		StepIndex:      &step1,
		TurnDelta:      true,
		Usage:          &agentrt.Usage{InputTokens: 10000, OutputTokens: 500, ThinkingTokens: 200, CacheReadTokens: 80000, TotalTokens: 10500},
		LastStepUsage:  &agentrt.Usage{InputTokens: 10000, OutputTokens: 500, ThinkingTokens: 200, CacheReadTokens: 80000, TotalTokens: 10500},
	}, "conv-1", baseTurn2)
	p := readProg(t)
	wantRun1 := task.Usage{Input: 32127, Output: 1222, Thinking: 200, CacheRead: 80000}
	wantLast1 := task.Usage{Input: 10000, Output: 500, Thinking: 200, CacheRead: 80000}
	if p.TotalTokens != 33349 || p.RoundTokens != 33349 || p.Usage != wantRun1 || p.RoundUsage != wantRun1 || p.LastStepUsage == nil || *p.LastStepUsage != wantLast1 {
		t.Fatalf("turn 2 step 1 progress = %+v", p)
	}

	step2 := 2
	r.recordAgentStepProgress(agentrt.TurnProgress{
		ConversationID: "conv-1",
		StepIndex:      &step2,
		TurnDelta:      true,
		Usage:          &agentrt.Usage{InputTokens: 18000, OutputTokens: 900, ThinkingTokens: 350, CacheReadTokens: 150000, TotalTokens: 18900},
		LastStepUsage:  &agentrt.Usage{InputTokens: 8000, OutputTokens: 400, ThinkingTokens: 150, CacheReadTokens: 70000, TotalTokens: 8400},
	}, "conv-1", baseTurn2)
	p = readProg(t)
	wantRun2 := task.Usage{Input: 40127, Output: 1622, Thinking: 350, CacheRead: 150000}
	wantLast2 := task.Usage{Input: 8000, Output: 400, Thinking: 150, CacheRead: 70000}
	if p.TotalTokens != 41749 || p.RoundTokens != 41749 || p.Usage != wantRun2 || p.RoundUsage != wantRun2 || p.LastStepUsage == nil || *p.LastStepUsage != wantLast2 {
		t.Fatalf("turn 2 step 2 progress = %+v", p)
	}

	// Terminal result event (TurnDelta=false, cumulative conversation total) reconciles cleanly with zero jump.
	r.recordAgentStepProgress(agentrt.TurnProgress{
		ConversationID: "conv-1",
		StepState:      "result",
		TurnDelta:      false,
		Usage:          &agentrt.Usage{InputTokens: 40127, OutputTokens: 1622, ThinkingTokens: 350, CacheReadTokens: 150000, TotalTokens: 41749},
		LastStepUsage:  &agentrt.Usage{InputTokens: 8000, OutputTokens: 400, ThinkingTokens: 150, CacheReadTokens: 70000, TotalTokens: 8400},
	}, "conv-1", baseTurn2)
	p = readProg(t)
	if p.TotalTokens != 41749 || p.RoundTokens != 41749 || p.Usage != wantRun2 || p.RoundUsage != wantRun2 {
		t.Fatalf("turn 2 terminal result progress = %+v", p)
	}

	delta2 := r.usage.Delta("conv-1", 2, agentrt.Usage{
		InputTokens:     40127,
		OutputTokens:    1622,
		ThinkingTokens:  350,
		CacheReadTokens: 150000,
		TotalTokens:     41749,
	})
	r.onTurnRecorded(delta2, true, "conv-1")

	// Round 2 resets round counters and LastStepUsage while keeping cumulative run usage.
	r.beginRoundProgress(2, "conv-1", "logs/agent-2.steps.log")
	p = readProg(t)
	if p.TotalTokens != 41749 || p.Usage != wantRun2 || p.RoundTokens != 0 || p.RoundUsage != (task.Usage{}) || p.LastStepUsage != nil {
		t.Fatalf("round 2 start progress = %+v", p)
	}

	baseR2 := r.usage.Snapshot()
	r.recordAgentStepProgress(agentrt.TurnProgress{
		ConversationID: "conv-1",
		StepIndex:      &step1,
		TurnDelta:      true,
		Usage:          &agentrt.Usage{InputTokens: 5000, OutputTokens: 300, ThinkingTokens: 80, CacheReadTokens: 40000, TotalTokens: 5300},
		LastStepUsage:  &agentrt.Usage{InputTokens: 5000, OutputTokens: 300, ThinkingTokens: 80, CacheReadTokens: 40000, TotalTokens: 5300},
	}, "conv-1", baseR2)
	p = readProg(t)
	wantRunR2 := task.Usage{Input: 45127, Output: 1922, Thinking: 430, CacheRead: 190000}
	wantR2Only := task.Usage{Input: 5000, Output: 300, Thinking: 80, CacheRead: 40000}
	if p.TotalTokens != 47049 || p.Usage != wantRunR2 || p.RoundTokens != 5300 || p.RoundUsage != wantR2Only || p.LastStepUsage == nil || *p.LastStepUsage != wantR2Only {
		t.Fatalf("round 2 step 1 progress = %+v", p)
	}
}

func TestRecordReviewEventScrubsCredentialCrossingClipBoundary(t *testing.T) {
	t.Parallel()
	out := t.TempDir()
	r := &runner{
		p:     layout.Paths{Out: out},
		usage: &turn.UsageTracker{},
	}
	r.initProgress()
	tok := "gh" + "p_" + strings.Repeat("x", 36)
	title := strings.Repeat("a", 220) + tok + " trailing"
	r.recordReviewEvent(coderabbit.Event{
		Type: "finding",
		Finding: &coderabbit.Finding{
			Severity:  "major",
			FileName:  "site.txt",
			StartLine: 1,
			Title:     title,
		},
	})
	b, err := os.ReadFile(filepath.Join(out, "progress.json"))
	if err != nil {
		t.Fatalf("read progress.json: %v", err)
	}
	var prog task.Progress
	if err := json.Unmarshal(b, &prog); err != nil {
		t.Fatalf("unmarshal progress.json: %v", err)
	}
	if len(prog.ReviewFindings) != 1 || prog.ReviewFindings[0].Title != "[credential withheld]" || strings.Contains(string(b), tok[:12]) {
		t.Fatalf("progress.json findings = %+v; raw = %s", prog.ReviewFindings, string(b))
	}
}

func TestProgressCheckpointsIssuedModelReviewStatsAndPhaseSeconds(t *testing.T) {
	t.Parallel()
	tk := newTask()
	tk.Issued = time.Date(2026, 10, 13, 11, 55, 0, 0, time.UTC)
	root := t.TempDir()
	ly := layout.Layout{Work: filepath.Join(root, "work"), State: filepath.Join(root, "state")}
	progPath := filepath.Join(ly.For(tk.ID).Out, "progress.json")

	readProg := func(t *testing.T) task.Progress {
		t.Helper()
		b, err := os.ReadFile(progPath)
		if err != nil {
			t.Fatalf("read progress.json: %v", err)
		}
		var p task.Progress
		if err := json.Unmarshal(b, &p); err != nil {
			t.Fatalf("unmarshal progress.json: %v", err)
		}
		return p
	}

	var duringCheck []task.Progress
	var duringReview []task.Progress
	cs := checkScript{
		effect: map[string]func(t *testing.T, dir string){
			"build": func(t *testing.T, _ string) {
				t.Helper()
				duringCheck = append(duringCheck, readProg(t))
			},
		},
	}
	agent := &fakeAgent{
		t: t,
		steps: []step{
			{edit: write("site.txt", "v1\n"), outcome: "done", usage: &agentrt.Usage{InputTokens: 1000, OutputTokens: 200, CacheReadTokens: 4000, TotalTokens: 1200}},
			{edit: write("site.txt", "v2\n"), outcome: "done", numTurns: 2, usage: &agentrt.Usage{InputTokens: 1800, OutputTokens: 350, CacheReadTokens: 7000, TotalTokens: 2150}, findings: `[{"id":"F1","verdict":"fixed","note":"fixed"}]`},
		},
	}
	reviewer := &fakeReviewer{
		results: []string{blocking, clean},
		during: func(string) {
			duringReview = append(duringReview, readProg(t))
		},
	}

	res, err := Execute(context.Background(), tk, config(), ly, newDeps(t, agent, reviewer, cs))
	if err != nil || res.Outcome != task.ReadyForPR {
		t.Fatalf("Execute = %+v, %v; want ReadyForPR", res, err)
	}
	if len(duringCheck) < 2 || len(duringReview) < 2 {
		t.Fatalf("captured checkpoints: checks=%d reviews=%d; want >= 2 each", len(duringCheck), len(duringReview))
	}
	// Round 1 entering checks already carries Issued, resolved Model, Mode, round-1 usage, and AgentSeconds.
	c1 := duringCheck[0]
	if !c1.Issued.Equal(tk.Issued) || c1.Model.ID != flashHigh.ID || c1.Mode != "implementing" || c1.Usage.Input != 1000 || c1.Usage.Output != 200 || c1.AgentSeconds <= 0 {
		t.Fatalf("Round 1 check progress = %+v", c1)
	}
	// Round 1 entering review carries CheckSeconds from the completed check phase.
	r1 := duringReview[0]
	if r1.CheckSeconds <= 0 || r1.AgentSeconds <= 0 {
		t.Fatalf("Round 1 review progress missing phase seconds: %+v", r1)
	}
	// Round 2 check carries ReviewStats and ReviewSeconds accumulated from Round 1's CodeRabbit review.
	c2 := duringCheck[1]
	if c2.ReviewsUsed != 1 || c2.ReviewStats.CLIReviews != 1 || c2.ReviewStats.Major != 1 || c2.ReviewSeconds <= 0 || c2.Usage.Input < 1800 {
		t.Fatalf("Round 2 check progress missing Round 1 review telemetry or Round 2 usage: %+v", c2)
	}
}

func TestProgressAddressingLifecycleThroughFixAndCheckRounds(t *testing.T) {
	t.Parallel()
	t.Run("review fix round visible through agent and checks then cleared on review", func(t *testing.T) {
		t.Parallel()
		tk := newTask()
		root := t.TempDir()
		ly := layout.Layout{Work: filepath.Join(root, "work"), State: filepath.Join(root, "state")}
		progPath := filepath.Join(ly.For(tk.ID).Out, "progress.json")

		var duringAgent []task.Progress
		var duringCheck []task.Progress
		var duringReview []task.Progress
		hook := &progressTurnHookAgent{
			base: &fakeAgent{
				t: t,
				steps: []step{
					{edit: write("site.txt", "v1\n"), outcome: "done"},
					{edit: write("site.txt", "v2\n"), outcome: "done", findings: `[{"id":"F1","verdict":"fixed","note":"fixed"}]`},
				},
			},
			onCall: func(int, agentrt.TurnOpts) {
				duringAgent = append(duringAgent, readProgressFile(t, progPath))
			},
		}
		cs := checkScript{
			effect: map[string]func(t *testing.T, dir string){
				"build": func(t *testing.T, _ string) {
					t.Helper()
					duringCheck = append(duringCheck, readProgressFile(t, progPath))
				},
			},
		}
		reviewer := &fakeReviewer{
			results: []string{blocking, clean},
			during: func(string) {
				duringReview = append(duringReview, readProgressFile(t, progPath))
			},
		}
		deps := newDeps(t, nil, reviewer, cs)
		deps.Agent = hook
		res, err := Execute(context.Background(), tk, config(), ly, deps)
		if err != nil || res.Outcome != task.ReadyForPR {
			t.Fatalf("Execute = %+v, %v; want ReadyForPR", res, err)
		}
		if len(duringAgent) != 2 || len(duringCheck) != 2 || len(duringReview) != 2 {
			t.Fatalf("snapshots agent=%d check=%d review=%d; want 2 each", len(duringAgent), len(duringCheck), len(duringReview))
		}
		if len(duringAgent[0].Addressing) != 0 || len(duringCheck[0].Addressing) != 0 || len(duringReview[0].Addressing) != 0 {
			t.Fatalf("round 1 had unexpected Addressing: a=%+v c=%+v r=%+v", duringAgent[0].Addressing, duringCheck[0].Addressing, duringReview[0].Addressing)
		}
		want := task.ProgressItem{Kind: "blocking", Severity: "major", Where: "site.txt", Summary: "Wrong"}
		for name, snap := range map[string]task.Progress{"round 2 agent": duringAgent[1], "round 2 check": duringCheck[1]} {
			if len(snap.Addressing) != 1 || snap.Addressing[0] != want {
				t.Fatalf("%s Addressing = %+v; want %+v", name, snap.Addressing, want)
			}
			if len(snap.ReviewFindings) != 0 {
				t.Fatalf("%s ReviewFindings = %+v; want cleared", name, snap.ReviewFindings)
			}
		}
		if duringReview[1].Stage != task.StageReview || len(duringReview[1].Addressing) != 0 {
			t.Fatalf("round 2 StageReview did not clear Addressing: stage=%s addressing=%+v", duringReview[1].Stage, duringReview[1].Addressing)
		}
	})

	t.Run("non-review-fix check retry clears Addressing", func(t *testing.T) {
		t.Parallel()
		tk := newTask()
		root := t.TempDir()
		ly := layout.Layout{Work: filepath.Join(root, "work"), State: filepath.Join(root, "state")}
		progPath := filepath.Join(ly.For(tk.ID).Out, "progress.json")

		var duringAgent []task.Progress
		hook := &progressTurnHookAgent{
			base: &fakeAgent{
				t: t,
				steps: []step{
					{edit: write("site.txt", "v1\n"), outcome: "done"},
					{edit: write("site.txt", "v2\n"), outcome: "done", findings: `[{"id":"F1","verdict":"fixed","note":"fixed"}]`},
					{edit: write("site.txt", "v3\n"), outcome: "done"},
				},
			},
			onCall: func(int, agentrt.TurnOpts) {
				duringAgent = append(duringAgent, readProgressFile(t, progPath))
			},
		}
		cs := checkScript{fail: map[string][]int{"build": {2}}}
		deps := newDeps(t, nil, &fakeReviewer{results: []string{blocking, clean}}, cs)
		deps.Agent = hook
		res, err := Execute(context.Background(), tk, config(), ly, deps)
		if err != nil || res.Outcome != task.ReadyForPR {
			t.Fatalf("Execute = %+v, %v; want ReadyForPR", res, err)
		}
		if len(duringAgent) != 3 {
			t.Fatalf("agent snapshots = %d; want 3", len(duringAgent))
		}
		if len(duringAgent[1].Addressing) != 1 || duringAgent[1].Addressing[0].Kind != "blocking" {
			t.Fatalf("round 2 fix Addressing = %+v; want blocking item", duringAgent[1].Addressing)
		}
		if len(duringAgent[2].Addressing) != 0 {
			t.Fatalf("round 3 check-retry Addressing = %+v; want cleared", duringAgent[2].Addressing)
		}
	})
}

func TestProgressResolveAddressingInitScrubAndCaps(t *testing.T) {
	t.Parallel()
	tk := newResolveTask(t)
	tok := "gh" + "p_" + strings.Repeat("z", 36)
	longPad := strings.Repeat("w", 200)
	tk.PR.Threads = []task.Thread{
		{
			ID:   "T1",
			Path: "internal/foo.go",
			Line: 42,
			Asks: []task.Ask{{Author: "owner", Body: "First line of thread.\nSecond line ignored.\n" + longPad}},
		},
		{
			ID:   "T2",
			Path: "secret.go",
			Line: 9,
			Asks: []task.Ask{{Author: "owner", Body: longPad + tok + " trailing"}},
		},
	}
	tk.PR.Comments = []task.PRComment{
		{ID: "C1", Author: "owner", Body: "Top-level owner note\nMore details"},
	}
	tk.PR.Checks = make([]task.Check, 0, 60)
	for i := range 60 {
		tk.PR.Checks = append(tk.PR.Checks, task.Check{
			ID:      fmt.Sprintf("chk-%02d", i),
			Name:    fmt.Sprintf("ci/build-%02d", i),
			Summary: fmt.Sprintf("check summary %02d\nsecond line", i),
		})
	}

	root := t.TempDir()
	ly := layout.Layout{Work: filepath.Join(root, "work"), State: filepath.Join(root, "state")}
	progPath := filepath.Join(ly.For(tk.ID).Out, "progress.json")

	var duringAgent []task.Progress
	var duringCheck []task.Progress
	hook := &progressTurnHookAgent{
		base: &fakeAgent{
			t: t,
			steps: []step{
				{
					edit:    write("site.txt", "resolved\n"),
					outcome: "done",
					threads: `[{"id":"T1","verdict":"fixed","note":"done"},{"id":"T2","verdict":"fixed","note":"done"}]`,
				},
				{
					edit:     write("site.txt", "fixed review\n"),
					outcome:  "done",
					findings: `[{"id":"F1","verdict":"fixed","note":"done"}]`,
				},
			},
		},
		onCall: func(int, agentrt.TurnOpts) {
			duringAgent = append(duringAgent, readProgressFile(t, progPath))
		},
	}
	cs := checkScript{
		effect: map[string]func(t *testing.T, dir string){
			"build": func(t *testing.T, _ string) {
				t.Helper()
				duringCheck = append(duringCheck, readProgressFile(t, progPath))
			},
		},
	}
	deps := newDeps(t, nil, &fakeReviewer{results: []string{blocking, clean}}, cs)
	deps.Agent = hook
	res, err := Execute(context.Background(), tk, config(), ly, deps)
	if err != nil || res.Outcome != task.ReadyForPR {
		t.Fatalf("Execute = %+v, %v; want ReadyForPR", res, err)
	}
	if len(duringAgent) != 2 || len(duringCheck) != 2 {
		t.Fatalf("snapshots agent=%d check=%d; want 2 each", len(duringAgent), len(duringCheck))
	}
	r1 := duringAgent[0]
	if len(r1.Addressing) != task.MaxProgressAddressing {
		t.Fatalf("round 1 Addressing count = %d; want %d", len(r1.Addressing), task.MaxProgressAddressing)
	}
	if r1.Addressing[0] != (task.ProgressItem{Kind: "thread", Where: "internal/foo.go:42", Summary: "owner: First line of thread."}) {
		t.Fatalf("thread[0] = %+v", r1.Addressing[0])
	}
	if r1.Addressing[1].Kind != "thread" || r1.Addressing[1].Where != "secret.go:9" || !strings.Contains(r1.Addressing[1].Summary, "[credential withheld]") || strings.Contains(r1.Addressing[1].Summary, tok[:12]) {
		t.Fatalf("thread[1] secret scrub before truncation failed: %+v", r1.Addressing[1])
	}
	if r1.Addressing[2] != (task.ProgressItem{Kind: "comment", Where: "owner", Summary: "Top-level owner note"}) {
		t.Fatalf("comment[0] = %+v", r1.Addressing[2])
	}
	if r1.Addressing[3] != (task.ProgressItem{Kind: "check", Where: "ci/build-00", Summary: "check summary 00"}) {
		t.Fatalf("check[0] = %+v", r1.Addressing[3])
	}
	for i, it := range r1.Addressing {
		if utf8.RuneCountInString(it.Where) > task.MaxProgressItemRunes || utf8.RuneCountInString(it.Summary) > task.MaxProgressItemRunes {
			t.Fatalf("item %d exceeded rune cap: %+v", i, it)
		}
	}
	if len(duringCheck[0].Addressing) != task.MaxProgressAddressing {
		t.Fatalf("round 1 check Addressing count = %d; want %d", len(duringCheck[0].Addressing), task.MaxProgressAddressing)
	}
	wantR2 := task.ProgressItem{Kind: "blocking", Severity: "major", Where: "site.txt", Summary: "Wrong"}
	if len(duringAgent[1].Addressing) != 1 || duringAgent[1].Addressing[0] != wantR2 {
		t.Fatalf("round 2 review-fix Addressing = %+v; want %+v", duringAgent[1].Addressing, wantR2)
	}
}

func TestBuildResolveAddressingScrubsSplitCredentials(t *testing.T) {
	t.Parallel()
	splitFormat := "gh" + "p_\u202e" + strings.Repeat("a1B2", 9)
	splitCtrl := "gh" + "p_\x1b" + strings.Repeat("c3D4", 9)
	pad := strings.Repeat("w", 200)

	items := buildResolveAddressing(&task.PullRequest{
		Threads: []task.Thread{
			{
				ID:   "T1",
				Path: "./pkg/" + splitFormat + ".go",
				Line: 12,
				Asks: []task.Ask{{Author: splitCtrl, Body: pad + splitFormat}},
			},
			{
				ID:   splitCtrl,
				Asks: []task.Ask{{Author: "rev\u202eiewer", Body: "first\u202e line\nsecond line"}},
			},
		},
		Comments: []task.PRComment{
			{ID: "C1", Author: splitFormat, Body: "first line\nsecond line " + splitCtrl},
			{ID: splitCtrl, Body: "plain\u202e body\nmore"},
		},
		Checks: []task.Check{
			{ID: "K1", Name: splitFormat, Summary: pad + splitCtrl},
			{ID: splitCtrl, Text: "failing\u202e step\nstack trace"},
		},
	})
	want := []task.ProgressItem{
		{Kind: "thread", Where: "[credential withheld]", Summary: "[credential withheld]: [credential withheld]"},
		{Kind: "thread", Where: "[credential withheld]", Summary: "reviewer: first line"},
		{Kind: "comment", Where: "[credential withheld]", Summary: "[credential withheld]"},
		{Kind: "comment", Where: "[credential withheld]", Summary: "plain body"},
		{Kind: "check", Where: "[credential withheld]", Summary: "[credential withheld]"},
		{Kind: "check", Where: "[credential withheld]", Summary: "failing step"},
	}
	if len(items) != len(want) {
		t.Fatalf("len(buildResolveAddressing) = %d, want %d: %+v", len(items), len(want), items)
	}
	for i := range want {
		if items[i] != want[i] {
			t.Fatalf("items[%d] = %+v, want %+v", i, items[i], want[i])
		}
	}
}
