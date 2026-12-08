package coderabbit

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestParseVerifyPassAndSkipped(t *testing.T) {
	skipped := ParseVerify([]byte(`{"type":"complete","command":"verify","status":"skipped","message":"No selected changes. Verify did not run."}` + "\n"))
	if !skipped.Skipped() || skipped.Incomplete() != "" || skipped.Passed() {
		t.Fatalf("ParseVerify(skipped) = %+v, incomplete=%q", skipped, skipped.Incomplete())
	}

	passedStream := strings.Join([]string{
		`{"type":"verify","phase":"preparing","message":"Preparing 3 selected files"}`,
		`{"type":"verify","phase":"admitting","message":"Starting Verify","invocationId":"inv-1"}`,
		`{"type":"heartbeat"}`,
		`{"type":"verify","phase":"running","message":"Verify: running","invocationId":"inv-1","locator":{"schemaVersion":1,"runId":"run-123"}}`,
		`{"type":"verify","phase":"complete","invocationId":"inv-1","locator":{"schemaVersion":1,"runId":"run-123"},"result":{"schemaVersion":3,"locator":{"runId":"run-123"},"status":"passed","summary":"All checks passed","reportUrl":"https://app.coderabbit.ai/verify/runs/run-123","scenarios":[{"name":"login","status":"passed","summary":"ok"}],"caveats":["sandbox used mock email"]}}`,
		`{"type":"complete","command":"verify","status":"passed","message":"Verify passed."}`,
	}, "\n")
	res := ParseVerify([]byte(passedStream))
	if !res.Passed() || res.Incomplete() != "" || res.RunID != "run-123" || res.InvocationID != "inv-1" {
		t.Fatalf("ParseVerify(passed) = %+v, incomplete=%q", res, res.Incomplete())
	}
	if res.ReportURL != "https://app.coderabbit.ai/verify/runs/run-123" || res.ScenariosTotal != 1 || res.ScenariosPassed != 1 || len(res.Caveats) != 1 {
		t.Fatalf("ParseVerify(passed) details = %+v", res)
	}
	if res.ErrorKind() != "" {
		t.Fatalf("ErrorKind() = %q, want empty", res.ErrorKind())
	}
}

func TestParseVerifyBugsAndBlockers(t *testing.T) {
	bugStream := strings.Join([]string{
		`{"type":"verify","phase":"complete","result":{"schemaVersion":3,"locator":{"runId":"run-bug"},"status":"failed","summary":"1 bug found","scenarios":[{"title":"checkout","status":"failed","bugs":[{"severity":"High","title":"Total is NaN","description":"Missing price coercion","repro":"Click submit","evidence":"TypeError","suggestedFix":"Parse float"}]},{"name":"fallback-fail","outcome":"fail","error":"500 Internal Server Error"}]}}`,
		`{"type":"complete","command":"verify","status":"failed","message":"Verify found failures."}`,
	}, "\n")
	res := ParseVerify([]byte(bugStream))
	res.ExitCode = 2
	if res.Incomplete() != "" || !res.HasBugs() || res.Passed() || res.Blocked() {
		t.Fatalf("ParseVerify(bugs) = %+v, incomplete=%q", res, res.Incomplete())
	}
	if len(res.Bugs) != 2 || res.ScenariosFailed != 2 || res.Bugs[0].Scenario != "checkout" || res.Bugs[0].Suggestion != "Parse float" {
		t.Fatalf("ParseVerify(bugs) bugs = %+v", res.Bugs)
	}
	if fp := res.Bugs[0].Fingerprint(); !strings.Contains(fp, "checkout#total is nan") {
		t.Fatalf("Fingerprint() = %q", fp)
	}
	if fp := (VerifyBug{Description: "Empty title fallback"}).Fingerprint(); !strings.Contains(fp, "#empty title fallback") {
		t.Fatalf("Fingerprint(desc) = %q", fp)
	}

	blockerStream := strings.Join([]string{
		`{"type":"verify","phase":"complete","result":{"schemaVersion":3,"locator":{"runId":"run-blk"},"status":"blocked","summary":"Missing DB seed","scenarios":[{"name":"signup","status":"blocked","details":"No test credentials"},{"name":"failed-with-blocker","status":"failed","blockers":[{"title":"Env","reason":"Missing API key"}]},{"name":"extra-blocker","status":"unknown","blockers":[{"reason":"Firewall"}]},{"name":"extra-bug","status":"unknown","bugs":[{"title":"Crash"}]}]}}`,
		`{"type":"complete","command":"verify","status":"blocked","message":"Verify blocked."}`,
	}, "\n")
	resBlk := ParseVerify([]byte(blockerStream))
	if resBlk.Incomplete() != "" || resBlk.ScenariosBlocked != 3 || len(resBlk.Blockers) != 3 || len(resBlk.Bugs) != 1 {
		t.Fatalf("ParseVerify(blocker+bug) = %+v, incomplete=%q", resBlk, resBlk.Incomplete())
	}

	pureBlocker := ParseVerify([]byte(`{"type":"verify","phase":"complete","result":{"schemaVersion":3,"status":"blocked","summary":"No seed data","scenarios":[]}}` + "\n" + `{"type":"complete","command":"verify","status":"blocked","message":"Blocked"}`))
	if !pureBlocker.Blocked() || pureBlocker.Passed() || len(pureBlocker.Blockers) != 1 || pureBlocker.Blockers[0].Reason != "No seed data" {
		t.Fatalf("ParseVerify(pureBlocker) = %+v", pureBlocker)
	}

	unexplainedBlocker := ParseVerify([]byte(`{"type":"verify","phase":"complete","result":{"schemaVersion":3,"status":"blocked","scenarios":[]}}` + "\n" + `{"type":"complete","command":"verify","status":"blocked"}`))
	if !unexplainedBlocker.Blocked() || unexplainedBlocker.Passed() || unexplainedBlocker.Incomplete() != "" {
		t.Fatalf("ParseVerify(unexplainedBlocker) = %+v, incomplete=%q", unexplainedBlocker, unexplainedBlocker.Incomplete())
	}

	topLevelBug := ParseVerify([]byte(`{"type":"verify","phase":"complete","result":{"schemaVersion":3,"status":"failed","summary":"App crashed on boot","bugs":[{"title":"Boot crash"}],"blockers":[{"reason":"Warn"}],"scenarios":["bad-entry"]}}` + "\n" + `{"type":"complete","command":"verify","status":"failed","message":"Failed"}`))
	topLevelBug.ExitCode = 2
	if topLevelBug.Incomplete() != "" || len(topLevelBug.Bugs) != 1 || len(topLevelBug.Blockers) != 2 {
		t.Fatalf("ParseVerify(topLevelBug) = %+v", topLevelBug)
	}

	summaryOnlyBug := ParseVerify([]byte(`{"type":"complete","command":"verify","status":"failed","message":"Runtime crash detected"}`))
	summaryOnlyBug.ExitCode = 2
	summaryOnlyBug.finalize()
	if !summaryOnlyBug.HasBugs() || summaryOnlyBug.Incomplete() != "" {
		t.Fatalf("ParseVerify(summaryOnlyBug) = %+v, incomplete=%q", summaryOnlyBug, summaryOnlyBug.Incomplete())
	}
}

func TestParseVerifyIncompleteAndErrorClassification(t *testing.T) {
	// Live 0.9.8 incomplete stream from Phase 0.
	liveErr := strings.Join([]string{
		`{"type":"verify","phase":"complete","invocationId":"inv-0","locator":{"schemaVersion":1,"runId":"run-0"},"result":{"schemaVersion":3,"status":"error","summary":"Verify environment is not configured","scenarios":[],"caveats":["Configure sandbox"]}}`,
		`{"type":"complete","command":"verify","status":"incomplete","message":"Verify incomplete."}`,
	}, "\n")
	res := ParseVerify([]byte(liveErr))
	res.ExitCode = 1
	if why := res.Incomplete(); !strings.Contains(why, "exited 1") {
		t.Fatalf("Incomplete() = %q", why)
	}
	if kind := res.ErrorKind(); kind != "unconfigured" {
		t.Fatalf("ErrorKind() = %q, want unconfigured", kind)
	}

	cases := map[string]struct {
		raw      string
		exit     int
		wantWhy  string
		wantKind string
	}{
		"missing complete":     {`{"type":"heartbeat"}`, 0, "without a complete event", "incomplete"},
		"malformed json":       {"not-json\n" + `{"type":"complete","command":"verify","status":"passed"}`, 0, "unreadable lines", "incomplete"},
		"bad verify event":     {`{"type":"verify","phase":123}` + "\n" + `{"type":"complete","command":"verify","status":"passed"}`, 0, "unreadable lines", "incomplete"},
		"bad complete event":   {`{"type":"complete","status":123}`, 0, "unreadable lines", "incomplete"},
		"wrong command":        {`{"type":"complete","command":"review","status":"passed"}`, 0, `command "review"`, "incomplete"},
		"rate limited":         {`{"type":"error","errorType":"rate_limit","recoverable":true,"waitTime":"12 seconds"}`, 1, "reported an error", "rate_limit"},
		"rate limit text":      {`{"type":"complete","command":"verify","status":"error","message":"Rate limit exceeded"}`, 1, "exited 1", "rate_limit"},
		"out of credits":       {`{"type":"complete","command":"verify","status":"error","message":"Insufficient Verify credits"}`, 1, "exited 1", "out_of_credits"},
		"out of credits msg":   {`{"type":"complete","command":"verify","status":"error","message":"Out of credits for this organization"}`, 1, "exited 1", "out_of_credits"},
		"billing limit":        {`{"type":"complete","command":"verify","status":"error","message":"Monthly billing limit reached"}`, 1, "exited 1", "out_of_credits"},
		"credit card summary":  {`{"type":"complete","command":"verify","status":"error","message":"Credit card validation failed during billing flow"}`, 1, "exited 1", "incomplete"},
		"timeout":              {`{"type":"complete","command":"verify","status":"incomplete","message":"Verify timed out"}`, 0, `status "incomplete"`, "timeout"},
		"result status error":  {`{"type":"verify","phase":"complete","result":{"schemaVersion":3,"status":"error","summary":"boom"}}` + "\n" + `{"type":"complete","command":"verify","status":"passed"}`, 0, `result status "error"`, "incomplete"},
		"exit 2 empty":         {`{"type":"complete","command":"verify","status":"failed"}`, 2, "exited 2 without reporting bugs", "incomplete"},
		"exit 0 no payload":    {`{"type":"complete","command":"verify","status":"unknown"}`, 0, "without result payload", "incomplete"},
		"exit 1 bare":          {`{"type":"complete","command":"verify","status":"incomplete"}`, 1, "exited 1", "incomplete"},
		"pending payload both": {`{"type":"verify","phase":"complete","result":{"schemaVersion":3,"status":"pending","scenarios":[]}}` + "\n" + `{"type":"complete","command":"verify","status":"pending"}`, 0, "not a terminal outcome", "incomplete"},
		"pending payload pass": {`{"type":"verify","phase":"complete","result":{"schemaVersion":3,"status":"pending","scenarios":[]}}` + "\n" + `{"type":"complete","command":"verify","status":"passed"}`, 0, "not a terminal outcome", "incomplete"},
		"missing payload stat": {`{"type":"verify","phase":"complete","result":{"schemaVersion":3,"scenarios":[]}}` + "\n" + `{"type":"complete","command":"verify","status":"passed"}`, 0, "not a terminal outcome", "incomplete"},
		"unknown payload stat": {`{"type":"verify","phase":"complete","result":{"schemaVersion":3,"status":"cancelled","scenarios":[]}}` + "\n" + `{"type":"complete","command":"verify","status":"passed"}`, 0, "not a terminal outcome", "incomplete"},
		"skipped with payload": {`{"type":"verify","phase":"complete","result":{"schemaVersion":3,"status":"pending","scenarios":[]}}` + "\n" + `{"type":"complete","command":"verify","status":"skipped"}`, 0, "disagrees with skipped", "incomplete"},
		"exit 0 failed empty":  {`{"type":"verify","phase":"complete","result":{"schemaVersion":3,"status":"failed","scenarios":[]}}` + "\n" + `{"type":"complete","command":"verify","status":"failed"}`, 0, "failure without bugs", "incomplete"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			r := ParseVerify([]byte(tc.raw))
			r.ExitCode = tc.exit
			if why := r.Incomplete(); !strings.Contains(why, tc.wantWhy) {
				t.Fatalf("Incomplete() = %q, want %q", why, tc.wantWhy)
			}
			if r.Passed() {
				t.Fatalf("Passed() = true for incomplete case %q", name)
			}
			if kind := r.ErrorKind(); kind != tc.wantKind {
				t.Fatalf("ErrorKind() = %q, want %q", kind, tc.wantKind)
			}
		})
	}
	if why := (VerifyResult{ScanErr: errors.New("token too long")}).Incomplete(); !strings.Contains(why, "unreadable") {
		t.Fatalf("Incomplete(ScanErr) = %q", why)
	}
	if _, ok := parseVerifyLine(nil, &VerifyResult{}); ok {
		t.Fatal("parseVerifyLine(nil) returned ok=true")
	}
}

func TestValidateVerifyURL(t *testing.T) {
	valid := []string{
		"https://app.coderabbit.ai/verify/activity",
		"https://app.coderabbit.ai/verify/runs/abc-123?tab=bugs",
		"https://APP.CODERABBIT.AI/verify/runs/1",
	}
	for _, u := range valid {
		if got := ValidateVerifyURL(u); got != u {
			t.Fatalf("ValidateVerifyURL(%q) = %q, want %q", u, got, u)
		}
	}
	invalid := []string{
		"",
		"http://app.coderabbit.ai/verify/runs/1",
		"https://user:pass@app.coderabbit.ai/verify/runs/1",
		"https://app.coderabbit.ai:8443/verify/runs/1",
		"https://evil.example.com/verify/runs/1",
		"https://app.coderabbit.ai.evil.com/verify",
		"https://app.coderabbit.ai/verify\nnewline",
		"https://app.coderabbit.ai/verify space",
	}
	for _, u := range invalid {
		if got := ValidateVerifyURL(u); got != "" {
			t.Fatalf("ValidateVerifyURL(%q) = %q, want empty", u, got)
		}
	}
}

func TestVerifyWithAndVerifySupported(t *testing.T) {
	dir := t.TempDir()

	helpRunner, helpOut := fake(t, "CR_FAKE_STDOUT=Usage: coderabbit verify --agent --base-commit <sha> --include-untracked\n")
	ok, why, err := helpRunner.VerifySupported(context.Background())
	if err != nil || !ok || why != "" {
		t.Fatalf("VerifySupported() = %v, %q, %v", ok, why, err)
	}
	if got := startedAs(t, helpOut).Args; !slices.Equal(got, []string{"verify", "--help"}) {
		t.Fatalf("VerifySupported args = %q", got)
	}

	liveStream := strings.Join([]string{
		`{"type":"verify","phase":"running","message":"Generating","locator":{"runId":"run-live"}}`,
		`{"type":"verify","phase":"complete","locator":{"runId":"run-live"},"result":{"schemaVersion":3,"status":"passed","summary":"OK","scenarios":[{"name":"s1","status":"passed"}]}}`,
		`{"type":"complete","command":"verify","status":"passed","message":"Done"}`,
	}, "\n") + "\n"
	runner, liveOut := fake(t, "CR_FAKE_STDOUT="+liveStream)
	var streamed bytes.Buffer
	bw := bufio.NewWriter(&streamed)
	var events []VerifyEvent
	var flushed bool
	res, err := runner.VerifyWith(context.Background(), dir, VerifyOpts{
		BaseSHA: "abc123",
		Timeout: 15 * time.Second,
		Env:     []string{"GIT_DIR=/fake/git"},
		Stream:  bw,
		OnEvent: func(ev VerifyEvent) {
			events = append(events, ev)
			if ev.Phase == "running" && strings.Contains(streamed.String(), `"run-live"`) {
				flushed = true
			}
		},
	})
	if err != nil || !res.Passed() || !flushed {
		t.Fatalf("VerifyWith() = %+v, err=%v, flushed=%v", res, err, flushed)
	}
	startedLive := startedAs(t, liveOut)
	wantArgs := []string{"verify", "--agent", "--base-commit", "abc123", "--include-untracked"}
	if !slices.Equal(startedLive.Args, wantArgs) {
		t.Fatalf("args = %q, want %q", startedLive.Args, wantArgs)
	}
	if !slices.Contains(startedLive.Env, "GIT_DIR=/fake/git") {
		t.Fatalf("env missing GIT_DIR=/fake/git: %q", startedLive.Env)
	}
	if len(events) != 3 || events[0].RunID != "run-live" || events[2].Type != "complete" {
		t.Fatalf("events = %+v", events)
	}

	// Test stderr + exit 1 + VerifySupported negative cases using pure-Go test binary stubs.
	failRunner, _ := fake(t, "CR_FAKE_STDERR=boom on stderr\n", "CR_FAKE_EXIT=1")
	if ok, why, err := failRunner.VerifySupported(context.Background()); err != nil || ok || why == "" {
		t.Fatalf("VerifySupported(old) = %v, %q, %v", ok, why, err)
	}
	failRes, err := failRunner.VerifyWith(context.Background(), dir, VerifyOpts{BaseSHA: "abc"})
	keptStderr := slices.ContainsFunc(failRes.Errors, func(e string) bool { return strings.Contains(e, "boom on stderr") })
	if err != nil || failRes.ExitCode != 1 || !keptStderr {
		t.Fatalf("VerifyWith(stderr) = %+v, %v", failRes, err)
	}

	oldFlagsRunner, _ := fake(t, "CR_FAKE_STDOUT=usage: verify\n")
	oldFlagsRunner.Timeout = 0
	if ok, why, err := oldFlagsRunner.VerifySupported(context.Background()); err != nil || ok || !strings.Contains(why, "--agent") {
		t.Fatalf("VerifySupported(missing flags) = %v, %q, %v", ok, why, err)
	}

	slowRunner, _ := fake(t, "CR_FAKE_SLEEP=1m")
	slowRunner.Timeout = 150 * time.Millisecond
	if ok, _, err := slowRunner.VerifySupported(context.Background()); err == nil || ok {
		t.Fatalf("VerifySupported(timeout) = %v, %v; want timeout error", ok, err)
	}
	if _, err := slowRunner.VerifyWith(context.Background(), dir, VerifyOpts{BaseSHA: "abc"}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("VerifyWith(timeout) err = %v; want context.DeadlineExceeded", err)
	}

	missingRunner := Runner{Bin: filepath.Join(dir, "does-not-exist")}
	if _, _, err := missingRunner.VerifySupported(context.Background()); err == nil {
		t.Fatal("VerifySupported(missing) expected error")
	}
	if _, err := missingRunner.VerifyWith(context.Background(), dir, VerifyOpts{BaseSHA: "abc"}); err == nil {
		t.Fatal("VerifyWith(missing) expected error")
	}
}

func TestVerifyStreamSinkBoundsAndFlush(t *testing.T) {
	// Test chunked complete line and trailing partial line flush.
	var rawBuf bytes.Buffer
	var sinkEv []VerifyEvent
	sink := &verifyStreamSink{stream: &rawBuf, onEvent: func(ev VerifyEvent) { sinkEv = append(sinkEv, ev) }}
	_, _ = sink.Write([]byte(`{"type":"heart`))
	_, _ = sink.Write([]byte("beat\"}\n" + `{"type":"err`))
	_, _ = sink.Write([]byte(`or","message":"oops"}`))
	if len(sinkEv) != 1 || sinkEv[0].Type != "heartbeat" {
		t.Fatalf("expected 1 chunked event, got %+v", sinkEv)
	}
	sink.finish()
	if len(sinkEv) != 2 || sinkEv[1].Type != "error" || sink.overflowErr() != nil {
		t.Fatalf("finish() events = %+v, err=%v", sinkEv, sink.overflowErr())
	}

	// Test bounded partial line rejects unterminated oversized stream and recovers after newline.
	var lineBuf bytes.Buffer
	var lineEv []VerifyEvent
	lineSink := &verifyStreamSink{
		stream:  &lineBuf,
		onEvent: func(ev VerifyEvent) { lineEv = append(lineEv, ev) },
		maxLine: 32,
		maxRaw:  256,
	}
	_, _ = lineSink.Write([]byte(strings.Repeat("a", 20)))
	_, _ = lineSink.Write([]byte(strings.Repeat("b", 20)))
	_, _ = lineSink.Write([]byte(strings.Repeat("c", 20)))
	if len(lineSink.pending) != 0 || !lineSink.dropLine {
		t.Fatalf("oversized partial line was not bounded: pending=%d dropLine=%v", len(lineSink.pending), lineSink.dropLine)
	}
	_, _ = lineSink.Write([]byte("tail\n" + `{"type":"heartbeat"}` + "\n"))
	lineSink.finish()
	if err := lineSink.overflowErr(); err == nil || !strings.Contains(err.Error(), "line exceeded 32 bytes") {
		t.Fatalf("overflowErr() = %v, want line limit error", err)
	}
	if len(lineEv) != 1 || lineEv[0].Type != "heartbeat" {
		t.Fatalf("events after oversized line = %+v", lineEv)
	}

	// Test bounded raw buffer caps retained bytes and marks oversized output incomplete.
	rawSink := &verifyStreamSink{maxRaw: 24, maxLine: 128}
	_, _ = rawSink.Write([]byte(`{"type":"heartbeat"}` + "\n" + `{"type":"complete","command":"verify","status":"passed"}` + "\n"))
	rawSink.finish()
	if rawSink.raw.Len() != 24 {
		t.Fatalf("raw.Len() = %d, want 24", rawSink.raw.Len())
	}
	if err := rawSink.overflowErr(); err == nil || !strings.Contains(err.Error(), "exceeded 24 bytes") {
		t.Fatalf("overflowErr() = %v, want raw limit error", err)
	}
}

func TestLimitedBufferCapsStderrCapture(t *testing.T) {
	under := &limitedBuffer{max: 32}
	n, err := under.Write([]byte("  short error\n"))
	if err != nil || n != 14 || under.Len() != 14 || under.truncated || under.String() != "short error" {
		t.Fatalf("under = len:%d trunc:%v str:%q err:%v", under.Len(), under.truncated, under.String(), err)
	}

	over := &limitedBuffer{max: 16}
	n1, err1 := over.Write([]byte("0123456789"))
	n2, err2 := over.Write([]byte("abcdefghij"))
	n3, err3 := over.Write([]byte("extra ignored bytes"))
	if err1 != nil || n1 != 10 || err2 != nil || n2 != 10 || err3 != nil || n3 != 19 {
		t.Fatalf("Write returns = (%d,%v) (%d,%v) (%d,%v)", n1, err1, n2, err2, n3, err3)
	}
	if over.Len() != 16 || !over.truncated || over.String() != "0123456789abcdef ...(truncated)" {
		t.Fatalf("over = len:%d trunc:%v str:%q", over.Len(), over.truncated, over.String())
	}

	ws := &limitedBuffer{max: 4}
	_, _ = ws.Write([]byte("        "))
	if ws.Len() != 4 || !ws.truncated || ws.String() != "...(truncated)" {
		t.Fatalf("whitespace overflow = len:%d trunc:%v str:%q", ws.Len(), ws.truncated, ws.String())
	}
}

func TestParseVerifyUnrecognizedScenarioStatusBlocksPass(t *testing.T) {
	stream := strings.Join([]string{
		`{"type":"verify","phase":"complete","result":{"schemaVersion":3,"locator":{"runId":"run-inc"},"status":"passed","summary":"Partial pass","scenarios":[{"name":"login","status":"passed","summary":"ok"},{"name":"checkout","status":"inconclusive","summary":"Timed out waiting for webhook"},{"name":"billing","outcome":"error"},{"name":"untagged","summary":"Unexpected state"},{"name":"blank"}]}}`,
		`{"type":"complete","command":"verify","status":"passed","message":"Verify completed."}`,
	}, "\n")
	res := ParseVerify([]byte(stream))
	if res.Incomplete() != "" {
		t.Fatalf("Incomplete() = %q, want empty", res.Incomplete())
	}
	if res.Passed() {
		t.Fatalf("Passed() = true for run with unclassified scenario statuses: %+v", res)
	}
	if !res.Blocked() {
		t.Fatalf("Blocked() = false, want true for run with unclassified scenario statuses: %+v", res)
	}
	if res.ScenariosTotal != 5 || res.ScenariosPassed != 1 || res.ScenariosBlocked != 4 || len(res.Blockers) != 4 {
		t.Fatalf("scenario counts = total:%d passed:%d blocked:%d blockers:%+v", res.ScenariosTotal, res.ScenariosPassed, res.ScenariosBlocked, res.Blockers)
	}
	if res.Blockers[0].Scenario != "checkout" || !strings.Contains(res.Blockers[0].Reason, `"inconclusive"`) || !strings.Contains(res.Blockers[0].Reason, "Timed out waiting for webhook") {
		t.Fatalf("blocker[0] = %+v", res.Blockers[0])
	}
	if res.Blockers[1].Scenario != "billing" || res.Blockers[1].Reason != `scenario status "error"` {
		t.Fatalf("blocker[1] = %+v", res.Blockers[1])
	}
	if res.Blockers[2].Scenario != "untagged" || res.Blockers[2].Reason != "unclassified scenario outcome: Unexpected state" {
		t.Fatalf("blocker[2] = %+v", res.Blockers[2])
	}
	if res.Blockers[3].Scenario != "blank" || !strings.Contains(res.Blockers[3].Reason, "unclassified scenario outcome:") {
		t.Fatalf("blocker[3] = %+v", res.Blockers[3])
	}
}
