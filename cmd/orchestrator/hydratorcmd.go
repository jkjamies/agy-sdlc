package main

import (
	"cmp"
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
	"time"

	adkmcp "github.com/jkjamies/agy-sdlc/internal/agent/adk/mcp"
	agymcp "github.com/jkjamies/agy-sdlc/internal/agent/agy/mcp"
	"github.com/jkjamies/agy-sdlc/internal/agent/models"
	"github.com/jkjamies/agy-sdlc/internal/hydrator/hydrator"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/orchestrator"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/tickets"
	"github.com/jkjamies/agy-sdlc/internal/platform/agentrt"
	"github.com/jkjamies/agy-sdlc/internal/platform/ctxbundle"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/publisher/publish"
)

const hydratorUsage = "usage: orchestrator hydrator status | hydrator set [--max-file-mb N] [--max-total-mb N] [--max-files N] | hydrator mcp sync | hydrator mcp status | hydrator mcp set [--tool SERVER/TOOL]... [--mode SERVER=links|ticket]... [--no-tools]"

type ticketJiraReader interface {
	HydrateData(ctx context.Context, key string) (tickets.JiraHydrateData, error)
	DownloadAttachment(ctx context.Context, contentURL string, dst io.Writer, maxBytes int64) (int64, error)
}

type ticketGitHubReader interface {
	HydrateData(ctx context.Context, key string) (tickets.GitHubHydrateData, error)
	DownloadImage(ctx context.Context, rawURL string, dst io.Writer, maxBytes int64) (int64, error)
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
		Comments:       toHydratorRemarks(d.Comments),
		ImageURLs:      d.ImageURLs,
		KnownImageURLs: d.KnownImageURLs,
		Warnings:       d.Warnings,
	}
	for _, li := range d.LinkedItems {
		out.LinkedItems = append(out.LinkedItems, hydrator.GitHubLinkedItem{
			Repo: li.Repo, Number: li.Number, IsPR: li.IsPR, Title: li.Title, State: li.State, URL: li.URL, Body: li.Body,
		})
	}
	return out, nil
}

func (a githubHydrateAdapter) DownloadImage(ctx context.Context, rawURL string, dst io.Writer, maxBytes int64) (int64, error) {
	return a.src.DownloadImage(ctx, rawURL, dst, maxBytes)
}

func toHydratorRemarks(remarks []tickets.Remark) []hydrator.Remark {
	var out []hydrator.Remark
	for _, r := range remarks {
		out = append(out, hydrator.Remark{ByOwner: r.ByOwner, Body: r.Body, Created: r.Created})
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
		Key: li.Key, Relation: li.Relation, Summary: li.Summary, Status: li.Status, URL: li.URL, Description: li.Description, Links: toLinkRefs(li.Links),
	}
}

func liveHydrator(path string, c config, ctxStore hydrator.Store) func(context.Context, store.Record, []tickets.Source, ...string) (*ctxbundle.Bundle, error) {
	cfgFn := func() (ctxbundle.Config, error) {
		edits.Lock()
		defer edits.Unlock()
		if fresh, err := loadConfig(path); err == nil {
			c = fresh
		}
		return c.hydratorConfig(), nil
	}
	return func(ctx context.Context, rec store.Record, sources []tickets.Source, extraTexts ...string) (*ctxbundle.Bundle, error) {
		src := findTicketSource(sources, rec.Source)
		for {
			off, ok := src.(offSource)
			if !ok {
				break
			}
			src = off.Source
		}
		if src == nil {
			return nil, fmt.Errorf("ticket source %q is unavailable", rec.Source)
		}
		in := hydrator.Input{
			Ticket: hydrator.Ticket{
				RecordID: rec.ID,
				Source:   rec.Ticket.Source,
				Key:      rec.Ticket.Key,
				URL:      rec.Ticket.URL,
				Title:    rec.Ticket.Title,
				Body:     rec.Ticket.Body,
			},
			ExtraTexts: extraTexts,
		}
		if js, ok := src.(ticketJiraReader); ok && rec.Ticket.Source == task.SourceJira {
			in.Jira = jiraHydrateAdapter{src: js}
		} else if gs, ok := src.(ticketGitHubReader); ok && rec.Ticket.Source == task.SourceGitHub {
			in.GitHub = githubHydrateAdapter{src: gs}
		}
		b, err := (hydrator.Hydrator{
			Store:       ctxStore,
			Config:      cfgFn,
			Now:         time.Now,
			AgentMarker: publish.AgentMarker,
		}).Hydrate(ctx, in)
		if b.Empty() {
			return nil, err
		}
		return &b, err
	}
}

type errMCPRunner struct {
	runtime string
	err     error
}

func (r errMCPRunner) RunMCPTurn(context.Context, agentrt.MCPTurnRequest) (agentrt.Run, error) {
	return agentrt.Run{Runtime: r.runtime}, r.err
}

func liveMCPHydrator(path string, c config, ctxStore hydrator.Store, ownDir, catalogPath, plansDir string, chooseModel func() (orchestrator.AgentModel, error), sandbox bool, runner hydrator.MCPRunner) func(context.Context, store.Record, *ctxbundle.Bundle, []string) (*ctxbundle.Bundle, *orchestrator.StageRun, string, error) {
	loadCurrent := func() config {
		edits.Lock()
		defer edits.Unlock()
		if fresh, err := loadConfig(path); err == nil {
			c = fresh
		}
		return c
	}
	var catFn func() (ctxbundle.MCPCatalog, bool, error)
	if trimmed := strings.TrimSpace(catalogPath); trimmed != "" {
		catFn = func() (ctxbundle.MCPCatalog, bool, error) {
			return hydrator.LoadMCPCatalog(trimmed)
		}
	}
	return func(ctx context.Context, rec store.Record, b *ctxbundle.Bundle, candidateRepos []string) (*ctxbundle.Bundle, *orchestrator.StageRun, string, error) {
		// Derive runner, tool allowlist, and hydrator model from one config snapshot
		// per call so live edits between reads cannot mix AGY and ADK settings.
		cur := loadCurrent()
		hc := cur.hydratorConfig()
		cfgFn := func() (ctxbundle.Config, error) { return hc, nil }
		modelFn := func() (string, string, error) {
			model, why := cur.resolvedAgentModel().ChooseHydrator()
			return model, why, nil
		}
		if chooseModel != nil && strings.TrimSpace(path) == "" {
			modelFn = func() (string, string, error) {
				m, err := chooseModel()
				if err != nil {
					return "", "", err
				}
				model, why := m.ChooseHydrator()
				return model, why, nil
			}
		}
		activeRunner := runner
		if activeRunner == nil {
			if cur.hydrateRuntime() == runtimeADK {
				adkCfg, err := cur.adkConfig()
				if err != nil {
					activeRunner = errMCPRunner{runtime: runtimeADK, err: err}
				} else {
					activeRunner = &adkmcp.Runner{
						ModelsConfig: adkCfg.Models,
						DefaultModel: cmp.Or(strings.TrimSpace(adkCfg.Models.HydratorModel), models.DefaultHydratorModel),
						ConfigPath:   cur.adkMCPConfigPath(ownDir),
						MaxSteps:     adkCfg.MaxSteps,
					}
				}
			} else {
				activeRunner = agymcp.Runner{
					Bin:     "agy",
					Sandbox: sandbox,
				}
			}
		}
		var inBundle ctxbundle.Bundle
		if b != nil {
			inBundle = *b
		}
		tk := hydrator.Ticket{
			RecordID:       rec.ID,
			Source:         rec.Ticket.Source,
			Key:            rec.Ticket.Key,
			URL:            rec.Ticket.URL,
			Title:          rec.Ticket.Title,
			Body:           rec.Ticket.Body,
			Repo:           rec.Ticket.Repo,
			Repos:          slices.Clone(rec.Ticket.Repos),
			CandidateRepos: slices.Clone(candidateRepos),
		}
		out, tel, err := (hydrator.Hydrator{
			Store:       ctxStore,
			Config:      cfgFn,
			Now:         time.Now,
			AgentMarker: publish.AgentMarker,
			MCP:         activeRunner,
			MCPCatalog:  catFn,
			MCPPlansDir: plansDir,
			MCPModel:    modelFn,
		}).HydrateMCP(ctx, tk, inBundle)
		var sr *orchestrator.StageRun
		var outcome string
		if tel != nil {
			sr = &orchestrator.StageRun{
				Model:        tel.Model,
				Rounds:       tel.Rounds,
				Usage:        tel.Usage,
				AgentSeconds: tel.AgentSeconds,
				FinishedAt:   tel.FinishedAt,
				Why:          tel.Why,
			}
			outcome = tel.Outcome
		}
		if out.Empty() {
			return nil, sr, outcome, err
		}
		return &out, sr, outcome, err
	}
}

func loadCachedContext(ctxStore hydrator.Store) func(string) (*ctxbundle.Bundle, error) {
	return func(recordID string) (*ctxbundle.Bundle, error) {
		b, ok, err := ctxStore.Load(recordID)
		if err != nil || !ok || b.Empty() {
			return nil, err
		}
		return &b, nil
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
	enabled := hc.MCP.EnabledTools()
	fmt.Printf("mcp enabled tools: %d\n", len(enabled))
	for _, tl := range enabled {
		srv, _, _ := ctxbundle.ParseMCPTool(tl)
		fmt.Printf("  %s (%s)\n", printable(tl), printable(hc.MCP.ServerMode(srv)))
	}
	return 0, nil
}

func hydratorSetCmd(args []string) (int, error) {
	fs, e := newFlags("hydrator set")
	var (
		maxFileMB  int
		maxTotalMB int
		maxFiles   int
	)
	fs.IntVar(&maxFileMB, "max-file-mb", 0, "per-attachment size limit in MiB (0 resets default)")
	fs.IntVar(&maxTotalMB, "max-total-mb", 0, "per-record total attachment size limit in MiB (0 resets default)")
	fs.IntVar(&maxFiles, "max-files", 0, "maximum attachments per record (0 resets default)")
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
		srv, _, _ := ctxbundle.ParseMCPTool(tl)
		fmt.Printf("  %s (%s)\n", printable(tl), printable(hc.MCP.ServerMode(srv)))
	}
	cat, synced, err := e.loadHydratorMCPCatalog()
	if err != nil {
		fmt.Printf("catalog: unreadable (%s)\n", printable(err.Error()))
		return 1, err
	}
	if !synced {
		fmt.Println("catalog: not synced yet (run orchestrator hydrator mcp sync)")
		return 0, nil
	}
	fmt.Printf("catalog: %d tools across %d servers (%d standalone, %d plugin, %d stale cache dirs ignored)\n",
		cat.ToolCount(), len(cat.Servers), cat.StandaloneCount(), cat.PluginCount(), cat.StaleCacheDirs)
	for _, srv := range cat.Servers {
		note := srv.Status
		if !srv.Cached {
			note += ", no cached tools"
		}
		fmt.Printf("  %s (%s, scope: %s): %d tools (%s)\n", printable(srv.Name), printable(srv.Source), printable(hc.MCP.ServerMode(srv.Name)), len(srv.Tools), printable(note))
	}
	return 0, nil
}

func hydratorMCPSetCmd(args []string) (int, error) {
	fs, e := newFlags("hydrator mcp set")
	var tools wordList
	var modeArgs wordList
	fs.Var(&tools, "tool", "enable an exact MCP tool as SERVER/TOOL (repeatable)")
	fs.Var(&modeArgs, "mode", "set a server's hydration scope as SERVER=links or SERVER=ticket (repeatable)")
	none := fs.Bool("no-tools", false, "disable all MCP tools")
	if err := fs.Parse(args); err != nil {
		return 1, err
	}
	if fs.NArg() > 0 {
		return 1, errors.New(hydratorUsage)
	}
	if *none && (len(tools) > 0 || len(modeArgs) > 0) {
		return 1, errors.New("--tool/--mode and --no-tools together say two things; give one")
	}
	if !*none && len(tools) == 0 {
		return 1, errors.New(hydratorUsage)
	}
	modes, err := parseMCPModeArgs(modeArgs, tools)
	if err != nil {
		return 1, err
	}
	said, err := e.saveHydratorMCP(tools, modes)
	if err != nil {
		return 1, err
	}
	fmt.Println(said)
	return 0, nil
}

func parseMCPModeArgs(rawModes, specs []string) (map[string]string, error) {
	if len(rawModes) == 0 {
		return nil, nil
	}
	enabledServers := make(map[string]bool, len(specs))
	for _, spec := range specs {
		if srv, _, ok := ctxbundle.ParseMCPTool(spec); ok {
			enabledServers[srv] = true
		}
	}
	modes := make(map[string]string, len(rawModes))
	for _, raw := range rawModes {
		srv, mode, ok := strings.Cut(strings.TrimSpace(raw), "=")
		srv, mode = strings.TrimSpace(srv), strings.TrimSpace(mode)
		if !ok || !ctxbundle.ValidMCPServer(srv) || !ctxbundle.ValidMCPMode(mode) {
			return nil, fmt.Errorf("invalid --mode value (want SERVER=%s or SERVER=%s)", ctxbundle.MCPModeLinks, ctxbundle.MCPModeTicket)
		}
		if _, dup := modes[srv]; dup {
			return nil, fmt.Errorf("duplicate --mode for server %q", srv)
		}
		if !enabledServers[srv] {
			return nil, fmt.Errorf("--mode %s requires at least one enabled --tool for %s", srv, srv)
		}
		modes[srv] = mode
	}
	return modes, nil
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
	c, cfgErr := loadConfig(e.orchPath)
	if cfgErr != nil && !errors.Is(cfgErr, os.ErrNotExist) {
		return ctxbundle.MCPCatalog{}, fmt.Errorf("load orchestrator config: %w", cfgErr)
	}
	var disc hydrator.MCPDiscoverer = agymcp.Discoverer{}
	if cfgErr == nil && c.hydrateRuntime() == runtimeADK {
		disc = adkmcp.Discoverer{ConfigPath: e.adkMCPConfigPath(c)}
	}
	syncCtx, cancel := context.WithTimeout(ctx, doctorWait)
	defer cancel()
	return hydrator.SyncMCPCatalog(syncCtx, catPath, disc)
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

func (e *env) saveHydratorMCP(specs []string, modes map[string]string) (string, error) {
	mcpCfg, err := ctxbundle.BuildMCPConfigWithModes(specs, modes)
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
