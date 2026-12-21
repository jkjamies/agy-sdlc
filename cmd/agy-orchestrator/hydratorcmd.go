package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/hydrator/hydrator"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/orchestrator"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/tickets"
	"github.com/jkjamies/agy-sdlc/internal/planner/planner"
	"github.com/jkjamies/agy-sdlc/internal/platform/app"
	"github.com/jkjamies/agy-sdlc/internal/platform/ctxbundle"
	"github.com/jkjamies/agy-sdlc/internal/platform/gitx"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/publisher/publish"
)

const hydratorUsage = "usage: agy-orchestrator hydrator status | hydrator set [--max-file-mb N] [--max-total-mb N] [--max-files N] [--max-tokens N] | hydrator mcp sync | hydrator mcp status | hydrator mcp set [--tool SERVER/TOOL]... [--no-tools]"

type ticketJiraReader interface {
	HydrateData(ctx context.Context, key string) (tickets.JiraHydrateData, error)
	DownloadAttachment(ctx context.Context, contentURL string, dst io.Writer, maxBytes int64) (int64, error)
}

type ticketGitHubReader interface {
	HydrateData(ctx context.Context, key string) (tickets.GitHubHydrateData, error)
	DownloadImage(ctx context.Context, rawURL string, dst io.Writer, maxBytes int64) (int64, error)
}

type ticketGitHubFileDownloader interface {
	DownloadFile(ctx context.Context, rawURL string, dst io.Writer, maxBytes int64) (int64, error)
}

type jiraHydrateAdapter struct{ src ticketJiraReader }

func (a jiraHydrateAdapter) HydrateData(ctx context.Context, key string) (hydrator.JiraData, error) {
	d, err := a.src.HydrateData(ctx, key)
	if err != nil {
		return hydrator.JiraData{}, err
	}
	out := hydrator.JiraData{
		DescriptionLinks: toLinkRefs(d.DescriptionLinks),
		MediaIDs:         d.MediaIDs,
		Comments:         toHydratorRemarks(d.Comments),
		CommentLinks:     toLinkRefs(d.CommentLinks),
		Warnings:         d.Warnings,
	}
	for _, mr := range d.MediaRefs {
		out.MediaRefs = append(out.MediaRefs, hydrator.MediaRef{ID: mr.ID, Alt: mr.Alt})
	}
	for _, att := range d.Attachments {
		out.Attachments = append(out.Attachments, hydrator.JiraAttachment{
			ID: att.ID, Filename: att.Filename, MIME: att.MIME, Size: att.Size, ContentURL: att.ContentURL, Created: att.Created,
		})
	}
	if d.Parent != nil {
		p := toHydratorJiraLinked(*d.Parent)
		out.Parent = &p
	}
	for _, li := range d.LinkedIssues {
		out.LinkedIssues = append(out.LinkedIssues, toHydratorJiraLinked(li))
	}
	for _, rl := range d.RemoteLinks {
		out.RemoteLinks = append(out.RemoteLinks, hydrator.JiraRemoteLink{
			URL: rl.URL, Title: rl.Title, Relationship: rl.Relationship,
		})
	}
	return out, nil
}

func (a jiraHydrateAdapter) DownloadAttachment(ctx context.Context, contentURL string, dst io.Writer, maxBytes int64) (int64, error) {
	return a.src.DownloadAttachment(ctx, contentURL, dst, maxBytes)
}

type githubHydrateAdapter struct{ src ticketGitHubReader }

func (a githubHydrateAdapter) HydrateData(ctx context.Context, key string) (hydrator.GitHubData, error) {
	d, err := a.src.HydrateData(ctx, key)
	if err != nil {
		return hydrator.GitHubData{}, err
	}
	out := hydrator.GitHubData{
		Comments:        toHydratorRemarks(d.Comments),
		ImageURLs:       d.ImageURLs,
		KnownImageURLs:  d.KnownImageURLs,
		FileURLs:        d.FileURLs,
		ResolvedRefURLs: d.ResolvedRefURLs,
		Warnings:        d.Warnings,
	}
	for _, li := range d.LinkedItems {
		out.LinkedItems = append(out.LinkedItems, hydrator.GitHubLinkedItem{
			Repo: li.Repo, Number: li.Number, IsPR: li.IsPR, Title: li.Title, State: li.State, URL: li.URL, Body: li.Body,
		})
	}
	for _, ri := range d.RefItems {
		out.RefItems = append(out.RefItems, hydrator.GitHubRefItem{
			ID: ri.ID, Kind: ri.Kind, Title: ri.Title, URL: ri.URL, Body: ri.Body,
		})
	}
	return out, nil
}

func (a githubHydrateAdapter) DownloadImage(ctx context.Context, rawURL string, dst io.Writer, maxBytes int64) (int64, error) {
	return a.src.DownloadImage(ctx, rawURL, dst, maxBytes)
}

func (a githubHydrateAdapter) DownloadFile(ctx context.Context, rawURL string, dst io.Writer, maxBytes int64) (int64, error) {
	if dl, ok := a.src.(ticketGitHubFileDownloader); ok {
		return dl.DownloadFile(ctx, rawURL, dst, maxBytes)
	}
	return a.src.DownloadImage(ctx, rawURL, dst, maxBytes)
}

type githubRefAdapter struct {
	resolver tickets.GitHubRefResolver
}

func (a githubRefAdapter) ResolveURLs(ctx context.Context, urls []string) (hydrator.GitHubRefData, error) {
	d, err := a.resolver.ResolveURLs(ctx, urls)
	out := hydrator.GitHubRefData{
		ResolvedURLs: d.ResolvedURLs,
		Warnings:     d.Warnings,
	}
	for _, it := range d.Items {
		out.Items = append(out.Items, hydrator.GitHubRefItem{
			ID: it.ID, Kind: it.Kind, Title: it.Title, URL: it.URL, Body: it.Body,
		})
	}
	return out, err
}

func toHydratorRemarks(remarks []tickets.Remark) []hydrator.Remark {
	var out []hydrator.Remark
	for _, r := range remarks {
		out = append(out, hydrator.Remark{ID: r.ID, ByOwner: r.ByOwner, Body: r.Body, Created: r.Created})
	}
	return out
}

func toLinkRefs(links []tickets.ADFLink) []hydrator.LinkRef {
	var out []hydrator.LinkRef
	for _, l := range links {
		out = append(out, hydrator.LinkRef{Text: l.Text, URL: l.URL})
	}
	return out
}

func toHydratorJiraLinked(li tickets.JiraLinkedIssue) hydrator.JiraLinkedIssue {
	return hydrator.JiraLinkedIssue{
		Key: li.Key, Relation: li.Relation, Summary: li.Summary, Status: li.Status, URL: li.URL, Description: li.Description, Links: toLinkRefs(li.Links), Comments: toHydratorRemarks(li.Comments),
	}
}

func unwrapSource(s tickets.Source) tickets.Source {
	for {
		off, ok := s.(offSource)
		if !ok {
			break
		}
		s = off.Source
	}
	return s
}

func findGitHubAPIFor(sources []tickets.Source, owner, repo string) tickets.API {
	for _, s := range sources {
		if gs, ok := unwrapSource(s).(tickets.GitHub); ok && gs.API != nil && strings.EqualFold(gs.Owner, owner) && strings.EqualFold(gs.Repository, repo) {
			return gs.API
		}
	}
	return nil
}

const maxCheckoutBlobBytes = 64 << 10

func checkoutBlobLookup(checkout, baseSHA, cloneURL string, fallback func(context.Context, string, string, string, string) ([]byte, bool)) func(context.Context, string, string, string, string) ([]byte, bool) {
	return checkoutBlobLookupFor(checkout, baseSHA, "", cloneURL, fallback)
}

func checkoutBlobLookupFor(checkout, baseSHA, fullName, cloneURL string, fallback func(context.Context, string, string, string, string) ([]byte, bool)) func(context.Context, string, string, string, string) ([]byte, bool) {
	coDir := strings.TrimSpace(checkout)
	sha := strings.ToLower(strings.TrimSpace(baseSHA))
	coOwner, coRepo, err := app.GitHubRepoFor(fullName, cloneURL, "")
	if coDir == "" || sha == "" || err != nil {
		return fallback
	}
	return func(ctx context.Context, owner, repo, rev, filePath string) ([]byte, bool) {
		revLower := strings.ToLower(strings.TrimSpace(rev))
		sameRepo := strings.EqualFold(owner, coOwner) && strings.EqualFold(repo, coRepo)
		sameRev := len(revLower) >= 7 && len(revLower) <= len(sha) && strings.HasPrefix(sha, revLower)
		if sameRepo && sameRev {
			if data, ok := readCheckoutBlob(coDir, filePath); ok {
				return data, true
			}
		}
		if fallback != nil {
			return fallback(ctx, owner, repo, rev, filePath)
		}
		return nil, false
	}
}

func readCheckoutBlob(checkout, filePath string) ([]byte, bool) {
	if !validCheckoutRelPath(filePath) {
		return nil, false
	}
	cur, err := os.OpenRoot(checkout)
	if err != nil {
		return nil, false
	}
	defer func() { _ = cur.Close() }()
	segs := strings.Split(filePath, "/")
	for _, seg := range segs[:len(segs)-1] {
		info, err := cur.Lstat(seg)
		if err != nil || !info.IsDir() {
			return nil, false
		}
		next, err := cur.OpenRoot(seg)
		if err != nil {
			return nil, false
		}
		_ = cur.Close()
		cur = next
	}
	leaf := segs[len(segs)-1]
	info, err := cur.Lstat(leaf)
	if err != nil || !info.Mode().IsRegular() {
		return nil, false
	}
	f, err := cur.OpenFile(leaf, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	got, err := f.Stat()
	if err != nil || !got.Mode().IsRegular() || !os.SameFile(info, got) {
		return nil, false
	}
	data, err := io.ReadAll(io.LimitReader(f, maxCheckoutBlobBytes))
	if err != nil {
		return nil, false
	}
	return data, true
}

func validCheckoutRelPath(p string) bool {
	if p == "" || strings.HasPrefix(p, "/") || strings.ContainsRune(p, '\\') || strings.IndexByte(p, 0) >= 0 {
		return false
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "" || seg == "." || seg == ".." || strings.EqualFold(seg, ".git") {
			return false
		}
	}
	return true
}

func localBlobLookup(reposFn func() ([]repoconfig.Config, error), stateDir string) func(context.Context, string, string, string, string) ([]byte, bool) {
	if reposFn == nil || strings.TrimSpace(stateDir) == "" {
		return nil
	}
	copies := gitx.Copies{
		Dir:   filepath.Join(stateDir, "copies"),
		Locks: filepath.Join(stateDir, layout.LocksDir),
	}
	return func(ctx context.Context, owner, repo, rev, filePath string) ([]byte, bool) {
		cfgs, err := reposFn()
		if err != nil {
			return nil, false
		}
		for _, cfg := range cfgs {
			o, r, err := app.GitHubRepoFor(cfg.FullName, cfg.CloneURL, "")
			if err == nil && strings.EqualFold(o, owner) && strings.EqualFold(r, repo) {
				return copies.Blob(ctx, cfg.CloneURL, rev, filePath)
			}
		}
		return nil, false
	}
}

type unavailableJiraSource struct{ err error }

func (u unavailableJiraSource) HydrateData(context.Context, string) (hydrator.JiraData, error) {
	return hydrator.JiraData{}, u.err
}

func (u unavailableJiraSource) DownloadAttachment(context.Context, string, io.Writer, int64) (int64, error) {
	return 0, u.err
}

type unavailableGitHubSource struct{ err error }

func (u unavailableGitHubSource) HydrateData(context.Context, string) (hydrator.GitHubData, error) {
	return hydrator.GitHubData{}, u.err
}

func (u unavailableGitHubSource) DownloadImage(context.Context, string, io.Writer, int64) (int64, error) {
	return 0, u.err
}

type unifiedHydratorOptions struct {
	orchPath       string
	baseConfig     config
	ctxStore       hydrator.Store
	sourcesFn      func(context.Context) ([]tickets.Source, error)
	ghAPIFor       func(ctx context.Context, owner, repo string) (tickets.API, error)
	localBlob      func(context.Context, string, string, string, string) ([]byte, bool)
	loadDiscussion func(recordID string) ([]hydrator.DiscussionRound, []string)
	loadTriage     func(recordID string) *hydrator.TriageContext
	catalogPath    string
	plansDir       string
	stateRoot      string
	workRoot       string
	ownRoot        string
	chooseModel    func() (orchestrator.AgentModel, error)
	sandbox        bool
	runner         hydrator.MCPRunner
}

type unifiedHydrator struct {
	h              hydrator.Hydrator
	sourcesFn      func(context.Context) ([]tickets.Source, error)
	ghAPIFor       func(ctx context.Context, owner, repo string) (tickets.API, error)
	localBlob      func(context.Context, string, string, string, string) ([]byte, bool)
	loadDiscussion func(recordID string) ([]hydrator.DiscussionRound, []string)
	loadTriage     func(recordID string) *hydrator.TriageContext
}

func newUnifiedHydrator(opts unifiedHydratorOptions) *unifiedHydrator {
	cfg := opts.baseConfig
	cfgFn := func() (ctxbundle.Config, error) {
		edits.Lock()
		defer edits.Unlock()
		if fresh, err := loadConfig(opts.orchPath); err == nil {
			cfg = fresh
		}
		return cfg.hydratorConfig(), nil
	}
	var catFn func() (ctxbundle.MCPCatalog, bool, error)
	if trimmed := strings.TrimSpace(opts.catalogPath); trimmed != "" {
		catFn = func() (ctxbundle.MCPCatalog, bool, error) {
			return hydrator.LoadMCPCatalog(trimmed)
		}
	}
	runner := opts.runner
	if runner == nil {
		runner = hydrator.AgyMCPRunner{
			Bin:       "agy",
			PlansDir:  opts.plansDir,
			StateRoot: opts.stateRoot,
			WorkRoot:  opts.workRoot,
			OwnRoot:   opts.ownRoot,
			Sandbox:   opts.sandbox,
			Model: func() (string, string, error) {
				if opts.chooseModel == nil {
					return task.DefaultHydratorModel, "the built-in default", nil
				}
				m, err := opts.chooseModel()
				if err != nil {
					return "", "", err
				}
				model, why := m.ChooseHydrator()
				return model, why, nil
			},
		}
	}
	return &unifiedHydrator{
		h: hydrator.Hydrator{
			Store:       opts.ctxStore,
			Config:      cfgFn,
			Now:         time.Now,
			AgentMarker: publish.AgentMarker,
			MCP:         runner,
			MCPCatalog:  catFn,
		},
		sourcesFn:      opts.sourcesFn,
		ghAPIFor:       opts.ghAPIFor,
		localBlob:      opts.localBlob,
		loadDiscussion: opts.loadDiscussion,
		loadTriage:     opts.loadTriage,
	}
}

func (u *unifiedHydrator) hydrate(ctx context.Context, sourceName string, in hydrator.AllInput, baseSHA, fullName, cloneURL string) (*ctxbundle.Bundle, *orchestrator.StageRun, string, error) {
	var sources []tickets.Source
	if u.sourcesFn != nil {
		sources, _ = u.sourcesFn(ctx)
	}
	blobLookup := checkoutBlobLookupFor(in.Checkout, baseSHA, fullName, cloneURL, u.localBlob)
	src := findHydrateTicketSource(sources, sourceName, in.Ticket.Source, in.Ticket.Repo, in.Ticket.Key)
	if src != nil {
		if js, ok := src.(ticketJiraReader); ok && in.Ticket.Source == task.SourceJira {
			in.Jira = jiraHydrateAdapter{src: js}
		} else if gs, ok := src.(tickets.GitHub); ok && in.Ticket.Source == task.SourceGitHub {
			if blobLookup != nil {
				gs.LocalBlob = blobLookup
			}
			in.GitHub = githubHydrateAdapter{src: gs}
		} else if gs, ok := src.(ticketGitHubReader); ok && in.Ticket.Source == task.SourceGitHub {
			in.GitHub = githubHydrateAdapter{src: gs}
		}
	} else if u.sourcesFn != nil {
		unavail := fmt.Errorf("ticket source %q is unavailable", sourceName)
		switch in.Ticket.Source {
		case task.SourceJira:
			in.Jira = unavailableJiraSource{err: unavail}
		case task.SourceGitHub:
			in.GitHub = unavailableGitHubSource{err: unavail}
		}
	}
	if len(sources) > 0 || u.ghAPIFor != nil || blobLookup != nil {
		type cachedAPI struct {
			api tickets.API
			err error
		}
		cache := map[string]cachedAPI{}
		apiFor := func(ctx context.Context, owner, repo string) (tickets.API, error) {
			key := strings.ToLower(owner + "/" + repo)
			if got, ok := cache[key]; ok {
				return got.api, got.err
			}
			if api := findGitHubAPIFor(sources, owner, repo); api != nil {
				cache[key] = cachedAPI{api: api}
				return api, nil
			}
			if u.ghAPIFor != nil {
				api, err := u.ghAPIFor(ctx, owner, repo)
				cache[key] = cachedAPI{api: api, err: err}
				return api, err
			}
			cache[key] = cachedAPI{}
			return nil, nil
		}
		in.GitHubRefs = githubRefAdapter{resolver: tickets.GitHubRefResolver{APIFor: apiFor, LocalBlob: blobLookup}}
	}
	out, tel, err := u.h.HydrateAll(ctx, in)
	sr, outcome := mcpStageRun(tel)
	if out.Empty() {
		return nil, sr, outcome, err
	}
	return &out, sr, outcome, err
}

func toHydratorDiscussionRounds(rounds []store.DiscussionRound) []hydrator.DiscussionRound {
	if len(rounds) == 0 {
		return nil
	}
	out := make([]hydrator.DiscussionRound, len(rounds))
	for i, rd := range rounds {
		out[i] = hydrator.DiscussionRound{
			ID:         rd.ID,
			AskedAt:    rd.AskedAt,
			At:         rd.At,
			CommentIDs: slices.Clone(rd.CommentIDs),
			Questions:  slices.Clone(rd.Questions),
			Reply:      rd.Reply,
			Truncated:  rd.Truncated,
			StagedFile: rd.StagedFile,
			SHA256:     rd.SHA256,
			Size:       rd.Size,
		}
	}
	return out
}

func loadDiscussionFromTable(table store.Dir) func(recordID string) ([]hydrator.DiscussionRound, []string) {
	return func(recordID string) ([]hydrator.DiscussionRound, []string) {
		rec, ok, err := table.Get(recordID)
		if err != nil || !ok {
			return nil, nil
		}
		return toHydratorDiscussionRounds(rec.DiscussionRounds), slices.Clone(rec.Discussion)
	}
}

func toHydratorTriageContext(tc *store.TriageContext) *hydrator.TriageContext {
	if tc == nil {
		return nil
	}
	return &hydrator.TriageContext{
		At:            tc.At,
		Notes:         tc.Notes,
		RelevantFiles: slices.Clone(tc.RelevantFiles),
		Truncated:     tc.Truncated,
		StagedFile:    tc.StagedFile,
		SHA256:        tc.SHA256,
		Size:          tc.Size,
	}
}

func loadTriageFromTable(table store.Dir) func(recordID string) *hydrator.TriageContext {
	return func(recordID string) *hydrator.TriageContext {
		rec, ok, err := table.Get(recordID)
		if err != nil || !ok {
			return nil
		}
		return toHydratorTriageContext(rec.TriageContext)
	}
}

func (u *unifiedHydrator) fallbackFunc() func(context.Context, store.Record, planner.HydrateScope) (*ctxbundle.Bundle, *orchestrator.StageRun, string, error) {
	return func(ctx context.Context, rec store.Record, scope planner.HydrateScope) (*ctxbundle.Bundle, *orchestrator.StageRun, string, error) {
		return u.hydrate(ctx, rec.Source, hydrator.AllInput{
			Ticket: hydrator.Ticket{
				RecordID: rec.ID,
				Source:   rec.Ticket.Source,
				Key:      rec.Ticket.Key,
				URL:      rec.Ticket.URL,
				Title:    rec.Ticket.Title,
				Body:     rec.Ticket.Body,
				Repo:     rec.Ticket.Repo,
				Repos:    slices.Clone(rec.Ticket.Repos),
			},
			Scope:            hydrator.MCPScope(scope),
			DiscussionRounds: toHydratorDiscussionRounds(rec.DiscussionRounds),
			LegacyDiscussion: slices.Clone(rec.Discussion),
			TriageContext:    toHydratorTriageContext(rec.TriageContext),
		}, "", "", "")
	}
}

func (u *unifiedHydrator) checkoutFunc() func(context.Context, planner.HydrateRequest) (*ctxbundle.Bundle, *planner.StageRun, string, error) {
	return func(ctx context.Context, req planner.HydrateRequest) (*ctxbundle.Bundle, *planner.StageRun, string, error) {
		var (
			rounds []hydrator.DiscussionRound
			legacy []string
			triage *hydrator.TriageContext
		)
		if u.loadDiscussion != nil && req.Input.ID != "" {
			rounds, legacy = u.loadDiscussion(req.Input.ID)
		}
		if u.loadTriage != nil && req.Input.ID != "" {
			triage = u.loadTriage(req.Input.ID)
		}
		return u.hydrate(ctx, req.Input.SourceName, hydrator.AllInput{
			Ticket: hydrator.Ticket{
				RecordID: req.Input.ID,
				Source:   req.Input.Source,
				Key:      req.Input.Key,
				URL:      req.Input.URL,
				Title:    req.Input.Title,
				Body:     req.Input.Body,
				Repo:     req.Input.Repo,
			},
			Scope:            hydrator.MCPScope(req.Scope),
			Checkout:         req.Checkout,
			RepoFiles:        req.RepoFiles,
			DiscussionRounds: rounds,
			LegacyDiscussion: legacy,
			TriageContext:    triage,
		}, req.BaseSHA, req.FullName, req.CloneURL)
	}
}

func findHydrateTicketSource(sources []tickets.Source, sourceName, ticketSource, repo, key string) tickets.Source {
	if sourceName != "" {
		if s := findTicketSource(sources, sourceName); s != nil {
			return unwrapSource(s)
		}
	}
	if ticketSource == task.SourceJira {
		if s := findTicketSource(sources, task.SourceJira); s != nil {
			return unwrapSource(s)
		}
	}
	if ticketSource == task.SourceGitHub {
		if repo != "" {
			if s := findTicketSource(sources, "github:"+repo); s != nil {
				return unwrapSource(s)
			}
		}
		if prefix, _, hasHash := strings.Cut(key, "#"); hasHash {
			if owner, repoName, ok := strings.Cut(prefix, "/"); ok {
				for _, s := range sources {
					if gs, isGH := unwrapSource(s).(tickets.GitHub); isGH && strings.EqualFold(gs.Owner, owner) && strings.EqualFold(gs.Repository, repoName) {
						return gs
					}
				}
			}
		}
	}
	return nil
}

func mcpStageRun(tel *hydrator.MCPTelemetry) (*orchestrator.StageRun, string) {
	if tel == nil {
		return nil, ""
	}
	return &orchestrator.StageRun{
		Model:        tel.Model,
		Rounds:       tel.Rounds,
		Usage:        tel.Usage,
		AgentSeconds: tel.AgentSeconds,
		FinishedAt:   tel.FinishedAt,
		Why:          tel.Why,
	}, tel.Outcome
}

func loadCachedContext(ctxStore hydrator.Store) func(string) (*ctxbundle.Bundle, error) {
	return func(recordID string) (*ctxbundle.Bundle, error) {
		b, ok, err := ctxStore.Load(recordID)
		if err != nil || !ok || b.Empty() {
			return nil, err
		}
		bounded := b.InlineBounded(ctxbundle.DefaultMaxInlineBytes)
		return &bounded, nil
	}
}

func findTicketSource(sources []tickets.Source, name string) tickets.Source {
	for _, s := range sources {
		if s.Name() == name {
			return s
		}
	}
	return nil
}

func hydratorCmd(args []string) (int, error) {
	if len(args) == 0 {
		return 1, errors.New(hydratorUsage)
	}
	switch args[0] {
	case "status":
		return hydratorStatusCmd(args[1:])
	case "set":
		return hydratorSetCmd(args[1:])
	case "mcp":
		return hydratorMCPCmd(args[1:])
	default:
		return 1, errors.New(hydratorUsage)
	}
}

func hydratorStatusCmd(args []string) (int, error) {
	fs, e := newFlags("hydrator status")
	if err := fs.Parse(args); err != nil {
		return 1, err
	}
	if fs.NArg() > 0 {
		return 1, errors.New(hydratorUsage)
	}
	c, err := loadConfig(e.orchPath)
	if err != nil {
		return 1, err
	}
	hc := c.hydratorConfig()
	lim := hc.EffectiveLimits()
	fmt.Printf("max file mb: %d\n", lim.MaxFileBytes>>20)
	fmt.Printf("max total mb: %d\n", lim.MaxTotalBytes>>20)
	fmt.Printf("max files: %d\n", lim.MaxFiles)
	fmt.Printf("max tokens: %d\n", lim.MaxTokens)
	enabled := hc.MCP.EnabledTools()
	fmt.Printf("mcp enabled tools: %d\n", len(enabled))
	for _, tl := range enabled {
		fmt.Printf("  %s\n", printable(tl))
	}
	return 0, nil
}

func hydratorSetCmd(args []string) (int, error) {
	fs, e := newFlags("hydrator set")
	var (
		maxFileMB  int
		maxTotalMB int
		maxFiles   int
		maxTokens  int64
	)
	fs.IntVar(&maxFileMB, "max-file-mb", 0, "per-attachment size limit in MiB (0 resets default)")
	fs.IntVar(&maxTotalMB, "max-total-mb", 0, "per-record total attachment size limit in MiB (0 resets default)")
	fs.IntVar(&maxFiles, "max-files", 0, "maximum attachments per record (0 resets default)")
	fs.Int64Var(&maxTokens, "max-tokens", 0, "live token ceiling per MCP hydration pass (0 resets default)")
	if err := fs.Parse(args); err != nil {
		return 1, err
	}
	if fs.NArg() > 0 {
		return 1, errors.New(hydratorUsage)
	}
	setFlags := map[string]bool{}
	fs.Visit(func(f *flag.Flag) {
		if strings.HasPrefix(f.Name, "max-") {
			setFlags[f.Name] = true
		}
	})
	if len(setFlags) == 0 {
		return 1, errors.New(hydratorUsage)
	}
	said, err := e.editHydrator(func(hc *ctxbundle.Config) error {
		if setFlags["max-file-mb"] {
			hc.Limits.MaxFileMB = maxFileMB
		}
		if setFlags["max-total-mb"] {
			hc.Limits.MaxTotalMB = maxTotalMB
		}
		if setFlags["max-files"] {
			hc.Limits.MaxFiles = maxFiles
		}
		if setFlags["max-tokens"] {
			hc.Limits.MaxTokens = maxTokens
		}
		return nil
	}, "Saved context hydrator limits; active from the next pass.")
	if err != nil {
		return 1, err
	}
	fmt.Println(said)
	return 0, nil
}

func hydratorMCPCmd(args []string) (int, error) {
	if len(args) == 0 {
		return 1, errors.New(hydratorUsage)
	}
	switch args[0] {
	case "sync":
		return hydratorMCPSyncCmd(args[1:])
	case "status":
		return hydratorMCPStatusCmd(args[1:])
	case "set":
		return hydratorMCPSetCmd(args[1:])
	default:
		return 1, errors.New(hydratorUsage)
	}
}

func hydratorMCPSyncCmd(args []string) (int, error) {
	fs, e := newFlags("hydrator mcp sync")
	if err := fs.Parse(args); err != nil {
		return 1, err
	}
	if fs.NArg() > 0 {
		return 1, errors.New(hydratorUsage)
	}
	cat, err := e.syncHydratorMCP(context.Background())
	if err != nil {
		return 1, err
	}
	fmt.Printf("synced %d tools across %d servers (%d standalone, %d plugin, %d stale cache dirs ignored)\n",
		cat.ToolCount(), len(cat.Servers), cat.StandaloneCount(), cat.PluginCount(), cat.StaleCacheDirs)
	for _, srv := range cat.Servers {
		note := srv.Status
		if !srv.Cached {
			note += ", no cached tools"
		}
		fmt.Printf("  %s (%s, %s): %d tools\n", printable(srv.Name), printable(srv.Source), printable(note), len(srv.Tools))
	}
	for _, w := range cat.Warnings {
		fmt.Printf("warning: %s\n", printable(w))
	}
	return 0, nil
}

func hydratorMCPStatusCmd(args []string) (int, error) {
	fs, e := newFlags("hydrator mcp status")
	if err := fs.Parse(args); err != nil {
		return 1, err
	}
	if fs.NArg() > 0 {
		return 1, errors.New(hydratorUsage)
	}
	c, err := loadConfig(e.orchPath)
	if err != nil {
		return 1, err
	}
	hc := c.hydratorConfig()
	enabled := hc.MCP.EnabledTools()
	fmt.Printf("enabled tools: %d\n", len(enabled))
	for _, tl := range enabled {
		fmt.Printf("  %s\n", printable(tl))
	}
	cat, synced, err := e.loadHydratorMCPCatalog()
	if err != nil {
		fmt.Printf("catalog: unreadable (%s)\n", printable(err.Error()))
		return 1, err
	}
	if !synced {
		fmt.Println("catalog: not synced yet (run agy-orchestrator hydrator mcp sync)")
		return 0, nil
	}
	fmt.Printf("catalog: %d tools across %d servers (%d standalone, %d plugin, %d stale cache dirs ignored)\n",
		cat.ToolCount(), len(cat.Servers), cat.StandaloneCount(), cat.PluginCount(), cat.StaleCacheDirs)
	for _, srv := range cat.Servers {
		note := srv.Status
		if !srv.Cached {
			note += ", no cached tools"
		}
		fmt.Printf("  %s (%s): %d tools (%s)\n", printable(srv.Name), printable(srv.Source), len(srv.Tools), printable(note))
	}
	return 0, nil
}

func hydratorMCPSetCmd(args []string) (int, error) {
	fs, e := newFlags("hydrator mcp set")
	var tools wordList
	fs.Var(&tools, "tool", "enable an exact MCP tool as SERVER/TOOL (repeatable)")
	none := fs.Bool("no-tools", false, "disable all MCP tools")
	if err := fs.Parse(args); err != nil {
		return 1, err
	}
	if fs.NArg() > 0 {
		return 1, errors.New(hydratorUsage)
	}
	if *none && len(tools) > 0 {
		return 1, errors.New("--tool and --no-tools together say two things; give one")
	}
	if !*none && len(tools) == 0 {
		return 1, errors.New(hydratorUsage)
	}
	said, err := e.saveHydratorMCP(tools)
	if err != nil {
		return 1, err
	}
	fmt.Println(said)
	return 0, nil
}

func (e *env) mcpCatalogPath() (string, error) {
	own, err := filepath.Abs(e.stateRoot)
	if err != nil {
		return "", err
	}
	return hydrator.MCPCatalogPath(own), nil
}

func (e *env) syncHydratorMCP(ctx context.Context) (ctxbundle.MCPCatalog, error) {
	catPath, err := e.mcpCatalogPath()
	if err != nil {
		return ctxbundle.MCPCatalog{}, err
	}
	syncCtx, cancel := context.WithTimeout(ctx, doctorWait)
	defer cancel()
	return (hydrator.MCPDiscoverer{}).Sync(syncCtx, catPath)
}

func (e *env) loadHydratorMCPCatalog() (ctxbundle.MCPCatalog, bool, error) {
	path, err := e.mcpCatalogPath()
	if err != nil {
		return ctxbundle.MCPCatalog{}, false, err
	}
	return hydrator.LoadMCPCatalog(path)
}

func (e *env) saveHydratorLimits(limits ctxbundle.LimitsConfig) (string, error) {
	return e.editHydrator(func(hc *ctxbundle.Config) error {
		hc.Limits = limits
		return nil
	}, "Saved context hydrator limits; active from the next pass.")
}

func (e *env) saveHydratorMCP(specs []string) (string, error) {
	mcpCfg, err := ctxbundle.BuildMCPConfig(specs)
	if err != nil {
		return "", err
	}
	msg := "Cleared hydrator MCP tools."
	if n := mcpCfg.Count(); n == 1 {
		msg = "Saved 1 hydrator MCP tool."
	} else if n > 1 {
		msg = fmt.Sprintf("Saved %d hydrator MCP tools.", n)
	}
	return e.editHydrator(func(hc *ctxbundle.Config) error {
		hc.MCP = mcpCfg
		return nil
	}, msg)
}

func (e *env) editHydrator(fn func(*ctxbundle.Config) error, successMsg string) (string, error) {
	err := e.editConfig(func(m map[string]json.RawMessage) error {
		var hc ctxbundle.Config
		if raw, ok := m["hydrator"]; ok {
			if err := json.Unmarshal(raw, &hc); err != nil {
				return fmt.Errorf("hydrator: %w", err)
			}
		}
		if err := fn(&hc); err != nil {
			return err
		}
		if err := hc.Validate(); err != nil {
			return err
		}
		if hc.IsDefault() {
			delete(m, "hydrator")
			return nil
		}
		b, err := json.Marshal(hc)
		if err != nil {
			return err
		}
		m["hydrator"] = b
		return nil
	}, nil)
	if err != nil {
		return "", err
	}
	return successMsg, nil
}
