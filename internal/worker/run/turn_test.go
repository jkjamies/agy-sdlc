package run

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/agy"
	"github.com/jkjamies/agy-sdlc/internal/platform/proc"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/worker/turn"
)

func TestTransientMidTurnExitContinuesOnceAndAccumulatesUsage(t *testing.T) {
	t.Parallel()
	agent := &fakeAgent{t: t, steps: []step{
		{
			edit:       write("site.txt", "draft\n"),
			exitCode:   1,
			convID:     "conv-mid",
			tokens:     300,
			breadcrumb: "[+1.0s] step 0 edit_file \"site.txt\" state=DONE\n",
		},
		{
			edit:       write("site.txt", "hello\n"),
			outcome:    "done",
			convID:     "conv-mid",
			tokens:     200,
			breadcrumb: "[+0.5s] step 1 finish state=DONE\n",
		},
	}}
	res, out := execute(t, agent, &fakeReviewer{results: []string{clean}}, checkScript{})
	if res.Outcome != task.ReadyForPR || len(res.Rounds) != 1 || len(agent.prompts) != 2 {
		t.Fatalf("result = %+v, prompts = %d", res, len(agent.prompts))
	}
	if agent.convs[0] != "" || agent.convs[1] != "conv-mid" {
		t.Fatalf("convs = %v, want continuation on conv-mid", agent.convs)
	}
	if agent.prompts[1] != turn.ContinuationText || !strings.Contains(agent.prompts[1], "Inspect the current working tree") || !strings.HasSuffix(agent.prompts[1], "\n") {
		t.Fatalf("continuation prompt = %q, want embedded turn.ContinuationText with trailing newline", agent.prompts[1])
	}
	round := res.Rounds[0]
	if res.TotalTokens != 500 || round.Tokens != 500 || round.Usage.Input != 450 || round.Usage.Output != 50 || round.AgentSeconds < 2 {
		t.Fatalf("round = %+v, total = %d; want accumulated usage and duration", round, res.TotalTokens)
	}
	contSteps, err := readFile(out, "logs/agent-1-cont-1.steps.log")
	if err != nil || !strings.Contains(string(contSteps), "step 1 finish") {
		t.Fatalf("agent-1-cont-1.steps.log = %q, %v", contSteps, err)
	}
	roundSteps, err := readFile(out, "logs/agent-1.steps.log")
	if err != nil || !strings.Contains(string(roundSteps), "step 0 edit_file") || !strings.Contains(string(roundSteps), "continuation conversation=conv-mid") || !strings.Contains(string(roundSteps), "step 1 finish") {
		t.Fatalf("agent-1.steps.log = %q, %v", roundSteps, err)
	}
}

func TestContinuationLoopBackoffAndFailureModes(t *testing.T) {
	t.Parallel()
	t.Run("retries up to three continuations with exponential backoff then saves checkpoint", func(t *testing.T) {
		var sleeps []time.Duration
		agent := &fakeAgent{t: t, steps: []step{
			{edit: write("site.txt", "draft-0\n"), exitCode: 1, convID: "conv-mid", tokens: 150, breadcrumb: "[+0.1s] step 0\n"},
			{edit: write("site.txt", "draft-1\n"), exitCode: 2, convID: "conv-mid", tokens: 120, breadcrumb: "[+0.1s] cont 1\n"},
			{edit: write("site.txt", "draft-2\n"), status: "ERROR", convID: "conv-mid", tokens: 80, breadcrumb: "[+0.1s] cont 2\n"},
			{edit: write("site.txt", "draft-3\n"), exitCode: 3, convID: "conv-mid", tokens: 50, breadcrumb: "[+0.1s] cont 3\n"},
		}}
		res, p := executeWith(t, newTask(), agent, &fakeReviewer{}, checkScript{}, func(d *Deps) {
			d.Sleep = func(_ context.Context, dur time.Duration) error {
				sleeps = append(sleeps, dur)
				return nil
			}
		})
		if res.Outcome != task.Failed || !strings.Contains(res.Reason, "agy exited 3") || len(agent.prompts) != 4 {
			t.Fatalf("result = %+v, prompts = %d; want 3 continuations then failure", res, len(agent.prompts))
		}
		if res.TotalTokens != 400 || res.Rounds[0].Tokens != 400 {
			t.Fatalf("tokens = %d / %d, want 400", res.TotalTokens, res.Rounds[0].Tokens)
		}
		wantSleeps := []time.Duration{5 * time.Second, 15 * time.Second, 45 * time.Second}
		if len(sleeps) != len(wantSleeps) || sleeps[0] != wantSleeps[0] || sleeps[1] != wantSleeps[1] || sleeps[2] != wantSleeps[2] {
			t.Fatalf("sleeps = %v, want %v", sleeps, wantSleeps)
		}
		for k := 1; k <= 3; k++ {
			for _, suffix := range []string{"json", "stderr.log", "steps.log"} {
				if _, err := readFile(p.Out, fmt.Sprintf("logs/agent-1-cont-%d.%s", k, suffix)); err != nil {
					t.Fatalf("missing cont-%d.%s: %v", k, suffix, err)
				}
			}
			if _, err := readFile(p.Out, fmt.Sprintf("logs/prompt-1-cont-%d.txt", k)); err != nil {
				t.Fatalf("missing prompt-1-cont-%d.txt: %v", k, err)
			}
		}
		patch, err := readFile(p.Out, "change.patch")
		if err != nil || res.Patch != "change.patch" || res.PatchVerified || !strings.Contains(string(patch), "+draft-3") {
			t.Fatalf("checkpoint patch = %q (%v), PatchVerified=%v, want saved partial unverified patch", patch, err, res.PatchVerified)
		}
	})

	t.Run("continues on ERROR envelope status with zero exit", func(t *testing.T) {
		var sleeps []time.Duration
		agent := &fakeAgent{t: t, steps: []step{
			{edit: write("site.txt", "draft\n"), status: "ERROR", convID: "conv-err", tokens: 100},
			{edit: write("site.txt", "fixed\n"), outcome: "done", convID: "conv-err", tokens: 100},
		}}
		res, _ := executeWith(t, newTask(), agent, &fakeReviewer{results: []string{clean}}, checkScript{}, func(d *Deps) {
			d.Sleep = func(_ context.Context, dur time.Duration) error {
				sleeps = append(sleeps, dur)
				return nil
			}
		})
		if res.Outcome != task.ReadyForPR || len(agent.prompts) != 2 || len(sleeps) != 1 || sleeps[0] != 5*time.Second {
			t.Fatalf("result = %+v, prompts = %d, sleeps = %v", res, len(agent.prompts), sleeps)
		}
	})

	t.Run("continues after single stall and stops after two consecutive stalls", func(t *testing.T) {
		recoveredAgent := &fakeAgent{t: t, steps: []step{
			{edit: write("site.txt", "draft\n"), exitCode: -1, stalled: 10 * time.Minute, convID: "conv-s1", tokens: 90},
			{edit: write("site.txt", "hello\n"), outcome: "done", convID: "conv-s1", tokens: 110},
		}}
		res, _ := executeWith(t, newTask(), recoveredAgent, &fakeReviewer{results: []string{clean}}, checkScript{}, nil)
		if res.Outcome != task.ReadyForPR || len(recoveredAgent.prompts) != 2 {
			t.Fatalf("single stall recovery = %+v, prompts = %d", res, len(recoveredAgent.prompts))
		}

		doubleStall := &fakeAgent{t: t, steps: []step{
			{edit: write("site.txt", "draft\n"), exitCode: -1, stalled: 10 * time.Minute, convID: "conv-s2", tokens: 90},
			{edit: write("site.txt", "still\n"), exitCode: -1, stalled: 10 * time.Minute, convID: "conv-s2", tokens: 90},
		}}
		res, p := executeWith(t, newTask(), doubleStall, &fakeReviewer{}, checkScript{}, nil)
		if res.Outcome != task.Failed || !strings.Contains(res.Reason, "agy stalled") || len(doubleStall.prompts) != 2 {
			t.Fatalf("double stall = %+v, prompts = %d", res, len(doubleStall.prompts))
		}
		if patch, err := readFile(p.Out, "change.patch"); err != nil || !strings.Contains(string(patch), "+still") || res.PatchVerified {
			t.Fatalf("double stall patch = %q (%v), verified=%v", patch, err, res.PatchVerified)
		}
	})
}

func TestContinuationRefusedWhenTreeTamperedOrBudgetSpent(t *testing.T) {
	t.Parallel()
	commit := func(t *testing.T, dir string) {
		t.Helper()
		write("site.txt", "hello\n")(t, dir)
		for _, args := range [][]string{{"add", "-A"}, {"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false", "commit", "-q", "-m", "x"}} {
			gctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			cmd := exec.CommandContext(gctx, "git", append([]string{"-C", dir}, args...)...)
			cmd.Env = testEnv()
			proc.Group(cmd, 5*time.Second)
			out, err := cmd.CombinedOutput()
			proc.KillGroup(cmd)
			cancel()
			if err != nil {
				t.Fatalf("%v: %s", err, out)
			}
		}
	}

	cases := []struct {
		name  string
		tk    func() task.Task
		first step
		steps []step
		tweak func(*Deps)
		want  string
		calls int
	}{
		{
			name:  "moved HEAD",
			tk:    newTask,
			first: step{edit: commit, exitCode: 1, convID: "conv-1"},
			want:  "agy exited 1",
		},
		{
			name:  "protected path",
			tk:    newTask,
			first: step{edit: write(".github/workflows/check.yml", "on: push\n"), exitCode: 1, convID: "conv-1"},
			want:  "agy exited 1",
		},
		{
			name: "token budget spent",
			tk: func() task.Task {
				tk := newTask()
				tk.Budget.MaxTokens = 300
				return tk
			},
			first: step{edit: write("site.txt", "draft\n"), exitCode: 1, convID: "conv-1", tokens: 300},
			want:  "agy exited 1",
		},
		{
			name: "time budget spent",
			tk: func() task.Task {
				tk := newTask()
				tk.Budget.MaxDuration = task.Duration(10 * time.Minute)
				return tk
			},
			first: step{edit: write("site.txt", "draft\n"), exitCode: 1, convID: "conv-1"},
			tweak: slowClock(4 * time.Minute),
			want:  "agy exited 1",
		},
		{
			name:  "missing conversation id",
			tk:    newTask,
			first: step{edit: write("site.txt", "draft\n"), exitCode: 1, convID: "-"},
			want:  "agy exited 1",
		},
		{
			name:  "denied tool on non-zero exit",
			tk:    newTask,
			first: step{edit: write("site.txt", "draft\n"), exitCode: 1, stderr: `permission denied: required the "command" permission`, convID: "conv-1"},
			want:  "agy exited 1",
		},
		{
			name: "two consecutive stalled turns",
			tk:   newTask,
			steps: []step{
				{edit: write("site.txt", "draft\n"), exitCode: -1, stalled: 20 * time.Minute, convID: "conv-1"},
				{edit: write("site.txt", "draft\n"), exitCode: -1, stalled: 20 * time.Minute, convID: "conv-1"},
			},
			want:  "agy stalled for 20m0s without output",
			calls: 2,
		},
	}

	for _, tc := range cases {
		steps := tc.steps
		if len(steps) == 0 {
			steps = []step{tc.first}
		}
		wantCalls := tc.calls
		if wantCalls == 0 {
			wantCalls = 1
		}
		agent := &fakeAgent{t: t, steps: steps}
		res, _ := executeWith(t, tc.tk(), agent, &fakeReviewer{}, checkScript{}, tc.tweak)
		if res.Outcome != task.Failed || !strings.Contains(res.Reason, tc.want) || len(agent.prompts) != wantCalls {
			t.Errorf("%s: outcome = %s (%s), calls = %d (want %d)", tc.name, res.Outcome, res.Reason, len(agent.prompts), wantCalls)
		}
	}
}

func TestTimeBudgetSpentBeforeTurnStartsStopsNeedsHuman(t *testing.T) {
	t.Parallel()
	tk := newTask()
	tk.Budget.MaxDuration = task.Duration(10 * time.Minute)
	idleAgent := &fakeAgent{t: t}
	res, p := executeWith(t, tk, idleAgent, &fakeReviewer{}, checkScript{}, slowClock(10*time.Minute))
	if res.Outcome != task.NeedsHuman || len(idleAgent.prompts) != 0 || len(res.Rounds) != 1 {
		t.Fatalf("initial turn: result = %+v, calls = %d", res, len(idleAgent.prompts))
	}
	if r := res.Rounds[0]; r.Verdict != "time budget spent" || r.AgentLog != "" || !strings.Contains(res.Reason, "exceeded its 10m0s time budget (10m0s elapsed)") {
		t.Fatalf("initial turn: round = %+v, reason = %q", r, res.Reason)
	}
	if _, err := os.Stat(filepath.Join(p.Out, "change.patch")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("initial turn: change.patch stat err = %v, want not exist", err)
	}

	contAgent := &fakeAgent{t: t, steps: []step{{
		edit:     write("site.txt", "draft\n"),
		exitCode: 1,
		convID:   "conv-mid",
		tokens:   200,
	}}}
	res, p = executeWith(t, tk, contAgent, &fakeReviewer{}, checkScript{}, slowClock(2*time.Minute))
	if res.Outcome != task.NeedsHuman || len(contAgent.prompts) != 1 || res.TotalTokens != 200 {
		t.Fatalf("continuation turn: result = %+v, calls = %d", res, len(contAgent.prompts))
	}
	if r := res.Rounds[0]; r.Verdict != "time budget spent" || !strings.Contains(res.Reason, "exceeded its 10m0s time budget (10m0s elapsed)") {
		t.Fatalf("continuation turn: round = %+v, reason = %q", r, res.Reason)
	}
	patch, err := readFile(p.Out, "change.patch")
	if err != nil || !strings.Contains(string(patch), "+draft") || res.Patch != "change.patch" {
		t.Fatalf("continuation turn: patch = %q, %v, res.Patch = %q", patch, err, res.Patch)
	}
	stepsLog, err := readFile(p.Out, "logs/agent-1.steps.log")
	if err != nil || strings.Contains(string(stepsLog), "continuation conversation=") {
		t.Fatalf("continuation turn: steps log = %q, %v", stepsLog, err)
	}
	if _, err := os.Stat(filepath.Join(p.Out, "logs", "agent-1-cont-1.steps.log")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("continuation turn: cont steps log stat err = %v, want not exist", err)
	}
}

func TestResumedConversationTurnsChargePerTurnTokenDeltas(t *testing.T) {
	t.Parallel()
	agent := &fakeAgent{t: t, steps: []step{
		{
			edit:     write("site.txt", "draft\n"),
			exitCode: 1,
			convID:   "conv-cum",
			numTurns: 1,
			usage:    &agy.Usage{InputTokens: 900, OutputTokens: 100, ThinkingTokens: 40, CacheReadTokens: 2000, TotalTokens: 1000},
		},
		{
			edit:     write("site.txt", "round1\n"),
			outcome:  "done",
			convID:   "conv-cum",
			numTurns: 2,
			usage:    &agy.Usage{InputTokens: 1400, OutputTokens: 200, ThinkingTokens: 90, CacheReadTokens: 3500, TotalTokens: 1600},
		},
		{
			edit:     write("site.txt", "round2\n"),
			outcome:  "done",
			convID:   "conv-cum",
			numTurns: 3,
			usage:    &agy.Usage{InputTokens: 2200, OutputTokens: 300, ThinkingTokens: 130, CacheReadTokens: 6000, TotalTokens: 2500},
		},
	}}
	reviewer := &fakeReviewer{results: []string{blocking, clean}}
	tk := newTask()
	// Cumulative totals across the three turns sum to 5100, whereas true usage is 2500;
	// a 3000-token budget must allow Round 2 when deltas are counted instead of sums.
	tk.Budget.MaxTokens = 3000
	res, _ := executeTask(context.Background(), t, tk, agent, reviewer, checkScript{})
	if res.Outcome != task.ReadyForPR || len(res.Rounds) != 2 || res.TotalTokens != 2500 {
		t.Fatalf("result = %+v", res)
	}
	wantR1 := task.Usage{Input: 1400, Output: 200, Thinking: 90, CacheRead: 3500}
	wantR2 := task.Usage{Input: 800, Output: 100, Thinking: 40, CacheRead: 2500}
	if res.Rounds[0].Tokens != 1600 || res.Rounds[0].Usage != wantR1 {
		t.Fatalf("round 1 = %d, %+v; want 1600, %+v", res.Rounds[0].Tokens, res.Rounds[0].Usage, wantR1)
	}
	if res.Rounds[1].Tokens != 900 || res.Rounds[1].Usage != wantR2 {
		t.Fatalf("round 2 = %d, %+v; want 900, %+v", res.Rounds[1].Tokens, res.Rounds[1].Usage, wantR2)
	}

	// If a resumed turn's counter resets below the previous cumulative total, treat it as standalone.
	resetAgent := &fakeAgent{t: t, steps: []step{
		{
			edit:     write("site.txt", "v1\n"),
			outcome:  "done",
			convID:   "conv-reset",
			numTurns: 1,
			usage:    &agy.Usage{InputTokens: 900, OutputTokens: 100, TotalTokens: 1000},
		},
		{
			edit:     write("site.txt", "v2\n"),
			outcome:  "done",
			convID:   "conv-reset",
			numTurns: 2,
			usage:    &agy.Usage{InputTokens: 360, OutputTokens: 40, TotalTokens: 400},
		},
	}}
	res2, _ := executeTask(context.Background(), t, newTask(), resetAgent, &fakeReviewer{results: []string{blocking, clean}}, checkScript{})
	if res2.Outcome != task.ReadyForPR || res2.TotalTokens != 1400 || res2.Rounds[1].Tokens != 400 {
		t.Fatalf("counter reset result = %+v", res2)
	}

	// Soft-denial recovery where both Turn 1 and the resumed recovery turn report num_turns=1
	// with cumulative conversation usage must charge cur - prev rather than double-counting.
	denialAgent := &fakeAgent{t: t, steps: []step{
		{
			edit:     write("site.txt", "draft\n"),
			stderr:   `permission denied: required the "read_file" permission`,
			convID:   "conv-den-1",
			numTurns: 1,
			usage:    &agy.Usage{InputTokens: 2100, OutputTokens: 100, ThinkingTokens: 30, CacheReadTokens: 4000, TotalTokens: 2200},
		},
		{
			edit:     write("site.txt", "fixed\n"),
			outcome:  "done",
			convID:   "conv-den-1",
			numTurns: 1,
			usage:    &agy.Usage{InputTokens: 2800, OutputTokens: 200, ThinkingTokens: 60, CacheReadTokens: 6000, TotalTokens: 3000},
		},
	}}
	tkDen := newTask()
	tkDen.Budget.MaxTokens = 3500
	res3, _ := executeTask(context.Background(), t, tkDen, denialAgent, &fakeReviewer{results: []string{clean}}, checkScript{})
	wantDen := task.Usage{Input: 2800, Output: 200, Thinking: 60, CacheRead: 6000}
	if res3.Outcome != task.ReadyForPR || len(res3.Rounds) != 1 || res3.TotalTokens != 3000 || res3.Rounds[0].Tokens != 3000 || res3.Rounds[0].Usage != wantDen {
		t.Fatalf("denial recovery num_turns=1 result = %+v; want 3000 tokens and %+v", res3, wantDen)
	}

	// Stalled mid-turn stream reporting num_turns=0 followed by a resumed call reporting num_turns=0
	// with higher cumulative usage must charge cur - prev rather than cur twice.
	stallAgent := &fakeAgent{t: t, steps: []step{
		{
			edit:     write("site.txt", "draft\n"),
			stalled:  time.Minute,
			status:   "ERROR",
			convID:   "conv-stall-0",
			numTurns: 0,
			usage:    &agy.Usage{InputTokens: 1200, OutputTokens: 100, TotalTokens: 1300},
		},
		{
			edit:     write("site.txt", "done\n"),
			outcome:  "done",
			convID:   "conv-stall-0",
			numTurns: 0,
			usage:    &agy.Usage{InputTokens: 1700, OutputTokens: 200, TotalTokens: 1900},
		},
	}}
	res4, _ := executeTask(context.Background(), t, tkDen, stallAgent, &fakeReviewer{results: []string{clean}}, checkScript{})
	wantStall := task.Usage{Input: 1700, Output: 200}
	if res4.Outcome != task.ReadyForPR || len(res4.Rounds) != 1 || res4.TotalTokens != 1900 || res4.Rounds[0].Tokens != 1900 || res4.Rounds[0].Usage != wantStall {
		t.Fatalf("stalled num_turns=0 continuation result = %+v; want 1900 tokens and %+v", res4, wantStall)
	}
}

func TestStageLocalCheckLogsReadOnlyAndRedactSecrets(t *testing.T) {
	t.Parallel()
	tok := "ghp_" + strings.Repeat("a1B2", 9)
	tk := newTask()
	var sawStaged []byte
	var autoLogDir string

	agent := &fakeAgent{t: t}
	agent.steps = []step{
		{edit: write("site.txt", "broken\n"), outcome: "done"},
		{edit: func(t *testing.T, dir string) {
			t.Helper()
			stagedPath := extractStagedPath(t, agent.prompts[1], "round-1-a11y.log")
			autoLogDir = filepath.Dir(stagedPath)
			info, err := os.Stat(stagedPath)
			if err != nil {
				t.Fatalf("staged log stat %q: %v", stagedPath, err)
			}
			if info.Mode().Perm() != 0o600 {
				t.Fatalf("staged log mode = %o, want 0600", info.Mode().Perm())
			}
			sawStaged, err = os.ReadFile(stagedPath)
			if err != nil {
				t.Fatalf("read staged log: %v", err)
			}
			write("site.txt", "fixed\n")(t, dir)
		}, outcome: "done"},
	}

	failCount := 0
	reviewer := &fakeReviewer{results: []string{clean}}
	res, p := executeWith(t, tk, agent, reviewer, checkScript{}, func(d *Deps) {
		d.Exec = func(_ context.Context, _ string, _, argv []string, log io.Writer) error {
			if len(argv) > 0 && argv[len(argv)-1] == "a11y" {
				failCount++
				if failCount == 1 {
					fmt.Fprintf(log, "ROOT_CAUSE: missing aria-label on button\n")
					fmt.Fprintf(log, "%s\nTAIL_MARKER: check aborted\n", strings.Repeat("verbose line\n", 900))
					return errors.New("exit status 1")
				}
			}
			return nil
		}
	})
	if res.Outcome != task.ReadyForPR || len(res.Rounds) != 2 {
		t.Fatalf("result = %+v", res)
	}
	if autoLogDir == "" {
		t.Fatal("autoLogDir was not captured")
	}
	if _, err := os.Stat(autoLogDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("autoLogDir %q still exists after Execute: %v", autoLogDir, err)
	}
	if !strings.Contains(agent.prompts[0], "explicitly permitted to inspect with read and search tools") {
		t.Fatalf("prompt[0] missing updated read-only scope wording:\n%s", agent.prompts[0])
	}
	if !strings.Contains(agent.prompts[1], "TAIL_MARKER: check aborted") || !strings.Contains(agent.prompts[1], "staged read-only at ") {
		t.Fatalf("prompt[1] missing inline tail or staged path:\n%s", agent.prompts[1])
	}
	if !strings.Contains(agent.prompts[1], "ROOT_CAUSE: missing aria-label on button") || !strings.Contains(agent.prompts[1], "... [omitted ") {
		t.Fatalf("prompt[1] expected smart head+tail excerpt with omitted marker:\n%s", agent.prompts[1])
	}
	staged := string(sawStaged)
	if !strings.HasPrefix(staged, "<<<CHECK-LOG-") || !strings.Contains(staged, "ROOT_CAUSE: missing aria-label on button") || !strings.Contains(staged, "TAIL_MARKER: check aborted") {
		t.Fatalf("staged log content mismatch:\n%s", staged)
	}
	patch, err := readFile(p.Out, "change.patch")
	if err != nil || strings.Contains(string(patch), "CHECK-LOG-") || strings.Contains(string(patch), "ROOT_CAUSE") {
		t.Fatalf("change.patch tainted or unreadable: %v\n%s", err, patch)
	}

	// Logs matching secretscan.Found withhold the entire text behind the rule name.
	secretAgent := &fakeAgent{t: t, steps: []step{
		{edit: write("site.txt", "secret\n"), outcome: "done"},
		{edit: write("site.txt", "clean\n"), outcome: "done"},
	}}
	secretCalls := 0
	resSecret, _ := executeWith(t, tk, secretAgent, &fakeReviewer{results: []string{clean}}, checkScript{}, func(d *Deps) {
		d.Exec = func(_ context.Context, _ string, _, argv []string, log io.Writer) error {
			if len(argv) > 0 && argv[len(argv)-1] == "a11y" {
				secretCalls++
				if secretCalls == 1 {
					fmt.Fprintf(log, "ROOT_CAUSE: header\nsecret=%s\n%s\nTAIL_MARKER\n", tok, strings.Repeat("verbose line\n", 900))
					return errors.New("exit status 1")
				}
			}
			return nil
		}
	})
	if resSecret.Outcome != task.ReadyForPR {
		t.Fatalf("secret log result = %+v", resSecret)
	}
	if !strings.Contains(secretAgent.prompts[1], "[REDACTED: GitHub token]") {
		t.Fatalf("prompt[1] missing credential redaction notice:\n%s", secretAgent.prompts[1])
	}
	if strings.Contains(secretAgent.prompts[1], tok) {
		t.Fatalf("prompt[1] leaked secret token:\n%s", secretAgent.prompts[1])
	}
	if !strings.Contains(secretAgent.prompts[1], "ROOT_CAUSE: header") || !strings.Contains(secretAgent.prompts[1], "TAIL_MARKER") {
		t.Fatalf("prompt[1] dropped non-secret head/tail lines:\n%s", secretAgent.prompts[1])
	}

	// Short failing logs fit inline without staging a file.
	shortAgent := &fakeAgent{t: t, steps: []step{
		{edit: write("site.txt", "v1\n"), outcome: "done"},
		{edit: write("site.txt", "v2\n"), outcome: "done"},
	}}
	shortCalls := 0
	resShort, _ := executeWith(t, tk, shortAgent, &fakeReviewer{results: []string{clean}}, checkScript{}, func(d *Deps) {
		d.Exec = func(_ context.Context, _ string, _, argv []string, log io.Writer) error {
			if len(argv) > 0 && argv[len(argv)-1] == "a11y" {
				shortCalls++
				if shortCalls == 1 {
					fmt.Fprintln(log, "SHORT_ERR: bad contrast")
					return errors.New("exit status 1")
				}
			}
			return nil
		}
	})
	if resShort.Outcome != task.ReadyForPR {
		t.Fatalf("short log result = %+v", resShort)
	}
	if strings.Contains(shortAgent.prompts[1], "staged read-only") {
		t.Fatalf("short log unexpectedly cited staged path:\n%s", shortAgent.prompts[1])
	}
}

func TestResolveStagesFullCheckTextAndClipsOverThreads(t *testing.T) {
	t.Parallel()
	awsKey := "AKIA" + strings.Repeat("Z9X8", 4)
	tk := newResolveTask(t)
	tk.PR.Checks = []task.Check{
		{ID: "C1", Name: "lint", Summary: "lint ok"},
		{ID: "C2", Name: "unit", Summary: "2 failed", Text: "FULL_TEST_OUTPUT\nline2\nend"},
		{ID: "C3", Name: "build", Summary: strings.Repeat("E", turn.MaxCheckSummary+250)},
		{ID: "C4", Name: "creds", Summary: "failed", Text: "BEFORE_KEY\nsecret=" + awsKey + "\nAFTER_KEY"},
	}
	logDir := t.TempDir()
	var sawC2, sawC3, sawC4 []byte
	var agent *fakeAgent
	agent = &fakeAgent{t: t, steps: []step{
		{
			edit: func(t *testing.T, dir string) {
				t.Helper()
				p2 := extractStagedPath(t, agent.prompts[0], "check-c2.log")
				p3 := extractStagedPath(t, agent.prompts[0], "check-c3.log")
				p4 := extractStagedPath(t, agent.prompts[0], "check-c4.log")
				if strings.Contains(agent.prompts[0], "check-c1.log") {
					t.Fatalf("unexpected staged file for short C1 summary:\n%s", agent.prompts[0])
				}
				var rerr error
				if sawC2, rerr = os.ReadFile(p2); rerr != nil {
					t.Fatalf("read check-c2.log: %v", rerr)
				}
				if sawC3, rerr = os.ReadFile(p3); rerr != nil {
					t.Fatalf("read check-c3.log: %v", rerr)
				}
				if sawC4, rerr = os.ReadFile(p4); rerr != nil {
					t.Fatalf("read check-c4.log: %v", rerr)
				}
				write("site.txt", "fixed\n")(t, dir)
			},
			outcome: "done",
			threads: `[{"id":"T1","verdict":"fixed","note":"ok"},{"id":"T2","verdict":"fixed","note":"ok"},{"id":"C1","verdict":"fixed","note":"ok"},{"id":"C2","verdict":"fixed","note":"ok"},{"id":"C3","verdict":"fixed","note":"ok"},{"id":"C4","verdict":"fixed","note":"ok"}]`,
		},
	}}
	res, _ := executeWith(t, tk, agent, &fakeReviewer{results: []string{clean}}, checkScript{}, func(d *Deps) {
		d.LogDir = logDir
		d.ReadOnlyDirs = []string{logDir}
	})
	if res.Outcome != task.ReadyForPR {
		t.Fatalf("resolve result = %+v", res)
	}
	if !strings.HasPrefix(string(sawC2), "<<<CHECK-C2-") || !strings.Contains(string(sawC2), "FULL_TEST_OUTPUT") {
		t.Fatalf("check-c2.log mismatch:\n%s", sawC2)
	}
	if !strings.Contains(string(sawC3), strings.Repeat("E", turn.MaxCheckSummary+250)) {
		t.Fatalf("check-c3.log truncated full summary unexpectedly")
	}
	if !strings.HasPrefix(string(sawC4), "<<<CHECK-C4-") || !strings.Contains(string(sawC4), "[REDACTED: AWS access key]") || strings.Contains(string(sawC4), awsKey) || !strings.Contains(string(sawC4), "BEFORE_KEY") || !strings.Contains(string(sawC4), "AFTER_KEY") {
		t.Fatalf("check-c4.log mismatch:\n%s", sawC4)
	}

	// When many checks exceed MaxThreads combined, CheckList shrinks inline summaries
	// so every check's staged path stays visible.
	manyChecks := make([]task.Check, 24)
	stagedMap := map[string]string{}
	for i := range manyChecks {
		id := fmt.Sprintf("C%d", i+1)
		manyChecks[i] = task.Check{ID: id, Name: "suite-" + id, Summary: id + ": " + strings.Repeat("S", turn.MaxCheckSummary-100)}
		stagedMap[id] = filepath.Join(logDir, fmt.Sprintf("check-c%d.log", i+1))
	}
	rendered, over := turn.CheckList(manyChecks, stagedMap)
	if !over {
		t.Fatal("expected CheckList to report maxThreads overflow")
	}
	if !strings.Contains(rendered, stagedMap["C1"]) || !strings.Contains(rendered, stagedMap["C24"]) {
		t.Fatalf("overflow CheckList dropped staged paths:\n%s", rendered)
	}
}

func TestResolveStagesOversizedOwnerCommentsAndWithholdsCredentials(t *testing.T) {
	t.Parallel()
	// KindResolve stages >maxAsk owner comments (fenced) in logDir, keeps short comments
	// inline-only, and withholds credential-bearing comments before staging or prompting.
	awsKey := "AKIA" + strings.Repeat("Z9X8", 4)
	longTailAsk := "FINAL_OWNER_REQUEST: rename greeting to welcome"
	tk := newResolveTask(t)
	tk.PR.Threads = nil
	tk.PR.Comments = []task.PRComment{
		{
			ID:        "P1",
			CommentID: 701,
			Author:    "jkjamies",
			Body:      strings.Repeat("context line before tail\n", 300) + longTailAsk,
		},
		{
			ID:        "P2",
			CommentID: 702,
			Author:    "jkjamies",
			Body:      "short second comment",
		},
		{
			ID:        "P3",
			CommentID: 703,
			Author:    "jkjamies",
			Body:      strings.Repeat("before key\n", 300) + "tok=" + awsKey,
		},
	}
	logDir := t.TempDir()
	var sawP1 []byte
	var agent *fakeAgent
	agent = &fakeAgent{t: t, steps: []step{{
		edit: func(t *testing.T, dir string) {
			t.Helper()
			p1 := extractStagedPath(t, agent.prompts[0], "comment-p1.log")
			if strings.Contains(agent.prompts[0], "comment-p2.log") || strings.Contains(agent.prompts[0], "comment-p3.log") {
				t.Fatalf("unexpected staged file for P2/P3:\n%s", agent.prompts[0])
			}
			if strings.Contains(agent.prompts[0], awsKey) || !strings.Contains(agent.prompts[0], "[REDACTED: AWS access key]") {
				t.Fatalf("P3 credential not redacted in prompt:\n%s", agent.prompts[0])
			}
			var rerr error
			if sawP1, rerr = os.ReadFile(p1); rerr != nil {
				t.Fatalf("read comment-p1.log: %v", rerr)
			}
			write("site.txt", "welcome\n")(t, dir)
		},
		outcome: "done",
		threads: `[{"id":"P1","verdict":"fixed","note":"renamed to welcome"},{"id":"P2","verdict":"invalid","note":"already covered"},{"id":"P3","verdict":"needs_person","note":"credential withheld"}]`,
	}}}
	res, _ := executeWith(t, tk, agent, &fakeReviewer{results: []string{clean}}, checkScript{}, func(d *Deps) {
		d.LogDir = logDir
		d.ReadOnlyDirs = []string{logDir}
	})
	if res.Outcome != task.ReadyForPR {
		t.Fatalf("resolve oversized comment result = %+v", res)
	}
	if !strings.HasPrefix(string(sawP1), "<<<COMMENT-P1-") || !strings.Contains(string(sawP1), longTailAsk) {
		t.Fatalf("comment-p1.log mismatch:\n%s", sawP1)
	}
}

func TestResolveOnlyUsesAcceptedSuccessThreadVerdicts(t *testing.T) {
	t.Parallel()
	tk := newResolveTask(t)
	agent := &fakeAgent{t: t, steps: []step{
		{
			edit:    write("site.txt", "draft\n"),
			status:  "ERROR",
			outcome: "done",
			convID:  "conv-err",
			threads: `[{"id":"T1","verdict":"fixed","note":"stale from error"},{"id":"T2","verdict":"invalid","note":"stale from error"}]`,
		},
		{
			edit:    write("site.txt", "hello\n"),
			outcome: "done",
			convID:  "conv-err",
			threads: `[]`,
		},
	}}
	res, _ := executeTask(context.Background(), t, tk, agent, &fakeReviewer{results: []string{clean}}, checkScript{})
	if res.Outcome != task.ReadyForPR || len(res.Threads) != 2 {
		t.Fatalf("result = %+v", res)
	}
	for _, th := range res.Threads {
		if th.Verdict != task.VerdictNeedsPerson {
			t.Fatalf("thread %s verdict = %q (%q); want needs_person after empty accepted report", th.ID, th.Verdict, th.Note)
		}
	}
}

func TestResolveResumedStaleStructuredOutputRecoversAndRejectsUnrecovered(t *testing.T) {
	t.Parallel()

	t.Run("recovers stale thread report on resumed denial and applies fresh verdicts", func(t *testing.T) {
		tk := newResolveTask(t)
		agent := &fakeAgent{t: t, steps: []step{
			{
				edit:          write("site.txt", "partial\n"),
				outcome:       "done",
				response:      "-",
				convID:        "conv-res-stale",
				deniedActions: `["command"]`,
				threads:       `[{"id":"T1","verdict":"invalid","note":"stale"},{"id":"T2","verdict":"invalid","note":"stale"}]`,
			},
			{
				edit:    write("site.txt", "hello\n"),
				outcome: "done",
				convID:  "conv-res-stale",
				threads: `[{"id":"T1","verdict":"fixed","note":"fresh T1"},{"id":"T2","verdict":"fixed","note":"fresh T2"}]`,
			},
		}}
		res, _ := executeTask(context.Background(), t, tk, agent, &fakeReviewer{results: []string{clean}}, checkScript{})
		if res.Outcome != task.ReadyForPR || len(agent.prompts) != 2 || len(res.Threads) != 2 {
			t.Fatalf("result = %+v, prompts=%d", res, len(agent.prompts))
		}
		if res.Threads[0].Verdict != task.VerdictFixed || res.Threads[0].Note != "fresh T1" || res.Threads[1].Note != "fresh T2" {
			t.Fatalf("threads = %+v; want fresh verdicts after recovery", res.Threads)
		}
	})

	t.Run("unrecovered stale abort fails rather than trusting stale threads", func(t *testing.T) {
		tk := newResolveTask(t)
		agent := &fakeAgent{t: t, steps: []step{
			{
				edit:          write("site.txt", "partial-1\n"),
				outcome:       "done",
				response:      "-",
				convID:        "conv-res-fail",
				deniedActions: `["command"]`,
				threads:       `[{"id":"T1","verdict":"fixed","note":"stale 1"},{"id":"T2","verdict":"fixed","note":"stale 2"}]`,
			},
			{
				edit:          write("site.txt", "partial-2\n"),
				outcome:       "done",
				response:      "-",
				convID:        "conv-res-fail",
				deniedActions: `["command"]`,
				threads:       `[{"id":"T1","verdict":"fixed","note":"stale 1"},{"id":"T2","verdict":"fixed","note":"stale 2"}]`,
			},
		}}
		res, _ := executeTask(context.Background(), t, tk, agent, &fakeReviewer{}, checkScript{})
		if res.Outcome != task.Failed || !strings.Contains(res.Reason, "no structured output") || !strings.Contains(res.Reason, "agy denied command") {
			t.Fatalf("unrecovered resolve abort = %+v; want Failed citing no structured output and denied command", res)
		}
		if len(res.Threads) != 2 {
			t.Fatalf("unrecovered resolve abort threads = %+v, want 2 unanswered outcomes", res.Threads)
		}
		for _, th := range res.Threads {
			if th.Verdict != task.VerdictNeedsPerson || th.Note != "the agent did not answer this thread" {
				t.Fatalf("unrecovered resolve abort leaked stale thread verdict = %+v", res.Threads)
			}
		}
	})
}
