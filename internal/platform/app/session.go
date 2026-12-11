package app

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"

	"github.com/jkjamies/agy-sdlc/internal/platform/githubapp"
	"github.com/jkjamies/agy-sdlc/internal/platform/githubauth"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
)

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
		hint := "agy-orchestrator login --token"
		if s.cfg.AccountID != "" {
			hint = fmt.Sprintf("agy-orchestrator login --account %s --token", s.cfg.AccountID)
		}
		return githubapp.Client{}, "", errors.New("token mode requires a fine-grained personal access token (github_pat_...): run " + hint)
	}
	if !s.cfg.IsTokenAuth() && githubauth.IsFineGrainedToken(tok) {
		hint := "agy-orchestrator login"
		if s.cfg.AccountID != "" {
			hint = fmt.Sprintf("agy-orchestrator login --account %s", s.cfg.AccountID)
		}
		return githubapp.Client{}, "", errors.New("app mode requires a login through the App, which limits it to the App's permissions, and the saved login is a personal access token: run " + hint)
	}
	me, err := s.Me()
	if err != nil {
		return githubapp.Client{}, "", err
	}
	if !strings.EqualFold(me.Login, s.cfg.Owner) {
		if s.cfg.AccountID != "" {
			return githubapp.Client{}, "", fmt.Errorf("the GitHub login for account %s is %s's, but the account's owner is %s: log in as %s",
				s.cfg.AccountID, me.Login, s.cfg.Owner, s.cfg.Owner)
		}
		return githubapp.Client{}, "", fmt.Errorf("the GitHub login is %s's, but the account's owner is %s: log in as %s",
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

func (s Session) httpsCloneURL(fullName, apiCloneURL string) string {
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(s.cfg.Web)), "https://") {
		if owner, repo, ok := strings.Cut(fullName, "/"); ok && owner != "" && repo != "" {
			return HTTPSCloneURL(s.cfg.Web, owner, repo)
		}
	}
	if u := strings.TrimSpace(apiCloneURL); u != "" && !repoconfig.CredentialedURL(u) && strings.HasPrefix(strings.ToLower(u), "https://") {
		return u
	}
	if owner, repo, ok := strings.Cut(fullName, "/"); ok && owner != "" && repo != "" {
		return HTTPSCloneURL(s.cfg.Web, owner, repo)
	}
	return ""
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
				CloneURL      string `json:"clone_url"`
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
					CloneURL:      s.httpsCloneURL(r.FullName, r.CloneURL),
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
					CloneURL      string `json:"clone_url"`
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
					CloneURL:      s.httpsCloneURL(r.FullName, r.CloneURL),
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
		CloneURL      string `json:"clone_url"`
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
		CloneURL:      s.httpsCloneURL(info.FullName, info.CloneURL),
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
