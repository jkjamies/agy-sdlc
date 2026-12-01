package gitx

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/secretscan"
)

// Chunk size limits for pre-computed unified diffs staged into a read-only
// directory for agy. Keeping chunks at or below 40 KiB and 700 lines lets
// agy's read_file tool read any chunk in full in a single call.
const (
	maxDiffChunkBytes = 40 * 1024
	maxDiffChunkLines = 700
	isolatedDiffBytes = 32 * 1024
)

type fileDiff struct {
	path   string
	header []byte
	raw    []byte
}

func (r Repo) writeMergeDiffs(ctx context.Context, mergeBase, headSHA, baseSHA, diffDir string) ([]DiffChunk, []DiffChunk, string, error) {
	if err := os.MkdirAll(diffDir, layout.DirMode); err != nil {
		return nil, nil, "", err
	}
	bRaw, err := r.git(ctx, append(append([]string{"diff"}, diffArgs...), "--no-renames", mergeBase, headSHA)...)
	if err != nil {
		return nil, nil, "", err
	}
	aRaw, err := r.git(ctx, append(append([]string{"diff"}, diffArgs...), "--no-renames", mergeBase, baseSHA)...)
	if err != nil {
		return nil, nil, "", err
	}
	bChunks, bIndex, err := writeChunkedDiff(diffDir, "change-b", mergeBase, headSHA, bRaw)
	if err != nil {
		return nil, nil, "", err
	}
	aChunks, aIndex, err := writeChunkedDiff(diffDir, "change-a", mergeBase, baseSHA, aRaw)
	if err != nil {
		return nil, nil, "", err
	}
	indexFile := ""
	if len(bChunks) > 1 || len(aChunks) > 1 {
		indexFile = "index.txt"
		var idx strings.Builder
		idx.WriteString("# Diff chunk & hunk-header index\n\n")
		idx.WriteString("## Change B (PR branch: MergeBase..HeadSHA)\n")
		idx.WriteString(bIndex)
		idx.WriteString("\n## Change A (Base branch: MergeBase..BaseSHA)\n")
		idx.WriteString(aIndex)
		if err := os.WriteFile(filepath.Join(diffDir, indexFile), []byte(idx.String()), layout.FileMode); err != nil {
			return nil, nil, "", err
		}
	}
	return bChunks, aChunks, indexFile, nil
}

func writeChunkedDiff(diffDir, prefix, from, to string, raw []byte) ([]DiffChunk, string, error) {
	files := parseFileDiffs(raw)
	if len(files) == 0 {
		name := prefix + "-001.diff"
		body := []byte(fmt.Sprintf("# (no diff between %s and %s)\n", shortSHA(from), shortSHA(to)))
		if err := os.WriteFile(filepath.Join(diffDir, name), body, layout.FileMode); err != nil {
			return nil, "", err
		}
		chunk := DiffChunk{Name: name, Bytes: len(body)}
		return []DiffChunk{chunk}, fmt.Sprintf("- %s (%d B): (no diff)\n", name, len(body)), nil
	}

	var chunks []DiffChunk
	var indexBuf strings.Builder
	var curBuf bytes.Buffer
	var curFiles []string
	curLines := 0

	flush := func() error {
		if curBuf.Len() == 0 {
			return nil
		}
		name := fmt.Sprintf("%s-%03d.diff", prefix, len(chunks)+1)
		body := slices.Clone(curBuf.Bytes())
		filesCopy := slices.Clone(curFiles)
		for i, p := range filesCopy {
			if rules := secretscan.Found(p); len(rules) > 0 {
				filesCopy[i] = fmt.Sprintf("[path withheld: %s]", strings.Join(rules, "; "))
			}
		}
		if found := secretscan.Found(string(body)); len(found) > 0 {
			body = fmt.Appendf(nil, "# [diff chunk %s withheld: matched credential rule (%s)]\n", name, strings.Join(found, "; "))
		}
		if err := os.WriteFile(filepath.Join(diffDir, name), body, layout.FileMode); err != nil {
			return err
		}
		chunks = append(chunks, DiffChunk{Name: name, Bytes: len(body), Files: filesCopy})
		writeChunkIndex(&indexBuf, name, len(body), filesCopy, body)
		curBuf.Reset()
		curFiles = nil
		curLines = 0
		return nil
	}

	for _, fd := range files {
		fd = sanitizeFileDiff(fd)
		fdLines := countLines(fd.raw)
		isolated := len(fd.raw) > isolatedDiffBytes || fdLines > maxDiffChunkLines
		if isolated {
			if err := flush(); err != nil {
				return nil, "", err
			}
			parts := splitSingleFileDiff(fd)
			for _, part := range parts {
				curBuf.Write(part)
				curFiles = []string{fd.path}
				curLines = countLines(part)
				if err := flush(); err != nil {
					return nil, "", err
				}
			}
			continue
		}
		if curBuf.Len() > 0 && (curBuf.Len()+len(fd.raw) > maxDiffChunkBytes || curLines+fdLines > maxDiffChunkLines) {
			if err := flush(); err != nil {
				return nil, "", err
			}
		}
		curBuf.Write(fd.raw)
		if !slices.Contains(curFiles, fd.path) {
			curFiles = append(curFiles, fd.path)
		}
		curLines += fdLines
	}
	if err := flush(); err != nil {
		return nil, "", err
	}
	return chunks, indexBuf.String(), nil
}

func sanitizeFileDiff(fd fileDiff) fileDiff {
	safePath := fd.path
	if rules := secretscan.Found(safePath); len(rules) > 0 {
		safePath = fmt.Sprintf("[path withheld: %s]", strings.Join(rules, "; "))
	}
	if found := secretscan.Found(string(fd.raw)); len(found) > 0 {
		withheld := fmt.Appendf(nil, "# [file diff %s withheld: matched credential rule (%s)]\n", EscapePath(safePath), strings.Join(found, "; "))
		return fileDiff{path: safePath, header: withheld, raw: withheld}
	}
	fd.path = safePath
	return fd
}

func parseFileDiffs(raw []byte) []fileDiff {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	lines := bytes.SplitAfter(raw, []byte("\n"))
	var out []fileDiff
	var cur []byte
	for _, line := range lines {
		if len(line) == 0 {
			continue
		}
		if bytes.HasPrefix(line, []byte("diff --git ")) && len(cur) > 0 {
			out = append(out, buildFileDiff(cur))
			cur = nil
		}
		cur = append(cur, line...)
	}
	if len(cur) > 0 {
		out = append(out, buildFileDiff(cur))
	}
	return out
}

func buildFileDiff(raw []byte) fileDiff {
	var header []byte
	var parsedPath string
	for _, line := range bytes.SplitAfter(raw, []byte("\n")) {
		if len(line) == 0 {
			continue
		}
		trimmed := strings.TrimRight(string(line), "\r\n")
		if parsedPath == "" && strings.HasPrefix(trimmed, "diff --git ") {
			parsedPath = pathFromDiffGit(trimmed)
		}
		if strings.HasPrefix(trimmed, "+++ ") {
			if p := pathFromPlusMinus(strings.TrimPrefix(trimmed, "+++ ")); p != "" {
				parsedPath = p
			}
		} else if parsedPath == "" && strings.HasPrefix(trimmed, "--- ") {
			if p := pathFromPlusMinus(strings.TrimPrefix(trimmed, "--- ")); p != "" {
				parsedPath = p
			}
		}
		if !bytes.HasPrefix(line, []byte("@@ ")) {
			header = append(header, line...)
			continue
		}
		break
	}
	if len(header) > 1024 {
		firstNL := bytes.IndexByte(header, '\n')
		if firstNL >= 0 {
			header = header[:firstNL+1]
		} else {
			header = header[:1024]
		}
	}
	return fileDiff{path: parsedPath, header: header, raw: slices.Clone(raw)}
}

func pathFromPlusMinus(s string) string {
	s = strings.TrimSpace(s)
	if s == "/dev/null" {
		return ""
	}
	if strings.HasPrefix(s, `"`) {
		if unq, err := strconv.Unquote(s); err == nil {
			s = unq
		}
	}
	if after, ok := strings.CutPrefix(s, "b/"); ok {
		return after
	}
	if after, ok := strings.CutPrefix(s, "a/"); ok {
		return after
	}
	return s
}

func pathFromDiffGit(line string) string {
	rest := strings.TrimPrefix(line, "diff --git ")
	if idx := strings.LastIndex(rest, " b/"); idx >= 0 {
		return rest[idx+3:]
	}
	if idx := strings.LastIndex(rest, ` "b/`); idx >= 0 {
		return pathFromPlusMinus(rest[idx+1:])
	}
	fields := strings.Fields(rest)
	if len(fields) >= 2 {
		return pathFromPlusMinus(fields[len(fields)-1])
	}
	return rest
}

func splitSingleFileDiff(fd fileDiff) [][]byte {
	if len(fd.raw) <= maxDiffChunkBytes && countLines(fd.raw) <= maxDiffChunkLines {
		return [][]byte{fd.raw}
	}
	prefix := fd.header
	if len(prefix) == 0 {
		prefix = []byte(fmt.Sprintf("diff --git a/%s b/%s\n", fd.path, fd.path))
	}
	firstLineEnd := bytes.IndexByte(prefix, '\n')
	contHeader := prefix
	if firstLineEnd >= 0 {
		contHeader = prefix[:firstLineEnd+1]
	}

	body := fd.raw
	if bytes.HasPrefix(body, prefix) {
		body = body[len(prefix):]
	}
	lines := bytes.SplitAfter(body, []byte("\n"))
	var parts [][]byte
	var cur bytes.Buffer
	curLines := 0
	wroteBody := false

	startPart := func() {
		hdr := prefix
		if len(parts) > 0 {
			hdr = append(slices.Clone(contHeader), []byte(fmt.Sprintf("# (continued %s part %d)\n", EscapePath(fd.path), len(parts)+1))...)
		}
		cur.Write(hdr)
		curLines = countLines(hdr)
		wroteBody = false
	}
	flushPart := func() {
		if !wroteBody && len(parts) > 0 {
			cur.Reset()
			curLines = 0
			return
		}
		parts = append(parts, slices.Clone(cur.Bytes()))
		cur.Reset()
		curLines = 0
		wroteBody = false
	}

	startPart()
	for _, line := range lines {
		if len(line) == 0 {
			continue
		}
		for len(line) > 0 {
			budget := maxDiffChunkBytes - cur.Len()
			if budget <= 0 || curLines >= maxDiffChunkLines {
				flushPart()
				startPart()
				budget = maxDiffChunkBytes - cur.Len()
			}
			if len(line) <= budget {
				cur.Write(line)
				curLines++
				wroteBody = true
				break
			}
			// A single minified line larger than budget is sliced cleanly.
			if wroteBody {
				flushPart()
				startPart()
				budget = maxDiffChunkBytes - cur.Len()
			}
			take := min(len(line), max(budget-1, 1))
			cur.Write(line[:take])
			if line[take-1] != '\n' {
				cur.WriteByte('\n')
			}
			curLines++
			wroteBody = true
			line = line[take:]
			flushPart()
			startPart()
		}
	}
	flushPart()
	return parts
}

// EscapePath escapes ASCII and Unicode control characters in a repository path
// so embedded newlines or control runes cannot forge lines in an index or prompt.
func EscapePath(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r < 0x20 || r == 0x7f || unicode.IsControl(r) || r == '\u2028' || r == '\u2029' {
			q := strconv.QuoteRune(r)
			b.WriteString(q[1 : len(q)-1])
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func escapePaths(paths []string) []string {
	out := make([]string, len(paths))
	for i, p := range paths {
		out[i] = EscapePath(p)
	}
	return out
}

func writeChunkIndex(buf *strings.Builder, name string, size int, files []string, body []byte) {
	fmt.Fprintf(buf, "- %s (%d B): %s\n", name, size, strings.Join(escapePaths(files), ", "))
	hunks := 0
	for _, rawLine := range bytes.Split(body, []byte("\n")) {
		line := strings.TrimSpace(string(rawLine))
		if !strings.HasPrefix(line, "@@ ") {
			continue
		}
		hunks++
		if hunks > 20 {
			buf.WriteString("    ... (more hunks)\n")
			break
		}
		if len(line) > 120 {
			line = line[:120] + "..."
		}
		fmt.Fprintf(buf, "    %s\n", line)
	}
}

func countLines(b []byte) int {
	if len(b) == 0 {
		return 0
	}
	n := bytes.Count(b, []byte("\n"))
	if b[len(b)-1] != '\n' {
		n++
	}
	return n
}

func shortSHA(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}
