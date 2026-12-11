package tickets

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
			"/repos/o/r/issues/7/comments?page=1&per_page=100": jsonStr([]map[string]any{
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
				"/repos/o/r/issues/5/comments?page=1&per_page=100": errors.New("comments err"),
				"/repos/o/r/issues/99":                             errors.New("issue 99 missing"),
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

type fakeAcceptGitHub struct {
	fakeGitHub
	accepts []string
}

func (f *fakeAcceptGitHub) DoAccept(ctx context.Context, method, path, accept string, body, out any) error {
	f.accepts = append(f.accepts, accept)
	return f.Do(ctx, method, path, body, out)
}

func TestGitHubHydrateDataResolvesPrivateAssetViaBodyHTML(t *testing.T) {
	t.Parallel()
	const uuid = "279f1980-e561-4892-ab40-2d03c53797f0"
	rawAssetURL := "https://github.com/user-attachments/assets/" + uuid
	signedBase := "https://private-user-images.githubusercontent.com/69278911/724338443-" + uuid + ".png"
	signedURL := signedBase + "?jwt=secretjwtpayload"

	imgSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/69278911/724338443-" + uuid + ".png":
			if r.URL.Query().Get("jwt") == "secretjwtpayload" && (r.URL.Query().Get("size") == "" || r.URL.Query().Get("size") == "1") {
				_, _ = w.Write([]byte("PNGDATA"))
				return
			}
		case "/bad-redir":
			w.Header().Set("Location", "https://private-user-images.githubusercontent.com/%zz?jwt=secretjwtpayload")
			w.WriteHeader(http.StatusFound)
			return
		}
		http.NotFound(w, r)
	}))
	defer imgSrv.Close()
	srvURL, _ := url.Parse(imgSrv.URL)

	// Rebind test signed URL to imgSrv so DownloadImage hits the test TLS server cleanly,
	// while still verifying private-user-images UUID matching against default host rules.
	f := &fakeAcceptGitHub{
		fakeGitHub: fakeGitHub{
			answers: map[string]string{
				"/repos/o/r/issues/59": jsonStr(map[string]any{
					"number":    59,
					"title":     "Mockup",
					"body":      `<img src="` + rawAssetURL + `" />`,
					"body_html": `<p><a href="` + signedURL + `"><img src="` + signedURL + `" data-canonical-src="` + rawAssetURL + `" /></a><img src="https://evil.example.com/blocked.png" /></p>`,
					"html_url":  "https://github.com/o/r/issues/59",
					"state":     "open",
				}),
				"/repos/o/r/issues/59/comments?page=1&per_page=100": jsonStr([]map[string]any{
					{
						"body":       `<img src="` + rawAssetURL + `" /><img src="https://evil.example.com/raw-blocked.png" />![md](` + imgSrv.URL + `/raw.png?a=1&amp;b=2)`,
						"body_html":  `<p><img src="` + imgSrv.URL + `/69278911/724338443-` + uuid + `.png?size=1&amp;jwt=secretjwtpayload" /></p>`,
						"created_at": "2026-10-13T12:00:00Z",
						"updated_at": "2026-10-13T12:00:00Z",
						"user":       map[string]any{"login": "teammate"},
					},
				}),
			},
		},
	}
	g := GitHub{
		API:        f,
		Owner:      "o",
		Repository: "r",
		RepoConfig: "r",
		Assignee:   "jkjamies",
		HTTP:       imgSrv.Client(),
		ImageHosts: []string{srvURL.Host, "github.com", "private-user-images.githubusercontent.com"},
	}
	data, err := g.HydrateData(context.Background(), "o/r#59")
	if err != nil {
		t.Fatalf("HydrateData = %v", err)
	}
	if len(f.accepts) != 2 || f.accepts[0] != "application/vnd.github.full+json" || f.accepts[1] != "application/vnd.github.full+json" {
		t.Fatalf("DoAccept headers = %v", f.accepts)
	}
	if len(data.ImageURLs) != 3 || data.ImageURLs[0] != signedURL || data.ImageURLs[1] != imgSrv.URL+"/69278911/724338443-"+uuid+".png?size=1&jwt=secretjwtpayload" || data.ImageURLs[2] != imgSrv.URL+"/raw.png?a=1&amp;b=2" {
		t.Fatalf("ImageURLs = %v, want decoded HTML URL + untouched Markdown URL", data.ImageURLs)
	}
	if len(data.KnownImageURLs) != 1 || data.KnownImageURLs[0] != rawAssetURL {
		t.Fatalf("KnownImageURLs = %v, want [%s]", data.KnownImageURLs, rawAssetURL)
	}
	var buf bytes.Buffer
	if _, err := g.DownloadImage(context.Background(), data.ImageURLs[1], &buf, 1024); err != nil || buf.String() != "PNGDATA" {
		t.Fatalf("DownloadImage = (%q, %v)", buf.String(), err)
	}
	if _, err := g.DownloadImage(context.Background(), "https://evil.example/%zz?jwt=secretjwtpayload", &buf, 1024); err == nil || strings.Contains(err.Error(), "secretjwtpayload") {
		t.Fatalf("DownloadImage untrusted malformed URL error leaked jwt or succeeded: %v", err)
	}
	if _, err := g.DownloadImage(context.Background(), imgSrv.URL+"/bad-redir?jwt=secretjwtpayload", &buf, 1024); err == nil || strings.Contains(err.Error(), "secretjwtpayload") {
		t.Fatalf("DownloadImage bad redirect error leaked jwt or succeeded: %v", err)
	}
	if got := StripURLQuery("://bad-url?token=secretjwtpayload"); got != "://bad-url" {
		t.Fatalf("StripURLQuery(invalid) = %q", got)
	}
	imgSrv.Close()
	if _, err := g.DownloadImage(context.Background(), data.ImageURLs[1], &buf, 1024); err == nil || strings.Contains(err.Error(), "secretjwtpayload") {
		t.Fatalf("DownloadImage closed-server error leaked jwt or succeeded: %v", err)
	}
}

func TestGitHubExtractSameOrgRefsFiltersOrdinalsAndCode(t *testing.T) {
	t.Parallel()
	g := GitHub{Owner: "o", Repository: "r"}
	tests := []struct {
		name string
		text string
		want []ghRef
	}{
		{
			name: "filters ordinal prose nouns",
			text: "CLI Verify #1, CLI Verify #2, Checkout Review #1, Round #2, Pass #1, Step #1, " +
				"**Phase** #3, _Attempt_ #4, Run #5, Option #6, Item #7, Case #8, Comment #9, " +
				"Check #10, Turn #11, Trial #12, Stage #13, Layer #14, Part #15, Version #16, " +
				"Example #17, Test #18, Scenario #19, Thread #20, Batch #21, Worker #22, Slot #23.",
			want: nil,
		},
		{
			name: "filters refs inside inline and fenced code and placeholder GitHub URLs",
			text: "Inline `#1` and `o/r#2` and `https://github.com/o/r/issues/3`.\n" +
				"Placeholder https://github.com/o/r/pull/123/... and https://github.com/o/r/issues/124/<tab>.\n" +
				"```go\n// fixes #4 and o/r#5\n```\n" +
				"~~~\nPR #6\n~~~",
			want: nil,
		},
		{
			name: "keeps explicit and parenthesized issue/PR refs",
			text: "See #120, (#62), issue #1, PR #2, pull request #3, ticket #4, fixes #5, " +
				"Please double-check #42, pre_check #43, o/r#6, o/other#9, " +
				"`a`~~~\nhttps://github.com/o/r/issues/7 and https://github.com/o/r/pull/8.",
			want: []ghRef{
				{owner: "o", repo: "r", num: 7},
				{owner: "o", repo: "r", num: 8},
				{owner: "o", repo: "r", num: 6},
				{owner: "o", repo: "other", num: 9},
				{owner: "o", repo: "r", num: 120},
				{owner: "o", repo: "r", num: 62},
				{owner: "o", repo: "r", num: 1},
				{owner: "o", repo: "r", num: 2},
				{owner: "o", repo: "r", num: 3},
				{owner: "o", repo: "r", num: 4},
				{owner: "o", repo: "r", num: 5},
				{owner: "o", repo: "r", num: 42},
				{owner: "o", repo: "r", num: 43},
			},
		},
		{
			name: "keeps bare ref at start of line after ordinal on previous line",
			text: "CLI Verify\n#12 is the real issue",
			want: []ghRef{{owner: "o", repo: "r", num: 12}},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := g.extractSameOrgRefs([]string{tc.text}, 999)
			if len(got) != len(tc.want) {
				t.Fatalf("extractSameOrgRefs = %+v, want %+v", got, tc.want)
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Fatalf("extractSameOrgRefs[%d] = %+v, want %+v", i, got[i], tc.want[i])
				}
			}
		})
	}
}

func jsonStr(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

type fakeRefAPI func(ctx context.Context, method, path string, in, out any) error

func (f fakeRefAPI) Do(ctx context.Context, method, path string, in, out any) error {
	return f(ctx, method, path, in, out)
}

func TestGitHubRefResolverRoutesPerRepoWithoutFallback(t *testing.T) {
	t.Parallel()
	var callsA, callsB []string
	apiA := fakeRefAPI(func(_ context.Context, _, path string, _, out any) error {
		callsA = append(callsA, path)
		if path == "/repos/org-a/app/commits/1111111" {
			return json.Unmarshal([]byte(`{"sha":"1111111","html_url":"https://github.com/org-a/app/commit/1111111","commit":{"message":"Commit A"}}`), out)
		}
		return errors.New("unexpected path for apiA: " + path)
	})
	apiB := fakeRefAPI(func(_ context.Context, _, path string, _, out any) error {
		callsB = append(callsB, path)
		if path == "/repos/org-b/svc/commits/2222222" {
			return json.Unmarshal([]byte(`{"sha":"2222222","html_url":"https://github.com/org-b/svc/commit/2222222","commit":{"message":"Commit B"}}`), out)
		}
		return errors.New("unexpected path for apiB: " + path)
	})
	resolver := GitHubRefResolver{
		APIFor: func(_ context.Context, owner, repo string) (API, error) {
			switch strings.ToLower(owner + "/" + repo) {
			case "org-a/app":
				return apiA, nil
			case "org-b/svc":
				return apiB, nil
			case "org-c/broken":
				return nil, errors.New("token expired")
			default:
				return nil, nil // unbound repo: skip without fallback
			}
		},
	}
	res, err := resolver.ResolveURLs(t.Context(), []string{
		"https://github.com/org-a/app/commit/1111111",
		"https://github.com/org-b/svc/commit/2222222",
		"https://github.com/org-unbound/repo/commit/3333333",
		"https://github.com/org-c/broken/commit/4444444",
	})
	if err != nil {
		t.Fatalf("ResolveURLs() = %v", err)
	}
	if len(res.Items) != 2 {
		t.Fatalf("ResolveURLs().Items = %+v; want 2 items (org-a/app and org-b/svc)", res.Items)
	}
	if len(callsA) != 1 || len(callsB) != 1 {
		t.Fatalf("callsA=%v callsB=%v; unbound/broken repos must never fall back to other accounts", callsA, callsB)
	}
	if len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "token expired") {
		t.Fatalf("Warnings = %v; want soft warning for broken account", res.Warnings)
	}
}

func TestGitHubRefResolverCountsFailedBlobsAgainstLimitAndSkipsUnbound(t *testing.T) {
	t.Parallel()
	var calls []string
	api := fakeRefAPI(func(_ context.Context, _, path string, _, _ any) error {
		calls = append(calls, path)
		return errors.New("404 Not Found")
	})
	resolver := GitHubRefResolver{
		APIFor: func(_ context.Context, owner, repo string) (API, error) {
			if owner == "org-a" && repo == "app" {
				return api, nil
			}
			return nil, nil // unbound repo: silent skip, must not charge limit
		},
	}
	var urls []string
	// Three unbound-repo blobs first must not consume any of the 8-blob budget.
	for i := range 3 {
		urls = append(urls, fmt.Sprintf("https://github.com/org-unbound/repo/blob/1111111/u%d.go", i))
	}
	// Duplicate failing blob URL plus 9 distinct failing blobs must run at most maxGitHubBlobs (8) remote calls.
	urls = append(urls, "https://github.com/org-a/app/blob/1111111/f0.go")
	for i := range 9 {
		urls = append(urls, fmt.Sprintf("https://github.com/org-a/app/blob/1111111/f%d.go", i))
	}
	res, err := resolver.ResolveURLs(t.Context(), urls)
	if err != nil {
		t.Fatalf("ResolveURLs() = %v", err)
	}
	if len(calls) != maxGitHubBlobs {
		t.Fatalf("remote blob calls = %d (%v); want capped at %d", len(calls), calls, maxGitHubBlobs)
	}
	if len(res.ResolvedURLs) != 0 {
		t.Fatalf("ResolvedURLs = %v; want empty for failed/skipped blobs", res.ResolvedURLs)
	}
	if len(res.Warnings) != maxGitHubBlobs {
		t.Fatalf("Warnings = %d; want %d", len(res.Warnings), maxGitHubBlobs)
	}
}
