package orchestrator

import (
	"encoding/json"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/platform/ctxbundle"
	"github.com/jkjamies/agy-sdlc/internal/platform/queue"
	"github.com/jkjamies/agy-sdlc/internal/platform/secretscan"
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

func stripTriageContext(cb *ctxbundle.Bundle) *ctxbundle.Bundle {
	if cb == nil {
		return nil
	}
	out := cb.Clone()
	dropOverflow := map[string]bool{}
	kept := out.Items[:0]
	for _, it := range out.Items {
		if ctxbundle.IsTriageItem(it) {
			if it.StagedFile != "" {
				dropOverflow[it.StagedFile] = true
			}
			continue
		}
		kept = append(kept, it)
	}
	out.Items = kept
	if len(dropOverflow) > 0 {
		for _, it := range out.Items {
			delete(dropOverflow, it.StagedFile)
		}
		out.Attachments = slices.DeleteFunc(out.Attachments, func(att ctxbundle.Attachment) bool {
			return strings.HasPrefix(att.SourceID, "overflow:") && dropOverflow[att.Name]
		})
	}
	if out.Empty() {
		return nil
	}
	return &out
}

func triageItemMatches(it ctxbundle.Item, tc store.TriageContext, expectedBody string) bool {
	if !it.Created.Equal(tc.At) {
		return false
	}
	if tc.StagedFile != "" {
		return it.StagedFile == tc.StagedFile
	}
	return it.Body == expectedBody
}

func ensureTriageContext(rec store.Record, cb *ctxbundle.Bundle) *ctxbundle.Bundle {
	if rec.TriageContext == nil {
		return stripTriageContext(cb)
	}
	tc := *rec.TriageContext
	body := store.FormatTriageContext(tc, "")
	truncated := tc.Truncated
	if len(body) > ctxbundle.TriageInlineBytes {
		body = clipUTF8Bytes(body, ctxbundle.TriageInlineBytes) + "…"
		truncated = true
	}
	if cb != nil {
		triageCount := 0
		var existing ctxbundle.Item
		for _, it := range cb.Items {
			if ctxbundle.IsTriageItem(it) {
				triageCount++
				existing = it
			}
		}
		if triageCount == 1 && triageItemMatches(existing, tc, body) {
			return cloneBundle(cb)
		}
	}
	cleaned := stripTriageContext(cb)
	var out ctxbundle.Bundle
	if cleaned != nil {
		out = *cleaned
	} else {
		out = ctxbundle.Bundle{Version: 1, RecordID: rec.ID}
	}
	if out.Version == 0 {
		out.Version = 1
	}
	if out.RecordID == "" {
		out.RecordID = rec.ID
	}
	if body == "" {
		if out.Empty() {
			return nil
		}
		return &out
	}
	staged := ""
	if tc.StagedFile != "" && ctxbundle.ValidAttachmentName(tc.StagedFile) && tc.SHA256 != "" {
		staged = tc.StagedFile
		if !slices.ContainsFunc(out.Attachments, func(a ctxbundle.Attachment) bool { return a.Name == tc.StagedFile }) {
			out.Attachments = append(out.Attachments, ctxbundle.Attachment{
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
	}
	out.Items = append(out.Items, ctxbundle.Item{
		ID:         "triage-notes",
		Kind:       "triage",
		Source:     "triage",
		Title:      "Triage codebase notes",
		Author:     "triage",
		Created:    tc.At,
		Body:       body,
		Truncated:  truncated,
		StagedFile: staged,
	})
	return &out
}

func ensureRecordContext(rec store.Record, cb *ctxbundle.Bundle) *ctxbundle.Bundle {
	return ensureTriageContext(rec, ensureDiscussionContext(rec, cb))
}

const maxTriageNotesRawBytes = 64 * 1024

func buildTriageContext(recordID string, tr Triage, stageFn func(recordID, fullText string) (string, string, int64, error), now time.Time) *store.TriageContext {
	var files []string
	for _, f := range tr.RelevantFiles {
		clean, ok := task.CleanTargetPath(f)
		if !ok || clean == "" || slices.Contains(files, clean) || len(secretscan.Found(clean)) > 0 {
			continue
		}
		files = append(files, clean)
		if len(files) >= 25 {
			break
		}
	}
	redactedNotes, _ := secretscan.RedactLines(tr.Notes)
	notes := strings.TrimSpace(redactedNotes)
	if notes != "" && ctxbundle.URLUserinfo(notes) {
		notes = "[credential withheld: url-userinfo]"
	}
	if len(files) == 0 && notes == "" {
		return nil
	}
	rawTruncated := len(notes) > maxTriageNotesRawBytes
	if rawTruncated {
		notes = store.ClipBytes(notes, maxTriageNotesRawBytes)
	}
	preview := store.ClipBytes(notes, ctxbundle.TriageInlineBytes)
	tc := &store.TriageContext{
		At:            now,
		Notes:         preview,
		RelevantFiles: files,
	}
	fullText := store.FormatTriageContext(*tc, notes)
	if len(fullText) > maxTriageNotesRawBytes {
		rawTruncated = true
	}
	tc.Truncated = rawTruncated || len(notes) > len(preview) || len(fullText) > ctxbundle.TriageInlineBytes
	if stageFn != nil && fullText != "" {
		if stagedFile, sha, size, err := stageFn(recordID, fullText); err != nil {
			log.Printf("orchestrator: stage triage context %s: %v", recordID, err)
		} else if stagedFile != "" {
			tc.StagedFile = stagedFile
			tc.SHA256 = sha
			tc.Size = size
		}
	}
	return tc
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
