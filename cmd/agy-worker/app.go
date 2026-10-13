package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/jkjamies/agy-sdlc/internal/githubapp"
	"github.com/jkjamies/agy-sdlc/internal/publish"
)

// appConfig is the GitHub App the framework acts as, and the person it works
// for. It lives outside any repo, at ~/.agy-sdlc/github-app.json by default.
type appConfig struct {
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
}

func loadAppConfig(path string) (appConfig, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return appConfig{}, fmt.Errorf("read the App config: %w", err)
	}
	var c appConfig
	if err := json.Unmarshal(b, &c); err != nil {
		return appConfig{}, fmt.Errorf("parse %s: %w", path, err)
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

// app loads the private key. Like ssh, it refuses a key that other users
// can read.
func (c appConfig) app() (githubapp.App, error) {
	path := expandHome(c.PrivateKey)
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

// session is the App acting on one repo.
type session struct {
	app         githubapp.App
	api         string
	owner, repo string
}

func newSession(c appConfig, owner, repo string) (session, error) {
	app, err := c.app()
	if err != nil {
		return session{}, err
	}
	return session{app: app, api: c.API, owner: owner, repo: repo}, nil
}

// client returns a client and its token, limited to this repo and perms.
func (s session) client(ctx context.Context, perms map[string]string) (githubapp.Client, githubapp.Token, error) {
	tok, err := s.app.InstallationToken(ctx, s.owner, s.repo, perms)
	if err != nil {
		return githubapp.Client{}, githubapp.Token{}, err
	}
	return githubapp.ForToken(tok, s.api, nil), tok, nil
}

// bot looks up the App's bot user.
func (s session) bot(ctx context.Context, withToken githubapp.Client) (publish.Bot, error) {
	jwt, err := s.app.JWT()
	if err != nil {
		return publish.Bot{}, err
	}
	return publish.BotFor(ctx, githubapp.Client{Auth: "Bearer " + jwt, API: s.api}, withToken)
}

// readableKey returns the App key this user can read, if any: the one the
// App config names, or the default location. The worker's checks run code
// the agent wrote as this user, so a key it can read is a key they can read.
func readableKey(appPath string) (string, bool) {
	candidates := []string{expandHome("~/.agy-sdlc/secrets/github-app.pem")}
	if b, err := os.ReadFile(appPath); err == nil {
		var c struct {
			PrivateKey string `json:"private_key"`
		}
		if json.Unmarshal(b, &c) == nil && c.PrivateKey != "" {
			candidates = append([]string{expandHome(c.PrivateKey)}, candidates...)
		}
	}
	for _, p := range candidates {
		if f, err := os.Open(p); err == nil {
			f.Close()
			return p, true
		}
	}
	return "", false
}

var githubURL = regexp.MustCompile(`^(?:git@github\.com:|https://github\.com/|ssh://git@github\.com/)([A-Za-z0-9][A-Za-z0-9_.-]*)/([A-Za-z0-9][A-Za-z0-9_.-]*?)(?:\.git)?/?$`)

// githubRepo reads the owner and name from a github.com clone URL.
func githubRepo(cloneURL string) (owner, repo string, err error) {
	m := githubURL.FindStringSubmatch(cloneURL)
	if m == nil {
		return "", "", fmt.Errorf("clone_url %q is not a github.com repo", cloneURL)
	}
	return m[1], m[2], nil
}

func expandHome(p string) string {
	if rest, ok := strings.CutPrefix(p, "~/"); ok {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, rest)
		}
	}
	return p
}
