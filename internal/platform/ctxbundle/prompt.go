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
	// ManifestOnly renders a 1-line index plus staged file path per item when
	// stagedDir is non-empty, falling back to bounded inline previews when
	// stagedDir is empty.
	ManifestOnly bool
	// ExcludeDiscussion omits native comment items whose body already appears
	// as an owner reply in the given Discussion entries.
	ExcludeDiscussion []string
}

// NewDiscussionMatcher returns a predicate reporting whether a comment body
// matches an owner reply already recorded in discussion. It handles truncation
// in either direction: "…"-suffixed replies or comment bodies match by prefix
// once the prefix is at least 64 bytes, and cut()-truncated replies (no "…")
// match by prefix once the reply is at least 2000 bytes.
func NewDiscussionMatcher(discussion []string) func(string) bool {
	if len(discussion) == 0 {
		return nil
	}
	exact := make(map[string]bool, len(discussion))
	replies := make([]string, 0, len(discussion))
	var prefixes []string
	for _, entry := range discussion {
		var reply string
		if _, after, ok := strings.Cut(entry, "\n\nOwner's reply:\n"); ok {
			reply = after
		} else if after, ok := strings.CutPrefix(entry, "Owner's reply:\n"); ok {
			reply = after
		} else if after, ok := strings.CutPrefix(entry, "Owner's feedback on plan:\n"); ok {
			reply = after
		} else {
			reply = entry
		}
		reply = strings.TrimSpace(reply)
		if reply == "" {
			continue
		}
		exact[reply] = true
		replies = append(replies, reply)
		if p, ok := strings.CutSuffix(reply, "…"); ok && len(p) >= 64 {
			prefixes = append(prefixes, p)
		} else if len(reply) >= 2000 {
			prefixes = append(prefixes, reply)
		}
	}
	if len(exact) == 0 && len(prefixes) == 0 {
		return nil
	}
	return func(body string) bool {
		b := strings.TrimSpace(body)
		if b == "" {
			return false
		}
		if exact[b] {
			return true
		}
		for _, p := range prefixes {
			if strings.HasPrefix(b, p) {
				return true
			}
		}
		if bp, ok := strings.CutSuffix(b, "…"); ok && len(bp) >= 64 {
			for _, r := range replies {
				if strings.HasPrefix(r, bp) {
					return true
				}
			}
		}
		return false
	}
}

// FormatPrompt formats b as plain untrusted text suitable for wrapping in a random fence.
func FormatPrompt(b Bundle, stagedDir string) string {
	return FormatPromptOpts(b, stagedDir, PromptOptions{})
}

// FormatPromptOpts formats b as plain untrusted text suitable for wrapping in a random fence,
// omitting overflow item markdown files from the Attachments block to avoid double-listing
// and omitting already-hydrated links from External links referenced.
func FormatPromptOpts(b Bundle, stagedDir string, opts PromptOptions) string {
	if b.Empty() {
		return ""
	}
	matchesDisc := NewDiscussionMatcher(opts.ExcludeDiscussion)
	var visibleItems []Item
	for _, it := range b.Items {
		if matchesDisc != nil && !isMCPItem(it) && strings.EqualFold(it.Kind, "comment") && matchesDisc(it.Body) {
			continue
		}
		visibleItems = append(visibleItems, it)
	}
	var sb strings.Builder
	if len(visibleItems) > 0 {
		sb.WriteString("Hydrated ticket context:\n")
		for _, it := range visibleItems {
			title := singleLine(scrubUserinfo(it.Title))
			if title == "" {
				title = it.Kind
			}
			fmt.Fprintf(&sb, "- [%s] %s", it.Kind, title)
			if it.Author != "" {
				fmt.Fprintf(&sb, " (by %s)", singleLine(it.Author))
			}
			if !it.Created.IsZero() {
				fmt.Fprintf(&sb, " at %s", it.Created.UTC().Format(time.RFC3339))
			}
			if it.URL != "" {
				fmt.Fprintf(&sb, " — %s", scrubUserinfo(it.URL))
			}
			if it.Ref != "" {
				if it.URL != "" {
					fmt.Fprintf(&sb, " (%s)", singleLine(scrubUserinfo(it.Ref)))
				} else {
					fmt.Fprintf(&sb, " — %s", singleLine(scrubUserinfo(it.Ref)))
				}
			}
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
			if it.StagedFile != "" && (it.Truncated || it.Body == "" || strings.HasSuffix(it.Body, "…")) {
				if stagedDir != "" {
					fmt.Fprintf(&sb, "  Full text staged read-only at %s (inspect with read_file).\n", filepath.Join(stagedDir, it.StagedFile))
				} else {
					fmt.Fprintf(&sb, "  Full text staged as %s.\n", it.StagedFile)
				}
			}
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
