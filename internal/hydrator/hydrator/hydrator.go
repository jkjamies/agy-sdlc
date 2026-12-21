package hydrator

import (
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jkjamies/agy-sdlc/internal/platform/ctxbundle"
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
	ID      string
	ByOwner bool
	Body    string
	Created time.Time
}

// DiscussionRound carries one owner Q&A or /replan round recorded by the
// orchestrator approval loop.
type DiscussionRound struct {
	ID         string
	AskedAt    time.Time
	At         time.Time
	CommentIDs []string
	Questions  []string
	Reply      string
	Truncated  bool
	StagedFile string
	SHA256     string
	Size       int64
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

// MediaRef records one inline ADF media reference discovered in a Jira issue.
type MediaRef struct {
	ID  string
	Alt string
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
	Comments    []Remark
}

// JiraData holds deterministic native context fetched for one Jira issue.
type JiraData struct {
	DescriptionLinks []LinkRef
	MediaIDs         []string
	MediaRefs        []MediaRef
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

// GitHubRefItem summarizes one explicitly cited non-issue GitHub URL (pull
// request, commit, or blob/<sha> permalink).
type GitHubRefItem struct {
	ID    string
	Kind  string
	Title string
	URL   string
	Body  string
}

// GitHubRefData holds deterministically resolved non-issue GitHub URL items.
type GitHubRefData struct {
	Items        []GitHubRefItem
	ResolvedURLs []string
	Warnings     []string
}

// GitHubData holds pre-pickup comments, embedded image/file attachment URLs,
// same-org linked items, and resolved commit/blob permalink items.
type GitHubData struct {
	Comments        []Remark
	ImageURLs       []string
	KnownImageURLs  []string
	FileURLs        []string
	LinkedItems     []GitHubLinkedItem
	RefItems        []GitHubRefItem
	ResolvedRefURLs []string
	Warnings        []string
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

// GitHubFileDownloader optionally downloads non-image GitHub issue file attachments
// (github.com/user-attachments/files/...) with cross-host auth-stripping redirects.
type GitHubFileDownloader interface {
	DownloadFile(ctx context.Context, rawURL string, dst io.Writer, maxBytes int64) (int64, error)
}

// GitHubRefSource resolves explicitly cited non-issue GitHub URLs (pull requests,
// commits, and blob/<sha> permalinks) across any repository readable by the owner.
type GitHubRefSource interface {
	ResolveURLs(ctx context.Context, urls []string) (GitHubRefData, error)
}

// TriageContext carries verified codebase discovery notes from the triage
// stage into the unified context workspace for planning.
type TriageContext struct {
	At            time.Time
	Notes         string
	RelevantFiles []string
	Truncated     bool
	StagedFile    string
	SHA256        string
	Size          int64
}

// Input bundles the ticket descriptor, optional source readers, discussion rounds, and triage notes for Hydrate.
type Input struct {
	Ticket           Ticket
	Jira             JiraSource
	GitHub           GitHubSource
	GitHubRefs       GitHubRefSource
	ExtraTexts       []string
	DiscussionRounds []DiscussionRound
	LegacyDiscussion []string
	TriageContext    *TriageContext
}

// AllInput bundles native source readers and optional Layer 2 MCP options for
// a single post-route black-box HydrateAll pass.
type AllInput struct {
	Ticket           Ticket
	Jira             JiraSource
	GitHub           GitHubSource
	GitHubRefs       GitHubRefSource
	ExtraTexts       []string
	Scope            MCPScope
	Checkout         string
	ContextDir       string
	RepoFiles        []string
	DiscussionRounds []DiscussionRound
	LegacyDiscussion []string
	TriageContext    *TriageContext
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
}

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
	pass := &nativePass{
		ticket:              rec,
		existing:            existing,
		haveExisting:        haveExisting,
		dl:                  &downloadState{limits: limits, attDir: attDir, cached: cachedAtt},
		knownURLs:           knownURLs,
		bundle:              &b,
		capturedCommentIDs:  map[string]bool{},
		capturedReplyBodies: map[string]bool{},
	}
	pass.addTextLinks(rec.Body, "ticket")
	for _, extra := range in.ExtraTexts {
		pass.addTextLinks(extra, "discussion")
	}
	// Stage immutable discussion items and record captured comment IDs BEFORE
	// reading live ticket remarks so post-hoc edits on captured comments cannot
	// smuggle URLs or duplicate Q&A rounds.
	h.addDiscussionItems(rec.RecordID, in.DiscussionRounds, in.LegacyDiscussion, pass)
	h.addTriageItem(rec.RecordID, in.TriageContext, pass)

	switch {
	case rec.Source == task.SourceJira && in.Jira != nil:
		h.hydrateJira(ctx, in.Jira, pass)
	case rec.Source == task.SourceGitHub && in.GitHub != nil:
		h.hydrateGitHub(ctx, in.GitHub, pass)
	}
	if in.GitHubRefs != nil {
		h.hydrateGitHubRefs(ctx, in.GitHubRefs, pass)
	}

	b.UnresolvedLinks = mergeLinks(pass.links, pass.knownURLs, existing.UnresolvedLinks, &b.Warnings)
	h.preserveMCPItems(rec.RecordID, existing, &b)
	if err := h.spillOverflow(rec.RecordID, attDir, limits, &b); err != nil {
		b.Warnings = append(b.Warnings, redactText("overflow staging: "+err.Error()))
	}
	b.Attachments = dedupeAttachments(b.Attachments)
	if err := ctx.Err(); err != nil {
		return ctxbundle.Bundle{}, err
	}
	if err := h.Store.Save(rec.RecordID, b); err != nil {
		return ctxbundle.Bundle{}, err
	}
	return b.InlineBounded(limits.MaxInlineBytes), nil
}

// HydrateAll runs Layer 1 deterministic native hydration followed by Layer 2
// opt-in read-only MCP hydration in a single black-box pass. Discussion rounds
// and triage notes are materialized directly as unified workspace items (reading
// full immutable text from disk when staged), and Layer 2 fast-skips with zero
// tokens when no MCP tools are enabled or Bundle.MCPFingerprint is unchanged.
func (h Hydrator) HydrateAll(ctx context.Context, in AllInput) (ctxbundle.Bundle, *MCPTelemetry, error) {
	b, err := h.Hydrate(ctx, Input{
		Ticket:           in.Ticket,
		Jira:             in.Jira,
		GitHub:           in.GitHub,
		GitHubRefs:       in.GitHubRefs,
		ExtraTexts:       in.ExtraTexts,
		DiscussionRounds: in.DiscussionRounds,
		LegacyDiscussion: in.LegacyDiscussion,
		TriageContext:    in.TriageContext,
	})
	if err != nil {
		return ctxbundle.Bundle{}, nil, err
	}
	return h.HydrateMCPWithOptions(ctx, in.Ticket, b, MCPHydrateOptions{
		Scope:      in.Scope,
		Checkout:   in.Checkout,
		ContextDir: in.ContextDir,
		RepoFiles:  in.RepoFiles,
	})
}

func formatHydratorDiscussionRound(rd DiscussionRound, replyOverride string) string {
	reply := strings.TrimSpace(replyOverride)
	if reply == "" {
		reply = strings.TrimSpace(rd.Reply)
	}
	if len(rd.Questions) == 0 {
		if reply == "" {
			return ""
		}
		return "Owner's feedback on plan:\n" + reply
	}
	var qb strings.Builder
	qb.WriteString("Questions asked:\n")
	for i, q := range rd.Questions {
		if i > 0 {
			qb.WriteByte('\n')
		}
		fmt.Fprintf(&qb, "%d. %s", i+1, strings.TrimSpace(q))
	}
	qb.WriteString("\n\nOwner's reply:\n")
	qb.WriteString(reply)
	return qb.String()
}

func (h Hydrator) addDiscussionItems(recordID string, rounds []DiscussionRound, legacy []string, p *nativePass) {
	if len(rounds) > 0 {
		for i, rd := range rounds {
			id := cmpOr(strings.TrimSpace(rd.ID), fmt.Sprintf("discussion-%d", i+1))
			fullText := ""
			if rd.StagedFile != "" && h.Store.Root != "" {
				if staged, ok := h.Store.ReadDiscussionRound(recordID, rd.StagedFile); ok && staged != "" {
					fullText = staged
				}
			}
			if fullText == "" {
				fullText = formatHydratorDiscussionRound(rd, "")
			}
			if fullText == "" {
				continue
			}
			fullText = redactText(fullText)
			p.addTextLinks(fullText, "discussion")
			for _, cid := range rd.CommentIDs {
				if trimmed := strings.TrimSpace(cid); trimmed != "" {
					p.capturedCommentIDs[trimmed] = true
				}
			}
			if trimmedReply := strings.TrimSpace(redactText(rd.Reply)); trimmedReply != "" && !rd.Truncated {
				p.capturedReplyBodies[trimmedReply] = true
			}
			body := fullText
			truncated := rd.Truncated
			if len(body) > ctxbundle.DiscussionInlineBytes {
				body = clipUTF8(body, ctxbundle.DiscussionInlineBytes) + "…"
				truncated = true
			}
			title := fmt.Sprintf("Discussion round #%d", i+1)
			if len(rd.Questions) > 0 {
				title = fmt.Sprintf("Open questions & reply #%d", i+1)
			}
			stagedFile := ""
			if rd.StagedFile != "" && ctxbundle.ValidAttachmentName(rd.StagedFile) && rd.SHA256 != "" && h.Store.AttachmentExists(recordID, rd.StagedFile) {
				stagedFile = rd.StagedFile
				p.bundle.Attachments = append(p.bundle.Attachments, ctxbundle.Attachment{
					Name:     rd.StagedFile,
					OrigName: id + ".md",
					SourceID: "overflow:" + id,
					Source:   "discussion",
					MIME:     "text/markdown",
					Kind:     "text",
					Size:     rd.Size,
					SHA256:   rd.SHA256,
					Fenced:   true,
					Summary:  title,
				})
			}
			p.bundle.Items = append(p.bundle.Items, ctxbundle.Item{
				ID:         id,
				Kind:       "discussion",
				Source:     "discussion",
				Title:      title,
				Author:     "owner",
				Created:    rd.At,
				Body:       body,
				Truncated:  truncated,
				StagedFile: stagedFile,
			})
		}
		return
	}
	for i, raw := range legacy {
		fullText := redactText(strings.TrimSpace(raw))
		if fullText == "" {
			continue
		}
		p.addTextLinks(fullText, "discussion")
		p.capturedReplyBodies[fullText] = true
		if _, after, ok := strings.Cut(fullText, "\n\nOwner's reply:\n"); ok {
			if r := strings.TrimSpace(after); r != "" {
				p.capturedReplyBodies[r] = true
			}
		} else if after, ok := strings.CutPrefix(fullText, "Owner's feedback on plan:\n"); ok {
			if r := strings.TrimSpace(after); r != "" {
				p.capturedReplyBodies[r] = true
			}
		}
		body := fullText
		truncated := false
		if len(body) > ctxbundle.DiscussionInlineBytes {
			body = clipUTF8(body, ctxbundle.DiscussionInlineBytes) + "…"
			truncated = true
		}
		p.bundle.Items = append(p.bundle.Items, ctxbundle.Item{
			ID:        fmt.Sprintf("discussion-%d", i+1),
			Kind:      "discussion",
			Source:    "discussion",
			Title:     fmt.Sprintf("Discussion round #%d", i+1),
			Author:    "owner",
			Body:      body,
			Truncated: truncated,
		})
	}
}

func formatHydratorTriageContext(tc TriageContext) string {
	var sb strings.Builder
	if len(tc.RelevantFiles) > 0 {
		sb.WriteString("Relevant files:")
		for _, f := range tc.RelevantFiles {
			if clean := strings.TrimSpace(f); clean != "" {
				sb.WriteString("\n- " + clean)
			}
		}
	}
	if notes := strings.TrimSpace(tc.Notes); notes != "" {
		if sb.Len() > 0 {
			sb.WriteString("\n\n")
		}
		sb.WriteString("Notes:\n")
		sb.WriteString(notes)
	}
	return sb.String()
}

func (h Hydrator) addTriageItem(recordID string, tc *TriageContext, p *nativePass) {
	if tc == nil {
		return
	}
	fullText := ""
	if tc.StagedFile != "" && h.Store.Root != "" {
		if staged, ok := h.Store.ReadTriageNotes(recordID, tc.StagedFile); ok && staged != "" {
			fullText = staged
		}
	}
	if fullText == "" {
		fullText = formatHydratorTriageContext(*tc)
	}
	if fullText == "" {
		return
	}
	// Triage notes are LLM-authored; scrub credentials and never extract URLs
	// from them into UnresolvedLinks.
	fullText = redactText(fullText)
	stagedFile := ""
	if tc.StagedFile != "" && ctxbundle.ValidAttachmentName(tc.StagedFile) && tc.SHA256 != "" && h.Store.AttachmentExists(recordID, tc.StagedFile) {
		stagedFile = tc.StagedFile
		p.bundle.Attachments = append(p.bundle.Attachments, ctxbundle.Attachment{
			Name:     tc.StagedFile,
			OrigName: "triage-notes.md",
			SourceID: "overflow:triage-notes",
			Source:   "triage",
			MIME:     "text/markdown",
			Kind:     "text",
			Size:     tc.Size,
			SHA256:   tc.SHA256,
			Fenced:   true,
			Summary:  "Triage codebase notes",
		})
	}
	body := fullText
	truncated := tc.Truncated
	// When already staged (or when no store root is configured for spillOverflow),
	// clip the inline preview here; otherwise let spillOverflow stage the full
	// lossless text first and clip the inline preview afterward.
	if (stagedFile != "" || h.Store.Root == "") && len(body) > ctxbundle.TriageInlineBytes {
		body = clipUTF8(body, ctxbundle.TriageInlineBytes) + "…"
		truncated = true
	}
	p.bundle.Items = append(p.bundle.Items, ctxbundle.Item{
		ID:         "triage-notes",
		Kind:       "triage",
		Source:     "triage",
		Title:      "Triage codebase notes",
		Author:     "triage",
		Created:    tc.At,
		Body:       body,
		Truncated:  truncated,
		StagedFile: stagedFile,
	})
}

type linkCandidate struct {
	url    string
	title  string
	source string
}

type nativePass struct {
	ticket              Ticket
	existing            ctxbundle.Bundle
	haveExisting        bool
	dl                  *downloadState
	knownURLs           map[string]bool
	links               []linkCandidate
	bundle              *ctxbundle.Bundle
	capturedCommentIDs  map[string]bool
	capturedReplyBodies map[string]bool
}

func (p *nativePass) addLink(rawURL, title, source string) {
	p.links = append(p.links, linkCandidate{url: rawURL, title: title, source: source})
}

func (p *nativePass) addTextLinks(text, source string) {
	for _, u := range ctxbundle.ExtractURLs(text) {
		p.links = append(p.links, linkCandidate{url: u, source: source})
	}
}

func (p *nativePass) markKnownURL(rawURL string) {
	if rawURL != "" {
		p.knownURLs[rawURL] = true
	}
}

func (p *nativePass) restoreExisting() {
	if !p.haveExisting {
		return
	}
	// Restore only native ticket items (never discussion, triage, or MCP items,
	// which are materialized from current record state or preserved separately)
	// and only non-overflow attachments plus overflow files referenced by those
	// restored native items.
	keepOverflow := map[string]bool{}
	for _, it := range p.existing.Items {
		if ctxbundle.IsDiscussionItem(it) || ctxbundle.IsTriageItem(it) || isMCPItem(it) {
			continue
		}
		p.bundle.Items = append(p.bundle.Items, it)
		if it.StagedFile != "" {
			keepOverflow[it.StagedFile] = true
		}
	}
	seenAtt := make(map[string]bool, len(p.bundle.Attachments))
	for _, att := range p.bundle.Attachments {
		seenAtt[att.Name] = true
	}
	for _, att := range p.existing.Attachments {
		if seenAtt[att.Name] {
			continue
		}
		if strings.HasPrefix(att.SourceID, "overflow:") && !keepOverflow[att.Name] {
			continue
		}
		p.bundle.Attachments = append(p.bundle.Attachments, att)
		seenAtt[att.Name] = true
	}
}

func addRemarkItems(source, agentMarker string, remarks []Remark, p *nativePass) {
	idx := 0
	for _, r := range remarks {
		// Check captured comment IDs BEFORE extracting URLs so a post-hoc edit
		// on an already-captured comment cannot smuggle new links into hydration.
		if id := strings.TrimSpace(r.ID); id != "" && p.capturedCommentIDs[id] {
			continue
		}
		if isAgentTicketComment(r.Body, agentMarker) {
			continue
		}
		body := redactText(strings.TrimSpace(r.Body))
		// Exact trimmed-body fallback applies only when the ticket source
		// omitted a stable comment ID (e.g. legacy records or minimal fakes).
		if strings.TrimSpace(r.ID) == "" && r.ByOwner && p.capturedReplyBodies[body] {
			continue
		}
		p.addTextLinks(body, source+"-comment")
		idx++
		author := "commenter"
		if r.ByOwner {
			author = "owner"
		}
		p.bundle.Items = append(p.bundle.Items, ctxbundle.Item{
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
		if raw == "" || knownURLs[raw] || seen[raw] || ctxbundle.IsPlaceholderURL(raw) {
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
