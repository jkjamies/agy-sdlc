package gitx

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/lock"
	"github.com/jkjamies/agy-sdlc/internal/platform/proc"
)

// Copies keeps a copy of each repository between runs, so a run fetches
// what changed since the last one rather than cloning it all again. Each
// copy is a bare, shallow repository in Dir, under the state root, out of
// agy's reach.
//
// A copy is a cache, never a run's checkout, and nothing in it is trusted:
// a check runs as the same user as the worker, and could have written it.
// So the commit a run gets is the one the remote names, asked outside any
// repository, and each run still gets a clone of its own, made from the
// copy through git's transport, which checks every object against its name.
// The clone must hold exactly that commit. Before each fetch the copy's
// config is written afresh, and whatever could send git to other objects is
// removed; the fetch's own command line and environment override every
// setting known to have it run a program, should a process that outlived
// its check write one there in the moment before git reads it. A copy that
// fails any of this is made again from scratch, once.
type Copies struct {
	Dir   string // where the copies are kept, under the state root
	Locks string // where each copy's lock is taken

	// between, in tests, writes to the copy at dir once a step is done, as
	// a process that outlived its check could; nil does nothing.
	between func(step, dir string)

	// httpsRemoteHeadTimeout, httpsFetchTimeout, and metadataTimeout, in tests,
	// override the default deadlines; zero uses the package defaults.
	httpsRemoteHeadTimeout time.Duration
	httpsFetchTimeout      time.Duration
	metadataTimeout        time.Duration
}

// CopyName names url's bare copy directory (without the ".git" suffix): a
// readable repository slug plus a short hash of the full URL.
func CopyName(url string) string { return copyName(url) }

// ensureDir creates c.Dir if needed and verifies it is a real directory, not a
// symlink.
func (c Copies) ensureDir() error {
	if err := os.MkdirAll(c.Dir, layout.DirMode); err != nil {
		return err
	}
	// A link here would send every copy, and what is written to it,
	// elsewhere.
	info, err := os.Lstat(c.Dir)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("%s is not a directory; the copies won't use a link", c.Dir)
	}
	return nil
}

// Clone clones one branch of url into r at depth 1, as the package's Clone
// does, through the copy of url. r's parent directories must exist, and r's
// own must not yet.
func (c Copies) Clone(ctx context.Context, url, branch string, r Repo) error {
	// Only over protocols whose programs the fetch overrides: git's proxy,
	// for git://, and a remote helper a URL names can't come into play.
	switch p := protocolOf(url); p {
	case "https", "ssh", "file":
	default:
		return fmt.Errorf("the copies fetch over https, ssh or a local path, and %s is over %q", url, p)
	}
	name := copyName(url)
	if err := c.ensureDir(); err != nil {
		return err
	}
	// One run at a time uses a copy; concurrent clones wait their turn.
	release, err := lock.AcquireWait(ctx, c.Locks, "copy-"+name)
	if err != nil {
		return fmt.Errorf("the copy of %s: %w", url, err)
	}
	defer release()
	dir := filepath.Join(c.Dir, name+".git")
	// The commit the run is to get. When the remote can't say, the copy
	// isn't to blame, and is kept.
	want, err := remoteHead(ctx, url, branch)
	if err != nil {
		return err
	}
	err = c.cloneThrough(ctx, dir, url, branch, want, r)
	if err == nil || ctx.Err() != nil {
		return err
	}
	// Whatever went wrong, a copy made afresh can't be the cause again.
	for _, p := range []string{dir, r.WorkTree, r.GitDir} {
		if rerr := os.RemoveAll(p); rerr != nil {
			return errors.Join(err, rerr)
		}
	}
	// Asked again, in case the branch moved in the meantime.
	if want, err = remoteHead(ctx, url, branch); err != nil {
		return err
	}
	if err := c.cloneThrough(ctx, dir, url, branch, want, r); err != nil {
		return fmt.Errorf("through a copy made afresh: %w", err)
	}
	return nil
}

// Blob reads filePath at rev from url's cached bare copy without fetching or
// modifying the copy. It returns (nil, false) when the copy is busy, does not
// exist, is not a verified copy, or does not hold rev/filePath as a regular blob.
func (c Copies) Blob(ctx context.Context, cloneURL, rev, filePath string) ([]byte, bool) {
	if strings.TrimSpace(c.Dir) == "" || strings.TrimSpace(cloneURL) == "" || !shortOrFullObjectName.MatchString(rev) || !cleanRepoRelPath(filePath) {
		return nil, false
	}
	name := copyName(cloneURL)
	if strings.TrimSpace(c.Locks) != "" {
		release, err := lock.Acquire(c.Locks, "copy-"+name)
		if err != nil {
			return nil, false
		}
		defer release()
	}
	dirInfo, err := os.Lstat(c.Dir)
	if err != nil || !dirInfo.IsDir() {
		return nil, false
	}
	dir := filepath.Join(c.Dir, name+".git")
	ok, err := isCopy(dir)
	if err != nil || !ok || !verifyReadOnlyCopy(dir) {
		return nil, false
	}
	env := readOnlyCopyEnv(dir)
	commitOut, err := run(ctx, env, "-c", "protocol.allow=never", "--git-dir="+dir, "rev-parse", "--verify", "--end-of-options", rev+"^{commit}")
	if err != nil {
		return nil, false
	}
	commitSHA := strings.TrimSpace(string(commitOut))
	out, err := run(ctx, env, "-c", "protocol.allow=never", "--git-dir="+dir, "--literal-pathspecs", "ls-tree", "-z", "--full-tree", commitSHA, "--", filePath)
	if err != nil {
		return nil, false
	}
	meta, _, found := strings.Cut(string(out), "\t")
	fields := strings.Fields(meta)
	if !found || len(fields) != 3 || fields[1] != "blob" {
		return nil, false
	}
	data, err := run(ctx, env, "-c", "protocol.allow=never", "--git-dir="+dir, "cat-file", "blob", fields[2])
	if err != nil {
		return nil, false
	}
	return data, true
}

// RepoMetadata holds read-only tracked regular file paths and bounded root
// identity file snippets read directly from a cached bare repository mirror.
type RepoMetadata struct {
	Files    []string
	Snippets []RepoSnippet
}

// RepoSnippet is one root identity file snippet read from a cached bare mirror.
type RepoSnippet struct {
	Path    string
	Content string
}

const (
	maxSnippetBlobBytes    = 512 * 1024
	defaultMetadataTimeout = 15 * time.Second
)

func (c Copies) metaTimeout() time.Duration {
	if c.metadataTimeout > 0 {
		return c.metadataTimeout
	}
	return defaultMetadataTimeout
}

// RepoMetadata reads tracked regular file paths (modes 100644/100755 only;
// symlinks and submodules are skipped) and bounded UTF-8 root identity file
// snippets from cloneURL's cached bare copy at refs/heads/<branch>, without
// fetching, modifying the copy, or creating a working tree. It returns
// (RepoMetadata{}, false) when the copy does not exist, fails read-only
// config/commondir/alternates/grafts verification, or lacks branch.
func (c Copies) RepoMetadata(ctx context.Context, cloneURL, branch string, snippetPaths []string, maxSnippetBytes int) (RepoMetadata, bool) {
	if strings.TrimSpace(c.Dir) == "" || strings.TrimSpace(cloneURL) == "" || !validBranchRef(branch) {
		return RepoMetadata{}, false
	}
	dirInfo, err := os.Lstat(c.Dir)
	if err != nil || !dirInfo.IsDir() {
		return RepoMetadata{}, false
	}
	name := copyName(cloneURL)
	dir := filepath.Join(c.Dir, name+".git")
	if _, err := os.Lstat(dir); err != nil {
		return RepoMetadata{}, false
	}
	ctx, cancel := context.WithTimeout(ctx, c.metaTimeout())
	defer cancel()
	if strings.TrimSpace(c.Locks) != "" {
		release, err := lock.AcquireWait(ctx, c.Locks, "copy-"+name)
		if err != nil {
			return RepoMetadata{}, false
		}
		defer release()
	}
	if lockedInfo, err := os.Lstat(c.Dir); err != nil || !lockedInfo.IsDir() {
		return RepoMetadata{}, false
	}
	ok, err := isCopy(dir)
	if err != nil || !ok || !verifyReadOnlyCopy(dir) {
		return RepoMetadata{}, false
	}
	env := readOnlyCopyEnv(dir)
	ref := "refs/heads/" + branch
	commitOut, err := run(ctx, env, "-c", "protocol.allow=never", "--git-dir="+dir, "rev-parse", "--verify", "--end-of-options", ref+"^{commit}")
	if err != nil {
		return RepoMetadata{}, false
	}
	commitSHA := strings.TrimSpace(string(commitOut))
	out, err := run(ctx, env, "-c", "protocol.allow=never", "--git-dir="+dir, "ls-tree", "-r", "-z", commitSHA)
	if err != nil {
		return RepoMetadata{}, false
	}
	type blobMatch struct {
		path string
		sha  string
	}
	wantLower := make(map[string]int, len(snippetPaths))
	for i, sp := range snippetPaths {
		lower := strings.ToLower(strings.TrimSpace(sp))
		if lower == "" || strings.Contains(lower, "/") {
			continue
		}
		if _, exists := wantLower[lower]; !exists {
			wantLower[lower] = i
		}
	}
	matched := make([]blobMatch, len(snippetPaths))
	var files []string
	for _, entry := range bytes.Split(out, []byte{0}) {
		if len(entry) == 0 {
			continue
		}
		meta, rawPath, found := strings.Cut(string(entry), "\t")
		if !found || !cleanRepoRelPath(rawPath) {
			continue
		}
		fields := strings.Fields(meta)
		if len(fields) != 3 || fields[1] != "blob" || (fields[0] != "100644" && fields[0] != "100755") {
			continue
		}
		files = append(files, rawPath)
		if maxSnippetBytes > 0 && !strings.Contains(rawPath, "/") {
			if idx, want := wantLower[strings.ToLower(rawPath)]; want && matched[idx].sha == "" {
				matched[idx] = blobMatch{path: rawPath, sha: fields[2]}
			}
		}
	}
	var snippets []RepoSnippet
	if maxSnippetBytes > 0 {
		for _, m := range matched {
			if m.sha == "" {
				continue
			}
			if c.between != nil {
				c.between("metadata-snippet", dir)
			}
			data, ok := readSnippetBlob(ctx, env, dir, m.sha)
			if !ok {
				if ctx.Err() != nil {
					return RepoMetadata{}, false
				}
				continue
			}
			snippets = append(snippets, RepoSnippet{
				Path:    m.path,
				Content: clipUTF8Bytes(string(data), maxSnippetBytes),
			})
		}
	}
	return RepoMetadata{Files: files, Snippets: snippets}, true
}

func readSnippetBlob(ctx context.Context, env []string, dir, sha string) ([]byte, bool) {
	sizeOut, err := run(ctx, env, "-c", "protocol.allow=never", "--git-dir="+dir, "cat-file", "-s", sha)
	if err != nil {
		return nil, false
	}
	sz, err := strconv.ParseInt(strings.TrimSpace(string(sizeOut)), 10, 64)
	if err != nil || sz <= 0 || sz > maxSnippetBlobBytes {
		return nil, false
	}
	data, err := run(ctx, env, "-c", "protocol.allow=never", "--git-dir="+dir, "cat-file", "blob", sha)
	if err != nil || bytes.IndexByte(data, 0) >= 0 || !utf8.Valid(data) {
		return nil, false
	}
	return data, true
}

func validBranchRef(branch string) bool {
	if branch == "" || strings.HasPrefix(branch, "-") || strings.HasPrefix(branch, "/") || strings.HasSuffix(branch, "/") || strings.HasSuffix(branch, ".") || strings.HasSuffix(branch, ".lock") {
		return false
	}
	if strings.Contains(branch, "..") || strings.Contains(branch, "//") || strings.Contains(branch, "@{") {
		return false
	}
	for i := 0; i < len(branch); i++ {
		c := branch[i]
		if c <= 0x20 || c == 0x7f || strings.ContainsRune("~^:?*[\\", rune(c)) {
			return false
		}
	}
	return true
}

func clipUTF8Bytes(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	n := maxBytes
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

func cleanRepoRelPath(p string) bool {
	if p == "" || strings.HasPrefix(p, "/") || strings.ContainsRune(p, '\\') || strings.IndexByte(p, 0) >= 0 {
		return false
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

// cloneThrough brings the copy at dir to want, the commit branch of url is
// at, then clones that branch from it into r, and checks that r holds want.
func (c Copies) cloneThrough(ctx context.Context, dir, url, branch, want string, r Repo) error {
	if err := c.update(ctx, dir, url, branch, want); err != nil {
		return err
	}
	c.step("fetch", dir)
	// A file URL, not a path: git then copies the objects through its
	// transport, checking each against its name, and honours --depth.
	clone := []string{"clone", "--quiet", "--depth", "1", "--branch", branch, "--separate-git-dir=" + r.GitDir, "--", "file://" + dir, r.WorkTree}
	if _, err := run(ctx, copyEnv(), clone...); err != nil {
		return err
	}
	// As a clone from url would have it, for whatever asks the checkout
	// where it came from, such as the CodeRabbit CLI.
	if _, err := r.git(ctx, "remote", "set-url", "origin", url); err != nil {
		return err
	}
	head, err := r.HeadSHA(ctx)
	if err != nil {
		return err
	}
	if head != want {
		return fmt.Errorf("the clone holds %s, not %s, where %s's %s is", head, want, url, branch)
	}
	return nil
}

// update brings the copy at dir, made if it is missing, to want, the commit
// branch of url is at.
func (c Copies) update(ctx context.Context, dir, url, branch, want string) error {
	if err := prepare(ctx, dir); err != nil {
		return err
	}
	c.step("prepare", dir)
	got, err := fetch(ctx, dir, url, branch)
	if err != nil {
		return err
	}
	if got != want {
		return fmt.Errorf("the copy's fetch brought %s, but %s's %s is at %s", got, url, branch, want)
	}
	return nil
}

// step marks a step done on the copy at dir, for between.
func (c Copies) step(name, dir string) {
	if c.between != nil {
		c.between(name, dir)
	}
}

// remoteHead asks url which commit branch is at. It names no repository, so
// git reads none's config, wherever the worker runs: what the copy holds has
// no say in the answer.
func remoteHead(ctx context.Context, url, branch string) (string, error) {
	ref := "refs/heads/" + branch
	out, err := run(ctx, append(remoteEnv(url), "GIT_DIR=/dev/null"), "ls-remote", "--", url, ref)
	if err != nil {
		return "", err
	}
	// ls-remote matches the ends of names, so refs/x/refs/heads/main
	// answers for main too.
	for _, line := range strings.Split(string(out), "\n") {
		if sha, name, _ := strings.Cut(line, "\t"); name == ref && objectName.MatchString(sha) {
			return sha, nil
		}
	}
	return "", fmt.Errorf("%s has no branch %s", url, branch)
}

var (
	objectName            = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)
	shortOrFullObjectName = regexp.MustCompile(`^[0-9a-fA-F]{7,64}$`)
)

// copyConfig is all a copy's config ever holds.
const copyConfig = "[core]\n\trepositoryformatversion = 0\n\tbare = true\n"

// prepare makes the copy at dir if it is missing, and undoes whatever a check
// could have planted in it.
func prepare(ctx context.Context, dir string) error {
	switch ok, err := isCopy(dir); {
	case err != nil:
		return err
	case !ok:
		// Missing, or not what a copy is, such as a link to elsewhere,
		// which would have the fetch write there. RemoveAll removes a
		// link, not what it points at.
		if err := os.RemoveAll(dir); err != nil {
			return err
		}
		// No template: no sample hooks, nor anything else to read.
		if _, err := run(ctx, copyEnv(), "init", "--quiet", "--bare", "--template=", dir); err != nil {
			return err
		}
	}
	return hardenCopy(dir)
}

// hardenCopy rewrites dir's config afresh and removes alternates and grafts
// that could redirect object resolution or rewrite history.
func hardenCopy(dir string) error {
	// A check could have planted a config naming a program for git to
	// run, alternates sending it to objects elsewhere, or grafts that
	// rewrite history. Removing the file first, so a link in its place is
	// replaced rather than written through.
	cfg := filepath.Join(dir, "config")
	if err := os.Remove(cfg); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	f, err := os.OpenFile(cfg, os.O_WRONLY|os.O_CREATE|os.O_EXCL, layout.FileMode)
	if err != nil {
		return err
	}
	_, werr := f.WriteString(copyConfig)
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		return werr
	}
	for _, p := range []string{"commondir", "objects/info/alternates", "objects/info/http-alternates", "info/grafts"} {
		if err := os.RemoveAll(filepath.Join(dir, p)); err != nil {
			return err
		}
	}
	return nil
}

// fetchArgs override every setting of a copy's config known to make a fetch
// run a program. Git reads its command line after the config, so these win.
var fetchArgs = []string{"-c", "core.sshCommand=ssh", "-c", "core.askPass=", "-c", "credential.helper="}

// fetch fetches one commit of branch from url into its own ref in the copy at
// dir, forced, so whatever the ref held before, it holds what url has now,
// and says which commit that is.
func fetch(ctx context.Context, dir, url, branch string) (string, error) {
	ref := "refs/heads/" + branch
	args := append(append([]string{"--git-dir=" + dir}, fetchArgs...),
		"fetch", "--quiet", "--depth", "1", "--no-tags", "--no-recurse-submodules",
		// The program a local fetch runs, which a copy's config can
		// otherwise name, and this alone overrides.
		"--upload-pack=git-upload-pack",
		"--", url, "+"+ref+":"+ref)
	if _, err := run(ctx, remoteEnv(url), args...); err != nil {
		return "", err
	}
	out, err := run(ctx, copyEnv(), "--git-dir="+dir, "rev-parse", "--verify", "--end-of-options", ref+"^{commit}")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// remoteEnv is the environment of git reaching url: the SSH agent, as for
// Clone, and url's own protocol alone, whatever config says, so a setting
// can't send git over one that runs a program, such as ext::.
func remoteEnv(url string) []string {
	return append(append(copyEnv(), sshEnv()...), "GIT_ALLOW_PROTOCOL="+protocolOf(url))
}

// protocolOf names the protocol git reaches url over, as GIT_ALLOW_PROTOCOL
// does, reading url as git does: a remote helper's <name>::, a scheme's
// <name>://, an scp-like host:path, or a path.
func protocolOf(url string) string {
	n := 0
	for n < len(url) && isSchemeChar(n == 0, url[n]) {
		n++
	}
	switch rest := url[n:]; {
	case n > 0 && strings.HasPrefix(rest, "::"):
		return url[:n]
	case n > 0 && strings.HasPrefix(rest, "://"):
		if s := url[:n]; s == "git+ssh" || s == "ssh+git" {
			return "ssh"
		}
		return url[:n]
	}
	// A colon before any slash makes it host:path, over SSH.
	if colon := strings.IndexByte(url, ':'); colon >= 0 && !strings.Contains(url[:colon], "/") {
		return "ssh"
	}
	return "file"
}

func isSchemeChar(first bool, c byte) bool {
	letter := 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z'
	return letter || !first && ('0' <= c && c <= '9' || c == '+' || c == '-' || c == '.')
}

// copyEnv is the environment of git working on a copy: no replace refs,
// which would have it read one object in place of another.
func copyEnv() []string { return proc.CleanEnv(append(safeEnv, "GIT_NO_REPLACE_OBJECTS=1")...) }

// readOnlyCopyEnv pins GIT_COMMON_DIR to dir and disables replace objects,
// lazy promisor fetches, and all transport protocols for read-only mirror reads.
func readOnlyCopyEnv(dir string) []string {
	return proc.CleanEnv(append(safeEnv,
		"GIT_COMMON_DIR="+dir,
		"GIT_NO_REPLACE_OBJECTS=1",
		"GIT_NO_LAZY_FETCH=1",
		"GIT_ALLOW_PROTOCOL=",
	)...)
}

// verifyReadOnlyCopy checks that dir has an unmodified copyConfig regular file
// (opened without following symlinks and bounded to copyConfig's length) and no
// commondir, alternates, or grafts files, refusing tampered mirrors without
// writing to disk.
func verifyReadOnlyCopy(dir string) bool {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return false
	}
	defer func() { _ = root.Close() }()
	info, err := root.Lstat("config")
	if err != nil || !info.Mode().IsRegular() || info.Size() != int64(len(copyConfig)) {
		return false
	}
	f, err := root.OpenFile("config", os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return false
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || !os.SameFile(info, st) {
		return false
	}
	data, err := io.ReadAll(io.LimitReader(f, int64(len(copyConfig)+1)))
	if err != nil || string(data) != copyConfig {
		return false
	}
	for _, p := range []string{"commondir", "objects/info/alternates", "objects/info/http-alternates", "info/grafts"} {
		if _, err := os.Lstat(filepath.Join(dir, p)); !errors.Is(err, fs.ErrNotExist) {
			return false
		}
	}
	return true
}

// isCopy reports whether dir is a copy: a real directory, not a link,
// holding a repository whose own directories, those git writes into, are
// real too, so nothing is written through a link to elsewhere.
func isCopy(dir string) (bool, error) {
	info, err := os.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	} else if err != nil || !info.IsDir() {
		return false, err
	}
	head, err := os.Lstat(filepath.Join(dir, "HEAD"))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	} else if err != nil || !head.Mode().IsRegular() {
		return false, err
	}
	for _, d := range []string{"objects", "objects/info", "objects/pack", "refs", "refs/heads", "refs/agy", "refs/agy/commits", "info"} {
		info, err := os.Lstat(filepath.Join(dir, d))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		} else if err != nil || !info.IsDir() {
			return false, err
		}
	}
	return true, nil
}

var unsafeName = regexp.MustCompile(`[^a-z0-9._-]+`)

// copyName names url's copy: its repository's name, readable, and a hash
// of the whole URL, so two URLs never share a copy.
func copyName(url string) string {
	base := strings.ToLower(strings.TrimSuffix(path.Base(strings.TrimRight(url, "/")), ".git"))
	base = strings.Trim(unsafeName.ReplaceAllString(base, "-"), "-._")
	if len(base) > 40 {
		base = base[:40]
	}
	sum := sha256.Sum256([]byte(url))
	if base == "" {
		return "repo-" + hex.EncodeToString(sum[:6])
	}
	return base + "-" + hex.EncodeToString(sum[:6])
}
