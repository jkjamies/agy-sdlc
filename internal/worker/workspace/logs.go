package workspace

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"syscall"
	"unicode/utf8"

	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/secretscan"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/worker/turn"
)

const (
	logScanChunk   = 1 << 20
	logScanOverlap = 4 << 10
	// MaxLogScanBytes caps how many bytes streaming secret scanning inspects in
	// an oversized check log before withholding the log instead of holding a
	// worker slot busy indefinitely.
	MaxLogScanBytes int64 = 64 << 20
)

var errLogScanBudget = errors.New("log exceeds secret-scan size budget")

// StageLocalLog reads a local check or setup log under Paths.Out/logs with
// streaming secret scanning and size bounding, returning the inline tail and
// optional staged read-only file path when the log exceeded LogTailBytes.
func (w *Workspace) StageLocalLog(logName string) (tail, stagedPath string) {
	logBase := slashBase(logName)
	if logBase == "" || logBase == "." || logBase == ".." || strings.Contains(logBase, "\\") {
		return "(log unavailable)", ""
	}
	root, err := os.OpenRoot(w.Paths.Out)
	if err != nil {
		return "(log unavailable)", ""
	}
	defer root.Close()
	b, overMax, withheld, err := readBoundedRootRegular(root, layout.LogsDir+"/"+logBase, MaxStagedLog)
	if err != nil {
		return "(log unavailable)", ""
	}
	clean := string(b)
	tail = trailingLogTail(clean, LogTailBytes)
	if !withheld && (overMax || len(clean) > LogTailBytes) {
		stagedPath = w.StageLogFile(safeLogName(logBase), "CHECK-LOG", clean)
	}
	return tail, stagedPath
}

// StageSeedCheckLog stages the resumed checkpoint's bounded check log into
// LogDir and returns its path, or "" when no seed check log is present.
func (w *Workspace) StageSeedCheckLog() string {
	if len(w.Seed.CheckLog) == 0 {
		return ""
	}
	return w.StageLogFile("seed-check.log", "CHECK-LOG", string(w.Seed.CheckLog))
}

// PrepareResolveChecks redacts credentials from failing CI checks and
// top-level owner pull-request comments on Task.PR and stages detailed or
// oversized outputs as fenced read-only files under LogDir.
func (w *Workspace) PrepareResolveChecks() (task.Task, map[string]string) {
	t := w.Task
	if t.PR == nil || (len(t.PR.Checks) == 0 && len(t.PR.Comments) == 0) {
		return t, nil
	}
	pr := *t.PR
	staged := map[string]string{}
	if len(t.PR.Comments) > 0 {
		pr.Comments = slices.Clone(t.PR.Comments)
		for i := range pr.Comments {
			pr.Comments[i].Body = redactLogCredentials(pr.Comments[i].Body)
		}
		stageComment := func(c task.PRComment) {
			if staged[c.ID] != "" || strings.TrimSpace(c.Body) == "" {
				return
			}
			raw := fmt.Sprintf("Comment: %s by %s\n\n%s\n", c.ID, strings.Join(strings.Fields(c.Author), " "), strings.TrimSpace(c.Body))
			token := safeLogToken(c.ID)
			fileName := fmt.Sprintf("comment-%s.log", token)
			if p := w.StageLogFile(fileName, "COMMENT-"+strings.ToUpper(token), raw); p != "" {
				staged[c.ID] = p
			}
		}
		_, overComments := turn.PRCommentList(pr.Comments, nil)
		for _, c := range pr.Comments {
			indented := strings.ReplaceAll(strings.TrimSpace(c.Body), "\n", "\n    ")
			if len(indented) > turn.MaxAsk || overComments {
				stageComment(c)
			}
		}
		if len(staged) > 0 && !overComments {
			if _, overWithStaged := turn.PRCommentList(pr.Comments, staged); overWithStaged {
				for _, c := range pr.Comments {
					stageComment(c)
				}
			}
		}
	}
	if len(t.PR.Checks) > 0 {
		pr.Checks = slices.Clone(t.PR.Checks)
		for i := range pr.Checks {
			pr.Checks[i].Summary = redactLogCredentials(pr.Checks[i].Summary)
			pr.Checks[i].Text = redactLogCredentials(pr.Checks[i].Text)
		}
		_, overThreads := turn.CheckList(pr.Checks, nil)
		for _, c := range pr.Checks {
			if strings.TrimSpace(c.Text) == "" && len(c.Summary) <= turn.MaxCheckSummary && (!overThreads || strings.TrimSpace(c.Summary) == "") {
				continue
			}
			var raw strings.Builder
			fmt.Fprintf(&raw, "Check: %s (%s)\n", strings.Join(strings.Fields(c.Name), " "), c.ID)
			if s := strings.TrimSpace(c.Summary); s != "" {
				fmt.Fprintf(&raw, "\nSummary:\n%s\n", s)
			}
			if txt := strings.TrimSpace(c.Text); txt != "" {
				fmt.Fprintf(&raw, "\nText:\n%s\n", txt)
			}
			token := safeLogToken(c.ID)
			fileName := fmt.Sprintf("check-%s.log", token)
			if p := w.StageLogFile(fileName, "CHECK-"+strings.ToUpper(token), raw.String()); p != "" {
				staged[c.ID] = p
			}
		}
	}
	t.PR = &pr
	if len(staged) == 0 {
		return t, nil
	}
	return t, staged
}

// StageLogFile redacts credentials in body, wraps it in a fresh untrusted
// fence, and writes it atomically to LogDir/fileName.
func (w *Workspace) StageLogFile(fileName, fenceLabel, body string) string {
	if w.LogDir == "" {
		return ""
	}
	clean := redactLogCredentials(body)
	_, fenced := (turn.Prompts{Fence: w.FenceFn}).Fenced(fenceLabel, clean)
	p := filepath.Join(w.LogDir, safeLogName(fileName))
	if err := WriteAtomic(p, []byte(fenced)); err != nil {
		return ""
	}
	return p
}

func trailingLogTail(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	b := []byte(s[len(s)-limit:])
	if tail := trimToLineStart(b); len(tail) > 0 && len(tail) < len(b) {
		return string(tail)
	}
	for len(b) > 0 && !utf8.RuneStart(b[0]) {
		b = b[1:]
	}
	return string(b)
}

func withheldRules(rules []string) string {
	return fmt.Sprintf("[credential withheld: %s]", strings.Join(rules, ", "))
}

func redactLogCredentials(s string) string {
	if rules := secretscan.Found(s); len(rules) > 0 {
		return withheldRules(rules)
	}
	return s
}

func safeLogToken(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'A' && c <= 'Z':
			b.WriteByte(c + ('a' - 'A'))
		case (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '.' || c == '_' || c == '-':
			b.WriteByte(c)
		default:
			b.WriteByte('-')
		}
	}
	cleaned := strings.Trim(b.String(), ".-")
	if cleaned == "" || cleaned == "." || cleaned == ".." {
		return "log"
	}
	return cleaned
}

func safeLogName(name string) string {
	base := safeLogToken(slashBase(name))
	if !strings.HasSuffix(base, ".log") {
		base += ".log"
	}
	return base
}

func openRootRegular(root *os.Root, name string) (*os.File, fs.FileInfo, error) {
	info, err := root.Lstat(name)
	if err != nil {
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, nil, fmt.Errorf("%s is not a regular file", name)
	}
	f, err := openVerifiedRegular(root, name, info)
	if err != nil {
		return nil, nil, err
	}
	return f, info, nil
}

func readBoundedRootRegular(root *os.Root, name string, limit int64) ([]byte, bool, bool, error) {
	f, _, err := openRootRegular(root, name)
	if err != nil {
		return nil, false, false, err
	}
	defer f.Close()
	return readBoundedScanned(f, limit)
}

func readBoundedScanned(f *os.File, limit int64) ([]byte, bool, bool, error) {
	return readBoundedScannedWithLimit(f, limit, MaxLogScanBytes)
}

func readBoundedScannedWithLimit(f *os.File, limit, maxScan int64) ([]byte, bool, bool, error) {
	info, err := f.Stat()
	if err != nil {
		return nil, false, false, err
	}
	size := info.Size()
	if size <= limit {
		b, err := io.ReadAll(io.LimitReader(f, limit+1))
		if err != nil {
			return nil, false, false, err
		}
		if int64(len(b)) <= limit {
			if rules := secretscan.Found(string(b)); len(rules) > 0 {
				return []byte(withheldRules(rules)), false, true, nil
			}
			return b, false, false, nil
		}
	}
	if maxScan > 0 && size > maxScan {
		return []byte(fmt.Sprintf("[log withheld: exceeds %d-byte secret-scan limit]", maxScan)), true, true, nil
	}
	rules, total, err := scanStreamSecrets(f, maxScan)
	if errors.Is(err, errLogScanBudget) {
		return []byte(fmt.Sprintf("[log withheld: exceeds %d-byte secret-scan limit]", maxScan)), true, true, nil
	}
	if err != nil {
		return nil, false, false, err
	}
	if len(rules) > 0 {
		return []byte(withheldRules(rules)), true, true, nil
	}
	half := limit / 2
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, false, false, err
	}
	head, err := io.ReadAll(io.LimitReader(f, half))
	if err != nil {
		return nil, false, false, err
	}
	if _, err := f.Seek(max(total-half, 0), io.SeekStart); err != nil {
		return nil, false, false, err
	}
	tail, err := io.ReadAll(io.LimitReader(f, half))
	if err != nil {
		return nil, false, false, err
	}
	omitted := max(total-int64(len(head))-int64(len(tail)), 0)
	notice := fmt.Sprintf("\n... [log truncated: omitted %d middle bytes of %d-byte log; kept first %d and last %d bytes] ...\n",
		omitted, total, len(head), len(tail))
	out := make([]byte, 0, len(head)+len(notice)+len(tail))
	out = append(out, head...)
	out = append(out, notice...)
	out = append(out, tail...)
	if rules := secretscan.Found(string(out)); len(rules) > 0 {
		return []byte(withheldRules(rules)), true, true, nil
	}
	return out, true, false, nil
}

func scanStreamSecrets(f *os.File, maxScan int64) ([]string, int64, error) {
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, 0, err
	}
	buf := make([]byte, logScanOverlap+logScanChunk)
	var carry int
	var total int64
	seen := map[string]bool{}
	for {
		n, rerr := f.Read(buf[carry:])
		if n > 0 {
			total += int64(n)
			if maxScan > 0 && total > maxScan {
				return nil, total, errLogScanBudget
			}
			window := buf[:carry+n]
			for _, rule := range secretscan.Found(string(window)) {
				seen[rule] = true
			}
			if len(window) > logScanOverlap {
				copy(buf[:logScanOverlap], window[len(window)-logScanOverlap:])
				carry = logScanOverlap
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

func readRootRegular(root *os.Root, name string, limit int64, tail bool) ([]byte, bool, error) {
	f, info, err := openRootRegular(root, name)
	if err != nil {
		return nil, false, err
	}
	defer f.Close()
	size := info.Size()
	if got, serr := f.Stat(); serr == nil {
		size = got.Size()
	}
	cut := size > limit
	if cut && !tail {
		return nil, true, nil
	}
	if cut && tail {
		if _, err := f.Seek(size-limit, io.SeekStart); err != nil {
			return nil, false, err
		}
	}
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, false, err
	}
	if int64(len(b)) > limit {
		return b[:limit], true, nil
	}
	return b, cut, nil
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
		return nil, errors.New(name + " changed while it was read")
	}
	return f, nil
}

func slashBase(s string) string {
	if i := strings.LastIndexByte(s, '/'); i >= 0 {
		return s[i+1:]
	}
	return s
}

func trimToLineStart(b []byte) []byte {
	if i := bytes.IndexByte(b, '\n'); i >= 0 {
		return b[i+1:]
	}
	return b
}
