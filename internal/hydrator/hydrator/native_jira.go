package hydrator

import (
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/ctxbundle"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

func (h Hydrator) hydrateJira(ctx context.Context, js JiraSource, p *nativePass) {
	data, err := js.HydrateData(ctx, p.ticket.Key)
	if err != nil {
		p.bundle.Warnings = append(p.bundle.Warnings, redactText("jira hydration: "+err.Error()))
		p.restoreExisting()
		return
	}
	p.bundle.Warnings = append(p.bundle.Warnings, redactSlice(data.Warnings)...)
	for _, al := range data.DescriptionLinks {
		p.addLink(al.URL, al.Text, "jira-description")
	}
	addRemarkItems(p.ticket.Source, h.AgentMarker, data.Comments, p)
	for _, cl := range data.CommentLinks {
		p.addLink(cl.URL, cl.Text, "jira-comment")
	}
	if data.Parent != nil {
		addJiraIssueItem("parent", h.AgentMarker, *data.Parent, p)
	}
	for _, li := range data.LinkedIssues {
		addJiraIssueItem("linked_issue", h.AgentMarker, li, p)
	}
	addJiraRemoteLinks(data.RemoteLinks, p)
	h.hydrateJiraAttachments(ctx, js, data, p)
}

func addJiraRemoteLinks(remoteLinks []JiraRemoteLink, p *nativePass) {
	for i, rl := range remoteLinks {
		p.addLink(rl.URL, rl.Title, "jira-remotelink")
		itemURL := rl.URL
		fallback := rl.URL
		if rules := credentialURLRules(rl.URL); len(rules) > 0 {
			itemURL = ""
			fallback = withheldRules(rules)
		}
		p.bundle.Items = append(p.bundle.Items, ctxbundle.Item{
			ID:     fmt.Sprintf("remotelink-%d", i+1),
			Kind:   "remotelink",
			Source: task.SourceJira,
			Title:  redactText(cmpOr(rl.Title, rl.Relationship, fallback)),
			URL:    itemURL,
		})
	}
}

func (h Hydrator) hydrateJiraAttachments(ctx context.Context, js JiraSource, data JiraData, p *nativePass) {
	mediaLabels := mapJiraMediaToAttachments(data.MediaRefs, data.MediaIDs, data.Attachments)
	for i, att := range data.Attachments {
		p.markKnownURL(att.ContentURL)
		sourceID := "jira:" + cmpOr(att.ID, att.ContentURL, att.Filename)
		staged := h.processDownload(ctx, p.dl, downloadSpec{
			sourceID: sourceID,
			source:   task.SourceJira,
			origName: cmpOr(att.Filename, "attachment"),
			url:      att.ContentURL,
			declared: att.Size,
			fetch: func(dst io.Writer, maxB int64) (int64, error) {
				return js.DownloadAttachment(ctx, att.ContentURL, dst, maxB)
			},
		})
		if label := mediaLabels[i]; label != "" && staged.Summary == "" {
			staged.Summary = redactText(label)
		}
		p.bundle.Attachments = append(p.bundle.Attachments, staged)
	}
}

func addJiraIssueItem(kind, agentMarker string, li JiraLinkedIssue, p *nativePass) {
	p.markKnownURL(li.URL)
	desc := redactText(li.Description)
	source := "jira-" + li.Key
	for _, al := range li.Links {
		p.addLink(al.URL, al.Text, source)
	}
	p.addTextLinks(desc, source)
	body := desc
	if comments := formatJiraIssueComments(source, agentMarker, li.Comments, p); comments != "" {
		if strings.TrimSpace(body) != "" {
			body += "\n\n"
		}
		body += "Recent comments:\n" + comments
	}
	title := fmt.Sprintf("%s (%s, %s): %s", li.Key, li.Relation, li.Status, li.Summary)
	p.bundle.Items = append(p.bundle.Items, ctxbundle.Item{
		ID:     strings.ToLower(li.Key),
		Kind:   kind,
		Source: task.SourceJira,
		Title:  redactText(title),
		URL:    li.URL,
		Body:   body,
	})
}

func formatJiraIssueComments(source, agentMarker string, comments []Remark, p *nativePass) string {
	var sb strings.Builder
	for _, c := range comments {
		if isAgentTicketComment(c.Body, agentMarker) {
			continue
		}
		cBody := redactText(strings.TrimSpace(c.Body))
		if cBody == "" {
			continue
		}
		p.addTextLinks(cBody, source)
		author := "commenter"
		if c.ByOwner {
			author = "owner"
		}
		if !c.Created.IsZero() {
			fmt.Fprintf(&sb, "- [%s at %s]: %s\n", author, c.Created.UTC().Format(time.RFC3339), cBody)
		} else {
			fmt.Fprintf(&sb, "- [%s]: %s\n", author, cBody)
		}
	}
	return strings.TrimRight(sb.String(), "\n")
}

func mapJiraMediaToAttachments(refs []MediaRef, mediaIDs []string, atts []JiraAttachment) map[int]string {
	if len(atts) == 0 {
		return nil
	}
	ordered := refs
	if len(ordered) == 0 && len(mediaIDs) > 0 {
		ordered = make([]MediaRef, 0, len(mediaIDs))
		for _, id := range mediaIDs {
			ordered = append(ordered, MediaRef{ID: id})
		}
	}
	if len(ordered) == 0 {
		return nil
	}
	labels := make(map[int]string, len(ordered))
	used := make(map[int]bool, len(ordered))
	for pos, mr := range ordered {
		matchIdx := matchJiraMediaIndex(pos, mr, atts, used)
		if matchIdx < 0 {
			continue
		}
		used[matchIdx] = true
		label := fmt.Sprintf("inline media #%d", pos+1)
		if mr.Alt != "" && !strings.EqualFold(mr.Alt, atts[matchIdx].Filename) {
			label += fmt.Sprintf(" (%s)", mr.Alt)
		} else if mr.ID != "" {
			label += fmt.Sprintf(" (id: %s)", mr.ID)
		}
		labels[matchIdx] = label
	}
	return labels
}

func matchJiraMediaIndex(pos int, mr MediaRef, atts []JiraAttachment, used map[int]bool) int {
	if mr.ID != "" {
		for i, att := range atts {
			if used[i] {
				continue
			}
			if strings.EqualFold(att.ID, mr.ID) || (att.ContentURL != "" && strings.Contains(att.ContentURL, mr.ID)) {
				return i
			}
		}
	}
	if mr.Alt != "" {
		for i, att := range atts {
			if used[i] {
				continue
			}
			if strings.EqualFold(att.Filename, mr.Alt) {
				return i
			}
		}
	}
	if pos < len(atts) && !used[pos] && strings.HasPrefix(strings.ToLower(atts[pos].MIME), "image/") {
		return pos
	}
	return -1
}
