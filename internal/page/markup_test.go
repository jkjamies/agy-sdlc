package page

import (
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/queue"
	"github.com/jkjamies/agy-sdlc/internal/store"
)

// everyPage renders each of the page's templates, through the handler, in
// the states that change their markup most.
func everyPage(t *testing.T) map[string]string {
	t.Helper()
	f := newFixture()
	asked := record("KW-1", store.Approval, "Add a sitemap", "waiting for the owner's approval")
	asked.AskedAt, asked.Plan = now.Add(-30*time.Minute), "1. Add lastmod\n2. Test it"
	stuck := record("KW-3", store.Waiting, "Stuck", "the checks kept failing")
	running := record("KW-5", store.Queued, "Running now", "queued for the worker")
	published := record("KW-7", store.Published, "Open", "pull request opened")
	published.PR, published.PRURL = 57, "https://github.com/jkjamies/KodalityWasm/pull/57"
	declined := record("KW-8", store.Declined, "Declined", "not workable")
	f.recs = []store.Record{asked, stuck, running, published, declined}
	f.snap = queue.Snapshot{Claimed: []queue.Entry{{TaskID: "kw-5", Since: now}}, Done: []queue.Entry{{TaskID: "kw-7", Since: now}}}
	s := &setupFake{
		state: SetupState{
			GitHub: GitHubState{Login: "jkjamies", Owner: "jkjamies", Renews: now.Add(time.Hour), Lasts: now.Add(30 * 24 * time.Hour)},
			Jira:   JiraState{Site: "https://acme.atlassian.net", Email: "me@acme.com", Projects: "KW=kodalitywasm", HasToken: true},
			Repos: []RepoState{{Name: "kodalitywasm", CloneURL: "git@github.com:jkjamies/KodalityWasm.git", Base: "main",
				Checks: []string{"test: npm test"}, Tickets: true, Sandboxed: true, Problem: "a <b>problem</b>"}},
			Notify: true, Restart: true,
		},
		repos: []Installed{{FullName: "jkjamies/KodalityWasm", Config: "kodalitywasm"}, {FullName: "jkjamies/agy-sdlc"}},
		file:  FileView{Title: "kodalitywasm's repo config", Path: "/home/me/.agy-sdlc/repos/kodalitywasm.json", Content: `{"name": "kodalitywasm"}`},
		checks: []Check{{Status: "ok", Name: "git", Detail: "/usr/bin/git"}, {Status: "warn", Name: "login", Detail: "ends soon", Fix: "log in again"},
			{Status: "fail", Name: "agy permissions", Detail: "a trusted workspace holds the work root", Fix: "remove it"}},
	}
	f.withSetup(s, true)
	key := "/" + testKey + "/"
	pages := map[string]string{
		"status": f.get(t, key).Body.String(),
		"record": f.get(t, key+"record/KW-1").Body.String(),
		"setup":  f.get(t, key+"setup").Body.String(),
		"repos":  f.get(t, key+"setup/repos").Body.String(),
		"doctor": f.post(t, key+"setup/doctor", nil, nil).Body.String(),
		"edit":   f.get(t, key+"setup/edit?kind=repo&name=kodalitywasm").Body.String(),
	}
	for _, l := range []LoginState{{Status: "waiting", Code: "WDJB-MJHT", URL: "https://github.com/login/device", Expires: now}, {Status: "done", Login: "jkjamies"},
		{Status: "failed", Problem: "expired"}, {}} {
		s.login = l
		pages["login "+l.Status] = f.get(t, key+"setup/login").Body.String()
	}
	pages["restart"] = f.post(t, key+"setup/restart", nil, nil).Body.String()
	pages["stop"] = f.post(t, key+"setup/stop", nil, nil).Body.String()
	f.page.Passes = func() Passes {
		return Passes{Every: 2 * time.Minute, Untaken: "Nothing is taking tasks: <b>start</b> one."}
	}
	f.snap.Pending, f.snap.Claimed = []queue.Entry{{TaskID: "kw-6", Since: now}}, nil
	pages["status untaken"] = f.get(t, key).Body.String()
	f.snap.Paused = true
	pages["status paused"] = f.get(t, key).Body.String()
	f.err = errors.New("KW-7 is published")
	pages["refused"] = f.post(t, key+"retry", url.Values{"id": {"KW-7"}}, nil).Body.String()
	for name, body := range pages {
		if !strings.Contains(body, "</html>") {
			t.Fatalf("%s didn't render:\n%s", name, body)
		}
	}
	return pages
}

var (
	tagRE     = regexp.MustCompile(`<[a-zA-Z][^>]*>`)
	handlerRE = regexp.MustCompile(`(?i)\son[a-z]+\s*=`)
	styleRE   = regexp.MustCompile(`(?i)\sstyle\s*=`)
	linkRE    = regexp.MustCompile(`(?i)\s(?:href|src)\s*=\s*"([^"]*)"`)
	idRE      = regexp.MustCompile(`\sid="([^"]*)"`)
)

func TestNoPageSetsAReferrerPolicyOfItsOwn(t *testing.T) {
	// The header alone sets it. A <meta name="referrer"> takes the header's
	// place in a browser, and one saying no-referrer had every form posted
	// with Origin: null, which the page refuses as another page's.
	for name, body := range everyPage(t) {
		if set := metaReferrers(body); len(set) > 0 {
			t.Errorf("%s sets its own referrer policy: %q", name, set)
		}
	}
}

func TestNoPageRunsAScriptOrLoadsAnything(t *testing.T) {
	for name, body := range everyPage(t) {
		if strings.Contains(strings.ToLower(body), "<script") {
			t.Errorf("%s has a script", name)
		}
		// Text a ticket wrote is escaped, so only the page's own markup
		// makes tags.
		for _, tag := range tagRE.FindAllString(body, -1) {
			if handlerRE.MatchString(tag) {
				t.Errorf("%s has an event handler: %s", name, tag)
			}
			// The policy lets the page's own stylesheet in by its hash, and
			// no style attribute.
			if styleRE.MatchString(tag) {
				t.Errorf("%s has a style attribute: %s", name, tag)
			}
			for _, m := range linkRE.FindAllStringSubmatch(tag, -1) {
				if v := m[1]; !strings.HasPrefix(v, "#") && !strings.HasPrefix(v, "/"+testKey+"/") && !strings.HasPrefix(v, "https://") {
					t.Errorf("%s links to %q, which is neither on the page, nor the page's own, nor https", name, v)
				}
			}
		}
	}
}

func TestEveryFieldHasItsLabel(t *testing.T) {
	for name, body := range everyPage(t) {
		for _, tag := range tagRE.FindAllString(body, -1) {
			lower := strings.ToLower(tag)
			field := strings.HasPrefix(lower, "<input") || strings.HasPrefix(lower, "<textarea") || strings.HasPrefix(lower, "<select")
			if !field || strings.Contains(lower, `type="hidden"`) {
				continue
			}
			m := idRE.FindStringSubmatch(tag)
			if m == nil {
				t.Errorf("%s has a field with no id, so no label can name it: %s", name, tag)
				continue
			}
			if !strings.Contains(body, `<label for="`+m[1]+`"`) {
				t.Errorf("%s has no label for %q", name, m[1])
			}
			if !strings.Contains(tag, "aria-describedby=") {
				t.Errorf("%s: %q has no help text tied to it", name, m[1])
			}
		}
	}
}

func TestEveryPageCanBeUsedWithoutAMouse(t *testing.T) {
	for name, body := range everyPage(t) {
		if strings.Contains(body, "<h1>") && !strings.Contains(body, `<main id="content"`) {
			t.Errorf("%s has no main landmark", name)
		}
		// The pages with a bar of links let a keyboard skip past it.
		if strings.Contains(body, `class="bar"`) && !strings.Contains(body, `href="#content"`) {
			t.Errorf("%s has no skip link", name)
		}
		current := 0
		for _, tag := range tagRE.FindAllString(body, -1) {
			if strings.Contains(tag, `aria-current="page"`) {
				current++
			}
		}
		if current > 1 {
			t.Errorf("%s marks more than one view as current", name)
		}
	}
	pages := everyPage(t)
	for name, want := range map[string]string{"status": `href="/` + testKey + `/" aria-current="page"`, "setup": `/setup" aria-current="page"`} {
		if !strings.Contains(pages[name], want) {
			t.Errorf("%s doesn't mark itself as the current view", name)
		}
	}
	if !strings.Contains(pages["status"], "prefers-reduced-motion") {
		t.Error("the stylesheet doesn't honour reduced motion")
	}
	if code := newFixture().get(t, "/"+testKey+"/").Code; code != http.StatusOK {
		t.Fatalf("the page = %d", code)
	}
}
