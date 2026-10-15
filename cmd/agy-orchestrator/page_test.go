package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/launchd"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator"
	"github.com/jkjamies/agy-sdlc/internal/page"
	"github.com/jkjamies/agy-sdlc/internal/queue"
	"github.com/jkjamies/agy-sdlc/internal/store"
	"github.com/jkjamies/agy-sdlc/internal/tickets"
)

func TestActionsRunBetweenPassesNeverDuringOne(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	started := make(chan struct{}, 4)
	release := make(chan struct{})
	var mu sync.Mutex
	var events []string
	note := func(s string) {
		mu.Lock()
		events = append(events, s)
		mu.Unlock()
	}
	tick := func(context.Context) error {
		note("pass")
		started <- struct{}{}
		<-release
		return nil
	}
	between := make(chan func() bool, 4)
	done := make(chan struct{})
	go func() {
		passes(ctx, tick, time.Hour, 50*time.Millisecond, 10*time.Millisecond, make(chan struct{}), between, func(error) {})
		close(done)
	}()
	<-started // the first pass, held
	between <- func() bool { note("action"); return true }
	time.Sleep(100 * time.Millisecond)
	mu.Lock()
	during := slices.Contains(events, "action")
	mu.Unlock()
	if during {
		t.Fatal("an action ran during a pass")
	}
	release <- struct{}{}
	// The action asked for a pass sooner, and gets one, long before the
	// hour.
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("an action that asked for a pass sooner got none")
	}
	close(release)
	cancel()
	<-done
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(events[:3], []string{"pass", "action", "pass"}) {
		t.Fatalf("events = %q; want the action between the passes", events)
	}
}

func TestAPausedQueueHoldsThePasses(t *testing.T) {
	q := queue.Dir{Root: t.TempDir()}
	s := &passStatus{p: page.Passes{Every: time.Minute}}
	ran := 0
	long := strings.Repeat("x", 2*maxErrorLine)
	var lines []string
	for i := 0; i < 2*maxErrorLines; i++ {
		lines = append(lines, "KW-1: \x1b[31m"+long)
	}
	tick := s.pass(q, func(context.Context) error {
		ran++
		if got := s.get(); !got.Running || got.Last.IsZero() {
			t.Errorf("during a pass, the status = %+v", got)
		}
		return errors.New(strings.Join(lines, "\n"))
	})
	if err := q.Pause(); err != nil {
		t.Fatal(err)
	}
	if err := tick(context.Background()); err != nil || ran != 0 {
		t.Fatalf("a paused pass ran %d times: %v", ran, err)
	}
	if err := q.Resume(); err != nil {
		t.Fatal(err)
	}
	if err := tick(context.Background()); err == nil || ran != 1 {
		t.Fatalf("after resume, the pass ran %d times: %v", ran, err)
	}
	got := s.get()
	if got.Running || len(got.Errors) != maxErrorLines {
		t.Fatalf("after a pass, the status = running %v, %d error lines", got.Running, len(got.Errors))
	}
	for _, l := range got.Errors {
		if strings.ContainsRune(l, '\x1b') || len(l) > maxErrorLine+len("…") {
			t.Fatalf("an error line wasn't bounded and made printable: %.80q", l)
		}
	}
}

// pageEnv is an orchestrator over sharedEnv's directories, its table with
// one record waiting for approval and one waiting for a person.
func pageEnv(t *testing.T) (*env, *orchestrator.Orchestrator, queue.Dir, store.Dir) {
	t.Helper()
	e, _ := sharedEnv(t)
	table := store.Dir{Root: filepath.Join(e.stateRoot, "table")}
	for _, r := range []store.Record{
		{ID: "KW-1", State: store.Approval, AskedAt: time.Now(), Ticket: tickets.Ticket{Key: "KW-1", URL: "https://x.atlassian.net/browse/KW-1", Repo: "demo"}},
		{ID: "KW-2", State: store.Waiting, Ticket: tickets.Ticket{Key: "KW-2", Repo: "demo"}},
	} {
		if err := table.Put(r); err != nil {
			t.Fatal(err)
		}
	}
	o := &orchestrator.Orchestrator{Table: table, Now: time.Now}
	return e, o, queue.Dir{Root: e.queueDir, Lock: e.queueLock}, table
}

func TestThePagesActionsChangeRecordsOnlyBetweenPasses(t *testing.T) {
	_, o, q, table := pageEnv(t)
	between := make(chan func() bool, 2)
	do := act(o, q, between)
	ctx := context.Background()
	// The passes, drained by hand: an action waits for them.
	drain := func() {
		select {
		case f := <-between:
			f()
		case <-time.After(5 * time.Second):
			t.Error("no action came to the passes")
		}
	}
	go drain()
	if said, err := do(ctx, page.Action{Kind: "retry", ID: "KW-2"}); err != nil || !strings.Contains(said, "starts over") {
		t.Fatalf("retry = %q, %v", said, err)
	}
	if r, _, _ := table.Get("KW-2"); r.State != store.Found {
		t.Fatalf("after retry, KW-2 is %s", r.State)
	}
	go drain()
	if said, err := do(ctx, page.Action{Kind: "approve", ID: "KW-1"}); err != nil || !strings.Contains(said, "approved") {
		t.Fatalf("approve = %q, %v", said, err)
	}
	if r, _, _ := table.Get("KW-1"); !r.ApprovedLocally || !strings.Contains(r.Reason, "on this machine") {
		t.Fatalf("after approve, KW-1 = %+v", r)
	}
	// What the orchestrator refuses, the page says.
	go drain()
	if _, err := do(ctx, page.Action{Kind: "approve", ID: "KW-2"}); err == nil || !strings.Contains(err.Error(), "only a record waiting for approval") {
		t.Fatalf("approving a record that isn't waiting = %v", err)
	}
	// A pass that runs long: the action says it waits, and applies after.
	saved := actionWait
	actionWait = 20 * time.Millisecond
	t.Cleanup(func() { actionWait = saved })
	rec, _, _ := table.Get("KW-2")
	rec.Move(store.Waiting, "stuck again", time.Now())
	if err := table.Put(rec); err != nil {
		t.Fatal(err)
	}
	if said, err := do(ctx, page.Action{Kind: "retry", ID: "KW-2"}); err != nil || !strings.Contains(said, "applies as soon as it ends") {
		t.Fatalf("retry during a long pass = %q, %v", said, err)
	}
	if r, _, _ := table.Get("KW-2"); r.State != store.Waiting {
		t.Fatal("an action applied during a pass")
	}
	drain()
	if r, _, _ := table.Get("KW-2"); r.State != store.Found {
		t.Fatalf("the waiting retry never applied: %s", r.State)
	}
	// Too many waiting, and the page says so rather than hang.
	between <- func() bool { return false }
	between <- func() bool { return false }
	if _, err := do(ctx, page.Action{Kind: "retry", ID: "KW-2"}); err == nil || !strings.Contains(err.Error(), "too many") {
		t.Fatalf("an action with the passes' hands full = %v", err)
	}
	<-between
	<-between
	if _, err := do(ctx, page.Action{Kind: "merge", ID: "KW-2"}); err == nil {
		t.Fatal("an unknown action was taken")
	}
}

func TestPauseAndResumeOnThePageApplyAtOnce(t *testing.T) {
	_, o, q, _ := pageEnv(t)
	between := make(chan func() bool, 1)
	do := act(o, q, between)
	if _, err := do(context.Background(), page.Action{Kind: "pause"}); err != nil {
		t.Fatal(err)
	}
	if _, paused, _ := q.Paused(); !paused {
		t.Fatal("pause didn't pause the queue")
	}
	if _, err := do(context.Background(), page.Action{Kind: "resume"}); err != nil {
		t.Fatal(err)
	}
	if _, paused, _ := q.Paused(); paused {
		t.Fatal("resume didn't lift the pause")
	}
	// And a pass is asked for, to start the work again at once.
	select {
	case f := <-between:
		if !f() {
			t.Fatal("resume's request doesn't ask for a pass")
		}
	default:
		t.Fatal("resume asked for no pass")
	}
}

func get(t *testing.T, url, host string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	if host != "" {
		req.Host = host
	}
	resp, err := (&http.Client{Transport: &http.Transport{Proxy: nil}}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestThePageOpensWithItsKeyAlone(t *testing.T) {
	e, o, q, _ := pageEnv(t)
	status := &passStatus{p: page.Passes{Every: time.Minute}}
	stop, err := e.startPage("127.0.0.1:0", o, q, status, make(chan func() bool, 1), nil)
	if err != nil {
		t.Fatal(err)
	}
	urlFile := filepath.Join(e.stateRoot, pageURLFile)
	link, err := readSecret(urlFile)
	if err != nil {
		t.Fatalf("the page's link: %v", err)
	}
	if !safeLink.MatchString(link) {
		t.Fatalf("the link %q isn't one openPage takes", link)
	}
	if code, body := get(t, link, ""); code != http.StatusOK || !strings.Contains(body, "KW-1") {
		t.Fatalf("GET the page = %d:\n%s", code, body)
	}
	base := strings.TrimSuffix(link, "/")
	base = base[:strings.LastIndex(base, "/")]
	if code, _ := get(t, base+"/", ""); code != http.StatusNotFound {
		t.Errorf("GET without the key = %d", code)
	}
	if code, _ := get(t, link, "localhost"+strings.TrimPrefix(base, "http://127.0.0.1")); code != http.StatusForbidden {
		t.Errorf("GET by another name for this machine = %d", code)
	}
	keyFile := filepath.Join(e.stateRoot, pageKeyFile)
	for _, f := range []string{urlFile, keyFile} {
		if info, err := os.Stat(f); err != nil || info.Mode().Perm() != 0o600 {
			t.Errorf("%s = %v, %v; want mode 600", f, info, err)
		}
	}
	stop()
	if _, err := os.Stat(urlFile); !os.IsNotExist(err) {
		t.Errorf("the link outlived the page: %v", err)
	}
	// A restart keeps the key, so a link the owner kept still opens it.
	key, _ := readSecret(keyFile)
	stop, err = e.startPage("127.0.0.1:0", o, q, status, make(chan func() bool, 1), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	if again, _ := readSecret(urlFile); !strings.HasSuffix(again, "/"+key+"/") {
		t.Errorf("a restart changed the key: %q", again)
	}
	// Anything but a loopback address and a port is refused.
	for _, addr := range []string{"0.0.0.0:0", ":8249", "localhost:8249", "192.168.1.2:8249", "127.0.0.1"} {
		if _, err := e.startPage(addr, o, q, status, nil, nil); err == nil {
			t.Errorf("the page listened on %q", addr)
		}
	}
	// A key other users could read is no key, nor one the page didn't make.
	if err := os.Chmod(keyFile, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := e.startPage("127.0.0.1:0", o, q, status, nil, nil); err == nil || !strings.Contains(err.Error(), "readable by other users") {
		t.Errorf("a readable key = %v", err)
	}
	for _, bad := range []string{"short", strings.Repeat("a/", 30), strings.Repeat("a", 42)} {
		if err := os.Remove(keyFile); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(keyFile, []byte(bad+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := e.startPage("127.0.0.1:0", o, q, status, nil, nil); err == nil || !strings.Contains(err.Error(), "isn't one it makes") {
			t.Errorf("the key %q = %v", bad, err)
		}
	}
}

func TestStartRunsServeUnderLaunchdAndOpensThePage(t *testing.T) {
	e, o, q, _ := pageEnv(t)
	if err := os.WriteFile(e.orchPath, []byte(`{"github": [{"repo": "demo"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	savedCtl, savedOpen, savedLock, savedPage := launchctl, openPage, lockWait, pageWait
	t.Cleanup(func() { launchctl, openPage, lockWait, pageWait = savedCtl, savedOpen, savedLock, savedPage })
	lockWait, pageWait = time.Second, 5*time.Second
	var calls [][]string
	var stopJob func()
	launchctl = func(argv []string) ([]byte, error) {
		calls = append(calls, argv)
		if argv[1] == "bootstrap" {
			// The job, as launchd would start it: the page comes up.
			var err error
			stopJob, err = e.startPage("127.0.0.1:0", o, q, &passStatus{}, make(chan func() bool, 1), nil)
			return nil, err
		}
		if argv[1] == "bootout" && stopJob == nil {
			return []byte("Boot-out failed: 3: No such process"), errors.New("exit status 3")
		}
		return nil, nil
	}
	var opened string
	openPage = func(link string) error { opened = link; return nil }
	flags, _, so := serveFlags("start")
	args := []string{"--orchestrator", e.orchPath, "--app", e.appPath, "--config", e.configDir, "--state", e.stateRoot,
		"--outputs", e.outputs, "--queue", e.queueDir, "--shared-user", "--work", "relative/work", "--every", "5m"}
	if err := flags.Parse(args); err != nil {
		t.Fatal(err)
	}
	code, err := start(e, flags, so, home, 501)
	if code != 0 || err != nil {
		t.Fatalf("start = %d, %v", code, err)
	}
	if stopJob != nil {
		defer stopJob()
	}
	plist := launchd.Path(home, jobLabel)
	if len(calls) != 2 || !slices.Equal(calls[0], launchd.Bootout(501, jobLabel)) || !slices.Equal(calls[1], launchd.Bootstrap(501, plist)) {
		t.Fatalf("launchctl calls = %q; want the old job stopped, then the new one started", calls)
	}
	b, err := os.ReadFile(plist)
	if err != nil {
		t.Fatal(err)
	}
	text := string(b)
	work, _ := filepath.Abs("relative/work")
	for _, want := range []string{"<string>serve</string>", "<string>--page</string>", "<string>" + defaultPage + "</string>",
		"<string>--work</string>", "<string>" + work + "</string>", "<string>--shared-user=true</string>", "<string>--every=5m0s</string>",
		"<string>" + e.configDir + "</string>", "<key>PATH</key>"} {
		if !strings.Contains(text, want) {
			t.Errorf("the job lacks %s:\n%s", want, text)
		}
	}
	if info, _ := os.Stat(plist); info.Mode().Perm() != 0o600 {
		t.Errorf("the job's file is mode %v", info.Mode().Perm())
	}
	if link, _ := readSecret(filepath.Join(e.stateRoot, pageURLFile)); opened == "" || opened != link {
		t.Errorf("opened %q; want the page's link, %q", opened, link)
	}
	// stop stops the job and keeps it from starting at login.
	stopJob()
	stopJob = nil
	calls = nil
	if code, err := stop(e, home, 501); code != 0 || err != nil {
		t.Fatalf("stop = %d, %v", code, err)
	}
	if len(calls) != 1 || calls[0][1] != "bootout" {
		t.Errorf("stop's launchctl calls = %q", calls)
	}
	if _, err := os.Stat(plist); !os.IsNotExist(err) {
		t.Errorf("the job's file outlived stop: %v", err)
	}
}

func TestStartRefusesWhatWouldFailUnderLaunchd(t *testing.T) {
	e, _, _, _ := pageEnv(t)
	savedCtl := launchctl
	t.Cleanup(func() { launchctl = savedCtl })
	launchctl = func(argv []string) ([]byte, error) {
		t.Errorf("launchctl %q ran for a start that must fail first", argv)
		return nil, nil
	}
	if err := os.WriteFile(e.orchPath, []byte(`{"github": [{"repo": "demo"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		args []string
		says string
	}{
		"a broken config":      {[]string{"--orchestrator", filepath.Join(t.TempDir(), "missing.json")}, "doctor says more"},
		"a page off this host": {[]string{"--page", "0.0.0.0:8249"}, "loopback"},
		"two ways to run":      {[]string{"--shared-user", "--worker-socket", "/tmp/x.sock"}, "give one"},
	} {
		flags, _, so := serveFlags("start")
		if err := flags.Parse(append([]string{"--state", e.stateRoot, "--outputs", e.outputs}, tc.args...)); err != nil {
			t.Fatal(err)
		}
		e2 := *e
		if name == "a broken config" {
			e2.orchPath = tc.args[1]
		}
		if code, err := start(&e2, flags, so, t.TempDir(), 501); code == 0 || err == nil || !strings.Contains(err.Error(), tc.says) {
			t.Errorf("start with %s = %d, %v; want it refused, saying %q", name, code, err, tc.says)
		}
	}
}

func TestServeArgsNameEveryPathAbsolutely(t *testing.T) {
	flags, _, _ := serveFlags("start")
	if err := flags.Parse([]string{"--config", "config/repos", "--github-login", "login.json", "--every", "3m", "--page", "127.0.0.1:9000"}); err != nil {
		t.Fatal(err)
	}
	args, err := serveArgs(flags, "127.0.0.1:9000")
	if err != nil {
		t.Fatal(err)
	}
	config, _ := filepath.Abs("config/repos")
	login, _ := filepath.Abs("login.json")
	for _, want := range [][]string{{"--config", config}, {"--github-login", login}, {"--page", "127.0.0.1:9000"}} {
		i := slices.Index(args, want[0])
		if i < 0 || i+1 >= len(args) || args[i+1] != want[1] {
			t.Errorf("serveArgs() = %q; want %s %s", args, want[0], want[1])
		}
	}
	if !slices.Contains(args, "--every=3m0s") || strings.Count(strings.Join(args, " "), "--page") != 1 {
		t.Errorf("serveArgs() = %q", args)
	}
	for _, name := range []string{"--orchestrator", "--app", "--state", "--outputs", "--queue"} {
		i := slices.Index(args, name)
		if i < 0 || !filepath.IsAbs(args[i+1]) {
			t.Errorf("serveArgs() = %q; want %s by its absolute path", args, name)
		}
	}
}

func TestPauseResumeAndTickByHand(t *testing.T) {
	e, _ := sharedEnv(t)
	flags := []string{"--queue", e.queueDir}
	if code, err := pauseCmd(flags); code != 0 || err != nil {
		t.Fatalf("pause = %d, %v", code, err)
	}
	if _, paused, _ := (queue.Dir{Root: e.queueDir}).Paused(); !paused {
		t.Fatal("pause didn't pause")
	}
	// A pass by hand waits too, before it builds anything.
	if code, err := tickCmd(append(flags, "--orchestrator", filepath.Join(t.TempDir(), "missing.json"))); code != 0 || err != nil {
		t.Fatalf("tick while paused = %d, %v", code, err)
	}
	if code, err := resumeCmd(flags); code != 0 || err != nil {
		t.Fatalf("resume = %d, %v", code, err)
	}
	if code, _ := tickCmd(append(flags, "--orchestrator", filepath.Join(t.TempDir(), "missing.json"))); code == 0 {
		t.Fatal("tick after resume didn't try to run")
	}
}

func TestThePageCommandOpensOnlyAPageThatAnswers(t *testing.T) {
	e, o, q, _ := pageEnv(t)
	flags := []string{"--state", e.stateRoot, "--outputs", e.outputs}
	if code, err := pageCmd(flags); code == 0 || err == nil || !strings.Contains(err.Error(), "isn't up") {
		t.Fatalf("page with no page = %d, %v", code, err)
	}
	stop, err := e.startPage("127.0.0.1:0", o, q, &passStatus{}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	saved := openPage
	t.Cleanup(func() { openPage = saved })
	var opened string
	openPage = func(link string) error { opened = link; return nil }
	if code, err := pageCmd(flags); code != 0 || err != nil || opened == "" {
		t.Fatalf("page = %d, %v, opened %q", code, err, opened)
	}
	// A link left by a page that stopped without removing it.
	link, _ := readSecret(filepath.Join(e.stateRoot, pageURLFile))
	stop()
	if err := writePrivate(filepath.Join(e.stateRoot, pageURLFile), link+"\n"); err != nil {
		t.Fatal(err)
	}
	if code, err := pageCmd(flags); code == 0 || err == nil || strings.Contains(err.Error(), strings.TrimSuffix(link[strings.LastIndex(strings.TrimSuffix(link, "/"), "/")+1:], "/")) {
		t.Fatalf("page of a stopped page = %d, %v; and the error must not carry the key", code, err)
	}
}
