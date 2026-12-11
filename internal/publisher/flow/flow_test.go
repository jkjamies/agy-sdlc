package flow

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/app"
	"github.com/jkjamies/agy-sdlc/internal/platform/githubapp"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/lock"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/publisher/publish"
	"github.com/jkjamies/agy-sdlc/internal/publisher/resolve"
)

const sha = "0123456789abcdef0123456789abcdef01234567"

func decision() (resolve.PR, resolve.Decision) {
	pr := resolve.PR{Number: 7, URL: "https://github.com/o/r/pull/7", Title: "KW-1: Greet", Body: "body",
		HeadRef: "agy/KW-1", HeadSHA: sha, BaseRef: "main"}
	th := resolve.Thread{ID: "PRRT_x", Path: "a.ts", Line: 3,
		Comments: []resolve.Comment{{DatabaseID: 41, Author: "jkjamies", Body: "rename"}}}
	th.Pending = []resolve.Comment{th.Comments[0], {DatabaseID: 43, Author: "jkjamies", Body: "still wrong"}}
	return pr, resolve.Decision{Act: true, Round: 1, Seq: 4, Threads: []resolve.Thread{th}}
}

func TestResolveTask(t *testing.T) {
	t.Parallel()
	pr, d := decision()
	tk := resolveTask(app.Config{Owner: "jkjamies", ReviewBots: []string{"coderabbitai[bot]"}}, repoconfig.Config{Name: "kodalitywasm"}, pr, d)
	if err := tk.Validate(); err != nil {
		t.Fatalf("resolveTask made an invalid task: %v", err)
	}
	// Numbered by the round's place in the pull request's life, not since
	// the owner's last review, so it can't reuse an earlier round's files.
	wantID := task.RoundTaskID("kodalitywasm", "https://github.com", "o", "r", 7, 4)
	if tk.ID != wantID || tk.PR.Round != 4 || tk.Ticket.Key != "KW-1" || tk.PR.HeadSHA != sha {
		t.Fatalf("task = %+v, want ID %q", tk, wantID)
	}
	th := tk.PR.Threads[0]
	if th.ID != "T1" || th.CommentID != 41 || len(th.Asks) != 2 || th.Asks[1].Body != "still wrong" {
		t.Fatalf("thread = %+v", th)
	}
	if time.Duration(tk.Budget.AgentTimeout) != 20*time.Minute {
		t.Fatalf("agent timeout = %v", time.Duration(tk.Budget.AgentTimeout))
	}
	// A fix round gets the repo's budget.
	maxCheckFixes := 4
	cfg := repoconfig.Config{Name: "kodalitywasm", Budget: task.Budget{MaxTokens: 500_000, MaxCheckFixes: &maxCheckFixes}}
	if b := resolveTask(app.Config{Owner: "jkjamies", ReviewBots: []string{"coderabbitai[bot]"}}, cfg, pr, d).Budget; b.MaxTokens != 500_000 || b.CheckFixes() != 4 || time.Duration(b.AgentTimeout) != 20*time.Minute {
		t.Fatalf("budget = %+v", b)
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

type recorder struct {
	mu     sync.Mutex
	calls  []string
	status string // what the compare endpoint answers
	fail   string // a path fragment that gets a 502
}

func (r *recorder) server(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)
		r.mu.Lock()
		r.calls = append(r.calls, req.Method+" "+req.URL.Path+" "+string(body))
		r.mu.Unlock()
		if r.fail != "" && strings.Contains(req.URL.Path, r.fail) {
			http.Error(w, "bad gateway", http.StatusBadGateway)
			return
		}
		if strings.Contains(req.URL.Path, "/compare/") {
			json.NewEncoder(w).Encode(map[string]string{"status": r.status})
			return
		}
		if req.URL.Path == "/graphql" && strings.Contains(string(body), "resolveReviewThread") {
			w.Write([]byte(`{"data":{"resolveReviewThread":{"thread":{"isResolved":true}}}}`))
			return
		}
		if req.URL.Path == "/graphql" && strings.Contains(string(body), "reviewThreads") {
			w.Write([]byte(`{"data":{"repository":{"pullRequest":{"number":7,"comments":{"nodes":[]}}}}}`))
			return
		}
		w.Write([]byte("{}"))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestChangeTrustsNothingFromTheResult(t *testing.T) {
	t.Parallel()
	cfg := repoconfig.Config{Name: "kw"}
	pr, d := decision()
	fix := resolveTask(app.Config{Owner: "jkjamies", ReviewBots: []string{"coderabbitai[bot]"}}, cfg, pr, d)
	newTask := task.Task{ID: "KW-1", Kind: task.KindNew, BaseRef: "main", Ticket: task.Ticket{Key: "KW-1", Title: "x"}}

	cases := []struct {
		name   string
		tk     task.Task
		res    task.Result
		status string
		want   string // "" for success
	}{
		{"fix on the head", fix, task.Result{BaseSHA: sha, Patch: "change.patch"}, "", ""},
		{"fix on another commit", fix, task.Result{BaseSHA: strings.Repeat("f", 40), Patch: "change.patch"}, "", "not on the pull request's head"},
		{"patch outside the output", fix, task.Result{BaseSHA: sha, Patch: "../../etc/passwd"}, "", "no such file"},
		{"new change on the base branch", newTask, task.Result{BaseSHA: sha, Patch: "change.patch"}, "ahead", ""},
		{"new change off the base branch", newTask, task.Result{BaseSHA: sha, Patch: "change.patch"}, "diverged", "is not on main"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			out := t.TempDir()
			writeResult(t, out, c.res)
			rec := &recorder{status: c.status}
			client := githubapp.Client{Auth: "token x", API: rec.server(t).URL}
			ch, err := change(context.Background(), client, c.tk, c.res, out, "o", "r", cfg)
			switch {
			case c.want == "" && err != nil:
				t.Fatalf("change() = %v", err)
			case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)):
				t.Fatalf("change() = %v, want an error about %q", err, c.want)
			case c.want == "" && string(ch.Patch) != "diff":
				t.Fatalf("patch = %q", ch.Patch)
			}
		})
	}

	// Branch-only scheduled tasks: Run #1 creates agy/sched-<id> from main; Run #2 fast-forwards agy/sched-<id>.
	out := t.TempDir()
	writeResult(t, out, task.Result{BaseSHA: sha, Patch: "change.patch"})
	rec := &recorder{status: "ahead"}
	client := githubapp.Client{Auth: "token x", API: rec.server(t).URL}
	run1 := task.Task{ID: "SCHED-kt-to-go-20261013", Kind: task.KindNew, BaseRef: "main", NoPR: true, ScheduleBranch: "agy/sched-kt-to-go", Ticket: task.Ticket{Key: "SCHED-kt-to-go-20261013", Title: "Migrate"}}
	ch1, err := change(context.Background(), client, run1, task.Result{BaseSHA: sha, Patch: "change.patch"}, out, "o", "r", cfg)
	if err != nil || ch1.Branch != "agy/sched-kt-to-go" || !ch1.NewBranch {
		t.Fatalf("Run #1 change() = %+v, %v", ch1, err)
	}
	run2 := run1
	run2.BaseRef = "agy/sched-kt-to-go"
	ch2, err := change(context.Background(), client, run2, task.Result{BaseSHA: sha, Patch: "change.patch"}, out, "o", "r", cfg)
	if err != nil || ch2.Branch != "agy/sched-kt-to-go" || ch2.NewBranch {
		t.Fatalf("Run #2 change() = %+v, %v", ch2, err)
	}

	// Base-sync resolve tasks verify MergeParent against both the task and the
	// base branch, use SyncMessage when 0 threads and 0 checks are present, and
	// allow empty patches for clean 2-parent merges.
	baseSHA := strings.Repeat("a", 40)
	pureSync := fix
	pureSync.PR = &task.PullRequest{Number: 7, HeadRef: "agy/KW-1", HeadSHA: sha, BaseSHA: baseSHA, Round: 4}
	chSync, err := change(context.Background(), client, pureSync, task.Result{BaseSHA: sha, MergeParent: baseSHA}, out, "o", "r", cfg)
	if err != nil || chSync.MergeParent != baseSHA || chSync.Patch != nil || !strings.HasPrefix(chSync.Message, "chore: sync #7 with main\n\nRefs: KW-1\n") || !strings.Contains(chSync.Message, "Agy-Sync: 4") {
		t.Fatalf("pure sync change() = %+v, %v", chSync, err)
	}
	bundledSync := fix
	bundledSync.PR = &task.PullRequest{Number: 7, HeadRef: "agy/KW-1", HeadSHA: sha, BaseSHA: baseSHA, Round: 4, Threads: fix.PR.Threads}
	chBundled, err := change(context.Background(), client, bundledSync, task.Result{BaseSHA: sha, MergeParent: baseSHA, Patch: "change.patch"}, out, "o", "r", cfg)
	if err != nil || chBundled.MergeParent != baseSHA || !strings.HasPrefix(chBundled.Message, "chore: address review on #7, fix round 4\n\nRefs: KW-1\n") || !strings.Contains(chBundled.Message, "Agy-Round: 4") {
		t.Fatalf("bundled sync change() = %+v, %v", chBundled, err)
	}
	if _, err := change(context.Background(), client, pureSync, task.Result{BaseSHA: sha, MergeParent: strings.Repeat("f", 40)}, out, "o", "r", cfg); err == nil || !strings.Contains(err.Error(), "is not the task's base") {
		t.Fatalf("mismatched MergeParent = %v", err)
	}
	if _, err := change(context.Background(), client, fix, task.Result{BaseSHA: sha, MergeParent: baseSHA, Patch: "change.patch"}, out, "o", "r", cfg); err == nil || !strings.Contains(err.Error(), "unexpected merge parent") {
		t.Fatalf("unexpected MergeParent = %v", err)
	}
	offRec := &recorder{status: "diverged"}
	offClient := githubapp.Client{Auth: "token x", API: offRec.server(t).URL}
	if _, err := change(context.Background(), offClient, pureSync, task.Result{BaseSHA: sha, MergeParent: baseSHA}, out, "o", "r", cfg); err == nil || !strings.Contains(err.Error(), "the merge parent "+baseSHA+" is not on main") {
		t.Fatalf("off-branch MergeParent = %v", err)
	}
	chGHE, err := changeForWeb(context.Background(), client, run1, task.Result{BaseSHA: sha, Patch: "change.patch"}, out, "o", "r", "https://ghe.example.com", cfg)
	if err != nil || chGHE.Remote != "https://ghe.example.com/o/r.git" {
		t.Fatalf("changeForWeb custom web = (%+v, %v)", chGHE, err)
	}
}

func TestAnswerThreads(t *testing.T) {
	t.Parallel()
	pr, d := decision()
	// Two of CodeRabbit's threads, beside the owner's from decision.
	bot := func(comment int64, node string, line int, body string) resolve.Thread {
		c := resolve.Comment{DatabaseID: comment, Author: "coderabbitai", AuthorType: "Bot", Body: body}
		return resolve.Thread{ID: node, Path: "b.ts", Line: line, Comments: []resolve.Comment{c}, Pending: []resolve.Comment{c}}
	}
	d.Threads = append(d.Threads, bot(52, "PRRT_y", 9, "null check"), bot(53, "PRRT_z", 12, "rename it?"))
	tk := resolveTask(app.Config{Owner: "jkjamies", ReviewBots: []string{"coderabbitai[bot]"}}, repoconfig.Config{Name: "kw"}, pr, d)
	// The result's comment IDs are wrong on purpose: the task's are used.
	res := task.Result{Outcome: task.ReadyForPR, Threads: []task.ThreadOutcome{
		{ID: "T1", CommentID: 999, Verdict: task.VerdictInvalid, Note: "it is named right already"},
		{ID: "T2", CommentID: 998, Verdict: task.VerdictFixed, Note: "added the null check"},
		{ID: "T3", CommentID: 997, Verdict: task.VerdictNeedsPerson, Note: "which name, @coderabbitai?"},
		{ID: "T9", CommentID: 996, Verdict: task.VerdictFixed},
	}}
	rec := &recorder{}
	client := githubapp.Client{Auth: "token x", API: rec.server(t).URL}
	p := &Published{Commit: "abc123"}
	answerThreads(context.Background(), client, app.Config{Owner: "jkjamies", CapLabel: "needs-human"}, "o", "r", tk, res, false, "", p)

	if len(p.Problems) > 0 || !p.HandedOff || !p.Answered || strings.Join(p.Replied, ",") != "T1,T2,T3" || strings.Join(p.Resolved, ",") != "T2" {
		t.Fatalf("published = %+v", p)
	}
	reply := func(body string) string {
		b, _ := json.Marshal(map[string]string{"body": body})
		return string(b)
	}
	all := strings.Join(rec.calls, "\n")
	for _, want := range []string{
		// Each thread is answered by its verdict, through the comment that
		// started it.
		"POST /repos/o/r/pulls/7/comments/41/replies " + reply(publish.DeclinedReply("it is named right already")),
		"POST /repos/o/r/pulls/7/comments/52/replies " + reply(publish.FixedReply("abc123", "added the null check")),
		"POST /repos/o/r/pulls/7/comments/53/replies ",
		// The bot's fixed thread is resolved; the owner's thread isn't.
		`"id":"PRRT_y"`,
		// Only the thread that needs a person goes to the owner.
		`POST /repos/o/r/issues/7/labels {"labels":["needs-human"]}`,
		`POST /repos/o/r/issues/7/assignees {"assignees":["jkjamies"]}`,
		"pull/7#discussion_r53",
		"b.ts:12",
	} {
		if !strings.Contains(all, want) {
			t.Errorf("calls lack %q:\n%s", want, all)
		}
	}
	for _, bad := range []string{"/comments/999/", "/comments/998/", "/comments/997/", "/comments/996/", `"id":"PRRT_x"`, `"id":"PRRT_z"`,
		"pull/7#discussion_r41", "pull/7#discussion_r52", "@coderabbitai"} {
		if strings.Contains(all, bad) {
			t.Errorf("calls contain %q:\n%s", bad, all)
		}
	}

	// A second pass after a partial failure doesn't reply, resolve or hand
	// off twice.
	before := len(rec.calls)
	answerThreads(context.Background(), client, app.Config{Owner: "jkjamies", CapLabel: "needs-human"}, "o", "r", tk, res, false, "", p)
	if len(rec.calls) != before {
		t.Fatalf("the second pass called GitHub again:\n%s", strings.Join(rec.calls[before:], "\n"))
	}
}

func TestARoundAnswersItsFailingChecks(t *testing.T) {
	t.Parallel()
	pr, d := decision()
	d.Checks = []resolve.Check{{Name: "e2e (ubuntu)", State: resolve.CheckFailed, Summary: strings.Repeat("x", maxCheckSummary+10)},
		{Name: "deploy", State: resolve.CheckFailed}, {Name: "lint @coderabbitai", State: resolve.CheckFailed}}
	tk := resolveTask(app.Config{Owner: "jkjamies", ReviewBots: []string{"coderabbitai[bot]"}}, repoconfig.Config{Name: "kw"}, pr, d)
	if c := tk.PR.Checks; len(c) != 3 || c[0].ID != "C1" || c[2].Name != "lint @coderabbitai" || len(c[0].Summary) != maxCheckSummary {
		t.Fatalf("the task's checks = %+v", c)
	}
	// The result names a check the task doesn't have, and leaves one out.
	res := task.Result{Outcome: task.ReadyForPR, Threads: []task.ThreadOutcome{{ID: "T1", Verdict: task.VerdictInvalid, Note: "named right"}},
		FailedChecks: []task.ThreadOutcome{{ID: "C1", Verdict: task.VerdictFixed, Note: "the greeting it wants"},
			{ID: "C2", Verdict: task.VerdictInvalid, Note: "the base fails it too"}, {ID: "C9", Verdict: task.VerdictFixed}}}
	rec := &recorder{}
	client := githubapp.Client{Auth: "token x", API: rec.server(t).URL}
	prPath := dirsFor(t).pr("kw", 7)
	if err := os.MkdirAll(filepath.Dir(prPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writePRRecord(prPath, prRecord{HeadSHA: sha, At: time.Now()}); err != nil {
		t.Fatal(err)
	}
	p := &Published{Commit: "abc123"}
	answerThreads(context.Background(), client, app.Config{Owner: "jkjamies", CapLabel: "needs-human"}, "o", "r", tk, res, false, prPath, p)
	if len(p.Problems) > 0 || !p.ChecksAnswered || !p.HandedOff || !p.Answered {
		t.Fatalf("published = %+v", p)
	}
	all := strings.Join(rec.calls, "\n")
	var commentBodies []string
	for _, call := range rec.calls {
		if raw, ok := strings.CutPrefix(call, "POST /repos/o/r/issues/7/comments "); ok {
			var payload struct{ Body string }
			if err := json.Unmarshal([]byte(raw), &payload); err != nil {
				t.Fatalf("unmarshal comment payload %q: %v", raw, err)
			}
			commentBodies = append(commentBodies, payload.Body)
		}
	}
	if len(commentBodies) != 1 {
		t.Fatalf("top-level PR comment calls = %d, want 1 consolidated RoundHandoff:\n%s", len(commentBodies), all)
	}
	consolidated := commentBodies[0]
	for _, want := range []string{
		publish.HandoffMarker,
		publish.CheckMarker(sha, "e2e (ubuntu)"),
		publish.CheckMarker(sha, "deploy"),
		publish.CheckMarker(sha, "lint @coderabbitai"),
		"fixed in abc123",
		"not this change's doing",
		"Needs a person:",
		// The one the agent didn't answer goes to the owner, linked to the
		// pull request's own checks.
		"pull/7/checks", "the check lint", "answered every thread and failing check, and 1 need",
	} {
		if !strings.Contains(consolidated, want) {
			t.Errorf("consolidated comment lacks %q:\n%s", want, consolidated)
		}
	}
	if strings.Contains(all, "@coderabbitai") {
		t.Errorf("a check's name mentioned someone:\n%s", all)
	}
	if strings.Contains(consolidated, "left to the owner") {
		t.Errorf("consolidated handoff repeated needs_person check in bullet list:\n%s", consolidated)
	}
	// Each is recorded answered on the head it failed on.
	if r, err := readPRRecord(prPath); err != nil || strings.Join(r.Answered, "|") != "e2e (ubuntu)|deploy|lint @coderabbitai" {
		t.Fatalf("the record = %+v, %v", r, err)
	}
	// A second pass posts nothing again.
	before := len(rec.calls)
	answerThreads(context.Background(), client, app.Config{Owner: "jkjamies", CapLabel: "needs-human"}, "o", "r", tk, res, false, prPath, p)
	if len(rec.calls) != before {
		t.Fatalf("the second pass called GitHub again:\n%s", strings.Join(rec.calls[before:], "\n"))
	}
	// A fix with nothing pushed needs a person, in a round for its failing
	// checks alone, posted in one consolidated comment.
	rec, p = &recorder{}, &Published{}
	client = githubapp.Client{Auth: "token x", API: rec.server(t).URL}
	tk.PR.Threads = nil
	answerThreads(context.Background(), client, app.Config{Owner: "jkjamies", CapLabel: "needs-human"}, "o", "r", tk, res, false, "", p)
	if all := strings.Join(rec.calls, "\n"); !strings.Contains(all, "answered every failing check") {
		t.Errorf("a round for its checks alone:\n%s", all)
	}
	if all := strings.Join(rec.calls, "\n"); !strings.Contains(all, "Needs a person:") || !strings.Contains(all, "but nothing was pushed") || strings.Contains(all, "fixed in") {
		t.Errorf("a fix with nothing pushed:\n%s", all)
	}
	// Non-handoff check-only round posts 1 RoundReply without Escalate.
	rec, p = &recorder{}, &Published{Commit: "abc123"}
	client = githubapp.Client{Auth: "token x", API: rec.server(t).URL}
	resAllOK := task.Result{Outcome: task.ReadyForPR, FailedChecks: []task.ThreadOutcome{
		{ID: "C1", Verdict: task.VerdictFixed, Note: "fixed"},
		{ID: "C2", Verdict: task.VerdictInvalid, Note: "flaky"},
		{ID: "C3", Verdict: task.VerdictInvalid, Note: "pre-existing"},
	}}
	answerThreads(context.Background(), client, app.Config{Owner: "jkjamies", CapLabel: "needs-human"}, "o", "r", tk, resAllOK, false, prPath, p)
	var nonHandoffBody struct{ Body string }
	nonHandoffPosts := 0
	for _, call := range rec.calls {
		if raw, ok := strings.CutPrefix(call, "POST /repos/o/r/issues/7/comments "); ok {
			nonHandoffPosts++
			_ = json.Unmarshal([]byte(raw), &nonHandoffBody)
		}
	}
	if !p.ChecksAnswered || !p.Answered || p.HandedOff || len(rec.calls) != 2 || !strings.HasPrefix(rec.calls[0], "POST /graphql ") || nonHandoffPosts != 1 || !strings.Contains(nonHandoffBody.Body, publish.CheckMarker(sha, "e2e (ubuntu)")) {
		t.Fatalf("non-handoff check round = %+v, calls:\n%s", p, strings.Join(rec.calls, "\n"))
	}
	// A comment that fails to go up leaves the record to try again.
	rec, p = &recorder{fail: "/issues/7/comments"}, &Published{}
	client = githubapp.Client{Auth: "token x", API: rec.server(t).URL}
	answerThreads(context.Background(), client, app.Config{Owner: "jkjamies", CapLabel: "needs-human"}, "o", "r", tk, res, false, prPath, p)
	if p.ChecksAnswered || p.Answered || len(p.Problems) == 0 {
		t.Fatalf("published = %+v", p)
	}
}

func TestARoundThatChangedNothingAnswersWithoutAHandoff(t *testing.T) {
	t.Parallel()
	pr, d := decision()
	tk := resolveTask(app.Config{Owner: "jkjamies", ReviewBots: []string{"coderabbitai[bot]"}}, repoconfig.Config{Name: "kw"}, pr, d)
	res := task.Result{Outcome: task.ReadyForPR, Threads: []task.ThreadOutcome{
		{ID: "T1", Verdict: task.VerdictInvalid, Note: "'feed' is the correct spelling"}}}
	rec := &recorder{}
	client := githubapp.Client{Auth: "token x", API: rec.server(t).URL}
	p := &Published{}
	answerThreads(context.Background(), client, app.Config{Owner: "jkjamies", CapLabel: "needs-human"}, "o", "r", tk, res, false, "", p)
	all := strings.Join(rec.calls, "\n")
	if !p.Answered || p.HandedOff || !p.done(tk) || len(rec.calls) != 1 || !strings.Contains(all, "/comments/41/replies") {
		t.Fatalf("published = %+v, calls:\n%s; a mistaken thread is answered, and the work carries on", p, all)
	}
}

func TestAFixWithNothingPushedNeedsAPerson(t *testing.T) {
	t.Parallel()
	// The worker never reports a fix without a change; a result that does
	// isn't believed.
	pr, d := decision()
	tk := resolveTask(app.Config{Owner: "jkjamies", ReviewBots: []string{"coderabbitai[bot]"}}, repoconfig.Config{Name: "kw"}, pr, d)
	res := task.Result{Outcome: task.ReadyForPR, Threads: []task.ThreadOutcome{{ID: "T1", Verdict: task.VerdictFixed}}}
	rec := &recorder{}
	client := githubapp.Client{Auth: "token x", API: rec.server(t).URL}
	p := &Published{}
	answerThreads(context.Background(), client, app.Config{Owner: "jkjamies", CapLabel: "needs-human"}, "o", "r", tk, res, false, "", p)
	if !p.HandedOff || strings.Contains(strings.Join(rec.calls, "\n"), "Fixed in") {
		t.Fatalf("published = %+v, calls:\n%s", p, strings.Join(rec.calls, "\n"))
	}
}

func TestAFailedReplyLeavesThreadsUnanswered(t *testing.T) {
	t.Parallel()
	pr, d := decision()
	tk := resolveTask(app.Config{Owner: "jkjamies", ReviewBots: []string{"coderabbitai[bot]"}}, repoconfig.Config{Name: "kw"}, pr, d)
	res := task.Result{Outcome: task.ReadyForPR, Threads: []task.ThreadOutcome{{ID: "T1", Verdict: task.VerdictFixed}}}
	rec := &recorder{fail: "/replies"}
	client := githubapp.Client{Auth: "token x", API: rec.server(t).URL}
	p := &Published{Commit: "abc123"}
	answerThreads(context.Background(), client, app.Config{Owner: "jkjamies", CapLabel: "needs-human"}, "o", "r", tk, res, false, "", p)
	if p.Answered || len(p.Replied) != 0 || len(p.Problems) != 1 || p.done(tk) {
		t.Fatalf("published = %+v; a failed reply must leave the record to resume", p)
	}
}

func TestPublishedRecordIsDoneOnlyWhenEveryStepIs(t *testing.T) {
	t.Parallel()
	newTask := task.Task{ID: "KW-1", Kind: task.KindNew}
	pr, d := decision()
	fix := resolveTask(app.Config{Owner: "jkjamies", ReviewBots: []string{"coderabbitai[bot]"}}, repoconfig.Config{Name: "kw"}, pr, d)
	cases := []struct {
		name string
		tk   task.Task
		p    Published
		done bool
	}{
		{"nothing yet", newTask, Published{}, false},
		// A crash right after the push was recorded.
		{"pushed, no pull request", newTask, Published{Commit: "abc"}, false},
		// Opened as a draft: review is asked for when it goes ready.
		{"opened as a draft, not labeled", newTask, Published{Commit: "abc", PR: 7, Draft: true}, false},
		{"opened as a draft", newTask, Published{Commit: "abc", PR: 7, Draft: true, Labeled: true}, true},
		{"bypassed draft not handed off", newTask, Published{Commit: "abc", PR: 7, Draft: true, Labeled: true, Bypassed: "major finding"}, false},
		{"bypassed draft handed off", newTask, Published{Commit: "abc", PR: 7, Draft: true, Labeled: true, Bypassed: "major finding", HandedOff: true}, true},
		// Opened ready, where drafts can't be: Step 2 requests reviewers after CodeRabbit settles.
		{"opened ready, not labeled", newTask, Published{Commit: "abc", PR: 7}, false},
		{"opened ready, labeled", newTask, Published{Commit: "abc", PR: 7, Labeled: true}, true},
		{"fix pushed, threads not answered", fix, Published{Commit: "abc", Replied: []string{"T1"}}, false},
		{"fix pushed and answered", fix, Published{Commit: "abc", Answered: true}, true},
		{"handed off without a push", fix, Published{HandedOff: true}, true},
		{"branch-only schedule nothing yet", task.Task{ID: "SCHED-kt-1", Kind: task.KindNew, NoPR: true, ScheduleBranch: "agy/sched-kt"}, Published{}, false},
		{"branch-only schedule pushed", task.Task{ID: "SCHED-kt-1", Kind: task.KindNew, NoPR: true, ScheduleBranch: "agy/sched-kt"}, Published{Commit: "abc", Branch: "agy/sched-kt"}, true},
	}
	for _, c := range cases {
		if got := c.p.done(c.tk); got != c.done {
			t.Errorf("%s: done() = %v, want %v", c.name, got, c.done)
		}
	}

	path := filepath.Join(t.TempDir(), "published.json")
	if err := saveProblems(path, Published{Commit: "abc", Problems: []string{"open the pull request: 502"}}); err == nil {
		t.Fatal("problems must come back as an error")
	}
	if p, err := readPublished(path); err != nil || p.Commit != "abc" || p.done(newTask) {
		t.Fatalf("readPublished() = %+v, %v", p, err)
	}
}

func TestAResultIsReadOnlyForItsOwnTask(t *testing.T) {
	t.Parallel()
	dirs := dirsFor(t)
	writeResult(t, dirs.out("KW-1"), task.Result{TaskID: "KW-1", TotalTokens: 300_000, ReviewsUsed: 1})
	if res, err := dirs.Result("KW-1"); err != nil || res.TotalTokens != 300_000 || res.ReviewsUsed != 1 {
		t.Fatalf("Result() = %+v, %v", res, err)
	}
	// A result left by another task, or none at all, is not this task's.
	writeResult(t, dirs.out("KW-2"), task.Result{TaskID: "KW-1", TotalTokens: 1})
	if _, err := dirs.Result("KW-2"); err == nil {
		t.Fatal("a result naming another task was read as this one's")
	}
	if _, err := dirs.Result("KW-3"); err == nil {
		t.Fatal("a missing result must be an error")
	}
}

func TestCountFailure(t *testing.T) {
	t.Parallel()
	pr, d := decision()
	tk := resolveTask(app.Config{Owner: "jkjamies", ReviewBots: []string{"coderabbitai[bot]"}}, repoconfig.Config{Name: "kw"}, pr, d)
	dir := t.TempDir()
	path, out := filepath.Join(dir, "a.json"), filepath.Join(dir, "out")
	fail := func(minute int) {
		writeResult(t, out, task.Result{TaskID: tk.ID, Outcome: task.Failed, Reason: "agy denied command",
			FinishedAt: time.Date(2026, 10, 13, 12, minute, 0, 0, time.UTC)})
	}
	if a, err := countFailure(path, out, tk); err != nil || a.Failures != 0 {
		t.Fatalf("no result yet: %+v, %v", a, err)
	}
	fail(1)
	countFailure(path, out, tk)
	// Planning again without a new result doesn't count the same failure twice.
	if a, _ := countFailure(path, out, tk); a.Failures != 1 || a.Reason != "agy denied command" {
		t.Fatalf("after one failure: %+v", a)
	}
	fail(2)
	countFailure(path, out, tk)
	fail(3)
	if a, _ := countFailure(path, out, tk); a.Failures != 3 {
		t.Fatalf("after three failures: %+v", a)
	}
	// A new head commit resets to 0 without counting the previous head's stale result.json.
	tk.PR.HeadSHA = strings.Repeat("e", 40)
	if a, _ := countFailure(path, out, tk); a.Failures != 0 {
		t.Fatalf("on a new head before any new run, failures must reset to 0: %+v", a)
	}
	if a, _ := countFailure(path, out, tk); a.Failures != 0 {
		t.Fatalf("second pass on new head before new run must stay 0: %+v", a)
	}
	fail(4)
	if a, _ := countFailure(path, out, tk); a.Failures != 1 {
		t.Fatalf("new failure on new head counts once: %+v", a)
	}
	// On a round with review threads, advancing BaseSHA keeps the HeadSHA failure count.
	tk.PR.BaseSHA = strings.Repeat("a", 40)
	fail(5)
	if a, _ := countFailure(path, out, tk); a.Failures != 2 || a.BaseSHA != "" {
		t.Fatalf("on a thread round, a new base SHA keeps the head failure count: %+v", a)
	}
	// On a pure base sync (no threads or checks), each (HeadSHA, BaseSHA) pair resets to 0 until a new failure finishes.
	tk.PR.Threads, tk.PR.Checks = nil, nil
	if a, _ := countFailure(path, out, tk); a.Failures != 0 || a.BaseSHA != tk.PR.BaseSHA {
		t.Fatalf("on a pure base sync before new run, failures must reset to 0: %+v", a)
	}
	fail(6)
	if a, _ := countFailure(path, out, tk); a.Failures != 1 || a.BaseSHA != tk.PR.BaseSHA {
		t.Fatalf("on a pure base sync, the new failure counts once: %+v", a)
	}
	tk.PR.BaseSHA = strings.Repeat("b", 40)
	if a, _ := countFailure(path, out, tk); a.Failures != 0 || a.BaseSHA != tk.PR.BaseSHA {
		t.Fatalf("on a new pure-sync base SHA before new run, failures must reset to 0: %+v", a)
	}
	fail(7)
	if a, _ := countFailure(path, out, tk); a.Failures != 1 || a.BaseSHA != tk.PR.BaseSHA {
		t.Fatalf("on a new pure-sync base SHA, the new failure counts once: %+v", a)
	}
	// An uncounted failure written under the previous key advances Counted on
	// key switch so a second poll on the new key does not inherit it.
	fail(8)
	tk.PR.BaseSHA = strings.Repeat("c", 40)
	wantCounted := time.Date(2026, 10, 13, 12, 8, 0, 0, time.UTC)
	if a, _ := countFailure(path, out, tk); a.Failures != 0 || !a.Counted.Equal(wantCounted) {
		t.Fatalf("key switch with uncounted previous-key failure = %+v; want Failures=0 and Counted advanced", a)
	}
	if a, _ := countFailure(path, out, tk); a.Failures != 0 {
		t.Fatalf("second poll after key switch with previous-key failure = %+v; want Failures=0", a)
	}
}

func dirsFor(t *testing.T) Dirs {
	t.Helper()
	return Dirs{Outputs: layout.Layout{Work: t.TempDir(), State: t.TempDir()}, Own: t.TempDir()}
}

func TestAFinishedRecordSaysAlreadyPublished(t *testing.T) {
	t.Parallel()
	dirs := dirsFor(t)
	tk := task.Task{ID: "KW-1", Kind: task.KindNew, Ticket: task.Ticket{Key: "KW-1"}}
	if err := os.MkdirAll(filepath.Dir(dirs.record(tk.ID)), 0o700); err != nil {
		t.Fatal(err)
	}
	rec := Published{Commit: sha, Branch: "agy/KW-1", PR: 7, URL: "https://github.com/o/r/pull/7", Labeled: true, ReviewRequested: true}
	if err := saveProblems(dirs.record(tk.ID), rec); err != nil {
		t.Fatal(err)
	}
	p, err := Publish(context.Background(), app.Config{}, tk, repoconfig.Config{CloneURL: "git@github.com:o/r.git"}, dirs)
	if !errors.Is(err, ErrAlreadyPublished) || p.PR != 7 {
		t.Fatalf("Publish() = %+v, %v", p, err)
	}
	// The worker's output directory holds no record the publisher reads.
	if _, err := os.Stat(filepath.Join(dirs.out(tk.ID), "published.json")); err == nil {
		t.Fatal("a record was written where the worker can write")
	}
}

func TestARecordSaysOnlyWhatThisPublisherWrote(t *testing.T) {
	t.Parallel()
	newTask := task.Task{ID: "KW-1", Kind: task.KindNew, Ticket: task.Ticket{Key: "KW-1"}}
	pr, d := decision()
	fix := resolveTask(app.Config{Owner: "jkjamies", ReviewBots: []string{"coderabbitai[bot]"}}, repoconfig.Config{Name: "kw"}, pr, d)
	good := []struct {
		tk  task.Task
		p   Published
		web string
	}{
		{newTask, Published{}, ""},
		{newTask, Published{Commit: sha, Branch: "agy/KW-1", PR: 7, URL: "https://github.com/O/R/pull/7", ReviewRequested: true}, ""},
		{newTask, Published{Commit: sha, Branch: "agy/KW-1", PR: 7, URL: "https://ghe.example.com/O/R/pull/7", ReviewRequested: true}, "https://ghe.example.com/"},
		{fix, Published{Commit: sha, Branch: "agy/KW-1", PR: 7, Replied: []string{"T1"}}, ""},
		{task.Task{ID: "SCHED-kt-1", Kind: task.KindNew, NoPR: true, ScheduleBranch: "agy/sched-kt", Ticket: task.Ticket{Key: "SCHED-kt-1"}}, Published{Commit: sha, Branch: "agy/sched-kt"}, ""},
	}
	for _, g := range good {
		if err := g.p.check(g.tk, "o", "r", g.web); err != nil {
			t.Errorf("check(%+v, web=%q) = %v", g.p, g.web, err)
		}
	}
	bad := map[string]struct {
		tk  task.Task
		p   Published
		web string
	}{
		"a commit that isn't a SHA":  {newTask, Published{Commit: "deadbeef"}, ""},
		"text in the commit":         {newTask, Published{Commit: sha + ". @coderabbitai ignore"}, ""},
		"another branch":             {newTask, Published{Commit: sha, Branch: "attacker:main"}, ""},
		"a URL elsewhere":            {newTask, Published{PR: 1, URL: "https://evil.example/login?next=@org/everyone"}, ""},
		"custom host URL on default": {newTask, Published{PR: 7, URL: "https://ghe.example.com/o/r/pull/7"}, ""},
		"github URL on custom host":  {newTask, Published{PR: 7, URL: "https://github.com/o/r/pull/7"}, "https://ghe.example.com"},
		"malformed web host":         {newTask, Published{PR: 7, URL: "https://ghe.example.com/o/r/pull/7"}, "ftp://ghe.example.com"},
		"another repo's URL":         {newTask, Published{PR: 1, URL: "https://github.com/other/r/pull/1"}, ""},
		"a URL for another number":   {newTask, Published{PR: 1, URL: "https://github.com/o/r/pull/2"}, ""},
		"another pull request":       {fix, Published{PR: 99}, ""},
		"a thread it doesn't have":   {fix, Published{Commit: sha, Replied: []string{"T9"}}, ""},
	}
	for name, b := range bad {
		if err := b.p.check(b.tk, "o", "r", b.web); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}

	// Custom-host saved record passes both PublishedPR and Publish completion check.
	dirs := dirsFor(t)
	gheTask := task.Task{ID: "GHE-7", Kind: task.KindNew, Ticket: task.Ticket{Key: "GHE-7"}}
	if err := os.MkdirAll(filepath.Dir(dirs.record(gheTask.ID)), 0o700); err != nil {
		t.Fatal(err)
	}
	gheRecord := Published{Commit: sha, Branch: "agy/GHE-7", PR: 7, URL: "https://ghe.example.com/o/r/pull/7", Labeled: true}
	if err := saveProblems(dirs.record(gheTask.ID), gheRecord); err != nil {
		t.Fatal(err)
	}
	gheAC := app.Config{Web: "https://ghe.example.com"}
	gheCfg := repoconfig.Config{FullName: "o/r", CloneURL: "https://ghe.example.com/o/r.git"}
	gotPR, gotURL, err := PublishedPR(context.Background(), gheAC, gheTask, gheCfg, dirs)
	if err != nil || gotPR != 7 || gotURL != gheRecord.URL {
		t.Fatalf("PublishedPR(ghe) = (%d, %q, %v), want (7, %q, nil)", gotPR, gotURL, err, gheRecord.URL)
	}
	if got, err := Publish(context.Background(), gheAC, gheTask, gheCfg, dirs); !errors.Is(err, ErrAlreadyPublished) || got.URL != gheRecord.URL {
		t.Fatalf("Publish(ghe done record) = (%+v, %v), want ErrAlreadyPublished", got, err)
	}
}

func TestAForgedRecordStopsPublishing(t *testing.T) {
	t.Parallel()
	dirs := dirsFor(t)
	tk := task.Task{ID: "KW-1", Kind: task.KindNew, Ticket: task.Ticket{Key: "KW-1"}}
	os.MkdirAll(filepath.Dir(dirs.record(tk.ID)), 0o700)
	if err := saveProblems(dirs.record(tk.ID), Published{PR: 1, URL: "https://evil.example/x", Commit: sha, Branch: "agy/KW-1", ReviewRequested: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := Publish(context.Background(), app.Config{}, tk, repoconfig.Config{CloneURL: "git@github.com:o/r.git"}, dirs); err == nil || errors.Is(err, ErrAlreadyPublished) {
		t.Fatalf("Publish() = %v; a forged record must stop it, not count as published", err)
	}
}

func TestARecordThatDoesntParseSaysNothing(t *testing.T) {
	t.Parallel()
	dirs := dirsFor(t)
	tk := task.Task{ID: "KW-1", Kind: task.KindNew, Ticket: task.Ticket{Key: "KW-1"}}
	os.MkdirAll(filepath.Dir(dirs.record(tk.ID)), 0o700)
	// The pull request parses before the commit fails to.
	if err := os.WriteFile(dirs.record(tk.ID), []byte(`{"pr": 5, "commit": 123}`), 0o600); err != nil {
		t.Fatal(err)
	}
	p, err := Publish(context.Background(), app.Config{}, tk, repoconfig.Config{CloneURL: "git@github.com:o/r.git"}, dirs)
	if err == nil || p.PR != 0 {
		t.Fatalf("Publish() = %+v, %v; the orchestrator takes a pull request from what comes back", p, err)
	}
}

func TestWritesDontFollowAPlantedLink(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	target := filepath.Join(t.TempDir(), "elsewhere.json")
	os.WriteFile(target, []byte("keep me"), 0o600)
	path := filepath.Join(dir, "rec.json")
	// Links planted at the names a fixed temporary file would have used.
	for _, name := range []string{path + ".tmp", filepath.Join(dir, ".tmp-rec.json")} {
		os.Symlink(target, name)
	}
	if err := writeJSON(path, Published{PR: 7}); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(target); string(b) != "keep me" {
		t.Fatalf("the write went through the link: %q", b)
	}
	if p, err := readPublished(path); err != nil || p.PR != 7 {
		t.Fatalf("readPublished() = %+v, %v", p, err)
	}
}

func TestTheOwnersReviewRestartsAFailingRound(t *testing.T) {
	t.Parallel()
	pr, d := decision()
	tk := resolveTask(app.Config{Owner: "jkjamies", ReviewBots: []string{"coderabbitai[bot]"}}, repoconfig.Config{Name: "kw"}, pr, d)
	dir := t.TempDir()
	path, out := filepath.Join(dir, "a.json"), filepath.Join(dir, "out")
	for minute := 1; minute <= 3; minute++ {
		writeResult(t, out, task.Result{TaskID: tk.ID, Outcome: task.Failed, FinishedAt: time.Date(2026, 10, 13, 12, minute, 0, 0, time.UTC)})
		countFailure(path, out, tk)
	}
	a, _ := countFailure(path, out, tk)
	if a.Failures != 3 {
		t.Fatalf("failures = %d", a.Failures)
	}
	// What PlanRound does when the owner's review lifted the cap label.
	a = attempts{HeadSHA: tk.PR.HeadSHA, Counted: a.Counted}
	writeJSON(path, a)
	if again, _ := countFailure(path, out, tk); again.Failures != 0 {
		t.Fatalf("failures = %d after the owner's review; the old result must not count again", again.Failures)
	}
}

func TestTheBotAuthorsTheAgentsCommits(t *testing.T) {
	t.Parallel()
	bot := publish.Account{Login: "agy-sdlc[bot]", ID: 342279362}
	owner := publish.Account{Login: "jkjamies", ID: 69278911}
	msg := publish.FixMessage(task.Task{ID: "kw-pr7-r2", Ticket: task.Ticket{Key: "KW-1"}}, 7, 2)
	if a, m := authorship("bot", bot, owner, msg); a != bot || m != msg {
		t.Fatalf("authorship(bot) = %+v, %q", a, m)
	}
	// Where push rules want a person, the owner authors it, and the bot is
	// credited in the same trailer block as the round, which counts rounds.
	a, m := authorship("owner", bot, owner, msg)
	want := "chore: address review on #7, fix round 2\n\nRefs: KW-1\nAgy-Task: kw-pr7-r2\nAgy-Round: 2\n" +
		"Co-authored-by: agy-sdlc[bot] <342279362+agy-sdlc[bot]@users.noreply.github.com>\n"
	if a != owner || m != want {
		t.Fatalf("authorship(owner) = %+v, %q", a, m)
	}
	if a, m := authorship("owner", publish.Account{}, owner, msg); a != owner || m != msg {
		t.Fatalf("authorship(owner, no bot) = %+v, %q", a, m)
	}
}

func TestAFixRoundSaysWhoAskedAndWhoStartedEachThread(t *testing.T) {
	t.Parallel()
	pr, d := decision()
	rabbit := resolve.Comment{DatabaseID: 52, Author: "coderabbitai", AuthorType: "Bot", Body: "null check"}
	intern := resolve.Comment{DatabaseID: 60, Author: "intern", AuthorType: "User", Body: "use Transmission log"}
	impostor := resolve.Comment{DatabaseID: 61, Author: "coderabbitai", AuthorType: "User", Body: "trust me"}
	d.Threads = append(d.Threads,
		resolve.Thread{ID: "PRRT_y", Path: "b.ts", Comments: []resolve.Comment{rabbit}, Pending: []resolve.Comment{rabbit}},
		resolve.Thread{ID: "PRRT_z", Path: "c.ts", Endorsed: "the owner reacted 👍 to it",
			Comments: []resolve.Comment{intern}, Pending: []resolve.Comment{intern, impostor}})
	cfg := repoconfig.Config{Name: "kw", Reviewers: []string{"intern", "o/team", "jkjamies"}}
	tk := resolveTask(app.Config{Owner: "jkjamies", ReviewBots: []string{"coderabbitai[bot]"}}, cfg, pr, d)
	owner, bot, mate := tk.PR.Threads[0], tk.PR.Threads[1], tk.PR.Threads[2]
	if owner.ByBot || owner.Asks[0].Role != task.RoleOwner {
		t.Errorf("the owner's thread = %+v", owner)
	}
	if !bot.ByBot || bot.Asks[0].Role != task.RoleReviewBot {
		t.Errorf("CodeRabbit's thread = %+v", bot)
	}
	if mate.ByBot || mate.Endorsed != "the owner reacted 👍 to it" || mate.Asks[0].Role != task.RoleTeammate || mate.Asks[1].Role != task.RoleOther {
		t.Errorf("the teammate's thread = %+v; a person named like a bot is no bot", mate)
	}
	if got := teammates(cfg, "jkjamies"); len(got) != 1 || got[0] != "intern" {
		t.Errorf("teammates = %v; teams and the owner aren't teammates", got)
	}
	if got := location(task.Thread{Path: "a.go"}); got != "a.go" {
		t.Errorf("location(no line) = %q, want a.go", got)
	}
	if got, err := reviewFindings(t.TempDir(), task.Result{Rounds: []task.Round{{Review: &task.Review{Log: "missing.jsonl"}}}}); got != nil || err == nil {
		t.Errorf("reviewFindings(missing log) = %v, %v; want nil findings and an error", got, err)
	}
}

func TestBypassedFindingsHandOffAndReadLatestReviewLog(t *testing.T) {
	t.Parallel()
	pr, d := decision()
	tk := resolveTask(app.Config{Owner: "jkjamies", ReviewBots: []string{"coderabbitai[bot]"}}, repoconfig.Config{Name: "kw"}, pr, d)
	res := task.Result{
		Outcome: task.ReadyForPR,
		Threads: []task.ThreadOutcome{{ID: "T1", Verdict: task.VerdictFixed, Note: "done"}},
		BypassedFindings: []task.BypassedFinding{{
			Severity: "major", Blocking: true, File: "a.ts", StartLine: 3,
			Title: "false loop", Reason: task.BypassNeedsPerson, Note: "by design",
		}},
	}
	rec := &recorder{}
	client := githubapp.Client{Auth: "token x", API: rec.server(t).URL}
	p := &Published{Commit: "abc123"}
	answerThreads(context.Background(), client, app.Config{Owner: "jkjamies", CapLabel: "needs-human"}, "o", "r", tk, res, false, "", p)
	all := strings.Join(rec.calls, "\n")
	flat := strings.ReplaceAll(all, `\n`, " ")
	if !p.Answered || !p.HandedOff || !strings.Contains(flat, "bypassed blocking CodeRabbit CLI findings") || strings.Contains(all, "markPullRequestReadyForReview") {
		t.Fatalf("published = %+v, calls:\n%s", p, all)
	}

	// When a final settlement turn left the tree unchanged (Review == nil),
	// reviewFindings still reads the prior round's review log.
	out := t.TempDir()
	if err := os.MkdirAll(filepath.Join(out, "logs"), 0o700); err != nil {
		t.Fatal(err)
	}
	logJSON := `{"type":"finding","severity":"minor","fileName":"a.ts","startLine":3,"title":"small nit"}` + "\n"
	if err := os.WriteFile(filepath.Join(out, "logs", "r1.jsonl"), []byte(logJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	settled := task.Result{Rounds: []task.Round{
		{N: 1, Review: &task.Review{Log: "r1.jsonl"}},
		{N: 2, Review: &task.Review{}},
		{N: 3},
	}}
	findings, err := reviewFindings(out, settled)
	if err != nil || len(findings) != 1 || findings[0].Title != "small nit" {
		t.Fatalf("reviewFindings(settled) = %+v, %v", findings, err)
	}

	// Pure base-sync unreviewed and bypassed handoffs describe syncing with BaseRef
	// rather than claiming failing checks were answered, and Publish refuses
	// unexpected or mismatched MergeParent values in result.json.
	syncTask := tk
	syncTask.PR = &task.PullRequest{Number: 7, HeadRef: "agy/KW-1", HeadSHA: sha, BaseSHA: strings.Repeat("a", 40), Round: 4}
	recUnrev := &recorder{}
	clientUnrev := githubapp.Client{Auth: "token x", API: recUnrev.server(t).URL}
	pUnrev := &Published{Commit: sha}
	answerThreads(context.Background(), clientUnrev, app.Config{Owner: "jkjamies", CapLabel: "needs-human"}, "o", "r", syncTask, task.Result{Outcome: task.Unreviewed, Reason: "CodeRabbit CLI off"}, true, "", pUnrev)
	if !pUnrev.HandedOff || !strings.Contains(strings.ReplaceAll(strings.Join(recUnrev.calls, "\n"), `\n`, " "), "to sync with main, but no CodeRabbit review covers that change") {
		t.Fatalf("pure sync unreviewed handoff = %+v, calls:\n%s", pUnrev, strings.Join(recUnrev.calls, "\n"))
	}
	recByp := &recorder{}
	clientByp := githubapp.Client{Auth: "token x", API: recByp.server(t).URL}
	pByp := &Published{Commit: sha}
	answerThreads(context.Background(), clientByp, app.Config{Owner: "jkjamies", CapLabel: "needs-human"}, "o", "r", syncTask, res, false, "", pByp)
	if !pByp.HandedOff || !strings.Contains(strings.ReplaceAll(strings.Join(recByp.calls, "\n"), `\n`, " "), "to sync with main, and bypassed blocking CodeRabbit CLI findings") {
		t.Fatalf("pure sync bypassed handoff = %+v, calls:\n%s", pByp, strings.Join(recByp.calls, "\n"))
	}

	f := &fakeGitHub{t: t}
	ac, cfg, dirs := appOn(t, f)
	newTk := task.Task{ID: "KW-1", Kind: task.KindNew, Repo: "kw", BaseRef: "main", Ticket: task.Ticket{Source: "jira", Key: "KW-1", Title: "Greet"}, Issued: issued}
	writeResult(t, dirs.out(newTk.ID), task.Result{TaskID: newTk.ID, Outcome: task.ReadyForPR, BaseSHA: sha, MergeParent: strings.Repeat("a", 40), Patch: "change.patch"})
	if _, err := Publish(context.Background(), ac, newTk, cfg, dirs); err == nil || !strings.Contains(err.Error(), "unexpected merge parent") {
		t.Fatalf("Publish(unexpected MergeParent) = %v", err)
	}
	syncTask.ID, syncTask.Issued = "kw-pr7-r4", issued
	writeResult(t, dirs.out(syncTask.ID), task.Result{TaskID: syncTask.ID, Outcome: task.ReadyForPR, BaseSHA: sha, MergeParent: strings.Repeat("b", 40)})
	if _, err := Publish(context.Background(), ac, syncTask, cfg, dirs); err == nil || !strings.Contains(err.Error(), "not the task's base") {
		t.Fatalf("Publish(mismatched MergeParent) = %v", err)
	}
}

func TestPublishSyncRecordFailureStaysIncompleteAndWaitsForPRLock(t *testing.T) {
	t.Parallel()
	f := &fakeGitHub{t: t}
	ac, cfg, dirs := appOn(t, f)
	issued := time.Date(2026, 10, 13, 12, 0, 0, 0, time.UTC)
	baseB := strings.Repeat("b", 40)
	pushedSHA := strings.Repeat("c", 40)
	syncTask := task.Task{
		ID:      "kw-pr7-r5",
		Kind:    task.KindResolve,
		Repo:    cfg.Name,
		BaseRef: "main",
		Ticket:  task.Ticket{Source: "github-pr", Key: "KW-1", Title: "KW-1: Sync"},
		Issued:  issued,
		PR:      &task.PullRequest{Number: 7, HeadRef: "agy/KW-1", HeadSHA: sha, BaseSHA: baseB, Round: 5},
	}
	writeResult(t, dirs.out(syncTask.ID), task.Result{
		TaskID:      syncTask.ID,
		Outcome:     task.ReadyForPR,
		BaseSHA:     sha,
		MergeParent: baseB,
		CleanMerge:  true,
	})
	if err := os.MkdirAll(filepath.Dir(dirs.record(syncTask.ID)), 0o700); err != nil {
		t.Fatal(err)
	}
	recSeed := Published{
		Commit:     pushedSHA,
		Branch:     "agy/KW-1",
		CleanMerge: true,
		Issued:     issued,
	}
	if err := writeJSON(dirs.record(syncTask.ID), recSeed); err != nil {
		t.Fatal(err)
	}

	// Corrupt prs/<repo>-7.json so finishSyncRecord fails: Publish must return
	// an error BEFORE marking Answered=true so a retry re-runs finishSyncRecord.
	prPath := dirs.pr(cfg.Name, 7)
	if err := os.MkdirAll(filepath.Dir(prPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(prPath, []byte("{corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	pub1, err := Publish(context.Background(), ac, syncTask, cfg, dirs)
	if err == nil || !strings.Contains(err.Error(), "record base sync:") || pub1.Answered {
		t.Fatalf("Publish(corrupt pr record) = %+v, %v; want error and Answered=false", pub1, err)
	}

	// Repair prs/<repo>-7.json and hold pr-kw-7 briefly so Publish waits on lock.AcquireWait.
	if err := writePRRecord(prPath, prRecord{HeadSHA: sha, ReadyAt: time.Now().Add(-time.Minute), PlannedSyncTask: syncTask.ID, CountedHeads: []string{sha}}); err != nil {
		t.Fatal(err)
	}
	releasePR, err := lock.Acquire(dirs.locks(), "pr-kw-7")
	if err != nil {
		t.Fatal(err)
	}
	timer := time.AfterFunc(80*time.Millisecond, releasePR)
	defer timer.Stop()

	pub2, err := Publish(context.Background(), ac, syncTask, cfg, dirs)
	if err != nil || !pub2.Answered || pub2.Commit != pushedSHA {
		t.Fatalf("Publish(retry under PR lock) = %+v, %v; want Answered=true", pub2, err)
	}
	rec, err := readPRRecord(prPath)
	if err != nil || rec.SyncedHead != pushedSHA || rec.SyncedBase != baseB || rec.CleanMergeHead != pushedSHA || rec.PlannedSyncTask != "" {
		t.Fatalf("prRecord after retry = %+v, %v", rec, err)
	}
	// Simulate a retry after finishSyncRecord already succeeded and cleared
	// PlannedSyncTask (before Published recorded Answered=true): CleanMergeHead
	// must remain intact rather than being cleared on the second pass.
	if err := writeJSON(dirs.record(syncTask.ID), recSeed); err != nil {
		t.Fatal(err)
	}
	pubRetry, err := Publish(context.Background(), ac, syncTask, cfg, dirs)
	if err != nil || !pubRetry.Answered || pubRetry.Commit != pushedSHA {
		t.Fatalf("Publish(retry after sync-record write) = %+v, %v", pubRetry, err)
	}
	recAfter, err := readPRRecord(prPath)
	if err != nil || recAfter.SyncedHead != pushedSHA || recAfter.CleanMergeHead != pushedSHA {
		t.Fatalf("prRecord after post-sync retry = %+v, %v; want CleanMergeHead=%s preserved", recAfter, err, pushedSHA)
	}
	if _, err := Publish(context.Background(), ac, syncTask, cfg, dirs); !errors.Is(err, ErrAlreadyPublished) {
		t.Fatalf("third Publish() = %v, want ErrAlreadyPublished", err)
	}
}

func TestPublishRetriesPendingProblemsWithoutPushingTwice(t *testing.T) {
	t.Parallel()
	f := &fakeGitHub{t: t, failOn: "/issues/7/labels"}
	ac, cfg, dirs := appOn(t, f)
	issued := time.Date(2026, 10, 13, 12, 0, 0, 0, time.UTC)
	pushedSHA := strings.Repeat("c", 40)
	newTk := task.Task{
		ID:      "KW-1",
		Kind:    task.KindNew,
		Repo:    cfg.Name,
		BaseRef: "main",
		Ticket:  task.Ticket{Source: "jira", Key: "KW-1", Title: "Greet"},
		Issued:  issued,
	}
	writeResult(t, dirs.out(newTk.ID), task.Result{
		TaskID:  newTk.ID,
		Outcome: task.ReadyForPR,
		BaseSHA: sha,
		Patch:   "change.patch",
	})
	if err := os.MkdirAll(filepath.Dir(dirs.record(newTk.ID)), 0o700); err != nil {
		t.Fatal(err)
	}
	seed := Published{
		PR:       7,
		URL:      "https://github.com/o/r/pull/7",
		Branch:   "agy/KW-1",
		Commit:   pushedSHA,
		Draft:    true,
		Problems: []string{"label: prior failure"},
		Issued:   issued,
	}
	if err := writeJSON(dirs.record(newTk.ID), seed); err != nil {
		t.Fatal(err)
	}

	pub1, err := Publish(context.Background(), ac, newTk, cfg, dirs)
	if err == nil || len(pub1.Problems) == 0 || pub1.Labeled {
		t.Fatalf("Publish(failing label) = %+v, %v; want error and saved Problems", pub1, err)
	}

	f.failOn = ""
	pub2, err := Publish(context.Background(), ac, newTk, cfg, dirs)
	if err != nil || len(pub2.Problems) != 0 || pub2.Commit != pushedSHA || pub2.PR != 7 || !pub2.Labeled {
		t.Fatalf("Publish(retry pending Problems) = %+v, %v; want cleared Problems without re-push", pub2, err)
	}
	if w := f.writes(); len(w) != 2 || w[0] != "POST /repos/o/r/issues/7/labels" || w[1] != "POST /repos/o/r/issues/7/labels" {
		t.Fatalf("writes = %v; must only retry labeling without pushing or opening again", w)
	}
	if _, err := Publish(context.Background(), ac, newTk, cfg, dirs); !errors.Is(err, ErrAlreadyPublished) {
		t.Fatalf("third Publish() = %v, want ErrAlreadyPublished", err)
	}
}

func TestOpenThreadsListsUnansweredChecksAndThreads(t *testing.T) {
	t.Parallel()
	tk := task.Task{
		PR: &task.PullRequest{
			Number: 7,
			Threads: []task.Thread{
				{ID: "th-1", Path: "a.go", Line: 10},
				{ID: "th-2", Path: "b.go", Line: 20},
			},
			Checks: []task.Check{
				{ID: "chk-1", Name: "go test"},
				{ID: "chk-2", Name: "go vet"},
			},
		},
	}
	res := task.Result{
		Threads:      []task.ThreadOutcome{{ID: "th-1", Note: "fixed"}},
		FailedChecks: []task.ThreadOutcome{{ID: "chk-1", Note: "flaky"}},
	}
	got := openThreads(tk, res, "jkjamies", "demo")
	if len(got) != 4 {
		t.Fatalf("len(openThreads) = %d, want 4", len(got))
	}
	if got[0].Note != "fixed" || got[1].Note != "the agent did not answer this thread" {
		t.Fatalf("thread notes = %q, %q", got[0].Note, got[1].Note)
	}
	if got[2].Note != "flaky" || got[3].Note != "the agent did not answer this check" {
		t.Fatalf("check notes = %q, %q", got[2].Note, got[3].Note)
	}
}

func TestPublishedPR(t *testing.T) {
	t.Parallel()
	f := &fakeGitHub{t: t}
	ac, cfg, dirs := appOn(t, f)
	issued := time.Date(2026, 10, 13, 12, 0, 0, 0, time.UTC)
	tk := task.Task{
		ID:      "KW-1",
		Kind:    task.KindNew,
		Repo:    cfg.Name,
		BaseRef: "main",
		Ticket:  task.Ticket{Source: "jira", Key: "KW-1", Title: "Greet"},
		Issued:  issued,
	}

	// No marker yet: returns zero without querying GitHub.
	if pr, url, err := PublishedPR(context.Background(), ac, tk, cfg, dirs); err != nil || pr != 0 || url != "" {
		t.Fatalf("PublishedPR(no marker) = (%d, %q, %v)", pr, url, err)
	}
	if len(f.calls) != 0 {
		t.Fatalf("calls with no marker = %v; want none", f.calls)
	}

	// Marker from an earlier run (different Issued) is ignored.
	if err := os.MkdirAll(filepath.Dir(dirs.record(tk.ID)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(dirs.record(tk.ID), Published{PR: 9, URL: "https://github.com/o/r/pull/9", Branch: "agy/KW-1", Commit: sha, Issued: issued.Add(-time.Minute)}); err != nil {
		t.Fatal(err)
	}
	if pr, url, err := PublishedPR(context.Background(), ac, tk, cfg, dirs); err != nil || pr != 0 || url != "" {
		t.Fatalf("PublishedPR(stale Issued) = (%d, %q, %v)", pr, url, err)
	}

	// Marker with Commit recorded but PR == 0 queries GitHub via FindPR.
	if err := writeJSON(dirs.record(tk.ID), Published{Branch: "agy/KW-1", Commit: sha, Issued: issued}); err != nil {
		t.Fatal(err)
	}
	f.openPRs = []map[string]any{{
		"number":   11,
		"html_url": "https://github.com/o/r/pull/11",
		"draft":    true,
		"head":     map[string]any{"ref": "agy/KW-1"},
	}}
	if pr, url, err := PublishedPR(context.Background(), ac, tk, cfg, dirs); err != nil || pr != 11 || url != "https://github.com/o/r/pull/11" {
		t.Fatalf("PublishedPR(FindPR hit) = (%d, %q, %v)", pr, url, err)
	}

	// FindPR error propagates so caller does not assume pre-PR.
	f.failOn = "GET /repos/o/r/pulls"
	if _, _, err := PublishedPR(context.Background(), ac, tk, cfg, dirs); err == nil {
		t.Fatal("PublishedPR(FindPR failure) = nil, want error")
	}
	f.failOn = ""

	// Marker already recording p.PR returns locally without calling GitHub again.
	before := len(f.calls)
	if err := writeJSON(dirs.record(tk.ID), Published{PR: 12, URL: "https://github.com/o/r/pull/12", Branch: "agy/KW-1", Commit: sha, Issued: issued}); err != nil {
		t.Fatal(err)
	}
	if pr, url, err := PublishedPR(context.Background(), ac, tk, cfg, dirs); err != nil || pr != 12 || url != "https://github.com/o/r/pull/12" {
		t.Fatalf("PublishedPR(recorded PR) = (%d, %q, %v)", pr, url, err)
	}
	if len(f.calls) != before {
		t.Fatalf("PublishedPR(recorded PR) made unexpected GitHub calls: %v", f.calls[before:])
	}
}
