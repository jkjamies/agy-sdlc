package tickets

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestJiraHydrateDataAndAttachmentRedirect(t *testing.T) {
	t.Parallel()
	var cdnSawAuth string
	cdn := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cdnSawAuth = r.Header.Get("Authorization")
		_, _ = w.Write([]byte("PNG_BYTES"))
	}))
	defer cdn.Close()

	var jiraSrv *httptest.Server
	jiraSrv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rest/api/3/myself":
			_, _ = w.Write([]byte(`{"accountId":"owner-1"}`))
		case "/rest/api/3/issue/KW-1":
			if strings.Contains(r.URL.RawQuery, "issuelinks") {
				_, _ = w.Write([]byte(`{
  "key":"KW-1",
  "fields":{
    "summary":"Fix bug",
    "status":{"name":"In Progress"},
    "description":{"type":"doc","version":1,"content":[
      {"type":"paragraph","content":[
        {"type":"text","text":"Design doc","marks":[{"type":"link","attrs":{"href":"https://acme.atlassian.net/wiki/1"}}]}
      ]},
      {"type":"mediaSingle","content":[{"type":"media","attrs":{"id":"media-1","alt":"shot.png"}}]}
    ]},
    "attachment":[{"id":"att-1","filename":"shot.png","mimeType":"image/png","size":9,"content":"` + jiraSrv.URL + `/rest/api/3/attachment/content/att-1","created":"2026-10-13T12:00:00.000-0600"}],
    "parent":{"key":"KW-0"},
    "issuelinks":[{"type":{"name":"Blocks","outward":"blocks"},"outwardIssue":{"key":"KW-2"}}]
  }
}`))
				return
			}
			http.NotFound(w, r)
		case "/rest/api/3/issue/KW-0":
			_, _ = w.Write([]byte(`{"key":"KW-0","fields":{"summary":"Parent epic","status":{"name":"Open"},"description":{"type":"doc","version":1,"content":[]}}}`))
		case "/rest/api/3/issue/KW-2":
			_, _ = w.Write([]byte(`{"key":"KW-2","fields":{"summary":"Blocked task","status":{"name":"To Do"},"description":{"type":"doc","version":1,"content":[]}}}`))
		case "/rest/api/3/issue/KW-1/comment":
			_, _ = w.Write([]byte(`{"total":1,"comments":[{"author":{"accountId":"alice"},"created":"2026-10-13T13:00:00.000-0600","body":{"type":"doc","version":1,"content":[{"type":"paragraph","content":[{"type":"text","text":"Check "},{"type":"inlineCard","attrs":{"url":"https://logs.example.com/1"}}]}]}}]}`))
		case "/rest/api/3/issue/KW-1/remotelink":
			_, _ = w.Write([]byte(`[{"relationship":"mentioned in","object":{"url":"https://confluence.example.com/2","title":"Runbook"}}]`))
		case "/rest/api/3/attachment/content/att-1":
			http.Redirect(w, r, cdn.URL+"/cdn/att-1", http.StatusFound)
		default:
			http.NotFound(w, r)
		}
	}))
	defer jiraSrv.Close()

	client := jiraSrv.Client()
	// Allow both TLS test servers on the same test transport.
	j := &Jira{
		BaseURL: jiraSrv.URL,
		Auth:    "Basic c2VjcmV0",
		HTTP:    client,
	}
	data, err := j.HydrateData(context.Background(), "KW-1")
	if err != nil {
		t.Fatalf("HydrateData = %v", err)
	}
	if len(data.DescriptionLinks) != 1 || data.DescriptionLinks[0].URL != "https://acme.atlassian.net/wiki/1" {
		t.Fatalf("DescriptionLinks = %+v", data.DescriptionLinks)
	}
	if len(data.MediaIDs) != 1 || data.MediaIDs[0] != "media-1" {
		t.Fatalf("MediaIDs = %v", data.MediaIDs)
	}
	if data.Parent == nil || data.Parent.Key != "KW-0" {
		t.Fatalf("Parent = %+v", data.Parent)
	}
	if len(data.LinkedIssues) != 1 || data.LinkedIssues[0].Key != "KW-2" || data.LinkedIssues[0].Relation != "blocks" {
		t.Fatalf("LinkedIssues = %+v", data.LinkedIssues)
	}
	if len(data.RemoteLinks) != 1 || data.RemoteLinks[0].URL != "https://confluence.example.com/2" {
		t.Fatalf("RemoteLinks = %+v", data.RemoteLinks)
	}
	if len(data.Comments) != 1 || !strings.Contains(data.Comments[0].Body, "https://logs.example.com/1") {
		t.Fatalf("Comments = %+v", data.Comments)
	}
	if len(data.Attachments) != 1 || data.Attachments[0].Filename != "shot.png" {
		t.Fatalf("Attachments = %+v", data.Attachments)
	}

	var buf bytes.Buffer
	n, err := j.DownloadAttachment(context.Background(), data.Attachments[0].ContentURL, &buf, 1024)
	if err != nil {
		t.Fatalf("DownloadAttachment = %v", err)
	}
	if n != 9 || buf.String() != "PNG_BYTES" {
		t.Fatalf("downloaded = %d %q", n, buf.String())
	}
	if cdnSawAuth != "" {
		t.Fatalf("CDN received Authorization header %q, want stripped", cdnSawAuth)
	}
	if _, err := j.DownloadAttachment(context.Background(), "https://evil.example.com/att", &buf, 1024); err == nil {
		t.Fatal("DownloadAttachment allowed off-site URL")
	}
	if _, err := j.DownloadAttachment(context.Background(), data.Attachments[0].ContentURL, &buf, 4); err == nil {
		t.Fatal("DownloadAttachment allowed oversized body")
	}
	if _, err := j.HydrateData(context.Background(), "not a key"); err == nil {
		t.Fatal("HydrateData accepted invalid Jira key")
	}
	// Gateway-backed Jira client rewrites /rest/api/ attachment URLs onto API.
	jGW := &Jira{BaseURL: "https://acme.atlassian.net", API: jiraSrv.URL, Auth: "Basic c2VjcmV0", HTTP: client}
	buf.Reset()
	if n, err := jGW.DownloadAttachment(context.Background(), "https://acme.atlassian.net/rest/api/3/attachment/content/att-1", &buf, 0); err != nil || n != 9 {
		t.Fatalf("gateway DownloadAttachment = %d, %v", n, err)
	}
	if _, err := jGW.DownloadAttachment(context.Background(), jiraSrv.URL+"/rest/api/3/attachment/content/missing", &buf, 1024); err == nil {
		t.Fatal("DownloadAttachment accepted 404")
	}
	if got := cmpOr(" ", ""); got != "" {
		t.Fatalf("cmpOr empty = %q, want empty", got)
	}
	if _, _, err := jGW.commentsWithLinks(context.Background(), "bad/key", time.Time{}); err == nil {
		t.Fatal("commentsWithLinks accepted invalid key")
	}
}

func TestGitHubHydrateDataAndImageDownload(t *testing.T) {
	t.Parallel()
	imgSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("IMGDATA"))
	}))
	defer imgSrv.Close()
	iu, _ := url.Parse(imgSrv.URL)

	f := &fakeGitHub{
		answers: map[string]string{
			"/repos/o/r/issues/7": jsonStr(map[string]any{
				"number":   7,
				"title":    "Broken UI",
				"body":     "See ![shot](" + imgSrv.URL + "/a.png) and #8 and o/other#9 and otherorg/nope#1",
				"html_url": "https://github.com/o/r/issues/7",
				"state":    "open",
			}),
			"/repos/o/r/issues/7/comments?page=1&per_page=100&since=0001-01-01T00%3A00%3A00Z": jsonStr([]map[string]any{
				{
					"body":       `<img src="` + imgSrv.URL + `/b.png">`,
					"created_at": "2026-10-13T12:00:00Z",
					"updated_at": "2026-10-13T12:00:00Z",
					"user":       map[string]any{"login": "teammate"},
				},
			}),
			"/repos/o/r/issues/8": jsonStr(map[string]any{
				"number":   8,
				"title":    "Related issue",
				"body":     "Context",
				"html_url": "https://github.com/o/r/issues/8",
				"state":    "open",
			}),
			"/repos/o/other/issues/9": jsonStr(map[string]any{
				"number":       9,
				"title":        "Backend PR",
				"body":         "PR details",
				"html_url":     "https://github.com/o/other/pull/9",
				"state":        "closed",
				"pull_request": map[string]any{},
			}),
		},
	}
	g := GitHub{
		API:        f,
		Owner:      "o",
		Repository: "r",
		RepoConfig: "r",
		Assignee:   "jkjamies",
		Label:      "AGY",
		HTTP:       imgSrv.Client(),
		ImageHosts: []string{iu.Host},
	}
	data, err := g.HydrateData(context.Background(), "o/r#7")
	if err != nil {
		t.Fatalf("HydrateData = %v", err)
	}
	if len(data.Comments) != 1 || len(data.ImageURLs) != 2 || len(data.LinkedItems) != 2 {
		t.Fatalf("HydrateData = %+v", data)
	}
	if !data.LinkedItems[0].IsPR || data.LinkedItems[0].Repo != "o/other" || data.LinkedItems[1].Number != 8 {
		t.Fatalf("LinkedItems = %+v", data.LinkedItems)
	}
	var buf bytes.Buffer
	if _, err := g.DownloadImage(context.Background(), imgSrv.URL+"/a.png", &buf, 1024); err != nil {
		t.Fatalf("DownloadImage = %v", err)
	}
	if buf.String() != "IMGDATA" {
		t.Fatalf("image bytes = %q", buf.String())
	}
	if _, err := g.DownloadImage(context.Background(), "https://evil.example.com/x.png", &buf, 1024); err == nil {
		t.Fatal("DownloadImage allowed untrusted host")
	}
	if _, err := g.DownloadImage(context.Background(), "http://"+iu.Host+"/a.png", &buf, 1024); err == nil {
		t.Fatal("DownloadImage allowed insecure http URL")
	}
	if _, err := g.DownloadImage(context.Background(), imgSrv.URL+"/a.png", &buf, 3); err == nil {
		t.Fatal("DownloadImage allowed oversized image")
	}
	if _, err := g.HydrateData(context.Background(), "invalid-key"); err == nil {
		t.Fatal("HydrateData accepted invalid GitHub key")
	}
	if _, err := (GitHub{}).DownloadImage(context.Background(), "http://github.com/a.png", &buf, 1024); err == nil {
		t.Fatal("default GitHub allowed insecure http image URL")
	}
}

func TestHydrateDataPartialFailuresAndWarnings(t *testing.T) {
	t.Parallel()
	var hops int
	var redirSrv *httptest.Server
	redirSrv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rest/api/3/issue/KW-9":
			_, _ = w.Write([]byte(`{"key":"KW-9","fields":{"summary":"Main","description":{"type":"doc","version":1,"content":[{"type":"paragraph","content":[{"type":"text","text":"Line1"},{"type":"hardBreak"},{"type":"mention","attrs":{"text":"@bob"}},{"type":"inlineCard","attrs":{"url":"https://x.test/1"}}]},{"type":"blockquote","content":[{"type":"paragraph","content":[{"type":"text","text":"Quoted"}]}]},{"type":"bulletList","content":[{"type":"listItem","content":[{"type":"paragraph","content":[{"type":"text","text":"Item"}]}]}]},{"type":"codeBlock","attrs":{"language":"go"},"content":[{"type":"text","text":"return nil"}]},{"type":"mediaGroup","content":[{"type":"media","attrs":{"id":"m2"}}]}]},"parent":{"key":"KW-10"},"issuelinks":[{"type":{"name":"Relates","inward":"is blocked by"},"inwardIssue":{"key":"KW-11"}},{"type":{"name":"Dup"},"outwardIssue":{"key":"KW-11"}},{"type":{"name":"Other"},"outwardIssue":{"key":"KW-12"}},{"type":{"name":"Other"},"outwardIssue":{"key":"KW-13"}},{"type":{"name":"Other"},"outwardIssue":{"key":"KW-14"}},{"type":{"name":"Other"},"outwardIssue":{"key":"KW-15"}},{"type":{"name":"Other"},"outwardIssue":{"key":"KW-16"}},{"type":{"name":"Other"},"outwardIssue":{"key":"KW-17"}},{"type":{"name":"Other"},"outwardIssue":{"key":"KW-18"}},{"type":{"name":"Other"},"outwardIssue":{"key":"KW-19"}},{"type":{"name":"Other"},"outwardIssue":{"key":"KW-20"}},{"type":{"name":"Other"},"outwardIssue":{"key":"KW-21"}}]}}`))
		case "/rest/api/3/attachment/content/nonhttps":
			http.Redirect(w, r, "http://cdn.example.com/file.png", http.StatusFound)
		case "/rest/api/3/attachment/content/loop":
			hops++
			http.Redirect(w, r, redirSrv.URL+"/rest/api/3/attachment/content/loop", http.StatusFound)
		default:
			http.Error(w, "upstream down", http.StatusBadGateway)
		}
	}))
	defer redirSrv.Close()
	j := &Jira{BaseURL: redirSrv.URL, Auth: "Basic x", HTTP: redirSrv.Client()}
	jData, err := j.HydrateData(context.Background(), "KW-9")
	if err != nil {
		t.Fatalf("Jira HydrateData(partial failures) = %v", err)
	}
	if len(jData.Warnings) < 4 || len(jData.DescriptionLinks) != 1 || len(jData.MediaIDs) != 1 {
		t.Fatalf("unexpected jData = %+v", jData)
	}
	if _, err := j.HydrateData(context.Background(), "KW-MISSING"); err == nil {
		t.Fatal("HydrateData(502) succeeded")
	}
	if _, err := j.DownloadAttachment(context.Background(), "", &bytes.Buffer{}, 10); err == nil {
		t.Fatal("DownloadAttachment accepted empty URL")
	}
	if _, err := j.DownloadAttachment(context.Background(), "http://acme.atlassian.net/att", &bytes.Buffer{}, 10); err == nil {
		t.Fatal("DownloadAttachment accepted non-https URL")
	}
	if _, err := j.DownloadAttachment(context.Background(), "://bad-url", &bytes.Buffer{}, 10); err == nil {
		t.Fatal("DownloadAttachment accepted invalid URL")
	}
	if _, err := j.DownloadAttachment(context.Background(), redirSrv.URL+"/rest/api/3/attachment/content/nonhttps", &bytes.Buffer{}, 10); err == nil {
		t.Fatal("DownloadAttachment allowed non-https redirect")
	}
	if _, err := j.DownloadAttachment(context.Background(), redirSrv.URL+"/rest/api/3/attachment/content/loop", &bytes.Buffer{}, 10); err == nil {
		t.Fatal("DownloadAttachment allowed redirect loop")
	}
	if got, err := (&Jira{BaseURL: "https://acme.atlassian.net", API: "https://api.atlassian.com/ex/jira/id"}).attachmentRequestURL("://bad"); err == nil || got != "" {
		t.Fatalf("attachmentRequestURL(bad) = (%q, %v), want error", got, err)
	}

	gPartial := GitHub{
		API: &fakeGitHub{
			answers: map[string]string{
				"/repos/o/r/issues/5": jsonStr(map[string]any{"number": 5, "title": "Main", "body": "#99 and #99 and #5 and other/x#1"}),
			},
			errors: map[string]error{
				"/repos/o/r/issues/5/comments?page=1&per_page=100&since=0001-01-01T00%3A00%3A00Z": errors.New("comments err"),
				"/repos/o/r/issues/99": errors.New("issue 99 missing"),
			},
		},
		Owner: "o", Repository: "r", HTTP: redirSrv.Client(), ImageHosts: []string{strings.TrimPrefix(redirSrv.URL, "https://")},
	}
	gData, err := gPartial.HydrateData(context.Background(), "o/r#5")
	if err != nil || len(gData.Warnings) < 2 {
		t.Fatalf("GitHub HydrateData(partial) = %+v, %v", gData, err)
	}
	if _, err := gPartial.DownloadImage(context.Background(), redirSrv.URL+"/rest/api/3/attachment/content/nonhttps", &bytes.Buffer{}, 10); err == nil {
		t.Fatal("DownloadImage allowed non-https redirect")
	}
	if _, err := gPartial.DownloadImage(context.Background(), redirSrv.URL+"/missing", &bytes.Buffer{}, 10); err == nil {
		t.Fatal("DownloadImage accepted 502")
	}
	if !(&GitHub{}).allowedImageURL("https://user-images.githubusercontent.com/1/shot.png") {
		t.Fatal("default allowedImageURL rejected githubusercontent")
	}
}

func jsonStr(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
