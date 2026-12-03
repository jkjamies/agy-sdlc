package adk

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"

	"github.com/jkjamies/agy-sdlc/internal/platform/agentrt"
	"github.com/jkjamies/agy-sdlc/internal/platform/proc"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/secretscan"
	"google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/tool"
	"google.golang.org/adk/v2/tool/functiontool"
)

const (
	maxReadFileBytes    = 4 << 20
	maxReadReturnBytes  = 64 * 1024
	defaultReadLines    = 400
	maxReadLines        = 800
	defaultListEntries  = 200
	maxListEntries      = 500
	defaultGrepResults  = 100
	maxGrepResults      = 200
	maxGrepFileBytes    = 2 << 20
	maxGrepFiles        = 10_000
	maxGrepLineBytes    = 500
	maxWriteFileBytes   = 4 << 20
	maxCheckOutputBytes = 64 * 1024
	defaultCheckTimeout = 5 * time.Minute
)

// ToolOptions configures the checkout root, staged read-only mounts, and
// optional exact-argv check allowlist for ADK repository tools.
type ToolOptions struct {
	Checkout     string
	StateRoot    string
	WorkRoot     string
	ReadOnlyDirs []string
	Checks       []repoconfig.Check
	Env          []string
	CheckSandbox func(argv []string) ([]string, error)
	CheckTimeout time.Duration
}

// SubmitFunc records a validated coding report submitted through submit_report.
type SubmitFunc func(rep agentrt.Report, raw json.RawMessage) error

type roMount struct {
	aliases []string
	realDir string
	root    *os.Root
}

type jail struct {
	checkout        string
	checkoutAliases []string
	realCheckout    string
	root            *os.Root
	roMounts        []roMount
	allowedChecks   []repoconfig.Check
	env             []string
	checkSandbox    func(argv []string) ([]string, error)
	checkTimeout    time.Duration
}

func newJail(opts ToolOptions) (*jail, error) {
	if strings.TrimSpace(opts.Checkout) == "" {
		return nil, errors.New("checkout directory is required")
	}
	absCheckout, err := filepath.Abs(opts.Checkout)
	if err != nil {
		return nil, fmt.Errorf("resolve checkout: %w", err)
	}
	realCheckout := absCheckout
	if resolved, rerr := filepath.EvalSymlinks(absCheckout); rerr == nil {
		realCheckout = resolved
	}
	root, err := os.OpenRoot(absCheckout)
	if err != nil {
		return nil, fmt.Errorf("open checkout root: %w", err)
	}
	j := &jail{
		checkout:        absCheckout,
		checkoutAliases: pathAliases(absCheckout),
		realCheckout:    realCheckout,
		root:            root,
		env:             slices.Clone(opts.Env),
		checkSandbox:    opts.CheckSandbox,
		checkTimeout:    opts.CheckTimeout,
	}
	if j.checkTimeout <= 0 {
		j.checkTimeout = defaultCheckTimeout
	}
	for _, ch := range opts.Checks {
		if ch.AgentMayRun && len(ch.Command) > 0 {
			j.allowedChecks = append(j.allowedChecks, ch)
		}
	}
	var forbidden []string
	if s := strings.TrimSpace(opts.StateRoot); s != "" {
		forbidden = append(forbidden, pathAliases(filepath.Clean(s))...)
	}
	if w := strings.TrimSpace(opts.WorkRoot); w != "" {
		forbidden = append(forbidden, pathAliases(filepath.Clean(w))...)
	}
	for _, rawDir := range opts.ReadOnlyDirs {
		m, merr := openReadOnlyMount(rawDir, forbidden)
		if merr != nil {
			_ = j.close()
			return nil, merr
		}
		j.roMounts = append(j.roMounts, m)
	}
	return j, nil
}

func (j *jail) close() error {
	var errs []error
	if j.root != nil {
		errs = append(errs, j.root.Close())
	}
	for _, m := range j.roMounts {
		if m.root != nil {
			errs = append(errs, m.root.Close())
		}
	}
	return errors.Join(errs...)
}

func openReadOnlyMount(rawDir string, forbidden []string) (roMount, error) {
	cleaned := filepath.Clean(rawDir)
	if rawDir == "" || !filepath.IsAbs(cleaned) || cleaned == "/" || strings.ContainsAny(cleaned, "\r\n\x00") {
		return roMount{}, fmt.Errorf("invalid read-only dir %q", rawDir)
	}
	aliases := pathAliases(cleaned)
	for _, a := range aliases {
		if a == "/" || overlapsAny(a, forbidden) {
			return roMount{}, fmt.Errorf("read-only dir %q overlaps forbidden root", rawDir)
		}
	}
	realDir := cleaned
	if resolved, err := filepath.EvalSymlinks(cleaned); err == nil {
		realDir = resolved
	}
	root, err := os.OpenRoot(cleaned)
	if err != nil {
		return roMount{}, fmt.Errorf("open read-only dir %q: %w", rawDir, err)
	}
	return roMount{aliases: aliases, realDir: realDir, root: root}, nil
}

func pathAliases(dir string) []string {
	cleaned := filepath.Clean(dir)
	out := []string{cleaned}
	if resolved, err := filepath.EvalSymlinks(cleaned); err == nil && resolved != cleaned {
		out = append(out, resolved)
	}
	for _, p := range out {
		if alias := tmpAlias(p); alias != "" && !slices.Contains(out, alias) {
			out = append(out, alias)
		}
	}
	return out
}

func tmpAlias(dir string) string {
	switch {
	case dir == "/tmp" || strings.HasPrefix(dir, "/tmp/"):
		return "/private" + dir
	case dir == "/private/tmp" || strings.HasPrefix(dir, "/private/tmp/"):
		return strings.TrimPrefix(dir, "/private")
	default:
		return ""
	}
}

func overlapsAny(dir string, targets []string) bool {
	for _, target := range targets {
		if hasPathPrefix(dir, target) || hasPathPrefix(target, dir) {
			return true
		}
	}
	return false
}

func hasPathPrefix(p, prefix string) bool {
	return p == prefix || strings.HasPrefix(p, prefix+string(filepath.Separator))
}

func isGitSegment(seg string) bool {
	return strings.TrimRight(strings.ToLower(seg), ". ") == ".git"
}

// cleanRelPath validates a repo-relative path inside an os.Root, rejecting
// traversal, absolute paths, backslashes, control characters, and any
// case-insensitive .git segment.
func cleanRelPath(raw string, allowDot bool) (string, error) {
	for _, r := range raw {
		if unicode.IsControl(r) {
			return "", errors.New("path contains control characters")
		}
	}
	s := strings.TrimSpace(raw)
	if allowDot && (s == "" || s == ".") {
		return ".", nil
	}
	if s == "" {
		return "", errors.New("path is required")
	}
	if strings.Contains(s, "\\") || strings.HasPrefix(s, "/") || strings.HasPrefix(s, "~") {
		return "", fmt.Errorf("path %q must be relative to the checkout", raw)
	}
	s = strings.TrimSuffix(s, "/")
	if s == "" {
		return "", fmt.Errorf("path %q must be relative to the checkout", raw)
	}
	segs := strings.Split(s, "/")
	built := make([]string, 0, len(segs))
	for _, seg := range segs {
		switch seg {
		case "", "..":
			return "", fmt.Errorf("path %q contains disallowed segment", raw)
		case ".":
			continue
		}
		if isGitSegment(seg) {
			return "", fmt.Errorf("path %q targets disallowed .git directory", raw)
		}
		built = append(built, seg)
	}
	if len(built) == 0 {
		if allowDot {
			return ".", nil
		}
		return "", errors.New("path must name a file or subdirectory inside the checkout")
	}
	return strings.Join(built, "/"), nil
}

func (j *jail) resolveCheckoutRel(raw string, allowDot bool) (string, error) {
	s := strings.TrimSpace(raw)
	if filepath.IsAbs(s) {
		cleaned := filepath.Clean(s)
		for _, alias := range j.checkoutAliases {
			if cleaned == alias {
				if allowDot {
					return ".", nil
				}
				return "", errors.New("path must name a file or subdirectory inside the checkout")
			}
			prefix := alias + string(filepath.Separator)
			if rest, ok := strings.CutPrefix(cleaned, prefix); ok {
				return cleanRelPath(filepath.ToSlash(rest), allowDot)
			}
		}
		return "", fmt.Errorf("path %q is outside the checkout", raw)
	}
	return cleanRelPath(s, allowDot)
}

func (j *jail) resolveReadTarget(raw string) (*os.Root, string, string, error) {
	s := strings.TrimSpace(raw)
	if !filepath.IsAbs(s) {
		rel, err := cleanRelPath(s, false)
		if err != nil {
			return nil, "", "", err
		}
		return j.root, j.realCheckout, rel, nil
	}
	if strings.Contains(s, "\\") || strings.ContainsAny(s, "\r\n\x00") {
		return nil, "", "", errors.New("path contains invalid characters")
	}
	// Reject explicit ".." before filepath.Clean could collapse it into a root.
	for _, seg := range strings.Split(filepath.ToSlash(s), "/") {
		if seg == ".." {
			return nil, "", "", fmt.Errorf("path %q contains disallowed segment", raw)
		}
		if isGitSegment(seg) {
			return nil, "", "", fmt.Errorf("path %q targets disallowed .git directory", raw)
		}
	}
	cleaned := filepath.Clean(s)
	for _, alias := range j.checkoutAliases {
		if rest, ok := strings.CutPrefix(cleaned, alias+string(filepath.Separator)); ok {
			rel, err := cleanRelPath(filepath.ToSlash(rest), false)
			if err != nil {
				return nil, "", "", err
			}
			return j.root, j.realCheckout, rel, nil
		}
	}
	for _, m := range j.roMounts {
		for _, alias := range m.aliases {
			if rest, ok := strings.CutPrefix(cleaned, alias+string(filepath.Separator)); ok {
				rel, err := cleanRelPath(filepath.ToSlash(rest), false)
				if err != nil {
					return nil, "", "", err
				}
				return m.root, m.realDir, rel, nil
			}
		}
	}
	return nil, "", "", fmt.Errorf("path %q is outside the checkout and staged read-only directories", raw)
}

func rejectSymlinkTargetOrGit(root *os.Root, realBase, rel string, allowBenignSymlink bool) error {
	parts := strings.Split(rel, "/")
	cur := ""
	hasSymlink := false
	for i, part := range parts {
		if cur == "" {
			cur = part
		} else {
			cur = cur + "/" + part
		}
		info, err := root.Lstat(cur)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) && i == len(parts)-1 {
				return nil
			}
			return err
		}
		if info.Mode()&fs.ModeSymlink != 0 {
			if !allowBenignSymlink {
				return fmt.Errorf("symlink traversal is not permitted for %q", rel)
			}
			hasSymlink = true
		}
	}
	if !hasSymlink {
		return nil
	}
	resolved, err := filepath.EvalSymlinks(filepath.Join(realBase, filepath.FromSlash(rel)))
	if err != nil {
		return fmt.Errorf("resolve symlink %q: %w", rel, err)
	}
	if !hasPathPrefix(resolved, realBase) || resolved == realBase {
		return fmt.Errorf("symlink %q escapes allowed root", rel)
	}
	relResolved, err := filepath.Rel(realBase, resolved)
	if err != nil {
		return fmt.Errorf("symlink %q escapes allowed root", rel)
	}
	if _, err := cleanRelPath(filepath.ToSlash(relResolved), false); err != nil {
		return fmt.Errorf("symlink %q resolves to disallowed target: %w", rel, err)
	}
	return nil
}

func rejectSymlinkParents(root *os.Root, rel string) error {
	parts := strings.Split(rel, "/")
	cur := ""
	for _, part := range parts[:len(parts)-1] {
		if cur == "" {
			cur = part
		} else {
			cur = cur + "/" + part
		}
		info, err := root.Lstat(cur)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		if info.Mode()&fs.ModeSymlink != 0 {
			return fmt.Errorf("parent directory %q is a symlink", cur)
		}
		if !info.IsDir() {
			return fmt.Errorf("parent path %q is not a directory", cur)
		}
	}
	return nil
}

func ensureParentDirs(root *os.Root, rel string) error {
	parts := strings.Split(rel, "/")
	cur := ""
	for _, part := range parts[:len(parts)-1] {
		if cur == "" {
			cur = part
		} else {
			cur = cur + "/" + part
		}
		info, err := root.Lstat(cur)
		if err == nil {
			if info.Mode()&fs.ModeSymlink != 0 {
				return fmt.Errorf("parent directory %q is a symlink", cur)
			}
			if !info.IsDir() {
				return fmt.Errorf("parent path %q is not a directory", cur)
			}
			continue
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		if err := root.Mkdir(cur, 0o755); err != nil {
			return err
		}
	}
	return nil
}

func openRegularReadOnly(root *os.Root, realBase, rel string) (*os.File, fs.FileInfo, error) {
	if err := rejectSymlinkTargetOrGit(root, realBase, rel, true); err != nil {
		return nil, nil, err
	}
	f, err := root.OpenFile(rel, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, err
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		_ = f.Close()
		return nil, nil, fmt.Errorf("%q is not a regular file", rel)
	}
	return f, info, nil
}

// ReadOnlyTools builds the os.Root-confined read-only repository tools
// (read_file, list_dir, grep_search) and returns a cleanup function closing
// all open os.Root handles.
func ReadOnlyTools(opts ToolOptions) ([]tool.Tool, func() error, error) {
	j, err := newJail(opts)
	if err != nil {
		return nil, nil, err
	}
	tools, err := j.readOnlyTools()
	if err != nil {
		_ = j.close()
		return nil, nil, err
	}
	return tools, j.close, nil
}

// CodingTools builds the full coding-worker toolset: read_file, list_dir,
// grep_search, edit_file, write_file, move_file, delete_file, optional
// exact-argv run_check (registered only when agent_may_run checks exist), and
// submit_report.
func CodingTools(opts ToolOptions, submit SubmitFunc, resolveSchema bool) ([]tool.Tool, func() error, error) {
	j, err := newJail(opts)
	if err != nil {
		return nil, nil, err
	}
	tools, err := j.codingTools(submit, resolveSchema)
	if err != nil {
		_ = j.close()
		return nil, nil, err
	}
	return tools, j.close, nil
}

func (j *jail) readOnlyTools() ([]tool.Tool, error) {
	readTool, err := functiontool.New(functiontool.Config{
		Name:        "read_file",
		Description: "Read a line range from a regular text file inside the checkout or an allowed staged read-only directory.",
	}, func(_ agent.Context, args readFileArgs) (readFileResult, error) {
		res, rerr := j.readFile(args)
		if rerr != nil {
			return readFileResult{Error: rerr.Error()}, nil
		}
		return res, nil
	})
	if err != nil {
		return nil, err
	}
	listTool, err := functiontool.New(functiontool.Config{
		Name:        "list_dir",
		Description: "List files and subdirectories inside a directory in the checkout (skipping .git).",
	}, func(_ agent.Context, args listDirArgs) (listDirResult, error) {
		res, lerr := j.listDir(args)
		if lerr != nil {
			return listDirResult{Error: lerr.Error()}, nil
		}
		return res, nil
	})
	if err != nil {
		return nil, err
	}
	grepTool, err := functiontool.New(functiontool.Config{
		Name:        "grep_search",
		Description: "Search text files inside the checkout for a literal substring or RE2 regular expression (skipping .git and binary files).",
	}, func(_ agent.Context, args grepSearchArgs) (grepSearchResult, error) {
		res, gerr := j.grepSearch(args)
		if gerr != nil {
			return grepSearchResult{Error: gerr.Error()}, nil
		}
		return res, nil
	})
	if err != nil {
		return nil, err
	}
	return []tool.Tool{readTool, listTool, grepTool}, nil
}

func (j *jail) codingTools(submit SubmitFunc, resolveSchema bool) ([]tool.Tool, error) {
	tools, err := j.readOnlyTools()
	if err != nil {
		return nil, err
	}
	editTool, err := functiontool.New(functiontool.Config{
		Name:        "edit_file",
		Description: "Replace exact text inside a regular file in the checkout.",
	}, func(_ agent.Context, args editFileArgs) (editFileResult, error) {
		res, eerr := j.editFile(args)
		if eerr != nil {
			return editFileResult{Error: eerr.Error()}, nil
		}
		return res, nil
	})
	if err != nil {
		return nil, err
	}
	writeTool, err := functiontool.New(functiontool.Config{
		Name:        "write_file",
		Description: "Create or overwrite a regular file inside the checkout, creating missing parent directories.",
	}, func(_ agent.Context, args writeFileArgs) (writeFileResult, error) {
		res, werr := j.writeFile(args)
		if werr != nil {
			return writeFileResult{Error: werr.Error()}, nil
		}
		return res, nil
	})
	if err != nil {
		return nil, err
	}
	moveTool, err := functiontool.New(functiontool.Config{
		Name:        "move_file",
		Description: "Rename or move a file or directory within the checkout.",
	}, func(_ agent.Context, args moveFileArgs) (moveFileResult, error) {
		res, merr := j.moveFile(args)
		if merr != nil {
			return moveFileResult{Error: merr.Error()}, nil
		}
		return res, nil
	})
	if err != nil {
		return nil, err
	}
	deleteTool, err := functiontool.New(functiontool.Config{
		Name:        "delete_file",
		Description: "Remove a file or directory inside the checkout.",
	}, func(_ agent.Context, args deleteFileArgs) (deleteFileResult, error) {
		res, derr := j.deleteFile(args)
		if derr != nil {
			return deleteFileResult{Error: derr.Error()}, nil
		}
		return res, nil
	})
	if err != nil {
		return nil, err
	}
	tools = append(tools, editTool, writeTool, moveTool, deleteTool)
	if len(j.allowedChecks) > 0 {
		checkTool, cerr := functiontool.New(functiontool.Config{
			Name:        "run_check",
			Description: "Execute an exact allowlisted repository check command (argv list, no shell).",
		}, func(ctx agent.Context, args runCheckArgs) (runCheckResult, error) {
			res, rerr := j.runCheck(ctx, args)
			if rerr != nil {
				return runCheckResult{Error: rerr.Error()}, nil
			}
			return res, nil
		})
		if cerr != nil {
			return nil, cerr
		}
		tools = append(tools, checkTool)
	}
	if submit != nil {
		submitTool, serr := newSubmitReportTool(submit, resolveSchema)
		if serr != nil {
			return nil, serr
		}
		tools = append(tools, submitTool)
	}
	return tools, nil
}

type readFileArgs struct {
	Path      string `json:"path" jsonschema:"Repo-relative file path inside the checkout, or an absolute path inside a staged read-only directory"`
	StartLine int    `json:"start_line,omitempty" jsonschema:"1-based first line to read (default 1)"`
	EndLine   int    `json:"end_line,omitempty" jsonschema:"1-based last line to read inclusive (default start_line + 399)"`
}

type readFileResult struct {
	Path       string `json:"path,omitempty"`
	StartLine  int    `json:"start_line,omitempty"`
	EndLine    int    `json:"end_line,omitempty"`
	TotalLines int    `json:"total_lines,omitempty"`
	Truncated  bool   `json:"truncated,omitempty"`
	Content    string `json:"content,omitempty"`
	Error      string `json:"error,omitempty"`
}

func (j *jail) readFile(args readFileArgs) (readFileResult, error) {
	root, realBase, rel, err := j.resolveReadTarget(args.Path)
	if err != nil {
		return readFileResult{}, err
	}
	f, _, err := openRegularReadOnly(root, realBase, rel)
	if err != nil {
		return readFileResult{}, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxReadFileBytes+1))
	if err != nil {
		return readFileResult{}, fmt.Errorf("read %s: %w", args.Path, err)
	}
	fileClipped := len(raw) > maxReadFileBytes
	if fileClipped {
		raw = raw[:maxReadFileBytes]
	}
	if isBinary(raw) {
		return readFileResult{}, fmt.Errorf("%s appears to be a binary file", args.Path)
	}
	lines := splitLines(string(raw))
	total := len(lines)
	start := args.StartLine
	if start <= 0 {
		start = 1
	}
	end := args.EndLine
	if end <= 0 {
		end = start + defaultReadLines - 1
	}
	if end < start {
		return readFileResult{}, fmt.Errorf("end_line %d must be >= start_line %d", end, start)
	}
	if end-start+1 > maxReadLines {
		end = start + maxReadLines - 1
	}
	if total == 0 {
		return readFileResult{Path: args.Path, StartLine: 1, EndLine: 0, TotalLines: 0, Truncated: fileClipped}, nil
	}
	if start > total {
		return readFileResult{Path: args.Path, StartLine: start, EndLine: total, TotalLines: total, Truncated: fileClipped}, nil
	}
	truncated := fileClipped
	if end > total {
		end = total
	} else if end < total {
		truncated = true
	}
	var b strings.Builder
	actualEnd := start - 1
	for i := start; i <= end; i++ {
		line := fmt.Sprintf("%d: %s\n", i, lines[i-1])
		if b.Len() > 0 && b.Len()+len(line) > maxReadReturnBytes {
			truncated = true
			break
		}
		if len(line) > maxReadReturnBytes {
			line = line[:maxReadReturnBytes] + "\n"
			truncated = true
		}
		b.WriteString(line)
		actualEnd = i
	}
	return readFileResult{
		Path:       args.Path,
		StartLine:  start,
		EndLine:    actualEnd,
		TotalLines: total,
		Truncated:  truncated,
		Content:    b.String(),
	}, nil
}

type listDirArgs struct {
	Path       string `json:"path,omitempty" jsonschema:"Repo-relative directory path (empty or '.' for checkout root)"`
	MaxEntries int    `json:"max_entries,omitempty" jsonschema:"Maximum entries to return (default 200, max 500)"`
}

type dirEntry struct {
	Name  string `json:"name"`
	IsDir bool   `json:"is_dir"`
	Size  int64  `json:"size,omitempty"`
}

type listDirResult struct {
	Path      string     `json:"path,omitempty"`
	Entries   []dirEntry `json:"entries,omitempty"`
	Truncated bool       `json:"truncated,omitempty"`
	Error     string     `json:"error,omitempty"`
}

func (j *jail) listDir(args listDirArgs) (listDirResult, error) {
	rel, err := j.resolveCheckoutRel(args.Path, true)
	if err != nil {
		return listDirResult{}, err
	}
	if rel != "." {
		if err := rejectSymlinkTargetOrGit(j.root, j.realCheckout, rel, false); err != nil {
			return listDirResult{}, err
		}
	}
	f, err := j.root.Open(rel)
	if err != nil {
		return listDirResult{}, err
	}
	defer f.Close()
	rawEntries, err := f.ReadDir(-1)
	if err != nil {
		return listDirResult{}, err
	}
	sort.Slice(rawEntries, func(a, b int) bool { return rawEntries[a].Name() < rawEntries[b].Name() })
	limit := args.MaxEntries
	if limit <= 0 {
		limit = defaultListEntries
	}
	if limit > maxListEntries {
		limit = maxListEntries
	}
	entries := make([]dirEntry, 0, min(len(rawEntries), limit))
	truncated := false
	for _, e := range rawEntries {
		name := e.Name()
		if isGitSegment(name) {
			continue
		}
		if len(entries) >= limit {
			truncated = true
			break
		}
		item := dirEntry{Name: name, IsDir: e.IsDir()}
		if !e.IsDir() {
			if info, ierr := e.Info(); ierr == nil && info.Mode().IsRegular() {
				item.Size = info.Size()
			}
		}
		entries = append(entries, item)
	}
	return listDirResult{Path: rel, Entries: entries, Truncated: truncated}, nil
}

type grepSearchArgs struct {
	Query      string `json:"query" jsonschema:"Search query (literal substring by default, or RE2 regex when regex=true)"`
	Path       string `json:"path,omitempty" jsonschema:"Optional repo-relative file or directory path to restrict the search"`
	Regex      bool   `json:"regex,omitempty" jsonschema:"Treat query as a Go RE2 regular expression"`
	IgnoreCase bool   `json:"ignore_case,omitempty" jsonschema:"Perform case-insensitive matching"`
	MaxResults int    `json:"max_results,omitempty" jsonschema:"Maximum matching lines to return (default 100, max 200)"`
}

type grepMatch struct {
	Path string `json:"path"`
	Line int    `json:"line"`
	Text string `json:"text"`
}

type grepSearchResult struct {
	Matches   []grepMatch `json:"matches,omitempty"`
	Truncated bool        `json:"truncated,omitempty"`
	Error     string      `json:"error,omitempty"`
}

func (j *jail) grepSearch(args grepSearchArgs) (grepSearchResult, error) {
	if args.Query == "" {
		return grepSearchResult{}, errors.New("query is required")
	}
	rel, err := j.resolveCheckoutRel(args.Path, true)
	if err != nil {
		return grepSearchResult{}, err
	}
	var matchFn func(string) bool
	if args.Regex {
		pat := args.Query
		if args.IgnoreCase {
			pat = "(?i)" + pat
		}
		re, rerr := regexp.Compile(pat)
		if rerr != nil {
			return grepSearchResult{}, fmt.Errorf("invalid regex: %w", rerr)
		}
		matchFn = re.MatchString
	} else if args.IgnoreCase {
		needle := strings.ToLower(args.Query)
		matchFn = func(line string) bool { return strings.Contains(strings.ToLower(line), needle) }
	} else {
		needle := args.Query
		matchFn = func(line string) bool { return strings.Contains(line, needle) }
	}
	limit := args.MaxResults
	if limit <= 0 {
		limit = defaultGrepResults
	}
	if limit > maxGrepResults {
		limit = maxGrepResults
	}
	state := &grepState{jail: j, matchFn: matchFn, limit: limit}
	if rel != "." {
		if err := rejectSymlinkTargetOrGit(j.root, j.realCheckout, rel, false); err != nil {
			return grepSearchResult{}, err
		}
		info, serr := j.root.Lstat(rel)
		if serr != nil {
			return grepSearchResult{}, serr
		}
		if info.Mode().IsRegular() {
			state.searchFile(rel)
			return grepSearchResult{Matches: state.matches, Truncated: state.truncated}, nil
		}
		if !info.IsDir() {
			return grepSearchResult{}, fmt.Errorf("%q is neither a regular file nor a directory", rel)
		}
	}
	state.walkDir(rel)
	return grepSearchResult{Matches: state.matches, Truncated: state.truncated}, nil
}

type grepState struct {
	jail      *jail
	matchFn   func(string) bool
	limit     int
	filesSeen int
	matches   []grepMatch
	truncated bool
}

func (g *grepState) walkDir(rel string) {
	if g.truncated {
		return
	}
	f, err := g.jail.root.Open(rel)
	if err != nil {
		return
	}
	entries, err := f.ReadDir(-1)
	_ = f.Close()
	if err != nil {
		return
	}
	sort.Slice(entries, func(a, b int) bool { return entries[a].Name() < entries[b].Name() })
	for _, e := range entries {
		if g.truncated {
			return
		}
		name := e.Name()
		if isGitSegment(name) {
			continue
		}
		child := name
		if rel != "." {
			child = rel + "/" + name
		}
		typ := e.Type()
		if typ&fs.ModeSymlink != 0 {
			continue
		}
		if typ.IsDir() {
			g.walkDir(child)
			continue
		}
		if typ.IsRegular() {
			g.filesSeen++
			if g.filesSeen > maxGrepFiles {
				g.truncated = true
				return
			}
			g.searchFile(child)
		}
	}
}

func (g *grepState) searchFile(rel string) {
	f, err := g.jail.root.OpenFile(rel, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxGrepFileBytes {
		return
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxGrepFileBytes+1))
	if err != nil || len(raw) > maxGrepFileBytes || isBinary(raw) {
		return
	}
	sc := bufio.NewScanner(bytes.NewReader(raw))
	sc.Buffer(make([]byte, 0, 64*1024), maxGrepFileBytes)
	lineNo := 0
	for sc.Scan() {
		lineNo++
		line := sc.Text()
		if !g.matchFn(line) {
			continue
		}
		if len(g.matches) >= g.limit {
			g.truncated = true
			return
		}
		if len(line) > maxGrepLineBytes {
			line = line[:maxGrepLineBytes] + "..."
		}
		g.matches = append(g.matches, grepMatch{Path: rel, Line: lineNo, Text: line})
	}
}

type editFileArgs struct {
	Path       string `json:"path" jsonschema:"Repo-relative file path inside the checkout"`
	OldText    string `json:"old_text" jsonschema:"Exact existing text to replace"`
	NewText    string `json:"new_text" jsonschema:"Replacement text"`
	ReplaceAll bool   `json:"replace_all,omitempty" jsonschema:"Replace all occurrences instead of requiring a unique match"`
}

type editFileResult struct {
	Path         string `json:"path,omitempty"`
	Replacements int    `json:"replacements,omitempty"`
	Error        string `json:"error,omitempty"`
}

func (j *jail) editFile(args editFileArgs) (editFileResult, error) {
	if args.OldText == "" {
		return editFileResult{}, errors.New("old_text must not be empty")
	}
	rel, err := j.resolveCheckoutRel(args.Path, false)
	if err != nil {
		return editFileResult{}, err
	}
	if err := rejectSymlinkTargetOrGit(j.root, j.realCheckout, rel, false); err != nil {
		return editFileResult{}, err
	}
	f, err := j.root.OpenFile(rel, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return editFileResult{}, err
	}
	info, serr := f.Stat()
	if serr != nil {
		_ = f.Close()
		return editFileResult{}, serr
	}
	if !info.Mode().IsRegular() {
		_ = f.Close()
		return editFileResult{}, fmt.Errorf("%q is not a regular file", rel)
	}
	raw, rerr := io.ReadAll(io.LimitReader(f, maxWriteFileBytes+1))
	_ = f.Close()
	if rerr != nil {
		return editFileResult{}, fmt.Errorf("read %s: %w", rel, rerr)
	}
	if len(raw) > maxWriteFileBytes {
		return editFileResult{}, fmt.Errorf("%s exceeds %d bytes", rel, maxWriteFileBytes)
	}
	content := string(raw)
	count := strings.Count(content, args.OldText)
	if count == 0 {
		if strings.Contains(normalizeSpaces(content), normalizeSpaces(args.OldText)) {
			return editFileResult{}, fmt.Errorf("old_text not found verbatim in %s (whitespace or indentation differs; re-read the exact lines)", rel)
		}
		return editFileResult{}, fmt.Errorf("old_text not found in %s", rel)
	}
	if count > 1 && !args.ReplaceAll {
		return editFileResult{}, fmt.Errorf("old_text matched %d times in %s; include more surrounding context or set replace_all=true", count, rel)
	}
	var updated string
	replacements := 1
	if args.ReplaceAll {
		updated = strings.ReplaceAll(content, args.OldText, args.NewText)
		replacements = count
	} else {
		updated = strings.Replace(content, args.OldText, args.NewText, 1)
	}
	if len(updated) > maxWriteFileBytes {
		return editFileResult{}, fmt.Errorf("edited %s exceeds %d bytes", rel, maxWriteFileBytes)
	}
	if err := atomicWriteInRoot(j.root, rel, []byte(updated), info.Mode().Perm()); err != nil {
		return editFileResult{}, err
	}
	return editFileResult{Path: rel, Replacements: replacements}, nil
}

type writeFileArgs struct {
	Path    string `json:"path" jsonschema:"Repo-relative file path inside the checkout"`
	Content string `json:"content" jsonschema:"Full file contents to write"`
}

type writeFileResult struct {
	Path  string `json:"path,omitempty"`
	Bytes int    `json:"bytes,omitempty"`
	Error string `json:"error,omitempty"`
}

func (j *jail) writeFile(args writeFileArgs) (writeFileResult, error) {
	if len(args.Content) > maxWriteFileBytes {
		return writeFileResult{}, fmt.Errorf("content exceeds %d bytes", maxWriteFileBytes)
	}
	rel, err := j.resolveCheckoutRel(args.Path, false)
	if err != nil {
		return writeFileResult{}, err
	}
	if err := ensureParentDirs(j.root, rel); err != nil {
		return writeFileResult{}, err
	}
	perm := fs.FileMode(0o644)
	if info, lerr := j.root.Lstat(rel); lerr == nil {
		if info.Mode()&fs.ModeSymlink != 0 {
			return writeFileResult{}, fmt.Errorf("cannot overwrite symlink %q", rel)
		}
		if !info.Mode().IsRegular() {
			return writeFileResult{}, fmt.Errorf("%q is not a regular file", rel)
		}
		perm = info.Mode().Perm()
	} else if !errors.Is(lerr, fs.ErrNotExist) {
		return writeFileResult{}, lerr
	}
	if err := atomicWriteInRoot(j.root, rel, []byte(args.Content), perm); err != nil {
		return writeFileResult{}, err
	}
	return writeFileResult{Path: rel, Bytes: len(args.Content)}, nil
}

type moveFileArgs struct {
	Src string `json:"src" jsonschema:"Repo-relative source path inside the checkout"`
	Dst string `json:"dst" jsonschema:"Repo-relative destination path inside the checkout"`
}

type moveFileResult struct {
	Src   string `json:"src,omitempty"`
	Dst   string `json:"dst,omitempty"`
	Error string `json:"error,omitempty"`
}

func (j *jail) moveFile(args moveFileArgs) (moveFileResult, error) {
	src, err := j.resolveCheckoutRel(args.Src, false)
	if err != nil {
		return moveFileResult{}, err
	}
	dst, err := j.resolveCheckoutRel(args.Dst, false)
	if err != nil {
		return moveFileResult{}, err
	}
	if err := rejectSymlinkParents(j.root, src); err != nil {
		return moveFileResult{}, err
	}
	if _, err := j.root.Lstat(src); err != nil {
		return moveFileResult{}, err
	}
	if err := ensureParentDirs(j.root, dst); err != nil {
		return moveFileResult{}, err
	}
	if info, lerr := j.root.Lstat(dst); lerr == nil && info.Mode()&fs.ModeSymlink != 0 {
		return moveFileResult{}, fmt.Errorf("destination %q is a symlink", dst)
	}
	if err := j.root.Rename(src, dst); err != nil {
		return moveFileResult{}, err
	}
	return moveFileResult{Src: src, Dst: dst}, nil
}

type deleteFileArgs struct {
	Path string `json:"path" jsonschema:"Repo-relative file or directory path to remove inside the checkout"`
}

type deleteFileResult struct {
	Path  string `json:"path,omitempty"`
	Error string `json:"error,omitempty"`
}

func (j *jail) deleteFile(args deleteFileArgs) (deleteFileResult, error) {
	rel, err := j.resolveCheckoutRel(args.Path, false)
	if err != nil {
		return deleteFileResult{}, err
	}
	if err := rejectSymlinkParents(j.root, rel); err != nil {
		return deleteFileResult{}, err
	}
	if _, err := j.root.Lstat(rel); err != nil {
		return deleteFileResult{}, err
	}
	if err := j.root.RemoveAll(rel); err != nil {
		return deleteFileResult{}, err
	}
	return deleteFileResult{Path: rel}, nil
}

type runCheckArgs struct {
	Command []string `json:"command" jsonschema:"Exact argv list matching one of the repository's allowed agent_may_run checks"`
}

type runCheckResult struct {
	Name      string `json:"name,omitempty"`
	ExitCode  int    `json:"exit_code"`
	Passed    bool   `json:"passed"`
	Output    string `json:"output,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
	Error     string `json:"error,omitempty"`
}

func (j *jail) runCheck(ctx context.Context, args runCheckArgs) (runCheckResult, error) {
	if len(args.Command) == 0 {
		return runCheckResult{}, errors.New("command argv is required")
	}
	var matched *repoconfig.Check
	for i := range j.allowedChecks {
		if slices.Equal(args.Command, j.allowedChecks[i].Command) {
			matched = &j.allowedChecks[i]
			break
		}
	}
	if matched == nil {
		allowed := make([]string, len(j.allowedChecks))
		for i, ch := range j.allowedChecks {
			allowed[i] = strings.Join(ch.Command, " ")
		}
		return runCheckResult{}, fmt.Errorf("command not allowlisted; allowed checks: %s", strings.Join(allowed, ", "))
	}
	argv := slices.Clone(matched.Command)
	if j.checkSandbox != nil {
		var err error
		argv, err = j.checkSandbox(argv)
		if err != nil {
			return runCheckResult{}, fmt.Errorf("sandbox check command: %w", err)
		}
	}
	timeout := time.Duration(matched.Timeout)
	if timeout <= 0 {
		timeout = j.checkTimeout
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(runCtx, argv[0], argv[1:]...)
	cmd.Dir = j.checkout
	cmd.Env = proc.CleanEnv(j.env...)
	proc.Group(cmd, 5*time.Second)
	outBuf := &boundedBuffer{limit: maxCheckOutputBytes}
	cmd.Stdout = outBuf
	cmd.Stderr = outBuf
	err := cmd.Run()
	proc.KillGroup(cmd)

	output := outBuf.String()
	if rules := secretscan.Found(output); len(rules) > 0 {
		output = fmt.Sprintf("[output withheld: matched credential rule(s): %s]", strings.Join(rules, ", "))
	}
	res := runCheckResult{
		Name:      matched.Name,
		Passed:    err == nil,
		Output:    output,
		Truncated: outBuf.truncated,
	}
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			res.ExitCode = exitErr.ExitCode()
		} else {
			res.ExitCode = -1
			if runCtx.Err() != nil && ctx.Err() == nil {
				res.Error = fmt.Sprintf("check timed out after %s", timeout)
			} else {
				res.Error = err.Error()
			}
		}
	}
	return res, nil
}

type submitReportArgs struct {
	Outcome       string                 `json:"outcome" jsonschema:"Final outcome: 'done' or 'blocked'"`
	Summary       string                 `json:"summary" jsonschema:"Concise summary of the changes made or why the task is blocked"`
	FilesChanged  []string               `json:"files_changed" jsonschema:"List of repository-relative file paths changed"`
	ChecksRun     []string               `json:"checks_run" jsonschema:"List of checks executed during this turn"`
	OpenQuestions []string               `json:"open_questions,omitempty" jsonschema:"Questions for the owner when outcome is 'blocked'"`
	Findings      []agentrt.ThreadReport `json:"findings,omitempty" jsonschema:"Verdicts for local CodeRabbit CLI findings"`
	Threads       []agentrt.ThreadReport `json:"threads,omitempty" jsonschema:"Verdicts for pull request threads, checks, and comments (required for resolve tasks)"`
}

type submitReportResult struct {
	Accepted bool   `json:"accepted"`
	Error    string `json:"error,omitempty"`
}

func newSubmitReportTool(submit SubmitFunc, resolveSchema bool) (tool.Tool, error) {
	desc := "Submit the final structured coding report (outcome, summary, files_changed, checks_run) and finish the turn."
	if resolveSchema {
		desc = "Submit the final structured resolve report (outcome, summary, files_changed, checks_run, threads) and finish the turn."
	}
	return functiontool.New(functiontool.Config{
		Name:        "submit_report",
		Description: desc,
	}, func(ctx agent.Context, args submitReportArgs) (submitReportResult, error) {
		rep, raw, err := validateReportSubmission(args, resolveSchema)
		if err != nil {
			return submitReportResult{Accepted: false, Error: err.Error()}, nil
		}
		if err := submit(rep, raw); err != nil {
			return submitReportResult{Accepted: false, Error: err.Error()}, nil
		}
		if act := ctx.Actions(); act != nil {
			act.SkipSummarization = true
		}
		return submitReportResult{Accepted: true}, nil
	})
}

func validateReportSubmission(args submitReportArgs, resolveSchema bool) (agentrt.Report, json.RawMessage, error) {
	if args.Outcome != "done" && args.Outcome != "blocked" {
		return agentrt.Report{}, nil, fmt.Errorf("outcome %q must be \"done\" or \"blocked\"", args.Outcome)
	}
	if strings.TrimSpace(args.Summary) == "" {
		return agentrt.Report{}, nil, errors.New("summary must not be empty")
	}
	if args.FilesChanged == nil {
		return agentrt.Report{}, nil, errors.New("files_changed is required (use [] if none)")
	}
	if args.ChecksRun == nil {
		return agentrt.Report{}, nil, errors.New("checks_run is required (use [] if none)")
	}
	if resolveSchema && args.Threads == nil {
		return agentrt.Report{}, nil, errors.New("threads is required for resolve tasks (use [] if none)")
	}
	for i, f := range args.Findings {
		if err := validateThreadReport("findings", i, f); err != nil {
			return agentrt.Report{}, nil, err
		}
	}
	for i, th := range args.Threads {
		if err := validateThreadReport("threads", i, th); err != nil {
			return agentrt.Report{}, nil, err
		}
	}
	rep := agentrt.Report{
		Outcome:       args.Outcome,
		Summary:       args.Summary,
		FilesChanged:  args.FilesChanged,
		ChecksRun:     args.ChecksRun,
		OpenQuestions: args.OpenQuestions,
		Findings:      args.Findings,
		Threads:       args.Threads,
	}
	raw, err := json.Marshal(rep)
	if err != nil {
		return agentrt.Report{}, nil, fmt.Errorf("marshal report: %w", err)
	}
	return rep, raw, nil
}

func validateThreadReport(field string, idx int, tr agentrt.ThreadReport) error {
	if strings.TrimSpace(tr.ID) == "" {
		return fmt.Errorf("%s[%d].id is required", field, idx)
	}
	switch tr.Verdict {
	case "fixed", "invalid", "needs_person":
	default:
		return fmt.Errorf("%s[%d].verdict %q must be fixed, invalid, or needs_person", field, idx, tr.Verdict)
	}
	if strings.TrimSpace(tr.Note) == "" {
		return fmt.Errorf("%s[%d].note is required", field, idx)
	}
	return nil
}

func atomicWriteInRoot(root *os.Root, rel string, data []byte, perm fs.FileMode) error {
	parent := filepath.ToSlash(filepath.Dir(filepath.FromSlash(rel)))
	tmpName := ".adk-tmp-" + strings.ToLower(rand.Text())
	tmpRel := tmpName
	if parent != "." && parent != "" {
		tmpRel = parent + "/" + tmpName
	}
	f, err := root.OpenFile(tmpRel, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return fmt.Errorf("create temp file for %s: %w", rel, err)
	}
	_, werr := f.Write(data)
	cerr := f.Close()
	if werr != nil || cerr != nil {
		_ = root.Remove(tmpRel)
		return errors.Join(werr, cerr)
	}
	if err := root.Rename(tmpRel, rel); err != nil {
		_ = root.Remove(tmpRel)
		return fmt.Errorf("rename temp file to %s: %w", rel, err)
	}
	return nil
}

func splitLines(s string) []string {
	if s == "" {
		return nil
	}
	s = strings.TrimSuffix(s, "\n")
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = strings.TrimSuffix(l, "\r")
	}
	return lines
}

func isBinary(b []byte) bool {
	sample := b
	if len(sample) > 8192 {
		sample = sample[:8192]
	}
	return bytes.IndexByte(sample, 0) >= 0
}

func normalizeSpaces(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

type boundedBuffer struct {
	mu        sync.Mutex
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	rem := b.limit - b.buf.Len()
	if rem <= 0 {
		b.truncated = true
		return len(p), nil
	}
	if len(p) > rem {
		b.buf.Write(p[:rem])
		b.truncated = true
		return len(p), nil
	}
	b.buf.Write(p)
	return len(p), nil
}

func (b *boundedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}
