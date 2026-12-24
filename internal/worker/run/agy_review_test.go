package run

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/jkjamies/agy-sdlc/internal/platform/agy"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

type stubReviewAgent struct {
	prompts []string
	convs   []string
	runs    []agy.Run
	idx     int
}

func (s *stubReviewAgent) RunTurnOpts(_ context.Context, _, prompt, conversationID string, _ agy.TurnOpts) (agy.Run, error) {
	s.prompts = append(s.prompts, prompt)
	s.convs = append(s.convs, conversationID)
	i := s.idx
	s.idx++
	if i < len(s.runs) {
		return s.runs[i], nil
	}
	return agy.Run{}, nil
}

func TestExecuteAgyReviewerPass1FixPass2DeltaAuditAndUsage(t *testing.T) {
	t.Parallel()
	tk := newTask()
	tk.Risk = task.RiskMedium
	tk.ReviewModel = "gemini-4-neon-high"

	agent := &fakeAgent{
		t: t,
		steps: []step{
			{edit: write("site.txt", "round 1\n"), outcome: "done"},
			{
				edit:     write("site.txt", "round 2 fixed\n"),
				outcome:  "done",
				findings: `[{"id":"F1","verdict":"fixed","note":"Fixed bug"}]`,
			},
		},
	}
	revAgent := &stubReviewAgent{
		runs: []agy.Run{
			{
				Envelope: agy.Envelope{
					Status:           "SUCCESS",
					StructuredOutput: json.RawMessage(`{"summary":"blocking bug","findings":[{"file":"site.txt","start_line":1,"severity":"major","diff_origin":"introduced","confidence":"high","title":"Incomplete content","comment":"Fix site.txt"}]}`),
					Usage:            &agy.Usage{InputTokens: 600, OutputTokens: 150, ThinkingTokens: 40, CacheReadTokens: 100},
				},
			},
			{
				Envelope: agy.Envelope{
					Status:           "SUCCESS",
					StructuredOutput: json.RawMessage(`{"summary":"clean after fix","findings":[]}`),
					Usage:            &agy.Usage{InputTokens: 400, OutputTokens: 100, ThinkingTokens: 20, CacheReadTokens: 200},
				},
			},
		},
	}

	cfg := config()
	cfg.ReviewProvider = repoconfig.ReviewProviderAgy
	ly := layout.Layout{Work: t.TempDir(), State: t.TempDir()}
	d := newDeps(t, agent, nil, checkScript{})
	d.Reviewer = nil
	d.ReviewAgent = revAgent

	res, err := Execute(t.Context(), tk, cfg, ly, d)
	if err != nil {
		t.Fatalf("Execute = %v", err)
	}
	if res.Outcome != task.ReadyForPR {
		t.Fatalf("outcome = %q (%s), want ready_for_pr", res.Outcome, res.Reason)
	}
	if res.ReviewsUsed != 2 {
		t.Fatalf("ReviewsUsed = %d, want 2 (Pass 1 + Pass 2 delta audit)", res.ReviewsUsed)
	}
	if len(revAgent.prompts) != 2 {
		t.Fatalf("review calls = %d, want 2", len(revAgent.prompts))
	}
	for i, c := range revAgent.convs {
		if c != "" {
			t.Errorf("review call %d conversationID = %q, want empty", i, c)
		}
	}
	if !strings.Contains(revAgent.prompts[1], "POST-FIX DELTA AUDIT") || !strings.Contains(revAgent.prompts[1], "delta-001.diff") {
		t.Fatalf("pass 2 prompt missing delta audit manifest:\n%s", revAgent.prompts[1])
	}
	if res.ReviewUsage.Input != 1000 || res.ReviewUsage.Output != 250 || res.ReviewUsage.Thinking != 60 || res.ReviewUsage.CacheRead != 300 {
		t.Fatalf("ReviewUsage = %+v, want input=1000 output=250 thinking=60 cache=300", res.ReviewUsage)
	}
	if u := res.Usage(); u.Input < 1000 || u.Output < 250 {
		t.Fatalf("Result.Usage() = %+v, missing ReviewUsage", u)
	}
}

func TestExecuteAgyReviewerAllowsCodeRabbitConfigEditAndTotalOnlyUsage(t *testing.T) {
	t.Parallel()
	tk := newTask()
	tk.Risk = task.RiskMedium
	tk.ReviewModel = "gemini-4-neon-high"

	agent := &fakeAgent{
		t: t,
		steps: []step{
			{edit: write(".coderabbit.yaml", "reviews:\n  profile: assertive\n"), outcome: "done"},
		},
	}
	revAgent := &stubReviewAgent{
		runs: []agy.Run{
			{
				Envelope: agy.Envelope{
					Status:           "SUCCESS",
					StructuredOutput: json.RawMessage(`{"summary":"clean","findings":[]}`),
					Usage:            &agy.Usage{TotalTokens: 4321},
				},
			},
		},
	}

	cfg := config()
	cfg.ReviewProvider = repoconfig.ReviewProviderAgy
	ly := layout.Layout{Work: t.TempDir(), State: t.TempDir()}
	d := newDeps(t, agent, nil, checkScript{})
	d.Reviewer = nil
	d.ReviewAgent = revAgent

	res, err := Execute(t.Context(), tk, cfg, ly, d)
	if err != nil {
		t.Fatalf("Execute = %v", err)
	}
	if res.Outcome != task.ReadyForPR {
		t.Fatalf("outcome = %q (%s), want ready_for_pr (CodeRabbit config edit should not downgrade agy review)", res.Outcome, res.Reason)
	}
	if res.TotalTokens < 4321 {
		t.Fatalf("TotalTokens = %d, want >= 4321 from total-only review usage", res.TotalTokens)
	}
}
