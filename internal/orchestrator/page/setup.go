package page

import (
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

// maxSetupForm bounds a setup form, but an edited file: Jira's, with its
// token and projects, is the biggest. maxEditForm bounds an edited file.
const (
	maxSetupForm = 16 << 10
	maxEditForm  = 256 << 10
)

// maxQuery bounds the repo search, which the page's link carries.
// maxAccountFilter bounds the repo account filter query parameter.
const (
	maxQuery         = 100
	maxAccountFilter = 64
)

// repoAccountFilter normalizes the repo account filter query parameter to "",
// AccountFilterNeeds, or a bounded account ID string.
func repoAccountFilter(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > maxAccountFilter {
		return ""
	}
	if s == AccountFilterNeeds {
		return AccountFilterNeeds
	}
	for _, r := range s {
		if !((r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-') {
			return ""
		}
	}
	return s
}

// repoView normalizes the repo filter parameter to "setup", "starred", or
// "all".
func repoView(raw string) string {
	switch strings.TrimSpace(raw) {
	case "all":
		return "all"
	case "starred":
		return "starred"
	default:
		return "setup"
	}
}

func clampRepoQuery(raw string) string {
	q := strings.TrimSpace(raw)
	if len(q) > maxQuery {
		q = strings.ToValidUTF8(q[:maxQuery], "")
	}
	return q
}

// repoQuery is the repo search r asks for, trimmed and bounded.
func repoQuery(r *http.Request) string {
	return clampRepoQuery(r.URL.Query().Get("q"))
}

func setupBackPath(f url.Values) string {
	back, keep := "setup", url.Values{}
	if rv := repoView(f.Get("repos")); rv != "setup" {
		keep.Set("repos", rv)
	}
	if af := repoAccountFilter(f.Get("account_filter")); af != "" {
		keep.Set("account", af)
	}
	if q := strings.TrimSpace(f.Get("q")); q != "" && len(q) <= maxQuery {
		keep.Set("q", q)
	}
	if len(keep) > 0 {
		back += "?" + keep.Encode()
	}
	return back
}

// setupRoute answers the setup page's paths, after the guards. It reports
// whether the path was one of them.
func (p *Page) setupRoute(w http.ResponseWriter, r *http.Request, rest string) bool {
	s := p.Setup
	if s == nil || (rest != "setup" && !strings.HasPrefix(rest, "setup/")) {
		return false
	}
	get := r.Method == http.MethodGet || r.Method == http.MethodHead
	post := r.Method == http.MethodPost
	switch {
	case rest == "setup" && get:
		q := r.URL.Query()
		p.renderSetup(w, http.StatusOK, s.State(), said(r), false, repoView(q.Get("repos")), repoAccountFilter(q.Get("account")), repoQuery(r))
	case rest == "setup/login" && get:
		acct := strings.TrimSpace(r.URL.Query().Get("account"))
		p.render(w, http.StatusOK, "login", map[string]any{"Key": p.Key, "Now": p.now(), "L": s.Login(acct)})
	case rest == "setup/edit" && get:
		p.setupEditGet(w, r)
	case rest == "setup/models" && get:
		p.setupModelsGet(w, r)
	case rest == "setup/hydrator/mcp" && get:
		p.render(w, http.StatusOK, "hydrator-mcp", map[string]any{"Key": p.Key, "Now": p.now(), "S": s.State(), "Said": said(r)})
	case rest == "setup/schedule" && get:
		p.setupScheduleGet(w, r)
	case post:
		p.setupAction(w, r, strings.TrimPrefix(rest, "setup/"))
	case slices.Contains(setupActions, strings.TrimPrefix(rest, "setup/")):
		writePostOnly(w)
	default:
		http.NotFound(w, r)
	}
	return true
}

func (p *Page) setupEditGet(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f, err := p.Setup.File(q.Get("kind"), q.Get("name"))
	if err != nil {
		p.renderSetup(w, http.StatusConflict, p.Setup.State(), err.Error(), true, "setup", "", "")
		return
	}
	p.render(w, http.StatusOK, "edit", map[string]any{"Key": p.Key, "F": f})
}

func (p *Page) setupModelsGet(w http.ResponseWriter, r *http.Request) {
	p.longer(w)
	models, err := p.Setup.AgyModels(r.Context())
	data := map[string]any{"Key": p.Key, "Models": models}
	if err != nil {
		data["Problem"] = err.Error()
	}
	p.render(w, http.StatusOK, "models", data)
}

func (p *Page) setupScheduleGet(w http.ResponseWriter, r *http.Request) {
	st := p.Setup.State()
	editing := false
	if id := strings.TrimSpace(r.URL.Query().Get("id")); id != "" {
		for _, sc := range st.Schedules {
			if sc.ID == id {
				st.ScheduleDraft = ScheduleForm{
					ID: sc.ID, Repo: sc.Repo, Title: sc.Title, Prompt: sc.Prompt,
					Cadence: sc.Cadence, Day: sc.Day, At: sc.At, PR: sc.PR,
				}
				editing = true
				break
			}
		}
	}
	p.render(w, http.StatusOK, "schedule", map[string]any{"Key": p.Key, "S": st, "Editing": editing})
}

// setupActions are the setup page's actions, each a POST.
var setupActions = []string{"login", "account-add", "account-edit", "account-token", "account-logout", "account-refresh", "accounts-sync", "account-remove", "defaults", "jira", "jira-on", "teams", "teams-on", "tickets", "coderabbit", "coderabbit-deep", "coderabbit-verify", "star", "repo", "repo-account", "infer", "agent-model", "hydrator", "hydrator/mcp", "hydrator/mcp/sync", "schedule", "schedule-on", ActionScheduleRun, "schedule-remove", "edit", "agy", "notify", "notify-on", "doctor", "restart", "stop"}

// longer gives an answer that asks the network, which can be slow just
// when setup is needed, the time Setup.Wait allows, past the server's own
// limit on writing.
func (p *Page) longer(w http.ResponseWriter) {
	if p.Setup.Wait > 0 {
		_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(p.Setup.Wait))
	}
}

func (p *Page) parseSetupForm(w http.ResponseWriter, r *http.Request, action string) bool {
	limit := int64(maxSetupForm)
	if action == "edit" || action == "schedule" || action == "hydrator/mcp" {
		limit = maxEditForm
	}
	return p.parseActionForm(w, r, limit)
}

func (p *Page) renderSetup(w http.ResponseWriter, code int, st SetupState, msg string, bad bool, rv, af, q string) {
	p.render(w, code, "setup", map[string]any{
		"Key":           p.Key,
		"Now":           p.now(),
		"S":             st,
		"Said":          msg,
		"Bad":           bad,
		"RepoView":      rv,
		"AccountFilter": af,
		"Query":         q,
	})
}

func (p *Page) finishSetupAction(w http.ResponseWriter, r *http.Request, f url.Values, msg string, err error) {
	if err != nil {
		// A refusal shows on setup itself, where the action was, as an
		// answer does.
		p.renderSetup(w, http.StatusConflict, p.Setup.State(), err.Error(), true, repoView(f.Get("repos")), repoAccountFilter(f.Get("account_filter")), clampRepoQuery(f.Get("q")))
		return
	}
	p.done(w, r, setupBackPath(f), msg)
}

func (p *Page) handleRepoToggle(w http.ResponseWriter, r *http.Request, f url.Values, longer bool, fn func(string, bool) (string, error)) {
	if fn == nil {
		http.NotFound(w, r)
		return
	}
	if longer {
		p.longer(w)
	}
	msg, err := fn(f.Get("repo"), f.Get("on") == "1")
	if fetchDone(w, r, err) {
		return
	}
	p.finishSetupAction(w, r, f, msg, err)
}

func (p *Page) setupAction(w http.ResponseWriter, r *http.Request, action string) {
	if !p.parseSetupForm(w, r, action) {
		return
	}
	s, f := p.Setup, r.PostForm
	switch action {
	case "login":
		p.setupLoginAction(w, r, f)
	case "account-add":
		p.setupAccountAddAction(w, r, f)
	case "account-edit":
		p.setupAccountEditAction(w, r, f)
	case "account-token":
		p.setupAccountTokenAction(w, r, f)
	case "account-logout":
		p.setupAccountLogoutAction(w, r, f)
	case "account-refresh":
		p.setupAccountRefreshAction(w, r, f)
	case "accounts-sync":
		p.setupAccountsSyncAction(w, r, f)
	case "account-remove":
		p.setupAccountRemoveAction(w, r, f)
	case "defaults":
		p.setupDefaultsAction(w, r, f)
	case "jira":
		p.setupJiraAction(w, r, f)
	case "jira-on":
		msg, err := s.JiraOn(f.Get("on") == "1")
		p.finishSetupAction(w, r, f, msg, err)
	case "teams":
		p.setupTeamsAction(w, r, f)
	case "teams-on":
		msg, err := s.TeamsOn(f.Get("on") == "1")
		p.finishSetupAction(w, r, f, msg, err)
	case "tickets":
		p.handleRepoToggle(w, r, f, true, s.Tickets)
	case "coderabbit":
		p.handleRepoToggle(w, r, f, true, s.CodeRabbit)
	case "coderabbit-deep":
		p.handleRepoToggle(w, r, f, true, s.CodeRabbitDeep)
	case "coderabbit-verify":
		p.handleRepoToggle(w, r, f, true, s.CodeRabbitVerify)
	case "star":
		p.handleRepoToggle(w, r, f, false, s.Star)
	case "repo":
		p.setupRepoAction(w, r, f)
	case "repo-account":
		p.setupRepoAccountAction(w, r, f)
	case "infer":
		p.setupInferAction(w, r, f)
	case "agent-model":
		p.setupAgentModelAction(w, r, f)
	case "hydrator":
		p.setupHydratorAction(w, r, f)
	case "hydrator/mcp":
		p.setupHydratorMCPAction(w, r, f)
	case "hydrator/mcp/sync":
		p.setupHydratorMCPSyncAction(w, r)
	case "schedule":
		p.setupScheduleAction(w, r, f)
	case "schedule-on":
		msg, err := s.ScheduleOn(strings.TrimSpace(f.Get("id")), f.Get("on") == "1")
		if fetchDone(w, r, err) {
			return
		}
		p.finishSetupAction(w, r, f, msg, err)
	case ActionScheduleRun:
		msg, err := s.ScheduleRun(r.Context(), strings.TrimSpace(f.Get("id")))
		p.finishSetupAction(w, r, f, msg, err)
	case "schedule-remove":
		msg, err := s.ScheduleRemove(strings.TrimSpace(f.Get("id")))
		p.finishSetupAction(w, r, f, msg, err)
	case "edit":
		p.setupEditAction(w, r, f)
	case "agy":
		msg, err := s.AgyRules()
		p.finishSetupAction(w, r, f, msg, err)
	case "notify":
		msg, err := s.Notify(r.Context())
		p.finishSetupAction(w, r, f, msg, err)
	case "notify-on":
		msg, err := s.NotifyOn(f.Get("on") == "1")
		p.finishSetupAction(w, r, f, msg, err)
	case "doctor":
		p.longer(w)
		p.render(w, http.StatusOK, "doctor", map[string]any{"Key": p.Key, "Checks": s.Doctor(r.Context())})
	case "restart":
		p.setupRestartAction(w, r, f)
	case "stop":
		p.setupStopAction(w, r, f)
	default:
		http.NotFound(w, r)
	}
}

func fetchDone(w http.ResponseWriter, r *http.Request, err error) bool {
	if r.Header.Get("X-Requested-With") != "fetch" {
		return false
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return true
	}
	w.WriteHeader(http.StatusNoContent)
	return true
}
