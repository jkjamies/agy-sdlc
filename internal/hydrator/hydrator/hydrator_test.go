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

	"github.com/jkjamies/agy-sdlc/internal/platform/agentrt"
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
	if len(b.Items) != 2 || len(b.Attachments) != 1 || b.Attachments[0].Kind != "image" {
		t.Fatalf("github bundle = %+v", b)
	}

	// When a subsequent HydrateData call fails, Hydrate records a warning and preserves cached items and attachments.
	gs.err = errors.New("temporary github outage")
	cached, err := h.Hydrate(context.Background(), in)
	if err != nil {
		t.Fatalf("Hydrate(fallback) = %v", err)
	}
	if len(cached.Items) != 2 || len(cached.Attachments) != 1 || len(cached.Warnings) == 0 {
		t.Fatalf("Hydrate(fallback) = %+v, want cached items, attachment, and warning", cached)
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
	if len(b.Attachments) != 1 || b.Attachments[0].Kind != "image" || b.Attachments[0].URL != cleanURL {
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
	if gs.downloads != 1 || len(b2.Attachments) != 1 || b2.Attachments[0].URL != cleanURL {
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
		fn: func(context.Context, agentrt.MCPTurnRequest) (agentrt.Run, error) {
			return mustStructuredRun(t, mcpStructuredOutput{
				Items: []MCPItemResult{
					{URL: keptURL, Tool: "docs/search_docs", Kind: "mcp", Title: "Kept Doc", Body: hugeMCPBody},
					{URL: removedURL, Tool: "docs/search_docs", Kind: "mcp", Title: "Removed Doc", Body: "short body"},
				},
			}, agentrt.Envelope{}), nil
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
