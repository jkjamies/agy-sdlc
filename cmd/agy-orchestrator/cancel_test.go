package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/orchestrator"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/page"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/tickets"
	"github.com/jkjamies/agy-sdlc/internal/platform/app"
	"github.com/jkjamies/agy-sdlc/internal/platform/queue"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

func TestPauseRecordWithTheOrchestratorStoppedPausesAWaitingTask(t *testing.T) {
	root := t.TempDir()
	own, queueDir := filepath.Join(root, "own"), filepath.Join(root, "queue")
	flags := []string{"--state", own, "--outputs", filepath.Join(root, "out"), "--queue", queueDir}
	tk := task.Task{ID: "KW-12", Kind: task.KindNew}
	if err := (store.Dir{Root: filepath.Join(own, "table")}).Put(store.Record{ID: "KW-12", State: store.Queued, Task: tk, Ticket: tickets.Ticket{Key: "KW-12"}}); err != nil {
		t.Fatal(err)
	}
	q := queue.Dir{Root: queueDir}
	if err := q.Push(tk); err != nil {
		t.Fatal(err)
	}
	out, code, err := printed(t, pauseCmd, append([]string{"KW-12"}, flags...)...)
	if code != 0 || err != nil || !strings.Contains(out, "KW-12's task was paused before it ran") {
		t.Fatalf("pause ID = %d, %v, printing %q", code, err, out)
	}
	// The queue's report waits for the orchestrator to start and take it.
	if results, _, _ := q.Results(); len(results) != 1 || results[0].Outcome != task.Cancelled {
		t.Fatalf("Results() = %+v", results)
	}
	for _, args := range [][]string{{"KW-12", "KW-13"}, {"KW-99"}} {
		if code, err := pauseCmd(append(args, flags...)); code == 0 || err == nil {
			t.Errorf("pause %q = %d, %v; want a refusal", args, code, err)
		}
	}
	for _, args := range [][]string{{}, {"KW-12", "KW-13"}, {"KW-99"}} {
		if code, err := cancelCmd(append(args, flags...)); code == 0 || err == nil {
			t.Errorf("cancel %q = %d, %v; want a refusal", args, code, err)
		}
	}
}

func TestThePagesPauseRecordRunsBetweenPasses(t *testing.T) {
	_, o, q, table := pageEnv(t)
	o.Queue = q // as serve's is
	tk := task.Task{ID: "KW-3", Kind: task.KindNew}
	if err := table.Put(store.Record{ID: "KW-3", State: store.Queued, Task: tk, Ticket: tickets.Ticket{Key: "KW-3"}}); err != nil {
		t.Fatal(err)
	}
	if err := q.Push(tk); err != nil {
		t.Fatal(err)
	}
	between := make(chan func() bool, 1)
	do := act(o, q, between, nil, actionWait)
	answered := make(chan string, 1)
	go func() {
		said, err := do(context.Background(), page.Action{Kind: page.ActionPauseRecord, ID: "KW-3"})
		if err != nil {
			said = err.Error()
		}
		answered <- said
	}()
	(<-between)()
	if said := <-answered; !strings.Contains(said, "KW-3's task was paused before it ran") {
		t.Fatalf("the page's pause-record said %q", said)
	}
}

func TestAdoptAndDropWithTheOrchestratorStoppedAndOnThePage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/graphql":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{
					"repository": map[string]any{
						"pullRequest": map[string]any{
							"number": 12, "title": "Fix it", "body": "Body", "url": "https://github.com/jkjamies/Other/pull/12",
							"state": "OPEN", "headRefName": "feat/hand", "baseRefName": "main", "headRefOid": "1111111111111111111111111111111111111111",
							"author": map[string]any{"__typename": "User", "login": "jkjamies"},
						},
					},
				},
			})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/labels"):
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`[]`))
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/comments"):
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	e, _ := setupEnv(t, srv.URL)
	saveLogin(t, e, "jkjamies")
	flags := append(cliFlags(e), "--state", e.stateRoot, "--outputs", e.outputs, "--queue", e.queueDir)

	id := orchestrator.RecordID(tickets.Ticket{Key: "jkjamies/Other#12"})
	out, code, err := printed(t, adoptCmd, append([]string{"jkjamies/Other#12"}, flags...)...)
	if code != 0 || err != nil || !strings.Contains(out, "Adopted jkjamies/Other#12 as "+id) {
		t.Fatalf("adopt = %d, %v, printing %q", code, err, out)
	}
	out, code, err = printed(t, dropCmd, append([]string{id}, flags...)...)
	if code != 0 || err != nil || !strings.Contains(out, "Dropped "+id) {
		t.Fatalf("drop = %d, %v, printing %q", code, err, out)
	}
	for _, c := range []struct {
		cmd  func([]string) (int, error)
		args []string
	}{
		{adoptCmd, nil},
		{adoptCmd, []string{"a", "b"}},
		{dropCmd, nil},
		{dropCmd, []string{"a", "b"}},
		{dropCmd, []string{"KW-99"}},
	} {
		if code, err := c.cmd(append(c.args, flags...)); code == 0 || err == nil {
			t.Errorf("%q = %d, %v; want a refusal", c.args, code, err)
		}
	}

	// On the page, adopt and drop run between passes too.
	dirs, err := e.dirs()
	if err != nil {
		t.Fatal(err)
	}
	reg, err := e.registry()
	if err != nil {
		t.Fatal(err)
	}
	repos := e.loadRepo
	table := store.Dir{Root: filepath.Join(dirs.Own, "table")}
	q := queue.Dir{Root: e.queueDir}
	_, o, _, _ := pageEnv(t)
	o.Table, o.Queue, o.Repos, o.RepoList, o.GitHub = table, q, repos, e.repoConfigs, githubFlows{reg: reg, loadReg: e.registry, loginOf: e.applySingleLoginOverride, repos: repos, dirs: dirs}
	between := make(chan func() bool, 2)
	do := act(o, q, between, nil, actionWait)
	go func() {
		for f := range between {
			f()
		}
	}()
	t.Cleanup(func() { close(between) })
	if said, err := do(context.Background(), page.Action{Kind: "adopt", ID: id}); err != nil || !strings.Contains(said, "Re-adopted") {
		t.Fatalf("the page's adopt = %q, %v", said, err)
	}
	if said, err := do(context.Background(), page.Action{Kind: "drop", ID: id}); err != nil || !strings.Contains(said, "Dropped") {
		t.Fatalf("the page's drop = %q, %v", said, err)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestCancelPrePRWithTheOrchestratorStoppedAndOnThePage(t *testing.T) {
	var (
		ghMu            sync.Mutex
		deletedGHLabels []string
	)
	ghSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/issues/5"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"number":5,"state":"open","labels":[{"name":"agy"},{"name":"bug"}],"assignees":[{"login":"jkjamies"}]}`))
		case r.Method == http.MethodDelete && strings.Contains(r.URL.Path, "/issues/5/labels/"):
			ghMu.Lock()
			deletedGHLabels = append(deletedGHLabels, r.URL.Path)
			ghMu.Unlock()
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	defer ghSrv.Close()

	var (
		jiraMu   sync.Mutex
		jiraReqs []string
	)
	jiraSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		jiraMu.Lock()
		jiraReqs = append(jiraReqs, r.Method+" "+r.URL.Path)
		jiraMu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/rest/api/3/issue/KW-12":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"key":"KW-12","fields":{"labels":["AGY","keep"]}}`))
		case r.Method == http.MethodPut && r.URL.Path == "/rest/api/3/issue/KW-12":
			var body struct {
				Fields map[string]any `json:"fields"`
				Update struct {
					Labels []map[string]string `json:"labels"`
				} `json:"update"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			if len(body.Fields) != 0 || len(body.Update.Labels) != 1 || len(body.Update.Labels[0]) != 1 || body.Update.Labels[0]["remove"] != "AGY" {
				http.Error(w, "unexpected label update", http.StatusBadRequest)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer jiraSrv.Close()

	jiraTarget, _ := url.Parse(jiraSrv.URL)
	prevJira := testJiraHTTP
	testJiraHTTP = &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			clone := r.Clone(r.Context())
			u := *r.URL
			u.Scheme = jiraTarget.Scheme
			u.Host = jiraTarget.Host
			clone.URL = &u
			return http.DefaultTransport.RoundTrip(clone)
		}),
	}
	t.Cleanup(func() { testJiraHTTP = prevJira })

	e, _ := setupEnv(t, ghSrv.URL)
	saveLogin(t, e, "jkjamies")
	tokPath := filepath.Join(t.TempDir(), "jira-token")
	if err := os.WriteFile(tokPath, []byte("tok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadConfig(e.orchPath)
	if err != nil {
		t.Fatal(err)
	}
	cfg.GitHub[0].CloneURL = "https://github.com/jkjamies/" + cfg.GitHub[0].Repo + ".git"
	cfg.Jira = &jiraConfig{BaseURL: "https://x.atlassian.net", Email: "me@x.com", TokenFile: tokPath, Projects: []string{"KW"}}
	rawCfg, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(e.orchPath, rawCfg, 0o600); err != nil {
		t.Fatal(err)
	}
	flags := append(cliFlags(e), "--state", e.stateRoot, "--outputs", e.outputs, "--queue", e.queueDir)

	dirs, err := e.dirs()
	if err != nil {
		t.Fatal(err)
	}
	table := store.Dir{Root: filepath.Join(dirs.Own, "table")}
	q := queue.Dir{Root: e.queueDir}

	// Pre-PR Jira record in Approval is refused by dropCmd and cancelled offline via cancelCmd (clearing local outputs).
	jiraRec := store.Record{
		ID: "KW-12", State: store.Approval, Source: "jira",
		Ticket: tickets.Ticket{Source: "jira", Key: "KW-12", Repo: cfg.GitHub[0].Repo},
	}
	if err := table.Put(jiraRec); err != nil {
		t.Fatal(err)
	}
	outFile := filepath.Join(dirs.Outputs.State, "kw-12", "out", "change.patch")
	if err := os.MkdirAll(filepath.Dir(outFile), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(outFile, []byte("diff"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, err := dropCmd(append([]string{"KW-12"}, flags...)); code == 0 || err == nil || !strings.Contains(err.Error(), "use cancel") {
		t.Fatalf("offline dropCmd(pre-PR KW-12) = %d, %v; want refusal pointing to cancel", code, err)
	}
	out, code, err := printed(t, cancelCmd, append([]string{"KW-12"}, flags...)...)
	if code != 0 || err != nil || !strings.Contains(out, "Cancelled KW-12") {
		t.Fatalf("offline cancelCmd(KW-12) = %d, %v, %q", code, err, out)
	}
	gotJira, _, err := table.Get("KW-12")
	if err != nil || gotJira.State != store.Closed || gotJira.Reason != "cancelled by the owner" {
		t.Fatalf("KW-12 after cancelCmd = %+v, %v", gotJira, err)
	}
	if _, err := os.Stat(outFile); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("outFile %s still exists after offline cancelCmd: err=%v", outFile, err)
	}
	jiraMu.Lock()
	gotJiraReqs := slices.Clone(jiraReqs)
	jiraMu.Unlock()
	if len(gotJiraReqs) != 2 || gotJiraReqs[0] != "GET /rest/api/3/issue/KW-12" || gotJiraReqs[1] != "PUT /rest/api/3/issue/KW-12" {
		t.Fatalf("jira requests = %v", gotJiraReqs)
	}

	// Open PR record is refused by cancelCmd (pointing to drop).
	prRec := store.Record{
		ID: "KW-PR", State: store.Published, Source: "jira", PR: 19,
		Ticket: tickets.Ticket{Source: "jira", Key: "KW-PR", Repo: cfg.GitHub[0].Repo},
	}
	if err := table.Put(prRec); err != nil {
		t.Fatal(err)
	}
	if code, err := cancelCmd(append([]string{"KW-PR"}, flags...)); code == 0 || err == nil || !strings.Contains(err.Error(), "use drop") {
		t.Fatalf("offline cancelCmd(open PR KW-PR) = %d, %v; want refusal pointing to drop", code, err)
	}

	// Pre-PR GitHub Issue record in Queued cancelled via page act between passes.
	rc, err := e.loadRepo(cfg.GitHub[0].Repo)
	if err != nil {
		t.Fatal(err)
	}
	owner, ghRepo, err := app.GitHubRepo(rc.CloneURL)
	if err != nil {
		t.Fatal(err)
	}
	ghKey := fmt.Sprintf("%s/%s#5", owner, ghRepo)
	ghID := orchestrator.RecordID(tickets.Ticket{Key: ghKey})
	ghTask := task.Task{ID: ghID, Kind: task.KindNew, Repo: cfg.GitHub[0].Repo}
	if err := q.Push(ghTask); err != nil {
		t.Fatal(err)
	}
	ghRec := store.Record{
		ID: ghID, State: store.Queued, Source: "github:" + cfg.GitHub[0].Repo,
		Ticket: tickets.Ticket{Source: "github", Key: ghKey, Repo: cfg.GitHub[0].Repo},
		Task:   ghTask,
	}
	if err := table.Put(ghRec); err != nil {
		t.Fatal(err)
	}
	reg, err := e.registry()
	if err != nil {
		t.Fatal(err)
	}
	_, o, _, _ := pageEnv(t)
	o.Table, o.Queue, o.Repos, o.RepoList = table, q, e.loadRepo, e.repoConfigs
	o.GitHub = githubFlows{reg: reg, loadReg: e.registry, loginOf: e.applySingleLoginOverride, repos: e.loadRepo, dirs: dirs}
	o.Sources = sourcesWithHTTP(e.orchPath, cfg, reg, e.registry, e.applySingleLoginOverride, e.passRepoResolver, testJiraHTTP)
	o.Label = cfg.Label
	between := make(chan func() bool, 2)
	do := act(o, q, between, nil, time.Minute)
	cbDone := make(chan struct{}, 1)
	loopDone := make(chan struct{})
	go func() {
		defer close(loopDone)
		for f := range between {
			f()
			cbDone <- struct{}{}
		}
	}()
	t.Cleanup(func() {
		close(between)
		<-loopDone
	})
	actCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	said, err := do(actCtx, page.Action{Kind: page.ActionCancel, ID: ghID})
	if err != nil {
		t.Fatalf("page cancel(ghID) = %q, %v", said, err)
	}
	select {
	case <-cbDone:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for between callback to complete")
	}
	if !strings.Contains(said, "Cancelled "+ghID) {
		t.Fatalf("page cancel(ghID) = %q, want Cancelled %s", said, ghID)
	}
	gotGH, _, err := table.Get(ghID)
	ghMu.Lock()
	gotDeletedGH := slices.Clone(deletedGHLabels)
	ghMu.Unlock()
	wantGHPath := fmt.Sprintf("/repos/%s/%s/issues/5/labels/agy", owner, ghRepo)
	if err != nil || gotGH.State != store.Closed || len(gotDeletedGH) != 1 || gotDeletedGH[0] != wantGHPath {
		t.Fatalf("gh record = %+v, deletedGHLabels = %v, want [%s], err = %v", gotGH, gotDeletedGH, wantGHPath, err)
	}
	if pending, err := q.Pending(ghID); err != nil || pending {
		t.Fatalf("q.Pending(%s) = %v, %v; want false, nil after pre-PR cancel", ghID, pending, err)
	}
}
