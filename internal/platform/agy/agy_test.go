package agy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestProblems(t *testing.T) {
	cases := map[string]struct {
		run  Run
		want string
	}{
		"stalled turn":      {Run{ExitCode: -1, Stalled: 20 * time.Minute}, "agy stalled for 20m0s without output"},
		"max duration turn": {Run{ExitCode: -1, TimedOut: 2 * time.Hour}, "agy exceeded 2h0m0s max duration"},
		// Seen in testing: SUCCESS, but the structured output was null.
		"null structured output":    {Run{Stdout: []byte(`{"conversation_id":"c","status":"SUCCESS","structured_output":null}`)}, "no structured output"},
		"missing structured output": {Run{Stdout: []byte(`{"conversation_id":"c","status":"SUCCESS"}`)}, "no structured output"},
		// A fix round would start a fresh conversation that never saw the brief.
		"no conversation id": {Run{Stdout: []byte(`{"status":"SUCCESS","structured_output":{"outcome":"done"}}`)}, "no conversation id"},
		"error status":       {Run{Stdout: []byte(`{"status":"ERROR","error":"boom"}`)}, `status "ERROR"`},
		"non-zero exit":      {Run{ExitCode: 1, Stdout: []byte(`{"status":"SUCCESS"}`)}, "exited 1"},
		"unparseable stdout": {Run{Stdout: []byte(`not json`)}, `status ""`},
		"unknown outcome":    {Run{Stdout: []byte(`{"conversation_id":"c","status":"SUCCESS","structured_output":{"outcome":"maybe"}}`)}, `outcome "maybe"`},
		// The task's token budget can't be kept without it.
		"no usage": {Run{Stdout: []byte(`{"conversation_id":"c","status":"SUCCESS","structured_output":{"outcome":"done"}}`)}, "no token usage"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			if p := Parse(c.run).Problem(); !strings.Contains(p, c.want) {
				t.Fatalf("Problem() = %q, want it to mention %q", p, c.want)
			}
		})
	}
}

func TestRunTurnOptsStreamsProgressAndUsesRunnerSteps(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "fake-agy")
	script := "#!/bin/sh\n" +
		"echo '{\"event\":\"init\",\"conversation_id\":\"c-live\"}'\n" +
		"echo '{\"event\":\"step_update\",\"step_update\":{\"step_index\":1,\"state\":\"DONE\",\"duration_seconds\":0.25,\"tool_info\":{\"name\":\"read_file\",\"parameters\":{\"Path\":\"main.go\"}},\"usage\":{\"total_tokens\":77}}}'\n" +
		"echo '{\"event\":\"result\",\"result\":{\"status\":\"SUCCESS\",\"structured_output\":{\"outcome\":\"done\",\"summary\":\"ok\",\"files_changed\":[\"main.go\"],\"checks_run\":[]},\"usage\":{\"total_tokens\":99}}}'\n"
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	var runnerSteps bytes.Buffer
	r := Runner{Bin: bin, SchemaPath: filepath.Join(dir, "schema.json"), Steps: &runnerSteps}
	var seen []TurnProgress
	run, err := r.RunTurnOpts(context.Background(), dir, "hi", "", TurnOpts{
		OnProgress: func(p TurnProgress) {
			seen = append(seen, p)
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if run.Problem() != "" || run.Envelope.Usage == nil || run.Envelope.Usage.TotalTokens != 99 {
		t.Fatalf("run = %+v, problem=%q", run, run.Problem())
	}
	if !strings.Contains(runnerSteps.String(), "step 1 read_file main.go (0.25s)") {
		t.Fatalf("runnerSteps = %q", runnerSteps.String())
	}
	if len(seen) != 3 || seen[1].Usage == nil || seen[1].Usage.TotalTokens != 77 || seen[2].Usage.TotalTokens != 99 {
		t.Fatalf("seen progress = %+v", seen)
	}
}

func TestEnvelopeErrorDetailAndProblem(t *testing.T) {
	tok := "ghp_" + strings.Repeat("d4E5", 9)
	cases := map[string]struct {
		raw  json.RawMessage
		want string
	}{
		"empty":           {nil, ""},
		"null":            {json.RawMessage(`null`), ""},
		"blank string":    {json.RawMessage(`"  \n\t "`), ""},
		"empty object":    {json.RawMessage(`{}`), ""},
		"non message":     {json.RawMessage(`123`), ""},
		"string":          {json.RawMessage(`"failed to start conversation:\n\tbackend returned an empty conversation id"`), "failed to start conversation: backend returned an empty conversation id"},
		"message object":  {json.RawMessage(`{"message":"503 Service Unavailable"}`), "503 Service Unavailable"},
		"long string":     {json.RawMessage(`"` + strings.Repeat("a", maxErrorDetailRunes+10) + `"`), strings.Repeat("a", maxErrorDetailRunes) + "..."},
		"secret past cap": {json.RawMessage(`"` + strings.Repeat("x", maxErrorDetailRunes+20) + " " + tok + `"`), withheldBreadcrumb},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if got := (Envelope{Error: tc.raw}).ErrorDetail(); got != tc.want {
				t.Fatalf("ErrorDetail() = %q, want %q", got, tc.want)
			}
		})
	}

	rExitNoErr := Run{ExitCode: 2, Envelope: Envelope{Status: "ERROR"}}
	if got := rExitNoErr.Problem(); got != "agy exited 2" {
		t.Fatalf("exit without detail Problem() = %q", got)
	}
	rExitWithErr := Run{ExitCode: 1, Envelope: Envelope{Status: "ERROR", Error: json.RawMessage(`"failed to start conversation: backend returned an empty conversation id"`)}}
	if got := rExitWithErr.Problem(); got != "agy exited 1: failed to start conversation: backend returned an empty conversation id" {
		t.Fatalf("exit with detail Problem() = %q", got)
	}
	rStatusWithErr := Run{Envelope: Envelope{Status: "ERROR", Error: json.RawMessage(`{"message":"connection reset"}`)}}
	if got := rStatusWithErr.Problem(); got != `agy status "ERROR": connection reset` {
		t.Fatalf("status with detail Problem() = %q", got)
	}
	rStatusSecret := Run{ExitCode: 1, Envelope: Envelope{Status: "ERROR", Error: json.RawMessage(`"bad auth ` + tok + `"`)}}
	if got := rStatusSecret.Problem(); got != "agy exited 1: [credential withheld]" || strings.Contains(got, "ghp_") {
		t.Fatalf("secret Problem() = %q", got)
	}
}

func TestDefaultSleepRespectsTimerAndContext(t *testing.T) {
	if err := defaultSleep(context.Background(), time.Millisecond); err != nil {
		t.Fatalf("defaultSleep(1ms) = %v, want nil", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := defaultSleep(ctx, time.Minute); !errors.Is(err, context.Canceled) {
		t.Fatalf("defaultSleep(canceled) = %v, want context.Canceled", err)
	}
	transientRun := Run{ExitCode: 1, Envelope: Envelope{Status: "ERROR", Error: json.RawMessage(`"failed to start conversation"`)}}
	if shouldRetryStartup(transientRun, false, context.Canceled) {
		t.Fatal("shouldRetryStartup() with cancelled context = true, want false")
	}
	if shouldRetryStartup(Run{ExitCode: 1, Stalled: time.Second, Envelope: transientRun.Envelope}, false, nil) {
		t.Fatal("shouldRetryStartup() with Stalled = true, want false")
	}
	if shouldRetryStartup(Run{ExitCode: 1, TimedOut: time.Second, Envelope: transientRun.Envelope}, false, nil) {
		t.Fatal("shouldRetryStartup() with TimedOut = true, want false")
	}
	if shouldRetryStartup(Run{ExitCode: 1, Envelope: Envelope{Status: "ERROR", Error: transientRun.Envelope.Error, Usage: &Usage{TotalTokens: 5}}}, false, nil) {
		t.Fatal("shouldRetryStartup() with nonzero TotalTokens = true, want false")
	}
	if shouldRetryStartup(Run{ExitCode: 1, Envelope: Envelope{Status: "ERROR", Error: transientRun.Envelope.Error, Usage: &Usage{CacheReadTokens: 10}}}, false, nil) {
		t.Fatal("shouldRetryStartup() with nonzero CacheReadTokens = true, want false")
	}
	longPerm := Run{ExitCode: 1, Envelope: Envelope{Status: "ERROR", Error: json.RawMessage(`"` + strings.Repeat("x", maxErrorDetailRunes+20) + ` 401 unauthorized"`)}}
	if shouldRetryStartup(longPerm, false, nil) {
		t.Fatal("shouldRetryStartup() missed permanent error suffix past truncation cap")
	}
	longTrans := Run{ExitCode: 1, Envelope: Envelope{Status: "ERROR", Error: json.RawMessage(`"` + strings.Repeat("x", maxErrorDetailRunes+20) + ` 503 service unavailable"`)}}
	if !shouldRetryStartup(longTrans, false, nil) {
		t.Fatal("shouldRetryStartup() missed transient error suffix past truncation cap")
	}
	if shouldRetryStartup(Run{ExitCode: 1, TokenBudgetExceeded: true, TokenLimit: 500, Envelope: transientRun.Envelope}, false, nil) {
		t.Fatal("shouldRetryStartup() with TokenBudgetExceeded = true, want false")
	}
}

func TestUsageBudgetTokensAndProblem(t *testing.T) {
	t.Parallel()
	if got := (Usage{InputTokens: 1000, OutputTokens: 200, CacheReadTokens: 5000}).BudgetTokens(); got != 1700 {
		t.Fatalf("breakdown BudgetTokens() = %d, want 1700", got)
	}
	if got := (Usage{InputTokens: -10, OutputTokens: 200, CacheReadTokens: -50}).BudgetTokens(); got != 200 {
		t.Fatalf("clamped breakdown BudgetTokens() = %d, want 200", got)
	}
	if got := (Usage{TotalTokens: 750}).BudgetTokens(); got != 750 {
		t.Fatalf("total-only BudgetTokens() = %d, want 750", got)
	}
	if got := (Usage{TotalTokens: -5}).BudgetTokens(); got != 0 {
		t.Fatalf("negative total-only BudgetTokens() = %d, want 0", got)
	}
	if got := (Run{TokenBudgetExceeded: true, TokenLimit: 4000}).Problem(); got != "agy exceeded 4000 token budget" {
		t.Fatalf("Problem() = %q, want %q", got, "agy exceeded 4000 token budget")
	}
}
