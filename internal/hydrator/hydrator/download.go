package hydrator

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/jkjamies/agy-sdlc/internal/platform/ctxbundle"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/secretscan"
)

const (
	perItemInlineBytes = 2048
	inlinePreviewBytes = 400
	scanChunkBytes     = 1 << 20
	scanOverlapBytes   = 4 << 10
)

type downloadState struct {
	limits     ctxbundle.Limits
	attDir     string
	cached     map[string]ctxbundle.Attachment
	totalBytes int64
	fileCount  int
}

type downloadSpec struct {
	sourceID string
	source   string
	origName string
	url      string
	declared int64
	fetch    func(dst io.Writer, maxBytes int64) (int64, error)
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

func scrubAttachmentURL(raw string) string {
	if rules := credentialURLRules(raw); len(rules) > 0 {
		return ""
	}
	return raw
}

func skippedAttachment(spec downloadSpec, reason, mime string, size int64) ctxbundle.Attachment {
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
		URL:           scrubAttachmentURL(spec.url),
		SkippedReason: redactText(reason),
	}
}

func checkDownloadLimits(ctx context.Context, dl *downloadState, spec downloadSpec) string {
	if dl.fileCount >= dl.limits.MaxFiles {
		return fmt.Sprintf("exceeded max_files (%d)", dl.limits.MaxFiles)
	}
	if spec.declared > dl.limits.MaxFileBytes {
		return fmt.Sprintf("exceeds max_file_mb (%d MiB)", dl.limits.MaxFileBytes>>20)
	}
	if spec.declared > 0 && dl.totalBytes+spec.declared > dl.limits.MaxTotalBytes {
		return fmt.Sprintf("exceeds max_total_mb (%d MiB)", dl.limits.MaxTotalBytes>>20)
	}
	if ctx.Err() != nil {
		return ctx.Err().Error()
	}
	return ""
}

func (h Hydrator) processDownload(ctx context.Context, dl *downloadState, spec downloadSpec) ctxbundle.Attachment {
	if cached, ok := dl.cached[spec.sourceID]; ok {
		cached.URL = scrubAttachmentURL(cached.URL)
		dl.fileCount++
		dl.totalBytes += cached.Size
		return cached
	}
	if reason := checkDownloadLimits(ctx, dl, spec); reason != "" {
		return skippedAttachment(spec, reason, "", spec.declared)
	}

	tmp, err := os.CreateTemp(dl.attDir, ".dl-*")
	if err != nil {
		return skippedAttachment(spec, err.Error(), "", spec.declared)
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
		return skippedAttachment(spec, ferr.Error(), "", max(n, spec.declared))
	}
	if dl.totalBytes+n > dl.limits.MaxTotalBytes {
		return skippedAttachment(spec, fmt.Sprintf("exceeds max_total_mb (%d MiB)", dl.limits.MaxTotalBytes>>20), "", n)
	}

	sniffed, serr := sniffFileMIME(tmpPath)
	if serr != nil {
		return skippedAttachment(spec, serr.Error(), "", n)
	}
	kind, allowed := ctxbundle.ClassifyAttachment(spec.origName, sniffed)
	if !allowed {
		return skippedAttachment(spec, "unsupported binary or archive type", sniffed, n)
	}
	if kind == "text" {
		att, ok, reason := h.finalizeTextAttachment(tmpPath, dl, spec, sniffed, n)
		if !ok {
			return skippedAttachment(spec, reason, sniffed, n)
		}
		return att
	}
	att, ok, reason := commitBinaryAttachment(tmpPath, dl, spec, kind, sniffed, n)
	if !ok {
		return skippedAttachment(spec, reason, sniffed, n)
	}
	cleanup = false
	return att
}

func commitBinaryAttachment(tmpPath string, dl *downloadState, spec downloadSpec, kind, sniffed string, size int64) (ctxbundle.Attachment, bool, string) {
	shaHex, err := hashFile(tmpPath)
	if err != nil {
		return ctxbundle.Attachment{}, false, err.Error()
	}
	safeName := ctxbundle.SafeAttachmentName(shaHex, spec.origName)
	dstPath := filepath.Join(dl.attDir, safeName)
	if err := os.Chmod(tmpPath, layout.FileMode); err != nil {
		return ctxbundle.Attachment{}, false, err.Error()
	}
	if err := os.Rename(tmpPath, dstPath); err != nil {
		return ctxbundle.Attachment{}, false, err.Error()
	}
	dl.fileCount++
	dl.totalBytes += size
	return ctxbundle.Attachment{
		Name:     safeName,
		OrigName: spec.origName,
		SourceID: spec.sourceID,
		Source:   spec.source,
		MIME:     sniffed,
		Kind:     kind,
		Size:     size,
		SHA256:   shaHex,
		URL:      scrubAttachmentURL(spec.url),
	}, true, ""
}

func (h Hydrator) finalizeTextAttachment(tmpPath string, dl *downloadState, spec downloadSpec, sniffed string, rawSize int64) (ctxbundle.Attachment, bool, string) {
	f, err := os.Open(tmpPath)
	if err != nil {
		return ctxbundle.Attachment{}, false, err.Error()
	}
	defer f.Close()

	var textBytes []byte
	if strings.EqualFold(filepath.Ext(spec.origName), ".har") {
		textBytes, err = readSanitizedHAR(f, rawSize, dl.limits)
	} else {
		textBytes, err = readBoundedScannedFile(f, dl.limits.MaxStagedTextBytes, dl.limits.MaxScanBytes)
	}
	if err != nil {
		return ctxbundle.Attachment{}, false, err.Error()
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
		URL:      scrubAttachmentURL(spec.url),
		Fenced:   true,
	}, true, ""
}

func readSanitizedHAR(f *os.File, rawSize int64, limits ctxbundle.Limits) ([]byte, error) {
	if rawSize > limits.MaxScanBytes {
		return []byte(fmt.Sprintf("[har withheld: exceeds %d-byte secret-scan limit]", limits.MaxScanBytes)), nil
	}
	raw, err := io.ReadAll(io.LimitReader(f, limits.MaxScanBytes+1))
	if err != nil {
		return nil, err
	}
	scrubbed, _ := ctxbundle.SanitizeHAR(raw)
	if rules := secretscan.Found(string(scrubbed)); len(rules) > 0 {
		return []byte(withheldRules(rules)), nil
	}
	return clipTextMiddle(scrubbed, limits.MaxStagedTextBytes), nil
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
		if bodyLen > 0 {
			// Stage every non-empty item on disk so ManifestOnly follow-up prompts
			// retain zero-loss read_file access; overflow: entries never count
			// against Limits.MaxFiles and are omitted from FormatPrompt's
			// Attachments block.
			fenced := []byte(h.fence("CONTEXT-ITEM", it.Body))
			sum := sha256.Sum256(fenced)
			shaHex := hex.EncodeToString(sum[:])
			orig := cmpOr(it.ID, "item") + ".md"
			safeName := ctxbundle.SafeAttachmentName(shaHex, orig)
			if err := writeAtomicFile(filepath.Join(attDir, safeName), fenced, layout.FileMode); err != nil {
				return err
			}
			it.StagedFile = safeName
			if ctxbundle.IsDiscussionItem(*it) {
				if bodyLen > ctxbundle.DiscussionInlineBytes {
					it.Body = clipUTF8(it.Body, ctxbundle.DiscussionInlineBytes) + "…"
					it.Truncated = true
				}
			} else if ctxbundle.IsTriageItem(*it) {
				if bodyLen > ctxbundle.TriageInlineBytes {
					it.Body = clipUTF8(it.Body, ctxbundle.TriageInlineBytes) + "…"
					it.Truncated = true
				}
			} else {
				needClip := bodyLen > perItemInlineBytes || (bodyLen > inlinePreviewBytes && inlineUsed+bodyLen > limits.MaxInlineBytes/2)
				if needClip {
					it.Body = clipUTF8(it.Body, inlinePreviewBytes) + "…"
					it.Truncated = true
				}
			}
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
