// Package app is the GitHub App people log in through, and the person the
// framework works for: the App config, a session that acts as the
// logged-in owner on one repo, and the guard that keeps the owner's login
// out of the agent's reach.
package app

import (
	"context"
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

	"github.com/jkjamies/agy-sdlc/internal/ghname"
	"github.com/jkjamies/agy-sdlc/internal/githubapp"
	"github.com/jkjamies/agy-sdlc/internal/githubauth"
	"github.com/jkjamies/agy-sdlc/internal/publish"
)

// Config is the GitHub App people log in through, and the person the
// framework works for. It lives outside any repo, at
// ~/.agy-sdlc/github-app.json by default. It holds no secret: the client ID
// is public, and the login has a file of its own.
type Config struct {
	ClientID string `json:"client_id"`
	// Login is the owner's GitHub login, from agy-orchestrator login; a
	// leading ~/ is expanded. DefaultLogin when empty.
	Login string `json:"login,omitempty"`
	// Owner is the person the agent works for, and acts as: the login must
	// be theirs. Their threads count, and their new review restarts the
	// round count.
	Owner string `json:"owner"`
	// ReviewBots are bot reviewers whose threads count too, such as "coderabbitai[bot]".
	ReviewBots []string `json:"review_bots"`
	MaxRounds  int      `json:"max_rounds,omitempty"` // fix rounds per pull request before a person takes over; default 3
	CapLabel   string   `json:"cap_label,omitempty"`  // default "needs-human"
	// CommitAuthor is whom the agent's commits name as their author: "bot",
	// the App's bot, with the owner as committer, or "owner", with the bot
	// credited in a Co-authored-by line, for repositories whose push rules
	// accept only people's addresses. Default "bot".
	CommitAuthor string `json:"commit_author,omitempty"`
	API          string `json:"api,omitempty"` // default https://api.github.com
	Web          string `json:"web,omitempty"` // where people log in; default https://github.com
}

// DefaultLogin is where agy-orchestrator login keeps the owner's login.
const DefaultLogin = "~/.agy-sdlc/secrets/github-user.json"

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
	if c.MaxRounds == 0 {
		c.MaxRounds = 3
	}
	if c.CapLabel == "" {
		c.CapLabel = "needs-human"
	}
	if c.CommitAuthor == "" {
		c.CommitAuthor = "bot"
	}
	var errs []error
	if c.ClientID == "" || c.Owner == "" {
		errs = append(errs, errors.New("client_id and owner are required"))
	}
	if c.Owner != "" && !ghname.IsLogin(c.Owner) {
		errs = append(errs, fmt.Errorf("owner %q isn't a GitHub login", c.Owner))
	}
	if c.MaxRounds < 1 || c.MaxRounds > 10 {
		errs = append(errs, fmt.Errorf("max_rounds %d must be between 1 and 10", c.MaxRounds))
	}
	if c.CommitAuthor != "bot" && c.CommitAuthor != "owner" {
		errs = append(errs, fmt.Errorf("commit_author %q must be bot or owner", c.CommitAuthor))
	}
	for name, u := range map[string]string{"web": c.Web, "api": c.API} {
		if err := secureURL(u); err != nil {
			errs = append(errs, fmt.Errorf("%s %w", name, err))
		}
	}
	return c, errors.Join(errs...)
}

// LoginApp reads what logging in needs from the App config at path: the
// App's client ID, which is public, where GitHub is, and the login file it
// names. Nothing else in the config is checked, so a login can come before
// the rest is set.
func LoginApp(path string) (githubauth.App, string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return githubauth.App{}, "", fmt.Errorf("read the App config: %w", err)
	}
	var c Config
	if err := json.Unmarshal(b, &c); err != nil {
		return githubauth.App{}, "", fmt.Errorf("parse %s: %w", path, err)
	}
	if c.ClientID == "" {
		return githubauth.App{}, "", fmt.Errorf("%s has no client_id", path)
	}
	for name, u := range map[string]string{"web": c.Web, "api": c.API} {
		if err := secureURL(u); err != nil {
			return githubauth.App{}, "", fmt.Errorf("%s: %s %w", path, name, err)
		}
	}
	return githubauth.App{ClientID: c.ClientID, Web: c.Web, API: c.API}, c.LoginPath(), nil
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
		return fmt.Errorf("%q is not a URL", raw)
	}
	switch h := u.Hostname(); {
	case u.Scheme == "https":
		return nil
	case u.Scheme == "http" && (h == "localhost" || net.ParseIP(h).IsLoopback()):
		return nil
	}
	return fmt.Errorf("%q must be https", raw)
}

// Session is the owner acting through the App, with their login. Unlike an
// App's installation token, a login can't be limited to one repo: it
// reaches every repo the App is installed on that the owner can.
type Session struct {
	cfg Config
	src githubauth.Source
}

// NewSession is a session for the App config c: the owner's login, renewed
// as it is due, through the App.
func NewSession(c Config) Session {
	a := githubauth.App{ClientID: c.ClientID, Web: c.Web, API: c.API}
	return Session{cfg: c, src: githubauth.Source{App: a, Store: githubauth.Store{Path: c.LoginPath()}}}
}

// Client returns a client that acts as the owner, and its token, for git.
// The login must be the owner's: anyone else's would act as them instead.
func (s Session) Client(ctx context.Context) (githubapp.Client, string, error) {
	tok, err := s.src.Token(ctx)
	if err != nil {
		return githubapp.Client{}, "", err
	}
	me, err := s.Me()
	if err != nil {
		return githubapp.Client{}, "", err
	}
	if !strings.EqualFold(me.Login, s.cfg.Owner) {
		return githubapp.Client{}, "", fmt.Errorf("the GitHub login is %s's, but the App config's owner is %s: log in as %s",
			me.Login, s.cfg.Owner, s.cfg.Owner)
	}
	return githubapp.Client{Auth: "Bearer " + tok, API: s.cfg.API}, tok, nil
}

// Me is the owner, as the login records them.
func (s Session) Me() (publish.Account, error) {
	t, err := s.src.Store.Load()
	if err != nil {
		return publish.Account{}, err
	}
	return publish.Account{Login: t.Login, ID: t.ID}, nil
}

// Bot finds the App's bot account, which authors the agent's commits.
func (s Session) Bot(ctx context.Context, client githubapp.Client) (publish.Account, error) {
	return publish.BotFor(ctx, client)
}

// CommitAuthor is whom the agent's commits name as their author: "bot" or
// "owner".
func (s Session) CommitAuthor() string { return s.cfg.CommitAuthor }

// ReadableSecret returns a GitHub credential of the owner's that this user
// can read, if any: their login. It looks at the paths it is told of, such
// as the owner's when the worker runs as another user; at the one the App
// config names, where ~ means the home of whoever owns the config, not this
// user's; and at the default in this user's home. The worker's checks run
// code the agent wrote as this user, so a credential this user can read is
// one that code can read.
func ReadableSecret(appPath string, also ...string) (string, bool) {
	for _, p := range SecretPaths(appPath, also...) {
		if f, err := os.Open(p); err == nil {
			f.Close()
			return p, true
		}
	}
	return "", false
}

// SecretPaths are where the owner's login may be, as ReadableSecret looks
// for it: the paths it is told of, the one the App config names, and the
// default. The Seatbelt sandbox for the repo's checks denies them all.
func SecretPaths(appPath string, also ...string) []string {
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
