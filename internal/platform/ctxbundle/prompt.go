package ctxbundle

import (
	"fmt"
	"path/filepath"
	"strings"
	"time"
	"unicode"
)

// PromptOptions configures how FormatPromptOpts renders hydrated context.
type PromptOptions struct {
	// ManifestOnly renders a 1-line index plus staged file path per non-discussion,
	// non-triage item when stagedDir is non-empty, falling back to bounded inline
	// previews when stagedDir is empty. Kind "discussion" and Kind "triage" items
	// always render inline (plus their staged read_file path when truncated).
	ManifestOnly bool
}

// FormatPrompt formats b as plain untrusted text suitable for wrapping in a random fence.
func FormatPrompt(b Bundle, stagedDir string) string {
	return FormatPromptOpts(b, stagedDir, PromptOptions{})
}

func formatItemHeader(sb *strings.Builder, it Item) {
	title := singleLine(scrubUserinfo(it.Title))
	if title == "" {
		title = it.Kind
	}
	fmt.Fprintf(sb, "- [%s] %s", it.Kind, title)
	if it.Author != "" {
		fmt.Fprintf(sb, " (by %s)", singleLine(it.Author))
	}
	if !it.Created.IsZero() {
		fmt.Fprintf(sb, " at %s", it.Created.UTC().Format(time.RFC3339))
	}
	if it.URL != "" {
		fmt.Fprintf(sb, " — %s", scrubUserinfo(it.URL))
	}
	if it.Ref != "" {
		if it.URL != "" {
			fmt.Fprintf(sb, " (%s)", singleLine(scrubUserinfo(it.Ref)))
		} else {
			fmt.Fprintf(sb, " — %s", singleLine(scrubUserinfo(it.Ref)))
		}
	}
}

func writeItemStagedPointer(sb *strings.Builder, it Item, stagedDir string) {
	if it.StagedFile == "" || (!it.Truncated && it.Body != "" && !strings.HasSuffix(it.Body, "…")) {
		return
	}
	if stagedDir != "" {
		fmt.Fprintf(sb, "  Full text staged read-only at %s (inspect with read_file).\n", filepath.Join(stagedDir, it.StagedFile))
		return
	}
	fmt.Fprintf(sb, "  Full text staged as %s.\n", it.StagedFile)
}

// FormatPromptOpts formats b as plain untrusted text suitable for wrapping in a random fence,
// rendering owner Q&A discussion items and triage codebase notes inline first, omitting overflow
// item markdown files from the Attachments block to avoid double-listing, and omitting
// already-hydrated links from External links referenced.
func FormatPromptOpts(b Bundle, stagedDir string, opts PromptOptions) string {
	if b.Empty() {
		return ""
	}
	var discItems, triageItems, otherItems []Item
	for _, it := range b.Items {
		switch {
		case IsDiscussionItem(it):
			discItems = append(discItems, it)
		case IsTriageItem(it):
			triageItems = append(triageItems, it)
		default:
			otherItems = append(otherItems, it)
		}
	}
	var sb strings.Builder
	writeInlineSection := func(heading string, items []Item, maxInline int) {
		if len(items) == 0 {
			return
		}
		if sb.Len() > 0 {
			sb.WriteByte('\n')
		}
		sb.WriteString(heading + "\n")
		for _, it := range items {
			formatItemHeader(&sb, it)
			sb.WriteByte('\n')
			if it.Body != "" {
				body := scrubUserinfo(it.Body)
				truncated := it.Truncated
				if len(body) > maxInline {
					body = clipUTF8(body, maxInline) + "…"
					truncated = true
				}
				for _, line := range strings.Split(strings.TrimRight(body, "\n"), "\n") {
					fmt.Fprintf(&sb, "  %s\n", line)
				}
				if truncated != it.Truncated {
					it.Truncated = truncated
				}
			}
			writeItemStagedPointer(&sb, it, stagedDir)
		}
	}
	writeInlineSection("Owner Q&A and replan decisions:", discItems, DiscussionInlineBytes)
	writeInlineSection("Triage codebase notes:", triageItems, TriageInlineBytes)
	if len(otherItems) > 0 {
		if sb.Len() > 0 {
			sb.WriteByte('\n')
		}
		sb.WriteString("Hydrated ticket context:\n")
		for _, it := range otherItems {
			formatItemHeader(&sb, it)
			if opts.ManifestOnly {
				if stagedDir != "" && it.StagedFile != "" {
					fmt.Fprintf(&sb, " — staged read-only at %s (inspect with read_file)\n", filepath.Join(stagedDir, it.StagedFile))
					continue
				}
				sb.WriteByte('\n')
				if it.Body != "" {
					preview := scrubUserinfo(it.Body)
					if len(preview) > inlineBodyClipBytes {
						preview = clipUTF8(preview, inlineBodyClipBytes) + "…"
					}
					for _, line := range strings.Split(strings.TrimRight(preview, "\n"), "\n") {
						fmt.Fprintf(&sb, "  %s\n", line)
					}
				}
				continue
			}
			sb.WriteByte('\n')
			if it.Body != "" {
				for _, line := range strings.Split(strings.TrimRight(scrubUserinfo(it.Body), "\n"), "\n") {
					fmt.Fprintf(&sb, "  %s\n", line)
				}
			}
			writeItemStagedPointer(&sb, it, stagedDir)
		}
	}
	var visibleAtts []Attachment
	for _, att := range b.Attachments {
		if strings.HasPrefix(att.SourceID, "overflow:") {
			continue
		}
		visibleAtts = append(visibleAtts, att)
	}
	if len(visibleAtts) > 0 {
		if sb.Len() > 0 {
			sb.WriteByte('\n')
		}
		sb.WriteString("Attachments:\n")
		for _, att := range visibleAtts {
			if att.Kind == "skipped" {
				fmt.Fprintf(&sb, "- %s (%s, %d bytes) [skipped: %s]\n", singleLine(att.OrigName), att.MIME, att.Size, singleLine(scrubUserinfo(att.SkippedReason)))
				continue
			}
			loc := att.Name
			if stagedDir != "" {
				loc = filepath.Join(stagedDir, att.Name)
			}
			label := singleLine(att.OrigName)
			if label == "" {
				label = att.Name
			}
			if att.MIME != "" {
				fmt.Fprintf(&sb, "- %s (%s, %s, %d bytes) at %s", label, att.Kind, att.MIME, att.Size, loc)
			} else {
				fmt.Fprintf(&sb, "- %s (%s, %d bytes) at %s", label, att.Kind, att.Size, loc)
			}
			if att.Fenced {
				sb.WriteString(" (fenced as untrusted data)")
			}
			if att.Summary != "" {
				fmt.Fprintf(&sb, " — %s", singleLine(scrubUserinfo(att.Summary)))
			}
			sb.WriteByte('\n')
		}
	}
	var unhydrated []Link
	for _, ln := range b.UnresolvedLinks {
		if !ln.Hydrated {
			unhydrated = append(unhydrated, ln)
		}
	}
	if len(unhydrated) > 0 {
		if sb.Len() > 0 {
			sb.WriteByte('\n')
		}
		sb.WriteString("External links referenced:\n")
		for _, ln := range unhydrated {
			cleanURL := scrubUserinfo(ln.URL)
			cleanTitle := singleLine(scrubUserinfo(ln.Title))
			if cleanTitle != "" {
				fmt.Fprintf(&sb, "- %s — %s (not fetched)\n", cleanTitle, cleanURL)
			} else {
				fmt.Fprintf(&sb, "- %s (not fetched)\n", cleanURL)
			}
		}
	}
	if len(b.Warnings) > 0 {
		if sb.Len() > 0 {
			sb.WriteByte('\n')
		}
		sb.WriteString("Hydration notices:\n")
		for _, w := range b.Warnings {
			fmt.Fprintf(&sb, "- %s\n", singleLine(scrubUserinfo(w)))
		}
	}
	return strings.TrimRight(sb.String(), "\n")
}

func singleLine(s string) string {
	cleaned := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	return strings.Join(strings.Fields(cleaned), " ")
}
