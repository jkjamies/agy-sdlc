package adk_test

import (
	"context"
	"errors"
	"io"
	"iter"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/agent/adk"
	"github.com/jkjamies/agy-sdlc/internal/agent/agy"
	"github.com/jkjamies/agy-sdlc/internal/platform/agentrt"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"google.golang.org/adk/v2/model"
	"google.golang.org/adk/v2/session"
	"google.golang.org/genai"
)

type conformanceHarness struct {
	runtime      string
	newClean     func(t *testing.T) agentrt.Agent
	newMultiTurn func(t *testing.T) agentrt.Agent
	newTimeout   func(t *testing.T) agentrt.Agent
	newHandoff   func(t *testing.T) agentrt.Agent
}

func runAgentRTConformance(t *testing.T, h conformanceHarness) {
	t.Helper()

	t.Run(h.runtime+"-resolve-and-prompt-scope", func(t *testing.T) {
		ag := h.newClean(t)
		m, err := ag.Resolve(context.Background(), t.TempDir())
		if err != nil || m.ID == "" {
			t.Fatalf("Resolve() = %+v, %v", m, err)
		}
		sp, ok := ag.(agentrt.PromptScopeProvider)
		if !ok {
			t.Fatalf("%s agent does not implement agentrt.PromptScopeProvider", h.runtime)
		}
		cfg := repoconfig.Config{Checks: []repoconfig.Check{{Name: "test", Command: []string{"go", "test", "./..."}, AgentMayRun: true}}}
		scope := sp.PromptScope(cfg)
		for name, val := range map[string]string{
			"CommandScope":   scope.CommandScope,
			"ToolRules":      scope.ToolRules,
			"ReadDiscipline": scope.ReadDiscipline,
			"ReportFooter":   scope.ReportFooter,
			"ResolveFooter":  scope.ResolveFooter,
			"SyncFooter":     scope.SyncFooter,
			"Continuation":   scope.Continuation,
		} {
			if strings.TrimSpace(val) == "" {
				t.Errorf("%s PromptScope.%s is empty", h.runtime, name)
			}
		}
	})

	t.Run(h.runtime+"-multi-round-continuation-and-usage", func(t *testing.T) {
		dir := t.TempDir()
		ag := h.newMultiTurn(t)
		if closer, ok := ag.(io.Closer); ok {
			t.Cleanup(func() { _ = closer.Close() })
		}
		var progress []agentrt.TurnProgress
		r1, err := ag.RunTurn(context.Background(), dir, "round 1", "", agentrt.TurnOpts{
			OnProgress: func(tp agentrt.TurnProgress) { progress = append(progress, tp) },
		})
		if err != nil {
			t.Fatalf("round 1 error = %v", err)
		}
		if prob := r1.Problem(); prob != "" {
			t.Fatalf("round 1 Problem() = %q", prob)
		}
		if r1.Envelope.ConversationID == "" || r1.Envelope.Usage == nil || r1.Envelope.Usage.TotalTokens <= 0 || r1.ContextTokens <= 0 {
			t.Fatalf("round 1 telemetry incomplete: %+v", r1)
		}
		r2, err := ag.RunTurn(context.Background(), dir, "round 2", r1.Envelope.ConversationID, agentrt.TurnOpts{})
		if err != nil {
			t.Fatalf("round 2 error = %v", err)
		}
		if prob := r2.Problem(); prob != "" {
			t.Fatalf("round 2 Problem() = %q", prob)
		}
		if r2.Envelope.ConversationID != r1.Envelope.ConversationID || r2.Envelope.Usage == nil || r2.Envelope.Usage.TotalTokens <= 0 {
			t.Fatalf("round 2 continuation mismatch: %+v", r2)
		}
		if len(progress) == 0 {
			t.Errorf("expected OnProgress events on round 1")
		}
	})

	t.Run(h.runtime+"-timeout-and-cancel", func(t *testing.T) {
		dir := t.TempDir()
		ag := h.newTimeout(t)
		if closer, ok := ag.(io.Closer); ok {
			t.Cleanup(func() { _ = closer.Close() })
		}
		r, err := ag.RunTurn(context.Background(), dir, "slow", "", agentrt.TurnOpts{MaxDuration: 60 * time.Millisecond})
		if err != nil {
			t.Fatalf("timeout RunTurn returned error %v, want TimedOut run", err)
		}
		if r.TimedOut <= 0 || r.Problem() == "" {
			t.Fatalf("timeout run = %+v, problem=%q", r, r.Problem())
		}

		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		rCancel, errCancel := ag.RunTurn(ctx, dir, "canceled", "", agentrt.TurnOpts{})
		if errCancel == nil && rCancel.Problem() == "" {
			t.Fatalf("canceled RunTurn succeeded unexpectedly: %+v", rCancel)
		}
	})

	t.Run(h.runtime+"-incomplete-or-error-handoff", func(t *testing.T) {
		dir := t.TempDir()
		ag := h.newHandoff(t)
		if closer, ok := ag.(io.Closer); ok {
			t.Cleanup(func() { _ = closer.Close() })
		}
		r1, err := ag.RunTurn(context.Background(), dir, "start", "", agentrt.TurnOpts{})
		if err != nil {
			t.Fatalf("handoff turn 1 error = %v", err)
		}
		if r1.Problem() == "" || r1.Envelope.ConversationID == "" {
			t.Fatalf("handoff turn 1 should fail with active conversation id: %+v", r1)
		}
		if h.runtime == "adk" && (!r1.Incomplete || !r1.UsageIsTurnDelta) {
			t.Fatalf("adk handoff turn 1 must set Incomplete and UsageIsTurnDelta: %+v", r1)
		}
		r2, err := ag.RunTurn(context.Background(), dir, "continue", r1.Envelope.ConversationID, agentrt.TurnOpts{})
		if err != nil || r2.Problem() != "" || r2.Envelope.ConversationID != r1.Envelope.ConversationID {
			t.Fatalf("handoff turn 2 = %+v, err=%v, problem=%q", r2, err, r2.Problem())
		}
	})
}

func TestAgentRTConformanceBothAgyAndADK(t *testing.T) {
	t.Parallel()

	runAgentRTConformance(t, conformanceHarness{
		runtime: "adk",
		newClean: func(t *testing.T) agentrt.Agent {
			return &adk.Runner{
				ModelName: adk.DefaultModel,
				LLM:       &conformanceLLM{steps: []confStep{confSubmit("ok", 100, 20)}},
				MaxSteps:  10,
				Sessions:  session.InMemoryService(),
			}
		},
		newMultiTurn: func(t *testing.T) agentrt.Agent {
			return &adk.Runner{
				ModelName: adk.DefaultModel,
				LLM: &conformanceLLM{steps: []confStep{
					confSubmit("round 1", 120, 30),
					confSubmit("round 2", 180, 40),
				}},
				MaxSteps: 10,
				Sessions: session.InMemoryService(),
			}
		},
		newTimeout: func(t *testing.T) agentrt.Agent {
			return &adk.Runner{
				ModelName: adk.DefaultModel,
				LLM:       &conformanceLLM{steps: []confStep{{delay: 500 * time.Millisecond}}},
				MaxSteps:  5,
				Sessions:  session.InMemoryService(),
			}
		},
		newHandoff: func(t *testing.T) agentrt.Agent {
			return &adk.Runner{
				ModelName: adk.DefaultModel,
				LLM: &conformanceLLM{steps: []confStep{
					{err: errors.New("429 RESOURCE_EXHAUSTED")},
					confSubmit("recovered", 90, 15),
				}},
				MaxSteps: 5,
				Sessions: session.InMemoryService(),
			}
		},
	})

	runAgentRTConformance(t, conformanceHarness{
		runtime: "agy",
		newClean: func(t *testing.T) agentrt.Agent {
			return fakeAgyRunner(t, "clean")
		},
		newMultiTurn: func(t *testing.T) agentrt.Agent {
			return fakeAgyRunner(t, "multi")
		},
		newTimeout: func(t *testing.T) agentrt.Agent {
			return fakeAgyRunner(t, "timeout")
		},
		newHandoff: func(t *testing.T) agentrt.Agent {
			return fakeAgyRunner(t, "handoff")
		},
	})
}

type confStep struct {
	resp  *model.LLMResponse
	err   error
	delay time.Duration
}

type conformanceLLM struct {
	mu    sync.Mutex
	steps []confStep
	calls int
}

func (c *conformanceLLM) Name() string { return adk.DefaultModel }

func (c *conformanceLLM) GenerateContent(ctx context.Context, _ *model.LLMRequest, _ bool) iter.Seq2[*model.LLMResponse, error] {
	c.mu.Lock()
	idx := c.calls
	c.calls++
	var st confStep
	if idx < len(c.steps) {
		st = c.steps[idx]
	}
	c.mu.Unlock()
	return func(yield func(*model.LLMResponse, error) bool) {
		if st.delay > 0 {
			tm := time.NewTimer(st.delay)
			defer tm.Stop()
			select {
			case <-ctx.Done():
				yield(nil, ctx.Err())
				return
			case <-tm.C:
			}
		}
		if st.err != nil {
			yield(nil, st.err)
			return
		}
		yield(st.resp, nil)
	}
}

func confSubmit(summary string, in, out int32) confStep {
	return confStep{
		resp: &model.LLMResponse{
			Content: &genai.Content{
				Role: genai.RoleModel,
				Parts: []*genai.Part{{
					FunctionCall: &genai.FunctionCall{
						ID:   "fc-submit",
						Name: "submit_report",
						Args: map[string]any{
							"outcome":       "done",
							"summary":       summary,
							"files_changed": []any{},
							"checks_run":    []any{},
						},
					},
				}},
			},
			TurnComplete: true,
			UsageMetadata: &genai.GenerateContentResponseUsageMetadata{
				PromptTokenCount:     in,
				CandidatesTokenCount: out,
				TotalTokenCount:      in + out,
			},
		},
	}
}

func fakeAgyRunner(t *testing.T, mode string) agy.Runner {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "fake-agy")
	countFile := filepath.Join(dir, "count")
	script := `#!/bin/sh
if [ "$2" = "/model" ]; then
  echo '{"status":"SUCCESS","command":{"name":"model","data":{"id":"gemini-4-hydrogen-high","label":"Gemini 4","effort":"high"}}}'
  exit 0
fi
mode="$1"
count=0
if [ -f "` + countFile + `" ]; then
  count=$(cat "` + countFile + `")
fi
count=$((count + 1))
echo "$count" > "` + countFile + `"
case "` + mode + `" in
  timeout)
    sleep 2
    exit 0
    ;;
  handoff)
    if [ "$count" = "1" ]; then
      echo '{"event":"init","conversation_id":"agy-conv-1"}'
      echo '{"event":"step_update","step_update":{"step_index":1,"state":"DONE","usage":{"input_tokens":50,"output_tokens":10,"total_tokens":60}}}'
      echo '{"event":"result","result":{"conversation_id":"agy-conv-1","status":"ERROR","error":"mid-turn glitch","num_turns":1,"usage":{"input_tokens":50,"output_tokens":10,"total_tokens":60}}}'
      exit 1
    fi
    echo '{"event":"init","conversation_id":"agy-conv-1"}'
    echo '{"event":"step_update","step_update":{"step_index":2,"state":"DONE","usage":{"input_tokens":90,"output_tokens":20,"total_tokens":110}}}'
    echo '{"event":"result","result":{"conversation_id":"agy-conv-1","status":"SUCCESS","num_turns":2,"structured_output":{"outcome":"done","summary":"recovered","files_changed":[],"checks_run":[]},"usage":{"input_tokens":140,"output_tokens":30,"total_tokens":170}}}'
    exit 0
    ;;
  *)
    echo '{"event":"init","conversation_id":"agy-conv-1"}'
    echo '{"event":"step_update","step_update":{"step_index":1,"state":"DONE","usage":{"input_tokens":120,"output_tokens":30,"total_tokens":150}}}'
    echo '{"event":"result","result":{"conversation_id":"agy-conv-1","status":"SUCCESS","num_turns":'$count',"structured_output":{"outcome":"done","summary":"ok","files_changed":[],"checks_run":[]},"usage":{"input_tokens":120,"output_tokens":30,"total_tokens":150}}}'
    exit 0
    ;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return agy.Runner{
		Bin:        bin,
		SchemaPath: filepath.Join(dir, "schema.json"),
		Sandbox:    true,
		Sleep:      func(context.Context, time.Duration) error { return nil },
	}
}
