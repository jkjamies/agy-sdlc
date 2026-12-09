package run

import (
	"context"
	"strings"
	"testing"

	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

func TestSinglePassReviewDetectsTreeMutationDuringReview(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		result string
	}{
		{name: "blocking", result: blocking},
		{name: "clean", result: clean},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tk := newTask()
			agent := &fakeAgent{t: t, steps: []step{
				{edit: write("site.txt", "before-review\n"), outcome: "done"},
			}}
			rev := &fakeReviewer{
				results: []string{tc.result},
				during: func(dir string) {
					write("site.txt", "mutated-during-review\n")(t, dir)
				},
			}
			res, _ := executeTask(context.Background(), t, tk, agent, rev, checkScript{})
			if res.Outcome != task.NeedsHuman || !strings.Contains(res.Reason, "working tree changed while CodeRabbit was reviewing it") {
				t.Fatalf("%s tree move = %+v", tc.name, res)
			}
		})
	}
}

func TestPreReviewDigestsPreservesLeadingSpaceGitPath(t *testing.T) {
	t.Parallel()
	tk := newTask()
	agent := &fakeAgent{t: t, steps: []step{
		{edit: write(" spaced.txt", "before-review\n"), outcome: "done"},
	}}
	rev := &fakeReviewer{
		results: []string{clean},
		during: func(dir string) {
			write(" spaced.txt", "mutated-during-review\n")(t, dir)
		},
	}
	res, _ := executeTask(context.Background(), t, tk, agent, rev, checkScript{})
	if res.Outcome != task.NeedsHuman || !strings.Contains(res.Reason, "working tree changed while CodeRabbit was reviewing it") {
		t.Fatalf("spaced path tree move = %+v", res)
	}
}

func TestRiskTieredReviewSkipAndSinglePassHandoff(t *testing.T) {
	t.Parallel()

	t.Run("low-risk KindNew with PR skips CLI review as ReadyForPR", func(t *testing.T) {
		tk := newTask()
		tk.Risk = task.RiskLow
		agent := &fakeAgent{t: t, steps: []step{{edit: write("site.txt", "hello\n"), outcome: "done"}}}
		rev := &fakeReviewer{results: []string{blocking}}
		res, _ := executeTask(context.Background(), t, tk, agent, rev, checkScript{})
		if res.Outcome != task.ReadyForPR || res.ReviewSkippedReason != task.ReviewSkippedLowRisk || res.ReviewsUsed != 0 || len(rev.opts) != 0 {
			t.Fatalf("low-risk KindNew = %+v, calls=%d", res, len(rev.opts))
		}
	})

	t.Run("low-risk KindNew with CodeRabbitOff stays Unreviewed", func(t *testing.T) {
		tk := newTask()
		tk.Risk = task.RiskLow
		agent := &fakeAgent{t: t, steps: []step{{edit: write("site.txt", "hello\n"), outcome: "done"}}}
		res, _ := executeOff(t, tk, agent, &fakeReviewer{})
		if res.Outcome != task.Unreviewed || res.ReviewSkippedReason != "" || res.ReviewsUsed != 0 {
			t.Fatalf("low-risk CodeRabbitOff = %+v", res)
		}
	})

	t.Run("low-risk KindNew editing .coderabbit.yaml stays Unreviewed", func(t *testing.T) {
		tk := newTask()
		tk.Risk = task.RiskLow
		agent := &fakeAgent{t: t, steps: []step{{edit: write(".coderabbit.yaml", "reviews:\n  profile: chill\n"), outcome: "done"}}}
		rev := &fakeReviewer{}
		res, _ := executeTask(context.Background(), t, tk, agent, rev, checkScript{})
		if res.Outcome != task.Unreviewed || res.ReviewSkippedReason != "" || res.ReviewsUsed != 0 || len(rev.opts) != 0 {
			t.Fatalf("low-risk .coderabbit.yaml = %+v, calls=%d", res, len(rev.opts))
		}
	})

	t.Run("low-risk NoPR still runs single local CLI review", func(t *testing.T) {
		tk := newTask()
		tk.Risk = task.RiskLow
		tk.NoPR = true
		tk.ScheduleBranch = "agy/sched-tidy"
		agent := &fakeAgent{t: t, steps: []step{{edit: write("site.txt", "hello\n"), outcome: "done"}}}
		rev := &fakeReviewer{results: []string{clean}}
		res, _ := executeTask(context.Background(), t, tk, agent, rev, checkScript{})
		if res.Outcome != task.ReadyForPR || res.ReviewSkippedReason != "" || res.ReviewsUsed != 1 || len(rev.opts) != 1 {
			t.Fatalf("low-risk NoPR = %+v, calls=%d", res, len(rev.opts))
		}
	})

	t.Run("high-risk KindNew runs 1 CLI review and 1 fix turn then finishes ReadyForPR", func(t *testing.T) {
		tk := newTask()
		tk.Risk = task.RiskHigh
		agent := &fakeAgent{t: t, steps: []step{
			{edit: write("site.txt", "v1\n"), outcome: "done"},
			{edit: write("site.txt", "v2\n"), outcome: "done", findings: `[{"id":"F1","verdict":"fixed","note":"fixed greeting"}]`},
		}}
		rev := &fakeReviewer{results: []string{blocking}}
		res, _ := executeTask(context.Background(), t, tk, agent, rev, checkScript{})
		if res.Outcome != task.ReadyForPR || res.ReviewsUsed != 1 || len(rev.opts) != 1 || len(res.Rounds) != 2 {
			t.Fatalf("high-risk single-pass fix = %+v, calls=%d", res, len(rev.opts))
		}
		if res.ReviewStats == nil || res.ReviewStats.CLIReviews != 1 || res.ReviewStats.Accepted != 1 || len(res.FixedFindings) != 1 {
			t.Fatalf("high-risk stats/fixed = %+v / %v", res.ReviewStats, res.FixedFindings)
		}
	})
}
