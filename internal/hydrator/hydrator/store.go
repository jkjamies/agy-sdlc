// Package hydrator fetches, scrubs, caches, and stages native ticket context
// and attachments for orchestrator planning and worker runs.
package hydrator

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/jkjamies/agy-sdlc/internal/platform/ctxbundle"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/secretscan"
)

const (
	maxBundleReadBytes       = 16 << 20
	stagedAttachmentFileMode = fs.FileMode(0o400)
)

// Store manages the orchestrator's canonical context cache under <state>/context/<record-id>/.
type Store struct {
	Root string
}

func (s Store) recordDir(recordID string) (string, error) {
	if !ctxbundle.ValidRecordID(recordID) {
		return "", fmt.Errorf("invalid context record id %q", recordID)
	}
	if strings.TrimSpace(s.Root) == "" {
		return "", errors.New("context store root is empty")
	}
	return filepath.Join(s.Root, strings.ToLower(recordID)), nil
}

// AttachmentsDir returns and creates the attachment cache directory for recordID.
func (s Store) AttachmentsDir(recordID string) (string, error) {
	dir, err := s.recordDir(recordID)
	if err != nil {
		return "", err
	}
	attDir := filepath.Join(dir, "attachments")
	if err := os.MkdirAll(attDir, layout.DirMode); err != nil {
		return "", err
	}
	return attDir, nil
}

// Load reads the cached bundle.json for recordID, returning false when absent.
func (s Store) Load(recordID string) (ctxbundle.Bundle, bool, error) {
	dir, err := s.recordDir(recordID)
	if err != nil {
		return ctxbundle.Bundle{}, false, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return ctxbundle.Bundle{}, false, nil
		}
		return ctxbundle.Bundle{}, false, err
	}
	defer root.Close()
	info, err := root.Lstat("bundle.json")
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return ctxbundle.Bundle{}, false, nil
		}
		return ctxbundle.Bundle{}, false, err
	}
	if !info.Mode().IsRegular() {
		return ctxbundle.Bundle{}, false, errors.New("bundle.json is not a regular file")
	}
	f, err := openVerifiedRegular(root, "bundle.json", info)
	if err != nil {
		return ctxbundle.Bundle{}, false, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxBundleReadBytes))
	if err != nil {
		return ctxbundle.Bundle{}, false, err
	}
	var b ctxbundle.Bundle
	if err := json.Unmarshal(raw, &b); err != nil {
		return ctxbundle.Bundle{}, false, fmt.Errorf("parse bundle.json: %w", err)
	}
	if b.RecordID == "" {
		b.RecordID = recordID
	}
	return b, true, nil
}

// Save writes b atomically to <root>/<record-id>/bundle.json with mode 0600.
func (s Store) Save(recordID string, b ctxbundle.Bundle) error {
	dir, err := s.recordDir(recordID)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(dir, "attachments"), layout.DirMode); err != nil {
		return err
	}
	b.RecordID = recordID
	if b.Version == 0 {
		b.Version = 1
	}
	data, err := json.MarshalIndent(b, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomicFile(filepath.Join(dir, "bundle.json"), append(data, '\n'), layout.FileMode)
}

// AttachmentExists reports whether attachment name is cached as a regular file for recordID.
func (s Store) AttachmentExists(recordID, name string) bool {
	if !ctxbundle.ValidAttachmentName(name) {
		return false
	}
	dir, err := s.recordDir(recordID)
	if err != nil {
		return false
	}
	root, err := os.OpenRoot(filepath.Join(dir, "attachments"))
	if err != nil {
		return false
	}
	defer root.Close()
	info, err := root.Lstat(name)
	return err == nil && info.Mode().IsRegular()
}

func (s Store) readTextAttachmentPreview(recordID, name string, maxBytes int64) string {
	if !ctxbundle.ValidAttachmentName(name) || maxBytes <= 0 {
		return ""
	}
	dir, err := s.recordDir(recordID)
	if err != nil {
		return ""
	}
	root, err := os.OpenRoot(filepath.Join(dir, "attachments"))
	if err != nil {
		return ""
	}
	defer root.Close()
	info, err := root.Lstat(name)
	if err != nil || !info.Mode().IsRegular() {
		return ""
	}
	f, err := openVerifiedRegular(root, name, info)
	if err != nil {
		return ""
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxBytes))
	if err != nil {
		return ""
	}
	return string(raw)
}

const (
	// MaxDiscussionRawBytes caps one raw owner discussion reply staged on disk.
	MaxDiscussionRawBytes = 1 << 20
	discussionFencePrefix = "DISCUSSION-ROUND"

	// MaxTriageNotesRawBytes caps one raw triage handoff note staged on disk.
	MaxTriageNotesRawBytes = 64 * 1024
	triageFencePrefix      = "TRIAGE-NOTES"
)

// StageDiscussionRound writes fullText as a scrubbed, fenced read-only markdown
// file inside <root>/<record-id>/attachments/ without touching bundle.json.
func (s Store) StageDiscussionRound(recordID, roundID, fullText string) (stagedFile, sha256Hex string, size int64, err error) {
	attDir, err := s.AttachmentsDir(recordID)
	if err != nil {
		return "", "", 0, err
	}
	body := clipUTF8(strings.TrimSpace(fullText), MaxDiscussionRawBytes)
	mark := discussionFencePrefix + "-" + strings.ToLower(rand.Text())
	clean := strings.ReplaceAll(body, mark, "")
	fenced := []byte("<<<" + mark + "\n" + clean + "\n" + mark + ">>>\n")
	sum := sha256.Sum256(fenced)
	shaHex := hex.EncodeToString(sum[:])
	safeName := ctxbundle.SafeAttachmentName(shaHex, cmpOr(roundID, "discussion")+".md")
	if err := writeAtomicFile(filepath.Join(attDir, safeName), fenced, layout.FileMode); err != nil {
		return "", "", 0, err
	}
	return safeName, shaHex, int64(len(fenced)), nil
}

// ReadDiscussionRound reads a staged discussion round file for recordID,
// stripping its outer DISCUSSION-ROUND fence when present.
func (s Store) ReadDiscussionRound(recordID, stagedFile string) (string, bool) {
	if strings.TrimSpace(s.Root) == "" || strings.TrimSpace(stagedFile) == "" {
		return "", false
	}
	raw := s.readTextAttachmentPreview(recordID, stagedFile, MaxDiscussionRawBytes+4096)
	if raw == "" {
		return "", false
	}
	if body, ok := stripOuterFence(raw, discussionFencePrefix); ok {
		return body, true
	}
	if body, ok := stripOuterFence(raw, "CONTEXT-ITEM"); ok {
		return body, true
	}
	return strings.TrimSpace(raw), true
}

// StageTriageNotes writes fullText as a scrubbed, fenced read-only markdown
// file inside <root>/<record-id>/attachments/ without touching bundle.json.
func (s Store) StageTriageNotes(recordID, fullText string) (stagedFile, sha256Hex string, size int64, err error) {
	attDir, err := s.AttachmentsDir(recordID)
	if err != nil {
		return "", "", 0, err
	}
	redacted, _ := secretscan.RedactLines(fullText)
	if ctxbundle.URLUserinfo(redacted) {
		redacted = "[credential withheld: url-userinfo]"
	}
	body := clipUTF8(strings.TrimSpace(redacted), MaxTriageNotesRawBytes)
	mark := triageFencePrefix + "-" + strings.ToLower(rand.Text())
	clean := strings.ReplaceAll(body, mark, "")
	fenced := []byte("<<<" + mark + "\n" + clean + "\n" + mark + ">>>\n")
	sum := sha256.Sum256(fenced)
	shaHex := hex.EncodeToString(sum[:])
	safeName := ctxbundle.SafeAttachmentName(shaHex, "triage-notes.md")
	if err := writeAtomicFile(filepath.Join(attDir, safeName), fenced, layout.FileMode); err != nil {
		return "", "", 0, err
	}
	return safeName, shaHex, int64(len(fenced)), nil
}

// ReadTriageNotes reads a staged triage notes file for recordID, stripping its
// outer TRIAGE-NOTES fence when present.
func (s Store) ReadTriageNotes(recordID, stagedFile string) (string, bool) {
	if strings.TrimSpace(s.Root) == "" || strings.TrimSpace(stagedFile) == "" {
		return "", false
	}
	raw := s.readTextAttachmentPreview(recordID, stagedFile, MaxTriageNotesRawBytes+4096)
	if raw == "" {
		return "", false
	}
	if body, ok := stripOuterFence(raw, triageFencePrefix); ok {
		return body, true
	}
	if body, ok := stripOuterFence(raw, "CONTEXT-ITEM"); ok {
		return body, true
	}
	return strings.TrimSpace(raw), true
}

// FetchAttachment copies cached attachment name for recordID into dstPath, bounded by maxBytes.
func (s Store) FetchAttachment(recordID, name, dstPath string, maxBytes int64) error {
	if !ctxbundle.ValidAttachmentName(name) {
		return fmt.Errorf("%q is not a valid attachment name", name)
	}
	if maxBytes <= 0 {
		maxBytes = ctxbundle.DefaultMaxFileBytes
	}
	dir, err := s.recordDir(recordID)
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(filepath.Join(dir, "attachments"))
	if err != nil {
		return err
	}
	defer root.Close()
	info, err := root.Lstat(name)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", name)
	}
	if info.Size() > maxBytes {
		return fmt.Errorf("%s exceeds %d bytes", name, maxBytes)
	}
	f, err := openVerifiedRegular(root, name, info)
	if err != nil {
		return err
	}
	defer f.Close()
	return copyReaderAtomic(f, dstPath, maxBytes, layout.FileMode)
}

// Stage creates a temporary /tmp/agy-ctx-* read-only directory containing
// SHA-256-verified copies of every staged attachment in b.
func (s Store) Stage(recordID string, b ctxbundle.Bundle) (string, error) {
	if !b.HasStagedAttachments() {
		return "", nil
	}
	dir, err := s.recordDir(recordID)
	if err != nil {
		return "", err
	}
	attRoot, err := os.OpenRoot(filepath.Join(dir, "attachments"))
	if err != nil {
		return "", err
	}
	defer attRoot.Close()
	stageDir, err := makeContextTempDir()
	if err != nil {
		return "", err
	}
	ok := false
	defer func() {
		if !ok {
			_ = os.RemoveAll(stageDir)
		}
	}()
	for _, att := range b.Attachments {
		if att.Kind == "skipped" || att.SHA256 == "" || !ctxbundle.ValidAttachmentName(att.Name) {
			continue
		}
		info, lerr := attRoot.Lstat(att.Name)
		if lerr != nil || !info.Mode().IsRegular() {
			return "", fmt.Errorf("staged attachment %s is unavailable", att.Name)
		}
		f, ferr := openVerifiedRegular(attRoot, att.Name, info)
		if ferr != nil {
			return "", ferr
		}
		dst := filepath.Join(stageDir, att.Name)
		gotSHA, cerr := copyAndHashAtomic(f, dst, ctxbundle.MaxAllowedFileBytes, stagedAttachmentFileMode)
		_ = f.Close()
		if cerr != nil {
			return "", cerr
		}
		if gotSHA != att.SHA256 {
			return "", fmt.Errorf("attachment %s sha256 mismatch", att.Name)
		}
	}
	ok = true
	return stageDir, nil
}

func makeContextTempDir() (string, error) {
	base := "/tmp"
	if info, err := os.Stat(base); err != nil || !info.IsDir() {
		base = ""
	}
	d, err := os.MkdirTemp(base, "agy-ctx-")
	if err != nil {
		return "", err
	}
	if err := os.Chmod(d, layout.DirMode); err != nil {
		_ = os.RemoveAll(d)
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(d); err == nil {
		return resolved, nil
	}
	return d, nil
}

func openVerifiedRegular(root *os.Root, name string, info fs.FileInfo) (*os.File, error) {
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	got, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	if !got.Mode().IsRegular() {
		_ = f.Close()
		return nil, fmt.Errorf("%s is not a regular file", name)
	}
	if !os.SameFile(info, got) {
		_ = f.Close()
		return nil, fmt.Errorf("%s changed while it was read", name)
	}
	return f, nil
}

func writeAtomicFile(path string, data []byte, mode fs.FileMode) error {
	f, err := os.CreateTemp(filepath.Dir(path), layout.TempFilePattern)
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, werr := f.Write(data)
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Chmod(tmp, mode)
	}
	if werr == nil {
		werr = os.Rename(tmp, path)
	}
	if werr != nil {
		_ = os.Remove(tmp)
	}
	return werr
}

func copyReaderAtomic(r io.Reader, dstPath string, maxBytes int64, mode fs.FileMode) error {
	_, err := copyAndHashAtomic(r, dstPath, maxBytes, mode)
	return err
}

func copyAndHashAtomic(r io.Reader, dstPath string, maxBytes int64, mode fs.FileMode) (string, error) {
	f, err := os.CreateTemp(filepath.Dir(dstPath), ".att-*")
	if err != nil {
		return "", err
	}
	tmp := f.Name()
	h := sha256.New()
	n, cerr := io.Copy(io.MultiWriter(f, h), io.LimitReader(r, maxBytes+1))
	closeErr := f.Close()
	if cerr != nil {
		_ = os.Remove(tmp)
		return "", cerr
	}
	if closeErr != nil {
		_ = os.Remove(tmp)
		return "", closeErr
	}
	if n > maxBytes {
		_ = os.Remove(tmp)
		return "", fmt.Errorf("attachment exceeds %d bytes", maxBytes)
	}
	if err := os.Chmod(tmp, mode); err != nil {
		_ = os.Remove(tmp)
		return "", err
	}
	if err := os.Rename(tmp, dstPath); err != nil {
		_ = os.Remove(tmp)
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
