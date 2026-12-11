package gitx

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/lock"
)

// HTTPSAuth carries host-scoped HTTP authentication for HTTPS mirror
// operations. Origin is a scheme-and-host origin (https://..., or loopback
// http://... in tests) with no path or userinfo; Header is a full HTTP header
// line such as "Authorization: Basic ...".
type HTTPSAuth struct {
	Origin string
	Header string
}

// NewHTTPSAuth builds host-scoped HTTP Basic authentication using GitHub's
// x-access-token username convention for origin and token.
func NewHTTPSAuth(origin, token string) (HTTPSAuth, error) {
	canon, _, err := parseHTTPSOrigin(origin, true)
	if err != nil {
		return HTTPSAuth{}, err
	}
	if token == "" || hasControlOrSpace(token) {
		return HTTPSAuth{}, errors.New("https auth token is empty or contains invalid characters")
	}
	encoded := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + token))
	return HTTPSAuth{
		Origin: canon,
		Header: "Authorization: Basic " + encoded,
	}, nil
}

// IsHTTPSURL reports whether raw is an HTTPS repository URL (or a loopback
// HTTP URL used in tests) with no embedded userinfo.
func IsHTTPSURL(raw string) bool {
	_, _, err := parseHTTPSOrigin(raw, false)
	return err == nil
}

// HTTPSOrigin returns the canonical scheme://host origin of raw when raw is an
// HTTPS URL (or loopback HTTP URL in tests) with no userinfo.
func HTTPSOrigin(raw string) (string, error) {
	origin, _, err := parseHTTPSOrigin(raw, false)
	return origin, err
}

var mirrorKeyRe = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,40}-[0-9a-f]{12}$`)

// ValidMirrorKey reports whether key is a safe Copies mirror identifier as
// produced by CopyName.
func ValidMirrorKey(key string) bool { return mirrorKeyRe.MatchString(key) }

var (
	httpsFetchArgs = []string{
		"-c", "core.askPass=",
		"-c", "credential.helper=",
		"-c", "http.followRedirects=false",
		"-c", "http.lowSpeedLimit=1000",
		"-c", "http.lowSpeedTime=60",
	}
	offlineFetchArgs = []string{"-c", "core.askPass=", "-c", "credential.helper="}
)

const (
	defaultHTTPSRemoteHeadTimeout = time.Minute
	defaultHTTPSFetchTimeout      = 5 * time.Minute
	pinnedRefPrefix               = "refs/agy/commits/"
)

func (c Copies) remoteHeadTimeout() time.Duration {
	if c.httpsRemoteHeadTimeout > 0 {
		return c.httpsRemoteHeadTimeout
	}
	return defaultHTTPSRemoteHeadTimeout
}

func (c Copies) fetchTimeout() time.Duration {
	if c.httpsFetchTimeout > 0 {
		return c.httpsFetchTimeout
	}
	return defaultHTTPSFetchTimeout
}

func pinnedCommitRef(sha string) string { return pinnedRefPrefix + sha }

func parseHTTPSOrigin(raw string, originOnly bool) (string, string, error) {
	if raw == "" || hasControlOrSpace(raw) {
		return "", "", errors.New("empty or malformed https URL")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", "", fmt.Errorf("parse URL %s: %w", Redacted(raw), err)
	}
	if u.User != nil {
		return "", "", fmt.Errorf("URL %s must not embed credentials", Redacted(raw))
	}
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return "", "", fmt.Errorf("URL %s has no host", Redacted(raw))
	}
	switch scheme {
	case "https":
	case "http":
		if !isLoopbackHost(host) {
			return "", "", fmt.Errorf("plain http is allowed only for loopback, got %s", Redacted(raw))
		}
	default:
		return "", "", fmt.Errorf("URL %s must use https", Redacted(raw))
	}
	if originOnly {
		if (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
			return "", "", fmt.Errorf("origin %s must not include path, query or fragment", Redacted(raw))
		}
	}
	port := u.Port()
	if (scheme == "https" && port == "443") || (scheme == "http" && port == "80") {
		port = ""
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if port != "" {
		return scheme + "://" + host + ":" + port, scheme, nil
	}
	return scheme + "://" + host, scheme, nil
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func hasControlOrSpace(s string) bool {
	for i := range len(s) {
		c := s[i]
		if c <= 0x20 || c == 0x7f {
			return true
		}
	}
	return false
}

func validateHTTPSAuth(cloneURL string, auth HTTPSAuth) (string, string, error) {
	targetOrigin, proto, err := parseHTTPSOrigin(cloneURL, false)
	if err != nil {
		return "", "", err
	}
	authOrigin, _, err := parseHTTPSOrigin(auth.Origin, true)
	if err != nil {
		return "", "", fmt.Errorf("invalid https auth origin: %w", err)
	}
	if authOrigin != targetOrigin {
		return "", "", fmt.Errorf("https auth origin %s does not match %s", authOrigin, targetOrigin)
	}
	if strings.TrimSpace(auth.Header) == "" || strings.ContainsAny(auth.Header, "\r\n\x00") || !strings.Contains(auth.Header, ":") {
		return "", "", errors.New("invalid https auth header")
	}
	return targetOrigin, proto, nil
}

func httpsEnv(origin, proto string, auth HTTPSAuth) []string {
	return append(copyEnv(),
		"GIT_ALLOW_PROTOCOL="+proto,
		"GIT_CONFIG_COUNT=1",
		"GIT_CONFIG_KEY_0=http."+origin+"/.extraheader",
		"GIT_CONFIG_VALUE_0="+auth.Header,
	)
}

func offlineFileEnv() []string {
	return append(copyEnv(), "GIT_ALLOW_PROTOCOL=file")
}

func scrubHTTPSAuth(err error, auth HTTPSAuth) error {
	if err == nil {
		return nil
	}
	secrets := authSecrets(auth.Header)
	msg := err.Error()
	changed := false
	for _, s := range secrets {
		if s != "" && strings.Contains(msg, s) {
			msg = strings.ReplaceAll(msg, s, "[redacted]")
			changed = true
		}
	}
	if !changed {
		return err
	}
	switch {
	case errors.Is(err, context.Canceled):
		return fmt.Errorf("%s: %w", msg, context.Canceled)
	case errors.Is(err, context.DeadlineExceeded):
		return fmt.Errorf("%s: %w", msg, context.DeadlineExceeded)
	default:
		return errors.New(msg)
	}
}

func authSecrets(header string) []string {
	var out []string
	add := func(s string) {
		if len(s) >= 4 && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	add(header)
	if _, val, ok := strings.Cut(header, ":"); ok {
		val = strings.TrimSpace(val)
		add(val)
		if scheme, cred, ok := strings.Cut(val, " "); ok {
			cred = strings.TrimSpace(cred)
			add(cred)
			if strings.EqualFold(scheme, "Basic") {
				if raw, err := base64.StdEncoding.DecodeString(cred); err == nil {
					decoded := string(raw)
					add(decoded)
					if _, pass, ok := strings.Cut(decoded, ":"); ok {
						add(pass)
					}
				}
			}
		}
	}
	return out
}

// ReachHTTPS checks that cloneURL can be reached over HTTPS with auth and has
// branch, without touching any local git directory or SSH agent.
func ReachHTTPS(ctx context.Context, cloneURL, branch string, auth HTTPSAuth) error {
	_, err := remoteHeadHTTPS(ctx, cloneURL, branch, auth, defaultHTTPSRemoteHeadTimeout)
	return err
}

func remoteHeadHTTPS(ctx context.Context, cloneURL, branch string, auth HTTPSAuth, timeout time.Duration) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	origin, proto, err := validateHTTPSAuth(cloneURL, auth)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(branch) == "" {
		return "", errors.New("branch is required")
	}
	ref := "refs/heads/" + branch
	env := append(httpsEnv(origin, proto, auth), "GIT_DIR=/dev/null")
	args := append(slices.Clone(httpsFetchArgs), "ls-remote", "--", cloneURL, ref)
	out, err := run(ctx, env, args...)
	if err != nil {
		return "", scrubHTTPSAuth(err, auth)
	}
	for _, line := range strings.Split(string(out), "\n") {
		if sha, name, _ := strings.Cut(line, "\t"); name == ref && objectName.MatchString(sha) {
			return sha, nil
		}
	}
	return "", fmt.Errorf("%w %s at %s", ErrNoBranch, branch, Redacted(cloneURL))
}

// FetchHTTPS updates the bare mirror copy of cloneURL over HTTPS using auth,
// pins the fetched branch tip under refs/agy/commits/<sha>, and returns that
// commit SHA.
func (c Copies) FetchHTTPS(ctx context.Context, cloneURL, branch string, auth HTTPSAuth) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, c.fetchTimeout())
	defer cancel()
	origin, proto, err := validateHTTPSAuth(cloneURL, auth)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(branch) == "" {
		return "", errors.New("branch is required")
	}
	if err := c.ensureDir(); err != nil {
		return "", err
	}
	name := copyName(cloneURL)
	release, err := lock.AcquireWait(ctx, c.Locks, "copy-"+name)
	if err != nil {
		return "", fmt.Errorf("the copy of %s: %w", Redacted(cloneURL), err)
	}
	defer release()

	dir := filepath.Join(c.Dir, name+".git")
	want, err := remoteHeadHTTPS(ctx, cloneURL, branch, auth, c.remoteHeadTimeout())
	if err != nil {
		return "", err
	}
	err = c.fetchHTTPSOnce(ctx, dir, cloneURL, branch, want, origin, proto, auth, false)
	if err == nil || ctx.Err() != nil {
		return want, err
	}
	// Retry in place first so transient remote errors or a branch moving
	// between ls-remote and fetch never discard queued tasks' pinned commits.
	want, err = remoteHeadHTTPS(ctx, cloneURL, branch, auth, c.remoteHeadTimeout())
	if err != nil {
		return "", err
	}
	if err = c.fetchHTTPSOnce(ctx, dir, cloneURL, branch, want, origin, proto, auth, false); err == nil || ctx.Err() != nil {
		return want, err
	}
	return c.rebuildFetchHTTPS(ctx, dir, name, cloneURL, branch, want, origin, proto, auth)
}

func (c Copies) rebuildFetchHTTPS(ctx context.Context, dir, name, cloneURL, branch, want, origin, proto string, auth HTTPSAuth) (string, error) {
	existingPins := listPinnedCommitsDir(dir)
	tmpDir, err := os.MkdirTemp(c.Dir, "."+name+".rebuild-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmpDir)
	if err := c.fetchHTTPSOnce(ctx, tmpDir, cloneURL, branch, want, origin, proto, auth, len(existingPins) > 0); err != nil {
		return "", fmt.Errorf("through a copy made afresh: %w", err)
	}
	restorePinnedCommitsHTTPS(ctx, tmpDir, cloneURL, existingPins, origin, proto, auth)
	if err := replaceDir(tmpDir, dir); err != nil {
		return "", err
	}
	return want, nil
}

func (c Copies) fetchHTTPSOnce(ctx context.Context, dir, cloneURL, branch, want, origin, proto string, auth HTTPSAuth, preserveHistory bool) error {
	if err := prepare(ctx, dir); err != nil {
		return err
	}
	c.step("prepare", dir)
	ref := "refs/heads/" + branch
	args := append(append([]string{"--git-dir=" + dir}, httpsFetchArgs...), "fetch", "--quiet")
	// Only cap depth on a fresh mirror with no existing pins; passing --depth 1
	// on a shared mirror can mark an existing commit shallow and sever the
	// ancestry of queued merges.
	if !preserveHistory && len(listPinnedCommitsDir(dir)) == 0 {
		args = append(args, "--depth", "1")
	}
	args = append(args, "--no-tags", "--no-recurse-submodules", "--", cloneURL, "+"+ref+":"+ref)
	if _, err := run(ctx, httpsEnv(origin, proto, auth), args...); err != nil {
		return scrubHTTPSAuth(err, auth)
	}
	c.step("fetch", dir)
	out, err := run(ctx, copyEnv(), "--git-dir="+dir, "rev-parse", "--verify", "--end-of-options", ref+"^{commit}")
	if err != nil {
		return err
	}
	got := strings.TrimSpace(string(out))
	if got != want {
		return fmt.Errorf("the copy's fetch brought %s, but %s's %s is at %s", got, Redacted(cloneURL), branch, want)
	}
	return pinCommitDir(ctx, dir, want)
}

// EnsureCommitsHTTPS fetches and deepens cloneURL's bare mirror copy over
// HTTPS until headSHA (and baseSHA when non-empty, including a complete local
// merge-base between them) is present, pinning each requested SHA under
// refs/agy/commits/<sha>.
func (c Copies) EnsureCommitsHTTPS(ctx context.Context, cloneURL, headRef, baseRef, headSHA, baseSHA string, auth HTTPSAuth) error {
	ctx, cancel := context.WithTimeout(ctx, c.fetchTimeout())
	defer cancel()
	origin, proto, err := validateHTTPSAuth(cloneURL, auth)
	if err != nil {
		return err
	}
	if headSHA == "" && baseSHA == "" {
		return errors.New("at least one commit SHA is required")
	}
	if headSHA != "" && !objectName.MatchString(headSHA) {
		return fmt.Errorf("invalid head SHA %q", headSHA)
	}
	if baseSHA != "" && !objectName.MatchString(baseSHA) {
		return fmt.Errorf("invalid base SHA %q", baseSHA)
	}
	if err := c.ensureDir(); err != nil {
		return err
	}
	name := copyName(cloneURL)
	release, err := lock.AcquireWait(ctx, c.Locks, "copy-"+name)
	if err != nil {
		return fmt.Errorf("the copy of %s: %w", Redacted(cloneURL), err)
	}
	defer release()

	dir := filepath.Join(c.Dir, name+".git")
	err = c.ensureCommitsHTTPSOnce(ctx, dir, cloneURL, headRef, baseRef, headSHA, baseSHA, origin, proto, auth, false)
	if err == nil || ctx.Err() != nil {
		return err
	}
	if err = c.ensureCommitsHTTPSOnce(ctx, dir, cloneURL, headRef, baseRef, headSHA, baseSHA, origin, proto, auth, false); err == nil || ctx.Err() != nil {
		return err
	}
	return c.rebuildEnsureCommitsHTTPS(ctx, dir, name, cloneURL, headRef, baseRef, headSHA, baseSHA, origin, proto, auth)
}

func (c Copies) rebuildEnsureCommitsHTTPS(ctx context.Context, dir, name, cloneURL, headRef, baseRef, headSHA, baseSHA, origin, proto string, auth HTTPSAuth) error {
	existingPins := listPinnedCommitsDir(dir)
	tmpDir, err := os.MkdirTemp(c.Dir, "."+name+".rebuild-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmpDir)
	if err := c.ensureCommitsHTTPSOnce(ctx, tmpDir, cloneURL, headRef, baseRef, headSHA, baseSHA, origin, proto, auth, len(existingPins) > 0); err != nil {
		return fmt.Errorf("through a copy made afresh: %w", err)
	}
	restorePinnedCommitsHTTPS(ctx, tmpDir, cloneURL, existingPins, origin, proto, auth)
	return replaceDir(tmpDir, dir)
}

func (c Copies) ensureCommitsHTTPSOnce(ctx context.Context, dir, cloneURL, headRef, baseRef, headSHA, baseSHA, origin, proto string, auth HTTPSAuth, preserveHistory bool) error {
	if err := prepare(ctx, dir); err != nil {
		return err
	}
	c.step("prepare", dir)
	satisfied := func() bool {
		if headSHA != "" && baseSHA != "" {
			_, ok := tryCompleteMergeBaseDir(ctx, dir, headSHA, baseSHA)
			return ok
		}
		target := headSHA
		if target == "" {
			target = baseSHA
		}
		return commitPresentDir(ctx, dir, target)
	}
	pinAll := func() error {
		if headSHA != "" {
			if err := pinCommitDir(ctx, dir, headSHA); err != nil {
				return err
			}
		}
		if baseSHA != "" && baseSHA != headSHA {
			if err := pinCommitDir(ctx, dir, baseSHA); err != nil {
				return err
			}
		}
		return nil
	}
	if satisfied() {
		return pinAll()
	}

	hasPins := preserveHistory || len(listPinnedCommitsDir(dir)) > 0
	var refspecs []string
	if headRef != "" {
		refspecs = append(refspecs, "+refs/heads/"+headRef+":refs/heads/"+headRef)
	}
	if baseRef != "" && baseRef != headRef {
		refspecs = append(refspecs, "+refs/heads/"+baseRef+":refs/heads/"+baseRef)
	}
	env := httpsEnv(origin, proto, auth)
	if len(refspecs) > 0 {
		var steps []string
		switch {
		case hasPins:
			// Never pass --depth on a mirror with existing pins: it can
			// shorten history needed by already-queued merges.
			steps = []string{"", "--deepen=64", "--deepen=256", "--deepen=1024", "--unshallow"}
		case headSHA == "" || baseSHA == "":
			steps = []string{"--depth=1", "--depth=64", "--deepen=256", "--deepen=1024", "--unshallow"}
		default:
			steps = []string{"--depth=64", "--deepen=256", "--deepen=1024", "--unshallow"}
		}
		for _, flag := range steps {
			if strings.HasPrefix(flag, "--deepen=") || flag == "--unshallow" {
				shallow, err := isShallowDir(ctx, dir)
				if err != nil || !shallow {
					break
				}
			}
			args := append(append([]string{"--git-dir=" + dir}, httpsFetchArgs...), "fetch", "--quiet")
			if flag != "" {
				args = append(args, flag)
			}
			args = append(args, "--no-tags", "--no-recurse-submodules", "--", cloneURL)
			args = append(args, refspecs...)
			if _, err := run(ctx, env, args...); err != nil {
				return scrubHTTPSAuth(err, auth)
			}
			if satisfied() {
				return pinAll()
			}
		}
	}

	var targets []string
	if headSHA != "" && !commitPresentDir(ctx, dir, headSHA) {
		targets = append(targets, headSHA)
	}
	if baseSHA != "" && baseSHA != headSHA && !commitPresentDir(ctx, dir, baseSHA) {
		targets = append(targets, baseSHA)
	}
	if len(targets) == 0 {
		if headSHA != "" {
			targets = append(targets, headSHA)
		}
		if baseSHA != "" && baseSHA != headSHA {
			targets = append(targets, baseSHA)
		}
	}
	if len(targets) > 0 {
		if !hasPins && (headSHA == "" || baseSHA == "") {
			directShallow := append(append(append([]string{"--git-dir=" + dir}, httpsFetchArgs...),
				"fetch", "--quiet", "--depth=1", "--no-tags", "--no-recurse-submodules", "--", cloneURL), targets...)
			_, _ = run(ctx, env, directShallow...)
			if satisfied() {
				return pinAll()
			}
		}
		direct := append(append(append([]string{"--git-dir=" + dir}, httpsFetchArgs...),
			"fetch", "--quiet", "--no-tags", "--no-recurse-submodules", "--", cloneURL), targets...)
		_, _ = run(ctx, env, direct...)
		if satisfied() {
			return pinAll()
		}
		if shallow, serr := isShallowDir(ctx, dir); serr == nil && shallow {
			unshallow := append(append(append([]string{"--git-dir=" + dir}, httpsFetchArgs...),
				"fetch", "--quiet", "--unshallow", "--no-tags", "--no-recurse-submodules", "--", cloneURL), targets...)
			_, _ = run(ctx, env, unshallow...)
		}
	}
	if satisfied() {
		return pinAll()
	}
	return fmt.Errorf("commits %s %s incomplete after https fetch", headSHA, baseSHA)
}

func listPinnedCommitsDir(dir string) []string {
	seen := map[string]bool{}
	var out []string
	add := func(sha string) {
		if objectName.MatchString(sha) && !seen[sha] {
			seen[sha] = true
			out = append(out, sha)
		}
	}
	if entries, err := os.ReadDir(filepath.Join(dir, "refs", "agy", "commits")); err == nil {
		for _, e := range entries {
			if !e.IsDir() {
				add(e.Name())
			}
		}
	}
	if raw, err := os.ReadFile(filepath.Join(dir, "packed-refs")); err == nil {
		for _, line := range strings.Split(string(raw), "\n") {
			fields := strings.Fields(line)
			if len(fields) >= 2 && strings.HasPrefix(fields[1], pinnedRefPrefix) {
				if sha := strings.TrimPrefix(fields[1], pinnedRefPrefix); sha == fields[0] {
					add(sha)
				}
			}
		}
	}
	slices.Sort(out)
	return out
}

func restorePinnedCommitsHTTPS(ctx context.Context, dir, cloneURL string, pins []string, origin, proto string, auth HTTPSAuth) {
	if len(pins) == 0 {
		return
	}
	var missing []string
	for _, sha := range pins {
		if !commitPresentDir(ctx, dir, sha) {
			missing = append(missing, sha)
		}
	}
	if len(missing) > 0 {
		env := httpsEnv(origin, proto, auth)
		args := append(append(append([]string{"--git-dir=" + dir}, httpsFetchArgs...),
			"fetch", "--quiet", "--no-tags", "--no-recurse-submodules", "--", cloneURL), missing...)
		if _, err := run(ctx, env, args...); err != nil && len(missing) > 1 {
			for _, sha := range missing {
				one := append(append([]string{"--git-dir=" + dir}, httpsFetchArgs...),
					"fetch", "--quiet", "--no-tags", "--no-recurse-submodules", "--", cloneURL, sha)
				_, _ = run(ctx, env, one...)
			}
		}
	}
	for _, sha := range pins {
		if commitPresentDir(ctx, dir, sha) {
			_ = pinCommitDir(ctx, dir, sha)
		}
	}
}

func replaceDir(src, dst string) error {
	backupDir := ""
	if _, err := os.Lstat(dst); err == nil {
		var merr error
		backupDir, merr = os.MkdirTemp(filepath.Dir(dst), ".old-*")
		if merr != nil {
			return merr
		}
		if err := os.Rename(dst, filepath.Join(backupDir, "old")); err != nil {
			_ = os.RemoveAll(backupDir)
			return err
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := os.Rename(src, dst); err != nil {
		if backupDir != "" {
			_ = os.Rename(filepath.Join(backupDir, "old"), dst)
			_ = os.RemoveAll(backupDir)
		}
		return err
	}
	if backupDir != "" {
		_ = os.RemoveAll(backupDir)
	}
	return nil
}

func pinCommitDir(ctx context.Context, dir, sha string) error {
	if !commitPresentDir(ctx, dir, sha) {
		return fmt.Errorf("commit %s missing from mirror", sha)
	}
	_, err := run(ctx, copyEnv(), "--git-dir="+dir, "update-ref", pinnedCommitRef(sha), sha)
	return err
}

func commitMatchesRefDir(ctx context.Context, dir, ref, sha string) bool {
	out, err := run(ctx, copyEnv(), "--git-dir="+dir, "rev-parse", "--verify", "--end-of-options", ref+"^{commit}")
	return err == nil && strings.TrimSpace(string(out)) == sha
}

// CloneOffline clones pinnedSHA strictly offline from mirrorKey's local bare
// mirror into r over file:// without SSH_AUTH_SOCK, sets r's origin to
// originURL, checks out branch, and verifies HEAD == pinnedSHA.
func (c Copies) CloneOffline(ctx context.Context, mirrorKey, originURL, branch, pinnedSHA string, r Repo) error {
	dir, release, err := c.lockOfflineCopy(ctx, mirrorKey)
	if err != nil {
		return err
	}
	defer release()
	return CloneOfflineFromDir(ctx, dir, originURL, branch, pinnedSHA, r)
}

// EnsureCommitOffline acquires mirrorKey's copy lock, hardens the mirror, and
// fetches commitSHA and its merge-base with currentBaseSHA into r strictly
// offline over file://.
func (c Copies) EnsureCommitOffline(ctx context.Context, mirrorKey, commitSHA, currentBaseSHA string, r Repo) error {
	dir, release, err := c.lockOfflineCopy(ctx, mirrorKey)
	if err != nil {
		return err
	}
	defer release()
	return r.EnsureCommitOffline(ctx, dir, commitSHA, currentBaseSHA)
}

// PrepareMergeOffline acquires mirrorKey's copy lock, hardens the mirror, and
// prepares a 3-way merge of baseSHA into headSHA strictly offline over file://.
func (c Copies) PrepareMergeOffline(ctx context.Context, mirrorKey, headSHA, baseSHA, diffDir string, protectedFn func(string) bool, r Repo) (MergePrep, error) {
	dir, release, err := c.lockOfflineCopy(ctx, mirrorKey)
	if err != nil {
		return MergePrep{}, err
	}
	defer release()
	return r.PrepareMergeOffline(ctx, dir, headSHA, baseSHA, diffDir, protectedFn)
}

// PrepareSeedMergeOffline acquires mirrorKey's copy lock, hardens the mirror,
// and prepares a seed 3-way merge strictly offline over file://.
func (c Copies) PrepareSeedMergeOffline(ctx context.Context, mirrorKey, seedCommitSHA, baseSHA, diffDir string, protectedFn func(string) bool, r Repo) (MergePrep, error) {
	dir, release, err := c.lockOfflineCopy(ctx, mirrorKey)
	if err != nil {
		return MergePrep{}, err
	}
	defer release()
	return r.PrepareSeedMergeOffline(ctx, dir, seedCommitSHA, baseSHA, diffDir, protectedFn)
}

func (c Copies) lockOfflineCopy(ctx context.Context, mirrorKey string) (string, func(), error) {
	if !ValidMirrorKey(mirrorKey) {
		return "", nil, fmt.Errorf("invalid mirror key %q", mirrorKey)
	}
	if err := c.ensureDir(); err != nil {
		return "", nil, err
	}
	release, err := lock.AcquireWait(ctx, c.Locks, "copy-"+mirrorKey)
	if err != nil {
		return "", nil, fmt.Errorf("mirror %s: %w", mirrorKey, err)
	}
	dir := filepath.Join(c.Dir, mirrorKey+".git")
	ok, err := isCopy(dir)
	if err != nil {
		release()
		return "", nil, err
	}
	if !ok {
		release()
		return "", nil, fmt.Errorf("mirror %s not found", mirrorKey)
	}
	if err := hardenCopy(dir); err != nil {
		release()
		return "", nil, err
	}
	return dir, release, nil
}

// CloneOfflineFromDir clones pinnedSHA from the local bare mirror bareDir into
// r over file:// without SSH_AUTH_SOCK, sets r's origin to originURL, checks
// out branch, and verifies HEAD == pinnedSHA.
func CloneOfflineFromDir(ctx context.Context, bareDir, originURL, branch, pinnedSHA string, r Repo) error {
	if strings.TrimSpace(originURL) == "" {
		return errors.New("origin URL is required")
	}
	if strings.TrimSpace(branch) == "" {
		return errors.New("branch is required")
	}
	if !objectName.MatchString(pinnedSHA) {
		return fmt.Errorf("invalid pinned SHA %q", pinnedSHA)
	}
	ok, err := isCopy(bareDir)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("mirror %s is not a valid bare copy", bareDir)
	}
	absBare, err := filepath.Abs(bareDir)
	if err != nil {
		return err
	}
	pinRef := pinnedCommitRef(pinnedSHA)
	if !commitMatchesRefDir(ctx, absBare, pinRef, pinnedSHA) {
		return fmt.Errorf("mirror does not hold pinned commit %s", pinnedSHA)
	}
	if _, err := run(ctx, copyEnv(), "init", "--quiet", "--template=", "--initial-branch="+branch, "--separate-git-dir="+r.GitDir, r.WorkTree); err != nil {
		return err
	}
	if _, err := r.git(ctx, "remote", "add", "origin", originURL); err != nil {
		return err
	}
	remoteRef := "refs/remotes/origin/" + branch
	fetchCmd := append(append([]string{"--git-dir=" + r.GitDir}, offlineFetchArgs...),
		"fetch", "--quiet", "--depth", "1", "--no-tags", "--no-recurse-submodules",
		"--upload-pack=git-upload-pack", "--", "file://"+absBare, "+"+pinRef+":"+remoteRef)
	if _, err := run(ctx, offlineFileEnv(), fetchCmd...); err != nil {
		return err
	}
	if _, err := r.git(ctx, "checkout", "--quiet", "-B", branch, remoteRef); err != nil {
		return err
	}
	if _, err := r.git(ctx, "config", "branch."+branch+".remote", "origin"); err != nil {
		return err
	}
	if _, err := r.git(ctx, "config", "branch."+branch+".merge", "refs/heads/"+branch); err != nil {
		return err
	}
	head, err := r.HeadSHA(ctx)
	if err != nil {
		return err
	}
	if head != pinnedSHA {
		return fmt.Errorf("offline clone holds %s, not pinned %s", head, pinnedSHA)
	}
	return nil
}

// CreateBundle writes a git bundle at dstPath containing the pinned commits in
// mirrorKey's bare copy and returns the sorted subset of shallow boundary SHAs
// reachable from those commits (nil when the mirror is not shallow).
func (c Copies) CreateBundle(ctx context.Context, mirrorKey string, commits []string, dstPath string) ([]string, error) {
	if !ValidMirrorKey(mirrorKey) {
		return nil, fmt.Errorf("invalid mirror key %q", mirrorKey)
	}
	unique, err := uniqueValidSHAs(commits)
	if err != nil {
		return nil, err
	}
	if len(unique) == 0 {
		return nil, errors.New("at least one commit SHA is required for bundle")
	}
	absDst, err := filepath.Abs(dstPath)
	if err != nil {
		return nil, err
	}
	dir, release, err := c.lockOfflineCopy(ctx, mirrorKey)
	if err != nil {
		return nil, err
	}
	defer release()

	refs := make([]string, 0, len(unique))
	for _, sha := range unique {
		ref := pinnedCommitRef(sha)
		if !commitMatchesRefDir(ctx, dir, ref, sha) {
			return nil, fmt.Errorf("mirror %s is missing pinned commit %s", mirrorKey, sha)
		}
		refs = append(refs, ref)
	}
	args := append([]string{"--git-dir=" + dir, "bundle", "create", "--quiet", absDst}, refs...)
	if _, err := run(ctx, copyEnv(), args...); err != nil {
		return nil, err
	}
	shallowRaw, err := os.ReadFile(filepath.Join(dir, "shallow"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	shallowSet := map[string]bool{}
	for _, s := range strings.Fields(string(shallowRaw)) {
		if objectName.MatchString(s) {
			shallowSet[s] = true
		}
	}
	if len(shallowSet) == 0 {
		return nil, nil
	}
	revArgs := append([]string{"--git-dir=" + dir, "rev-list"}, refs...)
	out, err := run(ctx, copyEnv(), revArgs...)
	if err != nil {
		return nil, err
	}
	var boundaries []string
	seen := map[string]bool{}
	for _, oid := range strings.Fields(string(out)) {
		if shallowSet[oid] && !seen[oid] {
			seen[oid] = true
			boundaries = append(boundaries, oid)
		}
	}
	slices.Sort(boundaries)
	return boundaries, nil
}

// UnpackBundle initializes a fresh hardened bare repository at dstDir, unpacks
// bundlePath into it, writes shallowSHAs to dstDir/shallow when present, and
// restores only validated refs/agy/commits/<sha> references.
func UnpackBundle(ctx context.Context, bundlePath string, shallowSHAs []string, dstDir string) error {
	uniqueShallow, err := uniqueValidSHAs(shallowSHAs)
	if err != nil {
		return fmt.Errorf("invalid shallow boundary SHA: %w", err)
	}
	absBundle, err := filepath.Abs(bundlePath)
	if err != nil {
		return err
	}
	if err := os.RemoveAll(dstDir); err != nil {
		return err
	}
	if err := prepare(ctx, dstDir); err != nil {
		return err
	}
	out, err := run(ctx, copyEnv(), "--git-dir="+dstDir, "bundle", "unbundle", absBundle)
	if err != nil {
		return err
	}
	if len(uniqueShallow) > 0 {
		var present []string
		for _, sha := range uniqueShallow {
			kind, err := run(ctx, copyEnv(), "--git-dir="+dstDir, "cat-file", "-t", sha)
			if err == nil && strings.TrimSpace(string(kind)) == "commit" {
				present = append(present, sha)
			}
		}
		if len(present) > 0 {
			content := strings.Join(present, "\n") + "\n"
			if err := os.WriteFile(filepath.Join(dstDir, "shallow"), []byte(content), layout.FileMode); err != nil {
				return err
			}
		}
	}
	restored := 0
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 {
			continue
		}
		oid, ref := fields[0], fields[1]
		if !objectName.MatchString(oid) || ref != pinnedCommitRef(oid) {
			continue
		}
		if err := pinCommitDir(ctx, dstDir, oid); err != nil {
			return err
		}
		restored++
	}
	if restored == 0 {
		return errors.New("bundle contained no pinned commits")
	}
	return nil
}

func uniqueValidSHAs(commits []string) ([]string, error) {
	seen := map[string]bool{}
	var out []string
	for _, sha := range commits {
		sha = strings.TrimSpace(sha)
		if sha == "" {
			continue
		}
		if !objectName.MatchString(sha) {
			return nil, fmt.Errorf("invalid commit SHA %q", sha)
		}
		if !seen[sha] {
			seen[sha] = true
			out = append(out, sha)
		}
	}
	return out, nil
}
