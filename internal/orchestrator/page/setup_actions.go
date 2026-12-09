package page

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/tickets"
	"github.com/jkjamies/agy-sdlc/internal/platform/secretscan"
)

func (p *Page) setupLoginAction(w http.ResponseWriter, r *http.Request, f url.Values) {
	p.longer(w)
	if err := p.Setup.StartLogin(r.Context()); err != nil {
		p.finishSetupAction(w, r, f, "", err)
		return
	}
	http.Redirect(w, r, "/"+p.Key+"/setup/login", http.StatusSeeOther)
}

func (p *Page) setupJiraAction(w http.ResponseWriter, r *http.Request, f url.Values) {
	p.longer(w)
	s := p.Setup
	form := parseJiraForm(f)
	save := f.Get("do") == "save" || (form.RemoveProject != "" && !form.Preview)
	if !save && (form.PreviewID == "" || form.PreviewID == "1") {
		form.PreviewID = newPreviewID()
	}
	msg, err := s.Jira(r.Context(), form, save)
	if err == nil && save {
		p.finishSetupAction(w, r, f, msg, nil)
		return
	}
	// A test, or a refusal, keeps what was typed, but the token, and
	// a cloud ID only if it is one: a token pasted into that box by
	// mistake would otherwise come back in the page.
	st := s.State()
	projectJiraSetupState(&st.Jira, s.JiraPreview, form, save, err)
	code := http.StatusOK
	if err != nil {
		msg, code = err.Error(), http.StatusConflict
	}
	p.renderSetup(w, code, st, msg, err != nil, "setup", "")
}

func parseJiraForm(f url.Values) JiraForm {
	previewID := strings.TrimSpace(f.Get("preview"))
	removeProject := strings.TrimSpace(f.Get("remove_project"))
	return JiraForm{
		Site:          f.Get("site"),
		Email:         f.Get("email"),
		Token:         f.Get("token"),
		Projects:      strings.Join(f["projects"], "\n"),
		AddProjects:   f.Get("add_project"),
		RemoveProject: removeProject,
		CloudID:       f.Get("cloud_id"),
		Preview:       previewID != "" || (removeProject != "" && f.Get("do") == "test"),
		PreviewID:     previewID,
	}
}

func projectJiraSetupState(jira *JiraState, preview func(id, site string) ([]tickets.JiraProject, []tickets.JiraProject, bool), form JiraForm, save bool, err error) {
	hasReqPreview := false
	if preview != nil && form.PreviewID != "" && form.PreviewID != "1" {
		if disc, man, ok := preview(form.PreviewID, form.Site); ok {
			jira.Discovered, jira.Manual = disc, man
			jira.PreviewID = form.PreviewID
			hasReqPreview = true
		}
	}
	if jira.PreviewID == "" && form.PreviewID != "" && (err == nil || form.Preview) {
		jira.PreviewID = form.PreviewID
	}
	if form.RemoveProject == "" {
		if err != nil && !hasReqPreview && !strings.EqualFold(strings.TrimRight(strings.TrimSpace(form.Site), "/"), strings.TrimRight(strings.TrimSpace(jira.Site), "/")) {
			jira.Discovered, jira.Manual = nil, nil
		}
		jira.Site, jira.Email, jira.Projects, jira.AddProjects, jira.CloudID = form.Site, form.Email, form.Projects, form.AddProjects, ""
		if err == nil || form.Preview {
			jira.Preview = true
		}
		if err == nil {
			jira.AddProjects = ""
			if strings.TrimSpace(form.AddProjects) != "" {
				jira.Projects = strings.TrimSpace(form.Projects + "\n" + form.AddProjects)
			}
		}
		if tickets.CloudID.MatchString(strings.ToLower(strings.TrimSpace(form.CloudID))) {
			jira.CloudID = form.CloudID
		}
		return
	}
	if !save {
		jira.Preview = true
		proj, addProj := form.Projects, form.AddProjects
		if err == nil {
			proj = removeProjectKey(proj, form.RemoveProject, "\n")
			addProj = removeProjectKey(addProj, form.RemoveProject, ", ")
		}
		jira.Site, jira.Email, jira.Projects, jira.AddProjects, jira.CloudID = form.Site, form.Email, proj, addProj, ""
		if tickets.CloudID.MatchString(strings.ToLower(strings.TrimSpace(form.CloudID))) {
			jira.CloudID = form.CloudID
		}
	}
}

func (p *Page) setupTeamsAction(w http.ResponseWriter, r *http.Request, f url.Values) {
	save := f.Get("do") == "save"
	msg, err := p.Setup.Teams(r.Context(), f.Get("webhook_url"), save)
	if err == nil && !save {
		p.renderSetup(w, http.StatusOK, p.Setup.State(), msg, false, "setup", "")
		return
	}
	p.finishSetupAction(w, r, f, msg, err)
}

func (p *Page) setupRepoAction(w http.ResponseWriter, r *http.Request, f url.Values) {
	if p.Setup.Repo == nil {
		p.finishSetupAction(w, r, f, "", errors.New("repository settings aren't available"))
		return
	}
	p.longer(w)
	form := RepoForm{
		Repo:           strings.TrimSpace(f.Get("repo")),
		Base:           strings.TrimSpace(f.Get("base")),
		Model:          strings.TrimSpace(f.Get("model")),
		MaxCheckFixes:  strings.TrimSpace(f.Get("max_check_fixes")),
		MinorThreshold: strings.TrimSpace(f.Get("minor_threshold")),
		MaxTokens:      strings.TrimSpace(f.Get("max_tokens")),
		MaxDuration:    strings.TrimSpace(f.Get("max_duration")),
		SpendTokens:    strings.TrimSpace(f.Get("spend_tokens")),
		SpendReviews:   strings.TrimSpace(f.Get("spend_reviews")),
	}
	msg, err := p.Setup.Repo(form)
	p.finishSetupAction(w, r, f, msg, err)
}

func (p *Page) setupInferAction(w http.ResponseWriter, r *http.Request, f url.Values) {
	if p.Setup.Infer == nil {
		p.finishSetupAction(w, r, f, "", errors.New("toolchain inference isn't available"))
		return
	}
	p.longer(w)
	msg, err := p.Setup.Infer(r.Context(), strings.TrimSpace(f.Get("repo")))
	p.finishSetupAction(w, r, f, msg, err)
}

func (p *Page) setupAgentModelAction(w http.ResponseWriter, r *http.Request, f url.Values) {
	form := AgentModelForm{Default: f.Get("default"), Plan: f.Get("plan"), Hydrator: f.Get("hydrator"), Rules: strings.ReplaceAll(f.Get("rules"), "\r\n", "\n")}
	msg, err := p.Setup.AgentModel(form)
	if err != nil {
		// A refusal keeps what was typed, to fix: one rule wrong
		// shouldn't cost the rest, unless a field matched a credential rule.
		st := p.Setup.State()
		keepSafe(&st.Agent.Default, form.Default)
		keepSafe(&st.Agent.Plan, form.Plan)
		keepSafe(&st.Agent.Hydrator, form.Hydrator)
		keepSafe(&st.Agent.Rules, form.Rules)
		p.renderSetup(w, http.StatusConflict, st, err.Error(), true, "setup", "")
		return
	}
	p.finishSetupAction(w, r, f, msg, nil)
}

func (p *Page) setupHydratorAction(w http.ResponseWriter, r *http.Request, f url.Values) {
	if p.Setup.Hydrator == nil {
		http.NotFound(w, r)
		return
	}
	form := HydratorForm{
		MaxFileMB:  strings.TrimSpace(f.Get("max_file_mb")),
		MaxTotalMB: strings.TrimSpace(f.Get("max_total_mb")),
		MaxFiles:   strings.TrimSpace(f.Get("max_files")),
		MaxTokens:  strings.TrimSpace(f.Get("max_tokens")),
	}
	msg, err := p.Setup.Hydrator(form)
	if err != nil {
		st := p.Setup.State()
		form.applyTo(&st.Hydrator)
		p.renderSetup(w, http.StatusConflict, st, err.Error(), true, "setup", "")
		return
	}
	p.finishSetupAction(w, r, f, msg, nil)
}

func (p *Page) setupHydratorMCPAction(w http.ResponseWriter, r *http.Request, f url.Values) {
	if p.Setup.HydratorMCP == nil {
		http.NotFound(w, r)
		return
	}
	form := parseHydratorMCPForm(f)
	msg, err := p.Setup.HydratorMCP(form)
	if err != nil {
		st := p.Setup.State()
		applyHydratorMCPSelections(&st.Hydrator.MCP, form)
		p.render(w, http.StatusConflict, "hydrator-mcp", map[string]any{"Key": p.Key, "Now": p.now(), "S": st, "Said": err.Error(), "Bad": true})
		return
	}
	p.done(w, r, "setup/hydrator/mcp", msg)
}

func (p *Page) setupHydratorMCPSyncAction(w http.ResponseWriter, r *http.Request) {
	if p.Setup.HydratorMCPSync == nil {
		http.NotFound(w, r)
		return
	}
	p.longer(w)
	msg, err := p.Setup.HydratorMCPSync(r.Context())
	if err != nil {
		p.render(w, http.StatusConflict, "hydrator-mcp", map[string]any{"Key": p.Key, "Now": p.now(), "S": p.Setup.State(), "Said": err.Error(), "Bad": true})
		return
	}
	p.done(w, r, "setup/hydrator/mcp", msg)
}

func (p *Page) setupScheduleAction(w http.ResponseWriter, r *http.Request, f url.Values) {
	form := ScheduleForm{
		ID:      strings.TrimSpace(f.Get("id")),
		Repo:    strings.TrimSpace(f.Get("repo")),
		Title:   strings.TrimSpace(f.Get("title")),
		Prompt:  strings.ReplaceAll(f.Get("prompt"), "\r\n", "\n"),
		Cadence: strings.TrimSpace(f.Get("cadence")),
		Day:     strings.TrimSpace(f.Get("day")),
		At:      strings.TrimSpace(f.Get("at")),
		PR:      f.Get("pr") == "1" || f.Get("pr") == "on" || f.Get("pr") == "true",
	}
	msg, err := p.Setup.ScheduleSet(form)
	if err != nil {
		st := p.Setup.State()
		if len(secretscan.Found(form.Prompt)) > 0 {
			form.Prompt = ""
		}
		st.ScheduleDraft = form
		p.render(w, http.StatusConflict, "schedule", map[string]any{"Key": p.Key, "S": st, "Said": err.Error(), "Bad": true})
		return
	}
	p.finishSetupAction(w, r, f, msg, nil)
}

func (p *Page) setupAppAction(w http.ResponseWriter, r *http.Request, f url.Values) {
	p.longer(w)
	form := AppForm{Form: f.Get("form"), AuthMode: f.Get("auth_mode"), ClientID: f.Get("client_id"), Owner: f.Get("owner"), CommitAuthor: f.Get("commit_author"), MaxRounds: f.Get("max_rounds"), Token: f.Get("token")}
	msg, err := p.Setup.App(r.Context(), form)
	if err != nil {
		st := p.Setup.State()
		form.applyTo(&st.GitHub)
		p.renderSetup(w, http.StatusConflict, st, err.Error(), true, "setup", "")
		return
	}
	p.finishSetupAction(w, r, f, msg, nil)
}

func (p *Page) setupEditAction(w http.ResponseWriter, r *http.Request, f url.Values) {
	// A browser posts a textarea's lines with CRLF; the file keeps LF,
	// as the CLI writes it.
	kind, name, content := f.Get("kind"), f.Get("name"), strings.ReplaceAll(f.Get("content"), "\r\n", "\n")
	msg, err := p.Setup.SaveFile(kind, name, content)
	if err != nil {
		// The edit comes back as it was typed, to fix.
		view, ferr := p.Setup.File(kind, name)
		if ferr != nil {
			p.finishSetupAction(w, r, f, "", err)
			return
		}
		view.Content = content
		p.render(w, http.StatusConflict, "edit", map[string]any{"Key": p.Key, "F": view, "Said": err.Error(), "Bad": true})
		return
	}
	p.finishSetupAction(w, r, f, msg, nil)
}

func (p *Page) setupRestartAction(w http.ResponseWriter, r *http.Request, f url.Values) {
	if p.Setup.Restart == nil {
		http.Error(w, "nothing here would start the orchestrator again; run agy-orchestrator start", http.StatusConflict)
		return
	}
	msg, err := p.Setup.Restart()
	if err != nil {
		p.finishSetupAction(w, r, f, "", err)
		return
	}
	// The page goes with the orchestrator, and comes back at a new
	// link, so this answer leads nowhere.
	p.render(w, http.StatusOK, "result", map[string]any{"Key": p.Key, "Said": msg, "OK": true, "Final": true})
}

func (p *Page) setupStopAction(w http.ResponseWriter, r *http.Request, f url.Values) {
	msg, err := p.Setup.Stop()
	if err != nil {
		p.finishSetupAction(w, r, f, "", err)
		return
	}
	// The page goes with the orchestrator, so this answer leads
	// nowhere either.
	p.render(w, http.StatusOK, "result", map[string]any{"Key": p.Key, "Said": msg, "OK": true, "Final": true})
}

func newPreviewID() string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return "p_" + hex.EncodeToString(b[:])
}

func keepSafe(dst *string, submitted string) {
	if len(secretscan.Found(submitted)) == 0 {
		*dst = submitted
	}
}

func parseHydratorMCPForm(f url.Values) HydratorMCPForm {
	return HydratorMCPForm{Tools: f["tool"]}
}

func applyHydratorMCPSelections(mcp *HydratorMCPState, form HydratorMCPForm) {
	sel := make(map[string]bool, len(form.Tools))
	for _, raw := range form.Tools {
		spec := strings.TrimSpace(raw)
		if spec == "" || len(secretscan.Found(spec)) > 0 {
			continue
		}
		sel[spec] = true
	}
	totalEnabled := 0
	for i := range mcp.Servers {
		srv := &mcp.Servers[i]
		srvEnabled := 0
		for j := range srv.ReadTools {
			on := sel[srv.ReadTools[j].Spec]
			srv.ReadTools[j].Enabled = on
			if on {
				srvEnabled++
			}
		}
		writeEnabled := 0
		for j := range srv.WriteTools {
			on := sel[srv.WriteTools[j].Spec]
			srv.WriteTools[j].Enabled = on
			if on {
				srvEnabled++
				writeEnabled++
			}
		}
		srv.EnabledCount = srvEnabled
		srv.WriteEnabledCount = writeEnabled
		totalEnabled += srvEnabled
	}
	kept := make([]HydratorMCPTool, 0, len(mcp.UnlistedEnabled))
	for _, tl := range mcp.UnlistedEnabled {
		if sel[tl.Spec] {
			tl.Enabled = true
			kept = append(kept, tl)
			totalEnabled++
		}
	}
	mcp.UnlistedEnabled = kept
	mcp.EnabledCount = totalEnabled
}
