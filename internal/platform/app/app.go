// Package app is the GitHub App people log in through, and the person the
// framework works for: the App config, a session that acts as the
// logged-in owner on one repo, and the guard that keeps the owner's login
// out of the agent's reach.
package app

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"

	"github.com/jkjamies/agy-sdlc/internal/platform/ghname"
	"github.com/jkjamies/agy-sdlc/internal/platform/githubapp"
	"github.com/jkjamies/agy-sdlc/internal/platform/githubauth"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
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

// Session is the owner acting through the App, with their login. Unlike an
// App's installation token, a login can't be limited to one repo: it
// reaches every repo the App is installed on that the owner can.
type Session struct {
	cfg   Config
	src   githubauth.Source
	repos RepoCache
}

// NewSession is a session for the App config c: the owner's login, renewed
// as it is due, through the App.
func NewSession(c Config) Session {
	a := githubauth.App{ClientID: c.ClientID, Web: c.Web, API: c.API}
	return Session{cfg: c, src: githubauth.Source{App: a, Store: githubauth.Store{Path: c.LoginPath()}}, repos: RepoCache{Path: c.RepoCachePath()}}
}

// Client returns a client that acts as the owner, and its token, for git.
// The login must be the owner's: anyone else's would act as them instead.
func (s Session) Client(ctx context.Context) (githubapp.Client, string, error) {
	tok, err := s.src.Token(ctx)
	if err != nil {
		return githubapp.Client{}, "", err
	}
	if s.cfg.IsTokenAuth() && !githubauth.IsFineGrainedToken(tok) {
		return githubapp.Client{}, "", errors.New("token mode requires a fine-grained personal access token (github_pat_...): run orchestrator login --token")
	}
	if !s.cfg.IsTokenAuth() && githubauth.IsFineGrainedToken(tok) {
		return githubapp.Client{}, "", errors.New("app mode requires a login through the App, which limits it to the App's permissions, and the saved login is a personal access token: run orchestrator login")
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
func (s Session) Me() (githubapp.Account, error) {
	t, err := s.src.Store.Load()
	if err != nil {
		return githubapp.Account{}, err
	}
	return githubapp.Account{Login: t.Login, ID: t.ID}, nil
}

// Bot finds the App's bot account, which authors the agent's commits. In
// personal access token mode there is no App bot, so it returns a zero
// Account.
func (s Session) Bot(ctx context.Context, client githubapp.Client) (githubapp.Account, error) {
	if s.cfg.IsTokenAuth() {
		return githubapp.Account{}, nil
	}
	return githubapp.BotFor(ctx, client)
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

// InstalledRepo is a repository the App is installed on that the owner can
// reach.
type InstalledRepo struct {
	FullName      string `json:"full_name"`
	CloneURL      string `json:"clone_url"`
	DefaultBranch string `json:"default_branch"`
	Private       bool   `json:"private,omitempty"`
	Archived      bool   `json:"archived,omitempty"`
}

// maxPages bounds each listing GitHub pages: a hundred a page.
const maxPages = 10

// maxPackage bounds the package.json read for its scripts.
const maxPackage = 1 << 20

// RefreshRepos drops the cached listing of a token's repositories, so the
// next InstalledRepos asks GitHub again.
func (s Session) RefreshRepos() error {
	return s.repos.Clear()
}

// InstalledRepos lists the repositories the App is installed on that the
// owner can reach, or with a personal access token every repository the
// token reaches, sorted by full name.
func (s Session) InstalledRepos(ctx context.Context) ([]InstalledRepo, error) {
	client, tok, err := s.Client(ctx)
	if err != nil {
		return nil, fmt.Errorf("GitHub, as you: %w", err)
	}
	var out []InstalledRepo
	defer func() {
		sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i].FullName) < strings.ToLower(out[j].FullName) })
	}()
	if s.cfg.IsTokenAuth() {
		if cached, ok := s.repos.Load(s.cfg.Owner, s.cfg.API, tok); ok {
			out = append(out, cached...)
			return out, nil
		}
		for n := 1; ; n++ {
			var repos []struct {
				FullName      string `json:"full_name"`
				SSHURL        string `json:"ssh_url"`
				DefaultBranch string `json:"default_branch"`
				Private       bool   `json:"private"`
				Archived      bool   `json:"archived"`
			}
			path := fmt.Sprintf("/user/repos?per_page=100&page=%d&affiliation=owner,collaborator,organization_member", n)
			if err := client.Do(ctx, http.MethodGet, path, nil, &repos); err != nil {
				return out, fmt.Errorf("your repositories on GitHub: %w", err)
			}
			for _, r := range repos {
				out = append(out, InstalledRepo{
					FullName:      r.FullName,
					CloneURL:      r.SSHURL,
					DefaultBranch: r.DefaultBranch,
					Private:       r.Private,
					Archived:      r.Archived,
				})
			}
			if len(repos) < 100 {
				break
			}
		}
		if err := s.repos.Save(s.cfg.Owner, s.cfg.API, tok, out); err != nil {
			return out, err
		}
		return out, nil
	}
	var ids []int64
	for n := 1; n <= maxPages; n++ {
		var installs struct {
			Installations []struct {
				ID int64 `json:"id"`
			} `json:"installations"`
		}
		if err := client.Do(ctx, http.MethodGet, fmt.Sprintf("/user/installations?per_page=100&page=%d", n), nil, &installs); err != nil {
			return out, fmt.Errorf("the App's installations: %w", err)
		}
		for _, in := range installs.Installations {
			ids = append(ids, in.ID)
		}
		if len(installs.Installations) < 100 {
			break
		}
	}
	for _, id := range ids {
		for n := 1; n <= maxPages; n++ {
			var repos struct {
				Repositories []struct {
					FullName      string `json:"full_name"`
					SSHURL        string `json:"ssh_url"`
					DefaultBranch string `json:"default_branch"`
					Private       bool   `json:"private"`
					Archived      bool   `json:"archived"`
				} `json:"repositories"`
			}
			path := fmt.Sprintf("/user/installations/%d/repositories?per_page=100&page=%d", id, n)
			if err := client.Do(ctx, http.MethodGet, path, nil, &repos); err != nil {
				return out, fmt.Errorf("the App's repositories: %w", err)
			}
			for _, r := range repos.Repositories {
				out = append(out, InstalledRepo{
					FullName:      r.FullName,
					CloneURL:      r.SSHURL,
					DefaultBranch: r.DefaultBranch,
					Private:       r.Private,
					Archived:      r.Archived,
				})
			}
			if len(repos.Repositories) < 100 {
				break
			}
			if n == maxPages {
				return out, fmt.Errorf("an installation has more than %d repositories; the list stops there", maxPages*100)
			}
		}
	}
	return out, nil
}

// RepoInfo reads a repository's metadata from GitHub as the owner.
func (s Session) RepoInfo(ctx context.Context, owner, repo string) (InstalledRepo, error) {
	client, _, err := s.Client(ctx)
	if err != nil {
		return InstalledRepo{}, fmt.Errorf("GitHub, as you: %w", err)
	}
	at := "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(repo)
	var info struct {
		FullName      string `json:"full_name"`
		SSHURL        string `json:"ssh_url"`
		DefaultBranch string `json:"default_branch"`
		Private       bool   `json:"private"`
		Archived      bool   `json:"archived"`
	}
	if err := client.Do(ctx, http.MethodGet, at, nil, &info); err != nil {
		return InstalledRepo{}, fmt.Errorf("GitHub shows you no %s/%s through the App, so check the App is installed on it: %w", owner, repo, err)
	}
	return InstalledRepo{
		FullName:      info.FullName,
		CloneURL:      info.SSHURL,
		DefaultBranch: info.DefaultBranch,
		Private:       info.Private,
		Archived:      info.Archived,
	}, nil
}

// InspectRepo reads the files at a repository's root on ref, and its
// package.json scripts when package.json is present.
func (s Session) InspectRepo(ctx context.Context, owner, repo, ref string) (map[string]bool, map[string]string, error) {
	client, _, err := s.Client(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("GitHub, as you: %w", err)
	}
	at := "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(repo)
	var root []struct {
		Name string `json:"name"`
	}
	q := ""
	if ref != "" {
		q = "?ref=" + url.QueryEscape(ref)
	}
	var notFound *githubapp.Error
	if err := client.Do(ctx, http.MethodGet, at+"/contents"+q, nil, &root); err != nil {
		if !(errors.As(err, &notFound) && notFound.Status == http.StatusNotFound && isEmptyRepoBody(notFound.Body)) {
			return nil, nil, fmt.Errorf("%s/%s's files: %w", owner, repo, err)
		}
	}
	has := map[string]bool{}
	for _, f := range root {
		has[f.Name] = true
	}
	var scripts map[string]string
	if has["package.json"] {
		scripts, err = packageScripts(ctx, client, at, q)
		if err != nil {
			return has, nil, fmt.Errorf("%s/%s's package.json: %w", owner, repo, err)
		}
	}
	return has, scripts, nil
}

func isEmptyRepoBody(body string) bool {
	var msg struct {
		Message string `json:"message"`
	}
	return json.Unmarshal([]byte(body), &msg) == nil && strings.Contains(strings.ToLower(msg.Message), "repository is empty")
}

func packageScripts(ctx context.Context, client githubapp.Client, at, ref string) (map[string]string, error) {
	var file struct {
		Content  string `json:"content"`
		Encoding string `json:"encoding"`
	}
	if err := client.Do(ctx, http.MethodGet, at+"/contents/package.json"+ref, nil, &file); err != nil {
		return nil, err
	}
	if file.Encoding != "base64" || len(file.Content) > 2*maxPackage {
		return nil, errors.New("GitHub didn't send it whole, as base64, as for a file over 1 MB")
	}
	b, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(file.Content, "\n", ""))
	if err != nil {
		return nil, err
	}
	var pkg struct {
		Scripts map[string]string `json:"scripts"`
	}
	if err := json.Unmarshal(b, &pkg); err != nil {
		return nil, err
	}
	return pkg.Scripts, nil
}

// RepoOverride holds a repository's settings in the orchestrator config.
type RepoOverride struct {
	Repo string `json:"repo"` // a repo name
	// Off takes no new issues of the repo's, while those already taken go
	// on to the end.
	Off                bool                 `json:"off,omitempty"`
	CloneURL           string               `json:"clone_url,omitempty"`
	BaseBranch         string               `json:"base_branch,omitempty"`
	Env                map[string]string    `json:"env,omitempty"`
	Setup              []repoconfig.Command `json:"setup,omitempty"`
	Checks             []repoconfig.Check   `json:"checks,omitempty"`
	InstructionFiles   []string             `json:"instruction_files,omitempty"`
	ProtectedPaths     []string             `json:"protected_paths,omitempty"`
	BlockingSeverities []string             `json:"blocking_severities,omitempty"`
	CodeRabbitOff      bool                 `json:"coderabbit_off,omitempty"`
	CodeRabbitDeepOff  bool                 `json:"coderabbit_deep_off,omitempty"`
	CodeRabbitVerify   bool                 `json:"coderabbit_verify,omitempty"`
	Model              string               `json:"model,omitempty"`
	Budget             repoconfig.Budget    `json:"budget,omitzero"`
	Spend              repoconfig.Spend     `json:"spend,omitzero"`
	Reviewers          []string             `json:"reviewers,omitempty"`
	IgnoreChecks       []string             `json:"ignore_checks,omitempty"`
	SandboxChecks      bool                 `json:"sandbox_checks,omitempty"`
	// CustomBase records that base_branch was explicitly set by the owner
	// rather than populated as a default shell by syncRepos.
	CustomBase bool `json:"custom_base,omitempty"`
	// Starred keeps the repo at the top of the Setup page, and in sight
	// when the repos that aren't set up are hidden. Nothing else reads it.
	Starred bool `json:"starred,omitempty"`
}

// Complete reports whether g has both clone_url and base_branch set.
func (g RepoOverride) Complete() bool {
	return g.CloneURL != "" && g.BaseBranch != ""
}

// FillShell populates empty clone_url, base_branch, setup, and checks from cfg.
func (g *RepoOverride) FillShell(cfg repoconfig.Config) {
	if g.CloneURL == "" {
		g.CloneURL = cfg.CloneURL
	}
	if g.BaseBranch == "" {
		g.BaseBranch = cfg.BaseBranch
	}
	if len(g.Setup) == 0 && len(cfg.Setup) > 0 {
		g.Setup = cfg.Setup
	}
	if len(g.Checks) == 0 && len(cfg.Checks) > 0 {
		g.Checks = cfg.Checks
	}
}

// HasSettings reports whether g carries any repository setting beyond its name and Off flag.
func (g RepoOverride) HasSettings() bool {
	return g.CloneURL != "" || g.BaseBranch != "" || g.IsSetUp() || g.Starred
}

// HasBaseSettings reports whether g carries any setup, checks, or owner
// override independent of its Off, Starred, CodeRabbitOff, CodeRabbitDeepOff,
// and CodeRabbitVerify switches.
func (g RepoOverride) HasBaseSettings() bool {
	return g.CustomBase || len(g.Env) > 0 || len(g.Setup) > 0 ||
		len(g.Checks) > 0 || len(g.InstructionFiles) > 0 || len(g.ProtectedPaths) > 0 ||
		len(g.BlockingSeverities) > 0 || g.Model != "" ||
		g.Budget != (repoconfig.Budget{}) || g.Spend != (repoconfig.Spend{}) ||
		len(g.Reviewers) > 0 || len(g.IgnoreChecks) > 0 || g.SandboxChecks
}

// IsSetUp reports whether g carries any setup, checks, or owner override beyond
// its synced clone_url, base_branch, Off, and Starred fields.
func (g RepoOverride) IsSetUp() bool {
	return g.CodeRabbitOff || g.CodeRabbitDeepOff || g.CodeRabbitVerify || g.HasBaseSettings()
}

// Validate checks that g's fields are well-formed.
func (g RepoOverride) Validate() error {
	if !repoconfig.ValidName(g.Repo) {
		return fmt.Errorf("github repo %q isn't a valid repo name", g.Repo)
	}
	base := repoconfig.Config{
		Name:       g.Repo,
		CloneURL:   "git@github.com:owner/" + g.Repo + ".git",
		BaseBranch: "main",
	}
	return g.ApplyTo(base).Validate()
}

// ApplyTo overlays g's non-empty settings onto base.
func (g RepoOverride) ApplyTo(base repoconfig.Config) repoconfig.Config {
	cfg := base
	if cfg.Name == "" {
		cfg.Name = g.Repo
	}
	if g.CloneURL != "" {
		cfg.CloneURL = g.CloneURL
	}
	if g.BaseBranch != "" {
		cfg.BaseBranch = g.BaseBranch
	}
	if len(g.Env) > 0 {
		cfg.Env = g.Env
	}
	if len(g.Setup) > 0 {
		cfg.Setup = g.Setup
	}
	if len(g.Checks) > 0 {
		cfg.Checks = g.Checks
	}
	if len(g.InstructionFiles) > 0 {
		cfg.InstructionFiles = g.InstructionFiles
	}
	if len(g.ProtectedPaths) > 0 {
		cfg.ProtectedPaths = g.ProtectedPaths
	}
	if len(g.BlockingSeverities) > 0 {
		cfg.BlockingSeverities = g.BlockingSeverities
	}
	cfg.CodeRabbitOff = g.CodeRabbitOff
	cfg.CodeRabbitDeepOff = g.CodeRabbitDeepOff
	cfg.CodeRabbitVerify = g.CodeRabbitVerify
	if g.Model != "" {
		cfg.Model = g.Model
	}
	if g.Budget.MaxCheckFixes != nil {
		cfg.Budget.MaxCheckFixes = g.Budget.MaxCheckFixes
	}
	if g.Budget.MinorThreshold != nil {
		cfg.Budget.MinorThreshold = g.Budget.MinorThreshold
	}
	if g.Budget.MaxTokens != 0 {
		cfg.Budget.MaxTokens = g.Budget.MaxTokens
	}
	if g.Budget.ResetContextTokens != nil {
		v := *g.Budget.ResetContextTokens
		cfg.Budget.ResetContextTokens = &v
	}
	if g.Budget.MaxReviews != 0 {
		cfg.Budget.MaxReviews = g.Budget.MaxReviews
	}
	if g.Budget.MaxDuration != 0 {
		cfg.Budget.MaxDuration = g.Budget.MaxDuration
	}
	if g.Budget.AgentTimeout != 0 {
		cfg.Budget.AgentTimeout = g.Budget.AgentTimeout
	}
	if g.Spend.MaxTokens != 0 {
		cfg.Spend.MaxTokens = g.Spend.MaxTokens
	}
	if g.Spend.MaxReviews != 0 {
		cfg.Spend.MaxReviews = g.Spend.MaxReviews
	}
	if len(g.Reviewers) > 0 {
		cfg.Reviewers = g.Reviewers
	}
	if len(g.IgnoreChecks) > 0 {
		cfg.IgnoreChecks = g.IgnoreChecks
	}
	cfg.SandboxChecks = g.SandboxChecks
	return cfg.WithDefaults()
}

// ShortRepoName returns the short repository config name for fullName.
func ShortRepoName(fullName string) string {
	if _, repo, ok := strings.Cut(fullName, "/"); ok {
		return repoconfig.ConfigName(repo)
	}
	return repoconfig.ConfigName(fullName)
}

// ReadRepoOverrides reads and validates the github entries from an
// orchestrator config file when the file exists.
func ReadRepoOverrides(orchPath string) ([]RepoOverride, error) {
	if orchPath == "" {
		return nil, nil
	}
	b, err := os.ReadFile(orchPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var m struct {
		Label         json.RawMessage `json:"label"`
		Every         json.RawMessage `json:"every"`
		MaxAttempts   json.RawMessage `json:"max_attempts"`
		MaxConcurrent json.RawMessage `json:"max_concurrent"`
		PruneDays     json.RawMessage `json:"prune_days"`
		GitHub        []RepoOverride  `json:"github"`
		Jira          json.RawMessage `json:"jira"`
		Teams         json.RawMessage `json:"teams"`
		Schedules     json.RawMessage `json:"schedules"`
		Runtime       json.RawMessage `json:"runtime"`
		AgentModel    json.RawMessage `json:"agent_model"`
		Approval      json.RawMessage `json:"approval"`
		Webhooks      json.RawMessage `json:"webhooks"`
		PickedUp      json.RawMessage `json:"picked_up"`
		Notify        json.RawMessage `json:"notify"`
		Hydrator      json.RawMessage `json:"hydrator"`
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		return nil, fmt.Errorf("parse %s: %w", orchPath, err)
	}
	if dec.More() {
		return nil, fmt.Errorf("parse %s: more than one JSON value", orchPath)
	}
	seen := map[string]bool{}
	for _, g := range m.GitHub {
		if err := g.Validate(); err != nil {
			return nil, fmt.Errorf("%s: %w", orchPath, err)
		}
		if seen[g.Repo] {
			return nil, fmt.Errorf("%s: github repo %s is listed more than once", orchPath, g.Repo)
		}
		seen[g.Repo] = true
	}
	return m.GitHub, nil
}

// ResolveOverride resolves nameOrFullName directly from overrides (and an
// optional pending override for that repo) when its entry is complete and does
// not need GitHub inspection.
func ResolveOverride(nameOrFullName string, overrides []RepoOverride, pending ...RepoOverride) (repoconfig.Config, bool, error) {
	byName := map[string]RepoOverride{}
	byFull := map[string]string{}
	for _, g := range overrides {
		byName[g.Repo] = g
		if o, r, err := GitHubRepo(g.CloneURL); err == nil {
			byFull[strings.ToLower(o+"/"+r)] = g.Repo
		}
	}
	target := strings.TrimSpace(nameOrFullName)
	if owner, repo, ok := strings.Cut(target, "/"); ok {
		if repoName := byFull[strings.ToLower(owner+"/"+repo)]; repoName != "" {
			if g, ok := byName[repoName]; ok && g.Complete() {
				cfg := g.ApplyTo(repoconfig.Config{Name: repoName}).WithDefaults()
				return cfg, true, cfg.Validate()
			}
		}
		return repoconfig.Config{}, false, nil
	}
	if !repoconfig.ValidName(target) {
		return repoconfig.Config{}, false, fmt.Errorf("repo name %q must be a repo name or OWNER/REPO", target)
	}
	disk, onDisk := byName[target]
	ov, hasOv := disk, onDisk
	if len(pending) > 0 {
		ov, hasOv = pending[0], true
	}
	sameBase := onDisk && disk.Complete() && ov.BaseBranch == disk.BaseBranch
	if hasOv && ov.Complete() && (sameBase || len(ov.Setup) > 0 || len(ov.Checks) > 0) {
		cfg := ov.ApplyTo(repoconfig.Config{Name: target}).WithDefaults()
		return cfg, true, cfg.Validate()
	}
	return repoconfig.Config{}, false, nil
}

// ResolveRepo resolves a repository's configuration from the App's
// installations by its short name or OWNER/REPO.
func (s Session) ResolveRepo(ctx context.Context, nameOrFullName string) (repoconfig.Config, error) {
	return s.ResolveRepoFrom(ctx, nameOrFullName, "")
}

// ResolveRepoFrom resolves a repository's configuration by its short name or
// OWNER/REPO, applying any per-repository settings from orchPath when the file
// exists.
func (s Session) ResolveRepoFrom(ctx context.Context, nameOrFullName, orchPath string) (repoconfig.Config, error) {
	overrides, err := ReadRepoOverrides(orchPath)
	if err != nil {
		return repoconfig.Config{}, err
	}
	return s.ResolveRepoWith(ctx, nameOrFullName, overrides)
}

// ResolveRepoWith resolves a repository's configuration by its short name or
// OWNER/REPO using overrides (and an optional pending override).
func (s Session) ResolveRepoWith(ctx context.Context, nameOrFullName string, overrides []RepoOverride, pending ...RepoOverride) (repoconfig.Config, error) {
	if cfg, ok, err := ResolveOverride(nameOrFullName, overrides, pending...); ok || err != nil {
		return cfg, err
	}
	byName := map[string]RepoOverride{}
	byFull := map[string]string{}
	taken := map[string]bool{}
	for _, g := range overrides {
		byName[g.Repo] = g
		if o, r, err := GitHubRepo(g.CloneURL); err == nil {
			byFull[strings.ToLower(o+"/"+r)] = g.Repo
			taken[g.Repo] = true
		}
	}
	target := strings.TrimSpace(nameOrFullName)
	var (
		inst  InstalledRepo
		name  string
		ov    RepoOverride
		hasOv bool
	)
	if owner, repo, ok := strings.Cut(target, "/"); ok {
		info, err := s.RepoInfo(ctx, owner, repo)
		if err != nil {
			return repoconfig.Config{}, err
		}
		inst = info
		name = byFull[strings.ToLower(info.FullName)]
		if name == "" {
			if sh := ShortRepoName(info.FullName); sh != "" && !taken[sh] {
				if installed, err := s.InstalledRepos(ctx); err == nil {
					count := 0
					for _, r := range installed {
						if !r.Archived && byFull[strings.ToLower(r.FullName)] == "" && ShortRepoName(r.FullName) == sh {
							count++
						}
					}
					if count > 1 {
						taken[sh] = true
					}
				}
			}
			name = repoconfig.FreeName(info.FullName, taken)
		}
		ov, hasOv = byName[name]
	} else {
		ov, hasOv = byName[target]
		if len(pending) > 0 {
			ov, hasOv = pending[0], true
		}
		found := false
		if hasOv && ov.CloneURL != "" {
			if owner, repo, err := GitHubRepo(ov.CloneURL); err == nil {
				byFull[strings.ToLower(owner+"/"+repo)] = target
				taken[target] = true
				if info, err := s.RepoInfo(ctx, owner, repo); err == nil {
					inst, name, found = info, target, true
				}
			}
		}
		if !found {
			installed, err := s.InstalledRepos(ctx)
			if err != nil {
				return repoconfig.Config{}, err
			}
			slices.SortFunc(installed, func(a, b InstalledRepo) int {
				return strings.Compare(strings.ToLower(a.FullName), strings.ToLower(b.FullName))
			})
			var matches []string
			shortCount := map[string]int{}
			for _, r := range installed {
				if r.Archived {
					continue
				}
				sh := ShortRepoName(r.FullName)
				if sh == target {
					matches = append(matches, r.FullName)
				}
				if byFull[strings.ToLower(r.FullName)] == "" && sh != "" {
					shortCount[sh]++
				}
			}
			if !taken[target] && len(matches) > 1 {
				return repoconfig.Config{}, fmt.Errorf("more than one repository is named %s (%s); set --clone-url to choose one", target, strings.Join(matches, ", "))
			}
			for sh, n := range shortCount {
				if n > 1 {
					taken[sh] = true
				}
			}
			var archivedMatch string
			for _, r := range installed {
				if r.Archived {
					if archivedMatch == "" && (ShortRepoName(r.FullName) == target || repoconfig.ConfigName(r.FullName) == target) {
						archivedMatch = r.FullName
					}
					continue
				}
				n := byFull[strings.ToLower(r.FullName)]
				if n == "" {
					n = repoconfig.FreeName(r.FullName, taken)
				}
				if n == target {
					inst, name, found = r, n, true
					break
				}
			}
			if !found && archivedMatch != "" {
				return repoconfig.Config{}, fmt.Errorf("%s is archived, so nothing can be pushed to it", archivedMatch)
			}
		}
		if !found {
			return repoconfig.Config{}, fmt.Errorf("the App is installed on no repository named %s", target)
		}
	}
	if inst.Archived {
		return repoconfig.Config{}, fmt.Errorf("%s is archived, so nothing can be pushed to it", inst.FullName)
	}
	return s.ResolveInstalled(ctx, name, inst, ov, hasOv)
}

// ErrEmptyRepo reports that a repository's target branch has no root files and
// no explicit setup or checks configured.
var ErrEmptyRepo = errors.New("empty repository")

// ResolveInstalled inspects an installed repository's root on its target branch
// and merges inferred setup and checks with ov.
func (s Session) ResolveInstalled(ctx context.Context, name string, inst InstalledRepo, ov RepoOverride, hasOverride bool) (repoconfig.Config, error) {
	branch := inst.DefaultBranch
	if hasOverride && ov.BaseBranch != "" {
		branch = ov.BaseBranch
	}
	owner, repo, _ := strings.Cut(inst.FullName, "/")
	has, scripts, err := s.InspectRepo(ctx, owner, repo, branch)
	if err != nil {
		return repoconfig.Config{}, err
	}
	if len(has) == 0 && (!hasOverride || (len(ov.Setup) == 0 && len(ov.Checks) == 0)) {
		return repoconfig.Config{}, fmt.Errorf("%w: %s/%s has no files on %s", ErrEmptyRepo, owner, repo, branch)
	}
	_, setup, checks, err := repoconfig.InferToolchain("auto", has, scripts)
	if err != nil {
		return repoconfig.Config{}, err
	}
	cfg := repoconfig.Config{
		Name:       name,
		CloneURL:   inst.CloneURL,
		BaseBranch: inst.DefaultBranch,
		Setup:      setup,
		Checks:     checks,
	}
	if hasOverride {
		cfg = ov.ApplyTo(cfg)
	}
	cfg = cfg.WithDefaults()
	return cfg, cfg.Validate()
}
