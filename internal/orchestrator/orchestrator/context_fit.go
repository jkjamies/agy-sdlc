package orchestrator

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/platform/ctxbundle"
	"github.com/jkjamies/agy-sdlc/internal/platform/queue"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

func ensureDiscussionContext(rec store.Record, cb *ctxbundle.Bundle) *ctxbundle.Bundle {
	if rec.DiscussionCount() == 0 {
		return cloneBundle(cb)
	}
	var out ctxbundle.Bundle
	if cb != nil {
		out = cb.Clone()
	} else {
		out = ctxbundle.Bundle{Version: 1, RecordID: rec.ID}
	}
	if out.Version == 0 {
		out.Version = 1
	}
	if out.RecordID == "" {
		out.RecordID = rec.ID
	}
	existingIDs := map[string]bool{}
	for _, it := range out.Items {
		if ctxbundle.IsDiscussionItem(it) && strings.TrimSpace(it.ID) != "" {
			existingIDs[strings.TrimSpace(it.ID)] = true
		}
	}
	if len(rec.DiscussionRounds) > 0 {
		for i, rd := range rec.DiscussionRounds {
			id := strings.TrimSpace(rd.ID)
			if id == "" {
				id = fmt.Sprintf("discussion-%d", i+1)
			}
			if existingIDs[id] {
				continue
			}
			body := store.FormatDiscussionRound(rd, "")
			if body == "" {
				continue
			}
			title := fmt.Sprintf("Discussion round #%d", i+1)
			if len(rd.Questions) > 0 {
				title = fmt.Sprintf("Open questions & reply #%d", i+1)
			}
			staged := ""
			if rd.StagedFile != "" && ctxbundle.ValidAttachmentName(rd.StagedFile) && rd.SHA256 != "" {
				staged = rd.StagedFile
				if !slices.ContainsFunc(out.Attachments, func(a ctxbundle.Attachment) bool { return a.Name == rd.StagedFile }) {
					out.Attachments = append(out.Attachments, ctxbundle.Attachment{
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
			}
			out.Items = append(out.Items, ctxbundle.Item{
				ID:         id,
				Kind:       "discussion",
				Source:     "discussion",
				Title:      title,
				Author:     "owner",
				Created:    rd.At,
				Body:       body,
				Truncated:  rd.Truncated,
				StagedFile: staged,
			})
			existingIDs[id] = true
		}
		return &out
	}
	for i, raw := range rec.Discussion {
		id := fmt.Sprintf("discussion-%d", i+1)
		if existingIDs[id] {
			continue
		}
		body := strings.TrimSpace(raw)
		if body == "" {
			continue
		}
		out.Items = append(out.Items, ctxbundle.Item{
			ID:     id,
			Kind:   "discussion",
			Source: "discussion",
			Title:  fmt.Sprintf("Discussion round #%d", i+1),
			Author: "owner",
			Body:   body,
		})
		existingIDs[id] = true
	}
	return &out
}

func fitTaskContextPreserveDiscussion(t *task.Task) {
	if t.Context == nil || taskContextFits(*t) {
		return
	}
	orig := t.Context
	for _, limit := range []int{16 << 10, 4 << 10, 1 << 10} {
		bounded := orig.InlineBounded(limit)
		cand := *t
		cand.Context = &bounded
		if taskContextFits(cand) {
			t.Context = &bounded
			return
		}
	}
	keep := ctxbundle.Bundle{Version: 1, RecordID: orig.RecordID}
	discFiles := map[string]bool{}
	for _, it := range orig.Items {
		if ctxbundle.IsDiscussionItem(it) {
			trimmed := it
			if len(trimmed.Body) > 1024 {
				trimmed.Body = clipUTF8Bytes(trimmed.Body, 1024) + "…"
				trimmed.Truncated = true
			}
			keep.Items = append(keep.Items, trimmed)
			if trimmed.StagedFile != "" {
				discFiles[trimmed.StagedFile] = true
			}
		}
	}
	for _, att := range orig.Attachments {
		if !strings.HasPrefix(att.SourceID, "overflow:") || discFiles[att.Name] {
			keep.Attachments = append(keep.Attachments, att)
		}
	}
	// If multiple discussion rounds still push the task over queue.MaxItem,
	// shed oldest discussion rounds (and their overflow pointers) until it fits.
	for len(keep.Items) > 0 {
		cand := *t
		cand.Context = &keep
		if taskContextFits(cand) {
			break
		}
		dropped := keep.Items[0]
		keep.Items = keep.Items[1:]
		if dropped.StagedFile != "" {
			keep.Attachments = slices.DeleteFunc(keep.Attachments, func(att ctxbundle.Attachment) bool {
				return strings.HasPrefix(att.SourceID, "overflow:") && att.Name == dropped.StagedFile
			})
		}
	}
	t.Context = &keep
}

func clipUTF8Bytes(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && (s[cut]&0xC0) == 0x80 {
		cut--
	}
	return s[:cut]
}

func fitTaskContext(t *task.Task) {
	fitTaskContextPreserveDiscussion(t)
	if t.Context == nil || taskContextFits(*t) {
		return
	}
	var nonOverflow []ctxbundle.Attachment
	for _, att := range t.Context.Attachments {
		if !strings.HasPrefix(att.SourceID, "overflow:") {
			nonOverflow = append(nonOverflow, att)
		}
	}
	if len(nonOverflow) > 0 {
		trimmed := ctxbundle.Bundle{Version: 1, RecordID: t.Context.RecordID, Attachments: nonOverflow}
		t.Context = &trimmed
		if taskContextFits(*t) {
			return
		}
	}
	t.Context = nil
}

func taskContextFits(t task.Task) bool {
	item := queue.Item{Task: t, Enqueued: t.Issued, Claims: 3}
	b, err := queue.EncodeItem(item)
	if err != nil || len(b) > queue.MaxItem {
		return false
	}
	if t.Context == nil {
		return true
	}
	cb, err := json.Marshal(t.Context)
	return err == nil && len(cb) <= ctxbundle.MaxInlineJSONBytes
}
