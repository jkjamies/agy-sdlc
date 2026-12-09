// Package app is the GitHub App people log in through, and the person the
// framework works for: the App config, a session that acts as the
// logged-in owner on one repo, and the guard that keeps the owner's login
// out of the agent's reach.
package app

import (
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

// Config is the GitHub App people log in through, and the person the
// framework works for. It lives outside any repo, at
// ~/.agy-sdlc/github-app.json by default. It holds no secret: the client ID
// is public, and the login has a file of its own.
type Config struct {
	// AuthMode is how the owner authenticates to GitHub: "app" (default,
	// through a GitHub App's device flow) or "token" (a personal access
	// token saved in the login file).
	AuthMode string `json:"auth_mode,omitempty"`
	ClientID string `json:"client_id,omitempty"`
	// Login is the owner's GitHub login, from agy-orchestrator login; a
	// leading ~/ is expanded. DefaultLogin when empty.
	Login string `json:"login,omitempty"`
	// Owner is the person the agent works for, and acts as: the login must
	// be theirs. Their threads count, and their new review restarts the
	// round count.
	Owner string `json:"owner"`
	// ReviewBots are bot reviewers whose threads count too, such as "coderabbitai[bot]".
	ReviewBots []string `json:"review_bots"`
	MaxRounds  int      `json:"max_rounds,omitempty"` // fix rounds per pull request before a person takes over; default DefaultMaxRounds
	CapLabel   string   `json:"cap_label,omitempty"`  // default "needs-human"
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

// DefaultLogin is where agy-orchestrator login keeps the owner's login.
const DefaultLogin = "~/" + layout.HomeDirName + "/secrets/github-user.json"

// DefaultMaxRounds is the default cap on autonomous PR fix rounds before
// handing off to the owner.
const DefaultMaxRounds = 5

// Bounds for Config.MaxRounds, the cap on autonomous pull request fix rounds.
const (
	MinMaxRounds = 1
	MaxMaxRounds = 15
)

// LoginPath is the login file, with a leading ~/ expanded.
func (c Config) LoginPath() string {
	if c.Login == "" {
		return ExpandHome(DefaultLogin)
	}
	return ExpandHome(c.Login)
}

// LoginFile is the login file the App config at path names, or
// DefaultLogin when it names none or there is no config. It needs nothing
// else from the config, so logging out works with one that is incomplete.
// A config that can't be read or parsed is an error: it may name a file of
// its own, and falling back on the default would act on the wrong one.
func LoginFile(path string) (string, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return ExpandHome(DefaultLogin), nil
	}
	if err != nil {
		return "", fmt.Errorf("read the App config: %w", err)
	}
	var c Config
	if err := json.Unmarshal(b, &c); err != nil {
		return "", fmt.Errorf("parse %s: %w", path, err)
	}
	return c.LoginPath(), nil
}

// Load reads the App config at path, with its defaults, and checks it.
func Load(path string) (Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return Config{}, fmt.Errorf("read the App config: %w", err)
	}
	return Parse(b, path)
}

// Parse reads an App config's JSON, b, as Load does the file at path, which
// names it in errors.
func Parse(b []byte, path string) (Config, error) {
	var c Config
	if err := json.Unmarshal(b, &c); err != nil {
		return Config{}, fmt.Errorf("parse %s: %w", path, err)
	}
	if c.AuthMode == "" {
		c.AuthMode = AuthApp
	}
	if c.MaxRounds == 0 {
		c.MaxRounds = DefaultMaxRounds
	}
	if c.CapLabel == "" {
		c.CapLabel = "needs-human"
	}
	if c.CommitAuthor == "" {
		if c.AuthMode == AuthToken {
			c.CommitAuthor = "owner"
		} else {
			c.CommitAuthor = "bot"
		}
	}
	var errs []error
	if c.AuthMode != AuthApp && c.AuthMode != AuthToken {
		errs = append(errs, errors.New("auth_mode must be app or token"))
	}
	if c.AuthMode == AuthApp && (c.ClientID == "" || c.Owner == "") {
		errs = append(errs, errors.New("client_id and owner are required"))
	} else if c.AuthMode == AuthToken && c.Owner == "" {
		errs = append(errs, errors.New("owner is required"))
	}
	if c.ClientID != "" && (strings.TrimSpace(c.ClientID) != c.ClientID || strings.ContainsAny(c.ClientID, " \"\\/") || githubauth.IsFineGrainedToken(c.ClientID) || len(secretscan.Found(c.ClientID)) > 0) {
		errs = append(errs, errors.New("client_id isn't a valid GitHub App client ID"))
	}
	if c.Owner != "" && (!ghname.IsLogin(c.Owner) || len(secretscan.Found(c.Owner)) > 0) {
		errs = append(errs, errors.New("owner isn't a GitHub login"))
	}
	if c.MaxRounds < MinMaxRounds || c.MaxRounds > MaxMaxRounds {
		errs = append(errs, fmt.Errorf("max_rounds %d must be between %d and %d", c.MaxRounds, MinMaxRounds, MaxMaxRounds))
	}
	if c.CommitAuthor != "bot" && c.CommitAuthor != "owner" {
		errs = append(errs, errors.New("commit_author must be bot or owner"))
	}
	for name, u := range map[string]string{"web": c.Web, "api": c.API} {
		if err := secureURL(u); err != nil {
			errs = append(errs, fmt.Errorf("%s %w", name, err))
		}
	}
	return c, errors.Join(errs...)
}

// ErrNoClientID is LoginApp's error for an app-mode config with no client
// ID, which a device-flow login needs and a personal access token doesn't.
var ErrNoClientID = errors.New("no client_id")

// GitHubApp is where c logs in, and through which App.
func (c Config) GitHubApp() githubauth.App {
	return githubauth.App{ClientID: c.ClientID, Web: c.Web, API: c.API}
}

// LoginApp reads what logging in needs from the App config at path: the
// App's client ID, which is public, where GitHub is, and the login file it
// names. Nothing else in the config is checked, so a login can come before
// the rest is set. With ErrNoClientID, it still returns the rest.
func LoginApp(path string) (githubauth.App, string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return githubauth.App{}, "", fmt.Errorf("read the App config: %w", err)
	}
	var c Config
	if err := json.Unmarshal(b, &c); err != nil {
		return githubauth.App{}, "", fmt.Errorf("parse %s: %w", path, err)
	}
	for name, u := range map[string]string{"web": c.Web, "api": c.API} {
		if err := secureURL(u); err != nil {
			return githubauth.App{}, "", fmt.Errorf("%s: %s %w", path, name, err)
		}
	}
	if c.AuthMode != AuthToken && c.ClientID == "" {
		return c.GitHubApp(), c.LoginPath(), fmt.Errorf("%s has %w", path, ErrNoClientID)
	}
	return c.GitHubApp(), c.LoginPath(), nil
}

// secureURL refuses an address a login would send codes and tokens to in
// the clear. Plain http is allowed only on this machine's loopback, where
// nothing crosses a network. An empty address means GitHub's own.
func secureURL(raw string) error {
	if raw == "" {
		return nil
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

// ReadableSecret returns a GitHub credential of the owner's that this user
// can read, if any: their login. It looks at the paths it is told of, such
// as the owner's when the worker runs as another user; at the one the App
// config names, where ~ means the home of whoever owns the config, not this
// user's; and at the default in this user's home. The worker's checks run
// code the agent wrote as this user, so a credential this user can read is
// one that code can read.
func ReadableSecret(appPath string, also ...string) (string, bool) {
	for _, p := range loginPaths(appPath, also...) {
		if f, err := os.Open(p); err == nil {
			f.Close()
			return p, true
		}
	}
	return "", false
}

// SecretPaths are where the owner's login and its repository cache may be:
// the paths ReadableSecret looks at, plus each login's adjacent repository
// cache. The Seatbelt sandbox for the repo's checks denies them all.
func SecretPaths(appPath string, also ...string) []string {
	logins := loginPaths(appPath, also...)
	out := make([]string, 0, len(logins)*2)
	for _, p := range logins {
		out = append(out, p, RepoCachePathFor(p))
	}
	return out
}

func loginPaths(appPath string, also ...string) []string {
	var candidates []string
	for _, p := range also {
		if p != "" {
			candidates = append(candidates, ExpandHome(p))
		}
	}
	if b, err := os.ReadFile(appPath); err == nil {
		var c struct {
			Login string `json:"login"`
		}
		if json.Unmarshal(b, &c) == nil {
			login := c.Login
			if login == "" {
				login = DefaultLogin
			}
			candidates = append(candidates, expandFor(login, ownerHome(appPath)))
		}
	}
	return append(candidates, ExpandHome(DefaultLogin))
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

var githubURL = regexp.MustCompile(`^(?:git@github\.com:|https://github\.com/|ssh://git@github\.com/)([A-Za-z0-9][A-Za-z0-9_.-]*)/([A-Za-z0-9][A-Za-z0-9_.-]*?)(?:\.git)?/?$`)

// GitHubRepo reads the owner and name from a github.com clone URL.
func GitHubRepo(cloneURL string) (owner, repo string, err error) {
	m := githubURL.FindStringSubmatch(cloneURL)
	if m == nil {
		return "", "", fmt.Errorf("clone_url %q is not a github.com repo", cloneURL)
	}
	return m[1], m[2], nil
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
