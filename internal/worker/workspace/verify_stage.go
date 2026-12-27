package workspace

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"syscall"
	"unicode/utf8"

	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/secretscan"
	"github.com/jkjamies/agy-sdlc/internal/platform/uiverify"
)

const (
	maxStagedVerifyScreenshots = 6
	maxStagedVerifyShotBytes   = 10 << 20 // 10 MiB
)

// MakeVerifyDir creates a task-scoped directory under /tmp (falling back to the
// OS temp directory) with resolved symlinks and 0700 permissions for staging
// read-only UI verification failure screenshots for coding fix turns.
func MakeVerifyDir() (string, error) {
	return makeScopedDir("agy-verify-*")
}

// StageVerifyScreenshots copies verified failure screenshots from verifyOutDir
// into stageDir as 0400 read-only files (up to maxStagedVerifyScreenshots) so a
// coding fix turn can inspect them via read_file without write access to out/.
func StageVerifyScreenshots(verifyOutDir, stageDir string, res uiverify.Result) []string {
	if verifyOutDir == "" || stageDir == "" {
		return nil
	}
	root, err := os.OpenRoot(verifyOutDir)
	if err != nil {
		return nil
	}
	defer root.Close()

	// Prefer screenshots explicitly attached to failing/unverifiable criteria,
	// falling back to after.png / any collected screenshots.
	var candidates []string
	seen := map[string]bool{}
	add := func(rel string) {
		if !uiverify.ValidArtifactRelPath(rel) || seen[rel] {
			return
		}
		seen[rel] = true
		candidates = append(candidates, rel)
	}
	for _, c := range res.Criteria {
		if c.Status == uiverify.StatusFailed || c.Status == uiverify.StatusUnverifiable {
			for _, f := range c.EvidenceFiles {
				add(f)
			}
		}
	}
	for _, s := range res.Artifacts.Screenshots {
		if s.Path == "after.png" {
			add(s.Path)
		}
	}
	for _, s := range res.Artifacts.Screenshots {
		add(s.Path)
	}

	var staged []string
	for i, rel := range candidates {
		if len(staged) >= maxStagedVerifyScreenshots {
			break
		}
		data, cut, err := readRootRegular(root, rel, maxStagedVerifyShotBytes, false)
		if err != nil || cut || len(data) == 0 {
			continue
		}
		ext := filepath.Ext(rel)
		if !slices.Contains([]string{".png", ".jpg", ".jpeg"}, ext) {
			continue
		}
		dstName := fmt.Sprintf("fail-%02d-%s", i+1, filepath.Base(rel))
		dstPath := filepath.Join(stageDir, dstName)
		_ = os.Remove(dstPath)
		if err := os.WriteFile(dstPath, data, 0o400); err != nil {
			continue
		}
		staged = append(staged, dstPath)
	}
	return staged
}

// StageReproScreenshots copies clean relative repro screenshots from
// reproOutDir into stageDir as 0400 read-only files (up to
// uiverify.MaxReproScreenshots) so a coding turn can inspect them via read_file
// without write access to out/.
func StageReproScreenshots(reproOutDir, stageDir string, relPaths []string) []string {
	if reproOutDir == "" || stageDir == "" || len(relPaths) == 0 {
		return nil
	}
	root, err := os.OpenRoot(reproOutDir)
	if err != nil {
		return nil
	}
	defer root.Close()

	seen := map[string]bool{}
	var staged []string
	for i, rel := range relPaths {
		if len(staged) >= uiverify.MaxReproScreenshots {
			break
		}
		if !uiverify.ValidArtifactRelPath(rel) || seen[rel] {
			continue
		}
		seen[rel] = true
		ext := filepath.Ext(rel)
		if !slices.Contains([]string{".png", ".jpg", ".jpeg"}, ext) {
			continue
		}
		data, cut, err := readRootRegular(root, rel, maxStagedVerifyShotBytes, false)
		if err != nil || cut || len(data) == 0 {
			continue
		}
		dstName := fmt.Sprintf("repro-%02d-%s", i+1, filepath.Base(rel))
		dstPath := filepath.Join(stageDir, dstName)
		_ = os.Remove(dstPath)
		if err := os.WriteFile(dstPath, data, 0o400); err != nil {
			continue
		}
		staged = append(staged, dstPath)
	}
	return staged
}

// ArchiveReproDir copies regular bug-reproduction artifacts from srcReproDir
// into dstReproDir via os.OpenRoot.
func ArchiveReproDir(srcReproDir, dstReproDir string) {
	ArchiveVerifyDir(srcReproDir, dstReproDir)
}

// ArchiveVerifyDir copies regular verification artifacts from srcVerifyDir into
// dstVerifyDir via os.OpenRoot so attempt archives preserve verification media.
func ArchiveVerifyDir(srcVerifyDir, dstVerifyDir string) {
	root, err := os.OpenRoot(srcVerifyDir)
	if err != nil {
		return
	}
	defer root.Close()
	entries, err := os.ReadDir(srcVerifyDir)
	if err != nil || len(entries) == 0 {
		return
	}
	if err := os.MkdirAll(dstVerifyDir, layout.DirMode); err != nil {
		return
	}
	for _, e := range entries {
		if e.IsDir() || e.Type()&os.ModeSymlink != 0 || !e.Type().IsRegular() {
			continue
		}
		name := e.Name()
		if !uiverify.ValidArtifactRelPath(name) {
			continue
		}
		data, cut, err := readRootRegular(root, name, uiverify.DefaultMaxVideoBytes, false)
		if err != nil || cut {
			continue
		}
		_ = os.WriteFile(filepath.Join(dstVerifyDir, name), data, layout.FileMode)
	}
}

const (
	maxVerifyDiagReadBytes = 256 << 10
	maxVerifyDiagOutBytes  = 3 << 10
	maxStartLogReadBytes   = 32 << 10
	maxStartLogOutBytes    = 2 << 10
)

type verifyBrowserDiag struct {
	TargetURL           string           `json:"target_url"`
	ConsoleErrors       []string         `json:"console_errors"`
	PageErrors          []string         `json:"page_errors"`
	FailedRequests      []verifyNetEntry `json:"failed_requests"`
	BlockedRequests     []verifyNetEntry `json:"blocked_requests"`
	AuthErrors          []verifyNetEntry `json:"auth_errors"`
	NotFoundNavigations []verifyNetEntry `json:"not_found_navigations"`
}

type verifyNetEntry struct {
	URL     string `json:"url"`
	Method  string `json:"method"`
	Status  int    `json:"status"`
	Failure string `json:"failure"`
}

// ReadVerifyDiagnostics reads bounded, credential-scrubbed summaries of
// logs/browser-diagnostics.json and logs/start-*.log from verifyOutDir via
// os.OpenRoot so coding fix rounds can diagnose runtime and server failures.
func ReadVerifyDiagnostics(verifyOutDir string) string {
	if strings.TrimSpace(verifyOutDir) == "" {
		return ""
	}
	root, err := os.OpenRoot(verifyOutDir)
	if err != nil {
		return ""
	}
	defer root.Close()

	var sections []string
	if browserSummary := readBrowserDiagSummary(root); browserSummary != "" {
		sections = append(sections, browserSummary)
	}
	if serverSummary := readStartLogsSummary(root); serverSummary != "" {
		sections = append(sections, serverSummary)
	}
	return strings.Join(sections, "\n\n")
}

func readBrowserDiagSummary(root *os.Root) string {
	data, cut, err := readRootRegular(root, "logs/browser-diagnostics.json", maxVerifyDiagReadBytes, false)
	if err != nil || cut || len(data) == 0 {
		return ""
	}
	var diag verifyBrowserDiag
	if err := json.Unmarshal(data, &diag); err != nil {
		return ""
	}
	var lines []string
	for _, e := range diag.PageErrors {
		if s := scrubDiagLine(e); s != "" {
			lines = append(lines, "page_error: "+s)
		}
	}
	for _, n := range diag.AuthErrors {
		if line := formatNetDiagLine("auth", n); line != "" {
			lines = append(lines, line)
		}
	}
	for _, n := range diag.NotFoundNavigations {
		if line := formatNetDiagLine("nav_404", n); line != "" {
			lines = append(lines, line)
		}
	}
	for _, n := range diag.BlockedRequests {
		if line := formatNetDiagLine("blocked", n); line != "" {
			lines = append(lines, line)
		}
	}
	for _, n := range diag.FailedRequests {
		if line := formatNetDiagLine("network", n); line != "" {
			lines = append(lines, line)
		}
	}
	for _, e := range diag.ConsoleErrors {
		if s := scrubDiagLine(e); s != "" {
			lines = append(lines, "console: "+s)
		}
	}
	if len(lines) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("Browser diagnostics:\n")
	for _, l := range lines {
		entry := "- " + l + "\n"
		if b.Len()+len(entry) > maxVerifyDiagOutBytes {
			b.WriteString("- ...(truncated)\n")
			break
		}
		b.WriteString(entry)
	}
	out := strings.TrimSpace(b.String())
	if rules := secretscan.Found(out); len(rules) > 0 {
		return "Browser diagnostics: [REDACTED: " + strings.Join(rules, ",") + "]"
	}
	return out
}

func formatNetDiagLine(kind string, n verifyNetEntry) string {
	urlStr := scrubDiagLine(n.URL)
	method := scrubDiagLine(n.Method)
	failStr := scrubDiagLine(n.Failure)
	if urlStr == "" && failStr == "" && n.Status == 0 {
		return ""
	}
	var parts []string
	if n.Status > 0 {
		parts = append(parts, fmt.Sprintf("%d", n.Status))
	}
	if method != "" {
		parts = append(parts, method)
	}
	if urlStr != "" {
		parts = append(parts, urlStr)
	}
	if failStr != "" {
		parts = append(parts, "("+failStr+")")
	}
	return kind + ": " + strings.Join(parts, " ")
}

func openRootDir(root *os.Root, name string) (*os.File, error) {
	info, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("%s is not a directory", name)
	}
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	got, err := f.Stat()
	if err != nil || !got.IsDir() || !os.SameFile(info, got) {
		_ = f.Close()
		return nil, fmt.Errorf("%s changed while it was opened", name)
	}
	return f, nil
}

func readStartLogsSummary(root *os.Root) string {
	logsDir, err := openRootDir(root, layout.LogsDir)
	if err != nil {
		return ""
	}
	entries, err := logsDir.ReadDir(-1)
	_ = logsDir.Close()
	if err != nil || len(entries) == 0 {
		return ""
	}
	var names []string
	for _, e := range entries {
		name := e.Name()
		if !e.Type().IsRegular() || !strings.HasPrefix(name, "start-") || !strings.HasSuffix(name, ".log") {
			continue
		}
		names = append(names, name)
	}
	sort.Strings(names)
	var b strings.Builder
	for _, name := range names {
		data, truncated, rerr := readRootRegular(root, layout.LogsDir+"/"+name, maxStartLogReadBytes, true)
		if rerr != nil || len(data) == 0 {
			continue
		}
		text := strings.TrimSpace(string(data))
		if isPlaceholderStartLog(text) {
			continue
		}
		if truncated {
			text = "[withheld: server log exceeded secret-scan tail limit]"
		} else if rules := secretscan.Found(text); len(rules) > 0 {
			text = "[REDACTED: " + strings.Join(rules, ",") + "]"
		}
		header := fmt.Sprintf("Server log (%s):\n", name)
		remaining := maxStartLogOutBytes - b.Len() - len(header) - 1
		if remaining <= 64 {
			break
		}
		if len(text) > remaining {
			text = trailingLogTail(text, remaining)
		}
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(header)
		b.WriteString(text)
	}
	return strings.TrimSpace(b.String())
}

func isPlaceholderStartLog(text string) bool {
	if text == "" {
		return true
	}
	lines := strings.Split(text, "\n")
	for _, raw := range lines {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "$ ") || line == "--- stdout ---" || line == "--- stderr ---" {
			continue
		}
		if line != "started in background" {
			return false
		}
	}
	return true
}

func scrubDiagLine(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if rules := secretscan.Found(s); len(rules) > 0 {
		return "[REDACTED: " + strings.Join(rules, ",") + "]"
	}
	s = strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(s, "\r", " "), "\n", " "))
	if len(s) > 300 {
		end := 300
		for end > 0 && !utf8.RuneStart(s[end]) {
			end--
		}
		s = s[:end]
	}
	return s
}
