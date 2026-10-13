package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/githubapp"
	"github.com/jkjamies/agy-sdlc/internal/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/resolve"
	"github.com/jkjamies/agy-sdlc/internal/task"
)

const sha = "0123456789abcdef0123456789abcdef01234567"

func decision() (resolve.PR, resolve.Decision) {
	pr := resolve.PR{Number: 7, URL: "https://github.com/o/r/pull/7", Title: "KW-1: Greet", Body: "body",
		HeadRef: "agy/KW-1", HeadSHA: sha, BaseRef: "main"}
	th := resolve.Thread{ID: "PRRT_x", Path: "a.ts", Line: 3,
		Comments: []resolve.Comment{{DatabaseID: 41, Author: "jkjamies", Body: "rename"}}}
	th.Pending = []resolve.Comment{th.Comments[0], {DatabaseID: 43, Author: "jkjamies", Body: "still wrong"}}
	return pr, resolve.Decision{Act: true, Round: 2, Threads: []resolve.Thread{th}}
}

func TestResolveTask(t *testing.T) {
	pr, d := decision()
	tk := resolveTask(repoconfig.Config{Name: "kodalitywasm"}, pr, d)
	if err := tk.Validate(); err != nil {
		t.Fatalf("resolveTask made an invalid task: %v", err)
	}
	if tk.ID != "kodalitywasm-pr7-r2" || tk.Ticket.Key != "KW-1" || tk.PR.HeadSHA != sha || tk.PR.Round != 2 {
		t.Fatalf("task = %+v", tk)
	}
	th := tk.PR.Threads[0]
	if th.ID != "T1" || th.CommentID != 41 || len(th.Asks) != 2 || th.Asks[1].Body != "still wrong" {
		t.Fatalf("thread = %+v", th)
	}
	if time.Duration(tk.Budget.AgentTimeout) != 20*time.Minute {
		t.Fatalf("agent timeout = %v", time.Duration(tk.Budget.AgentTimeout))
	}
}

func writeResult(t *testing.T, out string, res task.Result) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(out, "logs"), 0o700); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(res)
	if err := os.WriteFile(filepath.Join(out, "result.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(out, "change.patch"), []byte("diff"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestReadVerifiedRefusesUnverifiedResults(t *testing.T) {
	pr, d := decision()
	tk := resolveTask(repoconfig.Config{Name: "kw"}, pr, d)
	ready := task.Result{TaskID: tk.ID, Outcome: task.ReadyForPR, Patch: "change.patch", BaseSHA: sha}
	out := t.TempDir()
	writeResult(t, out, ready)
	if _, patch, err := readVerified(out, tk); err != nil || string(patch) != "diff" {
		t.Fatalf("readVerified() = %q, %v", patch, err)
	}
	for name, res := range map[string]task.Result{
		"needs a person":  {TaskID: tk.ID, Outcome: task.NeedsHuman, Patch: "change.patch", BaseSHA: sha},
		"another task":    {TaskID: "other", Outcome: task.ReadyForPR, Patch: "change.patch", BaseSHA: sha},
		"no patch":        {TaskID: tk.ID, Outcome: task.ReadyForPR, BaseSHA: sha},
		"another commit":  {TaskID: tk.ID, Outcome: task.ReadyForPR, Patch: "change.patch", BaseSHA: strings.Repeat("f", 40)},
		"patch elsewhere": {TaskID: tk.ID, Outcome: task.ReadyForPR, Patch: "../../etc/passwd", BaseSHA: sha},
	} {
		t.Run(name, func(t *testing.T) {
			out := t.TempDir()
			writeResult(t, out, res)
			if _, _, err := readVerified(out, tk); err == nil {
				t.Fatal("readVerified accepted it")
			}
		})
	}
}

type recorder struct {
	mu    sync.Mutex
	calls []string
}

func (r *recorder) server(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)
		r.mu.Lock()
		r.calls = append(r.calls, req.Method+" "+req.URL.Path+" "+string(body))
		r.mu.Unlock()
		w.Write([]byte("{}"))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestAnswerThreads(t *testing.T) {
	pr, d := decision()
	d.Threads = append(d.Threads, resolve.Thread{ID: "PRRT_y", Path: "b.ts", Line: 9,
		Comments: []resolve.Comment{{DatabaseID: 52, Author: "coderabbitai", Body: "null check"}},
		Pending:  []resolve.Comment{{DatabaseID: 52, Author: "coderabbitai", Body: "null check"}}})
	tk := resolveTask(repoconfig.Config{Name: "kw"}, pr, d)
	res := task.Result{Threads: []task.ThreadOutcome{
		{ID: "T1", CommentID: 41, Fixed: true},
		{ID: "T2", CommentID: 52, Note: "it can't be null here @coderabbitai"},
	}}
	rec := &recorder{}
	client := githubapp.Client{Auth: "token x", API: rec.server(t).URL}
	p := &published{Commit: "abc123"}
	answerThreads(context.Background(), client, appConfig{Owner: "jkjamies", CapLabel: "needs-human"}, "o", "r", tk, res, p)

	if len(p.Problems) > 0 || !p.Escalated || strings.Join(p.Replied, ",") != "T1" {
		t.Fatalf("published = %+v", p)
	}
	all := strings.Join(rec.calls, "\n")
	for _, want := range []string{
		`POST /repos/o/r/pulls/7/comments/41/replies {"body":"Fixed in abc123."}`,
		`POST /repos/o/r/issues/7/labels {"labels":["needs-human"]}`,
		`POST /repos/o/r/issues/7/assignees {"assignees":["jkjamies"]}`,
		"pull/7#discussion_r52",
		"b.ts:9",
	} {
		if !strings.Contains(all, want) {
			t.Errorf("calls lack %q:\n%s", want, all)
		}
	}
	if strings.Contains(all, "/comments/52/replies") {
		t.Error("the agent replied in a thread it didn't fix")
	}
	if strings.Contains(all, "@coderabbitai") {
		t.Error("the agent's note reached GitHub with a live mention")
	}
}
