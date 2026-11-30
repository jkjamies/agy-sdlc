package run

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

func TestTheResultNamesTheModelAndWhatEachRoundUsed(t *testing.T) {
	t.Parallel()
	agent := &fakeAgent{t: t, steps: []step{
		{edit: write("site.txt", "hello\n"), outcome: "done", numTurns: 1, tokens: 1000},
		{edit: write("site.txt", "Hello, world.\n"), outcome: "done", numTurns: 2, tokens: 3000},
	}}
	reviewer := &fakeReviewer{results: []string{blocking, clean}}
	res, p := executeTask(context.Background(), t, newTask(), agent, reviewer, checkScript{})
	if res.Outcome != task.ReadyForPR || len(res.Rounds) != 2 {
		t.Fatalf("result = %+v", res)
	}
	if res.Model == nil || *res.Model != (task.Model{ID: flashHigh.ID, Label: flashHigh.Label, Effort: flashHigh.Effort}) {
		t.Fatalf("Model = %+v; want the model agy resolved", res.Model)
	}
	// Asked once, in the task's own directory: the checkout's files are
	// the repository's, which nothing but the turn itself reads.
	if len(agent.resolvedIn) != 1 || agent.resolvedIn[0] != p.State || strings.HasPrefix(agent.resolvedIn[0], p.Checkout) {
		t.Errorf("asked for the model in %q; want once, in %s", agent.resolvedIn, p.State)
	}
	for i, want := range []task.Usage{
		{Input: 900, Output: 100, Thinking: 50, CacheRead: 5000},
		{Input: 1800, Output: 200, Thinking: 100, CacheRead: 10000},
	} {
		if got := res.Rounds[i].Usage; got != want || res.Rounds[i].Tokens != want.Input+want.Output {
			t.Errorf("round %d used %+v, %d tokens; want %+v", i+1, got, res.Rounds[i].Tokens, want)
		}
	}
	if res.TotalTokens != 3000 {
		t.Errorf("TotalTokens = %d; the budget still counts input and output", res.TotalTokens)
	}
}

func TestAModelAgyCantNameStopsNothing(t *testing.T) {
	t.Parallel()
	agent := &fakeAgent{t: t, steps: []step{{edit: write("site.txt", "hello\n"), outcome: "done"}}, modelErr: errors.New("agy /model: exit status 3")}
	res, out := execute(t, agent, &fakeReviewer{results: []string{clean}}, checkScript{})
	if res.Outcome != task.ReadyForPR || res.Model != nil {
		t.Fatalf("result = %+v; want it ready, naming no model", res)
	}
	if b, err := readFile(filepath.Join(out, "logs"), "model.log"); err != nil || !strings.Contains(string(b), "exit status 3") {
		t.Errorf("model.log = %q, %v; want why agy named none", b, err)
	}
}
