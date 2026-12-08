package run

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jkjamies/agy-sdlc/internal/platform/coderabbit"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

type fakeVerifier struct {
	results []coderabbit.VerifyResult
	calls   int
}

func (f *fakeVerifier) VerifyWith(_ context.Context, _ string, opts coderabbit.VerifyOpts) (coderabbit.VerifyResult, error) {
	i := f.calls
	f.calls++
	res := f.results[min(i, len(f.results)-1)]
	if opts.Stream != nil && len(res.Raw) > 0 {
		_, _ = opts.Stream.Write(res.Raw)
	}
	if opts.OnEvent != nil {
		opts.OnEvent(coderabbit.VerifyEvent{Type: "verify", Phase: "running", Message: "Testing flow", RunID: res.RunID})
	}
	return res, nil
}

func TestRunExecutesCLIVerifyAndWritesLogAndSummary(t *testing.T) {
	t.Parallel()
	tk := newTask()
	agent := &fakeAgent{t: t, steps: []step{{edit: write("site.txt", "verified\n"), outcome: "done"}}}
	ver := &fakeVerifier{results: []coderabbit.VerifyResult{{
		Raw:             []byte(`{"type":"complete","command":"verify","status":"passed"}` + "\n"),
		RunID:           "run-e2e",
		Status:          "passed",
		Summary:         "All runtime checks passed",
		ScenariosTotal:  1,
		ScenariosPassed: 1,
		HasResult:       true,
		Complete:        &coderabbit.VerifyComplete{Command: "verify", Status: "passed"},
	}}}
	cfg := config()
	cfg.CodeRabbitVerify = true
	ly := layout.Layout{Work: t.TempDir(), State: t.TempDir()}
	d := newDeps(t, agent, &fakeReviewer{results: []string{clean}}, checkScript{})
	d.Verifier = ver
	res, err := Execute(context.Background(), tk, cfg, ly, d)
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if res.Outcome != task.ReadyForPR || res.VerifiesUsed != 1 || res.VerifySummary == nil || res.VerifySummary.Status != task.VerifyStatusPassed || res.VerifySummary.RunID != "run-e2e" {
		t.Fatalf("result = %+v, summary = %+v", res, res.VerifySummary)
	}
	if res.VerifyPatchDigest == "" {
		t.Fatal("expected VerifyPatchDigest to be persisted")
	}
	rawLog, err := os.ReadFile(filepath.Join(ly.For(tk.ID).Out, "logs", "verify-1.ndjson"))
	if err != nil || !strings.Contains(string(rawLog), `"verify"`) {
		t.Fatalf("verify-1.ndjson = %q, %v", string(rawLog), err)
	}
}

func TestRunSkipsCLIVerifyOnKindResolveAndZeroBudget(t *testing.T) {
	t.Parallel()
	tk := newTask()
	tk.Budget.MaxVerifies = ptr(0)
	agent := &fakeAgent{t: t, steps: []step{{edit: write("site.txt", "zero\n"), outcome: "done"}}}
	ver := &fakeVerifier{results: []coderabbit.VerifyResult{{Status: "passed", HasResult: true}}}
	cfg := config()
	cfg.CodeRabbitVerify = true
	ly := layout.Layout{Work: t.TempDir(), State: t.TempDir()}
	d := newDeps(t, agent, &fakeReviewer{results: []string{clean}}, checkScript{})
	d.Verifier = ver
	res, err := Execute(context.Background(), tk, cfg, ly, d)
	if err != nil || res.Outcome != task.ReadyForPR || ver.calls != 0 || res.VerifiesUsed != 0 {
		t.Fatalf("zero budget Execute() = %+v, err=%v, calls=%d", res, err, ver.calls)
	}
}
