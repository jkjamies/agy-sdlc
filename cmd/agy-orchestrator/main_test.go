package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/orchestrator"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/tickets"
	"github.com/jkjamies/agy-sdlc/internal/planner/planner"
	"github.com/jkjamies/agy-sdlc/internal/platform/app"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/queue"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/worker/worker"
)

func writeFile(t *testing.T, name, body string, mode os.FileMode) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, mode); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestAScopedJiraTokenGoesThroughTheGateway(t *testing.T) {
	const id = "0123abcd-0123-4567-89ab-0123456789ab"
	c, err := loadConfig(writeFile(t, "o.json", `{"jira":{"base_url":"https://x.atlassian.net","email":"e","token_file":"t","projects":["KW"],"cloud_id":"`+id+`"}}`, 0o600))
	if err != nil {
		t.Fatal(err)
	}
	if got := c.Jira.api(); got != "https://api.atlassian.com/ex/jira/"+id {
		t.Errorf("api() = %q", got)
	}
	if (&jiraConfig{BaseURL: "https://x.atlassian.net"}).api() != "" {
		t.Error("a token without scopes goes elsewhere than the site")
	}
}

func TestTheTicketHearsOfItsWorkUnlessTurnedOff(t *testing.T) {
	for body, want := range map[string]bool{
		`{"github":[{"repo":"x"}]}`:                   true,
		`{"github":[{"repo":"x"}],"picked_up":true}`:  true,
		`{"github":[{"repo":"x"}],"picked_up":false}`: false,
	} {
		c, err := loadConfig(writeFile(t, "o.json", body, 0o600))
		if err != nil {
			t.Fatal(err)
		}
		if got := c.pickedUp(); got != want {
			t.Errorf("%s: picked up = %v, want %v", body, got, want)
		}
	}
}

func TestABadCloudIDIsRefusedUnquoted(t *testing.T) {
	// Something pasted there by mistake, such as a token.
	const pasted = "ATATT3xFAKEFAKEFAKE"
	_, err := loadConfig(writeFile(t, "o.json", `{"jira":{"base_url":"https://x.atlassian.net","email":"e","token_file":"t","projects":["KW"],"cloud_id":"`+pasted+`"}}`, 0o600))
	if err == nil || strings.Contains(err.Error(), pasted) || !strings.Contains(err.Error(), "lowercase") {
		t.Fatalf("loadConfig() = %v", err)
	}
}

func TestConfigDefaultsAndValidation(t *testing.T) {
	c, err := loadConfig(writeFile(t, "o.json", `{"github":[{"repo":"kodalitywasm"}]}`, 0o600))
	if err != nil {
		t.Fatal(err)
	}
	if c.Label != "AGY" || c.Every != "2m" || c.MaxAttempts != 3 || c.PruneDays == nil || *c.PruneDays != 14 {
		t.Fatalf("defaults not applied: %+v", c)
	}
	// 0 prunes never, which a config can say.
	if c, err := loadConfig(writeFile(t, "o.json", `{"prune_days":0}`, 0o600)); err != nil || *c.PruneDays != 0 {
		t.Fatalf("prune_days 0 = %+v, %v", c, err)
	}
	if c, _ := loadConfig(writeFile(t, "o.json", `{"github":[{"repo":"x"}],"label":"   "}`, 0o600)); c.Label != "AGY" {
		t.Fatalf("a blank label must default, got %q", c.Label)
	}
	// No ticket sources yet is a config serve takes, for setup to add them.
	if c, err := loadConfig(writeFile(t, "o.json", `{}`, 0o600)); err != nil || len(c.GitHub) != 0 || c.Jira != nil || c.Every != "2m" {
		t.Fatalf("a config with no sources = %+v, %v", c, err)
	}
	for name, body := range map[string]string{
		"incomplete jira":          `{"jira":{"base_url":"https://x.atlassian.net"}}`,
		"bad interval":             `{"github":[{"repo":"x"}],"every":"soon"}`,
		"not json":                 `{`,
		"unknown key":              `{"github":[{"repo":"x"}],"approval":{"skips":[]}}`,
		"skip typo":                `{"github":[{"repo":"x"}],"approval":{"skip":["doc:low"]}}`,
		"skip no risk":             `{"github":[{"repo":"x"}],"approval":{"skip":["docs"]}}`,
		"two values":               `{"github":[{"repo":"x"}]} {}`,
		"webhooks, no address":     `{"github":[{"repo":"x"}],"webhooks":{"github_secret_file":"s"}}`,
		"webhooks, a bad address":  `{"github":[{"repo":"x"}],"webhooks":{"listen":"8080","github_secret_file":"s"}}`,
		"webhooks, no secret":      `{"github":[{"repo":"x"}],"webhooks":{"listen":":8080"}}`,
		"webhooks, no port":        `{"github":[{"repo":"x"}],"webhooks":{"listen":":","github_secret_file":"s"}}`,
		"webhooks, an empty port":  `{"github":[{"repo":"x"}],"webhooks":{"listen":"0.0.0.0:","github_secret_file":"s"}}`,
		"webhooks, port 0":         `{"github":[{"repo":"x"}],"webhooks":{"listen":"localhost:0","github_secret_file":"s"}}`,
		"jira, a bad cloud ID":     `{"jira":{"base_url":"https://x.atlassian.net","email":"e","token_file":"t","projects":["KW"],"cloud_id":"../../x"}}`,
		"prune days below 0":       `{"prune_days":-1}`,
		"prune days past 10 years": `{"prune_days":3651}`,
	} {
		if _, err := loadConfig(writeFile(t, "o.json", body, 0o600)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestSecretsMustBePrivate(t *testing.T) {
	if _, err := readSecret(writeFile(t, "token", "abc\n", 0o644)); err == nil || !strings.Contains(err.Error(), "chmod 600") {
		t.Fatalf("readSecret() = %v; a token other users can read must be refused", err)
	}
	if got, err := readSecret(writeFile(t, "token", "abc\n", 0o600)); err != nil || got != "abc" {
		t.Fatalf("readSecret() = %q, %v", got, err)
	}
	if _, err := readSecret(writeFile(t, "token", "  \n", 0o600)); err == nil {
		t.Fatal("an empty token must be refused")
	}
	// A pipe would hold the read until something writes to it.
	pipe := filepath.Join(t.TempDir(), "token")
	if err := syscall.Mkfifo(pipe, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readSecret(pipe); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Fatalf("readSecret(a pipe) = %v", err)
	}
}

func TestJiraSourceIsBuiltFromItsTokenFile(t *testing.T) {
	token := writeFile(t, "jira-token", "tok", 0o600)
	body := func(email string) string {
		return `{"github": [{"repo": "kodalitywasm", "account": "jkjamies-app", "off": true}], "jira": {"base_url": "https://x.atlassian.net", "email": "` + email + `", "token_file": "` + token + `", "projects": ["KW"]}}`
	}
	path := writeFile(t, "o.json", body("me@x.com"), 0o600)
	c, err := loadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	appReg := app.Registry{
		Accounts: map[string]app.Account{"jkjamies-app": {ID: "jkjamies-app", AuthMode: app.AuthApp, ClientID: "Iv1.test", Owner: "jkjamies"}},
		Order:    []string{"jkjamies-app"},
	}
	build := sources(path, c, appReg, nil, func(_ context.Context, _ []githubRepo) func(string) (repoconfig.Config, error) {
		return func(string) (repoconfig.Config, error) { return repoconfig.Config{}, nil }
	})
	srcs, err := build(context.Background())
	if err != nil || len(srcs) != 1 {
		t.Fatalf("sources() = %v, %v", srcs, err)
	}
	j, ok := srcs[0].(*tickets.Jira)
	// base64("me@x.com:tok")
	if !ok || j.Auth != "Basic bWVAeC5jb206dG9r" || !slices.Equal(j.Projects, []string{"KW"}) || !slices.Equal(j.Repos, []string{"kodalitywasm"}) || j.Label != "AGY" {
		t.Fatalf("source = %#v", srcs[0])
	}
	// A change to the config, as the page saves one, holds from the next
	// pass, with the token read afresh as before.
	if err := os.WriteFile(path, []byte(body("you@x.com")), 0o600); err != nil {
		t.Fatal(err)
	}
	if srcs, err := build(context.Background()); err != nil || srcs[0].(*tickets.Jira).Auth != "Basic eW91QHguY29tOnRvaw==" {
		t.Fatalf("after a change, sources() = %#v, %v", srcs, err)
	}
	// One that can't be read leaves the sources as they were, and says so.
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	srcs, err = build(context.Background())
	if err == nil || len(srcs) != 1 || srcs[0].(*tickets.Jira).Auth != "Basic eW91QHguY29tOnRvaw==" {
		t.Fatalf("with a broken config, sources() = %#v, %v", srcs, err)
	}
	// A cloud ID sends the source's requests through the gateway, while
	// its tickets link to the site.
	const id = "0123abcd-0123-4567-89ab-0123456789ab"
	scoped := strings.Replace(body("you@x.com"), `"projects"`, `"cloud_id": "`+id+`", "projects"`, 1)
	if err := os.WriteFile(path, []byte(scoped), 0o600); err != nil {
		t.Fatal(err)
	}
	srcs, err = build(context.Background())
	if j, ok := srcs[0].(*tickets.Jira); err != nil || !ok || j.API != tickets.Gateway(id) || j.BaseURL != "https://x.atlassian.net" {
		t.Fatalf("with a cloud ID, sources() = %#v, %v", srcs, err)
	}

	// In token mode, Jira receives only active, starred, set-up, or scheduled
	// repositories so private unstarred repo names never leak in RepoGuide and
	// generic Components don't match unstarred org repositories.
	tokReposCfg := `{
		"github": [
			{"repo": "web", "account": "jkjamies-token", "clone_url": "git@github.com:org/web.git", "base_branch": "main", "off": true},
			{"repo": "secret-coworker-repo", "account": "jkjamies-token", "clone_url": "git@github.com:org/secret-coworker-repo.git", "base_branch": "main", "off": true},
			{"repo": "starred-svc", "account": "jkjamies-token", "clone_url": "git@github.com:jkjamies/starred-svc.git", "base_branch": "main", "off": true, "starred": true},
			{"repo": "starred-api", "account": "jkjamies-token", "clone_url": "git@github.com:jkjamies/starred-api.git", "base_branch": "main", "off": true, "starred": true}
		],
		"jira": {"base_url": "https://x.atlassian.net", "email": "you@x.com", "token_file": "` + token + `", "projects": ["KW"]}
	}`
	if err := os.WriteFile(path, []byte(tokReposCfg), 0o600); err != nil {
		t.Fatal(err)
	}
	tokReg := app.Registry{
		Accounts: map[string]app.Account{"jkjamies-token": {ID: "jkjamies-token", AuthMode: app.AuthToken, Owner: "jkjamies"}},
		Order:    []string{"jkjamies-token"},
	}
	tokBuild := sources(path, config{}, tokReg, nil, func(_ context.Context, _ []githubRepo) func(string) (repoconfig.Config, error) {
		return func(string) (repoconfig.Config, error) { return repoconfig.Config{}, nil }
	})
	tokSrcs, err := tokBuild(context.Background())
	if err != nil {
		t.Fatalf("token-mode sources() = %v", err)
	}
	var tokJira *tickets.Jira
	for _, s := range tokSrcs {
		if jj, ok := s.(*tickets.Jira); ok {
			tokJira = jj
		}
	}
	if tokJira == nil || !slices.Equal(tokJira.Repos, []string{"starred-svc", "starred-api"}) || !slices.Equal(tokJira.KnownRepos, []string{"web", "secret-coworker-repo", "starred-svc", "starred-api"}) {
		t.Fatalf("token-mode Jira = %+v; want Repos=[starred-svc starred-api] and KnownRepos=all configured", tokJira)
	}
	if guide := tickets.RepoGuide(tokJira.Repos); strings.Contains(guide, "secret-coworker-repo") || strings.Contains(guide, "web") {
		t.Fatalf("RepoGuide leaked unstarred token-mode repos: %q", guide)
	}
	if chosen, _ := tickets.ChooseReposWithKnown(tokJira.Repos, tokJira.KnownRepos, nil, []string{"web"}); len(chosen) != 0 {
		t.Fatalf("ChooseReposWithKnown matched unstarred org repo on Component: %v", chosen)
	}
	if chosen, why := tickets.ChooseReposWithKnown(tokJira.Repos, tokJira.KnownRepos, []string{"AGY", "repo:web"}, nil); !slices.Equal(chosen, []string{"web"}) || why != "" {
		t.Fatalf("ChooseReposWithKnown rejected explicit repo:web label for configured shell: %v, %q", chosen, why)
	}
}

func TestListPrintsNoControlCharacters(t *testing.T) {
	got := printable("ok \x1b]8;;https://evil.example\x1b\\click\x1b]8;;\x1b\\ \x1b[2J done\u009b \u202ekcilc")
	if strings.ContainsAny(got, "\x1b\u009b\u202e") {
		t.Fatalf("printable() = %q", got)
	}
	// Joined errors keep their lines, and lose their escapes.
	if got := printableLines("KW-1: a\x1b[2J\nKW-2: b"); got != "KW-1: a[2J\nKW-2: b" {
		t.Fatalf("printableLines() = %q", got)
	}
}

func TestApproveCommand(t *testing.T) {
	root := t.TempDir()
	flags := []string{"--state", filepath.Join(root, "own"), "--outputs", filepath.Join(root, "out"), "--queue", filepath.Join(root, "queue")}
	table := store.Dir{Root: filepath.Join(root, "own", "table")}
	rec := store.Record{ID: "KW-12", State: store.Planned, Ticket: tickets.Ticket{Key: "KW-12", URL: "https://x.atlassian.net/browse/KW-12"}}
	if err := table.Put(rec); err != nil {
		t.Fatal(err)
	}
	if code, err := approveCmd(append(flags, "--id", "KW-12")); code == 0 || err == nil {
		t.Fatal("approved a record that isn't waiting for approval")
	}
	rec.State, rec.AskedAt = store.Approval, time.Now()
	if err := table.Put(rec); err != nil {
		t.Fatal(err)
	}
	if code, err := approveCmd(append(flags, "--id", "KW-12")); code != 0 || err != nil {
		t.Fatalf("approve = %d, %v", code, err)
	}
	if got, _, _ := table.Get("KW-12"); !got.ApprovedLocally {
		t.Fatalf("record = %+v", got)
	}
	if code, err := approveCmd(flags); code == 0 || err == nil {
		t.Fatal("--id must be required")
	}
}

func TestRetryAndContinueCommand(t *testing.T) {
	root := t.TempDir()
	outRoot := filepath.Join(root, "out")
	flags := []string{"--state", filepath.Join(root, "own"), "--outputs", outRoot}
	table := store.Dir{Root: filepath.Join(root, "own", "table")}
	rec := store.Record{
		ID:              "KW-12",
		State:           store.Waiting,
		Plan:            "1. Edit parser\n2. Add test",
		Questions:       []string{"Old question?"},
		Discussion:      []string{"Use strict mode."},
		AskedAt:         time.Now(),
		ApprovedLocally: true,
		Attempts:        2,
		Ticket:          tickets.Ticket{Source: "jira", Key: "KW-12", Repo: "demo", Title: "Fix parser", Body: "Details."},
		Task:            task.Task{ID: "KW-12", Kind: task.KindNew, Repo: "demo", Ticket: task.Ticket{Source: "jira", Key: "KW-12", Title: "Fix parser", Body: "Details."}},
	}
	if err := table.Put(rec); err != nil {
		t.Fatal(err)
	}
	if code, err := retryCmd(flags); code == 0 || err == nil {
		t.Fatal("--id must be required")
	}
	if code, err := retryCmd(append([]string{"--id", "KW-12", "--continue"}, append(flags, "extra")...)); code == 0 || err == nil {
		t.Fatal("unexpected positional argument must be refused")
	}
	if code, err := retryCmd(append(flags, "--id", "KW-12", "--continue")); code == 0 || err == nil || !strings.Contains(err.Error(), "retry") {
		t.Fatalf("continue without saved patch = %d, %v", code, err)
	}

	outDir := filepath.Join(outRoot, "kw-12", "out")
	if err := os.MkdirAll(outDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outDir, "change.patch"), []byte("diff --git a/p.go b/p.go\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outDir, "result.json"), []byte(`{"task_id":"KW-12","repo":"other","ticket":{"source":"jira","key":"KW-12","title":"Fix parser","body":"Details."},"outcome":"needs_human","patch":"change.patch"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, err := retryCmd(append(flags, "--id", "KW-12", "--continue")); code == 0 || err == nil || !strings.Contains(err.Error(), "earlier repository or ticket scope") {
		t.Fatalf("continue with mismatched checkpoint scope = %d, %v", code, err)
	}
	if err := os.WriteFile(filepath.Join(outDir, "result.json"), []byte(`{"task_id":"KW-12","repo":"demo","ticket":{"source":"jira","key":"KW-12","title":"Fix parser","body":"Details."},"outcome":"needs_human","patch":"change.patch"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	out, code, err := printed(t, retryCmd, append(flags, "--id", "KW-12", "--continue")...)
	if code != 0 || err != nil || out != "KW-12 continues from its saved patch on the next pass\n" {
		t.Fatalf("retry --continue = %d, %v, out %q", code, err, out)
	}
	got, _, _ := table.Get("KW-12")
	if got.State != store.Planned || !got.Resume || got.Attempts != 0 || got.Plan != rec.Plan || !slices.Equal(got.Discussion, rec.Discussion) || !slices.Equal(got.Questions, rec.Questions) || !got.AskedAt.IsZero() || !got.AskedLocalAt.IsZero() || got.ApprovedLocally {
		t.Fatalf("after retry --continue, record = %+v", got)
	}

	got.Move(store.Waiting, "stopped again", time.Now())
	if err := table.Put(got); err != nil {
		t.Fatal(err)
	}
	out, code, err = printed(t, retryCmd, append(flags, "--id", "KW-12")...)
	if code != 0 || err != nil || out != "KW-12 retries on the next pass\n" {
		t.Fatalf("plain retry = %d, %v, out %q", code, err, out)
	}
	retriedRec, _, _ := table.Get("KW-12")
	if retriedRec.State != store.Planned || !retriedRec.KeepPlan || retriedRec.Resume {
		t.Fatalf("after plain retry, record = %+v", retriedRec)
	}
	retriedRec.Move(store.Waiting, "stopped once more", time.Now())
	if err := table.Put(retriedRec); err != nil {
		t.Fatal(err)
	}
	out, code, err = printed(t, retryCmd, append(flags, "--id", "KW-12", "--reset")...)
	if code != 0 || err != nil || out != "KW-12 starts over on the next pass\n" {
		t.Fatalf("retry --reset = %d, %v, out %q", code, err, out)
	}
	resetRec, _, _ := table.Get("KW-12")
	if resetRec.State != store.Found || resetRec.KeepPlan || resetRec.Resume {
		t.Fatalf("after retry --reset, record = %+v", resetRec)
	}
}

func TestStateAndOutputsMustBeSeparate(t *testing.T) {
	root := t.TempDir()
	e := &env{stateRoot: filepath.Join(root, "out", "own"), outputs: filepath.Join(root, "out")}
	if _, err := e.dirs(); err == nil {
		t.Fatal("the orchestrator's state inside the worker's outputs was accepted")
	}
	// The root holds every directory.
	e = &env{stateRoot: "/", outputs: filepath.Join(root, "out")}
	if _, err := e.dirs(); err == nil {
		t.Fatal("--state / was accepted, though it holds the outputs")
	}
	e = &env{stateRoot: filepath.Join(root, "own"), outputs: filepath.Join(root, "out")}
	if d, err := e.dirs(); err != nil || d.Own != filepath.Join(root, "own") {
		t.Fatalf("dirs() = %+v, %v", d, err)
	}
}

func TestApprovalPolicy(t *testing.T) {
	rec := func(kind, risk string) store.Record { return store.Record{Kind: kind, Risk: risk} }
	needs := (config{}).needsApproval()
	// Every ticket waits for the owner's approval unless its kind:risk is in
	// the skip list, whether or not models are configured in orchestrator.json.
	if needs == nil || !needs(rec("docs", "low")) || !needs(rec("deps", "low")) || !needs(rec("feature", "high")) || !needs(rec("change", "unknown")) {
		t.Fatal("with no skip list, everything waits for approval")
	}
	if _, err := parseConfig([]byte(`{"github":[{"repo":"x"}],"approval":{"required":false}}`), "orchestrator.json"); err == nil {
		t.Fatal("removed approval.required field must fail unknown-field check")
	}
	custom := config{Approval: approval{Skip: []string{" Feature:Low "}}}
	if n := custom.needsApproval(); n(rec("feature", "low")) || !n(rec("docs", "low")) {
		t.Fatal("a skip list lets only what it names go ahead unasked")
	}
}

// socketGroup is a group the current user is in that a worker socket may
// use: not its primary group, and not one every user is in.
func socketGroup(t *testing.T) string {
	t.Helper()
	me, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	ids, err := me.GroupIds()
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		g, err := user.LookupGroupId(id)
		if err != nil || id == me.Gid {
			continue
		}
		switch strings.ToLower(g.Name) {
		case "staff", "everyone", "admin", "wheel", "users", "localaccounts", "root":
			continue
		}
		return g.Name
	}
	t.Skip("this user is in no group a socket could be shared through")
	return ""
}

func TestTheWorkerSocketKeepsTheOrchestratorsDirectoriesPrivate(t *testing.T) {
	group := socketGroup(t)
	short, err := os.MkdirTemp("/tmp", "agyo-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(short) })
	root := t.TempDir()
	e := &env{stateRoot: filepath.Join(root, "own"), outputs: filepath.Join(root, "outputs"), queueDir: filepath.Join(root, "queue")}
	stop, err := e.serveWorker(filepath.Join(short, "a", "worker.sock"), group)
	if err != nil {
		t.Fatal(err)
	}
	stop()
	for _, dir := range []string{e.outputs, e.queueDir} {
		if info, err := os.Stat(dir); err != nil || info.Mode().Perm() != 0o700 {
			t.Fatalf("%s: %v, %v; want a 700 directory", dir, info.Mode(), err)
		}
	}
	// A directory other users can reach could be the worker's own, or planted.
	for i, dir := range []string{e.outputs, e.queueDir} {
		if err := os.Chmod(dir, 0o750); err != nil {
			t.Fatal(err)
		}
		if _, err := e.serveWorker(filepath.Join(short, fmt.Sprint("b", i), "worker.sock"), group); err == nil {
			t.Fatalf("%s, readable by the group, was accepted", dir)
		}
		if err := os.Chmod(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := e.serveWorker(filepath.Join(short, "c", "worker.sock"), ""); err == nil {
		t.Fatal("a worker socket without a group was served")
	}
}

func TestWebhooksStartAPassSooner(t *testing.T) {
	const key = "0123456789abcdef0123456789abcdef0123456789abcdef"
	secret := writeFile(t, "github-webhook", key+"\n", 0o600)
	var mu sync.Mutex
	pokes := 0
	addr, stop, err := startIntake(&webhooks{Listen: "127.0.0.1:0", GitHubSecretFile: secret}, func() { mu.Lock(); pokes++; mu.Unlock() })
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	body := `{"action":"labeled"}`
	mac := hmac.New(sha256.New, []byte(key))
	mac.Write([]byte(body))
	req, _ := http.NewRequest(http.MethodPost, "http://"+addr+"/webhooks/github", strings.NewReader(body))
	req.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	req.Header.Set("X-GitHub-Event", "issues")
	req.Header.Set("X-GitHub-Delivery", "d-1")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	mu.Lock()
	defer mu.Unlock()
	if resp.StatusCode != http.StatusOK || pokes != 1 {
		t.Fatalf("status %d, %d passes; the secret is read trimmed, and a signed event starts a pass", resp.StatusCode, pokes)
	}
	// Jira has no secret configured here, so it takes nothing.
	resp, err = http.Post("http://"+addr+"/webhooks/jira", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("Jira without a secret: status %d", resp.StatusCode)
	}
}

func TestStoppingWebhooksGivesAnEventInFlightASecond(t *testing.T) {
	const key = "0123456789abcdef0123456789abcdef0123456789abcdef"
	secret := writeFile(t, "github-webhook", key+"\n", 0o600)
	// The pass it asks for holds the event, as no real one may.
	inFlight, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	addr, stop, err := startIntake(&webhooks{Listen: "127.0.0.1:0", GitHubSecretFile: secret}, func() {
		close(inFlight)
		<-release
	})
	if err != nil {
		t.Fatal(err)
	}
	body := `{"action":"labeled"}`
	mac := hmac.New(sha256.New, []byte(key))
	mac.Write([]byte(body))
	req, _ := http.NewRequest(http.MethodPost, "http://"+addr+"/webhooks/github", strings.NewReader(body))
	req.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	req.Header.Set("X-GitHub-Event", "issues")
	req.Header.Set("X-GitHub-Delivery", "d-1")
	errCh := make(chan error, 1)
	go func() {
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			errCh <- err
			return
		}
		resp.Body.Close()
	}()
	select {
	case err := <-errCh:
		t.Fatal(err)
	case <-inFlight:
	}
	began := time.Now()
	stop()
	if took := time.Since(began); took < 900*time.Millisecond || took > 3*time.Second {
		t.Fatalf("stopping took %s; an event in flight gets a second, and no more", took)
	}
}

func TestAWebhookSecretMustBePrivate(t *testing.T) {
	secret := writeFile(t, "github-webhook", strings.Repeat("k", 40), 0o644)
	if _, _, err := startIntake(&webhooks{Listen: "127.0.0.1:0", GitHubSecretFile: secret}, func() {}); err == nil || !strings.Contains(err.Error(), "chmod 600") {
		t.Fatalf("startIntake() = %v; a secret other users can read must be refused", err)
	}
}

func TestAWebhookSecretMustBeLong(t *testing.T) {
	secret := writeFile(t, "github-webhook", "short", 0o600)
	if _, _, err := startIntake(&webhooks{Listen: "127.0.0.1:0", GitHubSecretFile: secret}, func() {}); err == nil || !strings.Contains(err.Error(), "shorter") {
		t.Fatalf("startIntake() = %v; a short secret must be refused", err)
	}
}

func TestEventsCoalesceIntoFewerPasses(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var mu sync.Mutex
	var times []time.Time
	ticked := make(chan struct{}, 10)
	tick := func(context.Context) error {
		mu.Lock()
		times = append(times, time.Now())
		mu.Unlock()
		ticked <- struct{}{}
		return nil
	}
	trigger := make(chan struct{}, 1)
	poke := func() {
		select {
		case trigger <- struct{}{}:
		default:
		}
	}
	const gap, settle = 100 * time.Millisecond, 30 * time.Millisecond
	done := make(chan struct{})
	go func() { passes(ctx, tick, time.Hour, gap, settle, trigger, nil, func(error) {}); close(done) }()
	<-ticked // the first pass, at once
	for i := 0; i < 5; i++ {
		poke() // a burst of events
	}
	time.Sleep(5 * gap)
	cancel()
	<-done
	mu.Lock()
	defer mu.Unlock()
	// The burst is one pass, after the gap; events that came while it waited
	// are covered by it.
	if len(times) != 2 {
		t.Fatalf("%d passes for a burst of 5 events; want 2", len(times))
	}
	if d := times[1].Sub(times[0]); d < gap {
		t.Fatalf("passes were %v apart; at least %v", d, gap)
	}
}

func TestASignedEventStartsAPassThroughServe(t *testing.T) {
	savedGap, savedSettle := eventGap, eventSettle
	eventGap, eventSettle = 200*time.Millisecond, 50*time.Millisecond
	t.Cleanup(func() { eventGap, eventSettle = savedGap, savedSettle })
	const key = "0123456789abcdef0123456789abcdef0123456789abcdef"
	secret := writeFile(t, "github-webhook", key, 0o600)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ticks := make(chan struct{}, 10)
	addr := make(chan string, 1)
	done := make(chan error, 1)
	go func() {
		done <- serveLoop(ctx, loopOptions{
			tick:      func(context.Context) error { ticks <- struct{}{}; return nil },
			interval:  time.Hour,
			hooks:     &webhooks{Listen: "127.0.0.1:0", GitHubSecretFile: secret},
			listening: func(a string) { addr <- a },
		})
	}()
	<-ticks // the first pass
	body := `{"action":"labeled"}`
	mac := hmac.New(sha256.New, []byte(key))
	mac.Write([]byte(body))
	req, _ := http.NewRequest(http.MethodPost, "http://"+<-addr+"/webhooks/github", strings.NewReader(body))
	req.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	req.Header.Set("X-GitHub-Event", "issues")
	req.Header.Set("X-GitHub-Delivery", "d-1")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	// The event's pass comes after the gap, long before the hour is up.
	select {
	case <-ticks:
	case <-time.After(eventGap + eventSettle + 10*time.Second):
		t.Fatal("a signed event started no pass")
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestTheIntakeServerBoundsEveryConnection(t *testing.T) {
	srv := intakeServer(http.NotFoundHandler())
	if srv.ReadHeaderTimeout == 0 || srv.ReadTimeout == 0 || srv.WriteTimeout == 0 || srv.IdleTimeout == 0 || srv.MaxHeaderBytes == 0 || srv.MaxHeaderBytes > 64<<10 {
		t.Fatalf("server = %+v; every timeout and the header limit must be set", srv)
	}
}

func TestNotificationsAreForMacsAndCanBeTurnedOff(t *testing.T) {
	off := false
	if (config{Notify: &off}).notifier() != nil {
		t.Fatal("notify false still notifies")
	}
	if on := (config{}).notifier() != nil; on != (runtime.GOOS == "darwin") {
		t.Fatalf("by default on %s, notifying = %v", runtime.GOOS, on)
	}
	if c, err := loadConfig(writeFile(t, "o.json", `{"github":[{"repo":"x"}],"notify":false}`, 0o600)); err != nil || c.notifier() != nil {
		t.Fatalf("loadConfig() = %+v, %v", c, err)
	}
}

func TestTheOrchestratorsOtherSecretsAreKeptFromASandboxedCheck(t *testing.T) {
	t.Setenv("HOME", "/Users/me")
	c := config{Jira: &jiraConfig{TokenFile: "~/.agy-sdlc/secrets/jira-token"},
		Webhooks: &webhooks{GitHubSecretFile: "/etc/agy/github-webhook"}}
	got := c.secretFiles()
	if want := []string{"/Users/me/.agy-sdlc/secrets/jira-token", "/etc/agy/github-webhook"}; !slices.Equal(got, want) {
		t.Fatalf("secretFiles() = %q, want %q", got, want)
	}
	if got := (config{}).secretFiles(); len(got) != 0 {
		t.Fatalf("secretFiles() = %q with no Jira and no webhooks", got)
	}
}

func TestASandboxedTaskIsKeptFromTheSecretsTheConfigNamesNow(t *testing.T) {
	t.Setenv("HOME", "/Users/me")
	dir := t.TempDir()
	appFile := filepath.Join(dir, "github-app.json")
	writeTestAccount(t, appFile, "jkjamies-token", map[string]any{"auth_mode": "token", "owner": "jkjamies", "login": "/Volumes/keys/gh-login.json"})
	e := &env{orchPath: writeFile(t, "o.json", `{"github":[{"repo":"x"}]}`, 0o600), appPath: appFile}
	got, err := e.configSecrets()
	if err != nil || !slices.Contains(got, "/Volumes/keys/gh-login.json") || !slices.Contains(got, app.RepoCachePathFor("/Volumes/keys/gh-login.json")) {
		t.Fatalf("configSecrets() = %q, %v; want current login and repo cache paths", got, err)
	}
	// Editing an account's login while running is picked up on the next task,
	// alongside Jira tokens added since startup.
	writeTestAccount(t, appFile, "jkjamies-token", map[string]any{"auth_mode": "token", "owner": "jkjamies", "login": "/Volumes/keys/rotated.json"})
	body := `{"github":[{"repo":"x"}],"jira":{"base_url":"https://x.atlassian.net","email":"me@x.com","token_file":"/Volumes/keys/jira","projects":["KW"]}}`
	if err := os.WriteFile(e.orchPath, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err = e.configSecrets()
	if err != nil || !slices.Contains(got, "/Volumes/keys/rotated.json") || !slices.Contains(got, "/Volumes/keys/jira") {
		t.Fatalf("configSecrets() = %q, %v; want rotated login and Jira token", got, err)
	}
	// A config that can't be read fails the task rather than leave a
	// secret unnamed.
	if err := os.WriteFile(e.orchPath, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := e.configSecrets(); err == nil {
		t.Fatal("configSecrets() of a broken config = nil error")
	}
	if _, err := e.configVerifier(); err == nil {
		t.Fatal("configVerifier() of a broken config = nil error")
	}
	if err := os.WriteFile(e.orchPath, []byte(`{"github":[{"repo":"x"}],"verifier":{"mcp_server":"maestro-live"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if vcfg, err := e.configVerifier(); err != nil || vcfg == nil || vcfg.MCPServer != "maestro-live" {
		t.Fatalf("configVerifier() = %+v, %v; want maestro-live", vcfg, err)
	}
}

func TestJiraProjectsLoadAndAreChecked(t *testing.T) {
	jira := func(projects string) string {
		return `{"jira":{"base_url":"https://x.atlassian.net","email":"e","token_file":"t","projects":` + projects + `}}`
	}
	c, err := loadConfig(writeFile(t, "o.json", jira(`["KW","APP"]`), 0o600))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(c.Jira.Projects, []string{"KW", "APP"}) {
		t.Fatalf("projects = %+v", c.Jira.Projects)
	}
	empty, err := loadConfig(writeFile(t, "o.json", jira(`[]`), 0o600))
	if err != nil || len(empty.Jira.Projects) != 0 || empty.taking() {
		t.Fatalf("empty projects = %+v, %v, taking=%v", empty.Jira, err, empty.taking())
	}
	for name, projects := range map[string]string{
		"a key that isn't a project's": `["k w"]`,
		"an object instead of a list":  `{"KW":{"repos":["kodalitywasm"]}}`,
	} {
		if _, err := loadConfig(writeFile(t, "o.json", jira(projects), 0o600)); err == nil {
			t.Errorf("%s: loadConfig() took it", name)
		}
	}
}

// stubSource is a ticket source that has one ticket, and counts its calls.
type stubSource struct {
	tickets.Source
	finds, gets int
}

func (s *stubSource) Name() string { return "stub" }
func (s *stubSource) Find(context.Context) ([]tickets.Ticket, error) {
	s.finds++
	return []tickets.Ticket{{Key: "S-1"}}, nil
}
func (s *stubSource) Get(_ context.Context, key string) (tickets.Ticket, bool, error) {
	s.gets++
	return tickets.Ticket{Key: key}, true, nil
}

func TestASourceThatIsOffFindsNothingAndServesWhatItTook(t *testing.T) {
	stub := &stubSource{}
	off := offSource{stub}
	if !tickets.IntakeEnabled(stub) || tickets.IntakeEnabled(off) {
		t.Fatalf("IntakeEnabled(stub)=%v, IntakeEnabled(off)=%v", tickets.IntakeEnabled(stub), tickets.IntakeEnabled(off))
	}
	if found, err := off.Find(context.Background()); err != nil || len(found) != 0 || stub.finds != 0 {
		t.Fatalf("an off source found %v, %v", found, err)
	}
	if tk, ok, err := off.Get(context.Background(), "S-1"); err != nil || !ok || tk.Key != "S-1" || stub.gets != 1 || off.Name() != "stub" {
		t.Fatalf("an off source's Get = %+v, %v, %v", tk, ok, err)
	}
	// Jira, off, is still built, wrapped; and taking says no source takes.
	token := writeFile(t, "jira-token", "tok", 0o600)
	path := writeFile(t, "o.json", `{"jira": {"base_url": "https://x.atlassian.net", "email": "me@x.com", "token_file": "`+token+`", "projects": ["KW"], "off": true}}`, 0o600)
	c, err := loadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if c.taking() {
		t.Error("a config whose only source is off is taking tickets")
	}
	srcs, err := sources(path, c, app.Registry{}, nil, func(_ context.Context, _ []githubRepo) func(string) (repoconfig.Config, error) {
		return func(string) (repoconfig.Config, error) { return repoconfig.Config{}, nil }
	})(context.Background())
	if err != nil || len(srcs) != 1 {
		t.Fatalf("sources() = %v, %v", srcs, err)
	}
	if o, ok := srcs[0].(offSource); !ok || o.Name() != "jira" || tickets.IntakeEnabled(srcs[0]) {
		t.Fatalf("an off Jira = %#v (IntakeEnabled=%v)", srcs[0], tickets.IntakeEnabled(srcs[0]))
	}
	// An off source that can't be built goes unsaid: no new tickets were
	// to come from it.
	if err := os.WriteFile(path, []byte(`{"github": [{"repo": "gone", "off": true}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	c, _ = loadConfig(path)
	missing := func(_ context.Context, _ []githubRepo) func(string) (repoconfig.Config, error) {
		return func(string) (repoconfig.Config, error) { return repoconfig.Config{}, os.ErrNotExist }
	}
	if srcs, err := sources(path, c, app.Registry{}, nil, missing)(context.Background()); err != nil || len(srcs) != 0 {
		t.Errorf("an off repo whose config is gone = %v, %v", srcs, err)
	}
	if err := os.WriteFile(path, []byte(`{"github": [{"repo": "gone"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := sources(path, c, app.Registry{}, nil, missing)(context.Background()); err == nil {
		t.Error("an on repo whose config is gone went unsaid")
	}
}

func TestMaxConcurrentConfigAndServeConcurrencyFlags(t *testing.T) {
	c, err := parseConfig([]byte(`{}`), "o.json")
	if err != nil || c.MaxConcurrent != worker.DefaultConcurrency {
		t.Fatalf("default MaxConcurrent = %d, %v; want %d", c.MaxConcurrent, err, worker.DefaultConcurrency)
	}
	for _, n := range []int{1, worker.DefaultConcurrency, worker.MaxConcurrency} {
		c, err := parseConfig([]byte(fmt.Sprintf(`{"max_concurrent":%d}`, n)), "o.json")
		if err != nil || c.MaxConcurrent != n {
			t.Fatalf("max_concurrent %d = %d, %v", n, c.MaxConcurrent, err)
		}
	}
	for _, body := range []string{`{"max_concurrent":0}`, `{"max_concurrent":-1}`, `{"max_concurrent":9}`} {
		if _, err := parseConfig([]byte(body), "o.json"); err == nil {
			t.Errorf("%s was accepted", body)
		}
	}
	for _, bad := range [][]string{
		{"--concurrency", "0"},
		{"--concurrency", "9"},
		{"--shared-user", "--concurrency", "0"},
		{"--shared-user", "--concurrency", "9"},
	} {
		if code, err := serveCmd(bad); code == 0 || err == nil {
			t.Errorf("serveCmd(%v) = %d, %v", bad, code, err)
		}
	}
	for _, args := range [][]string{
		{"--concurrency", "4"},
		{"--shared-user", "--concurrency", "4"},
	} {
		fs, _, so := serveFlags("start")
		if err := fs.Parse(args); err != nil {
			t.Fatal(err)
		}
		if err := so.check(fs); err != nil {
			t.Fatalf("so.check(%v) = %v", args, err)
		}
		argv, err := serveArgs(fs, "127.0.0.1:4719")
		if err != nil || !slices.Contains(argv, "--concurrency=4") {
			t.Fatalf("serveArgs(%v) = %v, %v", args, argv, err)
		}
	}
	fsDefault, _, soDefault := serveFlags("start")
	if err := fsDefault.Parse([]string{"--shared-user"}); err != nil {
		t.Fatal(err)
	}
	if err := soDefault.check(fsDefault); err != nil {
		t.Fatalf("soDefault.check() = %v", err)
	}
	argvDefault, err := serveArgs(fsDefault, "127.0.0.1:4719")
	if err != nil {
		t.Fatal(err)
	}
	for _, arg := range argvDefault {
		if strings.HasPrefix(arg, "--concurrency") {
			t.Fatalf("serveArgs() included unset %q in %v", arg, argvDefault)
		}
	}
}

func TestRetryCmdThreeTierFlagsAndOfflineBehavior(t *testing.T) {
	if code, err := retryCmd([]string{"--id", "KW-12", "--continue", "--reset"}); code != 1 || err == nil || !strings.Contains(err.Error(), "one of --continue or --reset") {
		t.Fatalf("combining --continue and --reset = %d, %v", code, err)
	}

	root := t.TempDir()
	own := filepath.Join(root, "own")
	outDir := filepath.Join(root, "out")
	queueDir := filepath.Join(root, "queue")
	flags := []string{"--state", own, "--queue", queueDir, "--outputs", outDir}
	table := store.Dir{Root: filepath.Join(own, "table")}
	seed := store.Record{
		ID:         "KW-12",
		Source:     "jira",
		State:      store.Waiting,
		Kind:       "feat",
		Risk:       "medium",
		Plan:       "1. Keep me",
		Discussion: []string{"prior reply"},
		Attempts:   3,
		Ticket:     tickets.Ticket{Source: "jira", Key: "KW-12", Repo: "demo", Title: "Fix", Body: "Body"},
		Task: task.Task{
			ID:     "KW-12",
			Kind:   task.KindNew,
			Repo:   "demo",
			Ticket: task.Ticket{Source: "jira", Key: "KW-12", Title: "Fix", Body: "Body"},
		},
	}
	if err := table.Put(seed); err != nil {
		t.Fatal(err)
	}

	out, code, err := printed(t, retryCmd, append([]string{"--id", "KW-12"}, flags...)...)
	if code != 0 || err != nil || !strings.Contains(out, "KW-12 retries on the next pass") {
		t.Fatalf("retryCmd default = %d, %v, %q", code, err, out)
	}
	retried, ok, err := table.Get("KW-12")
	if err != nil || !ok || retried.State != store.Planned || !retried.KeepPlan || retried.Plan != seed.Plan || len(retried.Discussion) != 1 || retried.Attempts != 0 {
		t.Fatalf("after offline Retry = %+v (%v, %v)", retried, ok, err)
	}

	if err := table.Put(seed); err != nil {
		t.Fatal(err)
	}
	out, code, err = printed(t, retryCmd, append([]string{"--id", "KW-12", "--reset"}, flags...)...)
	if code != 0 || err != nil || !strings.Contains(out, "KW-12 starts over on the next pass") {
		t.Fatalf("retryCmd --reset = %d, %v, %q", code, err, out)
	}
	resetRec, ok, err := table.Get("KW-12")
	if err != nil || !ok || resetRec.State != store.Found || resetRec.Plan != "" || len(resetRec.Discussion) != 0 || resetRec.Task.ID != "" {
		t.Fatalf("after offline Reset = %+v (%v, %v)", resetRec, ok, err)
	}

	// Offline retry/reset honors a configured --queue path outside --state.
	customQueue := queue.Dir{Root: queueDir}
	if err := customQueue.Push(seed.Task); err != nil {
		t.Fatal(err)
	}
	if err := table.Put(seed); err != nil {
		t.Fatal(err)
	}
	if _, code, err := printed(t, retryCmd, append([]string{"--id", "KW-12", "--reset"}, flags...)...); code != 0 || err != nil {
		t.Fatalf("retryCmd --reset with pending task in custom --queue = %d, %v", code, err)
	}
	if pending, err := customQueue.Pending(seed.Task.ID); err != nil || pending {
		t.Fatalf("customQueue.Pending(%s) after offline --reset = %v, %v; want false, nil", seed.Task.ID, pending, err)
	}
}

type poolTriagerFunc func(context.Context, planner.Input) (orchestrator.Triage, error)

func (f poolTriagerFunc) Triage(ctx context.Context, in planner.Input) (orchestrator.Triage, error) {
	return f(ctx, in)
}

func TestServeLoopWiresModelPoolWakeAndWaitsOnClose(t *testing.T) {
	savedGap, savedSettle := eventGap, eventSettle
	eventGap, eventSettle = 20*time.Millisecond, 5*time.Millisecond
	t.Cleanup(func() { eventGap, eventSettle = savedGap, savedSettle })

	pool := orchestrator.NewModelPool(2)
	var tickCount atomic.Int32
	slowStarted := make(chan struct{})
	slowExited := make(chan struct{})
	ticks := make(chan int32, 10)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- serveLoop(ctx, loopOptions{
			tick: func(c context.Context) error {
				n := tickCount.Add(1)
				ticks <- n
				switch n {
				case 1:
					rec := store.Record{ID: "KW-1", Ticket: tickets.Ticket{Key: "KW-1", Repo: "demo"}}
					pool.SubmitFound(c, rec, nil, nil, poolTriagerFunc(func(context.Context, planner.Input) (orchestrator.Triage, error) {
						time.Sleep(10 * time.Millisecond)
						return orchestrator.Triage{Workable: true}, nil
					}))
				case 2:
					pool.Drain()
					rec := store.Record{ID: "KW-2", Ticket: tickets.Ticket{Key: "KW-2", Repo: "demo"}}
					pool.SubmitFound(c, rec, nil, nil, poolTriagerFunc(func(jobCtx context.Context, _ planner.Input) (orchestrator.Triage, error) {
						close(slowStarted)
						<-jobCtx.Done()
						time.Sleep(25 * time.Millisecond)
						close(slowExited)
						return orchestrator.Triage{}, jobCtx.Err()
					}))
				}
				return nil
			},
			interval: time.Hour,
			pool:     pool,
		})
	}()

	if first := <-ticks; first != 1 {
		t.Fatalf("first tick = %d, want 1", first)
	}
	select {
	case second := <-ticks:
		if second != 2 {
			t.Fatalf("second tick = %d, want 2", second)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("ModelPool Wake did not trigger a prompt second pass")
	}
	<-slowStarted
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("serveLoop() = %v", err)
	}
	select {
	case <-slowExited:
	default:
		t.Fatal("serveLoop returned before ModelPool background goroutines exited")
	}
}

func TestListHidesFinishedByDefaultAndShowsAllWithFlag(t *testing.T) {
	root := t.TempDir()
	flags := []string{"--state", filepath.Join(root, "own"), "--outputs", filepath.Join(root, "out"), "--queue", filepath.Join(root, "queue")}
	table := store.Dir{Root: filepath.Join(root, "own", "table")}
	now := time.Date(2026, 10, 16, 12, 0, 0, 0, time.UTC)

	recs := []store.Record{
		{ID: "KW-1", State: store.Found, Updated: now, Reason: "found"},
		{ID: "KW-2", State: store.Approval, Updated: now, Reason: "waiting approval"},
		{ID: "KW-3", State: store.Published, PR: 7, Updated: now, Reason: "open PR"},
		{ID: "KW-4", State: store.Merged, PR: 8, Updated: now, Reason: "merged"},
		{ID: "KW-5", State: store.Closed, Updated: now, Reason: "closed"},
		{ID: "KW-6", State: store.Declined, Updated: now, Reason: "declined"},
	}
	for _, r := range recs {
		if err := table.Put(r); err != nil {
			t.Fatal(err)
		}
	}

	out, code, err := printed(t, listCmd, flags...)
	if code != 0 || err != nil {
		t.Fatalf("listCmd = %d, %v", code, err)
	}
	for _, active := range []string{"KW-1", "KW-2", "KW-3"} {
		if !strings.Contains(out, active) {
			t.Errorf("default list missing active record %s:\n%s", active, out)
		}
	}
	for _, finished := range []string{"KW-4", "KW-5", "KW-6"} {
		if strings.Contains(out, finished) {
			t.Errorf("default list should hide terminal record %s:\n%s", finished, out)
		}
	}
	if !strings.Contains(out, "3 finished omitted (use --all to show)") {
		t.Errorf("default list missing omitted footer:\n%s", out)
	}

	allOut, code, err := printed(t, listCmd, append(flags, "--all")...)
	if code != 0 || err != nil {
		t.Fatalf("listCmd --all = %d, %v", code, err)
	}
	for _, r := range recs {
		if !strings.Contains(allOut, r.ID) {
			t.Errorf("list --all missing record %s:\n%s", r.ID, allOut)
		}
	}
	if strings.Contains(allOut, "finished omitted") {
		t.Errorf("list --all should not print omitted footer:\n%s", allOut)
	}
}

func TestListShowsRetryCooldown(t *testing.T) {
	fixed := time.Date(2026, 10, 16, 12, 0, 0, 0, time.UTC)
	if got := cooldownListNote(store.Record{State: store.Queued, RetryAfter: fixed.Add(30 * time.Second), Reason: "agy exited 1"}, fixed); got != "retrying in 30s (agy exited 1)" {
		t.Fatalf("cooldownListNote = %q", got)
	}
	if got := cooldownListNote(store.Record{State: store.Queued, RetryAfter: fixed.Add(2 * time.Minute)}, fixed); got != "retrying in 2m" {
		t.Fatalf("cooldownListNote(no reason) = %q", got)
	}
	if got := cooldownListNote(store.Record{State: store.Queued, RetryAfter: fixed.Add(-time.Second), Reason: "old"}, fixed); got != "" {
		t.Fatalf("cooldownListNote(expired) = %q, want empty", got)
	}

	root := t.TempDir()
	flags := []string{"--state", filepath.Join(root, "own"), "--outputs", filepath.Join(root, "out"), "--queue", filepath.Join(root, "queue")}
	table := store.Dir{Root: filepath.Join(root, "own", "table")}
	nowAt := time.Now().UTC()
	recs := []store.Record{
		{ID: "KW-1", State: store.Queued, Updated: nowAt, RetryAfter: nowAt.Add(10 * time.Minute), Reason: "agy exited 1: failed\x1b[31m to start"},
		{ID: "KW-2", State: store.Published, PR: 7, Updated: nowAt, RetryAfter: nowAt.Add(15 * time.Minute), Reason: "fix failed"},
	}
	for _, r := range recs {
		if err := table.Put(r); err != nil {
			t.Fatal(err)
		}
	}

	out, code, err := printed(t, listCmd, flags...)
	if code != 0 || err != nil {
		t.Fatalf("listCmd = %d, %v", code, err)
	}
	if strings.Contains(out, "\x1b") {
		t.Errorf("listCmd output kept control escape sequence:\n%q", out)
	}
	for _, want := range []string{"KW-1", "retrying in ", "failed[31m to start", "KW-2", "(fix failed)"} {
		if !strings.Contains(out, want) {
			t.Errorf("listCmd output missing %q:\n%s", want, out)
		}
	}
}

func TestListUsesHonestLiveDisplayStates(t *testing.T) {
	root := t.TempDir()
	own := filepath.Join(root, "own")
	outRoot := filepath.Join(root, "out")
	qDir := filepath.Join(root, "queue")
	flags := []string{"--state", own, "--outputs", outRoot, "--queue", qDir}

	table := store.Dir{Root: filepath.Join(own, "table")}
	nowAt := time.Now().UTC()
	seq := nowAt
	qd := queue.Dir{
		Root: qDir,
		Now: func() time.Time {
			seq = seq.Add(time.Second)
			return seq
		},
	}

	// Seed pending/claimed queue tasks and progress snapshots.
	tRun := task.Task{ID: "kw-run", Repo: "repo"}
	tFix := task.Task{ID: "kw-fix-r1", Repo: "repo", Kind: task.KindResolve}
	tStale := task.Task{ID: "kw-stale", Repo: "repo"}
	tWait := task.Task{ID: "kw-wait", Repo: "repo"}
	for _, tk := range []task.Task{tRun, tFix, tStale, tWait} {
		if err := qd.Push(tk); err != nil {
			t.Fatal(err)
		}
	}
	for range 3 {
		if _, _, ok, err := qd.Claim(); err != nil || !ok {
			t.Fatalf("Claim() = ok=%v, err=%v", ok, err)
		}
	}
	// Backdate kw-stale's claim past queue.ClaimLapse so it simulates a crashed worker.
	staleTime := nowAt.Add(-queue.ClaimLapse - time.Minute)
	claimedEntries, err := os.ReadDir(filepath.Join(qDir, "claimed"))
	if err != nil {
		t.Fatal(err)
	}
	for _, ent := range claimedEntries {
		if strings.HasSuffix(ent.Name(), "-kw-stale.json") {
			if err := os.Chtimes(filepath.Join(qDir, "claimed", ent.Name()), staleTime, staleTime); err != nil {
				t.Fatal(err)
			}
		}
	}
	// Write a live plan progress snapshot for KW-TRIAGE and KW-PLAN, and run progress for KW-LIVE and KW-STALE.
	plansDir := filepath.Join(outRoot, "plans")
	if err := os.MkdirAll(plansDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(plansDir, "kw-hydrate.progress.json"), []byte(`{"record_id":"KW-HYDRATE","stage":"hydrating"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(plansDir, "kw-rehydrate.progress.json"), []byte(`{"record_id":"KW-REHYDRATE","stage":"hydrate"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(plansDir, "kw-triage.progress.json"), []byte(`{"record_id":"KW-TRIAGE","stage":"triaging"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(plansDir, "kw-plan.progress.json"), []byte(`{"record_id":"KW-PLAN","stage":"planning"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, tid := range []string{"kw-live", "kw-stale"} {
		outDir := layout.Layout{State: outRoot}.For(tid).Out
		if err := os.MkdirAll(outDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(outDir, "progress.json"), []byte(`{"task_id":"`+tid+`","stage":"agent"}`), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	recs := []store.Record{
		{ID: "KW-RUN", State: store.Queued, Task: tRun, Updated: nowAt, Reason: "queued"},
		{ID: "KW-LIVE", State: store.Queued, Task: task.Task{ID: "kw-live", Repo: "repo"}, Updated: nowAt, Reason: "queued"},
		{ID: "KW-STALE", State: store.Queued, Task: tStale, Updated: nowAt, Reason: "queued"},
		{ID: "KW-WAIT", State: store.Queued, Task: tWait, Updated: nowAt, Reason: "queued"},
		{ID: "KW-FIX", State: store.Fixing, Task: tFix, PR: 7, Updated: nowAt, Reason: "fixing"},
		{ID: "KW-HYDRATE", State: store.Found, Updated: nowAt, Reason: "found"},
		{ID: "KW-REHYDRATE", State: store.Triaged, Updated: nowAt, Reason: "triaged"},
		{ID: "KW-TRIAGE", State: store.Found, Updated: nowAt, Reason: "found"},
		{ID: "KW-IDLE", State: store.Found, Updated: nowAt, Reason: "found"},
		{ID: "KW-PLAN", State: store.Triaged, Updated: nowAt, Reason: "triaged"},
	}
	for _, r := range recs {
		if err := table.Put(r); err != nil {
			t.Fatal(err)
		}
	}

	out, code, err := printed(t, listCmd, flags...)
	if code != 0 || err != nil {
		t.Fatalf("listCmd = %d, %v", code, err)
	}
	lines := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		if fields := strings.Fields(line); len(fields) >= 2 {
			lines[fields[0]] = fields[1]
		}
	}
	for id, want := range map[string]string{
		"KW-RUN":       "running",
		"KW-LIVE":      "running",
		"KW-STALE":     "queued",
		"KW-WAIT":      "queued",
		"KW-FIX":       "fixing",
		"KW-HYDRATE":   "hydrating",
		"KW-REHYDRATE": "hydrating",
		"KW-TRIAGE":    "triaging",
		"KW-IDLE":      "found",
		"KW-PLAN":      "planning",
	} {
		if got := lines[id]; got != want {
			t.Errorf("%s display state = %q, want %q\nfull output:\n%s", id, got, want, out)
		}
	}

	// Pausing keeps claimed tasks running while idle/stage work shows raw persisted states.
	if err := qd.Pause(); err != nil {
		t.Fatal(err)
	}
	pausedOut, code, err := printed(t, listCmd, flags...)
	if code != 0 || err != nil {
		t.Fatalf("paused listCmd = %d, %v", code, err)
	}
	pausedLines := map[string]string{}
	for _, line := range strings.Split(pausedOut, "\n") {
		if fields := strings.Fields(line); len(fields) >= 2 {
			pausedLines[fields[0]] = fields[1]
		}
	}
	for id, want := range map[string]string{
		"KW-RUN":       "running",
		"KW-LIVE":      "queued",
		"KW-STALE":     "queued",
		"KW-HYDRATE":   "found",
		"KW-REHYDRATE": "triaged",
		"KW-TRIAGE":    "found",
		"KW-PLAN":      "triaged",
	} {
		if got := pausedLines[id]; got != want {
			t.Errorf("paused %s display state = %q, want %q\nfull output:\n%s", id, got, want, pausedOut)
		}
	}
}
