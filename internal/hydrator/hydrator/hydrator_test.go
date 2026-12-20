package hydrator

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/ctxbundle"
)

const testAgentMarker = "<!-- agy-sdlc:agent -->"

type fakeJiraSource struct {
	data      JiraData
	err       error
	files     map[string][]byte
	downloads int
}

func (f *fakeJiraSource) HydrateData(context.Context, string) (JiraData, error) {
	return f.data, f.err
}

func (f *fakeJiraSource) DownloadAttachment(_ context.Context, contentURL string, dst io.Writer, maxBytes int64) (int64, error) {
	f.downloads++
	b, ok := f.files[contentURL]
	if !ok {
		return 0, errors.New("not found")
	}
	if int64(len(b)) > maxBytes {
		return int64(len(b)), errors.New("too large")
	}
	n, err := dst.Write(b)
	return int64(n), err
}

type fakeGitHubSource struct {
	data      GitHubData
	err       error
	files     map[string][]byte
	downloads int
}

func (f *fakeGitHubSource) HydrateData(context.Context, string) (GitHubData, error) {
	return f.data, f.err
}

func (f *fakeGitHubSource) DownloadImage(_ context.Context, rawURL string, dst io.Writer, maxBytes int64) (int64, error) {
	f.downloads++
	b, ok := f.files[rawURL]
	if !ok {
		return 0, errors.New("not found")
	}
	if int64(len(b)) > maxBytes {
		return int64(len(b)), errors.New("too large")
	}
	n, err := dst.Write(b)
	return int64(n), err
}

func TestHydrateJiraDedupScrubAndStage(t *testing.T) {
	t.Parallel()
	pngHeader := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR")
	pdfHeader := []byte("%PDF-1.7\nhello spec")
	harPayload := []byte(`{"log":{"entries":[{"request":{"url":"https://api.example.com/orders?token=secret123","headers":[{"name":"Authorization","value":"Bearer topsecret"}],"cookies":[{"name":"sid","value":"cookieval"}]}}]}}`)
	zipHeader := []byte("PK\x03\x04fakezip")
	secretLog := []byte("TOKEN=gh" + "p_0123456789abcdefghijklmnopqrstuvwxyz\n")
	longBody := strings.Repeat("detailed stacktrace line\n", 150)

	src := &fakeJiraSource{
		data: JiraData{
			DescriptionLinks: []LinkRef{{Text: "Runbook", URL: "https://acme.atlassian.net/wiki/1"}},
			Comments: []Remark{
				{ByOwner: true, Body: "The agent has a plan for this ticket " + testAgentMarker},
				{ByOwner: false, Body: "User comment with https://app.datadoghq.com/logs?q=err\n" + longBody},
			},
			Parent: &JiraLinkedIssue{
				Key: "KW-0", Relation: "parent", Summary: "Epic", Status: "Open", URL: "https://acme.atlassian.net/browse/KW-0",
			},
			RemoteLinks: []JiraRemoteLink{{URL: "https://docs.example.com/spec", Title: "External Spec"}},
			Attachments: []JiraAttachment{
				{ID: "1", Filename: "shot.png", MIME: "image/png", Size: int64(len(pngHeader)), ContentURL: "https://acme.atlassian.net/att/1"},
				{ID: "2", Filename: "spec.pdf", MIME: "application/pdf", Size: int64(len(pdfHeader)), ContentURL: "https://acme.atlassian.net/att/2"},
				{ID: "3", Filename: "capture.har", MIME: "application/json", Size: int64(len(harPayload)), ContentURL: "https://acme.atlassian.net/att/3"},
				{ID: "4", Filename: "bundle.zip", MIME: "application/zip", Size: int64(len(zipHeader)), ContentURL: "https://acme.atlassian.net/att/4"},
				{ID: "5", Filename: "leak.log", MIME: "text/plain", Size: int64(len(secretLog)), ContentURL: "https://acme.atlassian.net/att/5"},
			},
		},
		files: map[string][]byte{
			"https://acme.atlassian.net/att/1": pngHeader,
			"https://acme.atlassian.net/att/2": pdfHeader,
			"https://acme.atlassian.net/att/3": harPayload,
			"https://acme.atlassian.net/att/4": zipHeader,
			"https://acme.atlassian.net/att/5": secretLog,
		},
	}

	st := Store{Root: t.TempDir()}
	h := Hydrator{
		Store:       st,
		Now:         func() time.Time { return time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC) },
		Fence:       func(label string) string { return label + "-FIXED" },
		AgentMarker: testAgentMarker,
	}
	in := Input{
		Ticket: Ticket{
			RecordID: "KW-12",
			Source:   "jira",
			Key:      "KW-12",
			URL:      "https://acme.atlassian.net/browse/KW-12",
			Body:     "See https://newrelic.example.com/trace/1",
		},
		Jira:       src,
		ExtraTexts: []string{"Q&A reply https://grafana.example.com/d/1"},
	}

	b, err := h.Hydrate(context.Background(), in)
	if err != nil {
		t.Fatalf("Hydrate = %v", err)
	}
	if src.downloads != 5 {
		t.Fatalf("first Hydrate downloads = %d, want 5", src.downloads)
	}
	if len(b.Items) != 3 { // 1 user comment + 1 parent + 1 remotelink (agent comment skipped)
		t.Fatalf("Items = %+v", b.Items)
	}
	if b.Items[0].StagedFile == "" {
		t.Fatal("long comment should spill to StagedFile")
	}
	if len(b.UnresolvedLinks) < 4 {
		t.Fatalf("UnresolvedLinks = %+v", b.UnresolvedLinks)
	}

	stageDir, err := st.Stage("KW-12", b)
	if err != nil {
		t.Fatalf("Stage = %v", err)
	}
	defer os.RemoveAll(stageDir)

	// Verify HAR scrubbed and leak.log withheld.
	var foundHAR, foundLeak, foundZip, foundPNG, foundPDF bool
	for _, att := range b.Attachments {
		switch att.OrigName {
		case "capture.har":
			foundHAR = true
			raw, rerr := os.ReadFile(filepath.Join(stageDir, att.Name))
			if rerr != nil {
				t.Fatal(rerr)
			}
			if strings.Contains(string(raw), "topsecret") || strings.Contains(string(raw), "cookieval") {
				t.Fatalf("HAR leaked secret: %s", raw)
			}
			if !strings.Contains(string(raw), "<<<ATTACHMENT-FIXED") {
				t.Fatalf("HAR not fenced: %s", raw)
			}
		case "leak.log":
			foundLeak = true
			raw, rerr := os.ReadFile(filepath.Join(stageDir, att.Name))
			if rerr != nil {
				t.Fatal(rerr)
			}
			if strings.Contains(string(raw), "gh"+"p_") || !strings.Contains(string(raw), "[credential withheld:") {
				t.Fatalf("leak.log not withheld: %s", raw)
			}
		case "bundle.zip":
			foundZip = true
			if att.Kind != "skipped" {
				t.Fatalf("zip kind = %q, want skipped", att.Kind)
			}
		case "shot.png":
			foundPNG = true
		case "spec.pdf":
			foundPDF = true
		}
	}
	if !foundHAR || !foundLeak || !foundZip || !foundPNG || !foundPDF {
		t.Fatalf("missing attachment outcomes: har=%v leak=%v zip=%v png=%v pdf=%v", foundHAR, foundLeak, foundZip, foundPNG, foundPDF)
	}

	// Second call reuses cached downloads without re-downloading.
	b2, err := h.Hydrate(context.Background(), Input{Ticket: in.Ticket, Jira: src})
	if err != nil {
		t.Fatalf("second Hydrate = %v", err)
	}
	if src.downloads != 6 { // only bundle.zip (skipped) re-checked; 4 cached attachments reused!
		t.Fatalf("second Hydrate downloads = %d, want 6 (4 cached reused)", src.downloads)
	}
	if !b2.HasStagedAttachments() {
		t.Fatal("second Hydrate lost staged attachments")
	}
}

func TestHydrateGitHubAndDisabledConfig(t *testing.T) {
	t.Parallel()
	pngHeader := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR")
	gs := &fakeGitHubSource{
		data: GitHubData{
			Comments:    []Remark{{ByOwner: true, Body: "Check https://logs.example.com/gh"}},
			ImageURLs:   []string{"https://user-images.githubusercontent.com/1/shot.png"},
			LinkedItems: []GitHubLinkedItem{{Repo: "o/r", Number: 2, Title: "Sibling", State: "open", URL: "https://github.com/o/r/issues/2", Body: "body"}},
		},
		files: map[string][]byte{"https://user-images.githubusercontent.com/1/shot.png": pngHeader},
	}
	st := Store{Root: t.TempDir()}
	h := Hydrator{Store: st, AgentMarker: testAgentMarker}
	in := Input{
		Ticket: Ticket{RecordID: "o-r-1-abc123", Source: "github", Key: "o/r#1"},
		GitHub: gs,
	}
	b, err := h.Hydrate(context.Background(), in)
	if err != nil {
		t.Fatalf("Hydrate(github) = %v", err)
	}
	if len(b.Items) != 2 || len(b.Attachments) != 3 || b.Attachments[0].Kind != "image" {
		t.Fatalf("github bundle = %+v", b)
	}

	// When a subsequent HydrateData call fails, Hydrate records a warning and preserves cached items and attachments.
	gs.err = errors.New("temporary github outage")
	cached, err := h.Hydrate(context.Background(), in)
	if err != nil {
		t.Fatalf("Hydrate(fallback) = %v", err)
	}
	if len(cached.Items) != 2 || len(cached.Attachments) != 3 || len(cached.Warnings) == 0 {
		t.Fatalf("Hydrate(fallback) = %+v, want cached items, attachments, and warning", cached)
	}

	// Custom Hydrator.Config applies valid limits and fails closed on invalid limits.
	hCustom := Hydrator{
		Store:       st,
		AgentMarker: testAgentMarker,
		Config: func() (ctxbundle.Config, error) {
			return ctxbundle.Config{Limits: ctxbundle.LimitsConfig{MaxFileMB: 10, MaxTotalMB: 20, MaxFiles: 5}}, nil
		},
	}
	if _, err := hCustom.Hydrate(context.Background(), in); err != nil {
		t.Fatalf("Hydrate(custom limits) = %v", err)
	}
	hInvalid := Hydrator{
		Store: st,
		Config: func() (ctxbundle.Config, error) {
			return ctxbundle.Config{Limits: ctxbundle.LimitsConfig{MaxFileMB: 999}}, nil
		},
	}
	if _, err := hInvalid.Hydrate(context.Background(), in); err == nil {
		t.Fatal("Hydrate(invalid config) = nil, want error")
	}
}

func TestHydratorWithholdsCredentialURLs(t *testing.T) {
	t.Parallel()
	synTok := "ghp_" + strings.Repeat("c", 36)
	userPass := "super-secret-pass"
	commentPass := "comment-secret-pass"
	ghCommentPass := "gh-comment-secret-pass"
	secretRemoteURL := "https://alice:" + userPass + "@internal.example.com/logs"
	js := &fakeJiraSource{
		data: JiraData{
			Comments: []Remark{
				{ByOwner: false, Body: "see https://alice:" + commentPass + "@example.com/logs"},
				{ByOwner: false, Body: "Safe comment on issue"},
			},
			CommentLinks: []LinkRef{
				{URL: "https://example.com/hook?token=" + synTok, Text: "leaked"},
				{URL: "https://clean.example.com/docs", Text: "clean doc"},
			},
			RemoteLinks: []JiraRemoteLink{
				{URL: secretRemoteURL, Title: "Runbook (" + secretRemoteURL + ")"},
				{URL: "https://docs.example.com/runbook", Title: "Service Runbook"},
			},
		},
	}
	st := Store{Root: t.TempDir()}
	h := Hydrator{Store: st, AgentMarker: testAgentMarker}
	in := Input{
		Ticket: Ticket{RecordID: "KW-99", Source: "jira", Key: "KW-99"},
		Jira:   js,
	}
	b, err := h.Hydrate(context.Background(), in)
	if err != nil {
		t.Fatalf("Hydrate = %v", err)
	}
	if len(b.UnresolvedLinks) != 2 {
		t.Fatalf("UnresolvedLinks = %+v, want 2 clean links", b.UnresolvedLinks)
	}
	if len(b.Items) != 4 || b.Items[1].Body != "Safe comment on issue" || b.Items[2].URL != "" || b.Items[3].Title != "Service Runbook" || b.Items[3].URL != "https://docs.example.com/runbook" {
		t.Fatalf("Jira items = %+v", b.Items)
	}
	if len(b.Warnings) < 2 {
		t.Fatalf("Warnings = %+v, want withheld link warnings", b.Warnings)
	}
	rawBundle, err := os.ReadFile(filepath.Join(st.Root, "kw-99", "bundle.json"))
	if err != nil {
		t.Fatal(err)
	}
	body := string(rawBundle)
	if strings.Contains(body, synTok) || strings.Contains(body, userPass) || strings.Contains(body, commentPass) {
		t.Fatalf("persisted Jira bundle.json leaked credential URL:\n%s", body)
	}

	gs := &fakeGitHubSource{
		data: GitHubData{
			Comments: []Remark{
				{ByOwner: false, Body: "see https://alice:" + ghCommentPass + "@example.com/logs"},
				{ByOwner: false, Body: "Clean GitHub remark"},
			},
		},
	}
	ghIn := Input{
		Ticket: Ticket{RecordID: "o-r-99-abc123", Source: "github", Key: "o/r#99"},
		GitHub: gs,
	}
	gb, err := h.Hydrate(context.Background(), ghIn)
	if err != nil {
		t.Fatalf("Hydrate(github) = %v", err)
	}
	if len(gb.Items) != 2 || !strings.Contains(gb.Items[0].Body, "url-userinfo") || gb.Items[1].Body != "Clean GitHub remark" {
		t.Fatalf("GitHub items = %+v", gb.Items)
	}
	rawGHBundle, err := os.ReadFile(filepath.Join(st.Root, "o-r-99-abc123", "bundle.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawGHBundle), ghCommentPass) {
		t.Fatalf("persisted GitHub bundle.json leaked credential URL:\n%s", rawGHBundle)
	}
}

func TestHydrateGitHubStripsSignedImageQueryAndDeduplicatesRotatedJWT(t *testing.T) {
	t.Parallel()
	pngHeader := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR")
	rawAssetURL := "https://github.com/user-attachments/assets/279f1980-e561-4892-ab40-2d03c53797f0"
	cleanURL := "https://private-user-images.githubusercontent.com/69278911/724338443-279f1980.png"
	jwt1 := cleanURL + "?jwt=secret-jwt-one"
	jwt2 := cleanURL + "?jwt=secret-jwt-two"
	gs := &fakeGitHubSource{
		data: GitHubData{
			Comments:       []Remark{{ByOwner: false, Body: `<img src="` + rawAssetURL + `">`}},
			ImageURLs:      []string{jwt1},
			KnownImageURLs: []string{rawAssetURL},
		},
		files: map[string][]byte{jwt1: pngHeader, jwt2: pngHeader},
	}
	st := Store{Root: t.TempDir()}
	h := Hydrator{Store: st, AgentMarker: testAgentMarker}
	in := Input{
		Ticket: Ticket{RecordID: "o-r-59-abc123", Source: "github", Key: "o/r#59"},
		GitHub: gs,
	}
	b, err := h.Hydrate(context.Background(), in)
	if err != nil {
		t.Fatalf("first Hydrate = %v", err)
	}
	if len(b.Attachments) != 2 || b.Attachments[0].Kind != "image" || b.Attachments[0].URL != cleanURL {
		t.Fatalf("Attachments = %+v", b.Attachments)
	}
	if len(b.UnresolvedLinks) != 0 {
		t.Fatalf("UnresolvedLinks = %+v, want empty when KnownImageURLs suppresses raw asset link", b.UnresolvedLinks)
	}
	rawBundle, err := os.ReadFile(filepath.Join(st.Root, "o-r-59-abc123", "bundle.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawBundle), "secret-jwt-one") {
		t.Fatalf("bundle.json leaked signed JWT:\n%s", rawBundle)
	}

	// Subsequent hydrate with a rotated JWT reuses the cached attachment without re-downloading.
	gs.data.ImageURLs = []string{jwt2}
	b2, err := h.Hydrate(context.Background(), in)
	if err != nil {
		t.Fatalf("second Hydrate = %v", err)
	}
	if gs.downloads != 1 || len(b2.Attachments) != 2 || b2.Attachments[0].URL != cleanURL {
		t.Fatalf("downloads=%d Attachments=%+v, want 1 cached download", gs.downloads, b2.Attachments)
	}
}

func TestHydrateIncrementalPreservesMCPItemsAndAttachments(t *testing.T) {
	t.Parallel()
	st := Store{Root: t.TempDir()}
	keptURL := "https://docs.example.com/kept"
	removedURL := "https://docs.example.com/removed"
	hugeMCPBody := strings.Repeat("spilled MCP architecture detail\n", 140)
	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

	runner := &stubMCPRunner{
		fn: func(context.Context, MCPPassInput) (MCPPassResult, error) {
			return MCPPassResult{
				Items: []MCPItemResult{
					{URL: keptURL, Tool: "docs/search_docs", Kind: "mcp", Title: "Kept Doc", Body: hugeMCPBody},
					{URL: removedURL, Tool: "docs/search_docs", Kind: "mcp", Title: "Removed Doc", Body: "short body"},
				},
			}, nil
		},
	}
	h := Hydrator{
		Store:       st,
		MCP:         runner,
		Now:         func() time.Time { return now },
		Fence:       func(label string) string { return label + "-FIXED" },
		AgentMarker: testAgentMarker,
		Config: func() (ctxbundle.Config, error) {
			return ctxbundle.Config{
				MCP: ctxbundle.MCPConfig{Servers: []ctxbundle.MCPServerConfig{{Name: "docs", Tools: []string{"search_docs"}}}},
			}, nil
		},
	}
	tk := Ticket{
		RecordID: "KW-88",
		Source:   "jira",
		Key:      "KW-88",
		Body:     "Read " + keptURL + " and " + removedURL,
	}
	b1, err := h.Hydrate(context.Background(), Input{Ticket: tk})
	if err != nil {
		t.Fatalf("Hydrate #1 = %v", err)
	}
	b1, _, err = h.HydrateMCP(context.Background(), tk, b1)
	if err != nil {
		t.Fatalf("HydrateMCP = %v", err)
	}
	if len(b1.Items) != 2 || b1.Items[0].StagedFile == "" {
		t.Fatalf("b1.Items = %+v", b1.Items)
	}
	keptStaged := b1.Items[0].StagedFile

	// Incremental Layer 1 re-hydration removes removedURL, keeps keptURL, and adds a new URL.
	tk2 := Ticket{
		RecordID: "KW-88",
		Source:   "jira",
		Key:      "KW-88",
		Body:     "Read " + keptURL + " and https://docs.example.com/new",
	}
	b2, err := h.Hydrate(context.Background(), Input{Ticket: tk2})
	if err != nil {
		t.Fatalf("Hydrate #2 = %v", err)
	}
	if len(b2.Items) != 1 || b2.Items[0].URL != keptURL || b2.Items[0].StagedFile != keptStaged {
		t.Fatalf("b2.Items = %+v, want only keptURL with preserved StagedFile %q", b2.Items, keptStaged)
	}
	if len(b2.Attachments) != 1 || b2.Attachments[0].Name != keptStaged {
		t.Fatalf("b2.Attachments = %+v, want preserved overflow attachment", b2.Attachments)
	}
	if len(b2.UnresolvedLinks) != 2 || !b2.UnresolvedLinks[0].Hydrated || b2.UnresolvedLinks[1].Hydrated {
		t.Fatalf("b2.UnresolvedLinks = %+v", b2.UnresolvedLinks)
	}

	// If the overflow attachment is removed from disk, Hydrate resets Hydrated to false so MCP can re-fetch it.
	if err := os.Remove(filepath.Join(st.Root, "kw-88", "attachments", keptStaged)); err != nil {
		t.Fatal(err)
	}
	b3, err := h.Hydrate(context.Background(), Input{Ticket: tk2})
	if err != nil {
		t.Fatalf("Hydrate #3 = %v", err)
	}
	if len(b3.Items) != 0 || b3.UnresolvedLinks[0].Hydrated {
		t.Fatalf("b3 = %+v, want broken MCP item dropped and Hydrated reset to false", b3)
	}
}

type fakeGitHubRefSource struct {
	data GitHubRefData
	err  error
	seen []string
}

func (f *fakeGitHubRefSource) ResolveURLs(_ context.Context, urls []string) (GitHubRefData, error) {
	f.seen = append(f.seen, urls...)
	return f.data, f.err
}

func TestHydrateJiraMediaMappingLinkedCommentsGitHubRefsAndFiles(t *testing.T) {
	t.Parallel()
	pngHeader := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR")
	js := &fakeJiraSource{
		data: JiraData{
			MediaRefs: []MediaRef{{ID: "med-1", Alt: "login-error.png"}},
			Attachments: []JiraAttachment{
				{ID: "att-1", Filename: "login-error.png", MIME: "image/png", Size: int64(len(pngHeader)), ContentURL: "https://acme.atlassian.net/att/1"},
			},
			LinkedIssues: []JiraLinkedIssue{{
				Key: "KW-91", Relation: "blocks", Summary: "Related", Status: "Open",
				URL:         "https://acme.atlassian.net/browse/KW-91",
				Description: "Linked body",
				Comments:    []Remark{{ByOwner: true, Body: "Owner note on linked issue"}},
			}},
		},
		files: map[string][]byte{"https://acme.atlassian.net/att/1": pngHeader},
	}
	ghRefURL := "https://github.com/acme/svc/pull/77"
	refs := &fakeGitHubRefSource{
		data: GitHubRefData{
			Items:        []GitHubRefItem{{ID: "ghref-pr-77", Kind: "linked_pr", Title: "acme/svc#77: Fix cache", URL: ghRefURL, Body: "diffstat"}},
			ResolvedURLs: []string{ghRefURL},
		},
	}
	st := Store{Root: t.TempDir()}
	h := Hydrator{
		Store: st,
		Config: func() (ctxbundle.Config, error) {
			return ctxbundle.Config{Limits: ctxbundle.LimitsConfig{MaxFiles: 1}}, nil
		},
		AgentMarker: testAgentMarker,
	}
	b, err := h.Hydrate(context.Background(), Input{
		Ticket:     Ticket{RecordID: "KW-90", Source: "jira", Key: "KW-90", Body: "Follow-up to " + ghRefURL},
		Jira:       js,
		GitHubRefs: refs,
	})
	if err != nil {
		t.Fatalf("Hydrate = %v", err)
	}
	if len(refs.seen) != 1 || refs.seen[0] != ghRefURL {
		t.Fatalf("GitHubRefs.ResolveURLs saw %v, want [%s]", refs.seen, ghRefURL)
	}
	if len(b.UnresolvedLinks) != 0 {
		t.Fatalf("resolved GitHub PR fell into UnresolvedLinks: %+v", b.UnresolvedLinks)
	}
	// Overflow staging must not be blocked by Limits.MaxFiles=1 (which is consumed by login-error.png).
	var foundLinkedComment, foundPR bool
	for _, it := range b.Items {
		if it.StagedFile == "" {
			t.Errorf("non-empty item %q missing overflow StagedFile despite MaxFiles=1", it.ID)
		}
		if strings.Contains(it.Body, "Owner note on linked issue") {
			foundLinkedComment = true
		}
		if it.URL == ghRefURL {
			foundPR = true
		}
	}
	if !foundLinkedComment || !foundPR {
		t.Fatalf("Items = %+v, want linked issue comment and resolved GitHub PR", b.Items)
	}
	var foundMappedPNG bool
	for _, att := range b.Attachments {
		if att.OrigName == "login-error.png" && strings.Contains(att.Summary, "med-1") {
			foundMappedPNG = true
		}
	}
	if !foundMappedPNG {
		t.Fatalf("Attachments = %+v, want login-error.png mapped to MediaRef med-1", b.Attachments)
	}

	// GitHub non-image file attachments (.har / .log) are downloaded and scrubbed.
	harBytes := []byte(`{"log":{"entries":[{"request":{"url":"https://api.example.com/x","headers":[{"name":"Authorization","value":"Bearer topsecret"}]}}]}}`)
	fileURL := "https://github.com/user-attachments/files/42/capture.har"
	gs := &fakeGitHubSource{
		data:  GitHubData{FileURLs: []string{fileURL}},
		files: map[string][]byte{fileURL: harBytes},
	}
	gb, err := (Hydrator{Store: st, AgentMarker: testAgentMarker}).Hydrate(context.Background(), Input{
		Ticket: Ticket{RecordID: "o-r-42-abc123", Source: "github", Key: "o/r#42"},
		GitHub: gs,
	})
	if err != nil {
		t.Fatalf("Hydrate(github file) = %v", err)
	}
	if len(gb.Attachments) != 1 || gb.Attachments[0].OrigName != "capture.har" {
		t.Fatalf("GitHub file attachments = %+v", gb.Attachments)
	}
	rawHAR, err := os.ReadFile(filepath.Join(st.Root, "o-r-42-abc123", "attachments", gb.Attachments[0].Name))
	if err != nil {
		t.Fatalf("read staged HAR: %v", err)
	}
	if strings.Contains(string(rawHAR), "topsecret") {
		t.Fatal("staged HAR leaked Authorization header secret")
	}
}

func TestHydrateAllUnifiedNativeAndMCPWithDiscussion(t *testing.T) {
	t.Parallel()
	pngHeader := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR")
	js := &fakeJiraSource{
		data: JiraData{
			Comments: []Remark{{ByOwner: true, Body: "See initial spec https://docs.example.com/v1"}},
			Attachments: []JiraAttachment{
				{ID: "1", Filename: "shot.png", MIME: "image/png", Size: int64(len(pngHeader)), ContentURL: "https://acme.atlassian.net/att/1"},
			},
		},
		files: map[string][]byte{"https://acme.atlassian.net/att/1": pngHeader},
	}
	ghRefURL := "https://github.com/acme/svc/blob/1234567890abcdef1234567890abcdef12345678/main.go#L1"
	refs := &fakeGitHubRefSource{
		data: GitHubRefData{
			Items:        []GitHubRefItem{{ID: "gh-blob-1", Kind: "permalink", Title: "acme/svc main.go", URL: ghRefURL, Body: "1: package main"}},
			ResolvedURLs: []string{ghRefURL},
		},
	}

	var stagedDirs []string
	var stagedModeOK bool
	stub := &stubMCPRunner{
		fn: func(_ context.Context, in MCPPassInput) (MCPPassResult, error) {
			stagedDirs = append(stagedDirs, in.ContextDir)
			if in.ContextDir != "" {
				entries, err := os.ReadDir(in.ContextDir)
				if err == nil && len(entries) > 0 {
					info, serr := os.Stat(filepath.Join(in.ContextDir, entries[0].Name()))
					if serr == nil && info.Mode().Perm() == 0o400 {
						stagedModeOK = true
					}
				}
			}
			var items []MCPItemResult
			for _, ln := range in.Links {
				items = append(items, MCPItemResult{
					URL:   ln.URL,
					Tool:  "docs/search_docs",
					Kind:  "remotelink",
					Title: "Doc " + ln.URL,
					Body:  "Hydrated body for " + ln.URL,
				})
			}
			return MCPPassResult{
				Items:     items,
				Telemetry: &MCPTelemetry{Rounds: 1},
			}, nil
		},
	}

	st := Store{Root: t.TempDir()}
	h := Hydrator{
		Store: st,
		MCP:   stub,
		Config: func() (ctxbundle.Config, error) {
			return ctxbundle.Config{
				MCP: ctxbundle.MCPConfig{
					Servers: []ctxbundle.MCPServerConfig{{Name: "docs", Tools: []string{"search_docs"}}},
				},
			}, nil
		},
		AgentMarker: testAgentMarker,
	}

	// Invalid record id fails before invoking MCP.
	if _, _, err := h.HydrateAll(context.Background(), AllInput{Ticket: Ticket{RecordID: "../bad"}}); err == nil || stub.calls != 0 {
		t.Fatalf("HydrateAll(invalid id) err=%v calls=%d", err, stub.calls)
	}

	// Pass 1: native hydration + Discussion GitHub ref + conditional 0400 MCP staging + cleanup.
	allIn := AllInput{
		Ticket:           Ticket{RecordID: "KW-123", Source: "jira", Key: "KW-123", Repo: "svc", Title: "Unify hydrator"},
		Jira:             js,
		GitHubRefs:       refs,
		Scope:            MCPScopeTriage,
		Checkout:         t.TempDir(),
		RepoFiles:        []string{"main.go"},
		DiscussionRounds: []DiscussionRound{{ID: "discussion-1", CommentIDs: []string{"c-owner"}, Reply: "Check " + ghRefURL}},
	}
	b1, tel1, err := h.HydrateAll(context.Background(), allIn)
	if err != nil {
		t.Fatalf("HydrateAll #1 = %v", err)
	}
	if stub.calls != 1 || tel1 == nil || tel1.Outcome != "hydrated" {
		t.Fatalf("pass #1 calls=%d tel=%+v", stub.calls, tel1)
	}
	if len(refs.seen) != 1 || refs.seen[0] != ghRefURL {
		t.Fatalf("GitHubRefs saw %v, want [%s] from Discussion", refs.seen, ghRefURL)
	}
	if len(stagedDirs) != 1 || stagedDirs[0] == "" || !stagedModeOK {
		t.Fatalf("stagedDirs=%v stagedModeOK=%v, want temp 0400 ContextDir during MCP", stagedDirs, stagedModeOK)
	}
	if _, statErr := os.Stat(stagedDirs[0]); !os.IsNotExist(statErr) {
		t.Fatalf("temp MCP ContextDir %q was not cleaned up after HydrateAll: %v", stagedDirs[0], statErr)
	}
	if stub.in[0].Scope != MCPScopeTriage || stub.in[0].Checkout != allIn.Checkout || len(stub.in[0].RepoFiles) != 1 {
		t.Fatalf("MCPPassInput = %+v", stub.in[0])
	}
	if !b1.HasNonOverflowAttachments() || b1.MCPFingerprint == "" {
		t.Fatalf("b1 missing attachment or fingerprint: %+v", b1)
	}

	// Pass 2: unchanged inputs fast-skip MCP with zero tokens and do not re-download attachment.
	b2, tel2, err := h.HydrateAll(context.Background(), allIn)
	if err != nil {
		t.Fatalf("HydrateAll #2 = %v", err)
	}
	if stub.calls != 1 || tel2 != nil || js.downloads != 1 {
		t.Fatalf("pass #2 calls=%d tel=%+v downloads=%d, want fast-skip and cached download", stub.calls, tel2, js.downloads)
	}
	if len(b2.Items) != len(b1.Items) {
		t.Fatalf("pass #2 items=%d, want %d", len(b2.Items), len(b1.Items))
	}

	// Pass 3: new Discussion URL invalidates MCPFingerprint and hydrates the new link.
	allIn.DiscussionRounds = append(allIn.DiscussionRounds, DiscussionRound{ID: "discussion-2", Reply: "Also read https://docs.example.com/v2"})
	b3, tel3, err := h.HydrateAll(context.Background(), allIn)
	if err != nil {
		t.Fatalf("HydrateAll #3 = %v", err)
	}
	if stub.calls != 2 || tel3 == nil || tel3.Outcome != "hydrated" {
		t.Fatalf("pass #3 calls=%d tel=%+v", stub.calls, tel3)
	}
	if len(b3.UnresolvedLinks) != 2 || !b3.UnresolvedLinks[1].Hydrated {
		t.Fatalf("pass #3 UnresolvedLinks = %+v, want second Discussion link hydrated", b3.UnresolvedLinks)
	}

	// Pass 4: owner remark already recorded in Discussion is not duplicated as a comment
	// item, while any URL inside it is still extracted natively.
	js.data.Comments = append(js.data.Comments, Remark{ByOwner: true, Body: "Also read https://docs.example.com/v2"})
	b4, _, err := h.HydrateAll(context.Background(), allIn)
	if err != nil {
		t.Fatalf("HydrateAll #4 = %v", err)
	}
	for _, it := range b4.Items {
		if it.Kind == "comment" && strings.Contains(it.Body, "Also read https://docs.example.com/v2") {
			t.Fatalf("HydrateAll #4 duplicated Discussion owner reply as comment item: %+v", it)
		}
	}
	if len(b4.UnresolvedLinks) != 2 {
		t.Fatalf("HydrateAll #4 lost URLs from skipped owner reply: %+v", b4.UnresolvedLinks)
	}
}

func TestHydrateFiltersPlaceholderAndCodeSpanLinks(t *testing.T) {
	t.Parallel()
	refs := &fakeGitHubRefSource{}
	js := &fakeJiraSource{
		data: JiraData{
			DescriptionLinks: []LinkRef{
				{Text: "Example ellipsis", URL: "https://app.coderabbit.ai/..."},
				{Text: "Template GitHub URL", URL: "https://github.com/<owner>/<repo>/pull/1"},
				{Text: "Brace template", URL: "https://api.example.com/{org}/items"},
				{Text: "Real doc", URL: "https://docs.example.com/spec"},
			},
			RemoteLinks: []JiraRemoteLink{
				{Title: "Placeholder remote", URL: "https://example.com/.../tail"},
			},
		},
	}
	h := Hydrator{Store: Store{Root: t.TempDir()}}
	b, err := h.Hydrate(context.Background(), Input{
		Ticket: Ticket{
			RecordID: "KW-125",
			Source:   "jira",
			Key:      "KW-125",
			Repo:     "svc",
			Title:    "Filter placeholders",
			Body: "Ignore `https://app.coderabbit.ai/...` and `https://github.com/o/r/pull/2`.\n" +
				"```\nhttps://example.com/in-fence\n```\n" +
				"Keep https://docs.example.com/live.",
		},
		Jira:       js,
		GitHubRefs: refs,
	})
	if err != nil {
		t.Fatalf("Hydrate = %v", err)
	}
	if len(refs.seen) != 0 {
		t.Fatalf("GitHubRefs saw placeholder/code URLs: %v", refs.seen)
	}
	if len(b.UnresolvedLinks) != 2 {
		t.Fatalf("UnresolvedLinks = %+v, want 2 concrete links", b.UnresolvedLinks)
	}
	if b.UnresolvedLinks[0].URL != "https://docs.example.com/live" || b.UnresolvedLinks[1].URL != "https://docs.example.com/spec" {
		t.Fatalf("UnresolvedLinks = %+v, want live and spec URLs only", b.UnresolvedLinks)
	}
}

func TestCheckDownloadLimitsMediaSniffingAndNativeHelpers(t *testing.T) {
	t.Parallel()
	limits := ctxbundle.Limits{MaxFiles: 2, MaxFileBytes: 10 << 20, MaxTotalBytes: 20 << 20}
	dl := &downloadState{limits: limits, fileCount: 2}
	if got := checkDownloadLimits(context.Background(), dl, downloadSpec{}); !strings.Contains(got, "max_files") {
		t.Errorf("checkDownloadLimits(max_files) = %q, want max_files reason", got)
	}
	dl.fileCount = 0
	if got := checkDownloadLimits(context.Background(), dl, downloadSpec{declared: 11 << 20}); !strings.Contains(got, "max_file_mb") {
		t.Errorf("checkDownloadLimits(max_file_mb) = %q, want max_file_mb reason", got)
	}
	dl.totalBytes = 15 << 20
	if got := checkDownloadLimits(context.Background(), dl, downloadSpec{declared: 6 << 20}); !strings.Contains(got, "max_total_mb") {
		t.Errorf("checkDownloadLimits(max_total_mb) = %q, want max_total_mb reason", got)
	}
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	dl.totalBytes = 0
	if got := checkDownloadLimits(canceledCtx, dl, downloadSpec{}); got == "" {
		t.Error("checkDownloadLimits(canceled) = empty, want context error")
	}

	for _, tc := range []struct {
		name string
		raw  []byte
		want string
	}{
		{name: "mp4", raw: []byte{0, 0, 0, 20, 'f', 't', 'y', 'p', 'i', 's', 'o', 'm'}, want: "video/mp4"},
		{name: "quicktime", raw: []byte{0, 0, 0, 20, 'f', 't', 'y', 'p', 'q', 't', ' ', ' '}, want: "video/quicktime"},
		{name: "webm", raw: []byte{0x1a, 0x45, 0xdf, 0xa3, 0x01}, want: "video/webm"},
		{name: "wav", raw: []byte("RIFF\x00\x00\x00\x00WAVEfmt "), want: "audio/wav"},
		{name: "mp3-id3", raw: []byte("ID3\x03\x00"), want: "audio/mpeg"},
		{name: "mp3-sync", raw: []byte{0xff, 0xfb, 0x90, 0x00}, want: "audio/mpeg"},
		{name: "plain", raw: []byte("hello world"), want: ""},
	} {
		if got := sniffMediaMagic(tc.raw); got != tc.want {
			t.Errorf("sniffMediaMagic(%s) = %q, want %q", tc.name, got, tc.want)
		}
	}

	synCredURL := "https://user:pass@github.com/o/r/pull/9"
	ghURLs := collectGitHubRefURLs([]linkCandidate{
		{url: "https://github.com/o/r/pull/1"},
		{url: "https://github.com/o/r/pull/1"},
		{url: "https://github.com/o/r/pull/2"},
		{url: "https://github.com/<o>/<r>/pull/3"},
		{url: "https://docs.example.com/not-gh"},
		{url: synCredURL},
	}, map[string]bool{"https://github.com/o/r/pull/2": true})
	if len(ghURLs) != 1 || ghURLs[0] != "https://github.com/o/r/pull/1" {
		t.Fatalf("collectGitHubRefURLs = %v, want [https://github.com/o/r/pull/1]", ghURLs)
	}

	atts := []JiraAttachment{
		{ID: "10", Filename: "first.png", MIME: "image/png", ContentURL: "https://jira.example/10"},
		{ID: "20", Filename: "second.png", MIME: "image/png", ContentURL: "https://jira.example/content/uuid-20"},
		{ID: "30", Filename: "notes.txt", MIME: "text/plain", ContentURL: "https://jira.example/30"},
	}
	labels := mapJiraMediaToAttachments([]MediaRef{
		{ID: "uuid-20", Alt: "second.png"},
		{Alt: "first.png"},
	}, nil, atts)
	if labels[1] != "inline media #1 (id: uuid-20)" || labels[0] != "inline media #2" {
		t.Fatalf("mapJiraMediaToAttachments = %v, want idx 1 and idx 0 labeled", labels)
	}
}

func TestProcessDownloadScrubsCredentialURLs(t *testing.T) {
	t.Parallel()
	attDir := t.TempDir()
	h := Hydrator{}
	limits := (ctxbundle.Config{}).EffectiveLimits()
	pngHeader := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR")

	userPass := "download-secret-pass"
	userinfoURL := "https://" + "alice:" + userPass + "@files.example.com/att/1"
	synToken := "gh" + "p_" + strings.Repeat("d", 36)
	tokenURL := "https://files.example.com/att/2?token=" + synToken
	cleanURL := "https://files.example.com/att/clean"

	dl := &downloadState{
		limits: limits,
		attDir: attDir,
		cached: map[string]ctxbundle.Attachment{
			"cached-cred": {
				Name:     "cached.txt",
				SourceID: "cached-cred",
				Kind:     "text",
				Size:     5,
				SHA256:   "abc",
				URL:      userinfoURL,
			},
		},
	}

	writePayload := func(payload []byte) func(io.Writer, int64) (int64, error) {
		return func(dst io.Writer, _ int64) (int64, error) {
			n, err := dst.Write(payload)
			return int64(n), err
		}
	}

	txtAtt := h.processDownload(context.Background(), dl, downloadSpec{
		sourceID: "txt-userinfo",
		source:   "jira",
		origName: "notes.txt",
		url:      userinfoURL,
		fetch:    writePayload([]byte("plain text note")),
	})
	if txtAtt.Kind != "text" || txtAtt.URL != "" {
		t.Errorf("text attachment with userinfo URL: Kind=%q, URL empty=%v, want Kind=text and empty URL", txtAtt.Kind, txtAtt.URL == "")
	}

	binAtt := h.processDownload(context.Background(), dl, downloadSpec{
		sourceID: "bin-token",
		source:   "github",
		origName: "shot.png",
		url:      tokenURL,
		fetch:    writePayload(pngHeader),
	})
	if binAtt.Kind != "image" || binAtt.URL != "" {
		t.Errorf("binary attachment with token URL: Kind=%q, URL empty=%v, want Kind=image and empty URL", binAtt.Kind, binAtt.URL == "")
	}

	skipUserinfo := h.processDownload(context.Background(), dl, downloadSpec{
		sourceID: "skip-userinfo",
		source:   "jira",
		origName: "big.bin",
		url:      userinfoURL,
		declared: limits.MaxFileBytes + 1,
	})
	if skipUserinfo.Kind != "skipped" || skipUserinfo.URL != "" {
		t.Errorf("skipped attachment with userinfo URL: Kind=%q, URL empty=%v, want Kind=skipped and empty URL", skipUserinfo.Kind, skipUserinfo.URL == "")
	}

	skipToken := h.processDownload(context.Background(), dl, downloadSpec{
		sourceID: "skip-token",
		source:   "jira",
		origName: "fail.txt",
		url:      tokenURL,
		fetch: func(io.Writer, int64) (int64, error) {
			return 0, errors.New("fetch failed for " + tokenURL)
		},
	})
	if skipToken.Kind != "skipped" || skipToken.URL != "" || strings.Contains(skipToken.SkippedReason, synToken) {
		t.Errorf("skipped attachment with token URL: Kind=%q, URL empty=%v, reason redacted=%v", skipToken.Kind, skipToken.URL == "", !strings.Contains(skipToken.SkippedReason, synToken))
	}

	cachedAtt := h.processDownload(context.Background(), dl, downloadSpec{
		sourceID: "cached-cred",
		source:   "jira",
		origName: "cached.txt",
		url:      userinfoURL,
	})
	if cachedAtt.Kind != "text" || cachedAtt.URL != "" {
		t.Errorf("cached attachment with userinfo URL: Kind=%q, URL empty=%v, want Kind=text and empty URL", cachedAtt.Kind, cachedAtt.URL == "")
	}

	cleanOK := h.processDownload(context.Background(), dl, downloadSpec{
		sourceID: "clean-ok",
		source:   "jira",
		origName: "clean.txt",
		url:      cleanURL,
		fetch:    writePayload([]byte("clean content")),
	})
	if cleanOK.Kind != "text" || cleanOK.URL != cleanURL {
		t.Errorf("clean text attachment = (Kind=%q, URL=%q), want (text, %q)", cleanOK.Kind, cleanOK.URL, cleanURL)
	}

	cleanSkip := h.processDownload(context.Background(), dl, downloadSpec{
		sourceID: "clean-skip",
		source:   "jira",
		origName: "clean-big.bin",
		url:      cleanURL,
		declared: limits.MaxFileBytes + 1,
	})
	if cleanSkip.Kind != "skipped" || cleanSkip.URL != cleanURL {
		t.Errorf("clean skipped attachment = (Kind=%q, URL=%q), want (skipped, %q)", cleanSkip.Kind, cleanSkip.URL, cleanURL)
	}
}
