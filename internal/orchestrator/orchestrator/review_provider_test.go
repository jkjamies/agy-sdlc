package orchestrator

import (
	"testing"

	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

func TestAgentModelChooseReviewAndTelemetryReviewUsage(t *testing.T) {
	t.Parallel()
	var empty AgentModel
	if got, _ := empty.ChooseReview(); got != task.DefaultReviewModel {
		t.Fatalf("empty.ChooseReview() = %q, want %q", got, task.DefaultReviewModel)
	}
	custom := AgentModel{Review: "gemini-4-neon-medium"}
	if err := custom.Validate(); err != nil {
		t.Fatalf("custom.Validate() = %v", err)
	}
	if got, _ := custom.ChooseReview(); got != "gemini-4-neon-medium" {
		t.Fatalf("custom.ChooseReview() = %q, want gemini-4-neon-medium", got)
	}
	bad := AgentModel{Review: "bad model name!"}
	if err := bad.Validate(); err == nil {
		t.Fatal("AgentModel{Review: bad}.Validate() = nil, want error")
	}

	// runOf includes ReviewUsage in Run.Usage.
	res := task.Result{
		TaskID:      "KW-77",
		Outcome:     task.ReadyForPR,
		ReviewsUsed: 2,
		ReviewUsage: task.Usage{Input: 700, Output: 120, Thinking: 30, CacheRead: 200},
	}
	got := runOf(res, task.Budget{MaxTokens: 100_000})
	if got.Usage.Input != 700 || got.Usage.Output != 120 || got.Usage.Thinking != 30 || got.Usage.CacheRead != 200 {
		t.Fatalf("runOf ReviewUsage = %+v", got.Usage)
	}
	if got.ReviewStats.CLIReviews != 2 {
		t.Fatalf("runOf CLIReviews = %d, want 2", got.ReviewStats.CLIReviews)
	}

	// Verify Task.ReviewModel is populated only when EffectiveReviewProvider == agy.
	e := newEnv(t)
	e.o.Repos = func(name string) (repoconfig.Config, error) {
		return repoconfig.Config{
			Name:               name,
			CloneURL:           "https://github.com/o/r.git",
			BaseBranch:         "main",
			ReviewProvider:     repoconfig.ReviewProviderAgy,
			BlockingSeverities: []string{"critical", "major"},
			Checks:             []repoconfig.Check{{Name: "test", Command: repoconfig.Command{"go", "test", "./..."}}},
		}, nil
	}
	e.o.AgentModel = func() (AgentModel, error) {
		return AgentModel{Review: "gemini-4-neon-medium"}, nil
	}
	for i := 0; i < 3; i++ {
		e.tick(t)
	}
	rec := e.record(t)
	if rec.Task.ReviewModel != "gemini-4-neon-medium" {
		t.Fatalf("Task.ReviewModel = %q, want gemini-4-neon-medium", rec.Task.ReviewModel)
	}
}
