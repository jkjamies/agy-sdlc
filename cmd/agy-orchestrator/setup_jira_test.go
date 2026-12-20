package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/doctor"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/page"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/tickets"
	"github.com/jkjamies/agy-sdlc/internal/platform/app"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
)

// boundFor is the header atlassian puts the host a request was bound for in.
const boundFor = "X-Bound-For"

// atlassian is a client that sends every request to srv, path and all,
// with the host it was bound for, such as Atlassian's gateway or a Jira
// site, in boundFor: so a test sees where each would have gone.
func atlassian(srv *httptest.Server) *http.Client {
	c := srv.Client()
	inner, to := c.Transport, srv.Listener.Addr().String()
	c.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		r = r.Clone(r.Context())
		r.Header.Set(boundFor, r.URL.Host)
		r.URL.Scheme, r.URL.Host, r.Host = "https", to, ""
		return inner.RoundTrip(r)
	})
	return c
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// withPath is r with another path, for a fake that serves under a prefix.
func withPath(r *http.Request, path string) *http.Request {
	r = r.Clone(r.Context())
	r.URL.Path = path
	return r
}

// jiraServer plays Jira's myself, activity search and project lookup, for one token.
func jiraServer(t *testing.T) *httptest.Server {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u, p, ok := r.BasicAuth(); !ok || u != "me@acme.com" || p != "good-token" {
			http.Error(w, `{"errorMessages":["no"]}`, http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/rest/api/3/myself":
			json.NewEncoder(w).Encode(map[string]string{"accountId": "a1", "displayName": "Ada"})
		case "/rest/api/3/search/jql":
			json.NewEncoder(w).Encode(map[string]any{
				"isLast": true,
				"issues": []map[string]any{
					{"fields": map[string]any{"project": map[string]string{"key": "PROJ", "name": "Example Project"}}},
					{"fields": map[string]any{"project": map[string]string{"key": "KW", "name": "KodalityWasm"}}},
					{"fields": map[string]any{"project": map[string]string{"key": "APP", "name": "Example App"}}},
				},
			})
		case "/rest/api/3/project/recent":
			json.NewEncoder(w).Encode([]map[string]string{
				{"key": "OT", "name": "Other"},
			})
		case "/rest/api/3/project/OPS":
			json.NewEncoder(w).Encode(map[string]string{"key": "OPS", "name": "Operations"})
		default:
			http.Error(w, `{"errorMessages":["no"]}`, http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestJiraIsTestedThenSavedWithTheRestOfTheConfigKept(t *testing.T) {
	e, s := setupEnv(t, "")
	srv := jiraServer(t)
	s.e.jiraHTTP = srv.Client()
	form := func(token, projects string) page.JiraForm {
		return page.JiraForm{Site: srv.URL, Email: "me@acme.com", Token: token, Projects: projects}
	}
	ctx := context.Background()
	before, _ := os.ReadFile(e.orchPath)
	for name, f := range map[string]page.JiraForm{
		"a site over http":     {Site: "http://acme.atlassian.net", Email: "me@acme.com", Token: "good-token", Projects: "KW"},
		"a site with a path":   {Site: srv.URL + "/x", Email: "me@acme.com", Token: "good-token", Projects: "KW"},
		"no email":             {Site: srv.URL, Email: "me", Token: "good-token", Projects: "KW"},
		"a project with a map": {Site: srv.URL, Email: "me@acme.com", Token: "good-token", Projects: "KW=demo"},
		"a bad project key":    {Site: srv.URL, Email: "me@acme.com", Token: "good-token", Projects: "k w"},
		"no token to keep":     {Site: srv.URL, Email: "me@acme.com", Token: "", Projects: "KW"},
		"a token Jira refuses": {Site: srv.URL, Email: "me@acme.com", Token: "bad-token", Projects: "KW"},
	} {
		if _, err := s.Jira(ctx, f, true); err == nil {
			t.Errorf("Jira with %s was taken", name)
		}
	}
	if after, _ := os.ReadFile(e.orchPath); string(after) != string(before) {
		t.Fatal("a refused Jira changed the config")
	}
	// A test alone saves nothing, while previewing discovered projects.
	said, err := s.Jira(ctx, (form("good-token", "kw")), false)
	if err != nil || !strings.Contains(said, "Ada") {
		t.Fatalf("test = %q, %v", said, err)
	}
	if st := s.State(); len(st.Jira.Discovered) != 4 {
		t.Errorf("previewed Jira projects after test = %+v, want 4", st.Jira.Discovered)
	}
	if after, _ := os.ReadFile(e.orchPath); string(after) != string(before) {
		t.Fatal("a test changed the config")
	}
	token := filepath.Join(os.Getenv("HOME"), ".agy-sdlc", "secrets", "jira-token")
	if _, err := os.Stat(token); !os.IsNotExist(err) {
		t.Fatal("a test saved the token")
	}
	if said, err := s.Jira(ctx, (form("good-token", "KW\nOT")), true); err != nil || !strings.Contains(said, "Saved") {
		t.Fatalf("save = %q, %v", said, err)
	}
	if info, err := os.Stat(token); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("the token file = %v, %v; want mode 600", info, err)
	}
	m := readConfig(t, e)
	jira := m["jira"].(map[string]any)
	if jira["base_url"] != srv.URL || jira["email"] != "me@acme.com" || jira["token_file"] != defaultJiraToken {
		t.Errorf("jira = %v", jira)
	}
	if p, _ := json.Marshal(jira["projects"]); string(p) != `["KW","OT"]` {
		t.Errorf("projects = %s", p)
	}
	if m["every"] != "5m" || m["approval"] == nil || m["github"] == nil {
		t.Errorf("the rest of the config wasn't kept: %v", m)
	}
	if info, _ := os.Stat(e.orchPath); info.Mode().Perm() != 0o600 {
		t.Errorf("the config is mode %v", info.Mode().Perm())
	}
	// With no token entered, the one saved is kept, and tested.
	if _, err := s.Jira(ctx, (form("", "KW")), true); err != nil {
		t.Fatalf("a save keeping the token: %v", err)
	}
	if b, _ := os.ReadFile(token); strings.TrimSpace(string(b)) != "good-token" {
		t.Error("a save with no token entered changed the token")
	}
	if st := s.State(); !st.Jira.HasToken || st.Jira.Projects != "KW" || st.Jira.Site != srv.URL {
		t.Errorf("Jira's state after the save = %+v", st.Jira)
	}
	// A token with scopes is tested through the gateway, and the cloud ID
	// saved with the rest.
	const id = "0123abcd-0123-4567-89ab-0123456789ab"
	var mu sync.Mutex
	var asked []string
	gateway := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		asked = append(asked, r.Header.Get(boundFor)+r.URL.Path)
		mu.Unlock()
		srv.Config.Handler.ServeHTTP(w, withPath(r, strings.TrimPrefix(r.URL.Path, "/ex/jira/"+id)))
	}))
	t.Cleanup(gateway.Close)
	s.e.jiraHTTP = atlassian(gateway)
	// Another site, by its gateway: the token is entered again.
	f := form("good-token", "KW")
	f.Site, f.CloudID = "https://acme.atlassian.net", strings.ToUpper(id)
	if _, err := s.Jira(ctx, f, true); err != nil {
		t.Fatalf("a save with a cloud ID: %v", err)
	}
	mu.Lock()
	if want := "api.atlassian.com/ex/jira/" + id + "/rest/api/3/myself"; !slices.Contains(asked, want) {
		t.Errorf("the test asked %q, not the gateway's %s", asked, want)
	}
	mu.Unlock()
	if jira := readConfig(t, e)["jira"].(map[string]any); jira["cloud_id"] != id || jira["base_url"] != "https://acme.atlassian.net" {
		t.Errorf("jira = %v", jira)
	}
	if st := s.State(); st.Jira.CloudID != id {
		t.Errorf("the cloud ID isn't shown: %+v", st.Jira)
	}
	f.CloudID = "not-an-id"
	if _, err := s.Jira(ctx, f, true); err == nil || !strings.Contains(err.Error(), "cloud ID") {
		t.Errorf("a bad cloud ID = %v", err)
	}
	// Manually added projects are verified on Jira before saving, resolve their
	// name, default to selected, persist in jira-projects.json even when toggled
	// off, can be removed, and auto-graduate once activity is found for them.
	f.CloudID = strings.ToUpper(id)
	f.AddProjects = "bad key"
	if _, err := s.Jira(ctx, f, true); err == nil {
		t.Error("an invalid manual project key was added")
	}
	f.AddProjects = "MISSING"
	if _, err := s.Jira(ctx, f, true); err == nil || !strings.Contains(err.Error(), "MISSING") {
		t.Errorf("an unknown manual project key = %v, want error", err)
	}
	f.AddProjects = "ops"
	if _, err := s.Jira(ctx, f, true); err != nil {
		t.Fatalf("save with manual project ops: %v", err)
	}
	if st := s.State(); !slices.Equal(st.Jira.Manual, []tickets.JiraProject{{Key: "OPS", Name: "Operations"}}) || !strings.Contains(st.Jira.Projects, "OPS") {
		t.Errorf("state after manual add = %+v", st.Jira)
	}
	// Toggling a manual project off keeps it in Manual so it stays in the list.
	f.AddProjects = ""
	f.Projects = "KW"
	if _, err := s.Jira(ctx, f, true); err != nil {
		t.Fatalf("save with manual project toggled off: %v", err)
	}
	if st := s.State(); !slices.Equal(st.Jira.Manual, []tickets.JiraProject{{Key: "OPS", Name: "Operations"}}) || strings.Contains(st.Jira.Projects, "OPS") {
		t.Errorf("state after toggling manual project off = %+v", st.Jira)
	}
	// Auto-discovered projects cannot be removed, while manual projects can.
	if _, err := s.Jira(ctx, page.JiraForm{RemoveProject: "KW"}, true); err == nil || !strings.Contains(err.Error(), "auto-discovered") {
		t.Errorf("removing an auto-discovered project = %v, want error", err)
	}
	if _, err := s.Jira(ctx, page.JiraForm{RemoveProject: "bad key"}, true); err == nil {
		t.Error("removing an invalid project key succeeded")
	}
	if _, err := s.Jira(ctx, page.JiraForm{RemoveProject: "UNKNOWN"}, true); err == nil {
		t.Error("removing an unknown project key succeeded")
	}
	if said, err := s.Jira(ctx, page.JiraForm{RemoveProject: "OPS"}, true); err != nil || !strings.Contains(said, "Removed Jira project OPS.") {
		t.Fatalf("remove manual project OPS while off = %q, %v", said, err)
	}
	// Removing a manual project while it is still selected removes it from both
	// Manual and jira.projects in orchestrator.json.
	f.AddProjects = "OPS"
	if _, err := s.Jira(ctx, f, true); err != nil {
		t.Fatalf("re-add manual project OPS: %v", err)
	}
	f.AddProjects = ""
	if said, err := s.Jira(ctx, page.JiraForm{RemoveProject: "OPS"}, true); err != nil || !strings.Contains(said, "Removed Jira project OPS.") {
		t.Fatalf("remove manual project OPS while selected = %q, %v", said, err)
	}
	if st := s.State(); len(st.Jira.Manual) != 0 || strings.Contains(st.Jira.Projects, "OPS") {
		t.Errorf("state after manual remove = %+v", st.Jira)
	}
	// Auto-graduation: when activity is later discovered for a manual project,
	// it is pruned from Manual and becomes auto-discovered.
	s.e.saveJiraProjects("https://acme.atlassian.net",
		[]tickets.JiraProject{{Key: "PROJ", Name: "Example Project"}, {Key: "KW", Name: "KodalityWasm"}},
		[]tickets.JiraProject{{Key: "APP", Name: "Example App"}},
	)
	if _, err := s.Jira(ctx, f, true); err != nil {
		t.Fatalf("save after APP gained activity: %v", err)
	}
	if st := s.State(); len(st.Jira.Manual) != 0 || !slices.Contains(st.Jira.Discovered, tickets.JiraProject{Key: "APP", Name: "Example App"}) {
		t.Errorf("state after APP auto-graduated = %+v", st.Jira)
	}
	// Testing a second site previews that site's projects once, while subsequent
	// normal page loads keep the saved site's projects.
	siteB := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rest/api/3/myself":
			json.NewEncoder(w).Encode(map[string]string{"accountId": "b1", "displayName": "Bob"})
		case "/rest/api/3/search/jql":
			json.NewEncoder(w).Encode(map[string]any{
				"isLast": true,
				"issues": []map[string]any{
					{"fields": map[string]any{"project": map[string]string{"key": "SITEB", "name": "Site B"}}},
				},
			})
		case "/rest/api/3/project/recent":
			w.Write([]byte(`[]`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(siteB.Close)
	s.e.jiraHTTP = siteB.Client()
	if _, err := s.Jira(ctx, page.JiraForm{Site: siteB.URL, Email: "me@acme.com", Token: "good-token"}, false); err != nil {
		t.Fatalf("test site B: %v", err)
	}
	if st := s.State(); !slices.Equal(st.Jira.Discovered, []tickets.JiraProject{{Key: "SITEB", Name: "Site B"}}) {
		t.Errorf("previewed projects for site B = %+v", st.Jira.Discovered)
	}
	// Persisted removal rejects a site mismatch, while preview removal updates only the preview.
	if _, err := s.Jira(ctx, page.JiraForm{Site: siteB.URL, RemoveProject: "KW"}, true); err == nil || !strings.Contains(err.Error(), "isn't saved yet") {
		t.Errorf("persisted remove on unsaved site B = %v, want site mismatch error", err)
	}
	if _, err := s.Jira(ctx, page.JiraForm{Site: siteB.URL, RemoveProject: "SITEB"}, false); err == nil || !strings.Contains(err.Error(), "auto-discovered") {
		t.Errorf("preview remove of auto-discovered project on site B = %v, want auto-discovered error", err)
	}
	if _, err := s.Jira(ctx, page.JiraForm{Site: siteB.URL, RemoveProject: "UNKNOWN"}, false); err == nil {
		t.Error("preview remove of unknown project on site B succeeded")
	}
	if said, err := s.Jira(ctx, page.JiraForm{Site: siteB.URL, Projects: "CUSTOM", RemoveProject: "CUSTOM"}, false); err != nil || !strings.Contains(said, "from the preview") {
		t.Errorf("preview remove of manual project on site B = %q, %v", said, err)
	}
	_ = s.State() // consume the updated preview
	if st := s.State(); len(st.Jira.Discovered) != 4 {
		t.Errorf("normal State() load after site B preview = %+v, want saved site's 4 projects", st.Jira.Discovered)
	}
	// Removing a saved manual project in a preview and then saving persists the removal,
	// unless the save comes from a non-preview tab (f.Preview == false) or after a reload.
	s.e.saveJiraProjects("https://acme.atlassian.net",
		[]tickets.JiraProject{{Key: "PROJ", Name: "Example Project"}, {Key: "KW", Name: "KodalityWasm"}},
		[]tickets.JiraProject{{Key: "OPS", Name: "Operations"}},
	)
	if _, err := s.Jira(ctx, page.JiraForm{Site: "https://acme.atlassian.net", RemoveProject: "OPS", Preview: true}, false); err != nil {
		t.Fatalf("preview remove of saved manual project OPS: %v", err)
	}
	_ = s.State() // Tab 1 renders the preview; Tab 2 saves without Preview or calling State().
	s.e.jiraHTTP = atlassian(gateway)
	if _, err := s.Jira(ctx, f, true); err != nil {
		t.Fatalf("save from non-preview tab after preview remove of OPS: %v", err)
	}
	if st := s.State(); len(st.Jira.Manual) != 1 || st.Jira.Manual[0].Key != "OPS" {
		t.Errorf("manual projects after non-preview tab save = %+v, want OPS kept", st.Jira.Manual)
	}
	if _, err := s.Jira(ctx, page.JiraForm{Site: "https://acme.atlassian.net", RemoveProject: "OPS", Preview: true}, false); err != nil {
		t.Fatalf("preview remove of saved manual project OPS: %v", err)
	}
	_ = s.State()
	fPreview := f
	fPreview.Preview = true
	if _, err := s.Jira(ctx, fPreview, true); err != nil {
		t.Fatalf("save from preview after preview remove of OPS: %v", err)
	}
	if st := s.State(); len(st.Jira.Manual) != 0 {
		t.Errorf("manual projects after saving preview removal = %+v, want empty", st.Jira.Manual)
	}
	// Testing an added manual project, deselecting it in the preview, and saving keeps it deselected,
	// even if another tab reloads State() in between.
	fAdd := f
	fAdd.AddProjects = "OPS"
	if _, err := s.Jira(ctx, fAdd, false); err != nil {
		t.Fatalf("test adding OPS: %v", err)
	}
	previewSt := s.State()
	if previewSt.Jira.PreviewID == "" {
		t.Fatalf("expected non-empty PreviewID on preview State()")
	}
	_ = s.State() // ordinary reload in another tab must not wipe Tab 1's preview
	fDeselect := f
	fDeselect.Preview = true
	fDeselect.PreviewID = previewSt.Jira.PreviewID
	fDeselect.Projects = "PROJ\nKW"
	fDeselect.AddProjects = ""
	if _, err := s.Jira(ctx, fDeselect, true); err != nil {
		t.Fatalf("save after deselecting OPS in preview: %v", err)
	}
	if st := s.State(); strings.Contains(st.Jira.Projects, "OPS") || len(st.Jira.Manual) != 1 || st.Jira.Manual[0].Key != "OPS" {
		t.Errorf("state after deselecting OPS in preview and saving = projects %q, manual %+v", st.Jira.Projects, st.Jira.Manual)
	}
	// An undiscovered project already in jira.projects (with no jira-projects.json cache)
	// remains available in Manual when its switch is turned off and saved.
	s.e.clearJiraProjects()
	seedErr := s.e.editConfig(func(m map[string]json.RawMessage) error {
		var cur jiraConfig
		if uerr := json.Unmarshal(m["jira"], &cur); uerr != nil {
			return uerr
		}
		cur.Projects = []string{"KW", "LEGACY"}
		b, merr := json.Marshal(cur)
		m["jira"] = b
		return merr
	}, nil)
	if seedErr != nil {
		t.Fatalf("seed LEGACY in jira.projects: %v", seedErr)
	}
	fTurnOff := f
	fTurnOff.Projects = "KW"
	fTurnOff.AddProjects = ""
	if _, err := s.Jira(ctx, fTurnOff, true); err != nil {
		t.Fatalf("save turning off LEGACY: %v", err)
	}
	if st := s.State(); strings.Contains(st.Jira.Projects, "LEGACY") || !slices.Contains(st.Jira.Manual, tickets.JiraProject{Key: "LEGACY"}) {
		t.Errorf("state after turning off configured LEGACY = projects %q, manual %+v", st.Jira.Projects, st.Jira.Manual)
	}
	// Failures to persist jira-projects.json are reported instead of confirming Saved.
	badState := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(badState, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	origState := e.stateRoot
	e.stateRoot = badState
	if _, err := s.Jira(ctx, fTurnOff, true); err == nil {
		t.Error("save succeeded when jira-projects.json path could not be written")
	}
	// When saveJiraProjects fails during a site+token switch, the previous token and site stay paired.
	siteC := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		if !ok || user != "me@acme.com" || pass != "new-site-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/rest/api/3/myself":
			_, _ = w.Write([]byte(`{"displayName":"Ada"}`))
		case "/rest/api/3/search/jql":
			_, _ = w.Write([]byte(`{"issues":[]}`))
		case "/rest/api/3/project/recent":
			_, _ = w.Write([]byte(`[{"key":"SITEC","name":"Site C"}]`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(siteC.Close)
	s.e.jiraHTTP = siteC.Client()
	if _, err := s.Jira(ctx, page.JiraForm{Site: siteC.URL, Email: "me@acme.com", Token: "new-site-token", Projects: "SITEC"}, true); err == nil {
		t.Error("site switch save succeeded when jira-projects.json path could not be written")
	}
	if savedTok, terr := os.ReadFile(token); terr != nil || strings.TrimSpace(string(savedTok)) != "good-token" {
		t.Fatalf("token file changed on failed save = %q, %v; want good-token preserved", string(savedTok), terr)
	}
	if curCfg, cerr := loadConfig(e.orchPath); cerr != nil || curCfg.Jira == nil || curCfg.Jira.BaseURL != "https://acme.atlassian.net" {
		t.Fatalf("jira config changed on failed save = %+v, %v", curCfg.Jira, cerr)
	}
	s.e.jiraHTTP = atlassian(gateway)
	if _, err := s.Jira(ctx, page.JiraForm{RemoveProject: "LEGACY"}, true); err == nil {
		t.Error("remove succeeded when jira-projects.json path could not be written")
	}
	e.stateRoot = origState
	// Selected manual-project removal restores jira-projects.json if rewriting orchestrator.json fails.
	reselectErr := s.e.editConfig(func(m map[string]json.RawMessage) error {
		var cur jiraConfig
		if uerr := json.Unmarshal(m["jira"], &cur); uerr != nil {
			return uerr
		}
		cur.Projects = []string{"KW", "LEGACY"}
		b, merr := json.Marshal(cur)
		m["jira"] = b
		return merr
	}, nil)
	if reselectErr != nil {
		t.Fatalf("reselect LEGACY: %v", reselectErr)
	}
	orchDir := filepath.Dir(e.orchPath)
	if err := os.Chmod(orchDir, 0o500); err != nil {
		t.Fatal(err)
	}
	_, remErr := s.Jira(ctx, page.JiraForm{RemoveProject: "LEGACY"}, true)
	if err := os.Chmod(orchDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if remErr == nil {
		t.Error("selected manual-project removal succeeded when orchestrator.json directory was read-only")
	}
	if st := s.State(); !slices.Contains(st.Jira.Manual, tickets.JiraProject{Key: "LEGACY"}) {
		t.Fatalf("manual project cache lost LEGACY on failed config write = %+v", st.Jira.Manual)
	}
	if _, err := s.Jira(ctx, page.JiraForm{RemoveProject: "LEGACY"}, true); err != nil {
		t.Fatalf("clean up LEGACY manual project: %v", err)
	}
	// Overlapping blank-token save rejects stale credentials when another save rotated the token or swapped site and token mid-flight.
	var swapMode atomic.Int32
	var swapMu sync.Mutex
	var swapErr error
	recordSwapErr := func(err error) {
		if err == nil {
			return
		}
		swapMu.Lock()
		if swapErr == nil {
			swapErr = err
		}
		swapMu.Unlock()
	}
	takeSwapErr := func() error {
		swapMu.Lock()
		defer swapMu.Unlock()
		err := swapErr
		swapErr = nil
		return err
	}
	raceSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rest/api/3/myself":
			switch swapMode.Swap(0) {
			case 1:
				recordSwapErr(writePrivate(token, "rotated-token\n"))
			case 2:
				if werr := writePrivate(token, "swapped-token\n"); werr != nil {
					recordSwapErr(werr)
				} else {
					recordSwapErr(s.e.editConfig(func(m map[string]json.RawMessage) error {
						var cur jiraConfig
						if uerr := json.Unmarshal(m["jira"], &cur); uerr != nil {
							return uerr
						}
						cur.BaseURL = siteC.URL
						b, merr := json.Marshal(cur)
						m["jira"] = b
						return merr
					}, nil))
				}
			}
			_, _ = w.Write([]byte(`{"accountId":"a1","displayName":"Ada"}`))
		case "/rest/api/3/search/jql":
			_, _ = w.Write([]byte(`{"issues":[]}`))
		case "/rest/api/3/project/recent":
			_, _ = w.Write([]byte(`[{"key":"KW","name":"Kodality Wasm"}]`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(raceSrv.Close)
	s.e.jiraHTTP = raceSrv.Client()
	if _, err := s.Jira(ctx, page.JiraForm{Site: raceSrv.URL, Email: "me@acme.com", Token: "good-token", Projects: "KW"}, true); err != nil {
		t.Fatalf("seed raceSrv Jira config: %v", err)
	}
	// Token-only mid-flight rotation must also be rejected even when site/email/cloud ID stay unchanged.
	swapMode.Store(1)
	if _, err := s.Jira(ctx, page.JiraForm{Site: raceSrv.URL, Email: "me@acme.com", Projects: "KW"}, true); err == nil || !strings.Contains(err.Error(), "changed while testing") {
		t.Fatalf("stale blank-token save after token-only rotation = %v; want changed while testing", err)
	}
	if serr := takeSwapErr(); serr != nil {
		t.Fatalf("mid-flight token-only rotation failed: %v", serr)
	}
	if savedTok, terr := os.ReadFile(token); terr != nil || strings.TrimSpace(string(savedTok)) != "rotated-token" {
		t.Fatalf("token after token-only rotation = %q, %v; want rotated-token", string(savedTok), terr)
	}
	if curCfg, cerr := loadConfig(e.orchPath); cerr != nil || curCfg.Jira == nil || curCfg.Jira.BaseURL != raceSrv.URL {
		t.Fatalf("config after token-only rotation = %+v, %v; want %s", curCfg.Jira, cerr, raceSrv.URL)
	}
	swapMode.Store(2)
	if _, err := s.Jira(ctx, page.JiraForm{Site: raceSrv.URL, Email: "me@acme.com", Projects: "KW"}, true); err == nil || !strings.Contains(err.Error(), "changed while testing") {
		t.Fatalf("stale blank-token save = %v; want changed while testing", err)
	}
	if serr := takeSwapErr(); serr != nil {
		t.Fatalf("mid-flight site+token swap failed: %v", serr)
	}
	if savedTok, terr := os.ReadFile(token); terr != nil || strings.TrimSpace(string(savedTok)) != "swapped-token" {
		t.Fatalf("token after site+token swap = %q, %v; want swapped-token", string(savedTok), terr)
	}
	if curCfg, cerr := loadConfig(e.orchPath); cerr != nil || curCfg.Jira == nil || curCfg.Jira.BaseURL != siteC.URL {
		t.Fatalf("stale blank-token save overwrote concurrent site = %+v, %v", curCfg.Jira, cerr)
	}
	s.e.jiraHTTP = atlassian(gateway)
	if _, err := s.Jira(ctx, page.JiraForm{Site: "https://acme.atlassian.net", Email: "me@acme.com", Token: "good-token", CloudID: f.CloudID, Projects: "KW"}, true); err != nil {
		t.Fatalf("restore acme Jira config: %v", err)
	}
	// Saving Jira project selections while Jira is turned off preserves jira.off.
	if _, err := s.JiraOn(false); err != nil {
		t.Fatalf("turn Jira off: %v", err)
	}
	if _, err := s.Jira(ctx, page.JiraForm{Site: "https://acme.atlassian.net", Email: "me@acme.com", CloudID: f.CloudID, Projects: "PROJ\nKW"}, true); err != nil {
		t.Fatalf("save Jira projects while off: %v", err)
	}
	if st := s.State(); !st.Jira.Off || st.Jira.Projects != "PROJ\nKW" {
		t.Fatalf("Jira state after saving projects while off = %+v; want Off=true and Projects=PROJ\\nKW", st.Jira)
	}
	if _, err := s.JiraOn(true); err != nil {
		t.Fatalf("turn Jira back on: %v", err)
	}
	// Request-bound PreviewIDs stay isolated across concurrent previews, and State() when Jira is unsaved keeps active previews.
	idB := s.e.previewJiraProjects("p_req_b", siteB.URL, []tickets.JiraProject{{Key: "SITEB", Name: "Site B"}}, []tickets.JiraProject{{Key: "MANB", Name: "Manual B"}})
	idC := s.e.previewJiraProjects("p_req_c", siteC.URL, []tickets.JiraProject{{Key: "SITEC", Name: "Site C"}}, nil)
	if discB, manB, ok := s.JiraPreview(idB, siteB.URL); !ok || len(discB) != 1 || discB[0].Key != "SITEB" || len(manB) != 1 || manB[0].Key != "MANB" {
		t.Fatalf("JiraPreview(idB) = %+v, %+v, %v", discB, manB, ok)
	}
	if discC, _, ok := s.JiraPreview(idC, siteC.URL); !ok || len(discC) != 1 || discC[0].Key != "SITEC" {
		t.Fatalf("JiraPreview(idC) = %+v, %v", discC, ok)
	}
	// A broken config does not delete the saved project cache.
	savedOrch, _ := os.ReadFile(e.orchPath)
	if err := os.WriteFile(e.orchPath, []byte(`{broken`), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = s.State()
	if err := os.WriteFile(e.orchPath, savedOrch, 0o600); err != nil {
		t.Fatal(err)
	}
	if st := s.State(); len(st.Jira.Discovered) != 4 {
		t.Errorf("discovered projects after fixing broken config = %+v, want 4", st.Jira.Discovered)
	}
	// Removing the Jira config clears cached projects from the removed site while keeping active unsaved previews.
	if err := os.WriteFile(e.orchPath, before, 0o600); err != nil {
		t.Fatal(err)
	}
	if st := s.State(); len(st.Jira.Discovered) != 0 {
		t.Errorf("discovered projects after Jira config removed = %+v, want empty", st.Jira.Discovered)
	}
	if _, _, ok := s.JiraPreview(idB, siteB.URL); !ok {
		t.Error("State() with no saved Jira config wiped active unsaved preview")
	}
}

func TestTheSavedJiraTokenGoesToItsOwnSiteAlone(t *testing.T) {
	e, s := setupEnv(t, "")
	srv := jiraServer(t)
	s.e.jiraHTTP = srv.Client()
	ctx := context.Background()
	if _, err := s.Jira(ctx, page.JiraForm{Site: srv.URL, Email: "me@acme.com", Token: "good-token", Projects: "KW"}, true); err != nil {
		t.Fatal(err)
	}
	// Another site, or another email, with the token left blank, gets
	// nothing: not the saved token, nor a request.
	var mu sync.Mutex
	asked := 0
	other := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		asked++
		mu.Unlock()
		json.NewEncoder(w).Encode(map[string]string{"accountId": "m", "displayName": "Mallory"})
	}))
	t.Cleanup(other.Close)
	s.e.jiraHTTP = other.Client()
	for _, f := range []page.JiraForm{
		{Site: other.URL, Email: "me@acme.com", Projects: "KW"},
		{Site: srv.URL, Email: "mallory@evil.example", Projects: "KW"},
	} {
		if _, err := s.Jira(ctx, f, false); err == nil || !strings.Contains(err.Error(), "enter the API token") {
			t.Errorf("Jira at %s for %s with the token blank = %v", f.Site, f.Email, err)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if asked != 0 {
		t.Fatalf("another site was asked %d times with the saved token", asked)
	}
	// The site is kept as https and its host alone, however typed.
	s.e.jiraHTTP = srv.Client()
	if _, err := s.Jira(ctx, page.JiraForm{Site: strings.Replace(srv.URL, "https", "HTTPS", 1) + "/", Email: "me@acme.com", Projects: "KW"}, true); err != nil {
		t.Fatalf("a site typed in capitals: %v", err)
	}
	if jira := readConfig(t, e)["jira"].(map[string]any); jira["base_url"] != srv.URL {
		t.Errorf("the site was kept as %q", jira["base_url"])
	}
}

func TestNothingPairsOneSavesSiteWithTheNextOnesToken(t *testing.T) {
	e, s := setupEnv(t, "")
	// Two sites, each noting the tokens it is sent.
	var mu sync.Mutex
	sent := map[string][]string{}
	site := func() *httptest.Server {
		var srv *httptest.Server
		srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, token, _ := r.BasicAuth()
			mu.Lock()
			sent[srv.URL] = append(sent[srv.URL], token)
			mu.Unlock()
			json.NewEncoder(w).Encode(map[string]string{"accountId": "a1", "displayName": "Ada"})
		}))
		t.Cleanup(srv.Close)
		return srv
	}
	first, next := site(), site()
	s.e.jiraHTTP = first.Client() // trusts both: httptest serves one certificate
	ctx := context.Background()
	if _, err := s.Jira(ctx, page.JiraForm{Site: first.URL, Email: "me@acme.com", Token: "old-token", Projects: "KW"}, true); err != nil {
		t.Fatal(err)
	}
	build := sources(e.orchPath, config{}, app.Registry{}, nil, func(_ context.Context, _ []githubRepo) func(string) (repoconfig.Config, error) {
		return func(string) (repoconfig.Config, error) { return repoconfig.Config{}, nil }
	})
	// A save of the next site, caught between writing its token and
	// switching the config: whatever reads the two meanwhile waits for it.
	var wg sync.WaitGroup
	var srcs []tickets.Source
	err := e.editConfig(func(m map[string]json.RawMessage) error {
		b, err := json.Marshal(jiraConfig{BaseURL: next.URL, Email: "me@acme.com", TokenFile: defaultJiraToken, Projects: []string{"KW"}})
		m["jira"] = b
		return err
	}, func() error {
		if err := writePrivate(app.ExpandHome(defaultJiraToken), "new-token\n"); err != nil {
			return err
		}
		arrived := make(chan struct{}, 3)
		hook := func() {
			select {
			case arrived <- struct{}{}:
			default:
			}
		}
		edits.onLock.Store(&hook)
		defer edits.onLock.Store(nil)
		done := make(chan string, 3)
		wg.Add(3)
		go func() {
			defer wg.Done()
			_, _ = s.Jira(ctx, page.JiraForm{Site: first.URL, Email: "me@acme.com", Projects: "KW"}, false)
			done <- "Jira"
		}()
		go func() {
			defer wg.Done()
			e.jiraCheck(ctx)
			done <- "jiraCheck"
		}()
		go func() {
			defer wg.Done()
			srcs, _ = build(ctx)
			done <- "sources"
		}()
		for range 3 {
			select {
			case <-arrived:
			case who := <-done:
				return fmt.Errorf("%s bypassed edits lock before config write", who)
			}
		}
		select {
		case who := <-done:
			return fmt.Errorf("%s bypassed edits lock before config write", who)
		default:
		}
		return nil
	})
	wg.Wait()
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if slices.Contains(sent[first.URL], "new-token") {
		t.Fatalf("the first site was sent the next one's token: %q", sent[first.URL])
	}
	if j, ok := srcs[0].(*tickets.Jira); !ok || j.BaseURL != next.URL || j.Auth != "Basic "+base64.StdEncoding.EncodeToString([]byte("me@acme.com:new-token")) {
		t.Fatalf("the sources read meanwhile = %#v", srcs)
	}
}

func TestATokenIsWrittenOnlyWithAConfigServeTakes(t *testing.T) {
	gh := fakeRepos(t, map[string][]string{"jkjamies/Demo": {"go.mod"}}, nil)
	e, s := setupEnv(t, gh.URL)
	saveLogin(t, e, "jkjamies")
	srv := jiraServer(t)
	s.e.jiraHTTP = srv.Client()
	// A config that was already one serve wouldn't take.
	if err := os.WriteFile(e.orchPath, []byte(`{"webhooks": {"listen": "8080"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := s.Jira(context.Background(), page.JiraForm{Site: srv.URL, Email: "me@acme.com", Token: "good-token", Projects: "KW"}, true)
	if err == nil || !strings.Contains(err.Error(), "nothing was saved") || strings.Contains(err.Error(), ".tmp-") {
		t.Fatalf("a save onto a broken config = %v", err)
	}
	if _, err := os.Stat(filepath.Join(os.Getenv("HOME"), ".agy-sdlc", "secrets", "jira-token")); !os.IsNotExist(err) {
		t.Fatalf("the token was written though the config wasn't: %v", err)
	}
}

// fakeAtlassian plays a Jira site that names its cloud ID, and the gateway
// that serves it under that ID, for one token, through atlassian: each
// request is noted as the host it was bound for, its path, and whether it
// carried a credential.
type fakeAtlassian struct {
	mu      sync.Mutex
	site    string // the host the site answers on
	cloudID string // what the site names as its own; "" for no answer
	asked   []string
}

func (f *fakeAtlassian) start(t *testing.T) *httptest.Server {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := r.Header.Get(boundFor)
		_, token, auth := r.BasicAuth()
		f.mu.Lock()
		f.asked = append(f.asked, fmt.Sprintf("%s%s auth=%v", host, r.URL.Path, auth))
		cloudID := f.cloudID
		f.mu.Unlock()
		switch {
		case host == f.site && r.URL.Path == "/_edge/tenant_info" && cloudID != "":
			json.NewEncoder(w).Encode(map[string]string{"cloudId": cloudID})
		case host == "api.atlassian.com" && strings.HasSuffix(r.URL.Path, "/rest/api/3/myself") && token == "good-token":
			json.NewEncoder(w).Encode(map[string]string{"accountId": "a1", "displayName": "Ada"})
		case host == "api.atlassian.com" && strings.HasSuffix(r.URL.Path, "/rest/api/3/search/jql") && token == "good-token":
			json.NewEncoder(w).Encode(map[string]any{
				"isLast": true,
				"issues": []map[string]any{
					{"fields": map[string]any{"project": map[string]string{"key": "PROJ", "name": "Example Project"}}},
					{"fields": map[string]any{"project": map[string]string{"key": "KW", "name": "KodalityWasm"}}},
				},
			})
		case host == "api.atlassian.com" && strings.HasSuffix(r.URL.Path, "/rest/api/3/project/recent") && token == "good-token":
			w.Write([]byte(`[]`))
		default:
			http.Error(w, `{"errorMessages":["no"]}`, http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func (f *fakeAtlassian) requests() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.asked)
}

func (f *fakeAtlassian) setCloudID(id string) {
	f.mu.Lock()
	f.cloudID = id
	f.mu.Unlock()
}

func TestTheCloudIDIsTheSitesOwnAndBindsTheSavedToken(t *testing.T) {
	const id, other = "0123abcd-0123-4567-89ab-0123456789ab", "fedcba98-7654-4321-8765-0123456789ab"
	e, s := setupEnv(t, "")
	f := &fakeAtlassian{site: "acme.atlassian.net", cloudID: id}
	s.e.jiraHTTP = atlassian(f.start(t))
	ctx := context.Background()
	form := page.JiraForm{Site: "https://acme.atlassian.net", Email: "me@acme.com", Token: "good-token", Projects: "KW", CloudID: id}
	if _, err := s.Jira(ctx, form, true); err != nil {
		t.Fatal(err)
	}
	// The site was asked for its cloud ID with no credential, and then the
	// gateway, under that ID, with the token.
	want := []string{
		"acme.atlassian.net/_edge/tenant_info auth=false",
		"api.atlassian.com/ex/jira/" + id + "/rest/api/3/myself auth=true",
		"api.atlassian.com/ex/jira/" + id + "/rest/api/3/search/jql auth=true",
		"api.atlassian.com/ex/jira/" + id + "/rest/api/3/project/recent auth=true",
	}
	if got := f.requests(); !slices.Equal(got, want) {
		t.Fatalf("asked %q, want %q", got, want)
	}
	// The saved token is bound to the cloud ID too: another one, or none,
	// with the token left blank, sends nothing anywhere.
	for _, cloud := range []string{other, ""} {
		blank := form
		blank.Token, blank.CloudID = "", cloud
		if _, err := s.Jira(ctx, blank, false); err == nil || !strings.Contains(err.Error(), "enter the API token") {
			t.Errorf("a blank token with cloud ID %q = %v", cloud, err)
		}
	}
	// A cloud ID that isn't one is refused before anything is asked.
	bad := form
	bad.CloudID = "../../x"
	for _, save := range []bool{false, true} {
		if _, err := s.Jira(ctx, bad, save); err == nil || !strings.Contains(err.Error(), "cloud ID") {
			t.Errorf("a bad cloud ID, save %v = %v", save, err)
		}
	}
	if got := f.requests(); len(got) != len(want) {
		t.Fatalf("asked %q; a blank token or a bad cloud ID asked something", got)
	}
	// So is another site's cloud ID: the site says whose it is before the
	// token goes anywhere.
	wrong := form
	wrong.CloudID = other
	if _, err := s.Jira(ctx, wrong, true); err == nil || !strings.Contains(err.Error(), "another site's") {
		t.Errorf("another site's cloud ID = %v", err)
	}
	if got := f.requests(); len(got) != len(want)+1 || got[len(want)] != "acme.atlassian.net/_edge/tenant_info auth=false" {
		t.Fatalf("asked %q; nothing but the site's own question since the save", got)
	}
	if jira := readConfig(t, e)["jira"].(map[string]any); jira["cloud_id"] != id {
		t.Errorf("jira = %v", jira)
	}
	// A site that can't say is trusted as the passes trust it, and the
	// answer says so.
	f.setCloudID("")
	if said, err := s.Jira(ctx, form, false); err != nil || !strings.Contains(said, "couldn't say the cloud ID is its own") {
		t.Errorf("a site that can't say = %q, %v", said, err)
	}
	// A refused token says what to check.
	refused := form
	refused.Token = "bad-token"
	if _, err := s.Jira(ctx, refused, false); err == nil || !strings.Contains(err.Error(), "scopes") {
		t.Errorf("a refused token = %v", err)
	}
}

func TestDoctorAsksJiraAsThePassesDo(t *testing.T) {
	const id, other = "0123abcd-0123-4567-89ab-0123456789ab", "fedcba98-7654-4321-8765-0123456789ab"
	e, _ := setupEnv(t, "")
	token := filepath.Join(t.TempDir(), "jira-token")
	if err := os.WriteFile(token, []byte("good-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	write := func(cloud string) {
		b, _ := json.Marshal(map[string]any{"jira": jiraConfig{BaseURL: "https://acme.atlassian.net", Email: "me@acme.com", TokenFile: token,
			Projects: []string{"KW"}, CloudID: cloud}})
		if err := os.WriteFile(e.orchPath, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	f := &fakeAtlassian{site: "acme.atlassian.net", cloudID: id}
	e.jiraHTTP = atlassian(f.start(t))
	write(id)
	ctx := context.Background()
	if r := e.jiraCheck(ctx); r.Status != doctor.OK || r.Detail != "https://acme.atlassian.net, as Ada" {
		t.Fatalf("jiraCheck() = %+v", r)
	}
	if got := f.requests(); len(got) != 2 || got[1] != "api.atlassian.com/ex/jira/"+id+"/rest/api/3/myself auth=true" {
		t.Fatalf("asked %q", got)
	}
	// Another site's cloud ID fails before the token goes anywhere.
	write(other)
	if r := e.jiraCheck(ctx); r.Status != doctor.Fail || !strings.Contains(r.Detail, "another site's") {
		t.Fatalf("jiraCheck() with another site's cloud ID = %+v", r)
	}
	if got := f.requests(); len(got) != 3 {
		t.Fatalf("asked %q; the token went somewhere", got)
	}
	// A site that can't say warns.
	write(id)
	f.setCloudID("")
	if r := e.jiraCheck(ctx); r.Status != doctor.Warn {
		t.Fatalf("jiraCheck() where the site can't say = %+v", r)
	}
	// Without a cloud ID a refusal says a token with scopes needs one.
	write("")
	if r := e.jiraCheck(ctx); r.Status != doctor.Fail || !strings.Contains(r.Fix, "cloud ID") {
		t.Fatalf("jiraCheck() without a cloud ID = %+v", r)
	}
}

func TestSourceLoaderCachesJiraOwnerID(t *testing.T) {
	t.Parallel()
	var myselfCalls int
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rest/api/3/myself":
			myselfCalls++
			w.Write([]byte(`{"accountId":"acc-cached"}`))
		case "/rest/api/3/search/jql":
			w.Write([]byte(`{"issues":[],"isLast":true}`))
		}
	}))
	defer srv.Close()

	l := &sourceLoader{jiraHTTP: srv.Client()}
	snap := sourceSnapshot{
		cfg:   config{Label: "AGY", Jira: &jiraConfig{BaseURL: srv.URL, Email: "me@example.com", Projects: []string{"KW"}}},
		token: "tok-1",
	}
	for i := range 2 {
		src, err := l.jiraSource(snap)
		if err != nil {
			t.Fatalf("pass %d jiraSource: %v", i, err)
		}
		if _, err := src.Find(context.Background()); err != nil {
			t.Fatalf("pass %d Find: %v", i, err)
		}
	}
	if myselfCalls != 1 {
		t.Fatalf("unchanged reloads called /myself %d times, want 1", myselfCalls)
	}
	// Changing token invalidates the cache key and re-fetches /myself.
	snap.token = "tok-2"
	src, err := l.jiraSource(snap)
	if err != nil {
		t.Fatalf("changed token jiraSource: %v", err)
	}
	if _, err := src.Find(context.Background()); err != nil {
		t.Fatalf("changed token Find: %v", err)
	}
	if myselfCalls != 2 {
		t.Fatalf("changed token called /myself %d times, want 2", myselfCalls)
	}
}
