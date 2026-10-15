package coderabbit

import (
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
}
