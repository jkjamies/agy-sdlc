package hydrator

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/jkjamies/agy-sdlc/internal/platform/ctxbundle"
)

const (
	maxMCPItemTitleRunes  = 240
	maxMCPRefRunes        = 240
	maxMCPWarningRunes    = 240
	maxMCPBodyBytes       = 1 << 20
	maxMCPItemsPerPass    = 32
	maxMCPWarningsPerPass = 16
)

type mcpItemSkipReason int

const (
	mcpItemOK mcpItemSkipReason = iota
	mcpItemBadTool
	mcpItemOffScope
	mcpItemEmptyBody
)

func (h Hydrator) applyMCPItems(b *ctxbundle.Bundle, items []MCPItemResult, targetByURL map[string]int, enabledTools map[string]bool) int {
	if len(items) == 0 {
		return 0
	}
	existingIdx := make(map[string]int, len(b.Items))
	for i, it := range b.Items {
		if it.ID != "" {
			existingIdx[it.ID] = i
		}
	}
	seenInPass := make(map[string]bool, len(items))
	hydratedCount := 0
	var ignoredOffScope, ignoredTool int
	limit := min(len(items), maxMCPItemsPerPass)
	for _, it := range items[:limit] {
		nextItem, idx, skip := validateMCPItem(b, it, targetByURL, enabledTools, h.now().UTC())
		switch skip {
		case mcpItemBadTool:
			ignoredTool++
			continue
		case mcpItemOffScope:
			ignoredOffScope++
			continue
		case mcpItemEmptyBody:
			continue
		}
		if !seenInPass[nextItem.ID] {
			seenInPass[nextItem.ID] = true
			if h.upsertMCPItem(b, existingIdx, nextItem) && idx < 0 {
				hydratedCount++
			}
		}
		if idx >= 0 {
			b.UnresolvedLinks[idx].Hydrated = true
			b.UnresolvedLinks[idx].Warning = ""
			hydratedCount++
		}
	}
	if ignoredOffScope > 0 {
		appendSanitizedWarnings(&b.Warnings, []string{fmt.Sprintf("mcp hydration ignored %d off-scope item(s)", ignoredOffScope)})
	}
	if ignoredTool > 0 {
		appendSanitizedWarnings(&b.Warnings, []string{fmt.Sprintf("mcp hydration ignored %d item(s) without an enabled tool attribution", ignoredTool)})
	}
	return hydratedCount
}

func validateMCPItem(b *ctxbundle.Bundle, it MCPItemResult, targetByURL map[string]int, enabledTools map[string]bool, created time.Time) (ctxbundle.Item, int, mcpItemSkipReason) {
	srv, tl, ok := ctxbundle.ParseMCPTool(strings.TrimSpace(it.Tool))
	toolSpec := srv + "/" + tl
	if !ok || !enabledTools[toolSpec] {
		return ctxbundle.Item{}, -1, mcpItemBadTool
	}
	targetURL := strings.TrimSpace(it.URL)
	idx := -1
	if targetURL != "" {
		var inScope bool
		idx, inScope = targetByURL[targetURL]
		if !inScope {
			return ctxbundle.Item{}, -1, mcpItemOffScope
		}
	}
	body := redactMCPBody(it.Body)
	if body == "" {
		return ctxbundle.Item{}, -1, mcpItemEmptyBody
	}
	kind := "mcp"
	if idx >= 0 && strings.EqualFold(strings.TrimSpace(it.Kind), "remotelink") {
		kind = "remotelink"
	}
	ref, fullRef, refWithheld := sanitizeMCPTextFull(it.Ref, maxMCPRefRunes)
	title := sanitizeMCPText(it.Title, maxMCPItemTitleRunes)
	if title == "" && idx >= 0 {
		title = sanitizeMCPText(b.UnresolvedLinks[idx].Title, maxMCPItemTitleRunes)
	}
	if title == "" {
		refFallback := ref
		if refWithheld {
			refFallback = ""
		}
		title = cmp.Or(sanitizeMCPText(targetURL, maxMCPItemTitleRunes), refFallback, toolSpec)
	}
	var itemID string
	switch {
	case targetURL != "":
		itemID = mcpItemID(targetURL, toolSpec)
	case !refWithheld && fullRef != "":
		itemID = mcpRefItemID(fullRef, toolSpec)
	default:
		itemID = mcpTitleItemID(title, toolSpec)
	}
	return ctxbundle.Item{
		ID:      itemID,
		Kind:    kind,
		Source:  "mcp:" + toolSpec,
		Title:   title,
		URL:     targetURL,
		Ref:     ref,
		Created: created,
		Body:    body,
	}, idx, mcpItemOK
}

func (h Hydrator) upsertMCPItem(b *ctxbundle.Bundle, existingIdx map[string]int, nextItem ctxbundle.Item) bool {
	pos, exists := existingIdx[nextItem.ID]
	if !exists {
		existingIdx[nextItem.ID] = len(b.Items)
		b.Items = append(b.Items, nextItem)
		return true
	}
	if !isMCPItem(b.Items[pos]) || h.mcpItemUnchanged(b, b.Items[pos], nextItem) {
		return false
	}
	oldStaged := b.Items[pos].StagedFile
	b.Items[pos] = nextItem
	removeOverflowAttachment(b, nextItem.ID, oldStaged)
	return true
}

func (h Hydrator) mcpItemUnchanged(b *ctxbundle.Bundle, existing, next ctxbundle.Item) bool {
	if existing.Kind != next.Kind || existing.Source != next.Source || existing.Title != next.Title || existing.URL != next.URL || existing.Ref != next.Ref {
		return false
	}
	if existing.StagedFile == "" {
		return existing.Body == next.Body
	}
	if !slices.ContainsFunc(b.Attachments, func(att ctxbundle.Attachment) bool { return att.Name == existing.StagedFile }) {
		return false
	}
	raw := h.Store.readTextAttachmentPreview(b.RecordID, existing.StagedFile, maxMCPBodyBytes+1024)
	body, ok := stripOuterFence(raw, "CONTEXT-ITEM")
	return ok && body == next.Body
}

func removeOverflowAttachment(b *ctxbundle.Bundle, itemID, oldStaged string) {
	overflowID := "overflow:" + itemID
	b.Attachments = slices.DeleteFunc(b.Attachments, func(att ctxbundle.Attachment) bool {
		if att.SourceID == overflowID {
			return true
		}
		return oldStaged != "" && att.Name == oldStaged && strings.HasPrefix(att.SourceID, "overflow:")
	})
}

func appendSanitizedWarnings(dst *[]string, raw []string) {
	if len(raw) == 0 {
		return
	}
	seen := make(map[string]bool, len(*dst))
	for _, w := range *dst {
		seen[w] = true
	}
	added := 0
	for _, w := range raw {
		if added >= maxMCPWarningsPerPass {
			break
		}
		clean := sanitizeMCPText(w, maxMCPWarningRunes)
		if clean == "" || seen[clean] {
			continue
		}
		seen[clean] = true
		*dst = append(*dst, clean)
		added++
	}
}

func applyMCPLinkWarnings(links []ctxbundle.Link, targetByURL map[string]int, warnings []MCPLinkWarning) {
	limit := min(len(warnings), maxMCPWarningsPerPass)
	for _, lw := range warnings[:limit] {
		idx, ok := targetByURL[strings.TrimSpace(lw.URL)]
		if !ok || links[idx].Hydrated {
			continue
		}
		clean := sanitizeMCPText(lw.Warning, maxMCPWarningRunes)
		if clean != "" {
			links[idx].Warning = clean
		}
	}
}

func sanitizeMCPText(raw string, maxRunes int) string {
	clipped, _, _ := sanitizeMCPTextFull(raw, maxRunes)
	return clipped
}

func sanitizeMCPTextFull(raw string, maxRunes int) (clipped, full string, withheld bool) {
	if rules := credentialURLRules(raw); len(rules) > 0 {
		return withheldRules(rules), "", true
	}
	cleaned := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, raw)
	cleaned = strings.Join(strings.Fields(cleaned), " ")
	if cleaned == "" {
		return "", "", false
	}
	if rules := credentialURLRules(cleaned); len(rules) > 0 {
		return withheldRules(rules), "", true
	}
	clipped = clipRunes(cleaned, maxRunes)
	if rules := credentialURLRules(clipped); len(rules) > 0 {
		return withheldRules(rules), "", true
	}
	return clipped, cleaned, false
}

func redactMCPBody(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if rules := credentialURLRules(trimmed); len(rules) > 0 {
		return withheldRules(rules)
	}
	normalized := strings.ReplaceAll(trimmed, "\r\n", "\n")
	normalized = strings.ReplaceAll(normalized, "\r", "\n")
	cleaned := strings.Map(func(r rune) rune {
		if r != '\n' && r != '\t' && unicode.IsControl(r) {
			return -1
		}
		return r
	}, normalized)
	cleaned = strings.TrimSpace(cleaned)
	if cleaned == "" {
		return ""
	}
	if rules := credentialURLRules(cleaned); len(rules) > 0 {
		return withheldRules(rules)
	}
	if len(cleaned) > maxMCPBodyBytes {
		cleaned = clipUTF8(cleaned, maxMCPBodyBytes) + "\n... [truncated]"
		if rules := credentialURLRules(cleaned); len(rules) > 0 {
			return withheldRules(rules)
		}
	}
	return cleaned
}

func mcpItemID(targetURL, toolSpec string) string {
	sum := sha256.Sum256([]byte(toolSpec + "\x00" + targetURL))
	return "mcp-" + hex.EncodeToString(sum[:6])
}

func mcpRefItemID(ref, toolSpec string) string {
	sum := sha256.Sum256([]byte(toolSpec + "\x00ref\x00" + ref))
	return "mcp-" + hex.EncodeToString(sum[:6])
}

func mcpTitleItemID(title, toolSpec string) string {
	sum := sha256.Sum256([]byte(toolSpec + "\x00title\x00" + title))
	return "mcp-" + hex.EncodeToString(sum[:6])
}

func isMCPItem(it ctxbundle.Item) bool {
	return it.Kind == "mcp" || strings.HasPrefix(it.Source, "mcp:")
}

func (h Hydrator) preserveMCPItems(recordID string, existing ctxbundle.Bundle, b *ctxbundle.Bundle) {
	b.MCPFingerprint = existing.MCPFingerprint
	if len(existing.Items) == 0 {
		return
	}
	hydratedByURL := make(map[string]int, len(b.UnresolvedLinks))
	for i, ln := range b.UnresolvedLinks {
		if ln.Hydrated && ln.URL != "" {
			hydratedByURL[ln.URL] = i
		}
	}
	seenID := make(map[string]bool, len(b.Items))
	for _, it := range b.Items {
		if it.ID != "" {
			seenID[it.ID] = true
		}
	}
	attByName := make(map[string]ctxbundle.Attachment, len(existing.Attachments))
	for _, att := range existing.Attachments {
		if att.Name != "" {
			attByName[att.Name] = att
		}
	}
	droppedOverflow := false
	for _, it := range existing.Items {
		if !isMCPItem(it) || (it.ID != "" && seenID[it.ID]) {
			continue
		}
		linkIdx := -1
		if it.URL != "" {
			idx, ok := hydratedByURL[it.URL]
			if !ok {
				continue
			}
			linkIdx = idx
		}
		if !h.preserveMCPOverflow(recordID, it, attByName, b) {
			if linkIdx >= 0 {
				b.UnresolvedLinks[linkIdx].Hydrated = false
			}
			droppedOverflow = true
			continue
		}
		b.Items = append(b.Items, it)
		if it.ID != "" {
			seenID[it.ID] = true
		}
	}
	if droppedOverflow {
		b.MCPFingerprint = ""
	}
}

func (h Hydrator) preserveMCPOverflow(recordID string, it ctxbundle.Item, attByName map[string]ctxbundle.Attachment, b *ctxbundle.Bundle) bool {
	if it.StagedFile == "" {
		return true
	}
	att, hasAtt := attByName[it.StagedFile]
	if !hasAtt || !h.Store.AttachmentExists(recordID, it.StagedFile) {
		return false
	}
	b.Attachments = append(b.Attachments, att)
	return true
}
