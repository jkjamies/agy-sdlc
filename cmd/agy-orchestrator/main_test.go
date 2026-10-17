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
	"syscall"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/app"
	"github.com/jkjamies/agy-sdlc/internal/models"
	"github.com/jkjamies/agy-sdlc/internal/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/store"
	"github.com/jkjamies/agy-sdlc/internal/tickets"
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
	c, err := loadConfig(writeFile(t, "o.json", `{"jira":{"base_url":"https://x.atlassian.net","email":"e","token_file":"t","projects":{"KW":{"repos":["x"]}},"cloud_id":"`+id+`"}}`, 0o600))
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
	_, err := loadConfig(writeFile(t, "o.json", `{"jira":{"base_url":"https://x.atlassian.net","email":"e","token_file":"t","projects":{"KW":{"repos":["x"]}},"cloud_id":"`+pasted+`"}}`, 0o600))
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
		"jira, a bad cloud ID":     `{"jira":{"base_url":"https://x.atlassian.net","email":"e","token_file":"t","projects":{"KW":{"repos":["x"]}},"cloud_id":"../../x"}}`,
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
		return `{"jira": {"base_url": "https://x.atlassian.net", "email": "` + email + `", "token_file": "` + token + `", "projects": {"KW": {"repos": ["kodalitywasm"]}}}}`
	}
	path := writeFile(t, "o.json", body("me@x.com"), 0o600)
	c, err := loadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	build := sources(path, c, app.Config{}, func(string) (repoconfig.Config, error) { return repoconfig.Config{}, nil })
	srcs, err := build(context.Background())
	if err != nil || len(srcs) != 1 {
		t.Fatalf("sources() = %v, %v", srcs, err)
	}
	j, ok := srcs[0].(*tickets.Jira)
	// base64("me@x.com:tok")
	if !ok || j.Auth != "Basic bWVAeC5jb206dG9r" || !slices.Equal(j.Projects["KW"].Repos, []string{"kodalitywasm"}) || j.Label != "AGY" {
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
	flags := []string{"--state", filepath.Join(root, "own"), "--outputs", filepath.Join(root, "out")}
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
	// Without models there is no kind or risk to judge, so no approval step.
	if (config{}).needsApproval() != nil {
		t.Fatal("approval without models must be off unless asked for")
	}
	withModels := config{Models: &models.Config{Provider: "ollama", Fast: "a", Strong: "b"}}
	needs := withModels.needsApproval()
	// A ticket can talk triage into any kind and risk, so nothing skips
	// approval unless the owner lists it.
	if needs == nil || !needs(rec("docs", "low")) || !needs(rec("deps", "low")) || !needs(rec("feature", "high")) {
		t.Fatal("with models and no skip list, everything waits for approval")
	}
	off := false
	withModels.Approval.Required = &off
	if withModels.needsApproval() != nil {
		t.Fatal("required: false must turn approval off")
	}
	on := true
	custom := config{Approval: approval{Required: &on, Skip: []string{" Feature:Low "}}}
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
	go func() {
		if resp, err := http.DefaultClient.Do(req); err == nil {
			resp.Body.Close()
		}
	}()
	<-inFlight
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
	e := &env{orchPath: writeFile(t, "o.json", `{"github":[{"repo":"x"}]}`, 0o600)}
	if got, err := e.configSecrets(); err != nil || len(got) != 0 {
		t.Fatalf("configSecrets() = %q, %v with no Jira", got, err)
	}
	// Jira set up since serve started, as the page saves it or by hand,
	// with its token outside the secrets folder.
	body := `{"github":[{"repo":"x"}],"jira":{"base_url":"https://x.atlassian.net","email":"me@x.com","token_file":"/Volumes/keys/jira","projects":{"KW":{"repos":["x"]}}}}`
	if err := os.WriteFile(e.orchPath, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := e.configSecrets(); err != nil || !slices.Equal(got, []string{"/Volumes/keys/jira"}) {
		t.Fatalf("configSecrets() = %q, %v; want the token named now", got, err)
	}
	// A config that can't be read fails the task rather than leave a
	// secret unnamed.
	if err := os.WriteFile(e.orchPath, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := e.configSecrets(); err == nil {
		t.Fatal("configSecrets() of a broken config = nil error")
	}
}

func TestAJiraProjectOfSeveralReposLoadsAndIsChecked(t *testing.T) {
	jira := func(projects string) string {
		return `{"jira":{"base_url":"https://x.atlassian.net","email":"e","token_file":"t","projects":` + projects + `}}`
	}
	c, err := loadConfig(writeFile(t, "o.json", jira(`{"KW":{"repos":["kodalitywasm"]},"MOB":{"repos":["android-app","ios-app"],"components":{"Android":"android-app"}}}`), 0o600))
	if err != nil {
		t.Fatal(err)
	}
	if mob := c.Jira.Projects["MOB"]; len(mob.Repos) != 2 || mob.Components["Android"] != "android-app" || !slices.Equal(c.Jira.Projects["KW"].Repos, []string{"kodalitywasm"}) {
		t.Fatalf("projects = %+v", c.Jira.Projects)
	}
	if got := c.repoNames(); !slices.Equal(got, []string{"kodalitywasm", "android-app", "ios-app"}) {
		t.Fatalf("repoNames() = %q; doctor checks every repo a project names", got)
	}
	for name, projects := range map[string]string{
		"a component to a repo it doesn't name": `{"MOB":{"repos":["a"],"components":{"X":"b"}}}`,
		"no repos":                              `{"MOB":{"repos":[]}}`,
		"a repo that can't be a config's name":  `{"MOB":{"repos":["a/../b"]}}`,
		"a key that isn't a project's":          `{"k w":{"repos":["a"]}}`,
		"a misspelt key":                        `{"MOB":{"repo":["a"]}}`,
	} {
		if _, err := loadConfig(writeFile(t, "o.json", jira(projects), 0o600)); err == nil {
			t.Errorf("%s: loadConfig() took it", name)
		}
	}
}

func TestAJiraProjectWrittenAsARepoNameSaysWhatToWriteInstead(t *testing.T) {
	// The shape a config had before a project could name several repos, as
	// one installed from source before then still does: loadConfig says the
	// fix, so doctor, serve and start all say it.
	body := `{"jira":{"base_url":"https://x.atlassian.net","email":"e","token_file":"t","projects":{"MOB":{"repos":["ios-app"]},"KW":"kodalitywasm"}}}`
	_, err := loadConfig(writeFile(t, "o.json", body, 0o600))
	want := `jira.projects.KW is "kodalitywasm", a single repo's name; write {"repos": ["kodalitywasm"]} instead`
	if err == nil || err.Error() != want {
		t.Fatalf("loadConfig() = %v, want %q", err, want)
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
	if found, err := off.Find(context.Background()); err != nil || len(found) != 0 || stub.finds != 0 {
		t.Fatalf("an off source found %v, %v", found, err)
	}
	if tk, ok, err := off.Get(context.Background(), "S-1"); err != nil || !ok || tk.Key != "S-1" || stub.gets != 1 || off.Name() != "stub" {
		t.Fatalf("an off source's Get = %+v, %v, %v", tk, ok, err)
	}
	// Jira, off, is still built, wrapped; and taking says no source takes.
	token := writeFile(t, "jira-token", "tok", 0o600)
	path := writeFile(t, "o.json", `{"jira": {"base_url": "https://x.atlassian.net", "email": "me@x.com", "token_file": "`+token+`", "projects": {"KW": {"repos": ["kw"]}}, "off": true}}`, 0o600)
	c, err := loadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if c.taking() {
		t.Error("a config whose only source is off is taking tickets")
	}
	srcs, err := sources(path, c, app.Config{}, func(string) (repoconfig.Config, error) { return repoconfig.Config{}, nil })(context.Background())
	if err != nil || len(srcs) != 1 {
		t.Fatalf("sources() = %v, %v", srcs, err)
	}
	if o, ok := srcs[0].(offSource); !ok || o.Name() != "jira" {
		t.Fatalf("an off Jira = %#v", srcs[0])
	}
	// An off source that can't be built goes unsaid: no new tickets were
	// to come from it.
	if err := os.WriteFile(path, []byte(`{"github": [{"repo": "gone", "off": true}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	c, _ = loadConfig(path)
	missing := func(string) (repoconfig.Config, error) { return repoconfig.Config{}, os.ErrNotExist }
	if srcs, err := sources(path, c, app.Config{}, missing)(context.Background()); err != nil || len(srcs) != 0 {
		t.Errorf("an off repo whose config is gone = %v, %v", srcs, err)
	}
	if err := os.WriteFile(path, []byte(`{"github": [{"repo": "gone"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := sources(path, c, app.Config{}, missing)(context.Background()); err == nil {
		t.Error("an on repo whose config is gone went unsaid")
	}
}
