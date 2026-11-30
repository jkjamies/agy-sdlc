package page

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/tickets"
	"github.com/jkjamies/agy-sdlc/internal/platform/queue"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

const (
	testKey  = "k3y-0123456789abcdefghijklmnopqrstuvwxyzABCD"
	testAddr = "127.0.0.1:8249"
)

var now = time.Date(2026, 10, 15, 9, 0, 0, 0, time.UTC)

func record(id string, state store.State, title, reason string) store.Record {
	return store.Record{
		ID: id, State: state, Reason: reason,
		Ticket:  tickets.Ticket{Key: id, Title: title, Repo: "kodalitywasm", URL: "https://example.atlassian.net/browse/" + id},
		Task:    task.Task{ID: id},
		Created: now.Add(-2 * time.Hour), Updated: now.Add(-time.Hour),
		History: []store.Event{{At: now.Add(-2 * time.Hour), To: store.Found, Why: "found"}, {At: now.Add(-time.Hour), From: store.Found, To: state, Why: reason}},
	}
}

type fixture struct {
	page  *Page
	recs  []store.Record
	snap  queue.Snapshot
	acted []Action
	said  string
	err   error
}

func newFixture() *fixture {
	f := &fixture{said: "done"}
	f.page = &Page{
		Key: testKey, Addr: testAddr,
		Records: func() ([]store.Record, error) { return f.recs, nil },
		Queue:   func() (queue.Snapshot, error) { return f.snap, nil },
		Passes: func() Passes {
			return Passes{Every: 2 * time.Minute, Last: now.Add(-3 * time.Minute), Took: 14 * time.Second}
		},
		Act: func(_ context.Context, a Action) (string, error) {
			f.acted = append(f.acted, a)
			return f.said, f.err
		},
		Now: func() time.Time { return now },
	}
	return f
}

func (f *fixture) get(t *testing.T, path string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(http.MethodGet, "http://"+testAddr+path, nil)
	w := httptest.NewRecorder()
	f.page.ServeHTTP(w, r)
	return w
}

func (f *fixture) post(t *testing.T, path string, form url.Values, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, "http://"+testAddr+path, strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Origin", originUnder(f.policy(t), "http://"+testAddr))
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	for k, v := range headers {
		if v == "" {
			r.Header.Del(k)
		} else {
			r.Header.Set(k, v)
		}
	}
	w := httptest.NewRecorder()
	f.page.ServeHTTP(w, r)
	return w
}

var (
	metaTag  = regexp.MustCompile(`(?is)<meta\b[^>]*>`)
	metaAttr = regexp.MustCompile(`(?is)(?:^|[\s/])(name|content)\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s"'=<>` + "`" + `]+))`)
)

// metaReferrers are the referrer policies a page's HTML sets, in order, in
// its <meta name="referrer"> tags, however a tag writes its attributes:
// in either order, quoted either way or not at all, in any case.
func metaReferrers(body string) []string {
	var out []string
	for _, tag := range metaTag.FindAllString(body, -1) {
		var name, content string
		for _, a := range metaAttr.FindAllStringSubmatch(tag, -1) {
			v := strings.TrimSpace(a[2] + a[3] + a[4])
			if strings.EqualFold(a[1], "name") {
				name = v
			} else {
				content = v
			}
		}
		if strings.EqualFold(name, "referrer") {
			out = append(out, content)
		}
	}
	return out
}

// policy is the referrer policy a browser applies to the page's own forms:
// the Referrer-Policy the page answers with, unless its HTML sets one in a
// <meta name="referrer">, which a browser takes in the header's place.
func (f *fixture) policy(t *testing.T) string {
	t.Helper()
	w := f.get(t, "/"+testKey+"/")
	policy := w.Header().Get("Referrer-Policy")
	if set := metaReferrers(w.Body.String()); len(set) > 0 {
		policy = set[len(set)-1]
	}
	return policy
}

// originUnder is the Origin a browser sends with a form's POST from a page
// at origin to that same origin, under the page's Referrer-Policy, as the
// Fetch standard has it: null under no-referrer, and origin itself under
// every other policy, for a page served over plain http, as this one is.
func originUnder(policy, origin string) string {
	if policy == "no-referrer" {
		return "null"
	}
	return origin
}
