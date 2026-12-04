package adk

import (
	"bytes"
	"context"
	"errors"
	"iter"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/agent/models"
	"github.com/jkjamies/agy-sdlc/internal/platform/agentrt"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"google.golang.org/adk/v2/model"
	"google.golang.org/adk/v2/session"
	"google.golang.org/genai"
)

type scriptedStep struct {
	resp  *model.LLMResponse
	err   error
	delay time.Duration
}

type scriptedLLM struct {
	mu       sync.Mutex
	name     string
	steps    []scriptedStep
	requests []*model.LLMRequest
	calls    int
}

func (s *scriptedLLM) Name() string {
	if s.name != "" {
		return s.name
	}
	return DefaultModel
}

func (s *scriptedLLM) GenerateContent(ctx context.Context, req *model.LLMRequest, _ bool) iter.Seq2[*model.LLMResponse, error] {
	s.mu.Lock()
	idx := s.calls
	s.calls++
	s.requests = append(s.requests, req)
	var step scriptedStep
	if idx < len(s.steps) {
		step = s.steps[idx]
	}
	s.mu.Unlock()
	return func(yield func(*model.LLMResponse, error) bool) {
		if step.delay > 0 {
			tm := time.NewTimer(step.delay)
			defer tm.Stop()
			select {
			case <-ctx.Done():
				yield(nil, ctx.Err())
				return
			case <-tm.C:
			}
		}
		if step.err != nil {
			yield(nil, step.err)
			return
		}
		if step.resp == nil {
			yield(&model.LLMResponse{
				Content:      genai.NewContentFromText("done without submit_report", genai.RoleModel),
				TurnComplete: true,
				UsageMetadata: &genai.GenerateContentResponseUsageMetadata{
					PromptTokenCount:     10,
					CandidatesTokenCount: 5,
					TotalTokenCount:      15,
				},
			}, nil)
			return
		}
		yield(step.resp, nil)
	}
}

func callStep(name string, args map[string]any, promptTok, candTok, thinkTok, cacheTok int32) scriptedStep {
	return scriptedStep{
		resp: &model.LLMResponse{
			Content: &genai.Content{
				Role: genai.RoleModel,
				Parts: []*genai.Part{
					{FunctionCall: &genai.FunctionCall{ID: "fc-" + name, Name: name, Args: args}},
				},
			},
			TurnComplete: true,
			UsageMetadata: &genai.GenerateContentResponseUsageMetadata{
				PromptTokenCount:        promptTok,
				CandidatesTokenCount:    candTok,
				ThoughtsTokenCount:      thinkTok,
				CachedContentTokenCount: cacheTok,
				TotalTokenCount:         promptTok + candTok + thinkTok,
			},
		},
	}
}

func TestOsRootToolsCRUDAndReadOnlyToolsExport(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "hello.txt"), []byte("line1\nline2\nline3\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sub", "code.go"), []byte("package sub\nfunc Greet() string { return \"hello\" }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "bin.dat"), []byte{0, 1, 2, 3}, 0o644); err != nil {
		t.Fatal(err)
	}

	roTools, roCleanup, err := ReadOnlyTools(ToolOptions{Checkout: dir})
	if err != nil {
		t.Fatalf("ReadOnlyTools() error = %v", err)
	}
	defer roCleanup()
	if len(roTools) != 3 {
		t.Fatalf("ReadOnlyTools() count = %d, want 3", len(roTools))
	}

	j, err := newJail(ToolOptions{Checkout: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer j.close()

	// read_file with line range and checkout-absolute path.
	rf, err := j.readFile(readFileArgs{Path: "hello.txt", StartLine: 2, EndLine: 3})
	if err != nil || rf.StartLine != 2 || rf.EndLine != 3 || rf.TotalLines != 3 || !strings.Contains(rf.Content, "2: line2\n3: line3\n") {
		t.Fatalf("readFile(range) = %+v, %v", rf, err)
	}
	rfAbs, err := j.readFile(readFileArgs{Path: filepath.Join(dir, "hello.txt")})
	if err != nil || rfAbs.TotalLines != 3 {
		t.Fatalf("readFile(checkout abs) = %+v, %v", rfAbs, err)
	}
	if _, err := j.readFile(readFileArgs{Path: "bin.dat"}); err == nil || !strings.Contains(err.Error(), "binary") {
		t.Fatalf("readFile(binary) = %v, want binary error", err)
	}
	if _, err := j.readFile(readFileArgs{Path: "hello.txt", StartLine: 5, EndLine: 2}); err == nil {
		t.Fatal("readFile(end < start) succeeded, want error")
	}

	// list_dir skips .git and respects MaxEntries.
	if err := os.MkdirAll(filepath.Join(dir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	ld, err := j.listDir(listDirArgs{})
	if err != nil {
		t.Fatalf("listDir() error = %v", err)
	}
	for _, e := range ld.Entries {
		if e.Name == ".git" {
			t.Fatal("listDir exposed .git directory")
		}
	}
	if ldCap, err := j.listDir(listDirArgs{MaxEntries: 1}); err != nil || !ldCap.Truncated || len(ldCap.Entries) != 1 {
		t.Fatalf("listDir(max=1) = %+v, %v", ldCap, err)
	}

	// grep_search literal, case-insensitive, regex, single file.
	gs, err := j.grepSearch(grepSearchArgs{Query: "Greet"})
	if err != nil || len(gs.Matches) != 1 || gs.Matches[0].Path != "sub/code.go" || gs.Matches[0].Line != 2 {
		t.Fatalf("grepSearch(literal) = %+v, %v", gs, err)
	}
	gsCI, err := j.grepSearch(grepSearchArgs{Query: "greet", IgnoreCase: true, Path: "sub/code.go"})
	if err != nil || len(gsCI.Matches) != 1 {
		t.Fatalf("grepSearch(ci file) = %+v, %v", gsCI, err)
	}
	gsRe, err := j.grepSearch(grepSearchArgs{Query: `line[13]`, Regex: true, MaxResults: 1})
	if err != nil || len(gsRe.Matches) != 1 || !gsRe.Truncated {
		t.Fatalf("grepSearch(regex max=1) = %+v, %v", gsRe, err)
	}
	if _, err := j.grepSearch(grepSearchArgs{Query: "[invalid", Regex: true}); err == nil {
		t.Fatal("grepSearch(invalid regex) succeeded, want error")
	}

	// edit_file diagnostics and replacements.
	if _, err := j.editFile(editFileArgs{Path: "hello.txt", OldText: "missing", NewText: "x"}); err == nil {
		t.Fatal("editFile(missing) succeeded")
	}
	if _, err := j.editFile(editFileArgs{Path: "sub/code.go", OldText: "func  Greet()  string", NewText: "x"}); err == nil || !strings.Contains(err.Error(), "whitespace") {
		t.Fatalf("editFile(whitespace mismatch) = %v, want whitespace hint", err)
	}
	if _, err := j.editFile(editFileArgs{Path: "hello.txt", OldText: "line", NewText: "row"}); err == nil || !strings.Contains(err.Error(), "matched 3 times") {
		t.Fatalf("editFile(ambiguous) = %v, want ambiguity diagnostic", err)
	}
	er, err := j.editFile(editFileArgs{Path: "hello.txt", OldText: "line2", NewText: "LINE2"})
	if err != nil || er.Replacements != 1 {
		t.Fatalf("editFile(unique) = %+v, %v", er, err)
	}
	erAll, err := j.editFile(editFileArgs{Path: "hello.txt", OldText: "line", NewText: "row", ReplaceAll: true})
	if err != nil || erAll.Replacements != 2 {
		t.Fatalf("editFile(replace_all) = %+v, %v", erAll, err)
	}

	// write_file creates nested parents, move_file relocates, delete_file removes.
	wr, err := j.writeFile(writeFileArgs{Path: "a/b/new.txt", Content: "created\n"})
	if err != nil || wr.Bytes != 8 {
		t.Fatalf("writeFile() = %+v, %v", wr, err)
	}
	mr, err := j.moveFile(moveFileArgs{Src: "a/b/new.txt", Dst: "c/d/moved.txt"})
	if err != nil || mr.Dst != "c/d/moved.txt" {
		t.Fatalf("moveFile() = %+v, %v", mr, err)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "c", "d", "moved.txt")); err != nil || string(b) != "created\n" {
		t.Fatalf("moved file = %q, %v", b, err)
	}
	if _, err := j.deleteFile(deleteFileArgs{Path: "c"}); err != nil {
		t.Fatalf("deleteFile(dir) error = %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "c")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("deleted dir still exists: %v", err)
	}
}

func TestOsRootSecurityBoundaries(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	checkout := filepath.Join(root, "work", "slot-1", "t1")
	stateDir := filepath.Join(root, "state")
	outside := filepath.Join(root, "outside")
	stagedRO := filepath.Join(root, "staged-logs")
	for _, d := range []string{checkout, stateDir, outside, stagedRO, filepath.Join(checkout, ".git"), filepath.Join(checkout, "sub", ".GIT")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("top-secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(checkout, ".git", "HEAD"), []byte("ref: refs/heads/main\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stagedRO, "check.log"), []byte("failing test output\n"), 0o400); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "secret.txt"), filepath.Join(checkout, "escape.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(checkout, ".git", "HEAD"), filepath.Join(checkout, "git-link.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(checkout, "out-dir")); err != nil {
		t.Fatal(err)
	}
	fifo := filepath.Join(checkout, "hang.fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}

	// ReadOnlyDirs overlapping StateRoot or WorkRoot must be refused.
	if _, err := newJail(ToolOptions{Checkout: checkout, StateRoot: stateDir, WorkRoot: filepath.Join(root, "work"), ReadOnlyDirs: []string{stateDir}}); err == nil {
		t.Fatal("newJail accepted ReadOnlyDir overlapping StateRoot")
	}
	if _, err := newJail(ToolOptions{Checkout: checkout, StateRoot: stateDir, WorkRoot: filepath.Join(root, "work"), ReadOnlyDirs: []string{filepath.Join(root, "work", "slot-2")}}); err == nil {
		t.Fatal("newJail accepted ReadOnlyDir overlapping WorkRoot")
	}

	j, err := newJail(ToolOptions{
		Checkout:     checkout,
		StateRoot:    stateDir,
		WorkRoot:     filepath.Join(root, "work"),
		ReadOnlyDirs: []string{stagedRO},
	})
	if err != nil {
		t.Fatalf("newJail() error = %v", err)
	}
	defer j.close()

	// Staged ReadOnlyDir can be read via read_file, but write/edit/delete/move are denied.
	roPath := filepath.Join(stagedRO, "check.log")
	if rf, err := j.readFile(readFileArgs{Path: roPath}); err != nil || !strings.Contains(rf.Content, "failing test output") {
		t.Fatalf("readFile(staged RO) = %+v, %v", rf, err)
	}
	if _, err := j.writeFile(writeFileArgs{Path: roPath, Content: "tamper"}); err == nil {
		t.Fatal("writeFile allowed writing to staged ReadOnlyDir")
	}
	if _, err := j.editFile(editFileArgs{Path: roPath, OldText: "failing", NewText: "ok"}); err == nil {
		t.Fatal("editFile allowed editing staged ReadOnlyDir")
	}
	if _, err := j.deleteFile(deleteFileArgs{Path: roPath}); err == nil {
		t.Fatal("deleteFile allowed deleting staged ReadOnlyDir")
	}

	// Traversal, .git case variants, escaping symlinks, .git symlinks, and FIFOs are all rejected.
	badReads := []string{
		"../outside/secret.txt",
		filepath.Join(outside, "secret.txt"),
		filepath.Join(stagedRO, "..", "outside", "secret.txt"),
		".git/HEAD",
		".GIT/HEAD",
		".Git./HEAD",
		"sub/.GIT/config",
		"escape.txt",
		"git-link.txt",
		"out-dir/secret.txt",
		"hang.fifo",
	}
	for _, p := range badReads {
		if res, err := j.readFile(readFileArgs{Path: p}); err == nil {
			t.Errorf("readFile(%q) succeeded with %+v, want error", p, res)
		}
	}

	badWrites := []string{
		"../escape.txt",
		".git/config",
		".GIT/hooks/pre-commit",
		"escape.txt",
		"out-dir/new.txt",
		"hang.fifo",
	}
	for _, p := range badWrites {
		if _, err := j.writeFile(writeFileArgs{Path: p, Content: "x"}); err == nil {
			t.Errorf("writeFile(%q) succeeded, want error", p)
		}
	}

	// delete_file refuses root itself, .git, and symlink parents.
	for _, p := range []string{"", ".", ".git", ".GIT", "out-dir/secret.txt"} {
		if _, err := j.deleteFile(deleteFileArgs{Path: p}); err == nil {
			t.Errorf("deleteFile(%q) succeeded, want error", p)
		}
	}
	if _, err := j.moveFile(moveFileArgs{Src: "out-dir/secret.txt", Dst: "stolen.txt"}); err == nil {
		t.Fatal("moveFile allowed symlink parent src")
	}
}

func TestRunCheckAllowlistCleanEnvSandboxAndSecretScrub(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("SUPER_SECRET_TOKEN", "must-not-reach-child")
	synToken := "gh" + "p_" + strings.Repeat("a1B2", 9)

	// Without agent_may_run checks, run_check is not registered.
	noCheckTools, cleanup1, err := CodingTools(ToolOptions{
		Checkout: dir,
		Checks:   []repoconfig.Check{{Name: "build", Command: []string{"true"}, AgentMayRun: false}},
	}, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup1()
	for _, tl := range noCheckTools {
		if tl.Name() == "run_check" {
			t.Fatal("run_check was registered without any agent_may_run check")
		}
	}

	// With agent_may_run checks, run_check is registered and enforces exact argv.
	var sandboxCalled bool
	j, err := newJail(ToolOptions{
		Checkout: dir,
		Checks: []repoconfig.Check{
			{Name: "envcheck", Command: []string{"printenv"}, AgentMayRun: true},
			{Name: "leak", Command: []string{"printf", synToken}, AgentMayRun: true},
			{Name: "fail", Command: []string{"false"}, AgentMayRun: true},
		},
		Env: []string{"REPO_FLAG=ok"},
		CheckSandbox: func(argv []string) ([]string, error) {
			sandboxCalled = true
			return argv, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer j.close()

	if _, err := j.runCheck(context.Background(), runCheckArgs{Command: []string{"printenv", "PATH"}}); err == nil {
		t.Fatal("runCheck allowed non-exact argv")
	}
	res, err := j.runCheck(context.Background(), runCheckArgs{Command: []string{"printenv"}})
	if err != nil || !res.Passed || res.ExitCode != 0 || !sandboxCalled {
		t.Fatalf("runCheck(printenv) = %+v, %v (sandbox=%v)", res, err, sandboxCalled)
	}
	if strings.Contains(res.Output, "must-not-reach-child") || !strings.Contains(res.Output, "REPO_FLAG=ok") {
		t.Fatalf("runCheck env scrubbing failed: %q", res.Output)
	}
	leakRes, err := j.runCheck(context.Background(), runCheckArgs{Command: []string{"printf", synToken}})
	if err != nil || strings.Contains(leakRes.Output, synToken) || !strings.Contains(leakRes.Output, "GitHub token") {
		t.Fatalf("runCheck failed to scrub credential output: %+v, %v", leakRes, err)
	}
	failRes, err := j.runCheck(context.Background(), runCheckArgs{Command: []string{"false"}})
	if err != nil || failRes.Passed || failRes.ExitCode == 0 {
		t.Fatalf("runCheck(false) = %+v, %v", failRes, err)
	}
}

func TestSubmitReportSchemaRejectionRetryAndSkipSummarization(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	llm := &scriptedLLM{
		steps: []scriptedStep{
			// 1. Invalid submit_report (missing threads on resolve schema) -> rejected, loop continues.
			callStep("submit_report", map[string]any{
				"outcome":       "done",
				"summary":       "fixed thread",
				"files_changed": []any{"main.go"},
				"checks_run":    []any{},
			}, 100, 20, 5, 40),
			// 2. Valid submit_report -> SkipSummarization ends turn immediately (no step 3 LLM call!).
			callStep("submit_report", map[string]any{
				"outcome":       "done",
				"summary":       "fixed thread",
				"files_changed": []any{"main.go"},
				"checks_run":    []any{},
				"threads":       []any{map[string]any{"id": "T1", "verdict": "fixed", "note": "updated main.go"}},
			}, 150, 30, 10, 80),
			// 3. Should never be reached because SkipSummarization=true ended the turn.
			{err: errors.New("unexpected summarization LLM call after submit_report")},
		},
	}
	var stepBuf bytes.Buffer
	var progress []agentrt.TurnProgress
	r := &Runner{
		ModelName:     DefaultModel,
		LLM:           llm,
		MaxSteps:      10,
		ResolveSchema: true,
		Sessions:      session.InMemoryService(),
	}
	run, err := r.RunTurn(context.Background(), dir, "fix T1", "", agentrt.TurnOpts{
		Steps: &stepBuf,
		OnProgress: func(tp agentrt.TurnProgress) {
			progress = append(progress, tp)
		},
	})
	if err != nil {
		t.Fatalf("RunTurn() error = %v", err)
	}
	if prob := run.Problem(); prob != "" {
		t.Fatalf("Run.Problem() = %q, want empty (run=%+v)", prob, run)
	}
	if llm.calls != 2 {
		t.Fatalf("LLM calls = %d, want 2 (retry after schema error + immediate stop on SkipSummarization)", llm.calls)
	}
	if run.Runtime != "adk" || !run.UsageIsTurnDelta || run.ContextTokens != 150 || run.Envelope.Usage == nil {
		t.Fatalf("run metadata = %+v", run)
	}
	if u := run.Envelope.Usage; u.InputTokens != 250 || u.OutputTokens != 65 || u.ThinkingTokens != 15 || u.CacheReadTokens != 120 || u.TotalTokens != 315 {
		t.Fatalf("Usage = %+v", u)
	}
	if len(run.Report.Threads) != 1 || run.Report.Threads[0].ID != "T1" || run.Report.Threads[0].Verdict != "fixed" {
		t.Fatalf("Report = %+v", run.Report)
	}
	if len(progress) == 0 || !progress[0].TurnDelta {
		t.Fatalf("OnProgress = %+v, want TurnDelta=true", progress)
	}
	if !strings.Contains(stepBuf.String(), "submit_report") {
		t.Fatalf("step breadcrumbs missing submit_report:\n%s", stepBuf.String())
	}
}

func TestRunnerIncompleteOnMaxStepsAndTransient429AndSessionEviction(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	svc := session.InMemoryService()
	llm := &scriptedLLM{
		steps: []scriptedStep{
			// Turn 1: hits MaxSteps=1 with read_file before submit_report -> Incomplete=true.
			callStep("read_file", map[string]any{"path": "a.txt"}, 50, 10, 0, 0),
			// Turn 2 (resumed on same convID): transient 429 error -> Incomplete=true.
			{err: genai.APIError{Code: 429, Message: "rate limit exceeded", Status: "RESOURCE_EXHAUSTED"}},
			// Turn 3 (resumed on same convID): succeeds with submit_report.
			callStep("submit_report", map[string]any{
				"outcome":       "done",
				"summary":       "recovered",
				"files_changed": []any{},
				"checks_run":    []any{},
			}, 80, 20, 0, 0),
			// Turn 4 (fresh conversationID==""): evicts previous session.
			callStep("submit_report", map[string]any{
				"outcome":       "done",
				"summary":       "fresh",
				"files_changed": []any{},
				"checks_run":    []any{},
			}, 40, 10, 0, 0),
		},
	}
	r := &Runner{
		ModelName: DefaultModel,
		LLM:       llm,
		MaxSteps:  1,
		Sessions:  svc,
	}

	// Turn 1 hits max steps.
	r1, err := r.RunTurn(context.Background(), dir, "step 1", "", agentrt.TurnOpts{})
	if err != nil {
		t.Fatalf("turn 1 error = %v", err)
	}
	if !r1.Incomplete || r1.Envelope.ConversationID == "" || !strings.Contains(r1.Problem(), "adk turn incomplete") {
		t.Fatalf("turn 1 = %+v, problem=%q", r1, r1.Problem())
	}
	conv1 := r1.Envelope.ConversationID

	// Turn 2 hits transient 429 on same conversation.
	r.MaxSteps = 5
	r2, err := r.RunTurn(context.Background(), dir, "continue", conv1, agentrt.TurnOpts{})
	if err != nil {
		t.Fatalf("turn 2 error = %v", err)
	}
	if !r2.Incomplete || r2.Envelope.ConversationID != conv1 {
		t.Fatalf("turn 2 = %+v, want Incomplete on %s", r2, conv1)
	}

	// Turn 3 resumes and succeeds.
	r3, err := r.RunTurn(context.Background(), dir, "continue again", conv1, agentrt.TurnOpts{})
	if err != nil || r3.Problem() != "" || r3.Envelope.ConversationID != conv1 {
		t.Fatalf("turn 3 = %+v, err=%v, problem=%q", r3, err, r3.Problem())
	}

	// Verify session exists before reset.
	listResp, err := svc.List(context.Background(), &session.ListRequest{AppName: appName, UserID: userID})
	if err != nil || len(listResp.Sessions) != 1 {
		t.Fatalf("sessions before reset = %d, %v; want 1", len(listResp.Sessions), err)
	}

	// Turn 4 with empty conversationID evicts conv1 and creates conv2.
	r4, err := r.RunTurn(context.Background(), dir, "fresh task", "", agentrt.TurnOpts{})
	if err != nil || r4.Problem() != "" || r4.Envelope.ConversationID == conv1 {
		t.Fatalf("turn 4 = %+v, err=%v, problem=%q", r4, err, r4.Problem())
	}
	listResp, err = svc.List(context.Background(), &session.ListRequest{AppName: appName, UserID: userID})
	if err != nil || len(listResp.Sessions) != 1 || listResp.Sessions[0].ID() != r4.Envelope.ConversationID {
		t.Fatalf("sessions after reset = %v, %v; want only %s", listResp.Sessions, err, r4.Envelope.ConversationID)
	}

	// Close evicts remaining sessions.
	if err := r.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	listResp, err = svc.List(context.Background(), &session.ListRequest{AppName: appName, UserID: userID})
	if err != nil || len(listResp.Sessions) != 0 {
		t.Fatalf("sessions after Close = %d, %v; want 0", len(listResp.Sessions), err)
	}
}

func TestRunnerPermanentErrorTimeoutAndFactory(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()

	// Permanent 401/404 API errors set Status=ERROR, Incomplete=false, and NonRetryable=true.
	permLLM := &scriptedLLM{steps: []scriptedStep{{err: genai.APIError{Code: 401, Message: "unauthorized"}}}}
	rPerm := &Runner{ModelName: DefaultModel, LLM: permLLM, MaxSteps: 5}
	resPerm, err := rPerm.RunTurn(context.Background(), dir, "hi", "", agentrt.TurnOpts{})
	if err != nil || resPerm.Incomplete || !resPerm.NonRetryable || resPerm.Envelope.Status != "ERROR" || !strings.Contains(resPerm.Problem(), "adk status") {
		t.Fatalf("permanent error run = %+v, err=%v, problem=%q", resPerm, err, resPerm.Problem())
	}

	// Temporary DNS failures and HTTP 408 timeouts classify as Incomplete (retryable), never NonRetryable.
	dnsLLM := &scriptedLLM{steps: []scriptedStep{{err: &net.DNSError{Err: "temporary failure in name resolution", Name: "aiplatform.googleapis.com", IsTemporary: true}}}}
	rDNS := &Runner{ModelName: DefaultModel, LLM: dnsLLM, MaxSteps: 5}
	resDNS, err := rDNS.RunTurn(context.Background(), dir, "hi", "", agentrt.TurnOpts{})
	if err != nil || !resDNS.Incomplete || resDNS.NonRetryable || resDNS.Envelope.Status != "INCOMPLETE" {
		t.Fatalf("DNS error run = %+v, err=%v; want Incomplete and retryable", resDNS, err)
	}
	timeout408LLM := &scriptedLLM{steps: []scriptedStep{{err: &genai.APIError{Code: 408, Message: "request timeout"}}}}
	r408 := &Runner{ModelName: DefaultModel, LLM: timeout408LLM, MaxSteps: 5}
	res408, err := r408.RunTurn(context.Background(), dir, "hi", "", agentrt.TurnOpts{})
	if err != nil || !res408.Incomplete || res408.NonRetryable || res408.Envelope.Status != "INCOMPLETE" {
		t.Fatalf("408 error run = %+v, err=%v; want Incomplete and retryable", res408, err)
	}

	// Unrecognized non-API errors return Status=ERROR without marking NonRetryable.
	unknownLLM := &scriptedLLM{steps: []scriptedStep{{err: errors.New("unexpected stream framing error")}}}
	rUnknown := &Runner{ModelName: DefaultModel, LLM: unknownLLM, MaxSteps: 5}
	resUnknown, err := rUnknown.RunTurn(context.Background(), dir, "hi", "", agentrt.TurnOpts{})
	if err != nil || resUnknown.Incomplete || resUnknown.NonRetryable || resUnknown.Envelope.Status != "ERROR" {
		t.Fatalf("unknown error run = %+v, err=%v; want Status=ERROR with NonRetryable=false", resUnknown, err)
	}

	// MaxDuration timeout returns TimedOut > 0.
	slowLLM := &scriptedLLM{steps: []scriptedStep{{delay: 250 * time.Millisecond}}}
	rSlow := &Runner{ModelName: DefaultModel, LLM: slowLLM, MaxSteps: 5}
	resSlow, err := rSlow.RunTurn(context.Background(), dir, "hi", "", agentrt.TurnOpts{MaxDuration: 30 * time.Millisecond})
	if err != nil || resSlow.TimedOut != 30*time.Millisecond || !strings.Contains(resSlow.Problem(), "adk exceeded") {
		t.Fatalf("timeout run = %+v, err=%v, problem=%q", resSlow, err, resSlow.Problem())
	}

	// NewFactory configures defaults, PromptScope, and Resolve.
	root := t.TempDir()
	ly, err := layout.New(filepath.Join(root, "work"), filepath.Join(root, "state"))
	if err != nil {
		t.Fatal(err)
	}
	factory := NewFactory(Config{
		Models: models.Config{Provider: models.ProviderGemini},
		NewModel: func(_ context.Context, _ string) (model.LLM, error) {
			return &scriptedLLM{}, nil
		},
	})
	ag, err := factory(agentrt.AgentSpec{
		Task:   task.Task{ID: "T-1", Kind: task.KindNew},
		Config: repoconfig.Config{Checks: []repoconfig.Check{{Name: "test", Command: []string{"go", "test", "./..."}, AgentMayRun: true}}},
		Layout: ly,
		Slot:   1,
		Slots:  3,
	})
	if err != nil {
		t.Fatalf("NewFactory() error = %v", err)
	}
	resolved, err := ag.Resolve(context.Background(), dir)
	if err != nil || resolved.ID != DefaultModel {
		t.Fatalf("Resolve() = %+v, %v; want %s", resolved, err, DefaultModel)
	}
	sp, ok := ag.(agentrt.PromptScopeProvider)
	if !ok {
		t.Fatal("ADK Runner does not implement PromptScopeProvider")
	}
	scopeWith := sp.PromptScope(repoconfig.Config{Checks: []repoconfig.Check{{Name: "test", Command: []string{"go", "test", "./..."}, AgentMayRun: true}}})
	if !strings.Contains(scopeWith.CommandScope, "run_check") || !strings.Contains(scopeWith.ReportFooter, "submit_report") || strings.Contains(scopeWith.ToolRules, "call_mcp_tool") {
		t.Fatalf("PromptScope(with checks) = %+v", scopeWith)
	}
	scopeNone := sp.PromptScope(repoconfig.Config{})
	if !strings.Contains(scopeNone.CommandScope, "run_check is disabled") {
		t.Fatalf("PromptScope(no checks) = %+v", scopeNone)
	}
	if _, err := factory(agentrt.AgentSpec{Task: task.Task{Budget: task.Budget{Model: "-bad"}}, Layout: ly}); err == nil {
		t.Fatal("NewFactory accepted invalid model")
	}
	if _, err := NewFactory(Config{Models: models.Config{Provider: "bad"}})(agentrt.AgentSpec{Layout: ly}); err == nil {
		t.Fatal("NewFactory accepted invalid provider config")
	}
	if !slices.Equal(envFrom(map[string]string{"B": "2", "A": "1"}), []string{"A=1", "B=2"}) {
		t.Fatal("envFrom did not sort deterministically")
	}
}
