package tickets

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

var ctx = context.Background()

type testStatusErr struct {
	code int
	msg  string
}

func (e testStatusErr) Error() string   { return e.msg }
func (e testStatusErr) HTTPStatus() int { return e.code }

// fakeGitHub answers GET with canned JSON per path and records every call.
type fakeGitHub struct {
	mu      sync.Mutex
	answers map[string]string
	errors  map[string]error
	calls   []string
	bodies  []map[string]any
}

func (f *fakeGitHub) Do(_ context.Context, method, path string, body, out any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, method+" "+path)
	m, _ := body.(map[string]any)
	f.bodies = append(f.bodies, m)
	if err := f.errors[method+" "+path]; err != nil {
		return err
	}
	if err := f.errors[path]; err != nil {
		return err
	}
	if a, ok := f.answers[path]; ok && out != nil {
		return json.Unmarshal([]byte(a), out)
	}
	return nil
}

func issue(n int, labels, assignees []string, extra string) string {
	var ls, as []string
	for _, l := range labels {
		ls = append(ls, fmt.Sprintf(`{"name":%q}`, l))
	}
	for _, a := range assignees {
		as = append(as, fmt.Sprintf(`{"login":%q}`, a))
	}
	return fmt.Sprintf(`{"number":%d,"title":"t%d","body":"b%d","html_url":"https://github.com/o/r/issues/%d","state":"open",
	  "updated_at":"2026-10-13T12:00:00Z","labels":[%s],"assignees":[%s]%s}`, n, n, n, n, strings.Join(ls, ","), strings.Join(as, ","), extra)
}

func newGitHub(f *fakeGitHub) GitHub {
	return GitHub{API: f, Owner: "o", Repository: "r", RepoConfig: "demo", Assignee: "jkjamies", Label: "AGY"}
}

func TestGitHubFindsQualifyingIssues(t *testing.T) {
	list := "[" + strings.Join([]string{
		issue(1, []string{"agy"}, []string{"jkjamies"}, ""),                            // the label in another case
		issue(2, []string{"bug"}, []string{"jkjamies"}, ""),                            // no trigger label
		issue(3, []string{"AGY"}, []string{"someone"}, ""),                             // someone else's
		issue(4, []string{"AGY"}, []string{"jkjamies"}, `,"pull_request":{"url":"x"}`), // a pull request
	}, ",") + "]"
	f := &fakeGitHub{answers: map[string]string{"/repos/o/r/issues?assignee=jkjamies&page=1&per_page=100&state=open": list}}
	got, err := newGitHub(f).Find(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Key != "o/r#1" || got[0].Repo != "demo" || got[0].Source != "github" || got[0].URL != "https://github.com/o/r/issues/1" {
		t.Fatalf("Find() = %+v", got)
	}
}

func TestGitHubPages(t *testing.T) {
	var page1 []string
	for n := 1; n <= ghPageSize; n++ {
		page1 = append(page1, issue(n, []string{"AGY"}, []string{"jkjamies"}, ""))
	}
	f := &fakeGitHub{answers: map[string]string{
		"/repos/o/r/issues?assignee=jkjamies&page=1&per_page=100&state=open": "[" + strings.Join(page1, ",") + "]",
		"/repos/o/r/issues?assignee=jkjamies&page=2&per_page=100&state=open": "[" + issue(101, []string{"AGY"}, []string{"jkjamies"}, "") + "]",
	}}
	got, err := newGitHub(f).Find(ctx)
	if err != nil || len(got) != 101 {
		t.Fatalf("Find() = %d tickets, %v", len(got), err)
	}
}

func TestGitHubGetCommentAndLink(t *testing.T) {
	f := &fakeGitHub{answers: map[string]string{
		"/repos/o/r/issues/7":          issue(7, []string{"AGY"}, []string{"jkjamies"}, ""),
		"/repos/o/r/issues/7/comments": `{"id":1,"created_at":"2026-10-13T12:01:00Z"}`,
	}}
	g := newGitHub(f)
	if tk, ok, err := g.Get(ctx, "o/r#7"); err != nil || !ok || tk.Title != "t7" {
		t.Fatalf("Get() = %+v, %v, %v", tk, ok, err)
	}
	if _, _, err := g.Get(ctx, "other/repo#7"); err == nil {
		t.Fatal("a key for another repository must be refused")
	}
	// A comment says when GitHub recorded it, by GitHub's clock.
	if at, err := g.Comment(ctx, "o/r#7", "hello"); err != nil || !at.Equal(time.Date(2026, 10, 13, 12, 1, 0, 0, time.UTC)) {
		t.Fatalf("Comment() = %v, %v", at, err)
	}
	if err := g.Link(ctx, "o/r#7", "KW-7: x", "https://github.com/o/r/pull/9"); err != nil {
		t.Fatal(err)
	}
	if f.calls[len(f.calls)-1] != "POST /repos/o/r/issues/7/comments" || f.bodies[len(f.bodies)-1]["body"] != "The agent opened https://github.com/o/r/pull/9." {
		t.Fatalf("calls = %v, body = %v; the link comment carries the URL alone", f.calls, f.bodies[len(f.bodies)-1])
	}
	calls := len(f.calls)
	for _, bad := range []string{"https://evil.example/o/r/pull/9", "https://github.com/o/r/pull/9 [click](https://evil.example)", "https://github.com/o/r/issues/9", "javascript:alert(1)"} {
		if err := g.Link(ctx, "o/r#7", "x", bad); err == nil {
			t.Errorf("Link(%q) was accepted", bad)
		}
	}
	if len(f.calls) != calls {
		t.Fatalf("calls = %v; a refused link must post nothing", f.calls[calls:])
	}
}

// jiraServer serves canned search pages in order and records requests.
type jiraServer struct {
	mu       sync.Mutex
	pages    []string
	requests []string
	auth     []string
}

func (j *jiraServer) start(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		j.mu.Lock()
		defer j.mu.Unlock()
		j.requests = append(j.requests, r.Method+" "+r.URL.Path+" "+string(b))
		j.auth = append(j.auth, r.Header.Get("Authorization"))
		switch {
		case r.URL.Path == "/rest/api/3/search/jql":
			if len(j.pages) == 0 {
				w.Write([]byte(`{"issues":[],"isLast":true}`))
				return
			}
			w.Write([]byte(j.pages[0]))
			j.pages = j.pages[1:]
		case r.URL.Path == "/rest/api/3/myself":
			w.Write([]byte(`{"accountId":"me"}`))
		case r.URL.Path == "/rest/api/3/issue/KW-404":
			http.Error(w, `{"errorMessages":["Issue does not exist"]}`, http.StatusNotFound)
		case r.URL.Path == "/rest/api/3/issue/KW-1/comment" && r.Method == "GET":
			// Newest first, as orderBy=-created asks.
			w.Write([]byte(`{"total":5,"comments":[
			  {"author":{"accountId":"me"},"created":"2026-10-13T12:07:00.000+0000","body":{"type":"doc","content":[{"type":"codeBlock","content":[{"type":"text","text":"/approve"}]}]}},
			  {"author":{"accountId":"me"},"updateAuthor":{"accountId":"other"},"created":"2026-10-13T12:06:00.000+0000","body":{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"/approve"}]}]}},
			  {"author":{"accountId":"me"},"updateAuthor":{"accountId":"me"},"created":"2026-10-13T12:05:00.000+0000","body":{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"/approve"}]}]}},
			  {"author":{"accountId":"other"},"created":"2026-10-13T12:04:00.000+0000","body":{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"/approve"}]}]}},
			  {"author":{"accountId":"me"},"created":"2026-10-13T11:00:00.000+0000","body":{"type":"doc","content":[]}}]}`))
		case r.URL.Path == "/rest/api/3/issue/KW-1/comment" && r.Method == "POST":
			w.Write([]byte(`{"id":"10001","created":"2026-10-13T12:01:00.000-0600"}`))
		case r.URL.Path == "/rest/api/3/issue/KW-1":
			w.Write([]byte(jiraIssueJSON("KW-1", "KW", []string{"AGY"}, "new")))
		case r.URL.Path == "/rest/api/3/issue/KW-9":
			w.Write([]byte(jiraIssueJSON("KW-9", "KW", []string{"AGY"}, "new", "someone-else")))
		default:
			w.Write([]byte(`{}`))
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func jiraIssueJSON(key, project string, labels []string, category string, assignee ...string) string {
	ls, _ := json.Marshal(labels)
	who := "me"
	if len(assignee) > 0 {
		who = assignee[0]
	}
	return fmt.Sprintf(`{"key":%q,"fields":{"summary":"Fix %s","labels":%s,"updated":"2026-10-13T12:00:00.000-0600",
	  "project":{"key":%q},"status":{"statusCategory":{"key":%q}},"assignee":{"accountId":%q},
	  "description":{"type":"doc","version":1,"content":[
	    {"type":"paragraph","content":[{"type":"text","text":"First line."},{"type":"hardBreak"},{"type":"text","text":"Second, see "},{"type":"inlineCard","attrs":{"url":"https://example.com/x"}}]},
	    {"type":"bulletList","content":[{"type":"listItem","content":[{"type":"paragraph","content":[{"type":"text","text":"one"}]}]},
	                                   {"type":"listItem","content":[{"type":"paragraph","content":[{"type":"mention","attrs":{"text":"@Alex"}}]}]}]}]}}}`,
		key, key, ls, project, category, who)
}

func newJira(url string) *Jira {
	return &Jira{BaseURL: url, Auth: "Basic c2VjcmV0", Projects: []string{"KW"}, Repos: []string{"kodalitywasm"}, Label: "AGY"}
}

func TestJiraFindsQualifyingIssuesAcrossPages(t *testing.T) {
	js := &jiraServer{pages: []string{
		`{"issues":[` + jiraIssueJSON("KW-1", "KW", []string{"Agy"}, "indeterminate") + `,` +
			jiraIssueJSON("KW-2", "KW", []string{"other"}, "new") + `,` +
			jiraIssueJSON("ZZ-3", "ZZ", []string{"AGY"}, "new") + `],"nextPageToken":"p2"}`,
		`{"issues":[` + jiraIssueJSON("KW-4", "KW", []string{"AGY"}, "new") + `,` +
			jiraIssueJSON("KW-5", "KW", []string{"AGY"}, "new", "someone-else") + `],"isLast":true}`,
	}}
	srv := js.start(t)
	got, err := newJira(srv.URL).Find(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Key != "KW-1" || got[1].Key != "KW-4" || got[0].Repo != "kodalitywasm" {
		t.Fatalf("Find() = %+v", got)
	}
	want := "First line.\nSecond, see https://example.com/x\n\n- one\n- @Alex"
	if got[0].Body != want {
		t.Fatalf("body = %q, want %q", got[0].Body, want)
	}
	if got[0].URL != srv.URL+"/browse/KW-1" || !strings.Contains(js.requests[2], `"nextPageToken":"p2"`) {
		t.Fatalf("url %q, requests %q", got[0].URL, js.requests)
	}
}

func TestAScopedTokenGoesThroughTheGatewayAndLinksTheSite(t *testing.T) {
	const id = "0123abcd-0123-4567-89ab-0123456789ab"
	js := &jiraServer{pages: []string{`{"issues":[` + jiraIssueJSON("KW-1", "KW", []string{"AGY"}, "new") + `],"isLast":true}`}}
	inner := js.start(t)
	// The gateway, which serves the site under its cloud ID.
	var mu sync.Mutex
	var paths []string
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		rest, ok := strings.CutPrefix(r.URL.Path, "/ex/jira/"+id+"/")
		if !ok {
			http.Error(w, "not under the cloud ID", http.StatusNotFound)
			return
		}
		r = r.Clone(r.Context())
		r.URL.Path = "/" + rest
		inner.Config.Handler.ServeHTTP(w, r)
	}))
	t.Cleanup(gateway.Close)
	// The site itself, which a token with scopes can't use.
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("a request went to the site, not the gateway: %s", r.URL.Path)
		http.Error(w, "no", http.StatusUnauthorized)
	}))
	t.Cleanup(site.Close)
	j := newJira(site.URL)
	j.API = gateway.URL + "/ex/jira/" + id
	got, err := j.Find(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].URL != site.URL+"/browse/KW-1" {
		t.Fatalf("Find() = %+v; the ticket links to the site", got)
	}
	// Every call goes there, under the cloud ID.
	if _, _, err := j.Get(ctx, "KW-9"); err != nil {
		t.Fatal(err)
	}
	if _, err := j.Comment(ctx, "KW-1", "hello"); err != nil {
		t.Fatal(err)
	}
	if _, err := j.Comments(ctx, "KW-1", time.Time{}); err != nil {
		t.Fatal(err)
	}
	if err := j.Link(ctx, "KW-1", "PR", "https://github.com/o/r/pull/1"); err != nil {
		t.Fatal(err)
	}
	if _, err := j.Myself(ctx); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(paths) < 6 {
		t.Fatalf("the gateway was asked %q", paths)
	}
	for _, p := range paths {
		if !strings.HasPrefix(p, "/ex/jira/"+id+"/rest/api/3/") {
			t.Errorf("a request went to %s, not under the cloud ID", p)
		}
	}
	if g := Gateway("0123abcd-0123-4567-89ab-0123456789ab"); g != "https://api.atlassian.com/ex/jira/0123abcd-0123-4567-89ab-0123456789ab" {
		t.Errorf("Gateway() = %q", g)
	}
	for id, ok := range map[string]bool{"0123abcd-0123-4567-89ab-0123456789ab": true, "0123ABCD-0123-4567-89ab-0123456789ab": false,
		"x/../../y": false, "": false, "0123abcd-0123-4567-89ab-0123456789ab/rest": false} {
		if CloudID.MatchString(id) != ok {
			t.Errorf("CloudID matches %q = %v, want %v", id, !ok, ok)
		}
	}
}

func TestJiraStopsWhenATokenRepeats(t *testing.T) {
	page := `{"issues":[],"nextPageToken":"same"}`
	js := &jiraServer{pages: []string{page, page, page, page}}
	srv := js.start(t)
	if _, err := newJira(srv.URL).Find(ctx); err == nil {
		t.Fatal("Find() with repeated nextPageToken = nil, want incomplete-scan error")
	}
	// One for the account, two for the pages.
	if len(js.requests) != 3 {
		t.Fatalf("%d requests; a repeated token must end the search", len(js.requests))
	}
}

func TestJiraCommentLinkAndErrors(t *testing.T) {
	js := &jiraServer{}
	srv := js.start(t)
	j := newJira(srv.URL)
	at, err := j.Comment(ctx, "KW-1", "line one\nline two")
	if err != nil || !at.Equal(time.Date(2026, 10, 13, 18, 1, 0, 0, time.UTC)) {
		t.Fatalf("Comment() = %v, %v; it must say when Jira recorded the comment", at, err)
	}
	if err := j.Link(ctx, "KW-1", "KW-1: Fix", "https://github.com/o/r/pull/9"); err != nil {
		t.Fatal(err)
	}
	if err := j.Link(ctx, "KW-1", "KW-1: Fix", "https://evil.example/pull/9"); err == nil || len(js.requests) != 2 {
		t.Fatalf("Link() = %v after %d requests; only a pull request URL may be linked", err, len(js.requests))
	}
	if !strings.Contains(js.requests[0], `"text":"line two"`) || !strings.Contains(js.requests[1], `"globalId":"https://github.com/o/r/pull/9"`) {
		t.Fatalf("requests = %v", js.requests)
	}
	if js.auth[0] != "Basic c2VjcmV0" {
		t.Fatalf("auth = %q", js.auth[0])
	}
	if j.Name() != "jira" || (GitHub{RepoConfig: "demo"}).Name() != "github:demo" {
		t.Fatalf("names = %q, %q", j.Name(), (GitHub{RepoConfig: "demo"}).Name())
	}
	for _, bad := range []string{"../../admin", "KW-1/../x", "kw-1"} {
		if _, err := j.Comment(ctx, bad, "x"); err == nil {
			t.Errorf("key %q was accepted by Comment", bad)
		}
		if _, _, err := j.Get(ctx, bad); err == nil {
			t.Errorf("key %q was accepted by Get", bad)
		}
		if _, err := j.Comments(ctx, bad, time.Time{}); err == nil {
			t.Errorf("key %q was accepted by Comments", bad)
		}
		if err := j.Link(ctx, bad, "t", "https://github.com/o/r/pull/9"); err == nil {
			t.Errorf("key %q was accepted by Link", bad)
		}
	}
	_, _, err = j.Get(ctx, "KW-404")
	if err == nil || !strings.Contains(err.Error(), "404") || strings.Contains(err.Error(), "c2VjcmV0") {
		t.Fatalf("Get() error = %v", err)
	}
}

func TestJiraRereadChecksTheAssignee(t *testing.T) {
	js := &jiraServer{}
	srv := js.start(t)
	_, ok, err := newJira(srv.URL).Get(ctx, "KW-9")
	if err != nil || ok {
		t.Fatalf("Get() = %v, %v; an issue reassigned away from the owner no longer qualifies", ok, err)
	}
}

func TestADFSkipsAttributesOfOddTypes(t *testing.T) {
	raw := []byte(`{"type":"doc","content":[{"type":"paragraph","content":[
	  {"type":"text","text":"Keep this."},{"type":"mention","attrs":{"text":42}},{"type":"inlineCard","attrs":{"url":["x"]}}]}]}`)
	if got := adfText(raw); got != "Keep this." {
		t.Fatalf("adfText() = %q; one odd attribute must not blank the description", got)
	}
}

func TestGitHubComments(t *testing.T) {
	f := &fakeGitHub{answers: map[string]string{
		"/repos/o/r/issues/7/comments?page=1&per_page=100&since=2026-10-13T12%3A00%3A00Z": `[
		  {"body":"/approve","created_at":"2026-10-13T12:05:00Z","updated_at":"2026-10-13T12:05:00Z","user":{"login":"JKJamies"},"performed_via_github_app":null},
		  {"body":"/approve","created_at":"2026-10-13T12:06:00Z","updated_at":"2026-10-13T12:06:00Z","user":{"login":"teammate"}},
		  {"body":"/approve","created_at":"2026-10-13T12:07:00Z","updated_at":"2026-10-13T12:09:00Z","user":{"login":"jkjamies"}},
		  {"body":"/approve","created_at":"2026-10-13T12:08:00Z","updated_at":"2026-10-13T12:08:00Z","user":{"login":"jkjamies"},"performed_via_github_app":{"slug":"some-app"}},
		  {"body":"edited later","created_at":"2026-10-13T11:00:00Z","updated_at":"2026-10-13T12:30:00Z","user":{"login":"jkjamies"}}]`,
	}}
	got, err := newGitHub(f).Comments(ctx, "o/r#7", time.Date(2026, 10, 13, 12, 0, 0, 0, time.UTC))
	if err != nil || len(got) != 4 {
		t.Fatalf("Comments() = %+v, %v; only comments made since count", got, err)
	}
	// The owner's own, unedited comment is the owner's. Another login's, an
	// edited one (GitHub doesn't say by whom) and one an app posted for the
	// owner are not.
	for i, want := range []bool{true, false, false, false} {
		if got[i].ByOwner != want {
			t.Errorf("comment %d: ByOwner = %v, want %v", i, got[i].ByOwner, want)
		}
	}

	// Zero since omits the since query parameter so GitHub never rejects 0001-01-01T00:00:00Z.
	fZero := &fakeGitHub{answers: map[string]string{
		"/repos/o/r/issues/7/comments?page=1&per_page=100": `[{"body":"hi","created_at":"2026-10-13T12:05:00Z","updated_at":"2026-10-13T12:05:00Z","user":{"login":"teammate"}}]`,
	}}
	gotZero, err := newGitHub(fZero).Comments(ctx, "o/r#7", time.Time{})
	if err != nil || len(gotZero) != 1 {
		t.Fatalf("Comments(zero since) = %+v, %v", gotZero, err)
	}
}

func TestGitHubCommentsAreBounded(t *testing.T) {
	var page []string
	for i := 0; i < ghPageSize; i++ {
		page = append(page, `{"body":"spam","created_at":"2026-10-13T12:05:00Z","updated_at":"2026-10-13T12:05:00Z","user":{"login":"stranger"}}`)
	}
	full := "[" + strings.Join(page, ",") + "]"
	f := &fakeGitHub{answers: map[string]string{}}
	for p := 1; p <= maxCommentPages+1; p++ {
		f.answers[fmt.Sprintf("/repos/o/r/issues/7/comments?page=%d&per_page=100&since=2026-10-13T12%%3A00%%3A00Z", p)] = full
	}
	_, err := newGitHub(f).Comments(ctx, "o/r#7", time.Date(2026, 10, 13, 12, 0, 0, 0, time.UTC))
	if err == nil || len(f.calls) != maxCommentPages {
		t.Fatalf("Comments() = %v after %d calls; a flood must stop at %d pages and fail", err, len(f.calls), maxCommentPages)
	}

	fZeroFlood := &fakeGitHub{answers: map[string]string{}}
	for p := 1; p <= maxCommentPages+1; p++ {
		fZeroFlood.answers[fmt.Sprintf("/repos/o/r/issues/7/comments?page=%d&per_page=100", p)] = full
	}
	if _, err := newGitHub(fZeroFlood).Comments(ctx, "o/r#7", time.Time{}); err == nil || len(fZeroFlood.calls) != maxCommentPages {
		t.Fatalf("Comments(zero since flood) = %v after %d calls", err, len(fZeroFlood.calls))
	}
}

func TestJiraComments(t *testing.T) {
	js := &jiraServer{}
	srv := js.start(t)
	got, err := newJira(srv.URL).Comments(ctx, "KW-1", time.Date(2026, 10, 13, 12, 0, 0, 0, time.UTC))
	if err != nil || len(got) != 4 {
		t.Fatalf("Comments() = %+v, %v", got, err)
	}
	// Oldest first: the other account's; the owner's, edited by the owner;
	// the owner's, edited by someone else; and the owner's code block.
	for i, want := range []bool{false, true, false, true} {
		if got[i].ByOwner != want {
			t.Errorf("comment %d: ByOwner = %v, want %v", i, got[i].ByOwner, want)
		}
	}
	if got[1].Body != "/approve" || got[3].Body != "```\n/approve\n```" {
		t.Fatalf("bodies = %q, %q; code must keep its markers", got[1].Body, got[3].Body)
	}
}

func TestJiraCommentsPageUntilTheyPassSince(t *testing.T) {
	var starts []string
	comment := func(minute int) string {
		return fmt.Sprintf(`{"author":{"accountId":"me"},"created":"2026-10-13T13:%02d:00.000+0000","body":{"type":"doc","content":[]}}`, minute)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/rest/api/3/myself" {
			w.Write([]byte(`{"accountId":"me"}`))
			return
		}
		start := r.URL.Query().Get("startAt")
		starts = append(starts, start)
		var cs []string
		n := jiraCommentPage
		if start == "100" {
			n = 3 // the last page
		}
		for i := 0; i < n; i++ {
			cs = append(cs, comment(59-i%60))
		}
		fmt.Fprintf(w, `{"total":%d,"comments":[%s]}`, jiraCommentPage+3, strings.Join(cs, ","))
	}))
	t.Cleanup(srv.Close)
	got, err := newJira(srv.URL).Comments(ctx, "KW-1", time.Date(2026, 10, 13, 12, 0, 0, 0, time.UTC))
	if err != nil || len(got) != jiraCommentPage+3 || strings.Join(starts, ",") != "0,100" {
		t.Fatalf("Comments() = %d comments, %v, pages %v", len(got), err, starts)
	}
}

func TestJiraTimes(t *testing.T) {
	want := time.Date(2026, 10, 13, 18, 0, 0, 0, time.UTC)
	for _, s := range []string{"2026-10-13T12:00:00.000-0600", "2026-10-13T12:00:00-0600", "2026-10-13T18:00:00Z", "2026-10-13T12:00:00.000-06:00"} {
		if got, ok := jiraTime(s); !ok || !got.Equal(want) {
			t.Errorf("jiraTime(%q) = %v, %v", s, got, ok)
		}
	}
	if _, ok := jiraTime("13/10/2026 12:00"); ok {
		t.Error("an unknown layout was read")
	}
}

func TestJiraCommentsFailOnATimeTheyCantRead(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/rest/api/3/myself" {
			w.Write([]byte(`{"accountId":"me"}`))
			return
		}
		w.Write([]byte(`{"total":1,"comments":[{"author":{"accountId":"me"},"created":"yesterday","body":{"type":"doc","content":[]}}]}`))
	}))
	t.Cleanup(srv.Close)
	if _, err := newJira(srv.URL).Comments(ctx, "KW-1", time.Date(2026, 10, 13, 12, 0, 0, 0, time.UTC)); err == nil || !strings.Contains(err.Error(), "unreadable") {
		t.Fatalf("Comments() = %v; an approval must never go unseen without a word", err)
	}
}

func TestADFKeepsCodeAndQuoteMarkers(t *testing.T) {
	raw := []byte(`{"type":"doc","content":[
	  {"type":"blockquote","content":[{"type":"paragraph","content":[{"type":"text","text":"/approve"}]}]},
	  {"type":"paragraph","content":[{"type":"text","text":"run "},{"type":"text","text":"/approve","marks":[{"type":"code"}]},{"type":"text","text":" odd","marks":"bold"}]},
	  {"type":"codeBlock","content":[{"type":"text","text":"line 1\nline 2"}]}]}`)
	want := "> /approve\nrun `/approve` odd\n```\nline 1\nline 2\n```"
	if got := adfText(raw); got != want {
		t.Fatalf("adfText() = %q, want %q", got, want)
	}
}

func TestMyselfIsTheConnectionTest(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/rest/api/3/myself" || r.Header.Get("Authorization") != "Basic dG9r" {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		w.Write([]byte(`{"accountId":"557058:abc","displayName":"Alex A"}`))
	}))
	defer srv.Close()
	j := newJira(srv.URL)
	j.Auth = "Basic dG9r"
	if who, err := j.Myself(context.Background()); err != nil || who != "Alex A" {
		t.Fatalf("Myself() = %q, %v", who, err)
	}
	j.Auth = "Basic bad"
	if _, err := j.Myself(context.Background()); err == nil || strings.Contains(err.Error(), "bad") {
		t.Fatalf("Myself() = %v; a refused token fails, and the error never quotes it", err)
	}
}

func TestTheSiteNamesItsOwnCloudIDToAnyone(t *testing.T) {
	const id = "0123abcd-0123-4567-89ab-0123456789ab"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Error("the question carried a credential")
		}
		switch r.URL.Path {
		case "/_edge/tenant_info":
			w.Write([]byte(`{"cloudId":"` + strings.ToUpper(id) + `"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	if got, err := SiteCloudID(ctx, nil, srv.URL+"/"); err != nil || got != id {
		t.Fatalf("SiteCloudID() = %q, %v", got, err)
	}
	broken := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{"cloudId":"../x"}`)) }))
	t.Cleanup(broken.Close)
	if _, err := SiteCloudID(ctx, nil, broken.URL); err == nil {
		t.Fatal("a cloud ID that isn't one was taken")
	}
}

func TestARedirectKeepsTheTokenWhereItWasSent(t *testing.T) {
	var mu sync.Mutex
	var got []string
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		got = append(got, r.Header.Get("Authorization"))
		mu.Unlock()
		w.Write([]byte(`{"accountId":"me","displayName":"Ada"}`))
	}))
	t.Cleanup(other.Close)
	moved := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/old/rest/api/3/myself":
			// Within the same place.
			http.Redirect(w, r, "/rest/api/3/myself", http.StatusFound)
		case "/rest/api/3/myself":
			w.Write([]byte(`{"accountId":"me","displayName":"Ada"}`))
		default:
			// Another port of the same host: another place.
			http.Redirect(w, r, other.URL+"/rest/api/3/myself", http.StatusFound)
		}
	}))
	t.Cleanup(moved.Close)
	if _, err := newJira(moved.URL + "/elsewhere").Myself(ctx); err == nil || !strings.Contains(err.Error(), "redirected") {
		t.Fatalf("Myself() through a redirect elsewhere = %v", err)
	}
	mu.Lock()
	if len(got) != 0 {
		t.Fatalf("the redirect's target was sent %d requests", len(got))
	}
	mu.Unlock()
	// A redirect within the same place is followed.
	if who, err := newJira(moved.URL + "/old").Myself(ctx); err != nil || who != "Ada" {
		t.Fatalf("Myself() through a redirect within the site = %q, %v", who, err)
	}
}

func TestJiraListsProjectsAcrossPagesAndSortedByKey(t *testing.T) {
	var queries []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Basic c2VjcmV0" {
			http.Error(w, `{"errorMessages":["no"]}`, http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/rest/api/3/search/jql":
			b, _ := io.ReadAll(r.Body)
			var req struct {
				JQL           string `json:"jql"`
				NextPageToken string `json:"nextPageToken"`
			}
			_ = json.Unmarshal(b, &req)
			if req.JQL != "assignee = currentUser() OR reporter = currentUser() OR creator = currentUser() ORDER BY updated DESC" {
				http.Error(w, "unexpected jql: "+req.JQL, http.StatusBadRequest)
				return
			}
			queries = append(queries, "jql:"+req.NextPageToken)
			if req.NextPageToken == "" {
				w.Write([]byte(`{"issues":[{"fields":{"project":{"key":"APP","name":"Example App"}}},{"fields":{"project":{"key":"bad key","name":"Ignored"}}},{"fields":{"project":{"key":"KW","name":""}}}],"nextPageToken":"p2","isLast":false}`))
				return
			}
			w.Write([]byte(`{"issues":[{"fields":{"project":{"key":"PROJ","name":"Example Project"}}},{"fields":{"project":{"key":"KW","name":"KodalityWasm"}}}],"isLast":true}`))
		case "/rest/api/3/project/recent":
			queries = append(queries, "recent")
			w.Write([]byte(`[{"key":"OPS","name":"Operations"},{"key":"KW","name":"Duplicate"}]`))
		case "/rest/api/3/project/APP":
			w.Write([]byte(`{"key":"APP","name":"Example App"}`))
		case "/rest/api/3/project/BLANK":
			w.Write([]byte(`{"key":"","name":"Blank Key"}`))
		default:
			http.Error(w, "unexpected path", http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	j := newJira(srv.URL)
	got, err := j.ListProjects(ctx)
	if err != nil {
		t.Fatalf("ListProjects() = %v", err)
	}
	want := []JiraProject{
		{Key: "APP", Name: "Example App"},
		{Key: "KW", Name: "KodalityWasm"},
		{Key: "OPS", Name: "Operations"},
		{Key: "PROJ", Name: "Example Project"},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("ListProjects() = %+v, want %+v", got, want)
	}
	if !slices.Equal(queries, []string{"jql:", "jql:p2", "recent"}) {
		t.Fatalf("queries = %q", queries)
	}

	// Project resolves a project's key and name, and rejects invalid or missing keys.
	if p, err := j.Project(ctx, "app"); err != nil || p != (JiraProject{Key: "APP", Name: "Example App"}) {
		t.Fatalf("Project(app) = %+v, %v", p, err)
	}
	if p, err := j.Project(ctx, "blank"); err != nil || p != (JiraProject{Key: "BLANK", Name: "Blank Key"}) {
		t.Fatalf("Project(blank) = %+v, %v", p, err)
	}
	if _, err := j.Project(ctx, "bad key"); err == nil {
		t.Fatal("Project(bad key) succeeded")
	}
	if _, err := j.Project(ctx, "MISSING"); err == nil {
		t.Fatal("Project(MISSING) succeeded")
	}

	// With no projects selected, Find is a no-op and makes no network calls,
	// while Get still qualifies an already-taken ticket by assignment, status and label.
	j.Projects = nil
	if found, err := j.Find(ctx); err != nil || len(found) != 0 || len(queries) != 3 {
		t.Fatalf("Find() with no projects = %v, %v (queries=%d)", found, err, len(queries))
	}
	jsGet := &jiraServer{}
	srvGet := jsGet.start(t)
	jGet := newJira(srvGet.URL)
	jGet.Projects = nil
	if got, ok, err := jGet.Get(ctx, "KW-1"); err != nil || !ok || got.Key != "KW-1" {
		t.Fatalf("Get(KW-1) with no projects = %+v, %v, %v", got, ok, err)
	}
	if _, ok, err := jGet.Get(ctx, "KW-9"); err != nil || ok {
		t.Fatalf("Get(KW-9) unassigned with no projects = %v, %v", ok, err)
	}

	// An endlessly paging server stops cleanly at maxJiraPages and ignores /project/recent errors.
	pages := 0
	loop := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/rest/api/3/project/recent" {
			http.Error(w, "unsupported", http.StatusNotFound)
			return
		}
		pages++
		fmt.Fprintf(w, `{"issues":[{"fields":{"project":{"key":"KW","name":"KodalityWasm"}}}],"nextPageToken":"t%d","isLast":false}`, pages)
	}))
	t.Cleanup(loop.Close)
	if got, err := newJira(loop.URL).ListProjects(ctx); err != nil || len(got) != 1 || got[0].Key != "KW" || pages != maxJiraPages {
		t.Fatalf("ListProjects() on endless pages = %+v, %v (pages=%d)", got, err, pages)
	}

	// An error from Jira is returned.
	bad := newJira(srv.URL)
	bad.Auth = "Basic wrong"
	if _, err := bad.ListProjects(ctx); err == nil || !strings.Contains(err.Error(), "list Jira projects") {
		t.Fatalf("ListProjects() with bad auth = %v", err)
	}
}

func TestJiraCommentLinksPullRequestURLsOutsideCodeFences(t *testing.T) {
	js := &jiraServer{}
	srv := js.start(t)
	j := newJira(srv.URL)

	comment := strings.Join([]string{
		"The agent opened https://github.com/o/r/pull/7.",
		"Also https://github.com/o/my.repo/pull/12, and (https://github.com/o/.github/pull/3).",
		"``` inline code span ```",
		"    ```not-a-fence",
		"https://github.com/o/r/pull/42",
		"Not linked: https://github.com/o/r/issues/7 https://github.com/o/r/pull/7/files https://github.com/o/r/pull/7.patch https://github.com/o/r/pull/7?w=1 https://evil.example/o/r/pull/7 https://github.com/../r/pull/7 `https://github.com/o/r/pull/8`",
		"",
		"````text",
		"Quoted untrusted https://github.com/o/r/pull/99",
		"```",
		"Still fenced https://github.com/o/r/pull/100",
		"````",
		"After fence: https://github.com/o/r/pull/101!",
	}, "\n")

	if _, err := j.Comment(ctx, "KW-1", comment); err != nil {
		t.Fatalf("Comment() = %v", err)
	}
	if len(js.requests) != 1 {
		t.Fatalf("requests = %d, want 1", len(js.requests))
	}

	var payload struct {
		Body json.RawMessage `json:"body"`
	}
	rawBody := strings.TrimPrefix(js.requests[0], "POST /rest/api/3/issue/KW-1/comment ")
	if err := json.Unmarshal([]byte(rawBody), &payload); err != nil {
		t.Fatalf("unmarshal request: %v", err)
	}

	var doc struct {
		Content []struct {
			Type    string            `json:"type"`
			Attrs   map[string]string `json:"attrs"`
			Content []struct {
				Type  string `json:"type"`
				Text  string `json:"text"`
				Marks []struct {
					Type  string            `json:"type"`
					Attrs map[string]string `json:"attrs"`
				} `json:"marks"`
			} `json:"content"`
		} `json:"content"`
	}
	if err := json.Unmarshal(payload.Body, &doc); err != nil {
		t.Fatalf("unmarshal ADF doc: %v", err)
	}

	var linked []string
	var codeBlocks []string
	for _, p := range doc.Content {
		if p.Type == "codeBlock" {
			if p.Attrs["language"] != "text" {
				t.Fatalf("codeBlock language = %q, want %q", p.Attrs["language"], "text")
			}
			for _, run := range p.Content {
				if len(run.Marks) > 0 {
					t.Fatalf("codeBlock text node unexpectedly carries marks: %+v", run.Marks)
				}
				codeBlocks = append(codeBlocks, run.Text)
			}
		}
		for _, run := range p.Content {
			if run.Text == "" {
				t.Fatal("ADF text node must never have empty text")
			}
			for _, m := range run.Marks {
				if m.Type == "link" {
					if m.Attrs["href"] != run.Text {
						t.Fatalf("link href %q != text %q", m.Attrs["href"], run.Text)
					}
					linked = append(linked, run.Text)
				}
			}
		}
	}
	wantCode := "Quoted untrusted https://github.com/o/r/pull/99\n```\nStill fenced https://github.com/o/r/pull/100"
	if !slices.Equal(codeBlocks, []string{wantCode}) {
		t.Fatalf("codeBlocks = %q, want [%q]", codeBlocks, wantCode)
	}
	wantLinked := []string{
		"https://github.com/o/r/pull/7",
		"https://github.com/o/my.repo/pull/12",
		"https://github.com/o/.github/pull/3",
		"https://github.com/o/r/pull/42",
		"https://github.com/o/r/pull/101",
	}
	if !slices.Equal(linked, wantLinked) {
		t.Fatalf("linked URLs = %v, want %v", linked, wantLinked)
	}

	// adfText round-trips the full comment cleanly.
	flat := adfText(payload.Body)
	if !strings.HasPrefix(flat, "The agent opened https://github.com/o/r/pull/7.") || !strings.Contains(flat, wantCode) || !strings.Contains(flat, "After fence: https://github.com/o/r/pull/101!") {
		t.Fatalf("adfText round-trip = %q", flat)
	}
	for _, badURL := range []string{"https://github.com/../r/pull/7", "https://github.com/o/./pull/7"} {
		if err := j.Link(ctx, "KW-1", "KW-1: title", badURL); err == nil {
			t.Fatalf("Link(%q) succeeded, want rejection", badURL)
		}
	}
}

func TestJiraADFCodeBlockEdgeCases(t *testing.T) {
	// Empty closed fence omits content (no empty text node) and defaults language.
	emptyRaw, err := json.Marshal(adfDoc("```text\n```"))
	if err != nil {
		t.Fatal(err)
	}
	var emptyDoc struct {
		Content []struct {
			Type    string            `json:"type"`
			Attrs   map[string]string `json:"attrs"`
			Content []any             `json:"content"`
		} `json:"content"`
	}
	if err := json.Unmarshal(emptyRaw, &emptyDoc); err != nil {
		t.Fatal(err)
	}
	if len(emptyDoc.Content) != 1 || emptyDoc.Content[0].Type != "codeBlock" || emptyDoc.Content[0].Attrs["language"] != "text" || len(emptyDoc.Content[0].Content) != 0 {
		t.Fatalf("empty closed fence = %+v", emptyDoc.Content)
	}

	// Unclosed fence falls back to plain unmarked paragraphs without linkifying PR URLs.
	unclosedRaw, err := json.Marshal(adfDoc("Before https://github.com/o/r/pull/1\n```text\nInside https://github.com/o/r/pull/2"))
	if err != nil {
		t.Fatal(err)
	}
	var unclosedDoc struct {
		Content []struct {
			Type    string `json:"type"`
			Content []struct {
				Type  string `json:"type"`
				Text  string `json:"text"`
				Marks []any  `json:"marks"`
			} `json:"content"`
		} `json:"content"`
	}
	if err := json.Unmarshal(unclosedRaw, &unclosedDoc); err != nil {
		t.Fatal(err)
	}
	if len(unclosedDoc.Content) != 3 {
		t.Fatalf("unclosed fence nodes = %d, want 3", len(unclosedDoc.Content))
	}
	for i, n := range unclosedDoc.Content {
		if n.Type != "paragraph" {
			t.Fatalf("node %d type = %q, want paragraph", i, n.Type)
		}
	}
	if len(unclosedDoc.Content[0].Content) < 2 || len(unclosedDoc.Content[0].Content[1].Marks) != 1 {
		t.Fatalf("outer URL before unclosed fence not linked: %+v", unclosedDoc.Content[0])
	}
	if len(unclosedDoc.Content[2].Content) != 1 || len(unclosedDoc.Content[2].Content[0].Marks) != 0 {
		t.Fatalf("URL inside unclosed fence unexpectedly linked: %+v", unclosedDoc.Content[2])
	}

	// Multi-line wrapped block stays a single codeBlock without paragraph-gap breaks and round-trips.
	wrapped := "Plan:\n\n```text\n1. First wrapped line\n   continues cleanly\n\n2. Second item\n```\n"
	wrappedRaw, err := json.Marshal(adfDoc(wrapped))
	if err != nil {
		t.Fatal(err)
	}
	if got := adfText(wrappedRaw); !strings.Contains(got, "1. First wrapped line\n   continues cleanly\n\n2. Second item") {
		t.Fatalf("adfText(wrapped) = %q", got)
	}
}

func TestGitHubUnlabelAndUnlabelRepo(t *testing.T) {
	f := &fakeGitHub{
		answers: map[string]string{
			"/repos/o/r/issues/7": issue(7, []string{"agy", "AGY", "repo:Demo", "keep"}, []string{"jkjamies"}, ""),
			"/repos/o/r/issues/8": issue(8, []string{"bug"}, []string{"jkjamies"}, ""),
			"/repos/o/r/issues/9": issue(9, []string{"My Label"}, []string{"jkjamies"}, ""),
		},
		errors: map[string]error{
			"DELETE /repos/o/r/issues/7/labels/agy": testStatusErr{code: http.StatusNotFound, msg: "not found"},
			"GET /repos/o/r/issues/404":             testStatusErr{code: http.StatusNotFound, msg: "not found"},
		},
	}
	g := newGitHub(f)

	// Unlabel removes case-insensitive trigger label matches and treats 404 on DELETE as already removed.
	if err := g.Unlabel(ctx, "o/r#7"); err != nil {
		t.Fatalf("Unlabel(o/r#7) = %v", err)
	}
	wantCalls := []string{
		"GET /repos/o/r/issues/7",
		"DELETE /repos/o/r/issues/7/labels/agy",
		"DELETE /repos/o/r/issues/7/labels/AGY",
	}
	if !slices.Equal(f.calls, wantCalls) {
		t.Fatalf("calls = %v, want %v", f.calls, wantCalls)
	}

	// UnlabelRepo escapes repo:<repo>, removes matching labels case-insensitively, and reports true.
	f.calls = nil
	removed, err := g.UnlabelRepo(ctx, "o/r#7", "demo")
	if err != nil || !removed {
		t.Fatalf("UnlabelRepo(demo) = %v, %v", removed, err)
	}
	if !slices.Equal(f.calls, []string{"GET /repos/o/r/issues/7", "DELETE /repos/o/r/issues/7/labels/repo:Demo"}) {
		t.Fatalf("UnlabelRepo(demo) calls = %v", f.calls)
	}

	// Absent label and blank repo are clean no-ops without sending DELETE;
	// 404 on issue GET returns a pre-write error because GitHub uses 404 when access is lost.
	f.calls = nil
	if err := g.Unlabel(ctx, "o/r#8"); err != nil {
		t.Fatalf("Unlabel(o/r#8) = %v", err)
	}
	if removed, err := g.UnlabelRepo(ctx, "o/r#8", "demo"); err != nil || removed {
		t.Fatalf("UnlabelRepo(o/r#8) = %v, %v", removed, err)
	}
	if err := g.Unlabel(ctx, "o/r#404"); err == nil || !UnlabelRejectedBeforeChange(err) {
		t.Fatalf("Unlabel(o/r#404) = %v, want pre-change error", err)
	}
	if removed, err := g.UnlabelRepo(ctx, "o/r#404", "demo"); removed || err == nil || !UnlabelRejectedBeforeChange(err) {
		t.Fatalf("UnlabelRepo(o/r#404) = (%v, %v), want (false, pre-change error)", removed, err)
	}
	if removed, err := g.UnlabelRepo(ctx, "o/r#7", "   "); err != nil || removed {
		t.Fatalf("UnlabelRepo(blank repo) = %v, %v", removed, err)
	}
	for _, c := range f.calls {
		if strings.HasPrefix(c, "DELETE ") {
			t.Fatalf("unexpected DELETE on absent/404/blank: %v", f.calls)
		}
	}

	// Label names with spaces are URL-escaped in DELETE paths.
	gSpace := g
	gSpace.Label = "My Label"
	f.calls = nil
	if err := gSpace.Unlabel(ctx, "o/r#9"); err != nil {
		t.Fatalf("Unlabel(o/r#9) = %v", err)
	}
	if !slices.Equal(f.calls, []string{"GET /repos/o/r/issues/9", "DELETE /repos/o/r/issues/9/labels/My%20Label"}) {
		t.Fatalf("Unlabel(o/r#9) calls = %v", f.calls)
	}

	// Invalid keys and non-404 API errors are returned.
	if err := g.Unlabel(ctx, "other/repo#7"); err == nil {
		t.Fatal("Unlabel(other/repo#7) succeeded, want error")
	}
	f.errors["GET /repos/o/r/issues/10"] = testStatusErr{code: http.StatusForbidden, msg: "forbidden"}
	if err := g.Unlabel(ctx, "o/r#10"); err == nil || !strings.Contains(err.Error(), "forbidden") {
		t.Fatalf("Unlabel(o/r#10) = %v, want 403 error", err)
	}
	f.errors["DELETE /repos/o/r/issues/9/labels/My%20Label"] = errors.New("boom")
	if err := gSpace.Unlabel(ctx, "o/r#9"); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("Unlabel(o/r#9 delete fail) = %v, want error", err)
	}
}

func TestJiraUnlabelAndUnlabelRepo(t *testing.T) {
	var mu sync.Mutex
	labelsByKey := map[string][]string{
		"KW-1": {"agy", "AGY", "repo:KodalityWasm", "keep"},
		"KW-2": {"bug"},
	}
	failPut := map[string]int{}
	var requests []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		defer mu.Unlock()
		requests = append(requests, r.Method+" "+r.URL.RequestURI()+" "+string(body))
		if r.URL.Path == "/rest/api/3/issue/KW-404" {
			http.Error(w, `{"errorMessages":["Issue does not exist"]}`, http.StatusNotFound)
			return
		}
		if r.URL.Path == "/rest/api/3/issue/KW-500" {
			http.Error(w, `internal error`, http.StatusInternalServerError)
			return
		}
		key := strings.TrimPrefix(r.URL.Path, "/rest/api/3/issue/")
		if r.Method == http.MethodGet {
			raw, _ := json.Marshal(labelsByKey[key])
			fmt.Fprintf(w, `{"key":%q,"fields":{"labels":%s}}`, key, raw)
			return
		}
		if r.Method == http.MethodPut {
			if status := failPut[key]; status != 0 {
				http.Error(w, `denied`, status)
				return
			}
			var upd struct {
				Update struct {
					Labels []struct {
						Remove string `json:"remove"`
					} `json:"labels"`
				} `json:"update"`
			}
			_ = json.Unmarshal(body, &upd)
			cur := labelsByKey[key]
			for _, op := range upd.Update.Labels {
				var next []string
				for _, l := range cur {
					if l != op.Remove {
						next = append(next, l)
					}
				}
				cur = next
			}
			labelsByKey[key] = cur
			w.WriteHeader(http.StatusNoContent)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)

	j := newJira(srv.URL)
	if err := j.Unlabel(ctx, "KW-1"); err != nil {
		t.Fatalf("Unlabel(KW-1) = %v", err)
	}
	if !slices.Equal(labelsByKey["KW-1"], []string{"repo:KodalityWasm", "keep"}) {
		t.Fatalf("KW-1 labels after Unlabel = %v", labelsByKey["KW-1"])
	}
	if len(requests) != 2 || !strings.HasPrefix(requests[0], "GET /rest/api/3/issue/KW-1?fields=labels ") || !strings.Contains(requests[1], `{"remove":"agy"},{"remove":"AGY"}`) {
		t.Fatalf("requests = %v", requests)
	}

	// Second Unlabel and issue without trigger label are clean no-ops with no PUT.
	requests = nil
	if err := j.Unlabel(ctx, "KW-1"); err != nil {
		t.Fatalf("repeat Unlabel(KW-1) = %v", err)
	}
	if err := j.Unlabel(ctx, "KW-2"); err != nil {
		t.Fatalf("Unlabel(KW-2) = %v", err)
	}
	if err := j.Unlabel(ctx, "KW-404"); err != nil {
		t.Fatalf("Unlabel(KW-404) = %v", err)
	}
	for _, req := range requests {
		if strings.HasPrefix(req, "PUT ") {
			t.Fatalf("unexpected PUT on no-op/404: %v", requests)
		}
	}

	// UnlabelRepo matches repo:<repo> case-insensitively and reports whether one was removed.
	removed, err := j.UnlabelRepo(ctx, "KW-1", "kodalitywasm")
	if err != nil || !removed || !slices.Equal(labelsByKey["KW-1"], []string{"keep"}) {
		t.Fatalf("UnlabelRepo(KW-1, kodalitywasm) = %v, %v (labels=%v)", removed, err, labelsByKey["KW-1"])
	}
	if removed, err := j.UnlabelRepo(ctx, "KW-1", "kodalitywasm"); err != nil || removed {
		t.Fatalf("repeat UnlabelRepo = %v, %v", removed, err)
	}
	if removed, err := j.UnlabelRepo(ctx, "KW-1", " "); err != nil || removed {
		t.Fatalf("blank UnlabelRepo = %v, %v", removed, err)
	}

	// Errors preserve status/reason without leaking Authorization credentials.
	if err := j.Unlabel(ctx, "kw-1"); err == nil {
		t.Fatal("lowercase Jira key was accepted")
	}
	if err := j.Unlabel(ctx, "KW-500"); err == nil || !strings.Contains(err.Error(), "500") || strings.Contains(err.Error(), "c2VjcmV0") {
		t.Fatalf("Unlabel(KW-500) = %v", err)
	}
	labelsByKey["KW-503"] = []string{"AGY"}
	failPut["KW-503"] = http.StatusForbidden
	if err := j.Unlabel(ctx, "KW-503"); err == nil || !strings.Contains(err.Error(), "403") || strings.Contains(err.Error(), "c2VjcmV0") {
		t.Fatalf("Unlabel(KW-503 put 403) = %v", err)
	}
	failPut["KW-503"] = http.StatusNotFound
	if err := j.Unlabel(ctx, "KW-503"); err != nil {
		t.Fatalf("Unlabel(KW-503 put 404) = %v, want nil", err)
	}
}

func TestHasRepoLabelFor(t *testing.T) {
	labels := []string{"AGY", " Repo:CoreApp "}
	if !HasRepoLabelFor(labels, "coreapp") {
		t.Fatalf("HasRepoLabelFor(%v, coreapp) = false, want true", labels)
	}
	if HasRepoLabelFor(labels, "other") || HasRepoLabelFor(labels, " ") {
		t.Fatalf("HasRepoLabelFor(%v) matched unexpected repo", labels)
	}
}

type intakeToggleSource struct {
	Source
	enabled bool
}

func (s intakeToggleSource) IntakeEnabled() bool { return s.enabled }

func TestIntakeEnabled(t *testing.T) {
	if IntakeEnabled(nil) {
		t.Fatal("IntakeEnabled(nil) = true, want false")
	}
	if !IntakeEnabled(newGitHub(&fakeGitHub{})) {
		t.Fatal("IntakeEnabled(GitHub) = false, want true")
	}
	if IntakeEnabled(&Jira{}) {
		t.Fatal("IntakeEnabled(empty Jira projects) = true, want false")
	}
	if !IntakeEnabled(&Jira{Projects: []string{"KW"}}) {
		t.Fatal("IntakeEnabled(configured Jira) = false, want true")
	}
	if IntakeEnabled(intakeToggleSource{enabled: false}) {
		t.Fatal("IntakeEnabled(disabled IntakeState) = true, want false")
	}
	if !IntakeEnabled(intakeToggleSource{enabled: true}) {
		t.Fatal("IntakeEnabled(enabled IntakeState) = false, want true")
	}
}

func TestTriggerLabel(t *testing.T) {
	if got := TriggerLabel(nil); got != "" {
		t.Fatalf("TriggerLabel(nil) = %q, want empty", got)
	}
	if got := TriggerLabel(GitHub{Label: " BOT "}); got != "BOT" {
		t.Fatalf("TriggerLabel(GitHub) = %q, want BOT", got)
	}
	if got := TriggerLabel(&Jira{Label: " TRIAGE "}); got != "TRIAGE" {
		t.Fatalf("TriggerLabel(Jira) = %q, want TRIAGE", got)
	}
	if got := TriggerLabel(intakeToggleSource{}); got != "" {
		t.Fatalf("TriggerLabel(non-labeler) = %q, want empty", got)
	}
}

func TestUnlabelRejectedBeforeChange(t *testing.T) {
	// GitHub unlabel classification: key validation, GET failures, and first
	// 4xx DELETEs are pre-change; 5xx/408/opaque DELETEs or partial multi-label
	// DELETEs are uncertain.
	f := &fakeGitHub{
		answers: map[string]string{
			"/repos/o/r/issues/1": issue(1, []string{"AGY"}, []string{"jkjamies"}, ""),
			"/repos/o/r/issues/2": issue(2, []string{"AGY", "agy"}, []string{"jkjamies"}, ""),
			"/repos/o/r/issues/3": issue(3, []string{"repo:demo"}, []string{"jkjamies"}, ""),
		},
		errors: map[string]error{
			"GET /repos/o/r/issues/10":                    errors.New("get failed"),
			"DELETE /repos/o/r/issues/1/labels/AGY":       testStatusErr{code: http.StatusForbidden, msg: "forbidden"},
			"DELETE /repos/o/r/issues/2/labels/agy":       testStatusErr{code: http.StatusForbidden, msg: "second delete denied"},
			"DELETE /repos/o/r/issues/3/labels/repo:demo": testStatusErr{code: http.StatusBadGateway, msg: "bad gateway"},
		},
	}
	check := func(name string, err error, wantRejected bool) {
		t.Helper()
		if err == nil {
			t.Fatalf("%s = nil, want error", name)
		}
		if got := UnlabelRejectedBeforeChange(err); got != wantRejected {
			t.Fatalf("%s rejected = %v, want %v (%v)", name, got, wantRejected, err)
		}
	}
	g := newGitHub(f)
	check("Unlabel(bad key)", g.Unlabel(ctx, "other/repo#1"), true)
	check("Unlabel(GET error)", g.Unlabel(ctx, "o/r#10"), true)
	check("Unlabel(first DELETE 403)", g.Unlabel(ctx, "o/r#1"), true)
	check("Unlabel(partial DELETE)", g.Unlabel(ctx, "o/r#2"), false)
	_, err := g.UnlabelRepo(ctx, "o/r#3", "demo")
	check("UnlabelRepo(DELETE 502)", err, false)
	f.errors["DELETE /repos/o/r/issues/1/labels/AGY"] = testStatusErr{code: http.StatusRequestTimeout, msg: "timeout"}
	check("Unlabel(DELETE 408)", g.Unlabel(ctx, "o/r#1"), false)

	// Jira unlabel classification: key validation, GET failures, and 4xx PUTs
	// are pre-change; 5xx/408/transport PUT errors are uncertain.
	putStatus := http.StatusForbidden
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/rest/api/3/issue/KW-500" {
			http.Error(w, "get 500", http.StatusInternalServerError)
			return
		}
		if r.Method == http.MethodGet {
			_, _ = io.WriteString(w, `{"key":"KW-1","fields":{"labels":["AGY","repo:demo"]}}`)
			return
		}
		http.Error(w, "put failed", putStatus)
	}))
	defer srv.Close()
	j := &Jira{BaseURL: srv.URL, Label: "AGY", Auth: "Bearer x"}
	check("Jira Unlabel(bad key)", j.Unlabel(ctx, "bad"), true)
	check("Jira Unlabel(GET 500)", j.Unlabel(ctx, "KW-500"), true)
	check("Jira Unlabel(PUT 403)", j.Unlabel(ctx, "KW-1"), true)
	putStatus = http.StatusBadGateway
	check("Jira Unlabel(PUT 502)", j.Unlabel(ctx, "KW-1"), false)
	_, err = j.UnlabelRepo(ctx, "KW-1", "demo")
	check("Jira UnlabelRepo(PUT 502)", err, false)
	putStatus = http.StatusRequestTimeout
	check("Jira Unlabel(PUT 408)", j.Unlabel(ctx, "KW-1"), false)
	if UnlabelRejectedBeforeChange(nil) || UnlabelRejectedBeforeChange(errors.New("opaque")) {
		t.Fatal("nil or opaque error classified as pre-change rejection")
	}
}
