package page

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/tickets"
	"github.com/jkjamies/agy-sdlc/internal/platform/ctxbundle"
	"github.com/jkjamies/agy-sdlc/internal/platform/secretscan"
)

// maxSetupForm bounds a setup form, but an edited file: Jira's, with its
// token and projects, is the biggest. maxEditForm bounds an edited file.
const (
	maxSetupForm = 16 << 10
	maxEditForm  = 256 << 10
)

// maxQuery bounds the repo search, which the page's link carries.
const maxQuery = 100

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

// repoQuery is the repo search r asks for, trimmed and bounded.
func repoQuery(r *http.Request) string {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if len(q) > maxQuery {
		q = strings.ToValidUTF8(q[:maxQuery], "")
	}
	return q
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
		p.render(w, http.StatusOK, "setup", map[string]any{"Key": p.Key, "Now": p.now(), "S": s.State(), "Said": said(r), "RepoView": repoView(r.URL.Query().Get("repos")), "Query": repoQuery(r)})
	case rest == "setup/login" && get:
		p.render(w, http.StatusOK, "login", map[string]any{"Key": p.Key, "Now": p.now(), "L": s.Login()})
	case rest == "setup/edit" && get:
		q := r.URL.Query()
		f, err := s.File(q.Get("kind"), q.Get("name"))
		if err != nil {
			p.render(w, http.StatusConflict, "setup", map[string]any{"Key": p.Key, "Now": p.now(), "S": s.State(), "Said": err.Error(), "Bad": true, "RepoView": "setup", "Query": ""})
			return true
		}
		p.render(w, http.StatusOK, "edit", map[string]any{"Key": p.Key, "F": f})
	case rest == "setup/models" && get:
		p.longer(w)
		models, err := s.AgyModels(r.Context())
		data := map[string]any{"Key": p.Key, "Models": models}
		if err != nil {
			data["Problem"] = err.Error()
		}
		p.render(w, http.StatusOK, "models", data)
	case rest == "setup/hydrator/mcp" && get:
		p.render(w, http.StatusOK, "hydrator-mcp", map[string]any{"Key": p.Key, "Now": p.now(), "S": s.State(), "Said": said(r)})
	case rest == "setup/schedule" && get:
		st := s.State()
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
	case post:
		p.setupAction(w, r, strings.TrimPrefix(rest, "setup/"))
	case slices.Contains(setupActions, strings.TrimPrefix(rest, "setup/")):
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "an action is a POST from the page", http.StatusMethodNotAllowed)
	default:
		http.NotFound(w, r)
	}
	return true
}

// setupActions are the setup page's actions, each a POST.
var setupActions = []string{"login", "jira", "jira-on", "teams", "teams-on", "tickets", "coderabbit", "coderabbit-deep", "coderabbit-verify", "star", "repo", "infer", "agent-model", "hydrator", "hydrator/mcp", "hydrator/mcp/sync", "schedule", "schedule-on", ActionScheduleRun, "schedule-remove", "app", "edit", "agy", "notify", "notify-on", "doctor", "restart", "stop"}

// longer gives an answer that asks the network, which can be slow just
// when setup is needed, the time Setup.Wait allows, past the server's own
// limit on writing.
func (p *Page) longer(w http.ResponseWriter) {
	if p.Setup.Wait > 0 {
		_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(p.Setup.Wait))
	}
}

func (p *Page) setupAction(w http.ResponseWriter, r *http.Request, action string) {
	if !p.fromPage(r) {
		http.Error(w, "an action must come from the page itself", http.StatusForbidden)
		return
	}
	limit := int64(maxSetupForm)
	if action == "edit" || action == "schedule" || action == "hydrator/mcp" {
		limit = maxEditForm
	}
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "the action's form can't be read", http.StatusBadRequest)
		return
	}
	s, f := p.Setup, r.PostForm
	var said string
	var err error
	switch action {
	case "login":
		p.longer(w)
		if err = s.StartLogin(r.Context()); err == nil {
			http.Redirect(w, r, "/"+p.Key+"/setup/login", http.StatusSeeOther)
			return
		}
	case "jira":
		p.longer(w)
		projects := strings.Join(f["projects"], "\n")
		previewID := strings.TrimSpace(f.Get("preview"))
		form := JiraForm{
			Site:          f.Get("site"),
			Email:         f.Get("email"),
			Token:         f.Get("token"),
			Projects:      projects,
			AddProjects:   f.Get("add_project"),
			RemoveProject: strings.TrimSpace(f.Get("remove_project")),
			CloudID:       f.Get("cloud_id"),
			Preview:       previewID != "" || (strings.TrimSpace(f.Get("remove_project")) != "" && f.Get("do") == "test"),
			PreviewID:     previewID,
		}
		save := f.Get("do") == "save" || (form.RemoveProject != "" && !form.Preview)
		if !save && (form.PreviewID == "" || form.PreviewID == "1") {
			form.PreviewID = newPreviewID()
		}
		said, err = s.Jira(r.Context(), form, save)
		if err != nil || !save {
			// A test, or a refusal, keeps what was typed, but the token, and
			// a cloud ID only if it is one: a token pasted into that box by
			// mistake would otherwise come back in the page.
			st := s.State()
			hasReqPreview := false
			if s.JiraPreview != nil && form.PreviewID != "" && form.PreviewID != "1" {
				if disc, man, ok := s.JiraPreview(form.PreviewID, form.Site); ok {
					st.Jira.Discovered, st.Jira.Manual = disc, man
					st.Jira.PreviewID = form.PreviewID
					hasReqPreview = true
				}
			}
			if st.Jira.PreviewID == "" && form.PreviewID != "" && (err == nil || form.Preview) {
				st.Jira.PreviewID = form.PreviewID
			}
			if form.RemoveProject == "" {
				if err != nil && !hasReqPreview && !strings.EqualFold(strings.TrimRight(strings.TrimSpace(form.Site), "/"), strings.TrimRight(strings.TrimSpace(st.Jira.Site), "/")) {
					st.Jira.Discovered, st.Jira.Manual = nil, nil
				}
				st.Jira.Site, st.Jira.Email, st.Jira.Projects, st.Jira.AddProjects, st.Jira.CloudID = form.Site, form.Email, form.Projects, form.AddProjects, ""
				if err == nil || form.Preview {
					st.Jira.Preview = true
				}
				if err == nil {
					st.Jira.AddProjects = ""
					if strings.TrimSpace(form.AddProjects) != "" {
						st.Jira.Projects = strings.TrimSpace(form.Projects + "\n" + form.AddProjects)
					}
				}
				if tickets.CloudID.MatchString(strings.ToLower(strings.TrimSpace(form.CloudID))) {
					st.Jira.CloudID = form.CloudID
				}
			} else if !save {
				st.Jira.Preview = true
				proj, addProj := form.Projects, form.AddProjects
				if err == nil {
					proj = removeProjectKey(proj, form.RemoveProject, "\n")
					addProj = removeProjectKey(addProj, form.RemoveProject, ", ")
				}
				st.Jira.Site, st.Jira.Email, st.Jira.Projects, st.Jira.AddProjects, st.Jira.CloudID = form.Site, form.Email, proj, addProj, ""
				if tickets.CloudID.MatchString(strings.ToLower(strings.TrimSpace(form.CloudID))) {
					st.Jira.CloudID = form.CloudID
				}
			}
			code := http.StatusOK
			if err != nil {
				said, code = err.Error(), http.StatusConflict
			}
			p.render(w, code, "setup", map[string]any{"Key": p.Key, "Now": p.now(), "S": st, "Said": said, "Bad": err != nil, "RepoView": "setup", "Query": ""})
			return
		}
	case "jira-on":
		said, err = s.JiraOn(f.Get("on") == "1")
	case "teams":
		save := f.Get("do") == "save"
		if said, err = s.Teams(r.Context(), f.Get("webhook_url"), save); err == nil && !save {
			p.render(w, http.StatusOK, "setup", map[string]any{"Key": p.Key, "Now": p.now(), "S": s.State(), "Said": said, "RepoView": "setup", "Query": ""})
			return
		}
	case "teams-on":
		said, err = s.TeamsOn(f.Get("on") == "1")
	case "tickets":
		p.longer(w)
		said, err = s.Tickets(f.Get("repo"), f.Get("on") == "1")
		if fetchDone(w, r, err) {
			return
		}
	case "coderabbit":
		p.longer(w)
		said, err = s.CodeRabbit(f.Get("repo"), f.Get("on") == "1")
		if fetchDone(w, r, err) {
			return
		}
	case "coderabbit-deep":
		if s.CodeRabbitDeep == nil {
			http.NotFound(w, r)
			return
		}
		p.longer(w)
		said, err = s.CodeRabbitDeep(f.Get("repo"), f.Get("on") == "1")
		if fetchDone(w, r, err) {
			return
		}
	case "coderabbit-verify":
		if s.CodeRabbitVerify == nil {
			http.NotFound(w, r)
			return
		}
		p.longer(w)
		said, err = s.CodeRabbitVerify(f.Get("repo"), f.Get("on") == "1")
		if fetchDone(w, r, err) {
			return
		}
	case "star":
		if s.Star == nil {
			http.NotFound(w, r)
			return
		}
		said, err = s.Star(f.Get("repo"), f.Get("on") == "1")
		if fetchDone(w, r, err) {
			return
		}
	case "repo":
		if s.Repo == nil {
			err = errors.New("repository settings aren't available")
			break
		}
		p.longer(w)
		form := RepoForm{
			Repo:           strings.TrimSpace(f.Get("repo")),
			Base:           strings.TrimSpace(f.Get("base")),
			Model:          strings.TrimSpace(f.Get("model")),
			MaxCheckFixes:  strings.TrimSpace(f.Get("max_check_fixes")),
			MaxReviews:     strings.TrimSpace(f.Get("max_reviews")),
			MinorThreshold: strings.TrimSpace(f.Get("minor_threshold")),
			MaxTokens:      strings.TrimSpace(f.Get("max_tokens")),
			MaxDuration:    strings.TrimSpace(f.Get("max_duration")),
			SpendTokens:    strings.TrimSpace(f.Get("spend_tokens")),
			SpendReviews:   strings.TrimSpace(f.Get("spend_reviews")),
		}
		said, err = s.Repo(form)
	case "infer":
		if s.Infer == nil {
			err = errors.New("toolchain inference isn't available")
			break
		}
		p.longer(w)
		said, err = s.Infer(r.Context(), strings.TrimSpace(f.Get("repo")))
	case "agent-model":
		form := AgentModelForm{Default: f.Get("default"), Plan: f.Get("plan"), Hydrator: f.Get("hydrator"), Rules: strings.ReplaceAll(f.Get("rules"), "\r\n", "\n")}
		if said, err = s.AgentModel(form); err != nil {
			// A refusal keeps what was typed, to fix: one rule wrong
			// shouldn't cost the rest, unless a field matched a credential rule.
			st := s.State()
			keepSafe(&st.Agent.Default, form.Default)
			keepSafe(&st.Agent.Plan, form.Plan)
			keepSafe(&st.Agent.Hydrator, form.Hydrator)
			keepSafe(&st.Agent.Rules, form.Rules)
			p.render(w, http.StatusConflict, "setup", map[string]any{"Key": p.Key, "Now": p.now(), "S": st, "Said": err.Error(), "Bad": true, "RepoView": "setup", "Query": ""})
			return
		}
	case "hydrator":
		if s.Hydrator == nil {
			http.NotFound(w, r)
			return
		}
		form := HydratorForm{
			MaxFileMB:  strings.TrimSpace(f.Get("max_file_mb")),
			MaxTotalMB: strings.TrimSpace(f.Get("max_total_mb")),
			MaxFiles:   strings.TrimSpace(f.Get("max_files")),
		}
		if said, err = s.Hydrator(form); err != nil {
			st := s.State()
			form.applyTo(&st.Hydrator)
			p.render(w, http.StatusConflict, "setup", map[string]any{"Key": p.Key, "Now": p.now(), "S": st, "Said": err.Error(), "Bad": true, "RepoView": "setup", "Query": ""})
			return
		}
	case "hydrator/mcp":
		if s.HydratorMCP == nil {
			http.NotFound(w, r)
			return
		}
		form := parseHydratorMCPForm(f)
		if said, err = s.HydratorMCP(form); err != nil {
			st := s.State()
			applyHydratorMCPSelections(&st.Hydrator.MCP, form)
			p.render(w, http.StatusConflict, "hydrator-mcp", map[string]any{"Key": p.Key, "Now": p.now(), "S": st, "Said": err.Error(), "Bad": true})
			return
		}
		p.done(w, r, "setup/hydrator/mcp", said)
		return
	case "hydrator/mcp/sync":
		if s.HydratorMCPSync == nil {
			http.NotFound(w, r)
			return
		}
		p.longer(w)
		if said, err = s.HydratorMCPSync(r.Context()); err != nil {
			p.render(w, http.StatusConflict, "hydrator-mcp", map[string]any{"Key": p.Key, "Now": p.now(), "S": s.State(), "Said": err.Error(), "Bad": true})
			return
		}
		p.done(w, r, "setup/hydrator/mcp", said)
		return
	case "schedule":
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
		if said, err = s.ScheduleSet(form); err != nil {
			st := s.State()
			if len(secretscan.Found(form.Prompt)) > 0 {
				form.Prompt = ""
			}
			st.ScheduleDraft = form
			p.render(w, http.StatusConflict, "schedule", map[string]any{"Key": p.Key, "S": st, "Said": err.Error(), "Bad": true})
			return
		}
	case "schedule-on":
		said, err = s.ScheduleOn(strings.TrimSpace(f.Get("id")), f.Get("on") == "1")
		if fetchDone(w, r, err) {
			return
		}
	case ActionScheduleRun:
		said, err = s.ScheduleRun(r.Context(), strings.TrimSpace(f.Get("id")))
	case "schedule-remove":
		said, err = s.ScheduleRemove(strings.TrimSpace(f.Get("id")))
	case "app":
		p.longer(w)
		form := AppForm{Form: f.Get("form"), AuthMode: f.Get("auth_mode"), ClientID: f.Get("client_id"), Owner: f.Get("owner"), CommitAuthor: f.Get("commit_author"), MaxRounds: f.Get("max_rounds"), Token: f.Get("token")}
		if said, err = s.App(r.Context(), form); err != nil {
			st := s.State()
			form.applyTo(&st.GitHub)
			p.render(w, http.StatusConflict, "setup", map[string]any{"Key": p.Key, "Now": p.now(), "S": st, "Said": err.Error(), "Bad": true, "RepoView": "setup", "Query": ""})
			return
		}
	case "edit":
		// A browser posts a textarea's lines with CRLF; the file keeps LF,
		// as the CLI writes it.
		kind, name, content := f.Get("kind"), f.Get("name"), strings.ReplaceAll(f.Get("content"), "\r\n", "\n")
		if said, err = s.SaveFile(kind, name, content); err != nil {
			// The edit comes back as it was typed, to fix.
			view, ferr := s.File(kind, name)
			if ferr != nil {
				break
			}
			view.Content = content
			p.render(w, http.StatusConflict, "edit", map[string]any{"Key": p.Key, "F": view, "Said": err.Error(), "Bad": true})
			return
		}
	case "agy":
		said, err = s.AgyRules()
	case "notify":
		said, err = s.Notify(r.Context())
	case "notify-on":
		said, err = s.NotifyOn(f.Get("on") == "1")
	case "doctor":
		p.longer(w)
		p.render(w, http.StatusOK, "doctor", map[string]any{"Key": p.Key, "Checks": s.Doctor(r.Context())})
		return
	case "restart":
		if s.Restart == nil {
			http.Error(w, "nothing here would start the orchestrator again; run agy-orchestrator start", http.StatusConflict)
			return
		}
		if said, err = s.Restart(); err == nil {
			// The page goes with the orchestrator, and comes back at a new
			// link, so this answer leads nowhere.
			p.render(w, http.StatusOK, "result", map[string]any{"Key": p.Key, "Said": said, "OK": true, "Final": true})
			return
		}
	case "stop":
		if said, err = s.Stop(); err == nil {
			// The page goes with the orchestrator, so this answer leads
			// nowhere either.
			p.render(w, http.StatusOK, "result", map[string]any{"Key": p.Key, "Said": said, "OK": true, "Final": true})
			return
		}
	default:
		http.NotFound(w, r)
		return
	}
	if err != nil {
		// A refusal shows on setup itself, where the action was, as an
		// answer does.
		q := strings.TrimSpace(f.Get("q"))
		if len(q) > maxQuery {
			q = strings.ToValidUTF8(q[:maxQuery], "")
		}
		p.render(w, http.StatusConflict, "setup", map[string]any{"Key": p.Key, "Now": p.now(), "S": s.State(), "Said": err.Error(), "Bad": true, "RepoView": repoView(f.Get("repos")), "Query": q})
		return
	}
	back, keep := "setup", url.Values{}
	if rv := repoView(f.Get("repos")); rv != "setup" {
		keep.Set("repos", rv)
	}
	if q := strings.TrimSpace(f.Get("q")); q != "" && len(q) <= maxQuery {
		keep.Set("q", q)
	}
	if len(keep) > 0 {
		back += "?" + keep.Encode()
	}
	p.done(w, r, back, said)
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
	var modes map[string]string
	for k, vals := range f {
		srv, ok := strings.CutPrefix(k, "mode:")
		srv = strings.TrimSpace(srv)
		if !ok || srv == "" || len(vals) == 0 {
			continue
		}
		if modes == nil {
			modes = make(map[string]string)
		}
		modes[srv] = strings.TrimSpace(vals[0])
	}
	return HydratorMCPForm{Tools: f["tool"], Modes: modes}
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
		if mode := form.Modes[srv.Name]; ctxbundle.ValidMCPMode(mode) {
			srv.Mode = mode
		}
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
			if mode := form.Modes[tl.Server]; ctxbundle.ValidMCPMode(mode) {
				tl.Mode = mode
			}
			kept = append(kept, tl)
			totalEnabled++
		}
	}
	mcp.UnlistedEnabled = kept
	mcp.EnabledCount = totalEnabled
}
