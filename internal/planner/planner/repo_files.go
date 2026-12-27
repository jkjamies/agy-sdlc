package planner

import (
	"crypto/rand"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/jkjamies/agy-sdlc/internal/platform/ctxbundle"
	"github.com/jkjamies/agy-sdlc/internal/platform/gitx"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/secretscan"
)

const (
	repoTrackedFilesName = "repo-tracked-files.txt"
	stagedRepoFileMode   = 0o400
)

type trackedDirStat struct {
	dir   string
	count int
}

func filterTrackedFiles(files []string) (clean []string, withheld int) {
	clean = make([]string, 0, len(files))
	for _, raw := range files {
		if len(secretscan.Found(raw)) > 0 || ctxbundle.URLUserinfo(raw) {
			withheld++
			continue
		}
		escaped := gitx.EscapePath(raw)
		if escaped == "" {
			continue
		}
		if len(secretscan.Found(escaped)) > 0 || ctxbundle.URLUserinfo(escaped) {
			withheld++
			continue
		}
		clean = append(clean, escaped)
	}
	return clean, withheld
}

func inlineTrackedFiles(clean []string, withheld, maxEntries, maxBytes int) (string, bool) {
	if len(clean) == 0 {
		if withheld == 0 {
			return "", true
		}
		return clip(fmt.Sprintf("... (%d credential-shaped tracked path(s) withheld)", withheld), maxBytes), true
	}
	if len(clean) > maxEntries {
		return "", false
	}
	totalBytes := len(clean) - 1
	for _, p := range clean {
		totalBytes += len(p)
		if totalBytes > maxBytes {
			return "", false
		}
	}
	rawBody := strings.Join(clean, "\n")
	if withheld > 0 {
		rawBody += fmt.Sprintf("\n... (%d tracked files shown; %d credential-shaped path(s) withheld)", len(clean), withheld)
	}
	if len(rawBody) > maxBytes {
		return "", false
	}
	if len(secretscan.Found(rawBody)) > 0 {
		rawBody, _ = secretscan.RedactLines(rawBody)
	}
	return rawBody, true
}

func validatePrivateStageDir(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	cleaned := filepath.Clean(trimmed)
	if !filepath.IsAbs(cleaned) || cleaned == "/" {
		return ""
	}
	info, err := os.Lstat(cleaned)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm()&0o077 != 0 {
		return ""
	}
	return cleaned
}

// stageTrackedFiles spills the complete, untruncated, credential-filtered
// tracked file list into a 0400 randomly fenced file inside the unified
// context workspace directory whenever the list exceeds the inline prompt
// budget. Small repositories fit inline and trigger zero disk I/O.
func stageTrackedFiles(existingDir string, files []string, maxEntries, maxBytes int) (stagedPath, createdDir string, err error) {
	if len(files) == 0 || maxEntries <= 0 || maxBytes <= 0 {
		return "", "", nil
	}
	clean, withheld := filterTrackedFiles(files)
	if len(clean) == 0 {
		return "", "", nil
	}
	if _, fits := inlineTrackedFiles(clean, withheld, maxEntries, maxBytes); fits {
		return "", "", nil
	}
	targetDir := validatePrivateStageDir(existingDir)
	if targetDir == "" {
		createdDir, err = makeContextTempDir()
		if err != nil {
			return "", "", err
		}
		targetDir = createdDir
	}
	cleanupCreated := func() {
		if createdDir != "" {
			_ = os.RemoveAll(createdDir)
		}
	}

	mark := "REPO-FILES-" + strings.ToLower(rand.Text())
	var inner strings.Builder
	for _, p := range clean {
		inner.WriteString(strings.ReplaceAll(p, mark, ""))
		inner.WriteByte('\n')
	}
	innerStr := inner.String()
	if len(secretscan.Found(innerStr)) > 0 {
		innerStr, _ = secretscan.RedactLines(innerStr)
	}
	var body strings.Builder
	body.WriteString("<<<" + mark + "\n")
	body.WriteString(innerStr)
	if withheld > 0 {
		fmt.Fprintf(&body, "... (%d tracked files total; %d credential-shaped path(s) withheld)\n", len(clean), withheld)
	}
	body.WriteString(mark + ">>>\n")

	if werr := writeExclusiveReadOnlyInDir(targetDir, repoTrackedFilesName, body.String()); werr != nil {
		cleanupCreated()
		return "", "", fmt.Errorf("stage tracked files index: %w", werr)
	}
	return filepath.Join(targetDir, repoTrackedFilesName), createdDir, nil
}

func writeExclusiveReadOnlyInDir(dir, name, content string) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	f, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, stagedRepoFileMode)
	if err != nil {
		return err
	}
	_, werr := f.WriteString(content)
	cerr := f.Chmod(stagedRepoFileMode)
	closeErr := f.Close()
	if err := firstErr(werr, cerr, closeErr); err != nil {
		_ = root.Remove(name)
		return err
	}
	return nil
}

func firstErr(errs ...error) error {
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

func makeContextTempDir() (string, error) {
	base := ""
	if info, err := os.Stat("/tmp"); err == nil && info.IsDir() {
		base = "/tmp"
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
		d = resolved
	}
	return d, nil
}

func formatTrackedFiles(files []string, maxEntries, maxBytes int) string {
	body, _ := formatTrackedFilesWithStage(files, maxEntries, maxBytes, "")
	return body
}

func formatTrackedFilesWithStage(files []string, maxEntries, maxBytes int, stagedPath string) (string, bool) {
	if len(files) == 0 || maxEntries <= 0 || maxBytes <= 0 {
		return "", false
	}
	clean, withheld := filterTrackedFiles(files)
	if body, fits := inlineTrackedFiles(clean, withheld, maxEntries, maxBytes); fits {
		return body, false
	}
	if staged := strings.TrimSpace(stagedPath); staged != "" {
		return formatTrackedFilesOverview(clean, withheld, staged, maxBytes), true
	}
	return formatBoundedInlineTrackedFiles(clean, withheld, maxEntries, maxBytes), false
}

func sortedTrackedDirs(paths []string) []trackedDirStat {
	dirCounts := make(map[string]int)
	for _, p := range paths {
		dirCounts[topTrackedDir(p)]++
	}
	dirs := make([]trackedDirStat, 0, len(dirCounts))
	for d, c := range dirCounts {
		dirs = append(dirs, trackedDirStat{dir: d, count: c})
	}
	slices.SortFunc(dirs, func(a, b trackedDirStat) int {
		if a.count != b.count {
			return b.count - a.count
		}
		return strings.Compare(a.dir, b.dir)
	})
	return dirs
}

func formatTrackedFilesOverview(clean []string, withheld int, stagedPath string, maxBytes int) string {
	withheldNote := ""
	if withheld > 0 {
		withheldNote = fmt.Sprintf("; %d credential-shaped path(s) withheld", withheld)
	}
	header := fmt.Sprintf("Total tracked files: %d%s\nComplete untruncated list staged read-only at: %s", len(clean), withheldNote, stagedPath)
	if len(header) >= maxBytes {
		return clip(header, maxBytes)
	}
	dirs := sortedTrackedDirs(clean)
	var b strings.Builder
	b.WriteString(header)
	if len(dirs) == 0 {
		return b.String()
	}
	const heading = "\nDirectory overview (file counts):"
	var body strings.Builder
	const tailReserve = 48
	for i, d := range dirs {
		line := fmt.Sprintf("\n- %s (%d)", d.dir, d.count)
		remaining := len(dirs) - i
		reserve := 0
		if remaining > 1 {
			reserve = tailReserve
		}
		if b.Len()+len(heading)+body.Len()+len(line)+reserve > maxBytes {
			tail := fmt.Sprintf("\n... (+%d more directories)", remaining)
			if b.Len()+len(heading)+body.Len()+len(tail) <= maxBytes {
				body.WriteString(tail)
			}
			break
		}
		body.WriteString(line)
	}
	if body.Len() > 0 {
		b.WriteString(heading)
		b.WriteString(body.String())
	}
	return b.String()
}

func formatBoundedInlineTrackedFiles(clean []string, withheld, maxEntries, maxBytes int) string {
	withheldNote := ""
	if withheld > 0 {
		withheldNote = fmt.Sprintf("; %d credential-shaped path(s) withheld", withheld)
	}
	footerReserve := min(512, maxBytes/2)
	entryBudget := maxBytes - footerReserve
	var shown strings.Builder
	shownCount := 0
	for _, p := range clean {
		if shownCount >= maxEntries {
			break
		}
		need := len(p)
		if shownCount > 0 {
			need++
		}
		if shown.Len()+need > entryBudget {
			break
		}
		if shownCount > 0 {
			shown.WriteByte('\n')
		}
		shown.WriteString(p)
		shownCount++
	}

	dirs := sortedTrackedDirs(clean[shownCount:])
	var dirSummary strings.Builder
	const maxDirSummaryBytes = 320
	for _, d := range dirs {
		entry := fmt.Sprintf("%s (%d)", d.dir, d.count)
		sep := ""
		if dirSummary.Len() > 0 {
			sep = ", "
		}
		if dirSummary.Len()+len(sep)+len(entry) > maxDirSummaryBytes {
			break
		}
		dirSummary.WriteString(sep)
		dirSummary.WriteString(entry)
	}
	footer := fmt.Sprintf("... (%d of %d tracked files shown%s; remaining directories: %s)",
		shownCount, len(clean), withheldNote, dirSummary.String())
	if dirSummary.Len() == 0 {
		footer = fmt.Sprintf("... (%d of %d tracked files shown%s)", shownCount, len(clean), withheldNote)
	}
	if shown.Len() == 0 {
		return clip(footer, maxBytes)
	}
	rem := maxBytes - shown.Len() - 1
	if rem <= 0 {
		return shown.String()
	}
	out := shown.String() + "\n" + clip(footer, rem)
	if len(secretscan.Found(out)) > 0 {
		out, _ = secretscan.RedactLines(out)
	}
	return out
}

func topTrackedDir(p string) string {
	first, rest, ok := strings.Cut(p, "/")
	if !ok {
		return "."
	}
	second, _, hasSub := strings.Cut(rest, "/")
	if !hasSub {
		return first
	}
	return first + "/" + second
}
