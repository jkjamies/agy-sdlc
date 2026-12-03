package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/agent/adk"
	"github.com/jkjamies/agy-sdlc/internal/agent/models"
	"github.com/jkjamies/agy-sdlc/internal/platform/agentrt"
	"github.com/jkjamies/agy-sdlc/internal/platform/coderabbit"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/proc"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/worker/run"
)

func gitIn(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.CommandContext(context.Background(), "git", args...)
	cmd.Dir = dir
	cmd.Env = proc.CleanEnv(
		"GIT_ALLOW_PROTOCOL=file",
		"GIT_AUTHOR_NAME=test",
		"GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=test",
		"GIT_COMMITTER_EMAIL=test@example.com",
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func makeBareRepo(t *testing.T) string {
	t.Helper()
	work := filepath.Join(t.TempDir(), "src")
	bare := filepath.Join(t.TempDir(), "repo.git")
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatal(err)
	}
	gitIn(t, work, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(work, "site.txt"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitIn(t, work, "add", "-A")
	gitIn(t, work, "commit", "-q", "-m", "initial")
	gitIn(t, work, "clone", "--bare", "-q", work, bare)
	return "file://" + bare
}

type noopReviewer struct{}

func (noopReviewer) ReviewWith(context.Context, string, coderabbit.ReviewOpts) (coderabbit.Result, error) {
	return coderabbit.Result{Complete: &coderabbit.Complete{Status: "complete", Outcome: "success"}}, nil
}

func sseFunctionCall(name string, args map[string]any, promptTok, candTok int) string {
	payload := map[string]any{
		"candidates": []any{map[string]any{
			"content": map[string]any{
				"role": "model",
				"parts": []any{map[string]any{
					"functionCall": map[string]any{
						"name": name,
						"args": args,
					},
				}},
			},
			"finishReason": "STOP",
		}},
		"usageMetadata": map[string]any{
			"promptTokenCount":     promptTok,
			"candidatesTokenCount": candTok,
			"totalTokenCount":      promptTok + candTok,
		},
	}
	b, _ := json.Marshal(payload)
	return fmt.Sprintf("data: %s\n\n", b)
}

func TestRunExecuteADKMultiRoundCheckFixMaxStepsAnd429Recovery(t *testing.T) {
	remote := makeBareRepo(t)
	root := t.TempDir()
	ly, err := layout.New(filepath.Join(root, "work"), filepath.Join(root, "state"))
	if err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	callNum := 0
	responses := []struct {
		status int
		body   string
	}{
		// Round 1, Turn 1, Step 1: read site.txt
		{http.StatusOK, sseFunctionCall("read_file", map[string]any{"path": "site.txt"}, 100, 15)},
		// Round 1, Turn 1, Step 2: edit site.txt to "wrong" -> hits MaxSteps=2 -> Incomplete=true
		{http.StatusOK, sseFunctionCall("edit_file", map[string]any{"path": "site.txt", "old_text": "hello", "new_text": "wrong"}, 140, 20)},
		// Round 1, Continuation 1: HTTP 429 transient error -> Incomplete=true
		{http.StatusTooManyRequests, `{"error":{"code":429,"message":"rate limit exceeded","status":"RESOURCE_EXHAUSTED"}}`},
		// Round 1, Continuation 2: submit_report -> check fails because site.txt != "fixed"
		{http.StatusOK, sseFunctionCall("submit_report", map[string]any{
			"outcome":       "done",
			"summary":       "first attempt",
			"files_changed": []any{"site.txt"},
			"checks_run":    []any{},
		}, 160, 25)},
		// Round 2, Step 1: fix site.txt to "fixed"
		{http.StatusOK, sseFunctionCall("edit_file", map[string]any{"path": "site.txt", "old_text": "wrong", "new_text": "fixed"}, 180, 20)},
		// Round 2, Step 2: submit_report -> check passes!
		{http.StatusOK, sseFunctionCall("submit_report", map[string]any{
			"outcome":       "done",
			"summary":       "fixed check failure",
			"files_changed": []any{"site.txt"},
			"checks_run":    []any{},
		}, 200, 30)},
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		idx := callNum
		callNum++
		mu.Unlock()
		if idx >= len(responses) {
			http.Error(w, `{"error":{"code":500,"message":"unexpected extra call"}}`, http.StatusInternalServerError)
			return
		}
		resp := responses[idx]
		if resp.status != http.StatusOK {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(resp.status)
			_, _ = io.WriteString(w, resp.body)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, resp.body)
	}))
	t.Cleanup(srv.Close)

	keyFile := filepath.Join(root, "gemini.key")
	if err := os.WriteFile(keyFile, []byte("synthetic-integration-key\n"), 0o400); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOOGLE_GEMINI_BASE_URL", srv.URL)
	t.Setenv("GOOGLE_GENAI_API_VERSION", "")

	cfg := repoconfig.Config{
		Name:               "demo",
		CloneURL:           remote,
		BaseBranch:         "main",
		CodeRabbitOff:      true,
		BlockingSeverities: []string{"critical", "major"},
		Checks: []repoconfig.Check{
			{Name: "must-contain-fixed", Command: []string{"grep", "-q", "fixed", "site.txt"}},
		},
	}.WithDefaults()
	tk := task.Task{
		ID:         "adk-e2e-1",
		Kind:       task.KindNew,
		Repo:       "demo",
		BaseRef:    "main",
		RepoConfig: cfg,
		Ticket:     task.Ticket{Source: task.SourceManual, Key: "ADK-1", Title: "Update site.txt", Body: "Change hello to fixed."},
	}
	tk.ApplyDefaults()

	factory := adk.NewFactory(adk.Config{
		Models: models.Config{
			Provider:   models.ProviderGemini,
			APIKeyFile: keyFile,
		},
		MaxSteps: 2,
	})
	ag, err := factory(agentrt.AgentSpec{
		Task:   tk,
		Config: cfg,
		Layout: ly,
		Slot:   1,
		Slots:  3,
	})
	if err != nil {
		t.Fatalf("adk.NewFactory() error = %v", err)
	}
	if closer, ok := ag.(io.Closer); ok {
		defer closer.Close()
	}

	deps := run.DefaultDeps(ag, noopReviewer{})
	deps.Sleep = func(context.Context, time.Duration) error { return nil }

	res, err := run.Execute(context.Background(), tk, cfg, ly, deps)
	if err != nil {
		t.Fatalf("run.Execute() error = %v", err)
	}
	if res.Outcome != task.Unreviewed {
		t.Fatalf("Outcome = %s (%s), want unreviewed", res.Outcome, res.Reason)
	}
	if len(res.Rounds) != 2 {
		t.Fatalf("Rounds = %d, want 2 (%+v)", len(res.Rounds), res.Rounds)
	}
	if res.Model == nil || res.Model.ID != adk.DefaultModel {
		t.Fatalf("Model = %+v, want %s", res.Model, adk.DefaultModel)
	}
	if res.TotalTokens != 890 {
		t.Fatalf("TotalTokens = %d, want 890 (delta sum across continuations and rounds)", res.TotalTokens)
	}
	patchBytes, err := os.ReadFile(filepath.Join(ly.For(tk.ID).Out, res.Patch))
	if err != nil {
		t.Fatalf("read change.patch: %v", err)
	}
	if !strings.Contains(string(patchBytes), "+fixed") {
		t.Fatalf("change.patch missing +fixed:\n%s", patchBytes)
	}
	mu.Lock()
	gotCalls := callNum
	mu.Unlock()
	if gotCalls != len(responses) {
		t.Fatalf("LLM server calls = %d, want %d", gotCalls, len(responses))
	}
}
