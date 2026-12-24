package page

import (
	"cmp"
	"context"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/secretscan"
)

func (p *Page) apiSetupRoute(w http.ResponseWriter, r *http.Request, tail string) {
	if p.Setup == nil {
		writeAPIError(w, http.StatusNotFound, "setup is not available")
		return
	}
	sub := strings.TrimPrefix(tail, "/")
	isRead := r.Method == http.MethodGet || r.Method == http.MethodHead
	switch {
	case sub == "":
		if !isRead {
			writeAPIMethodNotAllowed(w, "GET, HEAD")
			return
		}
		writeAPIJSON(w, http.StatusOK, toAPISetupResponse(p.now(), p.Setup.State()))
	case sub == "login":
		if !isRead {
			writeAPIMethodNotAllowed(w, "GET, HEAD")
			return
		}
		acct := strings.TrimSpace(r.URL.Query().Get("account"))
		writeAPIJSON(w, http.StatusOK, toAPILoginState(p.Setup.Login(acct)))
	case sub == "models":
		if !isRead {
			writeAPIMethodNotAllowed(w, "GET, HEAD")
			return
		}
		p.apiSetupModels(w, r)
	case sub == "file":
		if !isRead {
			writeAPIMethodNotAllowed(w, "GET, HEAD")
			return
		}
		p.apiSetupFile(w, r)
	default:
		if r.Method != http.MethodPost {
			writeAPIMethodNotAllowed(w, http.MethodPost)
			return
		}
		p.apiSetupAction(w, r, sub)
	}
}

func (p *Page) apiSetupModels(w http.ResponseWriter, r *http.Request) {
	p.longer(w)
	models, err := p.Setup.AgyModels(r.Context())
	out := make([]apiAgyModel, len(models))
	for i, m := range models {
		out[i] = apiAgyModel{ID: plain(m.ID), Label: plain(m.Label)}
	}
	if err != nil {
		writeAPIJSON(w, http.StatusConflict, map[string]any{"ok": false, "error": plain(err.Error()), "models": out})
		return
	}
	writeAPIJSON(w, http.StatusOK, map[string]any{"ok": true, "models": out})
}

func (p *Page) apiSetupFile(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f, err := p.Setup.File(q.Get("kind"), q.Get("name"))
	if err != nil {
		writeAPIError(w, http.StatusConflict, err.Error())
		return
	}
	writeAPIJSON(w, http.StatusOK, map[string]any{
		"ok": true,
		"file": apiFileView{
			Kind:    plain(f.Kind),
			Name:    plain(f.Name),
			Title:   plain(f.Title),
			Path:    plain(f.Path),
			Content: f.Content,
		},
	})
}

func (p *Page) apiSetupAction(w http.ResponseWriter, r *http.Request, action string) {
	switch action {
	case "account/add", "account/edit", "account/login", "account/token", "account/logout", "account/refresh", "account/remove", "accounts/sync-all":
		p.apiSetupAccountAction(w, r, action)
	case "defaults":
		p.apiSetupDefaultsAction(w, r)
	case "repo/account":
		p.apiSetupRepoAccountAction(w, r)
	case "jira":
		p.apiSetupJiraAction(w, r)
	case "jira-on":
		p.apiSetupBoolAction(w, r, p.Setup.JiraOn)
	case "teams":
		p.apiSetupTeamsAction(w, r)
	case "teams-on":
		p.apiSetupBoolAction(w, r, p.Setup.TeamsOn)
	case "tickets":
		p.apiSetupRepoToggleAction(w, r, true, p.Setup.Tickets)
	case "review-provider":
		p.apiSetupReviewProviderAction(w, r)
	case "coderabbit":
		p.apiSetupRepoToggleAction(w, r, true, p.Setup.CodeRabbit)
	case "coderabbit-deep":
		p.apiSetupRepoToggleAction(w, r, true, p.Setup.CodeRabbitDeep)
	case "coderabbit-pr":
		p.apiSetupRepoToggleAction(w, r, true, p.Setup.CodeRabbitPR)
	case "coderabbit-min-severity":
		p.apiSetupCodeRabbitMinSeverityAction(w, r)
	case "coderabbit-verify":
		p.apiSetupRepoToggleAction(w, r, true, p.Setup.CodeRabbitVerify)
	case "star":
		p.apiSetupRepoToggleAction(w, r, false, p.Setup.Star)
	case "repo":
		p.apiSetupRepoAction(w, r)
	case "infer":
		p.apiSetupInferAction(w, r)
	case "agent-model":
		p.apiSetupAgentModelAction(w, r)
	case "hydrator":
		p.apiSetupHydratorAction(w, r)
	case "hydrator/mcp":
		p.apiSetupHydratorMCPAction(w, r)
	case "hydrator/mcp/sync":
		p.apiSetupHydratorMCPSyncAction(w, r)
	case "verifier":
		p.apiSetupVerifierAction(w, r)
	case "repo/verify":
		p.apiSetupRepoVerifyAction(w, r)
	case "schedule", "schedule-on", ActionScheduleRun, "schedule-remove":
		p.apiSetupScheduleAction(w, r, action)
	case "edit":
		p.apiSetupEditAction(w, r)
	case "agy":
		p.apiSetupNoArgAction(w, r, p.Setup.AgyRules)
	case "notify":
		p.apiSetupCtxNoArgAction(w, r, p.Setup.Notify)
	case "notify-on":
		p.apiSetupBoolAction(w, r, p.Setup.NotifyOn)
	case "doctor":
		p.apiSetupDoctorAction(w, r)
	case "restart":
		p.apiSetupLifecycleAction(w, r, true)
	case "stop":
		p.apiSetupLifecycleAction(w, r, false)
	default:
		writeAPIError(w, http.StatusNotFound, "not found")
	}
}

func (p *Page) finishAPISetup(w http.ResponseWriter, msg string, err error) {
	p.finishAPISetupWithSecrets(w, msg, err)
}

func (p *Page) finishAPISetupWithSecrets(w http.ResponseWriter, msg string, err error, secrets ...string) {
	if err != nil {
		writeAPIErrorWithSecrets(w, http.StatusConflict, err.Error(), secrets...)
		return
	}
	p.notifyMutation("setup", "")
	writeAPIJSON(w, http.StatusOK, apiResult{OK: true, Message: plain(msg)})
}

func (p *Page) apiSetupAccountAction(w http.ResponseWriter, r *http.Request, action string) {
	s := p.Setup
	var req apiAccountReq
	if action == "accounts/sync-all" {
		if !p.decodeAPIJSON(w, r, maxSetupForm, nil) {
			return
		}
		if s.AccountsSyncAll == nil {
			writeAPIError(w, http.StatusNotFound, "not found")
			return
		}
		p.longer(w)
		msg, err := s.AccountsSyncAll(r.Context())
		p.finishAPISetup(w, msg, err)
		return
	}
	if !p.decodeAPIJSON(w, r, maxSetupForm, &req) {
		return
	}
	id := strings.TrimSpace(cmp.Or(req.ID, req.Account))
	switch action {
	case "account/add":
		if s.AccountAdd == nil {
			writeAPIError(w, http.StatusNotFound, "not found")
			return
		}
		p.longer(w)
		msg, err := s.AccountAdd(r.Context(), toAccountForm(req))
		p.finishAPISetupWithSecrets(w, msg, err, req.Token)
	case "account/edit":
		if s.AccountEdit == nil {
			writeAPIError(w, http.StatusNotFound, "not found")
			return
		}
		p.longer(w)
		msg, err := s.AccountEdit(r.Context(), toAccountForm(req))
		p.finishAPISetupWithSecrets(w, msg, err, req.Token)
	case "account/login":
		p.longer(w)
		if err := s.StartLogin(r.Context(), id); err != nil {
			writeAPIError(w, http.StatusConflict, err.Error())
			return
		}
		p.notifyMutation("setup", "")
		writeAPIJSON(w, http.StatusOK, map[string]any{"ok": true, "login": toAPILoginState(s.Login(id))})
	case "account/token":
		if s.AccountToken == nil {
			writeAPIError(w, http.StatusNotFound, "not found")
			return
		}
		p.longer(w)
		msg, err := s.AccountToken(r.Context(), id, req.Token)
		p.finishAPISetupWithSecrets(w, msg, err, req.Token)
	case "account/logout":
		if s.AccountLogout == nil {
			writeAPIError(w, http.StatusNotFound, "not found")
			return
		}
		msg, err := s.AccountLogout(id)
		p.finishAPISetup(w, msg, err)
	case "account/refresh":
		if s.AccountRefresh == nil {
			writeAPIError(w, http.StatusNotFound, "not found")
			return
		}
		p.longer(w)
		msg, err := s.AccountRefresh(r.Context(), id)
		p.finishAPISetup(w, msg, err)
	case "account/remove":
		if s.AccountRemove == nil {
			writeAPIError(w, http.StatusNotFound, "not found")
			return
		}
		msg, err := s.AccountRemove(id, req.Force, req.DeleteSecrets)
		p.finishAPISetup(w, msg, err)
	}
}

func toAccountForm(req apiAccountReq) AccountForm {
	return AccountForm{
		ID:             strings.TrimSpace(cmp.Or(req.ID, req.Account)),
		AuthMode:       strings.TrimSpace(req.AuthMode),
		ClientID:       strings.TrimSpace(req.ClientID),
		Owner:          strings.TrimSpace(req.Owner),
		CommitAuthor:   strings.TrimSpace(req.CommitAuthor),
		API:            strings.TrimSpace(req.API),
		Web:            strings.TrimSpace(req.Web),
		ReviewBotsMode: strings.TrimSpace(req.ReviewBotsMode),
		ReviewBots:     strings.TrimSpace(req.ReviewBots),
		MaxRounds:      strings.TrimSpace(req.MaxRounds),
		CapLabel:       strings.TrimSpace(req.CapLabel),
		Token:          req.Token,
	}
}

func (p *Page) apiSetupDefaultsAction(w http.ResponseWriter, r *http.Request) {
	var req apiDefaultsReq
	if !p.decodeAPIJSON(w, r, maxSetupForm, &req) {
		return
	}
	if p.Setup.Defaults == nil {
		writeAPIError(w, http.StatusNotFound, "not found")
		return
	}
	msg, err := p.Setup.Defaults(DefaultsForm{
		ReviewBots: strings.TrimSpace(req.ReviewBots),
		MaxRounds:  strings.TrimSpace(req.MaxRounds),
		CapLabel:   strings.TrimSpace(req.CapLabel),
	})
	p.finishAPISetup(w, msg, err)
}

func (p *Page) apiSetupRepoAccountAction(w http.ResponseWriter, r *http.Request) {
	var req apiRepoAccountReq
	if !p.decodeAPIJSON(w, r, maxSetupForm, &req) {
		return
	}
	if p.Setup.RepoAccount == nil {
		writeAPIError(w, http.StatusNotFound, "not found")
		return
	}
	p.longer(w)
	msg, err := p.Setup.RepoAccount(r.Context(), strings.TrimSpace(req.Repo), strings.TrimSpace(req.Account))
	p.finishAPISetup(w, msg, err)
}

func (p *Page) apiSetupJiraAction(w http.ResponseWriter, r *http.Request) {
	var req apiJiraReq
	if !p.decodeAPIJSON(w, r, maxSetupForm, &req) {
		return
	}
	p.longer(w)
	s := p.Setup
	removeProject := strings.TrimSpace(req.RemoveProject)
	previewID := strings.TrimSpace(req.PreviewID)
	form := JiraForm{
		Site:          req.Site,
		Email:         req.Email,
		Token:         req.Token,
		Projects:      strings.Join(req.Projects, "\n"),
		AddProjects:   req.AddProjects,
		RemoveProject: removeProject,
		CloudID:       req.CloudID,
		Preview:       req.Preview || previewID != "",
		PreviewID:     previewID,
	}
	save := req.Save || (removeProject != "" && !form.Preview)
	if !save && (form.PreviewID == "" || form.PreviewID == "1") {
		form.PreviewID = newPreviewID()
	}
	msg, err := s.Jira(r.Context(), form, save)
	if err == nil && save {
		p.notifyMutation("setup", "")
		writeAPIJSON(w, http.StatusOK, map[string]any{"ok": true, "message": plain(msg), "jira": toAPIJiraState(s.State().Jira)})
		return
	}
	st := s.State()
	projectJiraSetupState(&st.Jira, s.JiraPreview, form, save, err)
	jiraDTO := toAPIJiraState(st.Jira)
	if err != nil {
		writeAPIJSON(w, http.StatusConflict, map[string]any{"ok": false, "error": scrubAPIError(err.Error(), req.Token), "jira": jiraDTO})
		return
	}
	writeAPIJSON(w, http.StatusOK, map[string]any{"ok": true, "message": plain(msg), "jira": jiraDTO})
}

func (p *Page) apiSetupTeamsAction(w http.ResponseWriter, r *http.Request) {
	var req apiTeamsReq
	if !p.decodeAPIJSON(w, r, maxSetupForm, &req) {
		return
	}
	p.longer(w)
	msg, err := p.Setup.Teams(r.Context(), req.WebhookURL, req.Save)
	if err != nil {
		writeAPIErrorWithSecrets(w, http.StatusConflict, err.Error(), req.WebhookURL)
		return
	}
	if req.Save {
		p.notifyMutation("setup", "")
	}
	writeAPIJSON(w, http.StatusOK, apiResult{OK: true, Message: plain(msg)})
}

func (p *Page) apiSetupBoolAction(w http.ResponseWriter, r *http.Request, fn func(bool) (string, error)) {
	var req apiToggleReq
	if !p.decodeAPIJSON(w, r, maxSetupForm, &req) {
		return
	}
	if req.On == nil {
		writeAPIError(w, http.StatusBadRequest, "missing required on field")
		return
	}
	if fn == nil {
		writeAPIError(w, http.StatusNotFound, "not found")
		return
	}
	msg, err := fn(*req.On)
	p.finishAPISetup(w, msg, err)
}

func (p *Page) apiSetupRepoToggleAction(w http.ResponseWriter, r *http.Request, longer bool, fn func(string, bool) (string, error)) {
	var req apiRepoToggleReq
	if !p.decodeAPIJSON(w, r, maxSetupForm, &req) {
		return
	}
	if req.On == nil {
		writeAPIError(w, http.StatusBadRequest, "missing required on field")
		return
	}
	if fn == nil {
		writeAPIError(w, http.StatusNotFound, "not found")
		return
	}
	if longer {
		p.longer(w)
	}
	msg, err := fn(strings.TrimSpace(req.Repo), *req.On)
	p.finishAPISetup(w, msg, err)
}

func (p *Page) apiSetupRepoAction(w http.ResponseWriter, r *http.Request) {
	var req apiRepoReq
	if !p.decodeAPIJSON(w, r, maxSetupForm, &req) {
		return
	}
	if p.Setup.Repo == nil {
		writeAPIError(w, http.StatusConflict, "repository settings aren't available")
		return
	}
	p.longer(w)
	var acct string
	acctSet := req.Account != nil
	if acctSet {
		acct = strings.TrimSpace(*req.Account)
	}
	form := RepoForm{
		Repo:           strings.TrimSpace(req.Repo),
		Account:        acct,
		AccountSet:     acctSet,
		Base:           strings.TrimSpace(req.Base),
		Model:          strings.TrimSpace(req.Model),
		MaxCheckFixes:  strings.TrimSpace(req.MaxCheckFixes),
		MinorThreshold: strings.TrimSpace(req.MinorThreshold),
		MaxTokens:      strings.TrimSpace(req.MaxTokens),
		MaxDuration:    strings.TrimSpace(req.MaxDuration),
		SpendTokens:    strings.TrimSpace(req.SpendTokens),
		SpendReviews:   strings.TrimSpace(req.SpendReviews),
	}
	msg, err := p.Setup.Repo(form)
	p.finishAPISetup(w, msg, err)
}

func (p *Page) apiSetupInferAction(w http.ResponseWriter, r *http.Request) {
	var req apiRepoNameReq
	if !p.decodeAPIJSON(w, r, maxSetupForm, &req) {
		return
	}
	if p.Setup.Infer == nil {
		writeAPIError(w, http.StatusConflict, "toolchain inference isn't available")
		return
	}
	p.longer(w)
	msg, err := p.Setup.Infer(r.Context(), strings.TrimSpace(req.Repo))
	p.finishAPISetup(w, msg, err)
}

func (p *Page) apiSetupReviewProviderAction(w http.ResponseWriter, r *http.Request) {
	var req apiRepoReviewProviderReq
	if !p.decodeAPIJSON(w, r, maxSetupForm, &req) {
		return
	}
	if p.Setup.ReviewProvider == nil {
		writeAPIError(w, http.StatusNotFound, "not found")
		return
	}
	p.longer(w)
	msg, err := p.Setup.ReviewProvider(strings.TrimSpace(req.Repo), strings.TrimSpace(req.Provider))
	p.finishAPISetup(w, msg, err)
}

func (p *Page) apiSetupCodeRabbitMinSeverityAction(w http.ResponseWriter, r *http.Request) {
	var req apiRepoMinSeverityReq
	if !p.decodeAPIJSON(w, r, maxSetupForm, &req) {
		return
	}
	if p.Setup.CodeRabbitMinSeverity == nil {
		writeAPIError(w, http.StatusNotFound, "not found")
		return
	}
	p.longer(w)
	msg, err := p.Setup.CodeRabbitMinSeverity(strings.TrimSpace(req.Repo), strings.TrimSpace(req.Severity))
	p.finishAPISetup(w, msg, err)
}

func (p *Page) apiSetupAgentModelAction(w http.ResponseWriter, r *http.Request) {
	var req apiAgentModelReq
	if !p.decodeAPIJSON(w, r, maxSetupForm, &req) {
		return
	}
	form := AgentModelForm{
		Default:  req.Default,
		Route:    req.Route,
		Triage:   req.Triage,
		Plan:     req.Plan,
		Review:   req.Review,
		Hydrator: req.Hydrator,
		Verify:   req.Verify,
		Rules:    strings.ReplaceAll(req.Rules, "\r\n", "\n"),
	}
	msg, err := p.Setup.AgentModel(form)
	p.finishAPISetup(w, msg, err)
}

func (p *Page) apiSetupHydratorAction(w http.ResponseWriter, r *http.Request) {
	var req apiHydratorReq
	if !p.decodeAPIJSON(w, r, maxSetupForm, &req) {
		return
	}
	if p.Setup.Hydrator == nil {
		writeAPIError(w, http.StatusNotFound, "not found")
		return
	}
	msg, err := p.Setup.Hydrator(HydratorForm{
		MaxFileMB:  strings.TrimSpace(req.MaxFileMB),
		MaxTotalMB: strings.TrimSpace(req.MaxTotalMB),
		MaxFiles:   strings.TrimSpace(req.MaxFiles),
		MaxTokens:  strings.TrimSpace(req.MaxTokens),
	})
	p.finishAPISetup(w, msg, err)
}

func (p *Page) apiSetupHydratorMCPAction(w http.ResponseWriter, r *http.Request) {
	var req apiHydratorMCPReq
	if !p.decodeAPIJSON(w, r, maxEditForm, &req) {
		return
	}
	if p.Setup.HydratorMCP == nil {
		writeAPIError(w, http.StatusNotFound, "not found")
		return
	}
	msg, err := p.Setup.HydratorMCP(HydratorMCPForm{Tools: req.Tools})
	p.finishAPISetup(w, msg, err)
}

func (p *Page) apiSetupHydratorMCPSyncAction(w http.ResponseWriter, r *http.Request) {
	if !p.decodeAPIJSON(w, r, maxSetupForm, nil) {
		return
	}
	if p.Setup.HydratorMCPSync == nil {
		writeAPIError(w, http.StatusNotFound, "not found")
		return
	}
	p.longer(w)
	msg, err := p.Setup.HydratorMCPSync(r.Context())
	p.finishAPISetup(w, msg, err)
}

func (p *Page) apiSetupScheduleAction(w http.ResponseWriter, r *http.Request, action string) {
	limit := int64(maxSetupForm)
	if action == "schedule" {
		limit = maxEditForm
	}
	var req apiScheduleReq
	if !p.decodeAPIJSON(w, r, limit, &req) {
		return
	}
	s := p.Setup
	id := strings.TrimSpace(req.ID)
	switch action {
	case "schedule":
		msg, err := s.ScheduleSet(ScheduleForm{
			ID:      id,
			Repo:    strings.TrimSpace(req.Repo),
			Title:   strings.TrimSpace(req.Title),
			Prompt:  strings.ReplaceAll(req.Prompt, "\r\n", "\n"),
			Cadence: strings.TrimSpace(req.Cadence),
			Day:     strings.TrimSpace(req.Day),
			At:      strings.TrimSpace(req.At),
			PR:      req.PR,
		})
		p.finishAPISetup(w, msg, err)
	case "schedule-on":
		if req.On == nil {
			writeAPIError(w, http.StatusBadRequest, "missing required on field")
			return
		}
		msg, err := s.ScheduleOn(id, *req.On)
		p.finishAPISetup(w, msg, err)
	case ActionScheduleRun:
		msg, err := s.ScheduleRun(r.Context(), id)
		p.finishAPISetup(w, msg, err)
	case "schedule-remove":
		msg, err := s.ScheduleRemove(id)
		p.finishAPISetup(w, msg, err)
	}
}

func (p *Page) apiSetupEditAction(w http.ResponseWriter, r *http.Request) {
	var req apiEditFileReq
	if !p.decodeAPIJSON(w, r, maxEditForm, &req) {
		return
	}
	content := strings.ReplaceAll(req.Content, "\r\n", "\n")
	msg, err := p.Setup.SaveFile(req.Kind, req.Name, content)
	p.finishAPISetup(w, msg, err)
}

func (p *Page) apiSetupNoArgAction(w http.ResponseWriter, r *http.Request, fn func() (string, error)) {
	if !p.decodeAPIJSON(w, r, maxSetupForm, nil) {
		return
	}
	msg, err := fn()
	p.finishAPISetup(w, msg, err)
}

func (p *Page) apiSetupCtxNoArgAction(w http.ResponseWriter, r *http.Request, fn func(context.Context) (string, error)) {
	if !p.decodeAPIJSON(w, r, maxSetupForm, nil) {
		return
	}
	msg, err := fn(r.Context())
	p.finishAPISetup(w, msg, err)
}

func (p *Page) apiSetupDoctorAction(w http.ResponseWriter, r *http.Request) {
	if !p.decodeAPIJSON(w, r, maxSetupForm, nil) {
		return
	}
	p.longer(w)
	checks := p.Setup.Doctor(r.Context())
	out := make([]apiCheck, len(checks))
	for i, c := range checks {
		out[i] = apiCheck{Status: plain(c.Status), Name: plain(c.Name), Detail: plain(c.Detail), Fix: plain(c.Fix)}
	}
	writeAPIJSON(w, http.StatusOK, map[string]any{"ok": true, "checks": out})
}

func (p *Page) apiSetupLifecycleAction(w http.ResponseWriter, r *http.Request, restart bool) {
	if !p.decodeAPIJSON(w, r, maxSetupForm, nil) {
		return
	}
	var msg string
	var err error
	if restart {
		if p.Setup.Restart == nil {
			writeAPIError(w, http.StatusConflict, "nothing here would start the orchestrator again; run agy-orchestrator start")
			return
		}
		msg, err = p.Setup.Restart()
	} else {
		msg, err = p.Setup.Stop()
	}
	if err != nil {
		writeAPIError(w, http.StatusConflict, err.Error())
		return
	}
	writeAPIJSON(w, http.StatusOK, apiResult{OK: true, Message: plain(msg), Final: true})
}

func toAPISetupResponse(now time.Time, st SetupState) apiSetupResponse {
	accts := make([]apiGitHubAccount, len(st.Accounts))
	for i, a := range st.Accounts {
		accts[i] = apiGitHubAccount{
			ID:             plain(a.ID),
			AuthMode:       plain(a.AuthMode),
			ModeLabel:      plain(a.ModeLabel()),
			Owner:          plain(a.Owner),
			ClientID:       plain(a.ClientID),
			CommitAuthor:   plain(a.CommitAuthor),
			API:            plain(a.API),
			Web:            plain(a.Web),
			ReviewBotsMode: plain(a.ReviewBotsMode),
			ReviewBots:     plain(a.ReviewBots),
			MaxRounds:      plain(a.MaxRounds),
			CapLabel:       plain(a.CapLabel),
			Login:          plain(a.Login),
			Health:         plain(a.Health),
			StatusLabel:    plain(a.StatusLabel()),
			StatusClass:    plain(a.StatusClass()),
			NotOwner:       a.NotOwner,
			Expired:        a.Expired,
			WrongTokenType: a.WrongTokenType,
			HasRepoCache:   a.HasRepoCache,
			Renews:         a.Renews,
			Lasts:          a.Lasts,
			BoundRepos:     a.BoundRepos,
			Problem:        plain(a.Problem),
		}
	}
	jiraActive := st.Jira.Active()
	ordered := st.OrderedRepos("all", "", "")
	repos := make([]apiRepoState, len(ordered))
	for i, it := range ordered {
		rp := it.RepoState
		repos[i] = apiRepoState{
			Order:                 it.Order,
			Name:                  plain(rp.Name),
			CloneURL:              plain(rp.CloneURL),
			Base:                  plain(rp.Base),
			Account:               plain(rp.Account),
			AccountOwner:          plain(rp.AccountOwner),
			FullName:              plain(rp.FullName),
			Ambiguous:             rp.Ambiguous,
			NeedsAccount:          rp.NeedsAccount(),
			SetUp:                 rp.SetUp(),
			OtherSetUp:            rp.OtherSetUp(),
			BaseSetUp:             rp.BaseSetUp(),
			Model:                 plain(rp.Model),
			Limits:                plain(rp.Limits),
			MaxCheckFixes:         plain(rp.MaxCheckFixes),
			MinorThreshold:        plain(rp.MinorThreshold),
			MaxTokens:             plain(rp.MaxTokens),
			MaxDuration:           plain(rp.MaxDuration),
			SpendTokens:           plain(rp.SpendTokens),
			SpendReviews:          plain(rp.SpendReviews),
			Checks:                plainSlice(rp.Checks),
			Reviewers:             plainSlice(rp.Reviewers),
			IgnoreChecks:          plainSlice(rp.IgnoreChecks),
			Tickets:               rp.Tickets,
			Sandboxed:             rp.Sandboxed,
			ReviewProvider:        plain(rp.EffectiveReviewProvider()),
			CodeRabbitOff:         rp.CodeRabbitOff,
			CodeRabbitDeepOff:     rp.CodeRabbitDeepOff,
			CodeRabbitPROff:       rp.CodeRabbitPROff,
			CodeRabbitMinSeverity: plain(rp.CodeRabbitMinSeverity),
			CodeRabbitVerify:      rp.CodeRabbitVerify,
			CustomBase:            rp.CustomBase,
			Configured:            rp.Configured,
			Starred:               rp.Starred,
			Problem:               plain(rp.Problem),
			SourcesLabel:          plain(rp.SourcesLabel(jiraActive)),
			SourcesClass:          plain(rp.SourcesClass(jiraActive)),
			IntakeSummary:         plain(rp.IntakeSummary(jiraActive)),
			CodeRabbitLabel:       plain(rp.CodeRabbitLabel()),
			CodeRabbitClass:       plain(rp.CodeRabbitClass()),
			ReviewLabel:           plain(rp.ReviewLabel()),
			ReviewClass:           plain(rp.ReviewClass()),
			UIVerify:              toAPIRepoUIVerify(rp.UIVerify),
		}
	}
	scheds := make([]apiScheduleState, len(st.Schedules))
	for i, sc := range st.Schedules {
		scheds[i] = apiScheduleState{
			ID: plain(sc.ID), Repo: plain(sc.Repo), Title: plain(sc.Title),
			Prompt: plain(sc.Prompt), Cadence: plain(sc.Cadence), Day: plain(sc.Day),
			At: plain(sc.At), When: plain(sc.When), PR: sc.PR, Branch: plain(sc.Branch), Off: sc.Off,
		}
	}
	return apiSetupResponse{
		Accounts:        accts,
		AccountsProblem: plain(st.AccountsProblem),
		Defaults: apiGitHubDefaults{
			ReviewBots:       plain(st.Defaults.ReviewBots),
			MaxRounds:        plain(st.Defaults.MaxRounds),
			CapLabel:         plain(st.Defaults.CapLabel),
			DefaultMaxRounds: st.Defaults.DefaultMaxRounds,
			DefaultCapLabel:  plain(st.Defaults.DefaultCapLabel),
			Problem:          plain(st.Defaults.Problem),
		},
		Jira:  toAPIJiraState(st.Jira),
		Teams: apiTeamsState{HasWebhook: st.Teams.HasWebhook, Off: st.Teams.Off},
		Repos: repos,
		RepoCounts: apiRepoCounts{
			Total:        len(st.Repos),
			SetUp:        st.SetUpRepos(),
			Starred:      st.StarredRepos(),
			NeedsAccount: st.NeedsAccountRepos(),
		},
		Agent: apiAgentModelState{
			Default:         plain(st.Agent.Default),
			Route:           plain(st.Agent.Route),
			Triage:          plain(st.Agent.Triage),
			Plan:            plain(st.Agent.Plan),
			Review:          plain(st.Agent.Review),
			Hydrator:        plain(st.Agent.Hydrator),
			Verify:          plain(st.Agent.Verify),
			Builtin:         plain(st.Agent.Builtin),
			BuiltinRoute:    plain(st.Agent.BuiltinRoute),
			BuiltinTriage:   plain(st.Agent.BuiltinTriage),
			BuiltinPlan:     plain(st.Agent.BuiltinPlan),
			BuiltinReview:   plain(st.Agent.BuiltinReview),
			BuiltinHydrator: plain(st.Agent.BuiltinHydrator),
			BuiltinVerify:   plain(st.Agent.BuiltinVerify),
			Rules:           plain(st.Agent.Rules),
		},
		Hydrator:  toAPIHydratorState(st.Hydrator),
		Verifier:  toAPIVerifierState(st.Verifier),
		Schedules: scheds,
		Agy: apiAgyState{
			Settings: plain(st.Agy.Settings),
			Missing:  plainSlice(st.Agy.Missing),
			Problem:  plain(st.Agy.Problem),
		},
		Problem: plain(st.Problem),
		Notify:  st.Notify,
		Restart: st.Restart,
		Now:     now,
	}
}

func sanitizeJiraSite(raw string) string {
	s := plain(strings.TrimSpace(raw))
	if s == "" || len(secretscan.Found(s)) > 0 {
		return ""
	}
	u, err := url.Parse(s)
	if err != nil || u.User != nil {
		return ""
	}
	return s
}

func toAPIJiraState(j JiraState) apiJiraState {
	opts := j.ProjectOptions()
	apiOpts := make([]apiJiraProjectOption, len(opts))
	for i, o := range opts {
		apiOpts[i] = apiJiraProjectOption{Key: plain(o.Key), Name: plain(o.Name), Selected: o.Selected, Manual: o.Manual}
	}
	email := plain(j.Email)
	if len(secretscan.Found(email)) > 0 {
		email = ""
	}
	return apiJiraState{
		Site:           sanitizeJiraSite(j.Site),
		Email:          email,
		CloudID:        plain(j.CloudID),
		Projects:       plain(j.Projects),
		AddProjects:    plain(j.AddProjects),
		ProjectOptions: apiOpts,
		HasSelected:    j.HasSelected(),
		Active:         j.Active(),
		Preview:        j.Preview,
		PreviewID:      plain(j.PreviewID),
		HasToken:       j.HasToken,
		Off:            j.Off,
	}
}

func toAPIHydratorState(h HydratorState) apiHydratorState {
	srvs := make([]apiHydratorMCPServer, len(h.MCP.Servers))
	for i, sv := range h.MCP.Servers {
		srvs[i] = apiHydratorMCPServer{
			Name:              plain(sv.Name),
			Source:            plain(sv.Source),
			Plugin:            plain(sv.Plugin),
			Transport:         plain(sv.Transport),
			Status:            plain(sv.Status),
			Badge:             plain(sv.Badge),
			Cached:            sv.Cached,
			NeedsAttention:    sv.NeedsAttention,
			AttentionLabel:    plain(sv.AttentionLabel),
			EnabledCount:      sv.EnabledCount,
			TotalCount:        sv.TotalCount,
			ReadTools:         toAPIHydratorMCPTools(sv.ReadTools),
			WriteTools:        toAPIHydratorMCPTools(sv.WriteTools),
			WriteEnabledCount: sv.WriteEnabledCount,
		}
	}
	return apiHydratorState{
		MaxFileMB:      plain(h.MaxFileMB),
		MaxTotalMB:     plain(h.MaxTotalMB),
		MaxFiles:       plain(h.MaxFiles),
		MaxTokens:      plain(h.MaxTokens),
		DefaultFileMB:  h.DefaultFileMB,
		DefaultTotalMB: h.DefaultTotalMB,
		DefaultFiles:   h.DefaultFiles,
		DefaultTokens:  h.DefaultTokens,
		MCP: apiHydratorMCPState{
			Synced:          h.MCP.Synced,
			SyncedAt:        h.MCP.SyncedAt,
			EnabledCount:    h.MCP.EnabledCount,
			TotalTools:      h.MCP.TotalTools,
			StandaloneCount: h.MCP.StandaloneCount,
			PluginCount:     h.MCP.PluginCount,
			StaleCacheDirs:  h.MCP.StaleCacheDirs,
			Warnings:        plainSlice(h.MCP.Warnings),
			Problem:         plain(h.MCP.Problem),
			Servers:         srvs,
			UnlistedEnabled: toAPIHydratorMCPTools(h.MCP.UnlistedEnabled),
		},
	}
}

func toAPIHydratorMCPTools(in []HydratorMCPTool) []apiHydratorMCPTool {
	out := make([]apiHydratorMCPTool, len(in))
	for i, tl := range in {
		out[i] = apiHydratorMCPTool{
			ID:           plain(tl.ID),
			Spec:         plain(tl.Spec),
			Server:       plain(tl.Server),
			Name:         plain(tl.Name),
			Description:  plain(tl.Description),
			ReadOnlyHint: tl.ReadOnlyHint,
			Enabled:      tl.Enabled,
		}
	}
	return out
}

func toAPILoginState(l LoginState) apiLoginState {
	return apiLoginState{
		AccountID: plain(l.AccountID),
		Owner:     plain(l.Owner),
		Status:    plain(l.Status),
		Code:      plain(l.Code),
		URL:       httpsURL(l.URL),
		Expires:   l.Expires,
		Login:     plain(l.Login),
		Problem:   plain(l.Problem),
	}
}
