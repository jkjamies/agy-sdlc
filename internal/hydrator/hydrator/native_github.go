package hydrator

import (
	"context"
	"fmt"
	"io"
	"net/url"
	"path/filepath"
	"strings"

	"github.com/jkjamies/agy-sdlc/internal/platform/ctxbundle"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

func (h Hydrator) hydrateGitHub(ctx context.Context, gs GitHubSource, p *nativePass) {
	data, err := gs.HydrateData(ctx, p.ticket.Key)
	if err != nil {
		p.bundle.Warnings = append(p.bundle.Warnings, redactText("github hydration: "+err.Error()))
		p.restoreExisting()
		return
	}
	p.bundle.Warnings = append(p.bundle.Warnings, redactSlice(data.Warnings)...)
	addRemarkItems(task.SourceGitHub, h.AgentMarker, data.Comments, p)
	addGitHubLinkedItems(data.LinkedItems, p)
	for _, u := range data.ResolvedRefURLs {
		p.markKnownURL(u)
	}
	appendGitHubRefItems(data.RefItems, p.knownURLs, p.bundle)
	for _, rawImg := range data.KnownImageURLs {
		p.markKnownURL(rawImg)
	}
	h.hydrateGitHubImages(ctx, gs, data.ImageURLs, p)
	h.hydrateGitHubFiles(ctx, gs, data.FileURLs, p)
}

func addGitHubLinkedItems(items []GitHubLinkedItem, p *nativePass) {
	for _, li := range items {
		p.markKnownURL(li.URL)
		kindLabel := "issue"
		if li.IsPR {
			kindLabel = "PR"
		}
		itemID := fmt.Sprintf("gh-%s-%d", strings.ToLower(strings.ReplaceAll(li.Repo, "/", "-")), li.Number)
		title := fmt.Sprintf("%s#%d (%s, %s): %s", li.Repo, li.Number, kindLabel, li.State, li.Title)
		body := redactText(li.Body)
		p.addTextLinks(body, itemID)
		p.bundle.Items = append(p.bundle.Items, ctxbundle.Item{
			ID:     itemID,
			Kind:   "linked_issue",
			Source: task.SourceGitHub,
			Title:  redactText(title),
			URL:    li.URL,
			Body:   body,
		})
	}
}

func (h Hydrator) hydrateGitHubImages(ctx context.Context, gs GitHubSource, imageURLs []string, p *nativePass) {
	for i, imgURL := range imageURLs {
		p.markKnownURL(imgURL)
		cleanURL := ctxbundle.StripURLQuery(imgURL)
		p.markKnownURL(cleanURL)
		orig := imageBaseName(cleanURL, i+1)
		staged := h.processDownload(ctx, p.dl, downloadSpec{
			sourceID: "ghimg:" + cleanURL,
			source:   task.SourceGitHub,
			origName: orig,
			url:      cleanURL,
			fetch:    func(dst io.Writer, maxB int64) (int64, error) { return gs.DownloadImage(ctx, imgURL, dst, maxB) },
		})
		p.bundle.Attachments = append(p.bundle.Attachments, staged)
	}
}

func (h Hydrator) hydrateGitHubFiles(ctx context.Context, gs GitHubSource, fileURLs []string, p *nativePass) {
	fileDownloader, hasFileDL := gs.(GitHubFileDownloader)
	for i, fileURL := range fileURLs {
		p.markKnownURL(fileURL)
		cleanURL := ctxbundle.StripURLQuery(fileURL)
		p.markKnownURL(cleanURL)
		orig := imageBaseName(cleanURL, i+1)
		fetchFn := func(dst io.Writer, maxB int64) (int64, error) {
			if hasFileDL {
				return fileDownloader.DownloadFile(ctx, fileURL, dst, maxB)
			}
			return gs.DownloadImage(ctx, fileURL, dst, maxB)
		}
		staged := h.processDownload(ctx, p.dl, downloadSpec{
			sourceID: "ghfile:" + cleanURL,
			source:   task.SourceGitHub,
			origName: orig,
			url:      cleanURL,
			fetch:    fetchFn,
		})
		p.bundle.Attachments = append(p.bundle.Attachments, staged)
	}
}

func (h Hydrator) hydrateGitHubRefs(ctx context.Context, refs GitHubRefSource, p *nativePass) {
	ghURLs := collectGitHubRefURLs(p.links, p.knownURLs)
	if len(ghURLs) == 0 {
		return
	}
	res, err := refs.ResolveURLs(ctx, ghURLs)
	if err != nil {
		p.bundle.Warnings = append(p.bundle.Warnings, redactText("github ref hydration: "+err.Error()))
	}
	p.bundle.Warnings = append(p.bundle.Warnings, redactSlice(res.Warnings)...)
	for _, u := range res.ResolvedURLs {
		p.markKnownURL(u)
	}
	appendGitHubRefItems(res.Items, p.knownURLs, p.bundle)
}

func collectGitHubRefURLs(candidates []linkCandidate, knownURLs map[string]bool) []string {
	seen := map[string]bool{}
	var ghURLs []string
	for _, c := range candidates {
		raw := strings.TrimSpace(c.url)
		if raw == "" || knownURLs[raw] || seen[raw] || ctxbundle.IsPlaceholderURL(raw) {
			continue
		}
		if !strings.HasPrefix(raw, "https://github.com/") {
			continue
		}
		if rules := credentialURLRules(raw); len(rules) > 0 {
			continue
		}
		seen[raw] = true
		ghURLs = append(ghURLs, raw)
	}
	return ghURLs
}

func appendGitHubRefItems(items []GitHubRefItem, knownURLs map[string]bool, b *ctxbundle.Bundle) {
	if len(items) == 0 {
		return
	}
	seenID := make(map[string]bool, len(b.Items))
	for _, it := range b.Items {
		if it.ID != "" {
			seenID[it.ID] = true
		}
	}
	for _, ri := range items {
		if ri.URL != "" {
			knownURLs[ri.URL] = true
		}
		if ri.ID != "" && seenID[ri.ID] {
			continue
		}
		if ri.ID != "" {
			seenID[ri.ID] = true
		}
		itemURL := ri.URL
		if rules := credentialURLRules(itemURL); len(rules) > 0 {
			itemURL = ""
		}
		kind := cmpOr(ri.Kind, "linked_issue")
		b.Items = append(b.Items, ctxbundle.Item{
			ID:     ri.ID,
			Kind:   kind,
			Source: task.SourceGitHub,
			Title:  redactText(ri.Title),
			URL:    itemURL,
			Body:   redactText(ri.Body),
		})
	}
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
