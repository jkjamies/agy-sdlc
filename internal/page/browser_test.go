package page

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// chrome is a Chrome or Chromium to drive: AGY_CHROME, or one on the path,
// or the Mac's; "" when there is none.
func chrome() string {
	if p := os.Getenv("AGY_CHROME"); p != "" {
		return p
	}
	for _, name := range []string{"google-chrome", "google-chrome-stable", "chromium", "chromium-browser"} {
		if p, err := exec.LookPath(name); err == nil {
			return p
		}
	}
	if p := "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"; func() bool { _, err := os.Stat(p); return err == nil }() {
		return p
	}
	return ""
}

// TestEveryFormOfThePageWorksInABrowser drives a real browser at the page,
// since what a browser sends with a form is what the page's guards judge,
// and tests that build the request themselves can't say. Twice they
// didn't: under the page's no-referrer, from its header and then from a
// <meta> in its HTML, Chrome posted every form with Origin: null, and the
// page refused each as another page's.
func TestEveryFormOfThePageWorksInABrowser(t *testing.T) {
	browser := chrome()
	if os.Getenv("AGY_BROWSER_TESTS") == "0" {
		t.Skip("AGY_BROWSER_TESTS=0")
	}
	if browser == "" {
		if os.Getenv("AGY_BROWSER_TESTS") == "1" {
			t.Fatal("AGY_BROWSER_TESTS is set, but there is no Chrome here: install it, or set AGY_CHROME to one")
		}
		t.Skip("no Chrome here; CI runs this with AGY_BROWSER_TESTS=1")
	}
	f := newFixture()
	s := &setupFake{state: SetupState{
		GitHub: GitHubState{Login: "jkjamies", Owner: "jkjamies", ClientID: "Iv23li", CommitAuthor: "bot"},
		Jira:   JiraState{Site: "https://acme.atlassian.net", Email: "me@acme.com", Projects: "KW=kodalitywasm", HasToken: true},
		Repos:  []RepoState{{Name: "kodalitywasm", Base: "main"}},
		Agy:    AgyState{Settings: "/h/settings.json", Missing: []string{"write_file(/h/work/)"}},
		Notify: true, Restart: true,
	}, file: FileView{Title: "A config", Path: "/h/a.json", Content: "{}"}}
	f.withSetup(s, true)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f.page.Addr = ln.Addr().String()
	var mu sync.Mutex
	origins := map[string]string{}
	srv := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// ?probe=<action> serves the page as it is, its HTML and its
		// headers, but the script policy, with one line that clicks the
		// first button of the page's own form for <action>: a click, which
		// a form's checks and its submit event see, as a person's would.
		if action := r.URL.Query().Get("probe"); action != "" && r.Method == http.MethodGet {
			rec := httptest.NewRecorder()
			f.page.ServeHTTP(rec, r)
			for k, v := range rec.Header() {
				if k != "Content-Security-Policy" && k != "Content-Length" {
					w.Header()[k] = v
				}
			}
			form := `form[action="/` + testKey + `/` + action + `"]`
			if !strings.Contains(rec.Body.String(), `action="/`+testKey+`/`+action+`"`) {
				t.Errorf("the page has no form for %s", action)
			}
			w.WriteHeader(rec.Code)
			_, _ = w.Write([]byte(strings.Replace(rec.Body.String(), "</body>", `<script>document.querySelector('`+form+` button').click()</script></body>`, 1)))
			return
		}
		// The fakes are written under mu, and read under it below.
		mu.Lock()
		defer mu.Unlock()
		if r.Method == http.MethodPost {
			origins[strings.TrimPrefix(r.URL.Path, "/"+testKey+"/")] = r.Header.Get("Origin")
		}
		f.page.ServeHTTP(w, r)
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	base := "http://" + f.page.Addr + "/" + testKey + "/"
	for _, c := range []struct {
		page, action string
		done         func() bool
	}{
		{"", "pause", func() bool { return len(f.acted) == 1 && f.acted[0].Kind == "pause" }},
		{"setup", "setup/notify", func() bool { return s.notified == 1 }},
		{"setup", "setup/jira", func() bool { return len(s.jira) == 1 && !s.saved[0] }},
		{"setup", "setup/jira-on", func() bool { return len(s.jiraOn) == 1 && !s.jiraOn[0] }},
		{"setup", "setup/tickets", func() bool { return len(s.tickets) == 1 }},
		{"setup", "setup/app", func() bool { return len(s.apps) == 1 }},
		{"setup", "setup/agy", func() bool { return s.agy == 1 }},
		{"setup", "setup/login", func() bool { return s.started == 1 }},
		{"setup", "setup/doctor", func() bool { return s.doctors == 1 }},
		{"setup", "setup/restart", func() bool { return s.restarts == 1 }},
		{"setup", "setup/stop", func() bool { return s.stops == 1 }},
		{"setup/edit?kind=repo&name=kodalitywasm", "setup/edit", func() bool { return len(s.edits) == 1 }},
	} {
		url := base + c.page
		if strings.Contains(url, "?") {
			url += "&probe=" + c.action
		} else {
			url += "?probe=" + c.action
		}
		args := []string{"--headless=new", "--disable-gpu", "--no-first-run", "--no-default-browser-check",
			"--user-data-dir=" + t.TempDir(), "--virtual-time-budget=5000", "--dump-dom", url}
		if runtime.GOOS == "linux" {
			// CI's runners give Chrome no user namespaces for its sandbox.
			args = append([]string{"--no-sandbox"}, args...)
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		dom, err := exec.CommandContext(ctx, browser, args...).Output()
		cancel()
		if err != nil {
			t.Fatalf("%s: chrome: %v", c.action, err)
		}
		mu.Lock()
		origin, done := origins[c.action], c.done()
		mu.Unlock()
		if strings.Contains(string(dom), "an action must come from the page itself") || origin != "http://"+f.page.Addr || !done {
			t.Errorf("%s, as Chrome posts it from the page: Origin %q, done %v:\n%.600s", c.action, origin, done, dom)
		}
	}
}
