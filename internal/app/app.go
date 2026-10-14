// Package app is the GitHub App the framework acts as, and the person it
// works for: the App config, a session that mints installation tokens for
// one repo, and the checks that keep the App's key out of the agent's reach.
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

	"github.com/jkjamies/agy-sdlc/internal/githubapp"
	"github.com/jkjamies/agy-sdlc/internal/githubauth"
	"github.com/jkjamies/agy-sdlc/internal/publish"
)

// Config is the GitHub App the framework acts as, and the person it works
// for. It lives outside any repo, at ~/.agy-sdlc/github-app.json by default.
type Config struct {
	ClientID   string `json:"client_id"`
	PrivateKey string `json:"private_key"` // path to the App's PEM key; a leading ~/ is expanded
	// Owner is the person the agent works for: the reviewer it requests,
	// whose threads count, and whose new review restarts the round count.
	Owner string `json:"owner"`
	// ReviewBots are bot reviewers whose threads count too, such as "coderabbitai[bot]".
	ReviewBots []string `json:"review_bots"`
	MaxRounds  int      `json:"max_rounds,omitempty"` // fix rounds per pull request before a person takes over; default 3
	CapLabel   string   `json:"cap_label,omitempty"`  // default "needs-human"
	API        string   `json:"api,omitempty"`        // default https://api.github.com
	Web        string   `json:"web,omitempty"`        // where people log in; default https://github.com
}

// LoginApp reads what logging in needs from the App config at path: the
// App's client ID, which is public, and where GitHub is. It needs none of
// the App's secrets, so it works where the App's key isn't kept.
func LoginApp(path string) (githubauth.App, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return githubauth.App{}, fmt.Errorf("read the App config: %w", err)
	}
	var c Config
	if err := json.Unmarshal(b, &c); err != nil {
		return githubauth.App{}, fmt.Errorf("parse %s: %w", path, err)
	}
	if c.ClientID == "" {
		return githubauth.App{}, fmt.Errorf("%s has no client_id", path)
	}
	for name, u := range map[string]string{"web": c.Web, "api": c.API} {
		if err := secureURL(u); err != nil {
			return githubauth.App{}, fmt.Errorf("%s: %s %w", path, name, err)
		}
	}
	return githubauth.App{ClientID: c.ClientID, Web: c.Web, API: c.API}, nil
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

func Load(path string) (Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return Config{}, fmt.Errorf("read the App config: %w", err)
	}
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
	var errs []error
	if c.ClientID == "" || c.PrivateKey == "" || c.Owner == "" {
		errs = append(errs, errors.New("client_id, private_key and owner are required"))
	}
	if c.MaxRounds < 1 || c.MaxRounds > 10 {
		errs = append(errs, fmt.Errorf("max_rounds %d must be between 1 and 10", c.MaxRounds))
	}
	return c, errors.Join(errs...)
}

// App loads the private key. Like ssh, it refuses a key that other users
// can read.
func (c Config) App() (githubapp.App, error) {
	path := ExpandHome(c.PrivateKey)
	info, err := os.Stat(path)
	if err != nil {
		return githubapp.App{}, err
	}
	if info.Mode().Perm()&0o077 != 0 {
		return githubapp.App{}, fmt.Errorf("%s is readable by other users; run chmod 600 on it", path)
	}
	key, err := githubapp.LoadKey(path)
	if err != nil {
		return githubapp.App{}, err
	}
	return githubapp.App{ClientID: c.ClientID, Key: key, API: c.API}, nil
}

// Session is the App acting on one repo.
type Session struct {
	app         githubapp.App
	api         string
	owner, repo string
}

func NewSession(c Config, owner, repo string) (Session, error) {
	app, err := c.App()
	if err != nil {
		return Session{}, err
	}
	return Session{app: app, api: c.API, owner: owner, repo: repo}, nil
}

// Client returns a client and its token, limited to this repo and perms.
func (s Session) Client(ctx context.Context, perms map[string]string) (githubapp.Client, githubapp.Token, error) {
	tok, err := s.app.InstallationToken(ctx, s.owner, s.repo, perms)
	if err != nil {
		return githubapp.Client{}, githubapp.Token{}, err
	}
	return githubapp.ForToken(tok, s.api, nil), tok, nil
}

// Bot looks up the App's bot user.
func (s Session) Bot(ctx context.Context, withToken githubapp.Client) (publish.Bot, error) {
	jwt, err := s.app.JWT()
	if err != nil {
		return publish.Bot{}, err
	}
	return publish.BotFor(ctx, githubapp.Client{Auth: "Bearer " + jwt, API: s.api}, withToken)
}

// ReadableKey returns an App key this user can read, if any. It looks at
// the keys it is told of, such as the owner's when the worker runs as
// another user; at the one the App config names, where ~ means the home of
// whoever owns the config, not this user's; and at the default place in
// this user's home. The worker's checks run code the agent wrote as this
// user, so a key it can read is a key they can read.
func ReadableKey(appPath string, also ...string) (string, bool) {
	var candidates []string
	for _, p := range also {
		if p != "" {
			candidates = append(candidates, ExpandHome(p))
		}
	}
	if b, err := os.ReadFile(appPath); err == nil {
		var c struct {
			PrivateKey string `json:"private_key"`
		}
		if json.Unmarshal(b, &c) == nil && c.PrivateKey != "" {
			candidates = append(candidates, expandFor(c.PrivateKey, ownerHome(appPath)))
		}
	}
	candidates = append(candidates, ExpandHome("~/.agy-sdlc/secrets/github-app.pem"))
	for _, p := range candidates {
		if f, err := os.Open(p); err == nil {
			f.Close()
			return p, true
		}
	}
	return "", false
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

func ExpandHome(p string) string {
	if rest, ok := strings.CutPrefix(p, "~/"); ok {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, rest)
		}
	}
	return p
}
