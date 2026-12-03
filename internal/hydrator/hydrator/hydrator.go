package hydrator

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jkjamies/agy-sdlc/internal/platform/ctxbundle"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/secretscan"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

// Ticket carries the ticket metadata needed to hydrate native and MCP context.
type Ticket struct {
	RecordID       string
	Source         string
	Key            string
	URL            string
	Title          string
	Body           string
	Repo           string
	Repos          []string
	CandidateRepos []string
}

// Remark is one pre-pickup comment on a ticket.
type Remark struct {
	ByOwner bool
	Body    string
	Created time.Time
}

// LinkRef is a structured hyperlink discovered in ticket content.
type LinkRef struct {
	Text string
	URL  string
}

// JiraAttachment describes one attachment on a Jira issue.
type JiraAttachment struct {
	ID         string
	Filename   string
	MIME       string
	Size       int64
	ContentURL string
	Created    time.Time
}

// JiraRemoteLink describes a remote link attached to a Jira issue.
type JiraRemoteLink struct {
	URL          string
	Title        string
	Relationship string
}

// JiraLinkedIssue describes a parent or linked Jira issue.
type JiraLinkedIssue struct {
	Key         string
	Relation    string
	Summary     string
	Status      string
	URL         string
	Description string
	Links       []LinkRef
}

// JiraData holds deterministic native context fetched for one Jira issue.
type JiraData struct {
	DescriptionLinks []LinkRef
	MediaIDs         []string
	Comments         []Remark
	CommentLinks     []LinkRef
	Attachments      []JiraAttachment
	Parent           *JiraLinkedIssue
	LinkedIssues     []JiraLinkedIssue
	RemoteLinks      []JiraRemoteLink
	Warnings         []string
}

// GitHubLinkedItem summarizes one same-org GitHub issue or pull request referenced in a ticket.
type GitHubLinkedItem struct {
	Repo   string
	Number int
	IsPR   bool
	Title  string
	State  string
	URL    string
	Body   string
}

// GitHubData holds pre-pickup comments, embedded image URLs, and same-org linked items.
type GitHubData struct {
	Comments       []Remark
	ImageURLs      []string
	KnownImageURLs []string
	LinkedItems    []GitHubLinkedItem
	Warnings       []string
}

// JiraSource provides deterministic native hydration reads for Jira issues.
type JiraSource interface {
	HydrateData(ctx context.Context, key string) (JiraData, error)
	DownloadAttachment(ctx context.Context, contentURL string, dst io.Writer, maxBytes int64) (int64, error)
}

// GitHubSource provides deterministic native hydration reads for GitHub issues.
type GitHubSource interface {
	HydrateData(ctx context.Context, key string) (GitHubData, error)
	DownloadImage(ctx context.Context, rawURL string, dst io.Writer, maxBytes int64) (int64, error)
}

// Input bundles the ticket descriptor, optional source reader, and discussion text for Hydrate.
type Input struct {
	Ticket     Ticket
	Jira       JiraSource
	GitHub     GitHubSource
	ExtraTexts []string
}

// Hydrator fetches, scrubs, caches, and bounds native ticket context.
type Hydrator struct {
	Store       Store
	Config      func() (ctxbundle.Config, error)
	Now         func() time.Time
	Fence       func(label string) string
	AgentMarker string
	// MCP executes optional Layer 2b read-only MCP context hydration when non-nil.
	MCP MCPRunner
	// MCPCatalog optionally loads cached MCP tool descriptions for Layer 2b prompts.
	MCPCatalog func() (ctxbundle.MCPCatalog, bool, error)
	// MCPPlansDir optionally receives live Stage: "hydrate" progress files and step logs.
	MCPPlansDir string
	// MCPModel selects the model ID and explanation for Layer 2b hydration passes.
	MCPModel func() (string, string, error)
	// MCPTimeout and MCPMaxDuration optionally override per-pass hydration timeouts.
	MCPTimeout     time.Duration
	MCPMaxDuration time.Duration
}

const (
	perItemInlineBytes = 2048
	inlinePreviewBytes = 400
	scanChunkBytes     = 1 << 20
	scanOverlapBytes   = 4 << 10
)

func (h Hydrator) now() time.Time {
	if h.Now != nil {
		return h.Now()
	}
	return time.Now()
}

func (h Hydrator) fence(label, body string) string {
	mark := label + "-" + strings.ToLower(rand.Text())
	if h.Fence != nil {
		mark = h.Fence(label)
	}
	clean := strings.ReplaceAll(body, mark, "")
	return "<<<" + mark + "\n" + clean + "\n" + mark + ">>>\n"
}

func (h Hydrator) loadConfig() (ctxbundle.Config, error) {
	if h.Config == nil {
		return ctxbundle.Config{}, nil
	}
	cfg, err := h.Config()
	if err != nil {
		return ctxbundle.Config{}, err
	}
	if err := cfg.Validate(); err != nil {
		return ctxbundle.Config{}, err
	}
	return cfg, nil
}

// Hydrate fetches native context for in.Ticket from its configured source, scrubs credentials,
// caches attachments and bundle.json on disk, and returns an inline-bounded Bundle.
func (h Hydrator) Hydrate(ctx context.Context, in Input) (ctxbundle.Bundle, error) {
	rec := in.Ticket
	if !ctxbundle.ValidRecordID(rec.RecordID) {
		return ctxbundle.Bundle{}, fmt.Errorf("invalid record id %q", rec.RecordID)
	}
	cfg, err := h.loadConfig()
	if err != nil {
		return ctxbundle.Bundle{}, err
	}
	limits := cfg.EffectiveLimits()
	existing, haveExisting, _ := h.Store.Load(rec.RecordID)

	b := ctxbundle.Bundle{Version: 1, RecordID: rec.RecordID, Updated: h.now().UTC()}
	knownURLs := map[string]bool{}
	if rec.URL != "" {
		knownURLs[rec.URL] = true
	}
	attDir, err := h.Store.AttachmentsDir(rec.RecordID)
	if err != nil {
		return ctxbundle.Bundle{}, err
	}
	cachedAtt := indexCachedAttachments(h.Store, rec.RecordID, existing)
	dlState := &downloadState{limits: limits, attDir: attDir, cached: cachedAtt}
	var linkCandidates []linkCandidate
	for _, u := range ctxbundle.ExtractURLs(rec.Body) {
		linkCandidates = append(linkCandidates, linkCandidate{url: u, source: "ticket"})
	}
	for _, extra := range in.ExtraTexts {
		for _, u := range ctxbundle.ExtractURLs(extra) {
			linkCandidates = append(linkCandidates, linkCandidate{url: u, source: "discussion"})
		}
	}

	switch {
	case rec.Source == task.SourceJira && in.Jira != nil:
		h.hydrateJira(ctx, rec, in.Jira, existing, haveExisting, dlState, knownURLs, &linkCandidates, &b)
	case rec.Source == task.SourceGitHub && in.GitHub != nil:
		h.hydrateGitHub(ctx, rec, in.GitHub, existing, haveExisting, dlState, knownURLs, &linkCandidates, &b)
	}

	b.UnresolvedLinks = mergeLinks(linkCandidates, knownURLs, existing.UnresolvedLinks, &b.Warnings)
	h.preserveMCPItems(rec.RecordID, existing, &b)
	if err := h.spillOverflow(rec.RecordID, attDir, limits, &b); err != nil {
		b.Warnings = append(b.Warnings, redactText("overflow staging: "+err.Error()))
	}
	b.Attachments = dedupeAttachments(b.Attachments)
	if err := h.Store.Save(rec.RecordID, b); err != nil {
		return ctxbundle.Bundle{}, err
	}
	return b.InlineBounded(limits.MaxInlineBytes), nil
}

type linkCandidate struct {
	url    string
	title  string
	source string
}

type downloadState struct {
	limits     ctxbundle.Limits
	attDir     string
	cached     map[string]ctxbundle.Attachment
	totalBytes int64
	fileCount  int
}

func indexCachedAttachments(st Store, recordID string, b ctxbundle.Bundle) map[string]ctxbundle.Attachment {
	out := map[string]ctxbundle.Attachment{}
	for _, att := range b.Attachments {
		if att.SourceID == "" || att.Kind == "skipped" || att.SHA256 == "" {
			continue
		}
		if st.AttachmentExists(recordID, att.Name) {
			out[att.SourceID] = att
		}
	}
	return out
}

func (h Hydrator) hydrateJira(ctx context.Context, rec Ticket, js JiraSource, existing ctxbundle.Bundle, haveExisting bool, dl *downloadState, knownURLs map[string]bool, links *[]linkCandidate, b *ctxbundle.Bundle) {
	data, err := js.HydrateData(ctx, rec.Key)
	if err != nil {
		b.Warnings = append(b.Warnings, redactText("jira hydration: "+err.Error()))
		if haveExisting {
			b.Items = append(b.Items, existing.Items...)
			b.Attachments = append(b.Attachments, existing.Attachments...)
		}
		return
	}
	b.Warnings = append(b.Warnings, redactSlice(data.Warnings)...)
	for _, al := range data.DescriptionLinks {
		*links = append(*links, linkCandidate{url: al.URL, title: al.Text, source: "jira-description"})
	}
	addRemarkItems(rec.Source, h.AgentMarker, data.Comments, links, b)
	for _, cl := range data.CommentLinks {
		*links = append(*links, linkCandidate{url: cl.URL, title: cl.Text, source: "jira-comment"})
	}
	if data.Parent != nil {
		addJiraIssueItem("parent", *data.Parent, knownURLs, links, b)
	}
	for _, li := range data.LinkedIssues {
		addJiraIssueItem("linked_issue", li, knownURLs, links, b)
	}
	for i, rl := range data.RemoteLinks {
		*links = append(*links, linkCandidate{url: rl.URL, title: rl.Title, source: "jira-remotelink"})
		itemURL := rl.URL
		fallback := rl.URL
		if rules := credentialURLRules(rl.URL); len(rules) > 0 {
			itemURL = ""
			fallback = withheldRules(rules)
		}
		b.Items = append(b.Items, ctxbundle.Item{
			ID:     fmt.Sprintf("remotelink-%d", i+1),
			Kind:   "remotelink",
			Source: task.SourceJira,
			Title:  redactText(cmpOr(rl.Title, rl.Relationship, fallback)),
			URL:    itemURL,
		})
	}
	for _, att := range data.Attachments {
		if att.ContentURL != "" {
			knownURLs[att.ContentURL] = true
		}
		sourceID := "jira:" + cmpOr(att.ID, att.ContentURL, att.Filename)
		staged := h.processDownload(ctx, dl, downloadSpec{
			sourceID: sourceID,
			source:   task.SourceJira,
			origName: cmpOr(att.Filename, "attachment"),
			url:      att.ContentURL,
			declared: att.Size,
			fetch: func(dst io.Writer, maxB int64) (int64, error) {
				return js.DownloadAttachment(ctx, att.ContentURL, dst, maxB)
			},
		})
		b.Attachments = append(b.Attachments, staged)
	}
}

func (h Hydrator) hydrateGitHub(ctx context.Context, rec Ticket, gs GitHubSource, existing ctxbundle.Bundle, haveExisting bool, dl *downloadState, knownURLs map[string]bool, links *[]linkCandidate, b *ctxbundle.Bundle) {
	data, err := gs.HydrateData(ctx, rec.Key)
	if err != nil {
		b.Warnings = append(b.Warnings, redactText("github hydration: "+err.Error()))
		if haveExisting {
			b.Items = append(b.Items, existing.Items...)
			b.Attachments = append(b.Attachments, existing.Attachments...)
		}
		return
	}
	b.Warnings = append(b.Warnings, redactSlice(data.Warnings)...)
	addRemarkItems(task.SourceGitHub, h.AgentMarker, data.Comments, links, b)
	for _, li := range data.LinkedItems {
		if li.URL != "" {
			knownURLs[li.URL] = true
		}
		kindLabel := "issue"
		if li.IsPR {
			kindLabel = "PR"
		}
		itemKind := "linked_issue"
		itemID := fmt.Sprintf("gh-%s-%d", strings.ToLower(strings.ReplaceAll(li.Repo, "/", "-")), li.Number)
		title := fmt.Sprintf("%s#%d (%s, %s): %s", li.Repo, li.Number, kindLabel, li.State, li.Title)
		body := redactText(li.Body)
		for _, u := range ctxbundle.ExtractURLs(body) {
			*links = append(*links, linkCandidate{url: u, source: itemID})
		}
		b.Items = append(b.Items, ctxbundle.Item{
			ID:     itemID,
			Kind:   itemKind,
			Source: task.SourceGitHub,
			Title:  redactText(title),
			URL:    li.URL,
			Body:   body,
		})
	}
	for _, rawImg := range data.KnownImageURLs {
		if rawImg != "" {
			knownURLs[rawImg] = true
		}
	}
	for i, imgURL := range data.ImageURLs {
		knownURLs[imgURL] = true
		cleanURL := ctxbundle.StripURLQuery(imgURL)
		if cleanURL != "" {
			knownURLs[cleanURL] = true
		}
		orig := imageBaseName(cleanURL, i+1)
		staged := h.processDownload(ctx, dl, downloadSpec{
			sourceID: "ghimg:" + cleanURL,
			source:   task.SourceGitHub,
			origName: orig,
			url:      cleanURL,
			fetch:    func(dst io.Writer, maxB int64) (int64, error) { return gs.DownloadImage(ctx, imgURL, dst, maxB) },
		})
		b.Attachments = append(b.Attachments, staged)
	}
}

type downloadSpec struct {
	sourceID string
	source   string
	origName string
	url      string
	declared int64
	fetch    func(dst io.Writer, maxBytes int64) (int64, error)
}

func (h Hydrator) processDownload(ctx context.Context, dl *downloadState, spec downloadSpec) ctxbundle.Attachment {
	if cached, ok := dl.cached[spec.sourceID]; ok {
		dl.fileCount++
		dl.totalBytes += cached.Size
		return cached
	}
	skipped := func(reason, mime string, size int64) ctxbundle.Attachment {
		sum := sha256.Sum256([]byte(spec.sourceID + ":" + spec.origName))
		prefix := hex.EncodeToString(sum[:6])
		return ctxbundle.Attachment{
			Name:          ctxbundle.SafeAttachmentName(prefix, spec.origName),
			OrigName:      spec.origName,
			SourceID:      spec.sourceID,
			Source:        spec.source,
			MIME:          mime,
			Kind:          "skipped",
			Size:          size,
			URL:           spec.url,
			SkippedReason: redactText(reason),
		}
	}
	if dl.fileCount >= dl.limits.MaxFiles {
		return skipped(fmt.Sprintf("exceeded max_files (%d)", dl.limits.MaxFiles), "", spec.declared)
	}
	if spec.declared > dl.limits.MaxFileBytes {
		return skipped(fmt.Sprintf("exceeds max_file_mb (%d MiB)", dl.limits.MaxFileBytes>>20), "", spec.declared)
	}
	if spec.declared > 0 && dl.totalBytes+spec.declared > dl.limits.MaxTotalBytes {
		return skipped(fmt.Sprintf("exceeds max_total_mb (%d MiB)", dl.limits.MaxTotalBytes>>20), "", spec.declared)
	}
	if ctx.Err() != nil {
		return skipped(ctx.Err().Error(), "", spec.declared)
	}

	tmp, err := os.CreateTemp(dl.attDir, ".dl-*")
	if err != nil {
		return skipped(err.Error(), "", spec.declared)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	n, ferr := spec.fetch(tmp, dl.limits.MaxFileBytes)
	_ = tmp.Close()
	if ferr != nil {
		return skipped(ferr.Error(), "", max(n, spec.declared))
	}
	if dl.totalBytes+n > dl.limits.MaxTotalBytes {
		return skipped(fmt.Sprintf("exceeds max_total_mb (%d MiB)", dl.limits.MaxTotalBytes>>20), "", n)
	}

	sniffed, serr := sniffFileMIME(tmpPath)
	if serr != nil {
		return skipped(serr.Error(), "", n)
	}
	kind, allowed := ctxbundle.ClassifyAttachment(spec.origName, sniffed)
	if !allowed {
		return skipped("unsupported binary or archive type", sniffed, n)
	}
	if kind == "text" {
		att, ok, reason := h.finalizeTextAttachment(tmpPath, dl, spec, sniffed, n)
		if !ok {
			return skipped(reason, sniffed, n)
		}
		return att
	}

	shaHex, err := hashFile(tmpPath)
	if err != nil {
		return skipped(err.Error(), sniffed, n)
	}
	safeName := ctxbundle.SafeAttachmentName(shaHex, spec.origName)
	dstPath := filepath.Join(dl.attDir, safeName)
	if err := os.Chmod(tmpPath, layout.FileMode); err != nil {
		return skipped(err.Error(), sniffed, n)
	}
	if err := os.Rename(tmpPath, dstPath); err != nil {
		return skipped(err.Error(), sniffed, n)
	}
	cleanup = false
	dl.fileCount++
	dl.totalBytes += n
	return ctxbundle.Attachment{
		Name:     safeName,
		OrigName: spec.origName,
		SourceID: spec.sourceID,
		Source:   spec.source,
		MIME:     sniffed,
		Kind:     kind,
		Size:     n,
		SHA256:   shaHex,
		URL:      spec.url,
	}
}

func (h Hydrator) finalizeTextAttachment(tmpPath string, dl *downloadState, spec downloadSpec, sniffed string, rawSize int64) (ctxbundle.Attachment, bool, string) {
	f, err := os.Open(tmpPath)
	if err != nil {
		return ctxbundle.Attachment{}, false, err.Error()
	}
	defer f.Close()

	var textBytes []byte
	isHAR := strings.EqualFold(filepath.Ext(spec.origName), ".har")
	if isHAR {
		if rawSize > dl.limits.MaxScanBytes {
			textBytes = []byte(fmt.Sprintf("[har withheld: exceeds %d-byte secret-scan limit]", dl.limits.MaxScanBytes))
		} else {
			raw, rerr := io.ReadAll(io.LimitReader(f, dl.limits.MaxScanBytes+1))
			if rerr != nil {
				return ctxbundle.Attachment{}, false, rerr.Error()
			}
			scrubbed, _ := ctxbundle.SanitizeHAR(raw)
			if rules := secretscan.Found(string(scrubbed)); len(rules) > 0 {
				textBytes = []byte(withheldRules(rules))
			} else {
				textBytes = clipTextMiddle(scrubbed, dl.limits.MaxStagedTextBytes)
			}
		}
	} else {
		var rerr error
		textBytes, rerr = readBoundedScannedFile(f, dl.limits.MaxStagedTextBytes, dl.limits.MaxScanBytes)
		if rerr != nil {
			return ctxbundle.Attachment{}, false, rerr.Error()
		}
	}

	fenced := []byte(h.fence("ATTACHMENT", string(textBytes)))
	sum := sha256.Sum256(fenced)
	shaHex := hex.EncodeToString(sum[:])
	safeName := ctxbundle.SafeAttachmentName(shaHex, spec.origName)
	dstPath := filepath.Join(dl.attDir, safeName)
	if err := writeAtomicFile(dstPath, fenced, layout.FileMode); err != nil {
		return ctxbundle.Attachment{}, false, err.Error()
	}
	dl.fileCount++
	dl.totalBytes += int64(len(fenced))
	return ctxbundle.Attachment{
		Name:     safeName,
		OrigName: spec.origName,
		SourceID: spec.sourceID,
		Source:   spec.source,
		MIME:     sniffed,
		Kind:     "text",
		Size:     int64(len(fenced)),
		SHA256:   shaHex,
		URL:      spec.url,
		Fenced:   true,
	}, true, ""
}

func (h Hydrator) spillOverflow(recordID, attDir string, limits ctxbundle.Limits, b *ctxbundle.Bundle) error {
	inlineUsed := 0
	for i := range b.Items {
		it := &b.Items[i]
		if it.StagedFile != "" {
			inlineUsed += len(it.Body) + len(it.Title) + len(it.URL) + len(it.Ref)
			continue
		}
		bodyLen := len(it.Body)
		needSpill := bodyLen > perItemInlineBytes || (bodyLen > inlinePreviewBytes && inlineUsed+bodyLen > limits.MaxInlineBytes/2)
		if needSpill && bodyLen > 0 {
			fenced := []byte(h.fence("CONTEXT-ITEM", it.Body))
			sum := sha256.Sum256(fenced)
			shaHex := hex.EncodeToString(sum[:])
			orig := cmpOr(it.ID, "item") + ".md"
			safeName := ctxbundle.SafeAttachmentName(shaHex, orig)
			if err := writeAtomicFile(filepath.Join(attDir, safeName), fenced, layout.FileMode); err != nil {
				return err
			}
			it.StagedFile = safeName
			it.Body = clipUTF8(it.Body, inlinePreviewBytes) + "…"
			b.Attachments = append(b.Attachments, ctxbundle.Attachment{
				Name:     safeName,
				OrigName: orig,
				SourceID: "overflow:" + it.ID,
				Source:   it.Source,
				MIME:     "text/markdown",
				Kind:     "text",
				Size:     int64(len(fenced)),
				SHA256:   shaHex,
				Fenced:   true,
				Summary:  it.Title,
			})
		}
		inlineUsed += len(it.Body) + len(it.Title) + len(it.URL) + len(it.Ref)
	}
	_ = recordID
	return nil
}

func addRemarkItems(source, agentMarker string, remarks []Remark, links *[]linkCandidate, b *ctxbundle.Bundle) {
	idx := 0
	for _, r := range remarks {
		if isAgentTicketComment(r.Body, agentMarker) {
			continue
		}
		idx++
		body := redactText(strings.TrimSpace(r.Body))
		for _, u := range ctxbundle.ExtractURLs(body) {
			*links = append(*links, linkCandidate{url: u, source: source + "-comment"})
		}
		author := "commenter"
		if r.ByOwner {
			author = "owner"
		}
		b.Items = append(b.Items, ctxbundle.Item{
			ID:      fmt.Sprintf("comment-%d", idx),
			Kind:    "comment",
			Source:  source,
			Title:   fmt.Sprintf("Comment #%d", idx),
			Author:  author,
			Created: r.Created,
			Body:    body,
		})
	}
}

func addJiraIssueItem(kind string, li JiraLinkedIssue, knownURLs map[string]bool, links *[]linkCandidate, b *ctxbundle.Bundle) {
	if li.URL != "" {
		knownURLs[li.URL] = true
	}
	desc := redactText(li.Description)
	for _, al := range li.Links {
		*links = append(*links, linkCandidate{url: al.URL, title: al.Text, source: "jira-" + li.Key})
	}
	for _, u := range ctxbundle.ExtractURLs(desc) {
		*links = append(*links, linkCandidate{url: u, source: "jira-" + li.Key})
	}
	title := fmt.Sprintf("%s (%s, %s): %s", li.Key, li.Relation, li.Status, li.Summary)
	b.Items = append(b.Items, ctxbundle.Item{
		ID:     strings.ToLower(li.Key),
		Kind:   kind,
		Source: task.SourceJira,
		Title:  redactText(title),
		URL:    li.URL,
		Body:   desc,
	})
}

func credentialURLRules(raw string) []string {
	rules := secretscan.Found(raw)
	if ctxbundle.URLUserinfo(raw) {
		rules = append(rules, "url-userinfo")
	}
	return rules
}

func mergeLinks(candidates []linkCandidate, knownURLs map[string]bool, prev []ctxbundle.Link, warnings *[]string) []ctxbundle.Link {
	prevByURL := map[string]ctxbundle.Link{}
	for _, p := range prev {
		if p.URL != "" {
			prevByURL[p.URL] = p
		}
	}
	seen := map[string]bool{}
	var out []ctxbundle.Link
	for _, c := range candidates {
		raw := strings.TrimSpace(c.url)
		if raw == "" || knownURLs[raw] || seen[raw] {
			continue
		}
		u, err := url.Parse(raw)
		if err != nil || !strings.EqualFold(u.Scheme, "https") || u.Host == "" {
			continue
		}
		if rules := credentialURLRules(raw); len(rules) > 0 {
			seen[raw] = true
			if warnings != nil {
				*warnings = append(*warnings, fmt.Sprintf("withheld link from %s (%s)", cmpOr(c.source, "ticket"), strings.Join(rules, ", ")))
			}
			continue
		}
		seen[raw] = true
		entry := ctxbundle.Link{
			URL:    raw,
			Host:   strings.ToLower(u.Host),
			Title:  redactText(strings.TrimSpace(c.title)),
			Source: c.source,
		}
		if old, ok := prevByURL[raw]; ok {
			entry.Hydrated = old.Hydrated
			entry.Warning = old.Warning
			if entry.Title == "" {
				entry.Title = old.Title
			}
		}
		out = append(out, entry)
	}
	return out
}

func isAgentTicketComment(body, agentMarker string) bool {
	trimmed := strings.TrimSpace(body)
	if trimmed == "" || (agentMarker != "" && strings.Contains(trimmed, agentMarker)) {
		return true
	}
	firstLine, _, _ := strings.Cut(trimmed, "\n")
	line := strings.TrimSpace(firstLine)
	return strings.HasPrefix(line, "The agent ") || strings.HasPrefix(line, "The agent's ")
}

func redactText(s string) string {
	if rules := credentialURLRules(s); len(rules) > 0 {
		return withheldRules(rules)
	}
	return s
}

func redactSlice(items []string) []string {
	if len(items) == 0 {
		return nil
	}
	out := make([]string, len(items))
	for i, it := range items {
		out[i] = redactText(it)
	}
	return out
}

func withheldRules(rules []string) string {
	return fmt.Sprintf("[credential withheld: %s]", strings.Join(rules, ", "))
}

func dedupeAttachments(atts []ctxbundle.Attachment) []ctxbundle.Attachment {
	if len(atts) < 2 {
		return atts
	}
	seen := make(map[string]bool, len(atts))
	out := make([]ctxbundle.Attachment, 0, len(atts))
	for _, att := range atts {
		if seen[att.Name] {
			continue
		}
		seen[att.Name] = true
		out = append(out, att)
	}
	return out
}

func sniffFileMIME(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	buf := make([]byte, 512)
	n, err := io.ReadFull(f, buf)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return "", err
	}
	head := buf[:n]
	if magic := sniffMediaMagic(head); magic != "" {
		return magic, nil
	}
	return http.DetectContentType(head), nil
}

func sniffMediaMagic(b []byte) string {
	if len(b) >= 8 {
		box := string(b[4:8])
		if box == "ftyp" || box == "moov" || box == "mdat" || box == "wide" || box == "free" {
			if len(b) >= 12 && string(b[8:12]) == "qt  " {
				return "video/quicktime"
			}
			return "video/mp4"
		}
	}
	if len(b) >= 4 && bytes.Equal(b[:4], []byte{0x1a, 0x45, 0xdf, 0xa3}) {
		return "video/webm"
	}
	if len(b) >= 12 && string(b[:4]) == "RIFF" && string(b[8:12]) == "WAVE" {
		return "audio/wav"
	}
	if len(b) >= 3 && string(b[:3]) == "ID3" {
		return "audio/mpeg"
	}
	if len(b) >= 2 && b[0] == 0xff && (b[1]&0xe0) == 0xe0 {
		return "audio/mpeg"
	}
	return ""
}

func hashFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func readBoundedScannedFile(f *os.File, limit, maxScan int64) ([]byte, error) {
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if maxScan > 0 && info.Size() > maxScan {
		return []byte(fmt.Sprintf("[log withheld: exceeds %d-byte secret-scan limit]", maxScan)), nil
	}
	rules, total, err := scanStreamSecrets(f, maxScan)
	if err != nil {
		return nil, err
	}
	if len(rules) > 0 {
		return []byte(withheldRules(rules)), nil
	}
	if total <= limit {
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return nil, err
		}
		return io.ReadAll(io.LimitReader(f, limit))
	}
	half := limit / 2
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	head, err := io.ReadAll(io.LimitReader(f, half))
	if err != nil {
		return nil, err
	}
	if _, err := f.Seek(max(total-half, 0), io.SeekStart); err != nil {
		return nil, err
	}
	tail, err := io.ReadAll(io.LimitReader(f, half))
	if err != nil {
		return nil, err
	}
	omitted := max(total-int64(len(head))-int64(len(tail)), 0)
	notice := fmt.Sprintf("\n... [log truncated: omitted %d middle bytes of %d-byte attachment; kept first %d and last %d bytes] ...\n",
		omitted, total, len(head), len(tail))
	out := bytes.Join([][]byte{head, []byte(notice), tail}, nil)
	if r := secretscan.Found(string(out)); len(r) > 0 {
		return []byte(withheldRules(r)), nil
	}
	return out, nil
}

func scanStreamSecrets(f *os.File, maxScan int64) ([]string, int64, error) {
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, 0, err
	}
	buf := make([]byte, scanOverlapBytes+scanChunkBytes)
	carry := 0
	var total int64
	seen := map[string]bool{}
	for {
		n, rerr := f.Read(buf[carry:])
		if n > 0 {
			total += int64(n)
			if maxScan > 0 && total > maxScan {
				return nil, total, fmt.Errorf("attachment exceeds %d-byte scan budget", maxScan)
			}
			window := buf[:carry+n]
			for _, rule := range secretscan.Found(string(window)) {
				seen[rule] = true
			}
			if len(window) > scanOverlapBytes {
				copy(buf[:scanOverlapBytes], window[len(window)-scanOverlapBytes:])
				carry = scanOverlapBytes
			} else {
				carry = len(window)
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return nil, 0, rerr
		}
	}
	if len(seen) == 0 {
		return nil, total, nil
	}
	rules := make([]string, 0, len(seen))
	for r := range seen {
		rules = append(rules, r)
	}
	sort.Strings(rules)
	return rules, total, nil
}

func clipTextMiddle(b []byte, limit int64) []byte {
	if int64(len(b)) <= limit {
		return b
	}
	half := limit / 2
	head := b[:half]
	tail := b[int64(len(b))-half:]
	omitted := int64(len(b)) - half*2
	notice := fmt.Sprintf("\n... [truncated: omitted %d middle bytes of %d-byte attachment] ...\n", omitted, len(b))
	return bytes.Join([][]byte{head, []byte(notice), tail}, nil)
}

func imageBaseName(rawURL string, idx int) string {
	u, err := url.Parse(rawURL)
	if err == nil {
		base := filepath.Base(u.Path)
		if base != "" && base != "." && base != "/" {
			return base
		}
	}
	return fmt.Sprintf("image-%d.png", idx)
}

func cmpOr(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func clipUTF8(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	n := limit
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
