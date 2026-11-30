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

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/tickets"
	"github.com/jkjamies/agy-sdlc/internal/platform/ctxbundle"
	"github.com/jkjamies/agy-sdlc/internal/publisher/publish"
)

type fakeJiraSource struct {
	data      tickets.JiraHydrateData
	err       error
	files     map[string][]byte
	downloads int
}

func (f *fakeJiraSource) Name() string                                   { return "jira" }
func (f *fakeJiraSource) Find(context.Context) ([]tickets.Ticket, error) { return nil, nil }
func (f *fakeJiraSource) Get(context.Context, string) (tickets.Ticket, bool, error) {
	return tickets.Ticket{}, false, nil
}
func (f *fakeJiraSource) Comment(context.Context, string, string) (time.Time, error) {
	return time.Time{}, nil
}
func (f *fakeJiraSource) Comments(context.Context, string, time.Time) ([]tickets.Remark, error) {
	return nil, nil
}
func (f *fakeJiraSource) Link(context.Context, string, string, string) error { return nil }
func (f *fakeJiraSource) Unlabel(context.Context, string) error              { return nil }
func (f *fakeJiraSource) UnlabelRepo(context.Context, string, string) (bool, error) {
	return false, nil
}
func (f *fakeJiraSource) HydrateData(context.Context, string) (tickets.JiraHydrateData, error) {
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
	data      tickets.GitHubHydrateData
	err       error
	files     map[string][]byte
	downloads int
}

func (f *fakeGitHubSource) Name() string                                   { return "github:demo" }
func (f *fakeGitHubSource) Find(context.Context) ([]tickets.Ticket, error) { return nil, nil }
func (f *fakeGitHubSource) Get(context.Context, string) (tickets.Ticket, bool, error) {
	return tickets.Ticket{}, false, nil
}
func (f *fakeGitHubSource) Comment(context.Context, string, string) (time.Time, error) {
	return time.Time{}, nil
}
func (f *fakeGitHubSource) Comments(context.Context, string, time.Time) ([]tickets.Remark, error) {
	return nil, nil
}
func (f *fakeGitHubSource) Link(context.Context, string, string, string) error { return nil }
func (f *fakeGitHubSource) Unlabel(context.Context, string) error              { return nil }
func (f *fakeGitHubSource) UnlabelRepo(context.Context, string, string) (bool, error) {
	return false, nil
}
func (f *fakeGitHubSource) HydrateData(context.Context, string) (tickets.GitHubHydrateData, error) {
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
		data: tickets.JiraHydrateData{
			DescriptionLinks: []tickets.ADFLink{{Text: "Runbook", URL: "https://acme.atlassian.net/wiki/1"}},
			Comments: []tickets.Remark{
				{ByOwner: true, Body: "The agent has a plan for this ticket " + publish.AgentMarker},
				{ByOwner: false, Body: "User comment with https://app.datadoghq.com/logs?q=err\n" + longBody},
			},
			Parent: &tickets.JiraLinkedIssue{
				Key: "KW-0", Relation: "parent", Summary: "Epic", Status: "Open", URL: "https://acme.atlassian.net/browse/KW-0",
			},
			RemoteLinks: []tickets.JiraRemoteLink{{URL: "https://docs.example.com/spec", Title: "External Spec"}},
			Attachments: []tickets.JiraAttachment{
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
		Store: st,
		Now:   func() time.Time { return time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC) },
		Fence: func(label string) string { return label + "-FIXED" },
	}
	rec := store.Record{
		ID:     "KW-12",
		Source: "jira",
		Ticket: tickets.Ticket{
			Source: "jira", Key: "KW-12", URL: "https://acme.atlassian.net/browse/KW-12",
			Body: "See https://newrelic.example.com/trace/1",
		},
	}

	b, err := h.Hydrate(context.Background(), rec, src, "Q&A reply https://grafana.example.com/d/1")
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
	b2, err := h.Hydrate(context.Background(), rec, src)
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
		data: tickets.GitHubHydrateData{
			Comments:    []tickets.Remark{{ByOwner: true, Body: "Check https://logs.example.com/gh"}},
			ImageURLs:   []string{"https://user-images.githubusercontent.com/1/shot.png"},
			LinkedItems: []tickets.GitHubLinkedItem{{Repo: "o/r", Number: 2, Title: "Sibling", State: "open", URL: "https://github.com/o/r/issues/2", Body: "body"}},
		},
		files: map[string][]byte{"https://user-images.githubusercontent.com/1/shot.png": pngHeader},
	}
	st := Store{Root: t.TempDir()}
	h := Hydrator{Store: st}
	rec := store.Record{ID: "o-r-1-abc123", Source: "github:r", Ticket: tickets.Ticket{Source: "github", Key: "o/r#1"}}
	b, err := h.Hydrate(context.Background(), rec, gs)
	if err != nil {
		t.Fatalf("Hydrate(github) = %v", err)
	}
	if len(b.Items) != 2 || len(b.Attachments) != 1 || b.Attachments[0].Kind != "image" {
		t.Fatalf("github bundle = %+v", b)
	}

	// When Native.Off is true, cached bundle is returned without calling source again.
	gs.err = errors.New("must not be called")
	hOff := Hydrator{
		Store: st,
		Config: func() (ctxbundle.Config, error) {
			return ctxbundle.Config{Native: ctxbundle.NativeConfig{Off: true}}, nil
		},
	}
	cached, err := hOff.Hydrate(context.Background(), rec, gs)
	if err != nil {
		t.Fatalf("Hydrate(off) = %v", err)
	}
	if len(cached.Attachments) != 1 {
		t.Fatalf("Hydrate(off) = %+v, want cached attachment", cached)
	}
}
