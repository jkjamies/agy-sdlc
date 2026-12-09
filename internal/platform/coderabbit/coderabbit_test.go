package coderabbit

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func blocksMajor(s string) bool { return s == "critical" || s == "major" }

func TestCleanReview(t *testing.T) {
	res := Parse([]byte(strings.Join([]string{
		`{"type":"review_context","expectedDuration":"5m"}`,
		`{"type":"heartbeat"}`,
		`{"type":"finding","severity":"minor","fileName":"a.ts","title":"nit","comment":"rename"}`,
		`{"type":"complete","status":"review_completed","outcome":"completed_with_warnings","findings":1,"unreviewedFileCount":0}`,
	}, "\n")))
	if why := res.Incomplete(); why != "" {
		t.Fatalf("Incomplete() = %q, want complete", why)
	}
	if b := res.Blocking(blocksMajor); len(b) != 0 {
		t.Fatalf("Blocking() = %v, want none", b)
	}
	if res.BySeverity()["minor"] != 1 {
		t.Fatalf("BySeverity() = %v", res.BySeverity())
	}
}

func TestBlockingFindings(t *testing.T) {
	res := Parse([]byte(`{"type":"finding","severity":"major","fileName":"astro.config.mjs","startLine":3,"endLine":9,"codegenInstructions":"Handle a missing pubDate."}
{"type":"finding","severity":"trivial","fileName":"x"}
{"type":"complete","status":"review_completed","findings":2}`))
	b := res.Blocking(blocksMajor)
	if len(b) != 1 || b[0].FileName != "astro.config.mjs" || b[0].StartLine != 3 {
		t.Fatalf("Blocking() = %+v", b)
	}
}

func TestIncompleteReviews(t *testing.T) {
	cases := map[string]struct {
		raw  string
		exit int
		want string
	}{
		"no complete event": {`{"type":"heartbeat"}`, 0, "without a complete event"},
		"error event":       {`{"type":"error","errorType":"interrupted","elapsedSeconds":900}` + "\n" + `{"type":"complete","status":"review_completed"}`, 0, "error"},
		"skipped":           {`{"type":"complete","status":"review_skipped","message":"No changes detected","findings":0}`, 0, "review_skipped"},
		"failed outcome":    {`{"type":"complete","status":"review_completed","outcome":"failed"}`, 0, "outcome failed"},
		"unreviewed files":  {`{"type":"complete","status":"review_completed","unreviewedFileCount":2}`, 0, "2 files"},
		// Exit code 1 means failed or incomplete even if findings arrived.
		"exit 1": {`{"type":"finding","severity":"minor"}` + "\n" + `{"type":"complete","status":"review_completed"}`, 1, "exited 1"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			res := Parse([]byte(c.raw))
			res.ExitCode = c.exit
			if why := res.Incomplete(); !strings.Contains(why, c.want) {
				t.Fatalf("Incomplete() = %q, want it to mention %q", why, c.want)
			}
		})
	}
}

func TestUnknownEventTypesAreIgnored(t *testing.T) {
	res := Parse([]byte("\n{\"type\":\"some_future_event\"}\n{\"type\":\"complete\",\"status\":\"review_completed\"}\n"))
	if why := res.Incomplete(); why != "" {
		t.Fatalf("Incomplete() = %q; blank lines and new event types are fine", why)
	}
}

// Anything the parser had to drop could have been a blocking finding, so the
// review must not count as clean.
func TestDroppedContentFailsClosed(t *testing.T) {
	cases := map[string]struct{ raw, want string }{
		"a line that isn't JSON": {"not json\n" + `{"type":"complete","status":"review_completed"}`, "unreadable"},
		// startLine as a string fails to decode into an int.
		"a finding that doesn't decode": {`{"type":"finding","severity":"critical","startLine":"3"}` + "\n" + `{"type":"complete","status":"review_completed","findings":1}`, "unreadable"},
		"fewer findings than reported":  {`{"type":"complete","status":"review_completed","findings":1}`, "reported 1 findings but 0 arrived"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			if why := Parse([]byte(c.raw)).Incomplete(); !strings.Contains(why, c.want) {
				t.Fatalf("Incomplete() = %q, want it to mention %q", why, c.want)
			}
		})
	}
}

func TestUnknownSeverityBlocks(t *testing.T) {
	res := Parse([]byte(`{"type":"finding","severity":"severe","fileName":"x"}` + "\n" + `{"type":"complete","status":"review_completed","findings":1}`))
	if b := res.Blocking(blocksMajor); len(b) != 1 {
		t.Fatalf("Blocking() = %v; a severity CodeRabbit doesn't document must block", b)
	}
}

// The shape of a real stream from CLI 0.9.0 (KW-LOCAL-1, 2026-10-13), with the
// comment shortened. Note the outcome "completed" and the absent
// unreviewedFileCount, which the parser must read as zero.
const realStream = `{"type":"review_context","baseBranch":"main","baseCommit":"a5af6bd","currentBranch":"main","expectedDuration":"1m","reviewType":"local","workingDirectory":"/w/repo"}
{"type":"finding","severity":"minor","fileName":"astro.config.mjs","startLine":44,"endLine":47,"title":"Guard against an invalid date value.","comment":"If updatedDate is not parseable, toISOString() throws.","codegenInstructions":"Check the date before calling toISOString().","suggestions":[]}
{"type":"complete","status":"review_completed","findings":1,"reviewedFiles":["astro.config.mjs","okf/log.md","okf/standards/metadata.md"],"outcome":"completed","message":"Review completed"}`

func TestRealStream(t *testing.T) {
	res := Parse([]byte(realStream))
	if why := res.Incomplete(); why != "" {
		t.Fatalf("Incomplete() = %q", why)
	}
	if len(res.Findings) != 1 || res.Findings[0].StartLine != 44 || len(res.Blocking(blocksMajor)) != 0 {
		t.Fatalf("Parse() = %+v", res)
	}
}

// The policy check receives a normalized severity, so it can compare exactly.
func TestSeverityIsNormalized(t *testing.T) {
	res := Parse([]byte(`{"type":"finding","severity":"Major","fileName":"x"}` + "\n" + `{"type":"complete","status":"review_completed","findings":1}`))
	exact := func(s string) bool { return s == "critical" || s == "major" }
	if b := res.Blocking(exact); len(b) != 1 {
		t.Fatalf("Blocking() = %v; \"Major\" must block under a lowercase policy", b)
	}
	if res.BySeverity()["major"] != 1 {
		t.Fatalf("BySeverity() = %v", res.BySeverity())
	}
}

func TestARateLimitSaysHowLongToWait(t *testing.T) {
	// The event the CLI sent live on KodalityWasm #55, its guidance cut.
	live := `{"type":"error","errorType":"rate_limit","message":"Rate limit exceeded","recoverable":true,"details":{},` +
		`"metadata":{"isProUser":false,"waitTime":"8 seconds","policyGuidance":"**Limit details:** You’ve used all 3 included reviews currently available."}}`
	cases := []struct {
		name  string
		event string
		wait  time.Duration
		ok    bool
	}{
		{"live", live, 8 * time.Second, true},
		{"minutes and seconds", `{"type":"error","errorType":"rate_limit","recoverable":true,"metadata":{"waitTime":"14 minutes and 29 seconds"}}`, 14*time.Minute + 29*time.Second, true},
		{"at the top level", `{"type":"error","errorType":"rate_limit","recoverable":true,"waitTime":"30 minutes"}`, 30 * time.Minute, true},
		{"an hour", `{"type":"error","errorType":"rate_limit","recoverable":true,"metadata":{"waitTime":"1 hour"}}`, time.Hour, true},
		{"not recoverable", `{"type":"error","errorType":"rate_limit","recoverable":false,"metadata":{"waitTime":"8 seconds"}}`, 0, false},
		{"no wait stated", `{"type":"error","errorType":"rate_limit","recoverable":true}`, 0, false},
		{"another error", `{"type":"error","errorType":"interrupted","recoverable":true,"metadata":{"waitTime":"8 seconds"}}`, 0, false},
	}
	for _, c := range cases {
		res := Parse([]byte(c.event))
		if wait, ok := res.RateLimited(); wait != c.wait || ok != c.ok {
			t.Errorf("%s: RateLimited() = %s, %v, want %s, %v", c.name, wait, ok, c.wait, c.ok)
		}
		// Whatever the run makes of it, the review itself doesn't count.
		if res.Incomplete() == "" {
			t.Errorf("%s: a refused review counted as complete", c.name)
		}
	}
	if _, ok := (Result{Errors: []string{"stderr: rate limit exceeded, waitTime 8 seconds"}}).RateLimited(); ok {
		t.Error("text on stderr isn't the CLI's own refusal")
	}
	if got := truncate("abcdef", 3); got != "abc…" {
		t.Errorf("truncate() = %q, want abc…", got)
	}
}

func TestTransientErrorDetectsRecoverableConnectionFailures(t *testing.T) {
	t.Parallel()
	live := `{"type":"error","errorType":"connection","message":"Connection failed: WebSocket closed","recoverable":true,"details":{"cause":{"name":"TRPCWebSocketClosedError"},"name":"TRPCClientError"}}`
	rateLimit := `{"type":"error","errorType":"rate_limit","message":"Rate limit exceeded","recoverable":true,"metadata":{"waitTime":"8 seconds"}}`
	nonRecoverable := `{"type":"error","errorType":"connection","message":"Connection refused","recoverable":false}`
	authErr := `{"type":"error","errorType":"auth","message":"Not signed in","recoverable":false}`
	authRecoverable := `{"type":"error","errorType":"auth","message":"Token expired","recoverable":true}`
	completeLine := `{"type":"complete","status":"review_completed","findings":0}`

	cases := []struct {
		name string
		res  Result
		want bool
	}{
		{
			name: "live recoverable websocket disconnect",
			res:  Parse([]byte(live)),
			want: true,
		},
		{
			name: "recoverable connection with trailing stderr",
			res: func() Result {
				r := Parse([]byte(live))
				r.Errors = append(r.Errors, "stderr: WebSocket closed unexpectedly")
				return r
			}(),
			want: true,
		},
		{
			name: "multiple recoverable connection events",
			res:  Parse([]byte(live + "\n" + live)),
			want: true,
		},
		{
			name: "non-recoverable connection error",
			res:  Parse([]byte(nonRecoverable)),
			want: false,
		},
		{
			name: "permanent auth error",
			res:  Parse([]byte(authErr)),
			want: false,
		},
		{
			name: "recoverable non-connection error",
			res:  Parse([]byte(authRecoverable)),
			want: false,
		},
		{
			name: "rate limit error",
			res:  Parse([]byte(rateLimit)),
			want: false,
		},
		{
			name: "mixed recoverable and non-recoverable connection",
			res:  Parse([]byte(live + "\n" + nonRecoverable)),
			want: false,
		},
		{
			name: "mixed recoverable connection and auth error",
			res:  Parse([]byte(live + "\n" + authErr)),
			want: false,
		},
		{
			name: "mixed auth error then recoverable connection",
			res:  Parse([]byte(authErr + "\n" + live)),
			want: false,
		},
		{
			name: "mixed recoverable connection and rate limit",
			res:  Parse([]byte(live + "\n" + rateLimit)),
			want: false,
		},
		{
			name: "already completed review",
			res:  Parse([]byte(live + "\n" + completeLine)),
			want: false,
		},
		{
			name: "stream scan error",
			res: func() Result {
				r := Parse([]byte(live))
				r.ScanErr = errors.New("stream truncated")
				return r
			}(),
			want: false,
		},
		{
			name: "stderr only",
			res:  Result{Errors: []string{"stderr: Connection failed: WebSocket closed"}},
			want: false,
		},
		{
			name: "non-json non-stderr error",
			res:  Result{Errors: []string{"Connection failed: WebSocket closed"}},
			want: false,
		},
		{
			name: "empty result",
			res:  Result{},
			want: false,
		},
		{
			name: "clean review",
			res:  Parse([]byte(completeLine)),
			want: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.res.TransientError(); got != tc.want {
				t.Fatalf("TransientError() = %v, want %v", got, tc.want)
			}
			if tc.want && tc.res.Incomplete() == "" {
				t.Fatal("transient error result must remain incomplete")
			}
		})
	}
}

func TestMinorAndFingerprints(t *testing.T) {
	res := Parse([]byte(strings.Join([]string{
		`{"type":"finding","severity":"Minor","fileName":"./internal/run/run.go","startLine":30,"title":"Prefer slices.Clone here."}`,
		`{"type":"finding","severity":"major","fileName":"internal/run/run.go","startLine":35,"title":"Check error return"}`,
		`{"type":"complete","status":"review_completed","findings":2}`,
	}, "\n")))
	minors := res.Minor()
	if len(minors) != 1 || minors[0].NormalizedSeverity() != "minor" || minors[0].IsCritical() || minors[0].IsUnknownSeverity() {
		t.Fatalf("Minor() = %+v", minors)
	}
	if got := NormalizedPath(`./internal\run/foo/../run.go`); got != "internal/run/run.go" {
		t.Fatalf("NormalizedPath() = %q", got)
	}
	for _, blank := range []string{"", ".", "./", "../escape", "/abs/path"} {
		if got := NormalizedPath(blank); got != "" {
			t.Fatalf("NormalizedPath(%q) = %q, want empty", blank, got)
		}
	}
	if !(Finding{Severity: "CRITICAL"}).IsCritical() || !(Finding{Severity: "severe"}).IsUnknownSeverity() {
		t.Fatal("severity helpers failed on critical or unknown severity")
	}
	shifted := Finding{Severity: "minor", FileName: `internal\run\run.go`, StartLine: 44, Title: "prefer slices.Clone here"}
	if minors[0].Fingerprint() != shifted.Fingerprint() {
		t.Fatalf("Fingerprint() mismatch across nearby lines: %q != %q", minors[0].Fingerprint(), shifted.Fingerprint())
	}
	otherBand := Finding{Severity: "minor", FileName: "internal/run/run.go", StartLine: 90, Title: "prefer slices.Clone here"}
	if minors[0].Fingerprint() == otherBand.Fingerprint() {
		t.Fatalf("Fingerprint() collided across distant line bands: %q", minors[0].Fingerprint())
	}
	fallback := Finding{Severity: "minor", Comment: "Avoid shadowing err in nested block"}
	if !strings.Contains(fallback.Fingerprint(), "avoid shadowing err in nested block") {
		t.Fatalf("Fingerprint() comment fallback = %q", fallback.Fingerprint())
	}
	codegenFallback := Finding{Severity: "minor", CodegenInstructions: strings.Repeat("word ", 30)}
	if fp := codegenFallback.Fingerprint(); !strings.HasPrefix(fp, "#0#word word") || len(fp) > 130 {
		t.Fatalf("Fingerprint() codegen/length fallback = %q", fp)
	}
}

func TestReviewWithControlsFreshFlagAndArgOrdering(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "coderabbit")
	script := `#!/bin/sh
printf '%s\n' "$@" > "$0.args"
printf '%s\n' "$GIT_DIR" > "$0.gitdir"
printf '{"type":"complete","status":"review_completed","findings":0}\n'
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	runner := Runner{Bin: bin, Timeout: 30 * time.Second}

	resFresh, err := runner.Review(context.Background(), dir, "base111", "GIT_DIR=/fake/git1")
	if err != nil || resFresh.Incomplete() != "" {
		t.Fatalf("Review() = %+v, %v", resFresh, err)
	}
	rawFresh, err := os.ReadFile(bin + ".args")
	if err != nil {
		t.Fatal(err)
	}
	wantFresh := []string{"review", "--deep", "--fresh", "--agent", "--base-commit", "base111", "--include-untracked"}
	if got := strings.Split(strings.TrimSpace(string(rawFresh)), "\n"); !slices.Equal(got, wantFresh) {
		t.Fatalf("Review() args = %q; want %q", got, wantFresh)
	}
	if gd, gerr := os.ReadFile(bin + ".gitdir"); gerr != nil || strings.TrimSpace(string(gd)) != "/fake/git1" {
		t.Fatalf("Review() GIT_DIR = %q, %v", string(gd), gerr)
	}

	for _, tc := range []struct {
		name string
		opts ReviewOpts
		want []string
	}{
		{
			name: "deep",
			opts: ReviewOpts{BaseSHA: "base222", Deep: true, Env: []string{"GIT_DIR=/fake/git2"}},
			want: []string{"review", "--deep", "--fresh", "--agent", "--base-commit", "base222", "--include-untracked"},
		},
		{
			name: "standard",
			opts: ReviewOpts{BaseSHA: "base222", Deep: false, Env: []string{"GIT_DIR=/fake/git2"}},
			want: []string{"review", "--fresh", "--agent", "--base-commit", "base222", "--include-untracked"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, err := runner.ReviewWith(context.Background(), dir, tc.opts)
			if err != nil || res.Incomplete() != "" {
				t.Fatalf("ReviewWith() = %+v, %v", res, err)
			}
			rawArgs, err := os.ReadFile(bin + ".args")
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Split(strings.TrimSpace(string(rawArgs)), "\n"); !slices.Equal(got, tc.want) {
				t.Fatalf("ReviewWith() args = %q; want %q", got, tc.want)
			}
			if gd, gerr := os.ReadFile(bin + ".gitdir"); gerr != nil || strings.TrimSpace(string(gd)) != "/fake/git2" {
				t.Fatalf("ReviewWith() GIT_DIR = %q, %v", string(gd), gerr)
			}
		})
	}
}

func TestReviewWithStreamsLinesAndEventsLive(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "coderabbit")
	script := `#!/bin/sh
printf '{"type":"finding","severity":"major","fileName":"main.go","startLine":10,"title":"Check err"}\n'
printf '{"type":"complete","status":"review_completed","findings":1}\n'
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	var streamed bytes.Buffer
	bw := bufio.NewWriter(&streamed)
	var events []Event
	var flushedPerLine bool

	runner := Runner{Bin: bin, Timeout: 30 * time.Second}
	res, err := runner.ReviewWith(context.Background(), dir, ReviewOpts{
		BaseSHA: "base123",
		Stream:  bw,
		OnEvent: func(ev Event) {
			events = append(events, ev)
			if ev.Type == "finding" && strings.Contains(streamed.String(), `"Check err"`) {
				flushedPerLine = true
			}
		},
	})
	if err != nil || res.Incomplete() != "" {
		t.Fatalf("ReviewWith(streaming) = %+v, %v", res, err)
	}
	if !flushedPerLine {
		t.Fatalf("expected Stream to flush per line before process exit; got %q", streamed.String())
	}
	if len(events) != 2 || events[0].Finding == nil || events[0].Finding.Title != "Check err" || events[1].Type != "complete" {
		t.Fatalf("events = %+v", events)
	}

	var rawOut bytes.Buffer
	var sinkEvents []Event
	sink := &streamSink{stream: &rawOut, onEvent: func(ev Event) { sinkEvents = append(sinkEvents, ev) }}
	_, _ = sink.Write([]byte(`{"type":"error","message":"limit"}`))
	if len(sinkEvents) != 0 {
		t.Fatalf("expected incomplete line buffered until newline or finish, got %+v", sinkEvents)
	}
	sink.finish()
	if len(sinkEvents) != 1 || sinkEvents[0].Type != "error" || !strings.Contains(sinkEvents[0].Error, "limit") {
		t.Fatalf("finish() events = %+v", sinkEvents)
	}
	if _, ok := parseLine([]byte(`not-json`), &Result{}); ok {
		t.Fatal("parseLine accepted invalid JSON")
	}
	f := Finding{Severity: "major", FileName: "a.go", StartLine: 10, Title: "Check err"}
	id := f.FingerprintID()
	if !strings.HasPrefix(id, "sha256:") || len(id) != len("sha256:")+64 || id != f.FingerprintID() {
		t.Fatalf("FingerprintID() = %q", id)
	}
}

func TestFindingIsQuestion(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		f    Finding
		want bool
	}{
		{
			name: "major_comment_question",
			f:    Finding{Severity: "major", Comment: "Question: Does X happen?\n\nCheck: run test."},
			want: true,
		},
		{
			name: "major_title_with_leading_blank_line",
			f:    Finding{Severity: "major", Title: "\n  question: Could Y hold?"},
			want: true,
		},
		{
			name: "minor_comment_question",
			f:    Finding{Severity: "minor", Comment: "Question: Should this check nil?"},
			want: true,
		},
		{
			name: "critical_question_stays_blocking",
			f:    Finding{Severity: "critical", Comment: "Question: Does this bypass auth?"},
			want: false,
		},
		{
			name: "unknown_severity_question_stays_blocking",
			f:    Finding{Severity: "blocker", Comment: "Question: Is this safe?"},
			want: false,
		},
		{
			name: "ordinary_defect_mentioning_question",
			f:    Finding{Severity: "major", Title: "Handle edge case", Comment: "This raises a question about nil handling."},
			want: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.f.IsQuestion(); got != tc.want {
				t.Fatalf("IsQuestion(%+v) = %v, want %v", tc.f, got, tc.want)
			}
		})
	}
}
