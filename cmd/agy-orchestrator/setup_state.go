package main

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/doctor"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/orchestrator"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/page"
	"github.com/jkjamies/agy-sdlc/internal/platform/app"
	"github.com/jkjamies/agy-sdlc/internal/platform/ctxbundle"
	"github.com/jkjamies/agy-sdlc/internal/platform/githubauth"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

// State is how setup stands.
func (s *setup) State() page.SetupState {
	var st page.SetupState
	s.mu.Lock()
	st.Notify = s.notifier != nil
	s.mu.Unlock()
	st.Restart = s.restart != nil
	c, hasJiraToken, err := s.loadConfigState()
	if err != nil {
		st.Problem = err.Error()
	}
	var owners map[string]string
	st.Accounts, st.Defaults, st.AccountsProblem, owners = s.accountsState(c.GitHub)
	if c.Notify != nil {
		st.Notify = *c.Notify
	}
	st.Agent = agentModelState(c.AgentModel)
	mcpCat, mcpSynced, mcpErr := s.e.loadHydratorMCPCatalog()
	st.Hydrator = hydratorPageState(c.hydratorConfig(), mcpCat, mcpSynced, mcpErr)
	st.Verifier = verifierPageState(c.verifierConfig())
	st.Jira = s.jiraState(c.Jira, hasJiraToken)
	st.Teams = teamsState(c.Teams)
	st.Schedules = scheduleStates(c.Schedules)
	entries := s.e.localRepos()
	st.Agy = s.agyState(entries)
	st.Repos = repoStates(entries, c.GitHub, owners)
	return st
}

func (s *setup) accountsState(overrides []githubRepo) ([]page.GitHubAccountState, page.GitHubDefaultsState, string, map[string]string) {
	defsState := s.defaultsState()
	reg, err := s.e.registry()
	if err != nil {
		return nil, defsState, err.Error(), nil
	}
	counts := map[string]int{}
	for _, g := range overrides {
		if !g.Ambiguous && g.Account != "" {
			counts[g.Account]++
		}
	}
	now := time.Now()
	owners := make(map[string]string, len(reg.Order))
	accounts := make([]page.GitHubAccountState, 0, len(reg.Order))
	for _, id := range reg.Order {
		acct := reg.Accounts[id]
		ac, rerr := reg.ResolveAccount(id)
		if rerr != nil {
			accounts = append(accounts, page.GitHubAccountState{ID: id, AuthMode: acct.AuthMode, Owner: acct.Owner, BoundRepos: counts[id], Problem: rerr.Error()})
			continue
		}
		ac = s.e.applySingleLoginOverride(ac, len(reg.Order))
		owners[id] = ac.Owner
		author := acct.CommitAuthor
		if author == "" {
			author = ac.CommitAuthor
		}
		reviewBotsMode := "inherit"
		if acct.ReviewBots != nil {
			if len(acct.ReviewBots) == 0 {
				reviewBotsMode = "none"
			} else {
				reviewBotsMode = "custom"
			}
		}
		_, cacheErr := os.Lstat(app.RepoCachePathFor(ac.LoginPath()))
		st := page.GitHubAccountState{
			ID:             id,
			AuthMode:       ac.AuthMode,
			Owner:          ac.Owner,
			ClientID:       ac.ClientID,
			CommitAuthor:   author,
			API:            acct.API,
			Web:            acct.Web,
			BoundRepos:     counts[id],
			CapLabel:       acct.CapLabel,
			ReviewBotsMode: reviewBotsMode,
			ReviewBots:     strings.Join(acct.ReviewBots, ", "),
			HasRepoCache:   cacheErr == nil,
		}
		if acct.MaxRounds != 0 {
			st.MaxRounds = strconv.Itoa(acct.MaxRounds)
		}
		t, lerr := githubauth.Store{Path: ac.LoginPath()}.Load()
		switch {
		case errors.Is(lerr, githubauth.ErrLoginNeeded):
		case lerr != nil:
			st.Problem = lerr.Error()
		case ac.IsTokenAuth() && !githubauth.IsFineGrainedToken(t.Access):
			st.WrongTokenType = true
			st.Problem = "The saved login isn't a fine-grained personal access token, which token mode needs: save one below."
		case !ac.IsTokenAuth() && githubauth.IsFineGrainedToken(t.Access):
			st.WrongTokenType = true
			st.Problem = "The saved login is a personal access token, and App mode needs a login through the App: sign in again."
		default:
			st.Login, st.Renews, st.Lasts = t.Login, t.AccessExpires, t.RefreshExpires
			st.NotOwner = !strings.EqualFold(t.Login, ac.Owner)
			if ac.IsTokenAuth() && !t.AccessExpires.IsZero() && !now.Before(t.AccessExpires) {
				st.Expired = true
			} else if !ac.IsTokenAuth() && !t.RefreshExpires.IsZero() && !now.Before(t.RefreshExpires) {
				st.Expired = true
			}
		}
		accounts = append(accounts, st)
	}
	return accounts, defsState, "", owners
}

func (s *setup) defaultsState() page.GitHubDefaultsState {
	var st page.GitHubDefaultsState
	defs, err := app.LoadDefaults(s.e.appPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		st.Problem = err.Error()
		return st
	}
	if defs.MaxRounds != 0 {
		st.MaxRounds = strconv.Itoa(defs.MaxRounds)
	}
	st.CapLabel = defs.CapLabel
	st.ReviewBots = strings.Join(defs.ReviewBots, ", ")
	return st
}

func (s *setup) loadConfigState() (config, bool, error) {
	edits.Lock()
	defer edits.Unlock()
	c, err := loadConfig(s.e.orchPath)
	hasJiraToken := false
	if j := c.Jira; j != nil {
		_, terr := readSecret(app.ExpandHome(j.TokenFile))
		hasJiraToken = terr == nil
	} else if err == nil {
		s.e.clearSavedJiraProjects()
	}
	return c, hasJiraToken, err
}

func agentModelState(m *orchestrator.AgentModel) page.AgentModelState {
	st := page.AgentModelState{
		Builtin:         task.DefaultModel,
		BuiltinRoute:    task.DefaultRouteModel,
		BuiltinTriage:   task.DefaultTriageModel,
		BuiltinPlan:     task.DefaultPlanModel,
		BuiltinReview:   task.DefaultReviewModel,
		BuiltinHydrator: task.DefaultHydratorModel,
		BuiltinVerify:   task.DefaultVerifyModel,
	}
	if m == nil {
		return st
	}
	lines := make([]string, 0, len(m.Rules))
	for _, r := range m.Rules {
		lines = append(lines, r.String())
	}
	st.Default, st.Route, st.Triage, st.Plan, st.Review, st.Hydrator, st.Verify, st.Rules = m.Default, m.Route, m.Triage, m.Plan, m.Review, m.Hydrator, m.Verify, strings.Join(lines, "\n")
	return st
}

func (s *setup) jiraState(j *jiraConfig, hasToken bool) page.JiraState {
	if j == nil {
		var st page.JiraState
		if preview, ok := s.e.takeJiraPreview(); ok {
			st.Discovered = preview.Projects
			st.Manual = preview.Manual
			st.PreviewID = preview.ID
		}
		return st
	}
	discovered, manual := s.e.loadJiraProjects(j.BaseURL)
	var previewID string
	if preview, ok := s.e.takeJiraPreview(); ok {
		discovered = preview.Projects
		manual = preview.Manual
		previewID = preview.ID
	}
	return page.JiraState{
		Site:       j.BaseURL,
		Email:      j.Email,
		Projects:   projectLines(j.Projects),
		Discovered: discovered,
		Manual:     manual,
		PreviewID:  previewID,
		HasToken:   hasToken,
		CloudID:    j.CloudID,
		Off:        j.Off,
	}
}

func teamsState(tc *teamsConfig) page.TeamsState {
	if tc == nil {
		return page.TeamsState{}
	}
	_, werr := readSecret(app.ExpandHome(tc.WebhookFile))
	return page.TeamsState{HasWebhook: werr == nil, Off: tc.Off}
}

func scheduleStates(schedules []orchestrator.Schedule) []page.ScheduleState {
	var out []page.ScheduleState
	for _, sc := range schedules {
		out = append(out, page.ScheduleState{
			ID:      sc.ID,
			Repo:    sc.Repo,
			Title:   sc.Title,
			Prompt:  sc.Prompt,
			Cadence: sc.Cadence,
			Day:     sc.Day,
			At:      sc.At,
			When:    sc.When(),
			PR:      sc.PR,
			Branch:  orchestrator.ScheduleBranchFor(sc.ID),
			Off:     sc.Off,
		})
	}
	return out
}

func repoStates(entries []repoEntry, overrides []githubRepo, owners map[string]string) []page.RepoState {
	var out []page.RepoState
	for _, en := range entries {
		name := en.Name
		i := slices.IndexFunc(overrides, func(g githubRepo) bool { return g.Repo == name })
		r := page.RepoState{Name: name}
		if i >= 0 {
			g := overrides[i]
			r.Account = g.Account
			r.Ambiguous = g.Ambiguous
			r.FullName = g.FullName
			if r.Account != "" && owners != nil {
				r.AccountOwner = owners[r.Account]
			}
			r.Tickets = !g.Off
			r.Starred = g.Starred
			r.CustomBase = g.CustomBase
			r.Configured = g.HasBaseSettings()
			fillRepoOverrideState(&r, g)
			fillRepoUIVerifyState(&r, g)
		}
		cfg := en.Cfg
		r.CloneURL, r.Base, r.Model, r.Reviewers, r.Sandboxed = cfg.CloneURL, cfg.BaseBranch, cfg.Model, cfg.Reviewers, cfg.SandboxChecks
		r.ReviewProvider = cfg.EffectiveReviewProvider()
		r.CodeRabbitOff, r.CodeRabbitDeepOff, r.CodeRabbitPROff, r.CodeRabbitMinSeverity, r.CodeRabbitVerify = cfg.CodeRabbitOff, cfg.CodeRabbitDeepOff, cfg.CodeRabbitPROff, cfg.CodeRabbitMinSeverity, cfg.CodeRabbitVerify
		r.IgnoreChecks = cfg.IgnoreChecks
		for _, ch := range cfg.Checks {
			r.Checks = append(r.Checks, ch.Name+": "+strings.Join(ch.Command, " "))
		}
		if en.Err == nil {
			if r.FullName == "" && cfg.FullName != "" {
				r.FullName = cfg.FullName
			}
			r.Limits = fmt.Sprintf("%d check fixes · minor ≥ %d", cfg.Budget.CheckFixes(), cfg.Budget.Minors())
		} else {
			r.Problem = en.Err.Error()
			if i >= 0 {
				g := overrides[i]
				if r.CloneURL == "" {
					r.CloneURL = g.CloneURL
				}
				if r.Base == "" {
					r.Base = g.BaseBranch
				}
				if r.Model == "" {
					r.Model = g.Model
				}
				if len(r.Reviewers) == 0 {
					r.Reviewers = g.Reviewers
				}
				if len(r.IgnoreChecks) == 0 {
					r.IgnoreChecks = g.IgnoreChecks
				}
				r.ReviewProvider = g.EffectiveReviewProvider()
				r.CodeRabbitOff = g.CodeRabbitOff
				r.CodeRabbitDeepOff = g.CodeRabbitDeepOff
				r.CodeRabbitPROff = g.CodeRabbitPROff
				r.CodeRabbitMinSeverity = g.CodeRabbitMinSeverity
				r.CodeRabbitVerify = g.CodeRabbitVerify
				r.Sandboxed = g.SandboxChecks
			}
		}
		out = append(out, r)
	}
	return out
}

// agyState is how agy's settings stand with the rules it needs.
func (s *setup) agyState(entries []repoEntry) page.AgyState {
	st := page.AgyState{Settings: s.settings}
	w, err := resolved(s.work)
	if err != nil {
		w = s.work
	}
	rules := agyRulesFor(s.e, w, entries)
	have, deny, err := agyPerms(s.settings)
	if errors.Is(err, os.ErrNotExist) {
		st.Problem = s.settings + " isn't there: sign in to agy, which makes it"
		return st
	}
	if err != nil {
		st.Problem = err.Error()
		return st
	}
	for _, r := range rules {
		if !slices.Contains(have, r) {
			st.Missing = append(st.Missing, r)
		}
	}
	if !slices.Contains(deny, doctor.MCPDenyRule) {
		st.Missing = append(st.Missing, "deny: "+doctor.MCPDenyRule)
	}
	return st
}

func hydratorPageState(hc ctxbundle.Config, cat ctxbundle.MCPCatalog, synced bool, catErr error) page.HydratorState {
	st := page.HydratorState{
		DefaultFileMB:  int(ctxbundle.DefaultMaxFileBytes >> 20),
		DefaultTotalMB: int(ctxbundle.DefaultMaxTotalBytes >> 20),
		DefaultFiles:   ctxbundle.DefaultMaxFiles,
		DefaultTokens:  ctxbundle.DefaultMaxTokens,
		MCP: page.HydratorMCPState{
			Synced:          synced,
			SyncedAt:        cat.SyncedAt,
			EnabledCount:    hc.MCP.Count(),
			TotalTools:      cat.ToolCount(),
			StandaloneCount: cat.StandaloneCount(),
			PluginCount:     cat.PluginCount(),
			StaleCacheDirs:  cat.StaleCacheDirs,
			Warnings:        slices.Clone(cat.Warnings),
		},
	}
	if catErr != nil {
		st.MCP.Problem = catErr.Error()
	}
	inCatalog := map[string]bool{}
	for si, srv := range cat.Servers {
		st.MCP.Servers = append(st.MCP.Servers, hydratorMCPServerState(si, srv, hc.MCP, inCatalog))
	}
	st.MCP.UnlistedEnabled = unlistedMCPTools(hc.MCP, inCatalog)
	if hc.Limits.MaxFileMB > 0 {
		st.MaxFileMB = strconv.Itoa(hc.Limits.MaxFileMB)
	}
	if hc.Limits.MaxTotalMB > 0 {
		st.MaxTotalMB = strconv.Itoa(hc.Limits.MaxTotalMB)
	}
	if hc.Limits.MaxFiles > 0 {
		st.MaxFiles = strconv.Itoa(hc.Limits.MaxFiles)
	}
	if hc.Limits.MaxTokens > 0 {
		st.MaxTokens = strconv.FormatInt(hc.Limits.MaxTokens, 10)
	}
	return st
}

func hydratorMCPServerState(si int, srv ctxbundle.MCPServer, mcpCfg ctxbundle.MCPConfig, inCatalog map[string]bool) page.HydratorMCPServer {
	needsAttention, attentionLabel := mcpServerAttention(srv)
	pSrv := page.HydratorMCPServer{
		Name:           srv.Name,
		Source:         srv.Source,
		Plugin:         srv.Plugin,
		Transport:      srv.Transport,
		Status:         srv.Status,
		Badge:          mcpServerBadge(srv),
		Cached:         srv.Cached,
		NeedsAttention: needsAttention,
		AttentionLabel: attentionLabel,
		TotalCount:     len(srv.Tools),
	}
	for ti, tl := range srv.Tools {
		spec := srv.Name + "/" + tl.Name
		inCatalog[spec] = true
		enabled := mcpCfg.HasTool(srv.Name, tl.Name)
		if enabled {
			pSrv.EnabledCount++
		}
		pTool := page.HydratorMCPTool{
			ID:           fmt.Sprintf("mcp-tool-%d-%d", si, ti),
			Spec:         spec,
			Name:         tl.Name,
			Description:  tl.Description,
			ReadOnlyHint: tl.ReadOnlyHint,
			Enabled:      enabled,
		}
		if tl.ReadOnlyHint {
			pSrv.ReadTools = append(pSrv.ReadTools, pTool)
		} else {
			if enabled {
				pSrv.WriteEnabledCount++
			}
			pSrv.WriteTools = append(pSrv.WriteTools, pTool)
		}
	}
	return pSrv
}

func mcpServerAttention(srv ctxbundle.MCPServer) (bool, string) {
	if srv.Cached && srv.Status != "sign-in required" && srv.Status != "uncached" && srv.Status != "error" && srv.Status != ctxbundle.MCPStatusDisconnected {
		return false, ""
	}
	switch srv.Status {
	case "sign-in required", "uncached", "":
		return true, "sign-in required / uncached"
	case ctxbundle.MCPStatusEnabled, ctxbundle.MCPStatusConnected:
		return true, "No available tools"
	default:
		return true, srv.Status
	}
}

func unlistedMCPTools(mcpCfg ctxbundle.MCPConfig, inCatalog map[string]bool) []page.HydratorMCPTool {
	var out []page.HydratorMCPTool
	for ui, spec := range mcpCfg.EnabledTools() {
		if inCatalog[spec] {
			continue
		}
		srvName, _, _ := ctxbundle.ParseMCPTool(spec)
		out = append(out, page.HydratorMCPTool{
			ID:      fmt.Sprintf("mcp-unlisted-%d", ui),
			Spec:    spec,
			Server:  srvName,
			Name:    spec,
			Enabled: true,
		})
	}
	return out
}

func mcpServerBadge(srv ctxbundle.MCPServer) string {
	if srv.Source == ctxbundle.MCPSourcePlugin && srv.Plugin != "" {
		return "plugin: " + srv.Plugin
	}
	switch {
	case srv.Transport != "" && srv.Status != "" && srv.Cached:
		return srv.Transport + " · " + srv.Status
	case srv.Transport != "":
		return srv.Transport
	case srv.Status != "" && srv.Cached:
		return srv.Status
	default:
		return ctxbundle.MCPSourceStandalone
	}
}
