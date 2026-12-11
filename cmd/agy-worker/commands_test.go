package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/app"
	"github.com/jkjamies/agy-sdlc/internal/platform/githubauth"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/publisher/flow"
	"github.com/jkjamies/agy-sdlc/internal/publisher/publish"
)

// documented are the commands a runbook table names, between the line
// that starts it and the next blank line after its rows: the first word in
// backticks of each part of each row's first cell, as in "`login` /
// `logout`".
func documented(t *testing.T, startsAt string) map[string]bool {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "okf", "tooling", "operations.md"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(b)
	i := strings.Index(text, startsAt)
	if i < 0 {
		t.Fatalf("the runbook has no %q", startsAt)
	}
	names := map[string]bool{}
	rows := false
	for _, line := range strings.Split(text[i:], "\n")[1:] {
		if !strings.HasPrefix(line, "|") {
			if rows && strings.TrimSpace(line) == "" {
				break
			}
			continue
		}
		rows = true
		cell := strings.Split(line, " | ")[0]
		for _, m := range regexp.MustCompile("`([a-z][a-z-]*)").FindAllStringSubmatch(cell, -1) {
			names[m[1]] = true
		}
	}
	return names
}

func TestTheRunbookListsEveryCommandAndNoOther(t *testing.T) {
	names := documented(t, "**`agy-worker`.**")
	for name := range commands() {
		if !strings.HasPrefix(name, "-") && !names[name] {
			t.Errorf("%s is a command the runbook's Commands table doesn't list", name)
		}
	}
	for name := range names {
		if _, ok := commands()[name]; !ok {
			t.Errorf("the runbook's Commands table lists %s, which isn't a command", name)
		}
	}
	for name := range commands() {
		if !strings.HasPrefix(name, "-") && !strings.Contains(usage, name) {
			t.Errorf("the usage doesn't name %s", name)
		}
	}
}

func TestServeConcurrencyFlagValidationAndEmptyQueueRun(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	for _, bad := range [][]string{
		{"--concurrency", "0"},
		{"--concurrency", "-1"},
		{"--concurrency", "9"},
	} {
		if code, err := serveCmd(bad); code == 0 || err == nil || !strings.Contains(err.Error(), "--concurrency") {
			t.Errorf("serveCmd(%v) = %d, %v", bad, code, err)
		}
	}
	args := []string{
		"--work", filepath.Join(root, "work"),
		"--state", filepath.Join(root, "state"),
		"--queue", filepath.Join(root, "queue"),
		"--once",
		"--concurrency", "4",
	}
	if code, err := serveCmd(args); code != 0 || err != nil {
		t.Fatalf("serveCmd(--once --concurrency 4) = %d, %v", code, err)
	}
}

func TestResolveSyncFlagPlansBaseSync(t *testing.T) {
	if code, err := resolveCmd(nil); code != 1 || err == nil || !strings.Contains(err.Error(), "--repo and --pr") {
		t.Fatalf("resolveCmd(nil) = %d, %v", code, err)
	}
	headSHA := strings.Repeat("1", 40)
	baseSHA := strings.Repeat("2", 40)
	var comments []any
	var threads []any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		switch {
		case r.URL.Path == "/user/installations":
			_ = json.NewEncoder(w).Encode(map[string]any{"installations": []any{map[string]any{"id": 1, "app_slug": "agy-test"}}})
		case r.URL.Path == "/user/installations/1/repositories":
			_ = json.NewEncoder(w).Encode(map[string]any{"repositories": []any{map[string]any{
				"name": "r", "full_name": "o/r", "clone_url": "https://github.com/o/r.git", "default_branch": "main",
			}}})
		case r.URL.Path == "/graphql" && strings.Contains(string(b), "statusCheckRollup"):
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"repository": map[string]any{"object": map[string]any{"statusCheckRollup": nil}}}})
		case r.URL.Path == "/graphql":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"repository": map[string]any{"pullRequest": map[string]any{
				"id": "PR_kw", "isDraft": false, "number": 7, "url": "https://github.com/o/r/pull/7", "title": "KW-1: Greet",
				"state": "OPEN", "headRefName": "agy/KW-1", "headRefOid": headSHA, "baseRefName": "main", "baseRefOid": headSHA,
				"baseRef":   map[string]any{"target": map[string]any{"oid": baseSHA}},
				"mergeable": "MERGEABLE", "mergeStateStatus": "BEHIND",
				"author":        map[string]any{"login": "jkjamies", "__typename": "User"},
				"body":          publish.AgentMarker + "\nThe change.",
				"labels":        map[string]any{"nodes": []any{}},
				"timelineItems": map[string]any{"nodes": []any{}},
				"readied":       map[string]any{"nodes": []any{}},
				"reviews":       map[string]any{"nodes": []any{}},
				"commits":       map[string]any{"nodes": []any{}},
				"comments":      map[string]any{"nodes": comments},
				"reviewThreads": map[string]any{"totalCount": len(threads), "nodes": threads},
			}}}})
		case r.URL.Path == "/repos/o/r/rules/branches/main":
			_ = json.NewEncoder(w).Encode([]any{})
		case r.URL.Path == "/repos/o/r/branches/main/protection":
			http.Error(w, `{"message":"Branch not protected"}`, http.StatusNotFound)
		case strings.HasPrefix(r.URL.Path, "/repos/o/r/compare/"):
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "behind", "behind_by": 1})
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	t.Cleanup(srv.Close)

	root := t.TempDir()
	loginPath := filepath.Join(root, "github-user-jkjamies-app.json")
	tokens := githubauth.Tokens{Login: "jkjamies", ID: 69278911, Access: "test-token", AccessExpires: time.Now().Add(time.Hour)}
	if err := (githubauth.Store{Path: loginPath}).Save(tokens); err != nil {
		t.Fatal(err)
	}
	appPath := filepath.Join(root, "github-app.json")
	if err := os.WriteFile(appPath, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	acctsDir := filepath.Join(root, "accounts")
	if err := os.MkdirAll(acctsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	acctJSON, _ := json.Marshal(map[string]any{
		"id": "jkjamies-app", "client_id": "Iv1.test", "login": loginPath, "owner": "jkjamies",
		"api": srv.URL, "web": srv.URL,
	})
	if err := os.WriteFile(filepath.Join(acctsDir, "jkjamies-app.json"), acctJSON, 0o600); err != nil {
		t.Fatal(err)
	}
	orchJSON, _ := json.Marshal(map[string]any{
		"github": []any{map[string]any{
			"repo":        "r",
			"account":     "jkjamies-app",
			"full_name":   "o/r",
			"clone_url":   "git@github.com:o/r.git",
			"base_branch": "main",
			"checks":      []any{map[string]any{"name": "test", "command": []string{"true"}}},
		}},
	})
	if err := os.WriteFile(filepath.Join(root, "orchestrator.json"), orchJSON, 0o600); err != nil {
		t.Fatal(err)
	}
	baseArgs := []string{
		"--app", appPath,
		"--work", filepath.Join(root, "work"),
		"--state", filepath.Join(root, "state"),
		"--repo", "o/r", "--pr", "7",
	}
	taskFile := filepath.Join(root, "state", "tasks", task.RoundTaskID("r", srv.URL, "o", "r", 7, 1)+".json")
	// Without --sync, an unapproved ready PR behind main plans nothing.
	if code, err := resolveCmd(baseArgs); code != 0 || err != nil {
		t.Fatalf("resolveCmd(without --sync) = %d, %v", code, err)
	}
	if _, err := os.Stat(taskFile); err == nil {
		t.Fatal("task file created without --sync on unapproved ready PR")
	}
	// With --sync, resolveCmd plans the base-sync task immediately.
	if code, err := resolveCmd(append(baseArgs, "--sync")); code != 0 || err != nil {
		t.Fatalf("resolveCmd(--sync) = %d, %v", code, err)
	}
	if _, err := os.Stat(taskFile); err != nil {
		t.Fatalf("expected planned base-sync task file: %v", err)
	}

	// Top-level owner PR comment plans a fix round printing the comment reason.
	comments = []any{map[string]any{
		"databaseId": 99,
		"author":     map[string]any{"login": "jkjamies", "__typename": "User"},
		"body":       "Please also update AGENTS.md.",
		"createdAt":  "2026-10-13T12:10:00Z",
		"updatedAt":  "2026-10-13T12:10:00Z",
	}}
	outComment := captureStdout(t, func() {
		if code, err := resolveCmd(baseArgs); code != 0 || err != nil {
			t.Fatalf("resolveCmd(owner comment) = %d, %v", code, err)
		}
	})
	if !regexp.MustCompile(`(?m)^planned fix round [^\n]*1 unanswered PR comment`).MatchString(outComment) || strings.Contains(outComment, "planned base sync") {
		t.Fatalf("resolveCmd(owner comment) output = %q", outComment)
	}

	// Unresolved owner thread alone prints the thread-count fix-round message.
	comments = nil
	threads = []any{map[string]any{
		"id":         "PRRT_1",
		"isResolved": false,
		"path":       "site.go",
		"line":       5,
		"first": map[string]any{"nodes": []any{map[string]any{
			"databaseId": 77,
			"author":     map[string]any{"login": "jkjamies", "__typename": "User"},
			"body":       "Fix typo.",
			"createdAt":  "2026-10-13T12:15:00Z",
			"reactions":  map[string]any{"nodes": []any{}},
		}}},
		"recent": map[string]any{"nodes": []any{map[string]any{
			"databaseId": 77,
			"author":     map[string]any{"login": "jkjamies", "__typename": "User"},
			"body":       "Fix typo.",
			"createdAt":  "2026-10-13T12:15:00Z",
		}}},
	}}
	baseSHA = headSHA
	outThread := captureStdout(t, func() {
		if code, err := resolveCmd(baseArgs); code != 0 || err != nil {
			t.Fatalf("resolveCmd(thread) = %d, %v", code, err)
		}
	})
	if !strings.Contains(outThread, "for 1 threads") {
		t.Fatalf("resolveCmd(thread) output = %q", outThread)
	}
}

func TestWorkerAccountResolutionAndFailClosedUnbound(t *testing.T) {
	root := t.TempDir()
	appPath := filepath.Join(root, "github-app.json")
	if err := os.WriteFile(appPath, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	acctsDir := filepath.Join(root, "accounts")
	if err := os.MkdirAll(acctsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(acctsDir, "alice-app.json"), []byte(`{"id":"alice-app","client_id":"Iv1.a","owner":"alice"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(acctsDir, "bob-token.json"), []byte(`{"id":"bob-token","auth_mode":"token","owner":"bob"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	orchPath := filepath.Join(root, "orchestrator.json")
	orchJSON := `{"github":[
		{"repo":"bound-a","account":"alice-app","full_name":"org-a/bound-a","clone_url":"git@github.com:org-a/bound-a.git","base_branch":"main"},
		{"repo":"unbound-r","off":true,"ambiguous":true,"full_name":"org-x/unbound-r","clone_url":"git@github.com:org-x/unbound-r.git","base_branch":"main"}
	]}`
	if err := os.WriteFile(orchPath, []byte(orchJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	reg, err := app.LoadRegistry(appPath)
	if err != nil {
		t.Fatal(err)
	}
	overrides, err := app.ReadRepoOverrides(orchPath)
	if err != nil {
		t.Fatal(err)
	}
	dirs := flow.Dirs{Own: filepath.Join(root, "state")}

	// Explicit --account wins over everything.
	if got, err := resolveWorkerAccount(reg, overrides, "bob-token", "alice-app", "bound-a", "", dirs, task.Task{}); err != nil || got != "bob-token" {
		t.Fatalf("resolveWorkerAccount(flag) = %q, %v; want bob-token", got, err)
	}
	// Embedded repo_config.account wins when --account is omitted.
	if got, err := resolveWorkerAccount(reg, overrides, "", "alice-app", "unbound-r", "", dirs, task.Task{}); err != nil || got != "alice-app" {
		t.Fatalf("resolveWorkerAccount(cfg) = %q, %v; want alice-app", got, err)
	}
	// orchestrator.json binding resolves by name or clone URL.
	if got, err := resolveWorkerAccount(reg, overrides, "", "", "bound-a", "", dirs, task.Task{}); err != nil || got != "alice-app" {
		t.Fatalf("resolveWorkerAccount(orch name) = %q, %v; want alice-app", got, err)
	}
	if got, err := resolveWorkerAccount(reg, overrides, "", "", "alias", "git@github.com:org-a/bound-a.git", dirs, task.Task{}); err != nil || got != "alice-app" {
		t.Fatalf("resolveWorkerAccount(orch cloneURL) = %q, %v; want alice-app", got, err)
	}
	// Ambiguous/unbound repo fails closed.
	if _, err := resolveWorkerAccount(reg, overrides, "", "", "unbound-r", "", dirs, task.Task{}); err == nil || !strings.Contains(err.Error(), "no bound GitHub account") {
		t.Fatalf("resolveWorkerAccount(unbound) = %v; want ErrUnboundAccount", err)
	}
	// Unknown repo with 2+ accounts and no --account fails closed.
	if _, err := resolveWorkerAccount(reg, overrides, "", "", "other", "", dirs, task.Task{}); err == nil {
		t.Fatal("resolveWorkerAccount(unlisted with 2 accounts) succeeded; want error")
	}
	// resolveCmd fails closed on ambiguous repo when --account is omitted.
	if code, err := resolveCmd([]string{"--app", appPath, "--orchestrator", orchPath, "--work", filepath.Join(root, "work"), "--state", filepath.Join(root, "state"), "--repo", "unbound-r", "--pr", "1"}); code != 1 || err == nil || !strings.Contains(err.Error(), "no bound GitHub account") {
		t.Fatalf("resolveCmd(unbound) = %d, %v; want fail-closed refusal", code, err)
	}
	// Do not select a pinned PR account from an unverified repository basename.
	prsDir := filepath.Join(dirs.Own, "prs")
	if err := os.MkdirAll(prsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(prsDir, "svc-7.json"), []byte(`{"account":"alice-app","head_sha":"abc"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	resolveTask := task.Task{Kind: task.KindResolve, PR: &task.PullRequest{Number: 7}}
	if _, err := resolveWorkerAccount(reg, overrides, "", "", "org-b/svc", "", dirs, resolveTask); err == nil {
		t.Fatal("resolveWorkerAccount(org-b/svc#7) reused prs/svc-7.json basename pin; want error requiring --account")
	}
	// Matching override still reads its verified slug's PR record.
	if err := os.WriteFile(filepath.Join(prsDir, "bound-a-7.json"), []byte(`{"account":"bob-token","head_sha":"abc"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := resolveWorkerAccount(reg, overrides, "", "", "org-a/bound-a", "", dirs, resolveTask); err != nil || got != "bob-token" {
		t.Fatalf("resolveWorkerAccount(verified override org-a/bound-a#7) = %q, %v; want bob-token", got, err)
	}
	// Do not match an override by slug name when cloneURL identifies a different owner/repo.
	if _, err := resolveWorkerAccount(reg, overrides, "", "", "bound-a", "git@github.com:org-other/bound-a.git", dirs, task.Task{}); err == nil {
		t.Fatal("resolveWorkerAccount(bound-a with different org cloneURL) matched org-a/bound-a override; want error")
	}
	cloneOnly := []app.RepoOverride{
		{Repo: "clone-only", Account: "alice-app", CloneURL: "git@github.com:org-a/clone-only.git"},
		{Repo: "local-only", Account: "bob-token"},
	}
	if got, err := resolveWorkerAccount(reg, cloneOnly, "", "", "org-a/clone-only", "", dirs, task.Task{}); err != nil || got != "alice-app" {
		t.Fatalf("resolveWorkerAccount(clone-only by full name) = %q, %v; want alice-app", got, err)
	}
	if got, err := resolveWorkerAccount(reg, cloneOnly, "", "", "local-only", "git@github.com:org-b/local-only.git", dirs, task.Task{}); err != nil || got != "bob-token" {
		t.Fatalf("resolveWorkerAccount(local-only with cloneURL) = %q, %v; want bob-token", got, err)
	}
}
