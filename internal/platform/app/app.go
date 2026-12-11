// Package app holds the GitHub account registry, global defaults, sessions that
// act as a logged-in owner on bound repositories, and credential-path guards
// that keep every account's login and repository cache out of the agent's reach.
package app

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"unicode"

	"github.com/jkjamies/agy-sdlc/internal/platform/ghname"
	"github.com/jkjamies/agy-sdlc/internal/platform/githubauth"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/secretscan"
)

// Auth modes for GitHub access.
const (
	AuthApp   = "app"
	AuthToken = "token"
)

// DefaultCapLabel is the default pull request handoff label when cap_label is omitted.
const DefaultCapLabel = "needs-human"

// Defaults holds global GitHub defaults stored in ~/.agy-sdlc/github-app.json
// and inherited by every account under accounts/<id>.json unless overridden.
type Defaults struct {
	// ReviewBots are bot reviewers whose threads count too, such as "coderabbitai[bot]".
	ReviewBots []string `json:"review_bots,omitempty"`
	MaxRounds  int      `json:"max_rounds,omitempty"` // fix rounds per pull request before a person takes over; default DefaultMaxRounds
	CapLabel   string   `json:"cap_label,omitempty"`  // default DefaultCapLabel
}

// Config is the resolved GitHub configuration for one bound account, formed by
// merging global Defaults with one Account from accounts/<id>.json. It holds
// no secret: credentials live in the account's login file.
type Config struct {
	// AccountID is the account's filename-safe identifier from accounts/<id>.json.
	AccountID string `json:"id,omitempty"`
	// AuthMode is how the owner authenticates to GitHub: "app" (default,
	// through a GitHub App's device flow) or "token" (a personal access
	// token saved in the login file).
	AuthMode string `json:"auth_mode,omitempty"`
	ClientID string `json:"client_id,omitempty"`
	// Login is the owner's GitHub login file; a leading ~/ is expanded.
	// DefaultLoginFor(AccountID) (or DefaultLogin when AccountID is empty) when empty.
	Login string `json:"login,omitempty"`
	// Owner is the person the agent works for, and acts as: the login must
	// be theirs. Their threads count, and their new review restarts the
	// round count.
	Owner string `json:"owner"`
	// ReviewBots are bot reviewers whose threads count too, such as "coderabbitai[bot]".
	ReviewBots []string `json:"review_bots"`
	MaxRounds  int      `json:"max_rounds,omitempty"` // fix rounds per pull request before a person takes over; default DefaultMaxRounds
	CapLabel   string   `json:"cap_label,omitempty"`  // default DefaultCapLabel
	// CommitAuthor is whom the agent's commits name as their author: "bot",
	// the App's bot, with the owner as committer, or "owner", with the bot
	// credited in a Co-authored-by line, for repositories whose push rules
	// accept only people's addresses. Default "bot" in app mode, "owner" in
	// token mode.
	CommitAuthor string `json:"commit_author,omitempty"`
	API          string `json:"api,omitempty"` // default https://api.github.com
	Web          string `json:"web,omitempty"` // where people log in; default https://github.com
}

// IsTokenAuth reports whether c uses a personal access token rather than a
// GitHub App.
func (c Config) IsTokenAuth() bool {
	return c.AuthMode == AuthToken
}

// DefaultLogin is the fallback login file path when no account ID is set.
const DefaultLogin = "~/" + layout.HomeDirName + "/secrets/github-user.json"

// DefaultLoginFor returns the default login file path for accountID.
func DefaultLoginFor(accountID string) string {
	if accountID == "" {
		return DefaultLogin
	}
	return "~/" + layout.HomeDirName + "/secrets/github-user-" + accountID + ".json"
}

// DefaultMaxRounds is the default cap on autonomous PR fix rounds before
// handing off to the owner.
const DefaultMaxRounds = 5

// Bounds for MaxRounds, the cap on autonomous pull request fix rounds.
const (
	MinMaxRounds = 1
	MaxMaxRounds = 15
)

// LoginPath is the login file for c, with a leading ~/ expanded.
func (c Config) LoginPath() string {
	if c.Login == "" {
		return ExpandHome(DefaultLoginFor(c.AccountID))
	}
	return ExpandHome(c.Login)
}

// LoadDefaults reads the global GitHub defaults at path, with defaults applied.
func LoadDefaults(path string) (Defaults, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return Defaults{}, fmt.Errorf("read %s: %w", path, err)
	}
	return ParseDefaults(b, path)
}

// ParseDefaults reads a global defaults JSON payload b, naming path in errors.
func ParseDefaults(b []byte, path string) (Defaults, error) {
	if found := secretscan.Found(string(b)); len(found) > 0 {
		return Defaults{}, fmt.Errorf("%s holds what looks like a credential (%s)", path, strings.Join(found, ", "))
	}
	var d Defaults
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&d); err != nil {
		return Defaults{}, fmt.Errorf("parse %s: %w", path, err)
	}
	if dec.More() {
		return Defaults{}, fmt.Errorf("parse %s: more than one JSON value", path)
	}
	if d.MaxRounds == 0 {
		d.MaxRounds = DefaultMaxRounds
	}
	if d.CapLabel == "" {
		d.CapLabel = DefaultCapLabel
	}
	var errs []error
	if d.MaxRounds < MinMaxRounds || d.MaxRounds > MaxMaxRounds {
		errs = append(errs, fmt.Errorf("max_rounds %d must be between %d and %d", d.MaxRounds, MinMaxRounds, MaxMaxRounds))
	}
	if err := checkLabel(d.CapLabel); err != nil {
		errs = append(errs, fmt.Errorf("cap_label %w", err))
	}
	for _, bot := range d.ReviewBots {
		if err := checkReviewBot(bot); err != nil {
			errs = append(errs, fmt.Errorf("review_bots: %w", err))
		}
	}
	return d, errors.Join(errs...)
}

func checkLabel(s string) error {
	if strings.TrimSpace(s) == "" || strings.ContainsFunc(s, unicode.IsControl) {
		return errors.New("must be a non-empty single line")
	}
	if found := secretscan.Found(s); len(found) > 0 {
		return fmt.Errorf("matched credential rule %s", found[0])
	}
	return nil
}

func checkReviewBot(s string) error {
	if s == "" || !ghname.IsLogin(strings.TrimSuffix(s, "[bot]")) {
		return errors.New("bot login must be a valid GitHub login")
	}
	if found := secretscan.Found(s); len(found) > 0 {
		return fmt.Errorf("matched credential rule %s", found[0])
	}
	return nil
}

// ErrNoClientID is LoginAppFor's error for an app-mode account with no client
// ID, which a device-flow login needs and a personal access token doesn't.
var ErrNoClientID = errors.New("no client_id")

// GitHubApp is where c logs in, and through which App.
func (c Config) GitHubApp() githubauth.App {
	return githubauth.App{ClientID: c.ClientID, Web: c.Web, API: c.API}
}

// secureURL refuses an address a login would send codes and tokens to in
// the clear. Plain http is allowed only on this machine's loopback, where
// nothing crosses a network. An empty address means GitHub's own.
func secureURL(raw string) error {
	if raw == "" {
		return nil
	}
	if found := secretscan.Found(raw); len(found) > 0 {
		return fmt.Errorf("matched credential rule %s", found[0])
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return errors.New("must be a valid URL")
	}
	switch h := u.Hostname(); {
	case u.Scheme == "https":
		return nil
	case u.Scheme == "http" && (h == "localhost" || net.ParseIP(h).IsLoopback()):
		return nil
	}
	return errors.New("must use https")
}

// ReadableSecret returns a GitHub credential or token repository cache of the
// owner's that this user can read, if any. It checks the paths it is told of,
// every account login configured under accounts/*.json beside appPath (where ~
// means the home of whoever owns the config), any github-user*.json files in
// the secrets folder, and each login's adjacent token-repos cache. The worker's
// checks run code the agent wrote as this user, so a credential this user can
// read is one that code can read.
func ReadableSecret(appPath string, also ...string) (string, bool) {
	for _, p := range SecretPaths(appPath, also...) {
		if f, err := os.Open(p); err == nil {
			f.Close()
			return p, true
		}
	}
	return "", false
}

// SecretPaths are where the owner's account logins and their repository caches
// may be: every login path ReadableSecret looks at, plus each login's adjacent
// token-repos cache. The Seatbelt sandbox for the repo's checks denies them all.
func SecretPaths(appPath string, also ...string) []string {
	logins := loginPaths(appPath, also...)
	out := make([]string, 0, len(logins)*2)
	seen := make(map[string]bool, len(logins)*2)
	add := func(p string) {
		if p == "" || seen[p] {
			return
		}
		seen[p] = true
		out = append(out, p)
	}
	for _, p := range logins {
		add(p)
		add(RepoCachePathFor(p))
	}
	return out
}

func loginPaths(appPath string, also ...string) []string {
	var candidates []string
	seen := map[string]bool{}
	add := func(p string) {
		if p == "" {
			return
		}
		p = filepath.Clean(p)
		if seen[p] {
			return
		}
		seen[p] = true
		candidates = append(candidates, p)
	}
	for _, p := range also {
		if p != "" {
			add(ExpandHome(p))
		}
	}
	userHome, _ := os.UserHomeDir()
	type defaultEntry struct {
		id   string
		home string
	}
	var defaultIDs []defaultEntry
	if appPath != "" {
		dir := AccountsDir(appPath)
		if info, err := os.Lstat(dir); err == nil && info.IsDir() && info.Mode()&os.ModeSymlink == 0 {
			if entries, err := os.ReadDir(dir); err == nil {
				for _, en := range entries {
					if !strings.HasSuffix(en.Name(), ".json") || strings.HasPrefix(en.Name(), ".") {
						continue
					}
					acctPath := filepath.Join(dir, en.Name())
					fi, err := os.Lstat(acctPath)
					if err != nil || !fi.Mode().IsRegular() {
						continue
					}
					home := ownerHome(acctPath)
					fileID := strings.TrimSuffix(en.Name(), ".json")
					if b, err := os.ReadFile(acctPath); err == nil {
						var partial struct {
							ID    string `json:"id"`
							Login string `json:"login"`
						}
						if json.Unmarshal(b, &partial) == nil {
							if partial.Login != "" {
								add(expandFor(partial.Login, home))
								add(ExpandHome(partial.Login))
							}
							if partial.ID != "" && ValidAccountID(partial.ID) {
								defaultIDs = append(defaultIDs, defaultEntry{partial.ID, home})
							}
						}
					}
					if ValidAccountID(fileID) {
						defaultIDs = append(defaultIDs, defaultEntry{fileID, home})
					}
				}
			}
		}
	}
	for _, d := range defaultIDs {
		def := DefaultLoginFor(d.id)
		add(ExpandHome(def))
		add(expandFor(def, d.home))
	}
	addSecretsDirLogins(userHome, add)
	if appPath != "" {
		if oh := ownerHome(appPath); oh != "" && oh != userHome {
			addSecretsDirLogins(oh, add)
		}
	}
	add(ExpandHome(DefaultLogin))
	return candidates
}

func addSecretsDirLogins(home string, add func(string)) {
	if home == "" {
		return
	}
	secretsDir := filepath.Join(home, layout.HomeDirName, "secrets")
	entries, err := os.ReadDir(secretsDir)
	if err != nil {
		return
	}
	for _, en := range entries {
		name := en.Name()
		if !strings.HasSuffix(name, ".json") {
			continue
		}
		if name == "github-user.json" || strings.HasPrefix(name, "github-user-") {
			add(filepath.Join(secretsDir, name))
		}
	}
}

// ownerHome is the home directory of whoever owns path, or this user's if
// that can't be told.
func ownerHome(path string) string {
	if info, err := os.Stat(path); err == nil {
		if st, ok := info.Sys().(*syscall.Stat_t); ok {
			if u, err := user.LookupId(strconv.FormatUint(uint64(st.Uid), 10)); err == nil && u.HomeDir != "" {
				return u.HomeDir
			}
		}
	}
	home, _ := os.UserHomeDir()
	return home
}

// expandFor expands a leading ~/ to home.
func expandFor(p, home string) string {
	if rest, ok := strings.CutPrefix(p, "~/"); ok && home != "" {
		return filepath.Join(home, rest)
	}
	return p
}

var (
	githubURL      = regexp.MustCompile(`^(?:git@github\.com:|https://github\.com/|ssh://git@github\.com/)([A-Za-z0-9][A-Za-z0-9_.-]*)/([A-Za-z0-9][A-Za-z0-9_.-]*?)(?:\.git)?/?$`)
	repoSegPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)
)

// HTTPSCloneURL builds a credential-free HTTPS clone URL for owner/repo under
// web (defaulting to https://github.com when web is empty).
func HTTPSCloneURL(web, owner, repo string) string {
	base := strings.TrimRight(strings.TrimSpace(web), "/")
	if base == "" {
		base = "https://github.com"
	}
	return base + "/" + owner + "/" + repo + ".git"
}

// GitHubRepo reads the owner and name from a github.com clone URL.
func GitHubRepo(cloneURL string) (owner, repo string, err error) {
	m := githubURL.FindStringSubmatch(cloneURL)
	if m == nil {
		return "", "", fmt.Errorf("clone_url %q is not a github.com repo", cloneURL)
	}
	return m[1], m[2], nil
}

// GitHubRepoFor resolves owner and repo from fullName and/or cloneURL against
// github.com or web's host. When both fullName and a remote cloneURL are
// present, they must identify the same repository.
func GitHubRepoFor(fullName, cloneURL, web string) (owner, repo string, err error) {
	var fnOwner, fnRepo string
	if fn := strings.TrimSpace(fullName); fn != "" {
		o, r, ok := strings.Cut(fn, "/")
		if !ok || strings.Contains(r, "/") || !repoSegPattern.MatchString(o) || !repoSegPattern.MatchString(r) {
			return "", "", fmt.Errorf("full_name %q is not OWNER/REPO", fullName)
		}
		fnOwner, fnRepo = o, r
	}
	var urlOwner, urlRepo string
	var hasURLRepo bool
	if cloneURL != "" {
		if o, r, gerr := GitHubRepo(cloneURL); gerr == nil {
			urlOwner, urlRepo, hasURLRepo = o, r, true
		} else if o, r, ok := parseHostCloneURL(cloneURL, web); ok {
			urlOwner, urlRepo, hasURLRepo = o, r, true
		}
	}
	if fnOwner != "" {
		if !hasURLRepo && cloneURL != "" {
			urlOwner, urlRepo, hasURLRepo = parseAnyRemoteOwnerRepo(cloneURL)
		}
		if hasURLRepo && (!strings.EqualFold(fnOwner, urlOwner) || !strings.EqualFold(fnRepo, urlRepo)) {
			return "", "", fmt.Errorf("full_name %q does not match clone_url repository %s/%s", fullName, urlOwner, urlRepo)
		}
		return fnOwner, fnRepo, nil
	}
	if hasURLRepo {
		return urlOwner, urlRepo, nil
	}
	return "", "", fmt.Errorf("clone_url %q is not a supported GitHub repo", cloneURL)
}

func parseAnyRemoteOwnerRepo(cloneURL string) (string, string, bool) {
	cloneURL = strings.TrimSpace(cloneURL)
	if cloneURL == "" {
		return "", "", false
	}
	if rest, ok := strings.CutPrefix(cloneURL, "git@"); ok {
		_, pathPart, ok := strings.Cut(rest, ":")
		if !ok {
			return "", "", false
		}
		return splitOwnerRepoPath(pathPart)
	}
	cu, err := url.Parse(cloneURL)
	if err != nil || cu.Hostname() == "" {
		return "", "", false
	}
	switch strings.ToLower(cu.Scheme) {
	case "https", "http", "ssh":
		return splitOwnerRepoPath(cu.Path)
	default:
		return "", "", false
	}
}

func normalizedHTTPOrigin(raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.ContainsFunc(raw, func(r rune) bool { return r <= 0x20 || r == 0x7f }) {
		return "", false
	}
	u, err := url.Parse(raw)
	if err != nil || u.User != nil {
		return "", false
	}
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return "", false
	}
	switch scheme {
	case "https":
	case "http":
		if host != "localhost" {
			ip := net.ParseIP(host)
			if ip == nil || !ip.IsLoopback() {
				return "", false
			}
		}
	default:
		return "", false
	}
	port := u.Port()
	if (scheme == "https" && port == "443") || (scheme == "http" && port == "80") {
		port = ""
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if port != "" {
		return scheme + "://" + host + ":" + port, true
	}
	return scheme + "://" + host, true
}

func parseHostCloneURL(cloneURL, web string) (string, string, bool) {
	cloneURL = strings.TrimSpace(cloneURL)
	if cloneURL == "" {
		return "", "", false
	}
	web = strings.TrimSpace(web)
	hasWeb := web != ""
	if !hasWeb {
		web = "https://github.com"
	}
	wu, err := url.Parse(web)
	if err != nil || wu.Hostname() == "" {
		return "", "", false
	}
	webHostname := strings.ToLower(wu.Hostname())
	if rest, ok := strings.CutPrefix(cloneURL, "git@"); ok {
		if !hasWeb {
			return "", "", false
		}
		host, pathPart, ok := strings.Cut(rest, ":")
		if !ok || !strings.EqualFold(host, webHostname) {
			return "", "", false
		}
		return splitOwnerRepoPath(pathPart)
	}
	cu, err := url.Parse(cloneURL)
	if err != nil {
		return "", "", false
	}
	switch strings.ToLower(cu.Scheme) {
	case "https", "http":
		webOrig, ok1 := normalizedHTTPOrigin(web)
		cloneOrig, ok2 := normalizedHTTPOrigin(cloneURL)
		if !ok1 || !ok2 || cloneOrig != webOrig {
			return "", "", false
		}
		return splitOwnerRepoPath(cu.Path)
	case "ssh":
		if !hasWeb || strings.ToLower(cu.Hostname()) != webHostname {
			return "", "", false
		}
		return splitOwnerRepoPath(cu.Path)
	default:
		return "", "", false
	}
}

func splitOwnerRepoPath(raw string) (string, string, bool) {
	p := strings.Trim(raw, "/")
	p = strings.TrimSuffix(p, ".git")
	o, r, ok := strings.Cut(p, "/")
	if !ok || strings.Contains(r, "/") || !repoSegPattern.MatchString(o) || !repoSegPattern.MatchString(r) {
		return "", "", false
	}
	return o, r, true
}

// ExpandHome is p with a leading ~/ for the home folder, as configs write
// a path in it; any other path is as it was.
func ExpandHome(p string) string {
	if rest, ok := strings.CutPrefix(p, "~/"); ok {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, rest)
		}
	}
	return p
}
