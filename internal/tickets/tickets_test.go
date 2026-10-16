package tickets

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

var ctx = context.Background()

// fakeGitHub answers GET with canned JSON per path and records every call.
type fakeGitHub struct {
	mu      sync.Mutex
	answers map[string]string
	calls   []string
	bodies  []map[string]any
}

func (f *fakeGitHub) Do(_ context.Context, method, path string, body, out any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, method+" "+path)
	m, _ := body.(map[string]any)
	f.bodies = append(f.bodies, m)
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
	                                   {"type":"listItem","content":[{"type":"paragraph","content":[{"type":"mention","attrs":{"text":"@Jason"}}]}]}]}]}}}`,
		key, key, ls, project, category, who)
}

func newJira(url string) *Jira {
	return &Jira{BaseURL: url, Auth: "Basic c2VjcmV0", Projects: map[string]Project{"KW": {Repos: []string{"kodalitywasm"}}}, Label: "AGY"}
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
	want := "First line.\nSecond, see https://example.com/x\n\n- one\n- @Jason"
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
	if _, err := newJira(srv.URL).Find(ctx); err != nil {
		t.Fatal(err)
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
	for _, bad := range []string{"../../admin", "KW-1/../x", "kw-1"} {
		if _, err := j.Comment(ctx, bad, "x"); err == nil {
			t.Errorf("key %q was accepted", bad)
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
		w.Write([]byte(`{"accountId":"557058:abc","displayName":"Jason J"}`))
	}))
	defer srv.Close()
	j := newJira(srv.URL)
	j.Auth = "Basic dG9r"
	if who, err := j.Myself(context.Background()); err != nil || who != "Jason J" {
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
