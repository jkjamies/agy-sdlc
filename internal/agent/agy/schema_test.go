package agy

import (
	"testing"

	"github.com/jkjamies/agy-sdlc/internal/platform/agentrt"
)

func TestParseReadsThreadAnswers(t *testing.T) {
	out := `{"conversation_id":"c","status":"SUCCESS","structured_output":{"outcome":"done","summary":"s","files_changed":[],"checks_run":[],
	  "threads":[{"id":"T1","verdict":"fixed","note":"done"},{"id":"T2","verdict":"invalid","note":"disagree"}]},"usage":{"total_tokens":10}}`
	run := Parse(agentrt.Run{Stdout: []byte(out)})
	if run.Problem() != "" || len(run.Report.Threads) != 2 || run.Report.Threads[0].Verdict != "fixed" || run.Report.Threads[1].Note != "disagree" {
		t.Fatalf("Parse() = %+v (%s)", run.Report, run.Problem())
	}
}
