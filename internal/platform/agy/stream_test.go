package agy

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestParseTrustedRun(t *testing.T) {
	run := Parse(Run{Stdout: []byte(`{"conversation_id":"c1","status":"SUCCESS","structured_output":{"outcome":"done","summary":"added lastmod","files_changed":["a"],"checks_run":["npm run build"]},"usage":{"total_tokens":1234}}`)})
	if p := run.Problem(); p != "" {
		t.Fatalf("Problem() = %q, want trusted", p)
	}
	if run.Report.Summary != "added lastmod" || run.Envelope.Usage.TotalTokens != 1234 || run.Envelope.ConversationID != "c1" {
		t.Fatalf("parsed %+v", run)
	}
}

func TestParseStreamJSONAndFallbackConversation(t *testing.T) {
	stream := strings.Join([]string{
		`{"event":"init","conversation_id":"c-stream"}`,
		"",
		`{"event":"step_update","step_index":0,"step_type":"tool_call","tool_name":"read_file","path":"main.go"}`,
		`{"event":"result","result":{"status":"SUCCESS","finished_reason":"STOP","structured_output":{"outcome":"done","summary":"streamed","files_changed":["main.go"],"checks_run":["go test ./..."]},"usage":{"input_tokens":100,"output_tokens":50,"total_tokens":150}}}`,
	}, "\n") + "\n"
	run := Parse(Run{Stdout: []byte(stream)})
	if p := run.Problem(); p != "" {
		t.Fatalf("Problem() = %q, want trusted", p)
	}
	if run.Envelope.ConversationID != "c-stream" || run.Report.Summary != "streamed" || run.Envelope.Usage.TotalTokens != 150 {
		t.Fatalf("parsed %+v", run)
	}

	flat := `{"event":"result","conversation_id":"c-flat","status":"SUCCESS","finished_reason":"STOP","structured_output":{"outcome":"blocked","summary":"need decision","files_changed":[],"checks_run":[],"open_questions":["which?"]},"usage":{"total_tokens":42}}`
	if got := Parse(Run{Stdout: []byte(flat)}); got.Problem() != "" || got.Envelope.ConversationID != "c-flat" {
		t.Fatalf("flat result = %+v, problem %q", got, got.Problem())
	}

	aborted := strings.Join([]string{
		`{"event":"init","conversation_id":"c-aborted"}`,
		`{"event":"step_update","step_index":1,"tool_name":"edit_file"}`,
	}, "\n")
	early := Parse(Run{ExitCode: 1, Stdout: []byte(aborted)})
	if early.Envelope.ConversationID != "c-aborted" || early.Problem() != "agy exited 1" {
		t.Fatalf("early exit = %+v, problem %q", early, early.Problem())
	}
}

func TestWatchIgnoresIdleTimerAfterResult(t *testing.T) {
	state := newStreamState(time.Now(), nil, maxRetainedStdout)
	res := `{"event":"result","status":"SUCCESS"}` + "\n"
	state.handleLine([]byte(res))
	done := make(chan struct{})
	ready := make(chan struct{})
	canceled := false
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		close(ready)
		state.watch(func() { canceled = true }, done, time.Millisecond, 0)
	}()
	<-ready
	time.Sleep(30 * time.Millisecond)
	close(done)
	wg.Wait()
	got := state.collect()
	if canceled || got.Stalled != 0 {
		t.Fatalf("watch() after result: canceled = %v, stalled = %s; want false, 0", canceled, got.Stalled)
	}
}

func TestWriteBreadcrumbWithholdsCredentials(t *testing.T) {
	tok := "ghp_" + strings.Repeat("a1B2", 9)
	var steps bytes.Buffer
	state := newStreamState(time.Now(), &steps, maxRetainedStdout)
	line0 := `{"event":"init","conversation_id":"c-redact"}` + "\n"
	// Place the token across cleanLabel's 96-rune truncation boundary so
	// truncation cannot split it past secretscan.
	line1 := `{"event":"step_update","step_index":0,"step_type":"thinking","summary":"` + strings.Repeat("x", 80) + " " + tok + `"}` + "\n"
	line2 := `{"event":"step_update","step_index":1,"tool_name":"read_file","path":"agy.go"}` + "\n"
	state.writeStdout([]byte(line0 + line1 + line2))

	got := steps.String()
	if strings.Contains(got, "ghp_") || strings.Contains(got, strings.Repeat("x", 20)) {
		t.Fatalf("step log leaked credential-bearing step:\n%s", got)
	}
	for _, want := range []string{"init conversation=c-redact\n", "[credential withheld]\n", "step 1 read_file agy.go\n"} {
		if !strings.Contains(got, want) {
			t.Fatalf("step log = %q, want %q", got, want)
		}
	}

	var direct bytes.Buffer
	msg := "[+0.2s] step " + tok
	writeBreadcrumb(&direct, msg)
	if direct.String() != "[credential withheld]\n" {
		t.Fatalf("writeBreadcrumb() = %q, want %q", direct.String(), "[credential withheld]\n")
	}
}

func TestNestedStepUpdateBreadcrumbsAndDedup(t *testing.T) {
	tmp := t.TempDir()
	realWS := filepath.Join(tmp, "real-ws")
	if err := os.MkdirAll(realWS, 0o700); err != nil {
		t.Fatal(err)
	}
	resolvedWS, err := filepath.EvalSymlinks(realWS)
	if err != nil {
		t.Fatal(err)
	}
	linkWS := filepath.Join(tmp, "link-ws")
	if err := os.Symlink(realWS, linkWS); err != nil {
		t.Fatal(err)
	}

	var steps bytes.Buffer
	var progress []TurnProgress
	state := newStreamState(time.Now(), &steps, maxRetainedStdout)
	state.setWorkDir(linkWS)
	state.onProgress = func(p TurnProgress) {
		progress = append(progress, p)
	}

	lines := []string{
		`{"event":"step_update","step_update":{"conversation_id":"c-nest","step_index":261,"state":"CORTEX_STEP_STATE_ACTIVE","step_type":"tool_call","tool_info":{"name":"read_file","parameters":{"Path":"` + resolvedWS + `/internal/gitx/merge_test.go"}},"usage":{"input_tokens":10,"output_tokens":5,"total_tokens":15}}}`,
		`{"event":"step_update","step_update":{"step_index":261,"state":"CORTEX_STEP_STATE_ACTIVE","step_type":"tool_call","tool_info":{"name":"read_file","parameters":{"Path":"` + resolvedWS + `/internal/gitx/merge_test.go"}},"usage":{"input_tokens":12,"output_tokens":8,"total_tokens":20}}}`,
		`{"event":"step_update","step_update":{"step_index":261,"state":"CORTEX_STEP_STATE_DONE","step_type":"tool_call","duration_seconds":1.06,"tool_info":{"name":"read_file","parameters":{"Path":"` + linkWS + `/internal/gitx/merge_test.go"}},"usage":{"input_tokens":12,"output_tokens":18,"total_tokens":30}}}`,
		`{"event":"step_update","step_update":{"step_index":262,"state":"ERROR","duration_ms":250,"tool_calls":[{"name":"grep_search","args":{"Query":"fix lint errors"}}]}}`,
		`{"event":"step_update","step_update":{"step_index":263,"state":"QUEUED","tool_args":{"Pattern":"foo"},"tool_name":"grep_search","duration_seconds":0.5}}`,
		`{"event":"custom_note"}`,
		`{"event":"result","result":{"conversation_id":"c-nest","status":"SUCCESS","structured_output":{"outcome":"done","summary":"ok","files_changed":[],"checks_run":[]},"usage":{"input_tokens":20,"output_tokens":30,"total_tokens":50}}}`,
	}
	state.writeStdout([]byte(strings.Join(lines, "\n")))
	state.collect()

	got := steps.String()
	if count := strings.Count(got, "step 261 read_file internal/gitx/merge_test.go [active]"); count != 1 {
		t.Fatalf("active step 261 written %d times, want 1:\n%s", count, got)
	}
	for _, want := range []string{
		"step 261 read_file internal/gitx/merge_test.go [active] conversation=c-nest",
		"step 261 read_file internal/gitx/merge_test.go (1.06s)",
		`step 262 grep_search "fix lint errors" [error] (250ms)`,
		"step 263 grep_search foo [queued] (0.50s)",
		"step custom_note",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("steps missing %q:\n%s", want, got)
		}
	}
	if len(progress) != 7 {
		t.Fatalf("progress events = %d, want 7", len(progress))
	}
	if progress[0].Usage == nil || progress[0].Usage.TotalTokens != 15 || !progress[0].TurnDelta || progress[0].LastStepUsage == nil || progress[0].LastStepUsage.TotalTokens != 15 {
		t.Fatalf("progress[0] = %+v, want TurnDelta=true total 15", progress[0])
	}
	if progress[2].ToolName != "read_file" || progress[2].Target != "internal/gitx/merge_test.go" || progress[2].StepState != "done" || !progress[2].TurnDelta || progress[2].Usage == nil || progress[2].Usage.TotalTokens != 30 {
		t.Fatalf("progress[2] = %+v", progress[2])
	}
	last := progress[len(progress)-1]
	if last.StepState != "result" || last.TurnDelta || last.Usage == nil || last.Usage.TotalTokens != 50 || last.LastStepUsage == nil || last.LastStepUsage.TotalTokens != 30 {
		t.Fatalf("last progress = %+v", last)
	}
}

func TestProgressWithoutStepsAndCredentialRedaction(t *testing.T) {
	tok := "ghp_" + strings.Repeat("b2C3", 9)
	var progress []TurnProgress
	state := newStreamState(time.Now(), nil, maxRetainedStdout)
	state.setWorkDir("")
	state.setWorkDir(filepath.Join(t.TempDir(), "nonexistent"))
	state.onProgress = func(p TurnProgress) {
		progress = append(progress, p)
	}
	state.writeStdout([]byte(strings.Join([]string{
		`{"event":"init","conversation_id":"c-only"}`,
		`{"event":"step_update","step_update":{"step_index":0,"tool_name":"read_file","tool_info":{"name":"read_file","parameters":{"Path":"/other/outside.go"}}}}`,
		`{"event":"step_update","step_index":1,"tool_info":{"name":"grep_search","parameters":{"Query":"` + tok + `"}}}` + "\n",
	}, "\n")))

	if len(progress) != 3 {
		t.Fatalf("progress count = %d, want 3", len(progress))
	}
	if progress[1].Target != "/other/outside.go" {
		t.Fatalf("outside path modified to %q", progress[1].Target)
	}
	if strings.Contains(progress[2].Breadcrumb, "ghp_") || strings.Contains(progress[2].Target, "ghp_") {
		t.Fatalf("TurnProgress leaked credential: %+v", progress[2])
	}
	if progress[2].Breadcrumb != withheldBreadcrumb || progress[2].Target != withheldBreadcrumb || progress[2].ToolName != "" {
		t.Fatalf("credential TurnProgress = %+v, want redacted", progress[2])
	}
	if got := cleanLabel(tok, 48); got != withheldBreadcrumb {
		t.Fatalf("cleanLabel(token) = %q, want %q", got, withheldBreadcrumb)
	}
}

func TestParseFallbackUsageFromStepUpdate(t *testing.T) {
	aborted := strings.Join([]string{
		`{"event":"init","conversation_id":"c-partial"}`,
		`{"event":"step_update","step_update":{"step_index":4,"state":"ACTIVE","usage":{"input_tokens":80,"output_tokens":40,"total_tokens":120}}}`,
	}, "\n") + "\n"
	got := Parse(Run{ExitCode: 1, Stdout: []byte(aborted)})
	if got.Envelope.Usage == nil || got.Envelope.Usage.TotalTokens != 120 || !got.UsageIsTurnDelta {
		t.Fatalf("fallback usage = %+v, UsageIsTurnDelta=%v, want 120, true", got.Envelope.Usage, got.UsageIsTurnDelta)
	}
	if got.Problem() != "agy exited 1" {
		t.Fatalf("Problem() = %q, want agy exited 1", got.Problem())
	}

	// A successful run whose terminal result omits usage must stay untrusted even
	// when earlier step_update events reported intra-turn usage.
	noResultUsage := strings.Join([]string{
		`{"event":"init","conversation_id":"c-no-final-usage"}`,
		`{"event":"step_update","step_update":{"step_index":1,"state":"DONE","usage":{"total_tokens":120}}}`,
		`{"event":"result","result":{"status":"SUCCESS","structured_output":{"outcome":"done","summary":"ok","files_changed":[],"checks_run":[]}}}`,
	}, "\n") + "\n"
	missing := Parse(Run{Stdout: []byte(noResultUsage)})
	if missing.Envelope.Usage != nil || missing.UsageIsTurnDelta {
		t.Fatalf("SUCCESS without result usage kept Envelope.Usage = %+v, UsageIsTurnDelta=%v, want nil, false", missing.Envelope.Usage, missing.UsageIsTurnDelta)
	}
	if gotProb := missing.Problem(); gotProb != "agy reported no token usage" {
		t.Fatalf("Problem() = %q, want agy reported no token usage", gotProb)
	}

	// collect carries accumulated multi-step usage past maxRetainedStdout into Parse for failed runs.
	state := newStreamState(time.Now(), nil, 128)
	state.writeStdout([]byte(`{"event":"step_update","step_update":{"step_index":1,"state":"ACTIVE","usage":{"total_tokens":50}}}` + "\n"))
	state.writeStdout([]byte(`{"event":"step_update","step_update":{"step_index":2,"state":"ACTIVE","path":"` + strings.Repeat("x/", 80) + `file.go","usage":{"total_tokens":340}}}` + "\n"))
	collected := state.collect()
	collected.ExitCode = 1
	parsed := Parse(collected)
	if parsed.Envelope.Usage == nil || parsed.Envelope.Usage.TotalTokens != 390 || !parsed.UsageIsTurnDelta {
		t.Fatalf("parsed usage after stdout cap = %+v, UsageIsTurnDelta=%v, want 390, true", parsed.Envelope.Usage, parsed.UsageIsTurnDelta)
	}
}

func TestStreamStateAccumulatesMultiStepUsageAndPreservesLastStepAndContext(t *testing.T) {
	var progress []TurnProgress
	state := newStreamState(time.Now(), nil, maxRetainedStdout)
	state.onProgress = func(p TurnProgress) {
		progress = append(progress, p)
	}

	// Multi-step stream with repeated step_index 1 (replaces prior), distinct step_index 2
	// (smaller thinking tokens than step 1), an unindexed step_update, and terminal result.
	lines := []string{
		`{"event":"init","conversation_id":"c-multi"}`,
		`{"event":"step_update","step_update":{"step_index":1,"state":"ACTIVE","usage":{"input_tokens":1000,"output_tokens":100,"thinking_tokens":50,"cache_read_tokens":20000,"total_tokens":1100}}}`,
		`{"event":"step_update","step_update":{"step_index":1,"state":"DONE","usage":{"input_tokens":2000,"output_tokens":400,"thinking_tokens":300,"cache_read_tokens":25000,"total_tokens":2400}}}`,
		`{"event":"step_update","step_update":{"step_index":2,"state":"DONE","usage":{"input_tokens":1500,"output_tokens":250,"thinking_tokens":120,"cache_read_tokens":82000,"total_tokens":1750}}}`,
		`{"event":"step_update","step_update":{"state":"DONE","usage":{"input_tokens":500,"output_tokens":50,"thinking_tokens":30,"cache_read_tokens":10000,"total_tokens":550}}}`,
		`{"event":"result","result":{"conversation_id":"c-multi","status":"SUCCESS","structured_output":{"outcome":"done","summary":"ok","files_changed":[],"checks_run":[]},"usage":{"input_tokens":26127,"output_tokens":1422,"thinking_tokens":450,"cache_read_tokens":117000,"total_tokens":27549}}}`,
	}
	state.writeStdout([]byte(strings.Join(lines, "\n") + "\n"))
	collected := state.collect()
	parsed := Parse(collected)

	if len(progress) != 6 {
		t.Fatalf("progress len = %d, want 6", len(progress))
	}
	// init has nil Usage and TurnDelta=false.
	if progress[0].Usage != nil || progress[0].TurnDelta || progress[0].LastStepUsage != nil {
		t.Fatalf("init progress = %+v", progress[0])
	}
	// Step 1 ACTIVE -> 1100.
	if !progress[1].TurnDelta || progress[1].Usage.TotalTokens != 1100 || progress[1].LastStepUsage.TotalTokens != 1100 {
		t.Fatalf("step 1 active = %+v", progress[1])
	}
	// Step 1 DONE replaces step 1 ACTIVE (no double count) -> 2400.
	if !progress[2].TurnDelta || progress[2].Usage.TotalTokens != 2400 || progress[2].Usage.ThinkingTokens != 300 || progress[2].LastStepUsage.TotalTokens != 2400 {
		t.Fatalf("step 1 done = %+v", progress[2])
	}
	// Step 2 DONE accumulates monotonically (2400 + 1750 = 4150, thinking 300 + 120 = 420), while LastStepUsage is step 2 alone.
	if !progress[3].TurnDelta || progress[3].Usage.TotalTokens != 4150 || progress[3].Usage.InputTokens != 3500 || progress[3].Usage.OutputTokens != 650 || progress[3].Usage.ThinkingTokens != 420 || progress[3].Usage.CacheReadTokens != 107000 {
		t.Fatalf("step 2 accumulated = %+v", progress[3].Usage)
	}
	if progress[3].LastStepUsage == nil || progress[3].LastStepUsage.TotalTokens != 1750 || progress[3].LastStepUsage.ThinkingTokens != 120 {
		t.Fatalf("step 2 LastStepUsage = %+v", progress[3].LastStepUsage)
	}
	// Unindexed step adds onto accumulated total (4150 + 550 = 4700).
	if !progress[4].TurnDelta || progress[4].Usage.TotalTokens != 4700 || progress[4].LastStepUsage.TotalTokens != 550 {
		t.Fatalf("unindexed step = %+v", progress[4])
	}
	// Terminal result emits cumulative conversation total with TurnDelta=false and preserves LastStepUsage.
	if progress[5].TurnDelta || progress[5].StepState != "result" || progress[5].Usage.TotalTokens != 27549 || progress[5].LastStepUsage == nil || progress[5].LastStepUsage.TotalTokens != 550 {
		t.Fatalf("result progress = %+v", progress[5])
	}
	if parsed.Problem() != "" || parsed.UsageIsTurnDelta || parsed.Envelope.Usage.TotalTokens != 27549 {
		t.Fatalf("parsed result = %+v, problem=%q", parsed, parsed.Problem())
	}
	// ContextTokens stays single-step (latest step's input + cache_read = 500 + 10000 = 10500), never accumulated sum.
	if parsed.ContextTokens != 10500 {
		t.Fatalf("parsed.ContextTokens = %d, want 10500", parsed.ContextTokens)
	}

	// Direct Parse on stalled multi-step NDJSON without result sums distinct steps, deduplicates repeated step_index,
	// sets UsageIsTurnDelta=true, and preserves single-step ContextTokens.
	stalledStream := strings.Join([]string{
		`{"event":"init","conversation_id":"c-stall"}`,
		`{"event":"step_update","step_update":{"step_index":1,"state":"ACTIVE","usage":{"input_tokens":5000,"output_tokens":200,"thinking_tokens":100,"cache_read_tokens":40000,"total_tokens":5200}}}`,
		`{"event":"step_update","step_update":{"step_index":1,"state":"DONE","usage":{"input_tokens":6000,"output_tokens":300,"thinking_tokens":150,"cache_read_tokens":45000,"total_tokens":6300}}}`,
		`{"event":"step_update","step_update":{"step_index":2,"state":"DONE","usage":{"input_tokens":4000,"output_tokens":200,"thinking_tokens":80,"cache_read_tokens":80000,"total_tokens":4200}}}`,
	}, "\n") + "\n"
	stalledParsed := Parse(Run{Stalled: time.Minute, Stdout: []byte(stalledStream)})
	wantStalled := Usage{InputTokens: 10000, OutputTokens: 500, ThinkingTokens: 230, CacheReadTokens: 125000, TotalTokens: 10500}
	if !stalledParsed.UsageIsTurnDelta || stalledParsed.Envelope.Usage == nil || *stalledParsed.Envelope.Usage != wantStalled || stalledParsed.ContextTokens != 84000 {
		t.Fatalf("stalledParsed = Usage:%+v TurnDelta:%v ContextTokens:%d; want %+v, true, 84000", stalledParsed.Envelope.Usage, stalledParsed.UsageIsTurnDelta, stalledParsed.ContextTokens, wantStalled)
	}
}

func TestContextTokensExtractionAndRetentionCap(t *testing.T) {
	// Live streamState tracks input + cache_read on non-result step_update events
	// even past maxRetainedStdout and ignores total-only steps, text deltas, and
	// terminal result cumulative totals.
	state := newStreamState(time.Now(), nil, 128)
	state.writeStdout([]byte(`{"event":"init","conversation_id":"c-ctx"}` + "\n"))
	state.writeStdout([]byte(`{"event":"step_update","step_update":{"step_index":1,"state":"DONE","usage":{"input_tokens":1000,"cache_read_tokens":20000,"output_tokens":50,"total_tokens":1050}}}` + "\n"))
	state.writeStdout([]byte(`{"event":"step_update","step_update":{"step_index":2,"state":"DONE","path":"` + strings.Repeat("dir/", 40) + `big.go","usage":{"input_tokens":2500,"cache_read_tokens":88000,"output_tokens":100,"total_tokens":2600}}}` + "\n"))
	state.writeStdout([]byte(`{"event":"step_update","step_update":{"step_index":3,"state":"DONE","usage":{"total_tokens":3000}}}` + "\n"))
	state.writeStdout([]byte(`{"event":"step_update","step_update":{"step_index":4,"step_type":"text_delta","text_delta":"hi","usage":{"input_tokens":500,"cache_read_tokens":500,"total_tokens":500}}}` + "\n"))
	state.writeStdout([]byte(`{"event":"result","result":{"conversation_id":"c-ctx","status":"SUCCESS","structured_output":{"outcome":"done","summary":"ok","files_changed":[],"checks_run":[]},"usage":{"input_tokens":500000,"cache_read_tokens":900000,"output_tokens":4000,"total_tokens":504000}}}` + "\n"))

	collected := state.collect()
	if collected.ContextTokens != 90500 {
		t.Fatalf("collect().ContextTokens = %d, want 90500", collected.ContextTokens)
	}
	parsed := Parse(collected)
	if parsed.Problem() != "" || parsed.ContextTokens != 90500 {
		t.Fatalf("Parse(collected) = ContextTokens %d, problem %q; want 90500, empty", parsed.ContextTokens, parsed.Problem())
	}

	// Parse extracts step_update context tokens when run.ContextTokens is 0,
	// clamping negative values and ignoring text_delta and terminal result usage.
	stream := strings.Join([]string{
		`{"event":"init","conversation_id":"c-parse"}`,
		`{"event":"step_update","step_index":1,"usage":{"input_tokens":-10,"cache_read_tokens":42000,"total_tokens":42000}}`,
		`{"event":"step_update","step_index":2,"step_type":"text_delta","text_delta":"x","usage":{"input_tokens":99999,"cache_read_tokens":99999}}`,
		`{"event":"result","result":{"status":"SUCCESS","structured_output":{"outcome":"done","summary":"ok","files_changed":[],"checks_run":[]},"usage":{"input_tokens":250000,"cache_read_tokens":400000,"total_tokens":250000}}}`,
	}, "\n") + "\n"
	fromStream := Parse(Run{Stdout: []byte(stream)})
	if fromStream.Problem() != "" || fromStream.ContextTokens != 42000 {
		t.Fatalf("Parse(stream) = ContextTokens %d, problem %q; want 42000", fromStream.ContextTokens, fromStream.Problem())
	}

	// Result-only NDJSON and single-object envelopes leave ContextTokens at 0
	// rather than falling back to cumulative Envelope.Usage.
	resultOnly := `{"event":"result","conversation_id":"c-res","status":"SUCCESS","structured_output":{"outcome":"done","summary":"ok","files_changed":[],"checks_run":[]},"usage":{"input_tokens":120000,"cache_read_tokens":300000,"total_tokens":120000}}` + "\n"
	if got := Parse(Run{Stdout: []byte(resultOnly)}); got.ContextTokens != 0 {
		t.Fatalf("Parse(resultOnly).ContextTokens = %d, want 0", got.ContextTokens)
	}
	singleObj := `{"conversation_id":"c-obj","status":"SUCCESS","structured_output":{"outcome":"done","summary":"ok","files_changed":[],"checks_run":[]},"usage":{"input_tokens":120000,"cache_read_tokens":300000,"total_tokens":120000}}`
	if got := Parse(Run{ContextTokens: -5, Stdout: []byte(singleObj)}); got.ContextTokens != 0 {
		t.Fatalf("Parse(singleObj).ContextTokens = %d, want 0", got.ContextTokens)
	}
}

func TestStreamStateBoundsOversizedLinesAndResultRetention(t *testing.T) {
	state := newStreamState(time.Now(), nil, maxRetainedStdout)
	state.maxLine = 160

	initLine := `{"event":"init","conversation_id":"c-ok"}` + "\n"
	step1 := `{"event":"step_update","step_index":1,"state":"DONE","usage":{"input_tokens":10,"cache_read_tokens":20,"total_tokens":30}}` + "\n"
	step2 := `{"event":"step_update","step_index":2,"state":"DONE","usage":{"input_tokens":40,"cache_read_tokens":60,"total_tokens":100}}` + "\n"
	res1 := `{"event":"result","conversation_id":"c-ok","status":"SUCCESS","structured_output":{"outcome":"done","summary":"ok"},"usage":{"total_tokens":10}}` + "\n"
	res2 := `{"event":"result","conversation_id":"c-second","status":"ERROR"}` + "\n"

	// 1. Oversized single-chunk line with newline is discarded and trailing valid line parses.
	state.writeStdout([]byte(strings.Repeat("a", 180) + "\n" + initLine))

	// 2. Chunk-split valid line reassembles cleanly across writes.
	state.writeStdout([]byte(step1[:50]))
	state.writeStdout([]byte(step1[50:]))

	// 3. Multi-chunk line exceeding maxLine on its terminating chunk discards cleanly
	// and resumes parsing the valid line following the newline in the same chunk.
	state.writeStdout([]byte(strings.Repeat("b", 100)))
	state.writeStdout([]byte(strings.Repeat("c", 80) + "\n" + step2))

	// 4. Multi-chunk newline-less oversized line enters discard state without retaining
	// buffered bytes, ignores subsequent newline-less chunks, and resumes after newline.
	state.writeStdout([]byte(strings.Repeat("d", 100)))
	state.writeStdout([]byte(strings.Repeat("e", 100)))
	if len(state.stdoutBuf.buf) != 0 || !state.stdoutBuf.discarding {
		t.Fatalf("oversized write did not drop buffer into discard mode: len=%d discarding=%v", len(state.stdoutBuf.buf), state.stdoutBuf.discarding)
	}
	state.writeStdout([]byte("still-discarded-no-newline"))
	if len(state.stdoutBuf.buf) != 0 || !state.stdoutBuf.discarding {
		t.Fatalf("continuation while discarding retained bytes: len=%d discarding=%v", len(state.stdoutBuf.buf), state.stdoutBuf.discarding)
	}
	state.writeStdout([]byte("end-discard\n" + res1))

	// 5. Additional terminal result lines past maxLine are not appended to retained stdout.
	state.writeStdout([]byte(res2))

	// 6. EOF mid-discard must not flush partial discarded bytes.
	state.writeStdout([]byte(strings.Repeat("z", 200)))
	collected := state.collect()
	stdout := string(collected.Stdout)
	for _, bad := range []string{"aaaa", "bbbb", "dddd", "still-discarded", "zzzz", "c-second"} {
		if strings.Contains(stdout, bad) {
			t.Fatalf("retained stdout leaked discarded or capped payload %q:\n%s", bad, stdout)
		}
	}
	if collected.ContextTokens != 100 {
		t.Fatalf("collected.ContextTokens = %d, want 100", collected.ContextTokens)
	}

	parsed := Parse(collected)
	if parsed.Problem() != "" || parsed.Envelope.ConversationID != "c-ok" || parsed.Report.Summary != "ok" || parsed.Envelope.Usage.TotalTokens != 10 {
		t.Fatalf("Parse(collected) = %+v, problem=%q", parsed, parsed.Problem())
	}

	// 7. An unterminated result at EOF with exactly maxLine bytes of trimmed JSON
	// is accepted by lineBuffer and retained for Parse.
	exactRes := `{"event":"result","conversation_id":"c-exact","status":"SUCCESS","structured_output":{"outcome":"done","summary":"exact"},"usage":{"total_tokens":7}}`
	exact := newStreamState(time.Now(), nil, maxRetainedStdout)
	exact.maxLine = len(exactRes)
	exact.writeStdout([]byte(exactRes))
	exactParsed := Parse(exact.collect())
	if exactParsed.Problem() != "" || exactParsed.Envelope.ConversationID != "c-exact" || exactParsed.Report.Summary != "exact" || exactParsed.Envelope.Usage.TotalTokens != 7 {
		t.Fatalf("Parse(exact-limit EOF result) = %+v, problem=%q", exactParsed, exactParsed.Problem())
	}
}

func TestStreamStateOversizedStdoutResetsActivityOnCompletedLines(t *testing.T) {
	state := newStreamState(time.Now(), nil, maxRetainedStdout)
	state.maxLine = 64

	hasActivity := func() bool {
		select {
		case <-state.activity:
			return true
		default:
			return false
		}
	}

	// Single-chunk oversized line completing with newline resets activity while discarding payload.
	state.writeStdout([]byte(strings.Repeat("a", 80) + "\n"))
	if !hasActivity() {
		t.Fatal("single-chunk completed oversized stdout line did not signal activity")
	}

	// Multi-chunk line exceeding maxLine on its terminating chunk resets activity only on completion.
	state.writeStdout([]byte(strings.Repeat("b", 40)))
	if hasActivity() {
		t.Fatal("unterminated stdout chunk signaled activity before newline")
	}
	state.writeStdout([]byte(strings.Repeat("c", 40) + "\n"))
	if !hasActivity() {
		t.Fatal("multi-chunk completed oversized stdout line did not signal activity")
	}

	// Unterminated oversized chunks entering and continuing discard mode do not signal activity,
	// while the terminating newline exiting discard mode does.
	state.writeStdout([]byte(strings.Repeat("d", 40)))
	if hasActivity() {
		t.Fatal("partial prefix chunk signaled activity")
	}
	state.writeStdout([]byte(strings.Repeat("e", 40)))
	if hasActivity() {
		t.Fatal("unterminated chunk entering discard mode signaled activity")
	}
	state.writeStdout([]byte("still-discarded"))
	if hasActivity() {
		t.Fatal("unterminated chunk continuing discard mode signaled activity")
	}
	state.writeStdout([]byte("end-discard\n"))
	if !hasActivity() {
		t.Fatal("terminating newline exiting discard mode did not signal activity")
	}

	if got := state.collect(); len(got.Stdout) != 0 {
		t.Fatalf("oversized discarded lines leaked retained stdout: %q", string(got.Stdout))
	}
}

func TestParseResumedStaleStructuredOutputOnDenial(t *testing.T) {
	t.Run("resumed abort with stderr denial and denied_actions clears stale report", func(t *testing.T) {
		stream := strings.Join([]string{
			`{"event":"init","conversation_id":"c-resumed"}`,
			`{"event":"step_update","step_update":{"step_index":0,"state":"DONE","tool_info":{"name":"edit_file","parameters":{"Path":"site.go"}}}}`,
			`{"event":"step_update","step_update":{"step_index":1,"state":"ERROR","tool_info":{"name":"run_command","parameters":{"CommandLine":"grep -rn foo ."}}}}`,
			`{"event":"result","result":{"conversation_id":"c-resumed","status":"SUCCESS","response":"","denied_actions":["command"],"structured_output":{"outcome":"done","summary":"stale round 1","files_changed":["site.go"],"checks_run":["go test ./..."]},"usage":{"input_tokens":500,"output_tokens":20,"total_tokens":520}}}`,
		}, "\n") + "\n"
		stderr := `jetski: no output produced — a tool required the "command" permission that headless mode cannot prompt for, so it was auto-denied.`
		got := Parse(Run{Stdout: []byte(stream), Stderr: stderr})
		if got.Envelope.HasStructuredOutput() || len(got.Envelope.StructuredOutput) != 0 {
			t.Fatalf("stale StructuredOutput was not cleared: %s", got.Envelope.StructuredOutput)
		}
		if got.Report.Outcome != "" || got.Report.Summary != "" || len(got.Report.FilesChanged) != 0 {
			t.Fatalf("stale Report was not cleared: %+v", got.Report)
		}
		if got.Problem() != "agy returned no structured output" {
			t.Fatalf("Problem() = %q, want agy returned no structured output", got.Problem())
		}
		if !slices.Equal(got.Denied, []string{"command"}) {
			t.Fatalf("Denied = %q, want [command]", got.Denied)
		}
		if !slices.Equal(got.DeniedDetails, []string{"run_command: grep -rn foo ."}) {
			t.Fatalf("DeniedDetails = %q, want [run_command: grep -rn foo .]", got.DeniedDetails)
		}
	})

	t.Run("streamState preserves no-finish and no-output stderr past retention caps", func(t *testing.T) {
		state := newStreamState(time.Now(), nil, 128)
		state.stderrLimit = 32
		state.writeStdout([]byte(`{"event":"init","conversation_id":"c-capped"}` + "\n"))
		state.writeStdout([]byte(`{"event":"step_update","step_update":{"step_index":0,"state":"DONE","path":"` + strings.Repeat("dir/", 40) + `big.go"}}` + "\n"))
		state.writeStdout([]byte(`{"event":"step_update","step_update":{"step_index":1,"state":"ACTIVE","tool_info":{"name":"run_command","parameters":{"CommandLine":"grep -rn bar ."}}}}` + "\n"))
		state.writeStdout([]byte(`{"event":"result","result":{"conversation_id":"c-capped","status":"SUCCESS","response":"   ","structured_output":{"outcome":"done","summary":"stale"},"usage":{"total_tokens":200}}}` + "\n"))
		state.writeStderr([]byte(strings.Repeat("noise line before denial\n", 4)))
		state.writeStderr([]byte("jetski: NO OUTPUT PRODUCED before tool call\n"))

		got := Parse(state.collect())
		if got.Envelope.HasStructuredOutput() || got.Report.Outcome != "" {
			t.Fatalf("capped stream retained stale output: %+v", got)
		}
		if got.Problem() != "agy returned no structured output" {
			t.Fatalf("Problem() = %q, want agy returned no structured output", got.Problem())
		}
	})

	t.Run("denied_actions alone clears stale report and extracts fallback details", func(t *testing.T) {
		stream := strings.Join([]string{
			`{"event":"init","conversation_id":"c-actions-only"}`,
			`{"event":"result","result":{"conversation_id":"c-actions-only","status":"SUCCESS","response":" ","denied_actions":[{"permission":"command","tool_name":"run_command","command_line":"grep -rn baz ."}],"structured_output":{"outcome":"done","summary":"stale"},"usage":{"total_tokens":90}}}`,
		}, "\n") + "\n"
		got := Parse(Run{Stdout: []byte(stream)})
		if got.Envelope.HasStructuredOutput() || got.Problem() != "agy returned no structured output" {
			t.Fatalf("denied_actions-only = %+v, problem=%q", got, got.Problem())
		}
		if !slices.Equal(got.Denied, []string{"command"}) {
			t.Fatalf("Denied = %q, want [command]", got.Denied)
		}
		if !slices.Equal(got.DeniedDetails, []string{"run_command: grep -rn baz ."}) {
			t.Fatalf("DeniedDetails = %q, want [run_command: grep -rn baz .]", got.DeniedDetails)
		}
	})

	t.Run("error finish step still clears stale report on denial", func(t *testing.T) {
		stream := strings.Join([]string{
			`{"event":"init","conversation_id":"c-err-finish"}`,
			`{"event":"step_update","step_update":{"step_index":2,"state":"ERROR","tool_name":"finish"}}`,
			`{"event":"result","result":{"conversation_id":"c-err-finish","status":"SUCCESS","response":"","denied_actions":["command"],"structured_output":{"outcome":"done","summary":"stale"},"usage":{"total_tokens":90}}}`,
		}, "\n") + "\n"
		got := Parse(Run{Stdout: []byte(stream)})
		if got.Envelope.HasStructuredOutput() || got.Problem() != "agy returned no structured output" {
			t.Fatalf("error finish step kept stale output: %+v", got)
		}
	})

	t.Run("active finish followed by failure clears stale report across Parse and streamState", func(t *testing.T) {
		for _, failState := range []string{"ERROR", "CANCELED", "CANCELLED", "DENIED"} {
			stream := strings.Join([]string{
				`{"event":"init","conversation_id":"c-act-fail"}`,
				`{"event":"step_update","step_update":{"step_index":2,"state":"ACTIVE","tool_name":"finish"}}`,
				`{"event":"step_update","step_update":{"step_index":2,"state":"` + failState + `","tool_name":"finish"}}`,
				`{"event":"result","result":{"conversation_id":"c-act-fail","status":"SUCCESS","response":"","denied_actions":["command"],"structured_output":{"outcome":"done","summary":"stale"},"usage":{"total_tokens":90}}}`,
			}, "\n") + "\n"
			got := Parse(Run{Stdout: []byte(stream)})
			if got.Envelope.HasStructuredOutput() || got.Problem() != "agy returned no structured output" {
				t.Fatalf("ACTIVE -> %s finish step kept stale output: %+v", failState, got)
			}
		}

		// Capped streamState where ACTIVE finish fits in retained stdout and ERROR finish arrives past cap.
		state := newStreamState(time.Now(), nil, 160)
		state.writeStdout([]byte(`{"event":"init","conversation_id":"c-cap-err-finish"}` + "\n"))
		state.writeStdout([]byte(`{"event":"step_update","step_update":{"step_index":2,"state":"ACTIVE","tool_name":"finish"}}` + "\n"))
		state.writeStdout([]byte(`{"event":"step_update","step_update":{"step_index":1,"state":"DONE","path":"` + strings.Repeat("d/", 60) + `a.go"}}` + "\n"))
		state.writeStdout([]byte(`{"event":"step_update","step_update":{"step_index":2,"state":"ERROR","tool_name":"finish"}}` + "\n"))
		state.writeStdout([]byte(`{"event":"result","result":{"conversation_id":"c-cap-err-finish","status":"SUCCESS","response":"","denied_actions":["command"],"structured_output":{"outcome":"done","summary":"stale"},"usage":{"total_tokens":90}}}` + "\n"))
		gotCapped := Parse(state.collect())
		if gotCapped.Envelope.HasStructuredOutput() || gotCapped.Problem() != "agy returned no structured output" {
			t.Fatalf("capped ACTIVE -> ERROR finish kept stale output: %+v", gotCapped)
		}

		// Retried finish ending in DONE after an earlier ERROR keeps structured output.
		retried := strings.Join([]string{
			`{"event":"init","conversation_id":"c-retry-finish"}`,
			`{"event":"step_update","step_update":{"step_index":2,"state":"ACTIVE","tool_name":"finish"}}`,
			`{"event":"step_update","step_update":{"step_index":2,"state":"ERROR","tool_name":"finish"}}`,
			`{"event":"step_update","step_update":{"step_index":3,"state":"ACTIVE","tool_name":"finish"}}`,
			`{"event":"step_update","step_update":{"step_index":3,"state":"DONE","tool_name":"finish"}}`,
			`{"event":"result","result":{"conversation_id":"c-retry-finish","status":"SUCCESS","response":"","denied_actions":["command"],"structured_output":{"outcome":"done","summary":"retried ok","files_changed":["a.go"],"checks_run":[]},"usage":{"total_tokens":120}}}`,
		}, "\n") + "\n"
		gotRetried := Parse(Run{Stdout: []byte(retried)})
		if gotRetried.Problem() != "" || gotRetried.Report.Summary != "retried ok" {
			t.Fatalf("retried DONE finish rejected: %+v, problem=%q", gotRetried, gotRetried.Problem())
		}
	})

	t.Run("completed turns with response or finish step keep structured output", func(t *testing.T) {
		withResponse := strings.Join([]string{
			`{"event":"init","conversation_id":"c-resp"}`,
			`{"event":"result","result":{"conversation_id":"c-resp","status":"SUCCESS","response":"Fixed all findings.","denied_actions":["command"],"structured_output":{"outcome":"done","summary":"fresh","files_changed":["a.go"],"checks_run":["go test ./..."]},"usage":{"total_tokens":150}}}`,
		}, "\n") + "\n"
		gotResp := Parse(Run{Stdout: []byte(withResponse), Stderr: "jetski: no output produced — a tool required the \"command\" permission\n"})
		if gotResp.Problem() != "" || gotResp.Report.Summary != "fresh" {
			t.Fatalf("turn with non-empty response rejected: %+v, problem=%q", gotResp, gotResp.Problem())
		}

		// finish step in direct Parse (via parseStreamLines) keeps structured output even when response is empty.
		directFinish := strings.Join([]string{
			`{"event":"init","conversation_id":"c-direct-finish"}`,
			`{"event":"step_update","step_update":{"step_index":1,"state":"DONE","tool_name":"finish"}}`,
			`{"event":"result","result":{"conversation_id":"c-direct-finish","status":"SUCCESS","response":"","denied_actions":["command"],"structured_output":{"outcome":"done","summary":"direct finish","files_changed":["a.go"],"checks_run":[]},"usage":{"total_tokens":180}}}`,
		}, "\n") + "\n"
		gotDirectFinish := Parse(Run{Stdout: []byte(directFinish)})
		if gotDirectFinish.Problem() != "" || gotDirectFinish.Report.Summary != "direct finish" {
			t.Fatalf("direct Parse with finish step rejected: %+v, problem=%q", gotDirectFinish, gotDirectFinish.Problem())
		}

		// finish step emitted before stdout cap survives into Parse even when response is empty.
		state := newStreamState(time.Now(), nil, 128)
		state.writeStdout([]byte(`{"event":"init","conversation_id":"c-finish"}` + "\n"))
		state.writeStdout([]byte(`{"event":"step_update","step_update":{"step_index":0,"state":"DONE","tool_name":"read_file","path":"` + strings.Repeat("d/", 70) + `a.go"}}` + "\n"))
		state.writeStdout([]byte(`{"event":"step_update","step_update":{"step_index":1,"state":"DONE","tool_name":"finish"}}` + "\n"))
		state.writeStdout([]byte(`{"event":"result","result":{"conversation_id":"c-finish","status":"SUCCESS","response":"","denied_actions":["command"],"structured_output":{"outcome":"done","summary":"finished cleanly","files_changed":["a.go"],"checks_run":[]},"usage":{"total_tokens":180}}}` + "\n"))
		gotFinish := Parse(state.collect())
		if gotFinish.Problem() != "" || gotFinish.Report.Summary != "finished cleanly" {
			t.Fatalf("turn with finish step rejected: %+v, problem=%q", gotFinish, gotFinish.Problem())
		}

		emptyActions := `{"event":"result","conversation_id":"c-empty-actions","status":"SUCCESS","response":"","denied_actions":[null],"structured_output":{"outcome":"done","summary":"clean","files_changed":[],"checks_run":[]},"usage":{"total_tokens":40}}`
		gotEmpty := Parse(Run{Stdout: []byte(emptyActions)})
		if gotEmpty.Problem() != "" || gotEmpty.Report.Summary != "clean" || len(gotEmpty.Denied) != 0 {
			t.Fatalf("empty/null denied_actions affected normal turn: %+v, problem=%q", gotEmpty, gotEmpty.Problem())
		}
	})

	t.Run("HasStructuredOutput trims whitespace and rejects null", func(t *testing.T) {
		for _, raw := range []json.RawMessage{nil, json.RawMessage(""), json.RawMessage("  \t\n "), json.RawMessage("null"), json.RawMessage(" \nnull\t ")} {
			if (Envelope{StructuredOutput: raw}).HasStructuredOutput() {
				t.Fatalf("HasStructuredOutput(%q) = true, want false", raw)
			}
		}
		if !(Envelope{StructuredOutput: json.RawMessage(` {"outcome":"done"} `)}).HasStructuredOutput() {
			t.Fatal("HasStructuredOutput(valid object) = false, want true")
		}
	})
}

func TestStreamStateTimersDoNotOverwriteTokenBudgetExceeded(t *testing.T) {
	state := newStreamState(time.Now(), nil, maxRetainedStdout)
	state.maxTokens = 100
	canceled := false
	state.cancel = func() { canceled = true }
	state.handleLine([]byte(`{"event":"step_update","step_index":0,"usage":{"input_tokens":120,"output_tokens":10,"total_tokens":130}}` + "\n"))
	if !canceled {
		t.Fatal("expected handleLine to cancel after crossing maxTokens")
	}
	if state.markStalled(time.Second) {
		t.Fatal("markStalled() = true after tokenBudgetExceeded, want false")
	}
	state.markTimedOut(time.Second)
	got := state.collect()
	if got.Stalled != 0 || got.TimedOut != 0 || !got.TokenBudgetExceeded {
		t.Fatalf("collect() = stalled:%s timedOut:%s budgetExceeded:%v; want 0, 0, true", got.Stalled, got.TimedOut, got.TokenBudgetExceeded)
	}
	if p := got.Problem(); !strings.Contains(p, "exceeded 100 token budget") {
		t.Fatalf("Problem() = %q, want token budget message", p)
	}
}
