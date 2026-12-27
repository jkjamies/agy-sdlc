package flow

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/publisher/publish"
)

func TestDiscoverPRTemplatesAtBaseAndDiffStat(t *testing.T) {
	t.Parallel()
	if got := discoverPRTemplatesAtBase(t.Context(), "", "abc"); got != nil {
		t.Fatalf("empty dir = %v", got)
	}
	if got := discoverPRTemplatesAtBase(t.Context(), t.TempDir(), "abc"); got != nil {
		t.Fatalf("non-repo dir = %v", got)
	}
	if got := collectDiffStat(t.Context(), "", "abc"); got != "" {
		t.Fatalf("empty dir stat = %q", got)
	}
	if got := collectDiffStat(t.Context(), t.TempDir(), "-bad"); got != "" {
		t.Fatalf("dash rev stat = %q", got)
	}
	if got := collectDiffStat(t.Context(), t.TempDir(), "abc"); got != "" {
		t.Fatalf("non-repo stat = %q", got)
	}

	dir := t.TempDir()
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, string(out))
		}
		return strings.TrimSpace(string(out))
	}
	run("init", "-b", "main")
	run("config", "user.email", "test@example.com")
	run("config", "user.name", "Test")
	tplDir := filepath.Join(dir, ".github", "PULL_REQUEST_TEMPLATE")
	if err := os.MkdirAll(tplDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tplDir, "bug_fix.md"), []byte("# Bug Fix\n- [ ] Checked\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Secret-bearing and binary/invalid-UTF8 templates must be ignored.
	if err := os.WriteFile(filepath.Join(tplDir, "secret.md"), []byte("ghp_"+strings.Repeat("A", 36)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tplDir, "badutf8.md"), []byte{0xff, 0xfe}, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "app.go"), []byte("package main\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run("add", ".")
	run("commit", "-m", "base")
	baseSHA := run("rev-parse", "HEAD")

	// Tamper with working tree after baseSHA — discovery must NOT see it!
	if err := os.WriteFile(filepath.Join(tplDir, "bug_fix.md"), []byte("TAMPERED"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "app.go"), []byte("package main\n// changed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run("add", "app.go")
	run("commit", "-m", "feature")

	tpls := discoverPRTemplatesAtBase(t.Context(), dir, baseSHA)
	if len(tpls) != 1 || tpls[0].Name != "bug_fix.md" || strings.Contains(tpls[0].Content, "TAMPERED") {
		t.Fatalf("discoverPRTemplatesAtBase = %+v", tpls)
	}
	stat := collectDiffStat(t.Context(), dir, baseSHA)
	if !strings.Contains(stat, "app.go") {
		t.Fatalf("collectDiffStat = %q", stat)
	}
}

func TestBuildPRAuthorPromptAndDefaultPRAuthor(t *testing.T) {
	t.Parallel()
	manyFiles := make([]string, 45)
	for i := range manyFiles {
		manyFiles[i] = fmt.Sprintf("pkg/f%02d.go", i)
	}
	req := publish.AuthorRequest{
		TicketKey:    "BUG-1",
		TicketSource: "jira",
		TicketTitle:  "Fix crash",
		TriageKind:   "bugfix",
		AgentSummary: "Guarded nil pointer with ghp_" + strings.Repeat("Z", 36),
		FilesChanged: manyFiles,
		DiffStat:     "internal/app.go | 3 ++-",
		Template:     &publish.PRTemplate{Path: ".github/PULL_REQUEST_TEMPLATE/bug_fix.md", Name: "bug_fix.md", Content: "# Bug Fix\n- [ ] QA"},
	}
	prompt := buildPRAuthorPrompt(req)
	if strings.Contains(prompt, strings.Repeat("Z", 36)) {
		t.Fatal("buildPRAuthorPrompt leaked secret token")
	}
	if !strings.Contains(prompt, "PR-CONTEXT-") || !strings.Contains(prompt, "PR-TEMPLATE-") || !strings.Contains(prompt, "template_body") || !strings.Contains(prompt, "...(5 more)") {
		t.Fatalf("unexpected PR author prompt:\n%s", prompt)
	}
	// Template path must appear strictly inside the PR-TEMPLATE fence.
	tplIdx := strings.Index(prompt, "<<<PR-TEMPLATE-")
	pathIdx := strings.Index(prompt, "Template path: .github/PULL_REQUEST_TEMPLATE/bug_fix.md")
	if tplIdx < 0 || pathIdx <= tplIdx {
		t.Fatalf("template path not fenced inside PR-TEMPLATE:\n%s", prompt)
	}

	// Empty binary defaults to "agy"; prompt without template omits template instructions.
	if DefaultPRAuthor(" ") == nil {
		t.Fatal("DefaultPRAuthor(blank) returned nil")
	}
	noTplPrompt := buildPRAuthorPrompt(publish.AuthorRequest{TicketKey: "K-1", TicketSource: "github", TicketTitle: "Doc"})
	if !strings.Contains(noTplPrompt, "Omit \"template_body\"") {
		t.Fatalf("no-template prompt missing omit guidance:\n%s", noTplPrompt)
	}

	// Fake agy script emitting a valid structured JSON event stream and asserting tool denials.
	dir := t.TempDir()
	bin := filepath.Join(dir, "fake-agy")
	script := `#!/bin/sh
echo "$*" | grep -q '"deny":\["\*","bash(\*)","command(\*)","read_file(\*)","write_file(\*)","mcp(\*)","execute_url(\*)","read_url(\*)","download_url(\*)"\]' || exit 3
printf '{"event":"result","result":{"status":"SUCCESS","structured_output":{"title":"fix: guard nil pointer","summary":"Added nil guard.","template_body":"# Bug Fix\\n- [x] QA"}}}\n'
`
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	got, err := DefaultPRAuthor(bin)(t.Context(), req)
	if err != nil {
		t.Fatalf("DefaultPRAuthor = %v", err)
	}
	if got.Title != "fix: guard nil pointer" || !strings.Contains(got.TemplateBody, "- [ ] QA") || strings.Contains(got.TemplateBody, "- [x]") {
		t.Fatalf("unexpected DefaultPRAuthor output: %+v", got)
	}

	// Credential-bearing output returns an error so callers fail open cleanly.
	secBin := filepath.Join(dir, "sec-agy")
	secTok := "ghp_" + strings.Repeat("S", 36)
	secScript := fmt.Sprintf("#!/bin/sh\nprintf '{\"event\":\"result\",\"result\":{\"status\":\"SUCCESS\",\"structured_output\":{\"title\":\"fix %s\",\"summary\":\"ok\"}}}\\n'\n", secTok)
	if err := os.WriteFile(secBin, []byte(secScript), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := DefaultPRAuthor(secBin)(t.Context(), req); err == nil {
		t.Fatal("DefaultPRAuthor(secret output) succeeded, want error")
	}

	// Missing structured output returns an error.
	noOutBin := filepath.Join(dir, "no-out-agy")
	if err := os.WriteFile(noOutBin, []byte("#!/bin/sh\nprintf '{\"event\":\"result\",\"result\":{\"status\":\"SUCCESS\"}}\\n'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := DefaultPRAuthor(noOutBin)(t.Context(), req); err == nil {
		t.Fatal("DefaultPRAuthor(no structured output) succeeded, want error")
	}

	// Non-zero exit returns an error.
	failBin := filepath.Join(dir, "fail-agy")
	if err := os.WriteFile(failBin, []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := DefaultPRAuthor(failBin)(t.Context(), req); err == nil {
		t.Fatal("DefaultPRAuthor(exit 1) succeeded, want error")
	}
}

func TestApplyPRAuthoring(t *testing.T) {
	t.Parallel()
	baseTask := task.Task{
		Kind:       task.KindNew,
		TriageKind: "bugfix",
		Ticket:     task.Ticket{Source: "jira", Key: "BUG-9", Title: "Fix panic"},
	}
	res := task.Result{Outcome: task.ReadyForPR, AgentSummary: "Guarded nil."}
	tpls := []publish.PRTemplate{{Path: ".github/PULL_REQUEST_TEMPLATE/bug_fix.md", Name: "bug_fix.md", Content: "# Bug\n- [ ] Test"}}

	// Disabled or missing callback returns false without mutating txt.
	txt := newPRText{title: "orig", body: "orig-body", readyBody: "orig-ready"}
	rOff := &publishRun{t: baseTask, cfg: repoconfig.Config{PRAuthor: "off"}}
	if rOff.applyPRAuthoring(t.Context(), res, &txt, false, []string{"a.go"}, tpls, "a.go | 1 +") {
		t.Fatal("applyPRAuthoring(off) returned true")
	}

	// Callback error fails open.
	rErr := &publishRun{
		t: baseTask,
		dirs: Dirs{PRAuthor: func(context.Context, publish.AuthorRequest) (publish.AuthoredPR, error) {
			return publish.AuthoredPR{}, errors.New("boom")
		}},
	}
	if rErr.applyPRAuthoring(t.Context(), res, &txt, false, []string{"a.go"}, tpls, "a.go | 1 +") || txt.title != "orig" {
		t.Fatalf("applyPRAuthoring(err) did not fail open: %+v", txt)
	}

	// Secret in authored title/body fails CheckOutgoing and fails open.
	tok := "ghp_" + strings.Repeat("Q", 36)
	rSec := &publishRun{
		t: baseTask,
		dirs: Dirs{PRAuthor: func(context.Context, publish.AuthorRequest) (publish.AuthoredPR, error) {
			return publish.AuthoredPR{Title: "fix " + tok, Summary: "ok"}, nil
		}},
	}
	if rSec.applyPRAuthoring(t.Context(), res, &txt, false, []string{"a.go"}, tpls, "a.go | 1 +") || txt.title != "orig" {
		t.Fatalf("applyPRAuthoring(secret) did not fail open: %+v", txt)
	}

	// Valid authored PR updates title, body, readyBody, and authored.
	var sawTpl bool
	rOK := &publishRun{
		t: baseTask,
		dirs: Dirs{PRAuthor: func(_ context.Context, req publish.AuthorRequest) (publish.AuthoredPR, error) {
			sawTpl = req.Template != nil && req.Template.Name == "bug_fix.md"
			return publish.AuthoredPR{Title: "fix: guard nil panic", Summary: "Guarded nil.", TemplateBody: "# Bug\n- [x] Test"}, nil
		}},
	}
	if !rOK.applyPRAuthoring(t.Context(), res, &txt, false, []string{"a.go"}, tpls, "a.go | 1 +") {
		t.Fatal("applyPRAuthoring(ok) returned false")
	}
	if !sawTpl || txt.authored == nil || !strings.Contains(txt.title, "BUG-9") || !strings.Contains(txt.body, "- [ ] Test") {
		t.Fatalf("unexpected applyPRAuthoring result: sawTpl=%v txt=%+v", sawTpl, txt)
	}
}
