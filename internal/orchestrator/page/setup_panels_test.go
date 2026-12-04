package page

import (
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/tickets"
)

func TestJiraHasItsOwnOnAndOffAndReposTheirGitHubIssues(t *testing.T) {
	t.Parallel()
	f := newFixture()
	s := &setupFake{state: SetupState{
		Jira:  JiraState{Site: "https://acme.atlassian.net", Email: "me@acme.com", Projects: "KW", HasToken: true},
		Repos: []RepoState{{Name: "kodalitywasm", Tickets: true}},
	}}
	f.withSetup(s, false)
	key := "/" + testKey + "/"
	body := f.get(t, key+"setup").Body.String()
	for _, want := range []string{"takes its tickets", "Stop taking Jira tickets", `action="/` + testKey + `/setup/jira-on"`, `name="on" value="0"`,
		`data-jira-active="1"`, `<span class="tag repo-sources-tag ok">Sources: GitHub &#43; Jira</span>`,
		"Taking GitHub issues from this repo. Jira is enabled globally and routes matching tickets here.", "Stop taking its GitHub issues"} {
		if !strings.Contains(body, want) {
			t.Errorf("setup, Jira on, lacks %q", want)
		}
	}
	s.state.Jira.Off = true
	body = f.get(t, key+"setup").Body.String()
	for _, want := range []string{">off<", "Take Jira tickets", `name="on" value="1"`,
		`data-jira-active="0"`, `<span class="tag repo-sources-tag ok">Sources: GitHub</span>`,
		"Taking GitHub issues from this repo. Global Jira intake is currently off."} {
		if !strings.Contains(body, want) {
			t.Errorf("setup, Jira off, lacks %q", want)
		}
	}
	for i, on := range []string{"0", "1"} {
		if w := f.post(t, key+"setup/jira-on", url.Values{"on": {on}}, nil); w.Code != http.StatusSeeOther || len(s.jiraOn) != i+1 || s.jiraOn[i] != (on == "1") {
			t.Errorf("POST jira-on %s = %d, %v", on, w.Code, s.jiraOn)
		}
	}
	if w := f.get(t, key+"setup/jira-on"); w.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET setup/jira-on = %d", w.Code)
	}
	// With no Jira set up, there is nothing to turn on or off, and the projects section prompts to test or save.
	s.state.Jira = JiraState{}
	if body := f.get(t, key+"setup").Body.String(); strings.Contains(body, "setup/jira-on") || !strings.Contains(body, "Test or save your Jira credentials to load your projects.") {
		t.Error("setup offers Jira's on and off with no Jira set up, or omits the project discovery prompt")
	}
	// ProjectOptions merges discovered, manual and selected keys, ignoring invalid or duplicate entries.
	opts := (JiraState{
		Projects:   "kw, kw, bad key, APP",
		Discovered: []tickets.JiraProject{{Key: "KW", Name: ""}, {Key: "KW", Name: ""}, {Key: "bad key", Name: "Bad"}, {Key: "PROJ", Name: ""}, {Key: "PROJ", Name: "Example Project"}},
		Manual:     []tickets.JiraProject{{Key: "KW", Name: "KodalityWasm"}, {Key: "OPS", Name: ""}, {Key: "OPS", Name: "Operations"}, {Key: "bad key", Name: "Bad"}},
	}).ProjectOptions()
	wantOpts := []JiraProjectOption{
		{Key: "APP", Selected: true, Manual: true},
		{Key: "KW", Name: "KodalityWasm", Selected: true, Manual: false},
		{Key: "OPS", Name: "Operations", Selected: false, Manual: true},
		{Key: "PROJ", Name: "Example Project", Selected: false, Manual: false},
	}
	if len(opts) != len(wantOpts) || opts[0] != wantOpts[0] || opts[1] != wantOpts[1] || opts[2] != wantOpts[2] || opts[3] != wantOpts[3] {
		t.Errorf("ProjectOptions() = %+v", opts)
	}
	// Auto-discovered projects have no remove button, while manually added projects do.
	s.state.Jira = JiraState{
		Site:       "https://acme.atlassian.net",
		Email:      "me@acme.com",
		Projects:   "KW\nAPP",
		Discovered: []tickets.JiraProject{{Key: "PROJ", Name: "Example Project"}, {Key: "KW", Name: "KodalityWasm"}},
		Manual:     []tickets.JiraProject{{Key: "APP", Name: "Example App"}},
		HasToken:   true,
	}
	body = f.get(t, key+"setup").Body.String()
	if strings.Contains(body, `name="remove_project" value="PROJ"`) || strings.Contains(body, `name="remove_project" value="KW"`) || !strings.Contains(body, `name="remove_project" value="APP"`) {
		t.Errorf("manual vs auto-discovered remove buttons:\n%s", body)
	}
	wTest := f.post(t, key+"setup/jira", url.Values{"site": {"https://acme.atlassian.net"}, "email": {"me@acme.com"}, "projects": {"KW"}, "add_project": {"OPS"}, "do": {"test"}}, nil)
	if wTest.Code != http.StatusOK || len(s.jira) != 1 || s.jira[0].AddProjects != "OPS" || !strings.Contains(wTest.Body.String(), `id="jira-project-OPS" name="projects" type="checkbox" role="switch" value="OPS" checked`) || !strings.Contains(wTest.Body.String(), `id="jira-add-project" name="add_project" class="mono" value=""`) {
		t.Errorf("POST jira test with add_project = %d, %+v:\n%s", wTest.Code, s.jira, wTest.Body)
	}
	if s.jira[0].PreviewID == "" || !strings.Contains(wTest.Body.String(), `class="chip-remove" form="jira-remove-OPS" name="remove_project" value="OPS"`) || !strings.Contains(wTest.Body.String(), `<form id="jira-remove-OPS" method="post" action="/`+testKey+`/setup/jira"><input type="hidden" name="site" value="https://acme.atlassian.net"><input type="hidden" name="preview" value="`+s.jira[0].PreviewID+`">`) {
		t.Errorf("preview remove button must stay on its own form so Test stays default:\n%s", wTest.Body)
	}
	s.jiraPreview = map[string][2][]tickets.JiraProject{
		s.jira[0].PreviewID: {
			{{Key: "PROJ", Name: "Example Project"}, {Key: "KW", Name: "KodalityWasm"}},
			{{Key: "APP", Name: "Example App"}},
		},
	}
	cloudUUID := "11111111-2222-3333-4444-555555555555"
	if w := f.post(t, key+"setup/jira", url.Values{"site": {"https://acme.atlassian.net"}, "email": {"me@acme.com"}, "cloud_id": {cloudUUID}, "projects": {"KW\nOPS"}, "add_project": {"A, OPS, C"}, "remove_project": {"OPS"}, "preview": {s.jira[0].PreviewID}}, nil); w.Code != http.StatusOK || len(s.jira) != 2 || s.jira[1].RemoveProject != "OPS" || !s.jira[1].Preview || s.jira[1].PreviewID != s.jira[0].PreviewID || s.saved[1] || strings.Contains(w.Body.String(), `id="jira-project-OPS"`) || !strings.Contains(w.Body.String(), `value="A, C"`) || !strings.Contains(w.Body.String(), cloudUUID) {
		t.Errorf("POST jira preview remove_project = %d, %+v, saved=%v:\n%s", w.Code, s.jira, s.saved, w.Body)
	}
	if w := f.post(t, key+"setup/unknown", nil, nil); w.Code != http.StatusNotFound {
		t.Errorf("POST setup/unknown = %d", w.Code)
	}
	if w := f.post(t, key+"setup/jira", url.Values{"site": {"https://acme.atlassian.net"}, "remove_project": {"APP"}}, nil); w.Code != http.StatusSeeOther || len(s.jira) != 3 || s.jira[2].RemoveProject != "APP" || !s.saved[2] {
		t.Errorf("POST jira remove_project = %d, %+v, saved=%v", w.Code, s.jira, s.saved)
	}
	// With Jira on and a token saved, but no project selected, the panel shows a warning state.
	s.state.Jira.Projects = ""
	if body := f.get(t, key+"setup").Body.String(); !strings.Contains(body, "no projects selected") || !strings.Contains(body, "No projects are selected: no new Jira tickets are taken") {
		t.Errorf("setup with no Jira projects selected:\n%s", body)
	}
}

func TestTeamsFormTestsAndSavesWithoutEchoingTheWebhookURL(t *testing.T) {
	t.Parallel()
	f := newFixture()
	s := &setupFake{state: SetupState{Teams: TeamsState{HasWebhook: true}}}
	f.withSetup(s, false)
	key := "/" + testKey + "/"
	body := f.get(t, key+"setup").Body.String()
	for _, want := range []string{"posts to its channel", "Stop posting to Teams", `role="switch"`, `action="/` + testKey + `/setup/teams"`, `action="/` + testKey + `/setup/teams-on"`, `action="/` + testKey + `/setup/notify-on"`, "<summary>Replace the webhook URL</summary>"} {
		if !strings.Contains(body, want) {
			t.Errorf("setup, Teams on, lacks %q", want)
		}
	}
	w := f.post(t, key+"setup/teams", url.Values{"webhook_url": {"https://example.com/workflows/secret-123"}, "do": {"test"}}, nil)
	if w.Code != http.StatusOK || len(s.teams) != 1 || s.teamsSaved[0] || strings.Contains(w.Body.String(), "secret-123") {
		t.Fatalf("POST teams test = %d:\n%s", w.Code, w.Body)
	}
	w = f.post(t, key+"setup/teams", url.Values{"webhook_url": {"https://example.com/workflows/secret-123"}, "do": {"save"}}, nil)
	if w.Code != http.StatusSeeOther || len(s.teams) != 2 || !s.teamsSaved[1] {
		t.Fatalf("POST teams save = %d", w.Code)
	}
	if w := f.post(t, key+"setup/teams-on", url.Values{"on": {"0"}}, nil); w.Code != http.StatusSeeOther || len(s.teamsOn) != 1 || s.teamsOn[0] {
		t.Fatalf("POST teams-on = %d, %v", w.Code, s.teamsOn)
	}
	if w := f.post(t, key+"setup/notify-on", url.Values{"on": {"1"}}, nil); w.Code != http.StatusSeeOther || len(s.notifyOn) != 1 || !s.notifyOn[0] {
		t.Fatalf("POST notify-on = %d, %v", w.Code, s.notifyOn)
	}
	if w := f.get(t, key+"setup/notify-on"); w.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET setup/notify-on = %d", w.Code)
	}
}

func TestSetupShowsAndActsOnScheduledPrompts(t *testing.T) {
	t.Parallel()
	f := newFixture()
	s := &setupFake{state: SetupState{
		Repos:         []RepoState{{Name: "kodalitywasm"}},
		ScheduleDraft: ScheduleForm{Cadence: "daily", At: "09:00", PR: true},
		Schedules: []ScheduleState{
			{ID: "kt-to-go", Repo: "kodalitywasm", Title: "Migrate next Kotlin package to Go", Prompt: "Port next package", Cadence: "daily", At: "09:00", When: "daily at 09:00", PR: false, Branch: "agy/sched-kt-to-go"},
			{ID: "dep-audit", Repo: "kodalitywasm", Title: "Audit deps", Prompt: "Check deps", Cadence: "weekly", Day: "mon", At: "10:00", When: "weekly on Mon at 10:00", PR: true, Branch: "agy/sched-dep-audit", Off: true},
		},
	}}
	f.withSetup(s, false)
	key := "/" + testKey + "/"
	body := f.get(t, key+"setup").Body.String()
	for _, want := range []string{
		"Scheduled prompts",
		"Migrate next Kotlin package to Go",
		"kt-to-go",
		"daily at 09:00",
		"Branch only (agy/sched-kt-to-go)",
		"weekly on Mon at 10:00",
		"PR</span>",
		`href="/` + testKey + `/setup/schedule"`,
		`href="/` + testKey + `/setup/schedule?id=kt-to-go"`,
		`action="/` + testKey + `/setup/schedule-on"`,
		`action="/` + testKey + `/setup/schedule-run"`,
		`action="/` + testKey + `/setup/schedule-remove"`,
		`role="switch"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("setup lacks %q:\n%s", want, body)
		}
	}
	schedPage := f.get(t, key+"setup/schedule?id=kt-to-go").Body.String()
	for _, want := range []string{
		"Edit scheduled prompt",
		`action="/` + testKey + `/setup/schedule"`,
		`value="Migrate next Kotlin package to Go"`,
		"Port next package",
	} {
		if !strings.Contains(schedPage, want) {
			t.Errorf("schedule edit page lacks %q:\n%s", want, schedPage)
		}
	}
	form := url.Values{
		"id":      {"kt-to-go"},
		"repo":    {"kodalitywasm"},
		"title":   {"Migrate next Kotlin package to Go"},
		"prompt":  {"Port\r\nnext"},
		"cadence": {"daily"},
		"at":      {"09:00"},
	}
	if w := f.post(t, key+"setup/schedule", form, nil); w.Code != http.StatusSeeOther || len(s.schedules) != 1 || s.schedules[0].Prompt != "Port\nnext" || s.schedules[0].PR {
		t.Fatalf("POST schedule (branch-only) = %d, %+v", w.Code, s.schedules)
	}
	form.Set("pr", "1")
	form.Set("prompt", strings.Repeat("=\n", 5000))
	if w := f.post(t, key+"setup/schedule", form, nil); w.Code != http.StatusSeeOther || len(s.schedules) != 2 || !s.schedules[1].PR {
		t.Fatalf("POST schedule (PR) = %d, %+v", w.Code, s.schedules)
	}
	if w := f.post(t, key+"setup/schedule-on", url.Values{"id": {"kt-to-go"}, "on": {"0"}}, nil); w.Code != http.StatusSeeOther || len(s.scheduleOn) != 1 || s.scheduleOn[0] != "kt-to-go-" {
		t.Fatalf("POST schedule-on = %d, %v", w.Code, s.scheduleOn)
	}
	if w := f.post(t, key+"setup/schedule-run", url.Values{"id": {"kt-to-go"}}, nil); w.Code != http.StatusSeeOther || len(s.scheduleRuns) != 1 || s.scheduleRuns[0] != "kt-to-go" {
		t.Fatalf("POST schedule-run = %d, %v", w.Code, s.scheduleRuns)
	}
	if w := f.post(t, key+"setup/schedule-remove", url.Values{"id": {"kt-to-go"}}, nil); w.Code != http.StatusSeeOther || len(s.scheduleRem) != 1 || s.scheduleRem[0] != "kt-to-go" {
		t.Fatalf("POST schedule-remove = %d, %v", w.Code, s.scheduleRem)
	}
	s.err = errors.New("schedule prompt is required")
	w := f.post(t, key+"setup/schedule", url.Values{"repo": {"kodalitywasm"}, "title": {"Draft title"}, "cadence": {"weekly"}, "day": {"wed"}, "at": {"14:30"}, "pr": {"1"}}, nil)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `value="Draft title"`) {
		t.Fatalf("refused schedule save = %d:\n%s", w.Code, w.Body)
	}
}

func TestReposAreSearchedFilteredAndStarredSmoothly(t *testing.T) {
	t.Parallel()
	st := SetupState{Repos: []RepoState{
		{Name: "alpha", CloneURL: "git@github.com:org/alpha.git", Tickets: true},
		{Name: "beta-api", CloneURL: "git@github.com:org/beta-api.git"},
		{Name: "gamma-api", CloneURL: "git@github.com:org/gamma-api.git", Starred: true},
	}}
	names := func(rs []RepoState) []string {
		var out []string
		for _, r := range rs {
			out = append(out, r.Name)
		}
		return out
	}
	for _, tc := range []struct {
		view string
		q    string
		want []string
	}{
		{"", "", []string{"gamma-api", "alpha"}},
		{"setup", "", []string{"gamma-api", "alpha"}},
		{"starred", "", []string{"gamma-api"}},
		{"all", "", []string{"gamma-api", "alpha", "beta-api"}},
		{"setup", "API", []string{"gamma-api"}},
		{"starred", "alpha", nil},
		{"all", "api", []string{"gamma-api", "beta-api"}},
		{"all", "org/alpha", []string{"alpha"}},
		{"setup", "nothing", nil},
	} {
		if got := names(st.ListedRepos(tc.view, tc.q)); !slices.Equal(got, tc.want) {
			t.Errorf("ListedRepos(%q, %q) = %v, want %v", tc.view, tc.q, got, tc.want)
		}
	}
	if n := st.HiddenRepos(); n != 1 {
		t.Errorf("HiddenRepos() = %d; a starred repo isn't hidden", n)
	}
	if got := st.SetUpRepos(); got != 2 {
		t.Errorf("SetUpRepos() = %d, want 2", got)
	}
	if got := st.StarredRepos(); got != 1 {
		t.Errorf("StarredRepos() = %d, want 1", got)
	}
	if !st.Repos[0].OtherSetUp() || st.Repos[1].OtherSetUp() || st.Repos[2].OtherSetUp() {
		t.Errorf("OtherSetUp() = [%v %v %v], want [true false false]", st.Repos[0].OtherSetUp(), st.Repos[1].OtherSetUp(), st.Repos[2].OtherSetUp())
	}
	if st.Repos[0].BaseSetUp() || !(RepoState{Checks: []string{"test"}}).BaseSetUp() || !(RepoState{CustomBase: true}).SetUp() || !(RepoState{Configured: true}).BaseSetUp() {
		t.Error("BaseSetUp() should exclude Tickets/CodeRabbitOff/CodeRabbitVerify and include Checks, CustomBase, and Configured")
	}
	if verifyOnly := (RepoState{CodeRabbitVerify: true}); verifyOnly.BaseSetUp() || !verifyOnly.OtherSetUp() || !verifyOnly.SetUp() {
		t.Errorf("CodeRabbitVerify RepoState: BaseSetUp=%v OtherSetUp=%v SetUp=%v", verifyOnly.BaseSetUp(), verifyOnly.OtherSetUp(), verifyOnly.SetUp())
	}
	if deepOffOnly := (RepoState{CodeRabbitDeepOff: true}); deepOffOnly.BaseSetUp() || !deepOffOnly.OtherSetUp() || !deepOffOnly.SetUp() {
		t.Errorf("CodeRabbitDeepOff RepoState: BaseSetUp=%v OtherSetUp=%v SetUp=%v", deepOffOnly.BaseSetUp(), deepOffOnly.OtherSetUp(), deepOffOnly.SetUp())
	}

	f := newFixture()
	s := &setupFake{state: st}
	f.withSetup(s, false)
	key := "/" + testKey + "/"
	body := f.get(t, key+"setup?repos=all&q=api").Body.String()
	if !strings.Contains(body, `name="q" value="api"`) || strings.Index(body, `data-repo="gamma-api"`) > strings.Index(body, `data-repo="beta-api"`) {
		t.Errorf("setup searching api lists the wrong repos, or not starred first:\n%s", body)
	}
	for _, want := range []string{
		`action="/` + testKey + `/setup/star"`,
		`aria-pressed="true"`, `class="star on"`, `aria-pressed="false"`,
		`<use href="#i-star"/>`, `<use href="#i-search"/>`,
		`data-repo-view="setup"`, `data-repo-view="starred"`, `data-repo-view="all"`, `aria-current="true"`,
		`data-repo="alpha" hidden`, `data-repo="gamma-api"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("setup searching api lacks %q", want)
		}
	}
	starredBody := f.get(t, key+"setup?repos=starred").Body.String()
	if !strings.Contains(starredBody, `data-repo-view="starred" aria-current="true"`) || !strings.Contains(starredBody, `data-repo="alpha" hidden`) || strings.Contains(starredBody, `data-repo="gamma-api" hidden`) {
		t.Errorf("setup?repos=starred should show only starred repos:\n%s", starredBody)
	}
	if body := f.get(t, key+"setup?q=nothing").Body.String(); !strings.Contains(body, "No set-up repo matches") {
		t.Error("a search that matches nothing doesn't say so")
	}
	if body := f.get(t, key+"setup?repos=starred&q=nothing").Body.String(); !strings.Contains(body, "No starred repo matches") {
		t.Error("a starred search that matches nothing doesn't say so")
	}
	long := strings.Repeat("a", maxQuery+50)
	if body := f.get(t, key+"setup?q="+long).Body.String(); strings.Contains(body, long) {
		t.Error("a search longer than the bound came back whole")
	}
	// Standard form POST redirects and preserves repos=starred and q.
	w := f.post(t, key+"setup/star", url.Values{"repo": {"beta-api"}, "on": {"1"}, "repos": {"starred"}, "q": {"api"}}, nil)
	if loc := w.Header().Get("Location"); w.Code != http.StatusSeeOther || !strings.HasPrefix(loc, "/"+testKey+"/setup?q=api&repos=starred&said=") || !slices.Equal(s.stars, []string{"beta-api+"}) {
		t.Errorf("starring from a search = %d, back to %q, stars %v; want it starred and the view + search kept", w.Code, loc, s.stars)
	}
	// Background fetch POST with X-Requested-With: fetch returns 204 No Content without redirecting.
	s.stars = nil
	w = f.post(t, key+"setup/star", url.Values{"repo": {"beta-api"}, "on": {"0"}}, map[string]string{"X-Requested-With": "fetch"})
	if w.Code != http.StatusNoContent || w.Body.Len() != 0 || !slices.Equal(s.stars, []string{"beta-api-"}) {
		t.Errorf("fetch star = %d (%q), stars %v; want 204 empty and beta-api-", w.Code, w.Body.String(), s.stars)
	}
	// A refused fetch star answers 409 so the browser rolls the button back, and a refused form star keeps the view and bounds q.
	s.err = errors.New("unknown repository")
	if w := f.post(t, key+"setup/star", url.Values{"repo": {"nope"}, "on": {"1"}}, map[string]string{"X-Requested-With": "fetch"}); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "unknown repository") {
		t.Errorf("refused fetch star = %d (%q); want 409", w.Code, w.Body.String())
	}
	if w := f.post(t, key+"setup/star", url.Values{"repo": {"nope"}, "on": {"1"}, "repos": {"starred"}, "q": {long}}, nil); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `data-repo-view="starred" aria-current="true"`) || strings.Contains(w.Body.String(), long) {
		t.Errorf("refused form star = %d:\n%s", w.Code, w.Body)
	}
	// Background fetch POSTs on tickets, coderabbit-deep, coderabbit, coderabbit-verify, and schedule-on also return 204 No Content (or 409 on refusal).
	for _, act := range []struct {
		path string
		form url.Values
	}{
		{"setup/tickets", url.Values{"repo": {"beta-api"}, "on": {"1"}}},
		{"setup/coderabbit-deep", url.Values{"repo": {"beta-api"}, "on": {"0"}}},
		{"setup/coderabbit", url.Values{"repo": {"beta-api"}, "on": {"0"}}},
		{"setup/coderabbit-verify", url.Values{"repo": {"beta-api"}, "on": {"1"}}},
		{"setup/schedule-on", url.Values{"id": {"kt-to-go"}, "on": {"0"}}},
	} {
		s.err = nil
		if w := f.post(t, key+act.path, act.form, map[string]string{"X-Requested-With": "fetch"}); w.Code != http.StatusNoContent || w.Body.Len() != 0 {
			t.Errorf("fetch %s = %d (%q); want 204 empty", act.path, w.Code, w.Body.String())
		}
		s.err = errors.New("refused toggle")
		if w := f.post(t, key+act.path, act.form, map[string]string{"X-Requested-With": "fetch"}); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "refused toggle") {
			t.Errorf("refused fetch %s = %d (%q); want 409", act.path, w.Code, w.Body.String())
		}
	}
	// With beta-api's CodeRabbit review now off, fetch POST to setup/coderabbit-deep returns 409 Conflict.
	s.err = nil
	if w := f.post(t, key+"setup/coderabbit-deep", url.Values{"repo": {"beta-api"}, "on": {"1"}}, map[string]string{"X-Requested-With": "fetch"}); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "CodeRabbit review is off") {
		t.Errorf("fetch setup/coderabbit-deep while review off = %d (%q); want 409", w.Code, w.Body.String())
	}
	s.err = nil
	if w := f.get(t, key+"setup/infer"); w.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET setup/infer = %d; want 405", w.Code)
	}
	w = f.post(t, key+"setup/infer", url.Values{"repo": {"beta-api"}, "repos": {"all"}, "q": {"api"}}, nil)
	if loc := w.Header().Get("Location"); w.Code != http.StatusSeeOther || !strings.HasPrefix(loc, "/"+testKey+"/setup?q=api&repos=all&said=Inferred+beta-api") || !slices.Equal(s.inferred, []string{"beta-api"}) {
		t.Errorf("POST setup/infer = %d, %q, inferred=%v; want 303 preserving repos=all and q=api", w.Code, loc, s.inferred)
	}
	s.err = errors.New("GitHub is unreachable")
	if w := f.post(t, key+"setup/infer", url.Values{"repo": {"beta-api"}, "repos": {"all"}, "q": {"api"}}, nil); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "GitHub is unreachable") || !strings.Contains(w.Body.String(), `data-repo-view="all" aria-current="true"`) {
		t.Errorf("refused setup/infer = %d:\n%s", w.Code, w.Body)
	}
	s.err = nil
	f.page.Setup.Infer = nil
	if w := f.post(t, key+"setup/infer", url.Values{"repo": {"beta-api"}}, nil); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "toolchain inference isn&#39;t available") {
		t.Errorf("setup/infer without handler = %d:\n%s", w.Code, w.Body)
	}
	f.page.Setup.Star = nil
	if w := f.post(t, key+"setup/star", url.Values{"repo": {"beta-api"}, "on": {"1"}}, nil); w.Code != http.StatusNotFound {
		t.Errorf("star without handler = %d; want 404", w.Code)
	}
}

func TestRepoStatusPillsAndJiraActiveStates(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		jira JiraState
		want bool
	}{
		{"empty", JiraState{}, false},
		{"no token", JiraState{Site: "https://acme.atlassian.net", Projects: "KW"}, false},
		{"off", JiraState{Site: "https://acme.atlassian.net", Projects: "KW", HasToken: true, Off: true}, false},
		{"no selected projects", JiraState{Site: "https://acme.atlassian.net", HasToken: true}, false},
		{"active", JiraState{Site: "https://acme.atlassian.net", Projects: "KW", HasToken: true}, true},
	} {
		if got := tc.jira.Active(); got != tc.want {
			t.Errorf("JiraState(%s).Active() = %v, want %v", tc.name, got, tc.want)
		}
	}
	for _, tc := range []struct {
		tickets, jiraActive   bool
		label, class, summary string
	}{
		{true, true, "Sources: GitHub + Jira", "ok", "Taking GitHub issues from this repo. Jira is enabled globally and routes matching tickets here."},
		{true, false, "Sources: GitHub", "ok", "Taking GitHub issues from this repo. Global Jira intake is currently off."},
		{false, true, "Sources: Jira", "brand", "GitHub issues are off for this repo. Jira is enabled globally and routes matching tickets here."},
		{false, false, "No ticket intake", "", "GitHub issues are off for this repo, and global Jira intake is off."},
	} {
		r := RepoState{Tickets: tc.tickets}
		if got := r.SourcesLabel(tc.jiraActive); got != tc.label {
			t.Errorf("SourcesLabel(%v,%v) = %q, want %q", tc.tickets, tc.jiraActive, got, tc.label)
		}
		if got := r.SourcesClass(tc.jiraActive); got != tc.class {
			t.Errorf("SourcesClass(%v,%v) = %q, want %q", tc.tickets, tc.jiraActive, got, tc.class)
		}
		if got := r.IntakeSummary(tc.jiraActive); got != tc.summary {
			t.Errorf("IntakeSummary(%v,%v) = %q, want %q", tc.tickets, tc.jiraActive, got, tc.summary)
		}
	}
	for _, tc := range []struct {
		off, deepOff, verify bool
		label, class         string
	}{
		{false, false, true, "CodeRabbit: Deep + Verify", "ok"},
		{false, false, false, "CodeRabbit: Deep", "ok"},
		{false, true, true, "CodeRabbit: Standard + Verify", "warn"},
		{false, true, false, "CodeRabbit: Standard", "warn"},
		{true, false, true, "CodeRabbit: Verify only (drafts)", "warn"},
		{true, true, true, "CodeRabbit: Verify only (drafts)", "warn"},
		{true, false, false, "CodeRabbit: Off (drafts)", "warn"},
		{true, true, false, "CodeRabbit: Off (drafts)", "warn"},
	} {
		r := RepoState{CodeRabbitOff: tc.off, CodeRabbitDeepOff: tc.deepOff, CodeRabbitVerify: tc.verify}
		if got := r.CodeRabbitLabel(); got != tc.label {
			t.Errorf("CodeRabbitLabel(%v,%v,%v) = %q, want %q", tc.off, tc.deepOff, tc.verify, got, tc.label)
		}
		if got := r.CodeRabbitClass(); got != tc.class {
			t.Errorf("CodeRabbitClass(%v,%v,%v) = %q, want %q", tc.off, tc.deepOff, tc.verify, got, tc.class)
		}
	}
}

func TestSetupPageRendersAndSavesHydratorSettings(t *testing.T) {
	t.Parallel()
	f := newFixture()
	s := &setupFake{state: SetupState{
		Hydrator: HydratorState{
			DefaultFileMB:  50,
			DefaultTotalMB: 200,
			DefaultFiles:   25,
		},
	}}
	f.withSetup(s, false)
	key := "/" + testKey + "/"
	body := f.get(t, key+"setup").Body.String()
	for _, want := range []string{
		`aria-label="Context hydrator"`,
		`name="max_file_mb"`,
		`name="max_total_mb"`,
		`name="max_files"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("GET setup missing %q", want)
		}
	}
	for _, unwant := range []string{
		`name="enabled"`,
		`name="jira_attachments"`,
	} {
		if strings.Contains(body, unwant) {
			t.Errorf("GET setup unexpectedly rendered removed toggle %q", unwant)
		}
	}

	w := f.post(t, key+"setup/hydrator", url.Values{
		"max_file_mb":  {"25"},
		"max_total_mb": {"100"},
		"max_files":    {"15"},
	}, nil)
	if w.Code != http.StatusSeeOther || len(s.hydrators) != 1 || s.hydrators[0].MaxFileMB != "25" || s.hydrators[0].MaxTotalMB != "100" || s.hydrators[0].MaxFiles != "15" {
		t.Fatalf("POST setup/hydrator = %d, saved=%+v", w.Code, s.hydrators)
	}

	s.err = errors.New("max_file_mb must be <= 500")
	wBad := f.post(t, key+"setup/hydrator", url.Values{"max_file_mb": {"bad"}}, nil)
	if wBad.Code != http.StatusConflict || !strings.Contains(wBad.Body.String(), "max_file_mb must be &lt;= 500") || !strings.Contains(wBad.Body.String(), `value="bad"`) {
		t.Fatalf("invalid POST setup/hydrator = %d:\n%s", wBad.Code, wBad.Body.String())
	}

	f.page.Setup.Hydrator = nil
	if wMissing := f.post(t, key+"setup/hydrator", url.Values{"max_file_mb": {"25"}}, nil); wMissing.Code != http.StatusNotFound {
		t.Fatalf("POST setup/hydrator without handler = %d; want 404", wMissing.Code)
	}
}

func TestSetupHydratorMCPSubpageAndSync(t *testing.T) {
	t.Parallel()
	f := newFixture()
	s := &setupFake{state: SetupState{
		Hydrator: HydratorState{
			DefaultFileMB:  50,
			DefaultTotalMB: 200,
			DefaultFiles:   25,
			MCP: HydratorMCPState{
				Synced:          true,
				EnabledCount:    2,
				TotalTools:      3,
				StandaloneCount: 1,
				PluginCount:     1,
				StaleCacheDirs:  2,
				Servers: []HydratorMCPServer{
					{
						Name:         "knowledge-catalog",
						Source:       "standalone",
						Transport:    "http",
						Status:       "enabled",
						Badge:        "http · enabled",
						Mode:         "ticket",
						Cached:       true,
						EnabledCount: 1,
						TotalCount:   2,
						ReadTools: []HydratorMCPTool{
							{ID: "mcp-tool-0-0", Spec: "knowledge-catalog/search_entries", Name: "search_entries", Description: "Search catalog", ReadOnlyHint: true, Enabled: true},
						},
						WriteTools: []HydratorMCPTool{
							{ID: "mcp-tool-0-1", Spec: "knowledge-catalog/create_entry_group", Name: "create_entry_group", Description: "Create entry group"},
						},
					},
					{
						Name:           "coderabbit_coderabbit",
						Source:         "plugin",
						Plugin:         "coderabbit",
						Badge:          "plugin: coderabbit",
						Mode:           "links",
						NeedsAttention: true,
						AttentionLabel: "sign-in required / uncached",
					},
				},
				UnlistedEnabled: []HydratorMCPTool{
					{ID: "mcp-unlisted-0", Spec: "custom/read_doc", Server: "custom", Mode: "links", Name: "custom/read_doc", Enabled: true},
				},
			},
		},
	}}
	f.withSetup(s, false)
	key := "/" + testKey + "/"

	setupBody := f.get(t, key+"setup").Body.String()
	for _, want := range []string{
		"MCP: 2 tools enabled",
		`href="/` + testKey + `/setup/hydrator/mcp"`,
		"Hydrator MCP settings",
	} {
		if !strings.Contains(setupBody, want) {
			t.Errorf("GET setup missing %q", want)
		}
	}
	for _, unwant := range []string{"Layer 1", "Layer 2", "url_hosts"} {
		if strings.Contains(setupBody, unwant) {
			t.Errorf("GET setup unexpectedly rendered %q", unwant)
		}
	}

	mcpBody := f.get(t, key+"setup/hydrator/mcp").Body.String()
	for _, want := range []string{
		"Hydrator MCP settings",
		`href="/` + testKey + `/setup"`,
		`action="/` + testKey + `/setup/hydrator/mcp/sync"`,
		`action="/` + testKey + `/setup/hydrator/mcp"`,
		"2 of 3 enabled",
		"1 standalone · 1 plugin · 2 stale cache dirs ignored",
		`<details class="mcp-server">`,
		`<details class="mcp-write-group">`,
		"1 write / unverified tool",
		"sign-in required / uncached",
		"ticket scope",
		"links only",
		`id="mcp-mode-0" name="mode:knowledge-catalog"`,
		`value="ticket" selected`,
		`id="mcp-mode-1" name="mode:coderabbit_coderabbit"`,
		"knowledge-catalog/search_entries",
		"custom/read_doc",
	} {
		if !strings.Contains(mcpBody, want) {
			t.Errorf("GET setup/hydrator/mcp missing %q:\n%s", want, mcpBody)
		}
	}
	for _, unwant := range []string{"<details class=\"mcp-server\" open", "<details class=\"mcp-write-group\" open", "Layer 1", "Layer 2", "url_hosts"} {
		if strings.Contains(mcpBody, unwant) {
			t.Errorf("GET setup/hydrator/mcp unexpectedly rendered %q", unwant)
		}
	}

	wSync := f.post(t, key+"setup/hydrator/mcp/sync", nil, nil)
	if wSync.Code != http.StatusSeeOther || s.hydratorSync != 1 {
		t.Fatalf("POST setup/hydrator/mcp/sync = %d, count=%d", wSync.Code, s.hydratorSync)
	}
	if wGetSync := f.get(t, key+"setup/hydrator/mcp/sync"); wGetSync.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET setup/hydrator/mcp/sync = %d, want 405", wGetSync.Code)
	}

	wSave := f.post(t, key+"setup/hydrator/mcp", url.Values{
		"tool":                   {"knowledge-catalog/search_entries", "custom/read_doc"},
		"mode:knowledge-catalog": {"ticket"},
		"mode:custom":            {"ticket"},
		"mode:":                  {"links"},
	}, nil)
	if wSave.Code != http.StatusSeeOther || len(s.hydratorMCP) != 1 || !slices.Equal(s.hydratorMCP[0].Tools, []string{"knowledge-catalog/search_entries", "custom/read_doc"}) || s.hydratorMCP[0].Modes["knowledge-catalog"] != "ticket" || s.hydratorMCP[0].Modes["custom"] != "ticket" {
		t.Fatalf("POST setup/hydrator/mcp = %d, saved=%+v", wSave.Code, s.hydratorMCP)
	}

	s.err = errors.New("invalid mcp tool")
	synToolCred := "ghp_" + strings.Repeat("Q7", 18)
	wBadSave := f.post(t, key+"setup/hydrator/mcp", url.Values{
		"tool":                       {"", synToolCred, "knowledge-catalog/create_entry_group", "custom/read_doc"},
		"mode:knowledge-catalog":     {"links"},
		"mode:coderabbit_coderabbit": {"invalid"},
		"mode:custom":                {"ticket"},
	}, nil)
	if wBadSave.Code != http.StatusConflict || !strings.Contains(wBadSave.Body.String(), "invalid mcp tool") {
		t.Fatalf("invalid POST setup/hydrator/mcp = %d", wBadSave.Code)
	}
	// Error render preserves submitted selection and valid submitted per-server modes.
	if !strings.Contains(wBadSave.Body.String(), `value="knowledge-catalog/create_entry_group" checked`) {
		t.Errorf("failed save lost submitted MCP selection:\n%s", wBadSave.Body.String())
	}
	if !strings.Contains(wBadSave.Body.String(), `value="custom/read_doc" checked`) || !strings.Contains(wBadSave.Body.String(), `<input type="hidden" name="mode:custom" value="ticket">`) {
		t.Errorf("failed save lost unlisted MCP selection or mode:\n%s", wBadSave.Body.String())
	}
	if strings.Contains(wBadSave.Body.String(), `value="knowledge-catalog/search_entries" checked`) {
		t.Errorf("failed save kept old MCP selection instead of submitted set")
	}
	if strings.Contains(wBadSave.Body.String(), `value="ticket" selected`) {
		t.Errorf("failed save did not preserve submitted links mode for knowledge-catalog")
	}

	// Rejected agent-model submission with a credential does not echo the credential back into HTML.
	s.state.Agent.Hydrator = "gemini-4-hydrogen-high"
	synCred := "ghp_" + strings.Repeat("Z9", 18)
	s.err = errors.New("invalid hydrator model")
	wCredSave := f.post(t, key+"setup/agent-model", url.Values{"hydrator": {synCred}}, nil)
	if wCredSave.Code != http.StatusConflict || strings.Contains(wCredSave.Body.String(), synCred) {
		t.Fatalf("rejected agent-model leaked credential into HTML response (status=%d)", wCredSave.Code)
	}
	if !strings.Contains(wCredSave.Body.String(), `value="gemini-4-hydrogen-high"`) {
		t.Errorf("rejected agent-model did not retain saved hydrator model value")
	}
	s.err = errors.New("invalid mcp tool")
	if wBadSync := f.post(t, key+"setup/hydrator/mcp/sync", nil, nil); wBadSync.Code != http.StatusConflict || !strings.Contains(wBadSync.Body.String(), "invalid mcp tool") {
		t.Fatalf("invalid POST setup/hydrator/mcp/sync = %d", wBadSync.Code)
	}

	f.page.Setup.HydratorMCP = nil
	if wNoSave := f.post(t, key+"setup/hydrator/mcp", nil, nil); wNoSave.Code != http.StatusNotFound {
		t.Fatalf("POST setup/hydrator/mcp without handler = %d, want 404", wNoSave.Code)
	}
	f.page.Setup.HydratorMCPSync = nil
	if wNoSync := f.post(t, key+"setup/hydrator/mcp/sync", nil, nil); wNoSync.Code != http.StatusNotFound {
		t.Fatalf("POST setup/hydrator/mcp/sync without handler = %d, want 404", wNoSync.Code)
	}
}
