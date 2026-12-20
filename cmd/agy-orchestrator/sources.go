package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"os"
	"runtime"
	"strings"
	"sync"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/notify"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/orchestrator"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/tickets"
	"github.com/jkjamies/agy-sdlc/internal/platform/app"
	"github.com/jkjamies/agy-sdlc/internal/platform/githubapp"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
)

func liveNotifier(path string, c config) func(ctx context.Context, n notify.Notice) error {
	if runtime.GOOS != "darwin" {
		return nil
	}
	return func(ctx context.Context, n notify.Notice) error {
		edits.Lock()
		if fresh, err := loadConfig(path); err == nil {
			c = fresh
		}
		fn := c.notifier()
		edits.Unlock()
		if fn == nil {
			return nil
		}
		return fn(ctx, n)
	}
}

type liveTeams struct {
	path string
	c    config
	hc   *http.Client
	url  string
	err  error
	read bool
}

func teamsPoster(path string, c config, hc *http.Client) orchestrator.TeamsPoster {
	return &liveTeams{path: path, c: c, hc: hc}
}

func (l *liveTeams) Poster() (orchestrator.TeamsPoster, error) {
	edits.Lock()
	fresh, err := loadConfig(l.path)
	if err == nil {
		l.c = fresh
	}
	if err == nil || !l.read {
		l.read, l.url, l.err = true, "", nil
		if l.c.Teams != nil && !l.c.Teams.Off {
			l.url, l.err = readSecret(app.ExpandHome(l.c.Teams.WebhookFile))
			if l.err == nil {
				l.url, l.err = notify.CheckTeamsURL(l.url)
			}
		}
	}
	tc := l.c.Teams
	webhookURL, werr := l.url, l.err
	edits.Unlock()
	if tc == nil || tc.Off {
		return nil, nil
	}
	if werr != nil {
		return nil, fmt.Errorf("teams: %w", werr)
	}
	return notify.Teams{WebhookURL: webhookURL, HTTP: l.hc}, nil
}

func (l *liveTeams) PostThread(ctx context.Context, th notify.TeamsThread) error {
	p, err := l.Poster()
	if err != nil || p == nil {
		return err
	}
	return p.PostThread(ctx, th)
}

func (l *liveTeams) PostReply(ctx context.Context, r notify.TeamsReply) error {
	p, err := l.Poster()
	if err != nil || p == nil {
		return err
	}
	return p.PostReply(ctx, r)
}

// sources builds the ticket sources for one pass, resolving each GitHub repo
// through its bound account session and owner handle so one failing account
// degrades only its own repos while healthy accounts continue ticking.
func sources(path string, c config, reg app.Registry, loadReg func() (app.Registry, error), passRepos func(context.Context, []githubRepo) func(string) (repoconfig.Config, error)) func(context.Context) ([]tickets.Source, error) {
	return sourcesWithHTTP(path, c, reg, loadReg, nil, passRepos, nil)
}

func sourcesWithHTTP(path string, c config, reg app.Registry, loadReg func() (app.Registry, error), loginOf func(app.Config, int) app.Config, passRepos func(context.Context, []githubRepo) func(string) (repoconfig.Config, error), jiraHTTP *http.Client) func(context.Context) ([]tickets.Source, error) {
	l := &sourceLoader{
		path:      path,
		c:         c,
		ghCfg:     c,
		reg:       reg,
		loadReg:   loadReg,
		loginOf:   loginOf,
		passRepos: passRepos,
		jiraHTTP:  jiraHTTP,
	}
	return l.load
}

// sourceLoader snapshots orchestrator config, account registry, and Jira's
// token together under edits on each pass and constructs ticket sources from
// that snapshot. GitHub repository bindings and the account registry advance
// together so a failed account reload never pairs new bindings with stale
// account identities.
type sourceLoader struct {
	path      string
	c         config
	ghCfg     config
	reg       app.Registry
	loadReg   func() (app.Registry, error)
	loginOf   func(app.Config, int) app.Config
	passRepos func(context.Context, []githubRepo) func(string) (repoconfig.Config, error)
	jiraHTTP  *http.Client

	// Jira's token is kept with the config it was read with, so a config
	// that can't be read keeps both as they were.
	token    string
	tokenErr error
	read     bool

	jiraOwnerMu  sync.Mutex
	jiraOwnerKey string
	jiraOwnerID  string
}

type sourceSnapshot struct {
	cfg      config
	ghCfg    config
	reg      app.Registry
	token    string
	tokenErr error
}

func (l *sourceLoader) load(ctx context.Context) ([]tickets.Source, error) {
	snap, errs := l.snapshot()
	out, ghErrs := l.githubSources(ctx, snap)
	errs = append(errs, ghErrs...)
	if src, err := l.jiraSource(snap); err != nil {
		errs = append(errs, err)
	} else if src != nil {
		out = append(out, src)
	}
	return out, errors.Join(errs...)
}

func (l *sourceLoader) snapshot() (sourceSnapshot, []error) {
	var errs []error
	// The config and Jira's token are read together, under the lock a
	// save on the page holds while it writes the two.
	edits.Lock()
	fresh, err := loadConfig(l.path)
	if err == nil {
		l.c = fresh
	}
	if l.loadReg != nil {
		if freshReg, aerr := l.loadReg(); aerr == nil {
			if err == nil {
				l.reg = freshReg
				l.ghCfg = fresh
			}
		} else {
			errs = append(errs, fmt.Errorf("the GitHub accounts are as they were, since they can't be read: %w", aerr))
		}
	} else if err == nil {
		l.ghCfg = fresh
	}
	if err == nil || !l.read {
		l.read, l.token, l.tokenErr = true, "", nil
		if l.c.Jira != nil {
			l.token, l.tokenErr = readSecret(app.ExpandHome(l.c.Jira.TokenFile))
		}
	}
	snap := sourceSnapshot{
		cfg:      l.c,
		ghCfg:    l.ghCfg,
		reg:      l.reg,
		token:    l.token,
		tokenErr: l.tokenErr,
	}
	edits.Unlock()
	if err != nil {
		errs = append(errs, fmt.Errorf("the ticket sources are as they were, since the config can't be read: %w", err))
	}
	return snap, errs
}

type accountClientEntry struct {
	client githubapp.Client
	err    error
}

func (l *sourceLoader) githubSources(ctx context.Context, snap sourceSnapshot) ([]tickets.Source, []error) {
	// A source that is off still serves the tickets it took, to the end,
	// and finds no new ones. One that can't be built goes unsaid while
	// it is off: its tickets, if any, say so themselves.
	repos := l.passRepos(ctx, snap.ghCfg.GitHub)
	clients := map[string]accountClientEntry{}
	clientForAccount := func(ac app.Config) (githubapp.Client, error) {
		if entry, ok := clients[ac.AccountID]; ok {
			return entry.client, entry.err
		}
		if l.loginOf != nil {
			ac = l.loginOf(ac, len(snap.reg.Order))
		}
		cl, _, err := app.NewSession(ac).Client(ctx)
		clients[ac.AccountID] = accountClientEntry{client: cl, err: err}
		return cl, err
	}
	var out []tickets.Source
	var errs []error
	for _, g := range snap.ghCfg.GitHub {
		ac, aerr := snap.reg.ResolveForRepo(g)
		if aerr != nil {
			if !g.Off {
				errs = append(errs, fmt.Errorf("github %s: %w", g.Repo, aerr))
			}
			continue
		}
		src, err := githubSourceWithClient(snap.ghCfg, ac, repos, func() (githubapp.Client, error) {
			return clientForAccount(ac)
		}, g.Repo)
		switch {
		case err != nil && !g.Off:
			errs = append(errs, fmt.Errorf("github %s: %w", g.Repo, err))
		case err != nil:
		case g.Off:
			out = append(out, offSource{src})
		default:
			out = append(out, src)
		}
	}
	return out, errs
}

func (l *sourceLoader) jiraSource(snap sourceSnapshot) (tickets.Source, error) {
	j := snap.cfg.Jira
	if j == nil {
		return nil, nil
	}
	if snap.tokenErr != nil {
		if j.Off {
			return nil, nil
		}
		return nil, fmt.Errorf("jira: %w", snap.tokenErr)
	}
	auth := "Basic " + base64.StdEncoding.EncodeToString([]byte(j.Email+":"+snap.token))
	allRepos := snap.ghCfg.repoNames()
	jiraRepos := routableRepoNames(snap.ghCfg, snap.reg)
	tokenSum := sha256.Sum256([]byte(snap.token))
	ownerKey := j.BaseURL + "\x00" + j.api() + "\x00" + j.Email + "\x00" + hex.EncodeToString(tokenSum[:])
	jiraSrc := &tickets.Jira{
		BaseURL:    j.BaseURL,
		API:        j.api(),
		Auth:       auth,
		Projects:   j.Projects,
		Repos:      jiraRepos,
		KnownRepos: allRepos,
		Label:      snap.cfg.Label,
		HTTP:       l.jiraHTTP,
	}
	l.jiraOwnerMu.Lock()
	if l.jiraOwnerKey == ownerKey && l.jiraOwnerID != "" {
		jiraSrc.SetOwnerID(l.jiraOwnerID)
	}
	l.jiraOwnerMu.Unlock()
	jiraSrc.OnOwnerID = func(id string) {
		l.jiraOwnerMu.Lock()
		l.jiraOwnerKey = ownerKey
		l.jiraOwnerID = id
		l.jiraOwnerMu.Unlock()
	}
	var src tickets.Source = jiraSrc
	if j.Off || len(j.Projects) == 0 {
		src = offSource{src}
	}
	return src, nil
}

// offSource is a ticket source that is off: it finds no new tickets, and
// serves those it took before, which go on to the end.
type offSource struct{ tickets.Source }

func (offSource) IntakeEnabled() bool { return false }

func (s offSource) TriggerLabel() string { return tickets.TriggerLabel(s.Source) }

func (offSource) Find(context.Context) ([]tickets.Ticket, error) { return nil, nil }

func githubSourceWithClient(c config, ac app.Config, repos func(string) (repoconfig.Config, error), clientFn func() (githubapp.Client, error), name string) (tickets.Source, error) {
	rc, err := repos(name)
	if err != nil {
		return nil, err
	}
	owner, repo, err := app.GitHubRepoFor(rc.FullName, rc.CloneURL, ac.Web)
	if err != nil {
		return nil, err
	}
	client, err := clientFn()
	if err != nil {
		return nil, err
	}
	return tickets.GitHub{API: client, Owner: owner, Repository: repo, RepoConfig: rc.Name, Assignee: ac.Owner, Label: c.Label}, nil
}

// readSecret reads a token file, refusing one that other users can read,
// and anything but a file: reading a pipe would wait for a writer.
func readSecret(path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("%s is not a regular file", path)
	}
	if info.Mode().Perm()&layout.PrivatePermMask != 0 {
		return "", fmt.Errorf("%s is readable by other users; run chmod 600 on it", path)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	secret := strings.TrimSpace(string(b))
	if secret == "" {
		return "", fmt.Errorf("%s is empty", path)
	}
	return secret, nil
}
