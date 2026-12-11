package main

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"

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
	st.GitHub = s.githubState()
	c, hasJiraToken, err := s.loadConfigState()
	if err != nil {
		st.Problem = err.Error()
	}
	if c.Notify != nil {
		st.Notify = *c.Notify
	}
	st.Agent = agentModelState(c.AgentModel)
	mcpCat, mcpSynced, mcpErr := s.e.loadHydratorMCPCatalog()
	st.Hydrator = hydratorPageState(c.hydratorConfig(), mcpCat, mcpSynced, mcpErr)
	st.Jira = s.jiraState(c.Jira, hasJiraToken)
	st.Teams = teamsState(c.Teams)
	st.ScheduleDraft = page.ScheduleForm{Cadence: orchestrator.CadenceDaily, At: orchestrator.DefaultScheduleAt, PR: true}
	st.Schedules = scheduleStates(c.Schedules)
	entries := s.e.localRepos()
	st.Agy = s.agyState(entries)
	st.Repos = repoStates(entries, c.GitHub)
	return st
}

func (s *setup) githubState() page.GitHubState {
	var st page.GitHubState
	reg, err := s.e.registry()
	if err != nil {
		st.Problem = err.Error()
		return st
	}
	if len(reg.Order) == 0 {
		st.Problem = "No GitHub accounts configured yet; run agy-orchestrator init or agy-orchestrator account add."
		return st
	}
	if len(reg.Order) > 1 {
		st.Problem = fmt.Sprintf("%d GitHub accounts are configured (%s); manage them with agy-orchestrator account.", len(reg.Order), strings.Join(reg.Order, ", "))
		return st
	}
	ac, err := reg.ResolveAccount(reg.Order[0])
	if err != nil {
		st.Problem = err.Error()
		return st
	}
	ac = s.e.applySingleLoginOverride(ac, len(reg.Order))
	st.AuthMode, st.Owner, st.ClientID, st.CommitAuthor, st.MaxRounds = ac.AuthMode, ac.Owner, ac.ClientID, ac.CommitAuthor, ac.MaxRounds
	t, err := githubauth.Store{Path: ac.LoginPath()}.Load()
	switch {
	case errors.Is(err, githubauth.ErrLoginNeeded):
	case err != nil:
		st.Problem = err.Error()
	case ac.IsTokenAuth() && !githubauth.IsFineGrainedToken(t.Access):
		st.Problem = "The saved login isn't a fine-grained personal access token, which token mode needs: save one below."
	case !ac.IsTokenAuth() && githubauth.IsFineGrainedToken(t.Access):
		st.Problem = "The saved login is a personal access token, and App mode needs a login through the App: log in again."
	default:
		st.Login, st.Renews, st.Lasts = t.Login, t.AccessExpires, t.RefreshExpires
		st.NotOwner = !strings.EqualFold(t.Login, ac.Owner)
	}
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
		BuiltinPlan:     task.DefaultPlanModel,
		BuiltinHydrator: task.DefaultHydratorModel,
	}
	if m == nil {
		return st
	}
	lines := make([]string, 0, len(m.Rules))
	for _, r := range m.Rules {
		lines = append(lines, r.String())
	}
	st.Default, st.Plan, st.Hydrator, st.Rules = m.Default, m.Plan, m.Hydrator, strings.Join(lines, "\n")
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

func repoStates(entries []repoEntry, overrides []githubRepo) []page.RepoState {
	var out []page.RepoState
	for _, en := range entries {
		name := en.Name
		i := slices.IndexFunc(overrides, func(g githubRepo) bool { return g.Repo == name })
		r := page.RepoState{Name: name}
		if i >= 0 {
			g := overrides[i]
			r.Tickets = !g.Off
			r.Starred = g.Starred
			r.CustomBase = g.CustomBase
			r.Configured = g.HasBaseSettings()
			fillRepoOverrideState(&r, g)
		}
		cfg := en.Cfg
		r.CloneURL, r.Base, r.Model, r.Reviewers, r.Sandboxed, r.CodeRabbitOff, r.CodeRabbitDeepOff, r.CodeRabbitVerify = cfg.CloneURL, cfg.BaseBranch, cfg.Model, cfg.Reviewers, cfg.SandboxChecks, cfg.CodeRabbitOff, cfg.CodeRabbitDeepOff, cfg.CodeRabbitVerify
		r.IgnoreChecks = cfg.IgnoreChecks
		for _, ch := range cfg.Checks {
			r.Checks = append(r.Checks, ch.Name+": "+strings.Join(ch.Command, " "))
		}
		if en.Err == nil {
			r.Limits = fmt.Sprintf("%d check fixes · minor ≥ %d", cfg.Budget.CheckFixes(), cfg.Budget.Minors())
		} else {
			r.Problem = en.Err.Error()
			if i >= 0 {
				r.CodeRabbitOff = overrides[i].CodeRabbitOff
				r.CodeRabbitDeepOff = overrides[i].CodeRabbitDeepOff
				r.CodeRabbitVerify = overrides[i].CodeRabbitVerify
				r.Sandboxed = overrides[i].SandboxChecks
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
