package agy

import (
	"strings"
	"testing"
)

// The stderr line agy 1.3.4 printed when a headless run tried to write a file
// without a write_file allow rule. The run still reported SUCCESS.
const deniedStderr = `jetski: no output produced — a tool required the "write_file" permission that headless mode cannot prompt for, so it was auto-denied. Add an allow-rule under permissions.allow in settings.json (e.g. write_file(<target>)). Alternatively, re-run with --dangerously-skip-permissions to auto-approve all tools.`

func TestParseTrustedRun(t *testing.T) {
	run := Parse(Run{Stdout: []byte(`{"conversation_id":"c1","status":"SUCCESS","structured_output":{"outcome":"done","summary":"added lastmod","files_changed":["a"],"checks_run":["npm run build"]},"usage":{"total_tokens":1234}}`)})
	if p := run.Problem(); p != "" {
		t.Fatalf("Problem() = %q, want trusted", p)
	}
	if run.Report.Summary != "added lastmod" || run.Envelope.Usage.TotalTokens != 1234 || run.Envelope.ConversationID != "c1" {
		t.Fatalf("parsed %+v", run)
	}
}

func TestProblems(t *testing.T) {
	cases := map[string]struct {
		run  Run
		want string
	}{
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

func TestDenials(t *testing.T) {
	got := Denials("some log line\n" + deniedStderr + "\n")
	if len(got) != 1 || got[0] != "write_file" {
		t.Fatalf("Denials() = %v, want [write_file]", got)
	}
	if got := Denials("nothing was denied here? no: all fine"); len(got) != 1 {
		t.Fatalf("a line mentioning 'denied' without a permission is kept verbatim, got %v", got)
	}
	if got := Denials("clean run\n"); len(got) != 0 {
		t.Fatalf("Denials() = %v, want none", got)
	}
}
