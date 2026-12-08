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
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/app"
	"github.com/jkjamies/agy-sdlc/internal/platform/githubapp"
	"github.com/jkjamies/agy-sdlc/internal/platform/githubauth"
	"github.com/jkjamies/agy-sdlc/internal/platform/queue"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/publisher/publish"
	"github.com/jkjamies/agy-sdlc/internal/publisher/resolve"
)

// fakeGitHub is GitHub for one pull request, #7 in o/r: it answers the
// resolver's read of the pull request with pr, and records every call and
// the login it was made with.
type fakeGitHub struct {
	t        *testing.T
	mu       sync.Mutex
	pr       map[string]any // the pull request, as the resolver's query reads it
	calls    []string
	bodies   []string
	failOn   string // a call that gets a 502
	failBody string // a request body substring that gets a 502
	readied  bool   // the pull request has been ready before
	// noDrafts refuses to open drafts, as some repositories must.
	noDrafts bool
	// auths are the Authorization header each call was made with.
	auths map[string]string
	// posted are the comments that went up, in order.
	posted []string
	// forget leaves the agent's comments off the pull request it reads, as if
	// they had scrolled out of the recent ones.
	forget bool
	// pull is #7 as the REST API answers for it.
	pull    map[string]any
	openPRs []map[string]any
	// checks are the head's check runs and statuses, as the resolver's
	// query of them reads them: none, by default. checksRefused answers that
	// query as GitHub does an App without the permissions for it.
	checks        []any
	checksRefused bool
	// jobLogs maps "/repos/o/r/actions/jobs/<id>/logs" to raw log body or
	// redirect target (when jobLogStatus sets 302) for testing Actions job log
	// hydration.
	jobLogs      map[string]string
	jobLogStatus map[string]int
	// requiresCurrent is the base's ruleset requiring a branch to be current
	// before it merges, and protected its classic branch protection
	// requiring it. behindBy is how many commits HeadSHA trails BaseSHA on
	// the compare endpoint.
	requiresCurrent, protected bool
	behindBy                   int
	compareStatus              int
}

func (f *fakeGitHub) serve(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	call := r.Method + " " + r.URL.Path
	if r.URL.Path == "/graphql" {
		switch q := string(b); {
		case strings.Contains(q, "markPullRequestReadyForReview"):
			call += " ready"
		case strings.Contains(q, "convertPullRequestToDraft"):
			call += " draft"
		case strings.Contains(q, "resolveReviewThread"):
			call += " resolve"
		case strings.Contains(q, "reviewThreads"):
			call += " read"
		case strings.Contains(q, "statusCheckRollup"):
			call += " checks"
		default:
			call += " draft?"
		}
	}
	f.mu.Lock()
	f.calls, f.bodies = append(f.calls, call), append(f.bodies, string(b))
	if f.auths == nil {
		f.auths = map[string]string{}
	}
	f.auths[call] = r.Header.Get("Authorization")
	f.mu.Unlock()
	if f.failOn != "" && strings.Contains(call, f.failOn) {
		http.Error(w, `{"message":"no"}`, http.StatusBadGateway)
		return
	}
	if f.failBody != "" && strings.Contains(string(b), f.failBody) {
		http.Error(w, `{"message":"no"}`, http.StatusBadGateway)
		return
	}
	if call == "POST /repos/o/r/issues/7/labels" && f.pr != nil {
		// The label is on the pull request from now on.
		var l struct{ Labels []string }
		json.Unmarshal(b, &l)
		f.mu.Lock()
		labels := f.pr["labels"].(map[string]any)
		nodes, _ := labels["nodes"].([]any)
		for _, name := range l.Labels {
			nodes = append(nodes, map[string]any{"name": name})
		}
		labels["nodes"] = nodes
		f.mu.Unlock()
	}
	if call == "POST /repos/o/r/issues/7/comments" {
		var c struct{ Body string }
		json.Unmarshal(b, &c)
		f.mu.Lock()
		f.posted = append(f.posted, c.Body)
		f.mu.Unlock()
	}
	if call == "POST /repos/o/r/issues/7/comments" && f.pr != nil && !f.forget {
		// The agent's comment, posted as the owner, is on the pull request
		// from now on.
		var c struct{ Body string }
		json.Unmarshal(b, &c)
		f.mu.Lock()
		comments := f.pr["comments"].(map[string]any)
		nodes, _ := comments["nodes"].([]any)
		comments["nodes"] = append(nodes, map[string]any{"databaseId": 50 + len(nodes),
			"author": map[string]any{"login": "jkjamies", "__typename": "User"}, "body": c.Body,
			"createdAt": "2026-10-13T12:10:00Z", "updatedAt": "2026-10-13T12:10:00Z"})
		f.mu.Unlock()
	}
	reply := func(v any) { json.NewEncoder(w).Encode(v) }
	switch {
	case call == "GET /user/installations":
		reply(map[string]any{"installations": []any{map[string]any{"app_slug": "agy-sdlc-test"}}})
	case strings.HasPrefix(call, "GET /users/"):
		reply(map[string]any{"id": 1})
	case strings.HasSuffix(call, " read"):
		reply(map[string]any{"data": map[string]any{"repository": map[string]any{"pullRequest": f.pr}}})
	case strings.HasSuffix(call, " checks") && f.checksRefused:
		w.Write([]byte(`{"data":null,"errors":[{"type":"FORBIDDEN","message":"Resource not accessible by integration"}]}`))
	case strings.HasSuffix(call, " checks"):
		var rollup any
		if f.checks != nil {
			rollup = map[string]any{"contexts": map[string]any{"totalCount": len(f.checks), "nodes": f.checks}}
		}
		reply(map[string]any{"data": map[string]any{"repository": map[string]any{"object": map[string]any{"statusCheckRollup": rollup}}}})
	case strings.HasSuffix(call, " draft?"):
		readied := []any{}
		if f.readied {
			readied = append(readied, map[string]any{"__typename": "ReadyForReviewEvent"})
		}
		f.mu.Lock()
		id, isDraft, headRefOid := any("PR_kw"), any(true), any("")
		if f.pr != nil {
			id, isDraft, headRefOid = f.pr["id"], f.pr["isDraft"], f.pr["headRefOid"]
		}
		f.mu.Unlock()
		reply(map[string]any{"data": map[string]any{"repository": map[string]any{"pullRequest": map[string]any{
			"id": id, "isDraft": isDraft, "headRefOid": headRefOid, "readied": map[string]any{"nodes": readied}}}}})
	case strings.HasSuffix(call, " draft"):
		if f.noDrafts {
			w.Write([]byte(`{"data":null,"errors":[{"type":"UNPROCESSABLE","message":"Draft pull requests are not supported in this repository."}]}`))
			return
		}
		f.mu.Lock()
		if f.pr != nil {
			f.pr["isDraft"] = true
		}
		f.mu.Unlock()
		reply(map[string]any{"data": map[string]any{"convertPullRequestToDraft": map[string]any{"pullRequest": map[string]any{"isDraft": true}}}})
	case strings.HasSuffix(call, " ready"):
		f.mu.Lock()
		if f.pr != nil {
			f.pr["isDraft"] = false
		}
		f.mu.Unlock()
		reply(map[string]any{"data": map[string]any{"markPullRequestReadyForReview": map[string]any{"pullRequest": map[string]any{"isDraft": false}}}})
	case strings.HasSuffix(call, " resolve"):
		reply(map[string]any{"data": map[string]any{"resolveReviewThread": map[string]any{"thread": map[string]any{"isResolved": true}}}})
	case strings.HasPrefix(call, "GET /repos/o/r/actions/jobs/") && strings.HasSuffix(call, "/logs"):
		if code := f.jobLogStatus[r.URL.Path]; code != 0 {
			if code == http.StatusFound {
				http.Redirect(w, r, f.jobLogs[r.URL.Path], http.StatusFound)
				return
			}
			http.Error(w, `{"message":"job log error"}`, code)
			return
		}
		if body, ok := f.jobLogs[r.URL.Path]; ok {
			_, _ = w.Write([]byte(body))
			return
		}
		http.NotFound(w, r)
	case call == "GET /repos/o/r/rules/branches/main":
		rules := []any{map[string]any{"type": "deletion"}}
		if f.requiresCurrent {
			rules = append(rules, map[string]any{"type": "required_status_checks", "parameters": map[string]any{"strict_required_status_checks_policy": true}})
		}
		reply(rules)
	case call == "GET /repos/o/r/branches/main/protection" && f.protected:
		reply(map[string]any{"required_status_checks": map[string]any{"strict": true, "contexts": []any{"ci"}}})
	case call == "GET /repos/o/r/branches/main/protection":
		http.Error(w, `{"message":"Branch not protected"}`, http.StatusNotFound)
	case strings.HasPrefix(call, "GET /repos/o/r/compare/") && !strings.HasSuffix(call, "...main"):
		if f.compareStatus != 0 {
			http.Error(w, `{"message":"compare unavailable"}`, f.compareStatus)
			return
		}
		status := "identical"
		if f.behindBy > 0 {
			status = "behind"
		}
		reply(map[string]any{"status": status, "behind_by": f.behindBy})
	case call == "GET /repos/o/r/pulls":
		if f.openPRs != nil {
			reply(f.openPRs)
			return
		}
		w.Write([]byte(`[]`))
	case call == "GET /repos/o/r/pulls/7" && f.pull != nil:
		reply(f.pull)
	case call == "POST /repos/o/r/pulls":
		var open struct{ Draft bool }
		json.Unmarshal(b, &open)
		if open.Draft && f.noDrafts {
			http.Error(w, `{"message":"Validation Failed","errors":[{"resource":"PullRequest","code":"custom",`+
				`"message":"Draft pull requests are not supported in this repository."}]}`, http.StatusUnprocessableEntity)
			return
		}
		reply(map[string]any{"number": 7, "html_url": "https://github.com/o/r/pull/7", "draft": open.Draft})
	default:
		w.Write([]byte(`{}`))
	}
}

// writes are the calls that change something on GitHub, in order.
func (f *fakeGitHub) writes() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.calls {
		if strings.HasPrefix(c, "POST /repos/") || strings.HasPrefix(c, "PUT /repos/") || strings.HasSuffix(c, " ready") || strings.HasSuffix(c, " draft") || strings.HasPrefix(c, "DELETE ") {
			out = append(out, c)
		}
	}
	return out
}

// body is what the first call named call sent.
func (f *fakeGitHub) body(call string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i, c := range f.calls {
		if c == call {
			return f.bodies[i]
		}
	}
	return ""
}

// commentBodies are the comments that went up, in order.
func (f *fakeGitHub) commentBodies() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.posted...)
}

// draftOnGitHub is a draft the agent opened at sha, as the owner, with
// nothing to fix.
func draftOnGitHub(comments ...map[string]any) map[string]any {
	nodes := []any{}
	for _, c := range comments {
		nodes = append(nodes, c)
	}
	return map[string]any{
		"id": "PR_kw", "isDraft": true, "number": 7, "url": "https://github.com/o/r/pull/7", "title": "KW-1: Greet",
		"state": "OPEN", "headRefName": "agy/KW-1", "headRefOid": sha, "baseRefName": "main",
		"author": map[string]any{"login": "jkjamies", "__typename": "User"}, "body": publish.AgentMarker + "\nThe change.",
		"labels":        map[string]any{"nodes": []any{}},
		"timelineItems": map[string]any{"nodes": []any{}}, "readied": map[string]any{"nodes": []any{}},
		"reviews":       map[string]any{"nodes": []any{}},
		"commits":       map[string]any{"nodes": []any{map[string]any{"commit": map[string]any{"oid": sha, "message": "KW-1: Greet", "authoredDate": "2026-10-13T12:00:00Z"}}}},
		"comments":      map[string]any{"nodes": nodes},
		"reviewThreads": map[string]any{"totalCount": 0, "nodes": []any{}},
	}
}

// skipSummary is CodeRabbit's summary when it skips the pull request.
func skipSummary() map[string]any {
	return map[string]any{"databaseId": 9, "author": map[string]any{"login": "coderabbitai", "__typename": "Bot"},
		"body":      "<!-- This is an auto-generated comment: summarize by coderabbit.ai -->\n<!-- This is an auto-generated comment: skip review by coderabbit.ai -->\nReview skipped",
		"createdAt": "2026-10-13T12:01:00Z", "updatedAt": "2026-10-13T12:01:00Z"}
}

// reviewedSummary is CodeRabbit's summary after it reviewed sha, long ago.
func reviewedSummary() map[string]any {
	return map[string]any{"databaseId": 9, "author": map[string]any{"login": "coderabbitai", "__typename": "Bot"},
		"body": "<!-- This is an auto-generated comment: summarize by coderabbit.ai -->\n<!-- recent_review_start -->\n" +
			"Reviewing files that changed from the base of the PR and between 059e0a04e291ccd8917489a6fc3ef9ec6c647a0e and " + sha + ".\n" +
			"<!-- recent_review_end -->\n",
		"createdAt": "2026-10-13T12:01:00Z", "updatedAt": "2026-10-13T12:05:00Z"}
}

// askComment is the agent's request, long ago, that CodeRabbit review sha.
func askComment() map[string]any {
	return map[string]any{"databaseId": 10, "author": map[string]any{"login": "jkjamies", "__typename": "User"},
		"body": publish.AskCodeRabbit(sha), "createdAt": "2026-10-13T12:02:00Z", "updatedAt": "2026-10-13T12:02:00Z"}
}

// loginToken is the owner's access token in tests.
const loginToken = "ghu_test"

// planOn sets up the owner's login against f and returns PlanRound for #7.
func planOn(t *testing.T, f *fakeGitHub, bots ...string) (func() (Plan, error), Dirs) {
	t.Helper()
	ac, cfg, dirs := appOn(t, f, bots...)
	return func() (Plan, error) { return PlanRound(context.Background(), ac, cfg, dirs, 7) }, dirs
}

// appOn sets up the owner's login and the repo o/r against f, with a
// teammate to review.
func appOn(t *testing.T, f *fakeGitHub, bots ...string) (app.Config, repoconfig.Config, Dirs) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	// The owner's login, as agy-orchestrator login keeps it.
	login := filepath.Join(t.TempDir(), "github-user.json")
	tokens := githubauth.Tokens{Login: "jkjamies", ID: 69278911, Access: loginToken, AccessExpires: time.Now().Add(8 * time.Hour)}
	if err := (githubauth.Store{Path: login}).Save(tokens); err != nil {
		t.Fatal(err)
	}
	if bots == nil {
		bots = []string{"coderabbitai[bot]"}
	}
	ac := app.Config{ClientID: "Iv1.test", Login: login, Owner: "jkjamies", ReviewBots: bots, MaxRounds: 3,
		CapLabel: "needs-human", CommitAuthor: "bot", API: srv.URL, Web: srv.URL}
	cfg := repoconfig.Config{Name: "kw", CloneURL: "https://github.com/o/r.git", BaseBranch: "main", Checks: []repoconfig.Check{{Name: "test", Command: []string{"true"}}}, Reviewers: []string{"teammate"}}
	return ac, cfg, dirsFor(t)
}

// issued is when the orchestrator issued the run being published.
var issued = time.Date(2026, 10, 13, 12, 30, 0, 0, time.UTC)

// publishPushed publishes a new task whose change was already pushed, as
// rec records, so only the pull request is left to do.
func publishPushed(t *testing.T, f *fakeGitHub, rec Published) (Published, error) {
	t.Helper()
	rec.Commit, rec.Branch, rec.Issued = sha, "agy/KW-1", issued
	return publishOver(t, f, rec)
}

// publishOver publishes the result of a new task's run, issued at issued,
// over the record rec.
func publishOver(t *testing.T, f *fakeGitHub, rec Published) (Published, error) {
	t.Helper()
	ac, cfg, dirs := appOn(t, f)
	tk := task.Task{ID: "KW-1", Kind: task.KindNew, Repo: "kw", BaseRef: "main", Ticket: task.Ticket{Source: "jira", Key: "KW-1", Title: "Greet"}, Issued: issued}
	writeResult(t, dirs.out(tk.ID), task.Result{TaskID: tk.ID, Outcome: task.ReadyForPR, AgentSummary: "greeted",
		BaseSHA: sha, Patch: "change.patch"})
	if err := os.MkdirAll(filepath.Dir(dirs.record(tk.ID)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(dirs.record(tk.ID), rec); err != nil {
		t.Fatal(err)
	}
	return Publish(context.Background(), ac, tk, cfg, dirs)
}

// publishFix publishes a fix round's run, issued at issued, that needed a
// person, over the record rec.
func publishFix(t *testing.T, f *fakeGitHub, rec Published) (Published, error) {
	t.Helper()
	ac, cfg, dirs := appOn(t, f)
	pr, d := decision()
	tk := resolveTask(app.Config{Owner: "jkjamies", ReviewBots: []string{"coderabbitai[bot]"}}, cfg, pr, d)
	tk.Issued = issued
	if err := os.MkdirAll(filepath.Dir(dirs.record(tk.ID)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(dirs.record(tk.ID), rec); err != nil {
		t.Fatal(err)
	}
	writeResult(t, dirs.out(tk.ID), task.Result{TaskID: tk.ID, Outcome: task.NeedsHuman, Reason: "the ask is unclear"})
	return Publish(context.Background(), ac, tk, cfg, dirs)
}

func TestANewPullRequestOpensAsADraft(t *testing.T) {
	t.Parallel()
	f := &fakeGitHub{t: t}
	p, err := publishPushed(t, f, Published{})
	if err != nil || p.PR != 7 || !p.Draft || !p.Labeled || p.ReviewRequested {
		t.Fatalf("Publish() = %+v, %v", p, err)
	}
	want := "POST /repos/o/r/pulls|POST /repos/o/r/issues/7/labels"
	if got := strings.Join(f.writes(), "|"); got != want {
		t.Fatalf("writes = %v, want %v: it opens a draft, labels it, and asks for no review yet", got, want)
	}
	if !strings.Contains(f.body("POST /repos/o/r/pulls"), `"draft":true`) {
		t.Fatalf("opened %s", f.body("POST /repos/o/r/pulls"))
	}
	if label := f.body("POST /repos/o/r/issues/7/labels"); !strings.Contains(label, `["`+publish.AgentLabel+`"]`) {
		t.Fatalf("labeled %s", label)
	}
}

func TestALabelThatFailedIsPutOnByTheNextPass(t *testing.T) {
	t.Parallel()
	f := &fakeGitHub{t: t, failOn: "/issues/7/labels"}
	p, err := publishPushed(t, f, Published{})
	if err == nil || p.PR != 7 || p.Labeled {
		t.Fatalf("Publish() = %+v, %v; the label is a step of its own", p, err)
	}
	f = &fakeGitHub{t: t}
	if p, err = publishPushed(t, f, p); err != nil || !p.Labeled {
		t.Fatalf("Publish() = %+v, %v", p, err)
	}
	if w := f.writes(); len(w) != 1 || w[0] != "POST /repos/o/r/issues/7/labels" {
		t.Fatalf("writes = %v; it labels the draft it opened, and opens no other", w)
	}
}

func TestWithoutDraftsANewPullRequestAsksForReviewAtOnce(t *testing.T) {
	t.Parallel()
	f := &fakeGitHub{t: t, noDrafts: true}
	p, err := publishPushed(t, f, Published{})
	if err != nil || p.PR != 7 || p.Draft || !p.ReviewRequested {
		t.Fatalf("Publish() = %+v, %v", p, err)
	}
	want := "POST /repos/o/r/pulls|POST /repos/o/r/pulls|POST /repos/o/r/issues/7/labels|POST /repos/o/r/pulls/7/requested_reviewers"
	if got := strings.Join(f.writes(), "|"); got != want {
		t.Fatalf("writes = %v, want %v", got, want)
	}
	if asked := f.body("POST /repos/o/r/pulls/7/requested_reviewers"); !strings.Contains(asked, `"reviewers":["teammate"]`) {
		t.Fatalf("asked %s; the repository's reviewers review it", asked)
	}
}

func TestARetryAsksForReviewOfAPullRequestOpenedReady(t *testing.T) {
	t.Parallel()
	// Opened ready, as where a repository can't have drafts, and the
	// publisher stopped before labelling it and asking for review.
	f := &fakeGitHub{t: t}
	p, err := publishPushed(t, f, Published{PR: 7, URL: "https://github.com/o/r/pull/7"})
	if err != nil || !p.Labeled || !p.ReviewRequested {
		t.Fatalf("Publish() = %+v, %v", p, err)
	}
	want := "POST /repos/o/r/issues/7/labels|POST /repos/o/r/pulls/7/requested_reviewers"
	if got := strings.Join(f.writes(), "|"); got != want {
		t.Fatalf("writes = %v, want %v: it does only what it missed", got, want)
	}
}

func TestARecordWithoutItsRunStartsOver(t *testing.T) {
	t.Parallel()
	// A record names the run it publishes; one that names none is not this
	// run's, and nothing in it counts.
	f := &fakeGitHub{t: t}
	_, err := publishOver(t, f, Published{Commit: sha, Branch: "agy/KW-1"})
	if w := f.writes(); len(w) != 0 {
		t.Fatalf("writes = %v; a record naming no run is not this run's", w)
	}
	if err == nil || !strings.Contains(err.Error(), "which is not on main") {
		t.Fatalf("Publish() = %v; want it started over, from checking this run's change", err)
	}
}

func TestALaterRunIsNotPublishedWithTheEarlierRunsCommit(t *testing.T) {
	t.Parallel()
	// An earlier run of the task pushed, and its pull request never opened.
	// The owner retried the ticket, and this is the new run.
	f := &fakeGitHub{t: t}
	_, err := publishOver(t, f, Published{Commit: sha, Branch: "agy/KW-1", Issued: issued.Add(-time.Hour)})
	if w := f.writes(); len(w) != 0 {
		t.Fatalf("writes = %v; the earlier run's commit is not this run's change", w)
	}
	// It starts over, from checking this run's change. The fake GitHub
	// doesn't place it on main, which stops it before the push.
	if err == nil || !strings.Contains(err.Error(), "which is not on main") {
		t.Fatalf("Publish() = %v", err)
	}
}

func TestAFixRoundPlannedAgainAfterAHandoffIsPublished(t *testing.T) {
	t.Parallel()
	// The round needed a person and pushed nothing, so after the owner's
	// review the round is planned again under the same task ID.
	f := &fakeGitHub{t: t}
	p, err := publishFix(t, f, Published{PR: 7, HandedOff: true, Issued: issued.Add(-time.Hour)})
	if err != nil || !p.HandedOff || !p.Issued.Equal(issued) {
		t.Fatalf("Publish() = %+v, %v; the earlier run's handoff doesn't make this run published", p, err)
	}
	if c := f.commentBodies(); len(c) != 1 || !strings.Contains(c[0], "the ask is unclear") {
		t.Fatalf("comments = %q", c)
	}
}

func TestAFixRoundThatChangedNothingIsAnsweredWithoutAPush(t *testing.T) {
	t.Parallel()
	f := &fakeGitHub{t: t}
	ac, cfg, dirs := appOn(t, f)
	pr, d := decision()
	tk := resolveTask(ac, cfg, pr, d)
	tk.Issued = issued
	writeResult(t, dirs.out(tk.ID), task.Result{TaskID: tk.ID, Outcome: task.ReadyForPR,
		Reason:  "the agent answered every thread without changing anything",
		Threads: []task.ThreadOutcome{{ID: "T1", Verdict: task.VerdictInvalid, Note: "'feed' is the correct spelling"}}})
	p, err := Publish(context.Background(), ac, tk, cfg, dirs)
	if err != nil || p.Commit != "" || !p.Answered || p.HandedOff {
		t.Fatalf("Publish() = %+v, %v", p, err)
	}
	if w := f.writes(); len(w) != 1 || w[0] != "POST /repos/o/r/pulls/7/comments/41/replies" {
		t.Fatalf("writes = %v; one reply, and no push or handoff", w)
	}
	if _, err := Publish(context.Background(), ac, tk, cfg, dirs); !errors.Is(err, ErrAlreadyPublished) {
		t.Fatalf("Publish() again = %v", err)
	}
}

func TestAnEarlierRunsRecordIsDroppedBeforeItIsChecked(t *testing.T) {
	t.Parallel()
	// The earlier run answered a thread this run's plan doesn't have.
	f := &fakeGitHub{t: t}
	p, err := publishFix(t, f, Published{PR: 7, Commit: sha, Branch: "agy/KW-1", Replied: []string{"T9"}, Issued: issued.Add(-time.Hour)})
	if err != nil || !p.HandedOff {
		t.Fatalf("Publish() = %+v, %v; what an earlier run did can't stop this one", p, err)
	}
}

func TestOnlyTheTaskSaysWhichRunARecordIsFor(t *testing.T) {
	t.Parallel()
	// The worker wrote the result, so nothing in it, such as when it says
	// it finished, can start a done record over.
	f := &fakeGitHub{t: t}
	ac, cfg, dirs := appOn(t, f)
	tk := task.Task{ID: "KW-1", Kind: task.KindNew, Repo: "kw", BaseRef: "main", Ticket: task.Ticket{Source: "jira", Key: "KW-1", Title: "Greet"}, Issued: issued}
	writeResult(t, dirs.out(tk.ID), task.Result{TaskID: tk.ID, Outcome: task.ReadyForPR, BaseSHA: sha, Patch: "change.patch",
		FinishedAt: issued.Add(48 * time.Hour)})
	os.MkdirAll(filepath.Dir(dirs.record(tk.ID)), 0o700)
	done := Published{Commit: sha, Branch: "agy/KW-1", PR: 7, URL: "https://github.com/o/r/pull/7", Draft: true, Labeled: true, Issued: issued}
	if err := writeJSON(dirs.record(tk.ID), done); err != nil {
		t.Fatal(err)
	}
	if _, err := Publish(context.Background(), ac, tk, cfg, dirs); !errors.Is(err, ErrAlreadyPublished) || len(f.writes()) != 0 {
		t.Fatalf("Publish() = %v, writes = %v", err, f.writes())
	}
}

func TestAPlannedRoundSaysWhenItWasIssued(t *testing.T) {
	t.Parallel()
	comment := map[string]any{"databaseId": 41, "author": map[string]any{"login": "jkjamies", "__typename": "User"},
		"body": "rename this", "createdAt": "2026-10-13T12:03:00Z", "updatedAt": "2026-10-13T12:03:00Z"}
	pr := draftOnGitHub()
	pr["isDraft"] = false
	pr["reviewThreads"] = map[string]any{"totalCount": 1, "nodes": []any{map[string]any{
		"id": "PRRT_x", "isResolved": false, "path": "a.ts", "line": 3,
		"first": map[string]any{"nodes": []any{comment}}, "recent": map[string]any{"nodes": []any{comment}},
	}}}
	plan, _ := planOn(t, &fakeGitHub{t: t, pr: pr})
	before := time.Now()
	p, err := plan()
	if err != nil || p.Task == nil || p.Task.Issued.Before(before) {
		t.Fatalf("PlanRound() = %+v, %v; each round it plans is a run of its own", p, err)
	}
}

func TestADraftCodeRabbitReviewedGoesReady(t *testing.T) {
	t.Parallel()
	f := &fakeGitHub{t: t, pr: draftOnGitHub(reviewedSummary())}
	plan, _ := planOn(t, f)
	p, err := plan()
	if err != nil || !p.Promoted || p.Task != nil || p.HandedOff {
		t.Fatalf("PlanRound() = %+v, %v", p, err)
	}
	want := "POST /repos/o/r/pulls/7/requested_reviewers|POST /repos/o/r/issues/7/comments|POST /graphql ready"
	if got := strings.Join(f.writes(), "|"); got != want {
		t.Fatalf("writes = %v, want %v: the reviewers are asked, and told why, before the draft goes ready, last", got, want)
	}
	if asked := f.body("POST /repos/o/r/pulls/7/requested_reviewers"); !strings.Contains(asked, `"reviewers":["teammate"]`) {
		t.Fatalf("asked %s", asked)
	}
	if notes := f.commentBodies(); len(notes) != 1 || !strings.HasPrefix(notes[0], publish.ReadyMarker(sha)) || !strings.Contains(notes[0], "reviewed 0123456") {
		t.Fatalf("notes = %q", notes)
	}
}

// checkRun is a check run of the head, as the resolver's query reads one.
func checkRun(name, status, conclusion, by string) map[string]any {
	return map[string]any{"__typename": "CheckRun", "name": name, "status": status, "conclusion": conclusion,
		"detailsUrl": "https://github.com/o/r/actions/runs/1", "checkSuite": map[string]any{"app": map[string]any{"slug": by}}}
}

func TestADraftWaitsForItsChecksToFinish(t *testing.T) {
	t.Parallel()
	running := checkRun("e2e", "IN_PROGRESS", "", "github-actions")
	f := &fakeGitHub{t: t, pr: draftOnGitHub(reviewedSummary()), checks: []any{checkRun("test", "COMPLETED", "SUCCESS", "github-actions"), running}}
	ac, cfg, dirs := appOn(t, f)
	p, err := PlanRound(context.Background(), ac, cfg, dirs, 7)
	if err != nil || p.Promoted || !strings.Contains(p.Reason, "waiting for its checks on 0123456 to finish: e2e") || len(f.writes()) != 0 {
		t.Fatalf("PlanRound() = %+v, %v, writes %v; CodeRabbit is done, and e2e still runs", p, err, f.writes())
	}
	// A check the repo config ignores holds nothing back, nor does
	// CodeRabbit's own, whose review the draft waits for in its own way.
	f.checks = []any{running, map[string]any{"__typename": "StatusContext", "context": "CodeRabbit", "state": "PENDING",
		"creator": map[string]any{"login": "coderabbitai"}}}
	cfg.IgnoreChecks = []string{"E2E"}
	if p, err := PlanRound(context.Background(), ac, cfg, dirs, 7); err != nil || !p.Promoted {
		t.Fatalf("PlanRound() = %+v, %v; an ignored check and CodeRabbit's own hold nothing back", p, err)
	}
}

func TestADraftGoesReadyWithItsChecksStillRunningAfterItsWait(t *testing.T) {
	t.Parallel()
	f := &fakeGitHub{t: t, pr: draftOnGitHub(reviewedSummary()), checks: []any{checkRun("e2e", "QUEUED", "", "github-actions")}}
	plan, dirs := planOn(t, f)
	if err := os.MkdirAll(filepath.Dir(dirs.pr("kw", 7)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(dirs.pr("kw", 7), prRecord{HeadSHA: sha, At: time.Now().Add(-checkGrace - time.Minute)}); err != nil {
		t.Fatal(err)
	}
	p, err := plan()
	if err != nil || !p.Promoted {
		t.Fatalf("PlanRound() = %+v, %v; the wait counts from when the head was first seen", p, err)
	}
	if notes := f.commentBodies(); len(notes) != 1 || !strings.Contains(notes[0], "Checks still running after 60 minutes: e2e.") {
		t.Fatalf("notes = %q", notes)
	}
}

func TestADraftWhoseChecksCantBeReadIsDecidedWithoutThem(t *testing.T) {
	t.Parallel()
	// The App lacks the permissions for them, as one made before they were
	// read does.
	f := &fakeGitHub{t: t, pr: draftOnGitHub(reviewedSummary()), checks: []any{checkRun("e2e", "IN_PROGRESS", "", "github-actions")}, checksRefused: true}
	plan, _ := planOn(t, f)
	if p, err := plan(); err != nil || !p.Promoted {
		t.Fatalf("PlanRound() = %+v, %v", p, err)
	}
	// Any other failure to read them fails the pass, which tries again.
	f = &fakeGitHub{t: t, pr: draftOnGitHub(reviewedSummary()), failOn: " checks"}
	plan, _ = planOn(t, f)
	if p, err := plan(); err == nil || p.Promoted || len(f.writes()) != 0 {
		t.Fatalf("PlanRound() = %+v, %v, writes %v", p, err, f.writes())
	}
}

func TestAFailingCheckIsTakenUpOncePerHead(t *testing.T) {
	t.Parallel()
	ready := func() map[string]any {
		pr := draftOnGitHub()
		pr["isDraft"] = false
		return pr
	}
	failed := checkRun("e2e", "COMPLETED", "FAILURE", "github-actions")
	failed["title"], failed["summary"] = "1 test failed", "TestGreet"
	f := &fakeGitHub{t: t, pr: ready(), checks: []any{failed, checkRun("lint", "COMPLETED", "SUCCESS", "github-actions")}}
	plan, dirs := planOn(t, f)
	p, err := plan()
	if err != nil || p.Task == nil || len(p.Task.PR.Threads) != 0 || p.Reason != "failing checks: e2e" {
		t.Fatalf("PlanRound() = %+v, %v", p, err)
	}
	if c := p.Task.PR.Checks; len(c) != 1 || c[0] != (task.Check{ID: "C1", Name: "e2e", Summary: "1 test failed\nTestGreet"}) {
		t.Fatalf("the task's checks = %+v", c)
	}
	// Once answered on this head, by the publisher's record, it isn't again.
	if err := setAnswered(dirs.pr("kw", 7), sha, []string{"e2e"}); err != nil {
		t.Fatal(err)
	}
	if p, err := plan(); err != nil || p.Task != nil {
		t.Fatalf("PlanRound() of a check answered on its head = %+v, %v", p, err)
	}
	// Nor by the agent's comment, with the record lost.
	f2 := &fakeGitHub{t: t, pr: ready(), checks: []any{failed}}
	plan2, _ := planOn(t, f2)
	answered := map[string]any{"databaseId": 30, "author": map[string]any{"login": "jkjamies", "__typename": "User"},
		"body":      publish.ChecksReply(sha, "", []publish.CheckAnswer{{Name: "e2e", Verdict: task.VerdictInvalid, Note: "flaky"}}),
		"createdAt": "2026-10-13T12:20:00Z", "updatedAt": "2026-10-13T12:20:00Z"}
	f2.pr["comments"] = map[string]any{"nodes": []any{answered}}
	if p, err := plan2(); err != nil || p.Task != nil {
		t.Fatalf("PlanRound() of a check the agent's comment answered = %+v, %v", p, err)
	}
	// An answer on another head counts for nothing on this one.
	f3 := &fakeGitHub{t: t, pr: ready(), checks: []any{failed}}
	plan3, dirs3 := planOn(t, f3)
	if err := os.MkdirAll(filepath.Dir(dirs3.pr("kw", 7)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writePRRecord(dirs3.pr("kw", 7), prRecord{HeadSHA: strings.Repeat("b", 40), At: time.Now(), Answered: []string{"e2e"}}); err != nil {
		t.Fatal(err)
	}
	if p, err := plan3(); err != nil || p.Task == nil {
		t.Fatalf("PlanRound() with an answer of another head = %+v, %v", p, err)
	}
	// The repo config can ignore it.
	f4 := &fakeGitHub{t: t, pr: ready(), checks: []any{failed}}
	ac, cfg, dirs4 := appOn(t, f4)
	cfg.IgnoreChecks = []string{"e2e"}
	if p, err := PlanRound(context.Background(), ac, cfg, dirs4, 7); err != nil || p.Task != nil {
		t.Fatalf("PlanRound() of an ignored check = %+v, %v", p, err)
	}
}

func setBaseSHA(pr map[string]any, oid string) {
	pr["baseRefOid"] = strings.Repeat("f", 40)
	pr["baseRef"] = map[string]any{"target": map[string]any{"oid": oid}}
}

func TestBehindBaseSyncGatesAndWatermarks(t *testing.T) {
	t.Parallel()
	baseSHA := strings.Repeat("a", 40)
	nextBase := strings.Repeat("b", 40)
	mergedHead := strings.Repeat("c", 40)

	// Unapproved ready PRs stay quiet when behind main, even on strict repos.
	behindReady := func() map[string]any {
		pr := draftOnGitHub()
		pr["isDraft"], pr["mergeable"], pr["mergeStateStatus"] = false, "MERGEABLE", "BEHIND"
		setBaseSHA(pr, baseSHA)
		return pr
	}
	for _, f := range []*fakeGitHub{
		{t: t, pr: behindReady()},
		{t: t, pr: behindReady(), protected: true},
		{t: t, pr: behindReady(), requiresCurrent: true},
	} {
		plan, _ := planOn(t, f)
		if p, err := plan(); err != nil || p.Task != nil || len(f.writes()) != 0 {
			t.Fatalf("unapproved behind ready PR = %+v, %v, writes %v", p, err, f.writes())
		}
	}

	// Explicit --sync on an unapproved behind ready PR plans a pure base sync.
	fSync := &fakeGitHub{t: t, pr: behindReady()}
	acSync, cfgSync, dirsSync := appOn(t, fSync)
	pSync, err := PlanRoundWith(context.Background(), acSync, cfgSync, dirsSync, 7, RoundOptions{Sync: true})
	if err != nil || pSync.Task == nil || pSync.Task.PR.BaseSHA != baseSHA {
		t.Fatalf("PlanRoundWith(Sync: true) = %+v, %v", pSync, err)
	}

	// Gate A: a reviewed draft behind main runs one base sync before promotion;
	// once CleanMergeHead is recorded, it promotes without asking CodeRabbit
	// again or chasing another commit on main.
	draft := draftOnGitHub(reviewedSummary())
	draft["mergeable"], draft["mergeStateStatus"] = "MERGEABLE", "DRAFT"
	setBaseSHA(draft, baseSHA)
	fDraft := &fakeGitHub{t: t, pr: draft, behindBy: 2}
	planDraft, dirsDraft := planOn(t, fDraft)
	pGateA, err := planDraft()
	if err != nil || pGateA.Task == nil || pGateA.Task.PR.BaseSHA != baseSHA || pGateA.Promoted {
		t.Fatalf("Gate A PlanRound() = %+v, %v", pGateA, err)
	}
	if err := finishSyncRecord(dirsDraft.pr("kw", 7), *pGateA.Task, task.Result{MergeParent: baseSHA, CleanMerge: true}, mergedHead, true); err != nil {
		t.Fatal(err)
	}
	draft["headRefOid"] = mergedHead
	setBaseSHA(draft, nextBase)
	pPromote, err := planDraft()
	if err != nil || !pPromote.Promoted || pPromote.Asked || pPromote.Task != nil {
		t.Fatalf("Gate A promotion after clean merge = %+v, %v", pPromote, err)
	}

	// Unverified worker CleanMerge claims or non-Gate-A draft syncs never set
	// CleanMergeHead, so an unreviewed draft still asks/waits for CodeRabbit.
	unverifiedDraft := draftOnGitHub(reviewedSummary())
	unverifiedDraft["mergeable"], unverifiedDraft["mergeStateStatus"] = "MERGEABLE", "DRAFT"
	setBaseSHA(unverifiedDraft, baseSHA)
	fUnverified := &fakeGitHub{t: t, pr: unverifiedDraft, behindBy: 1}
	planUnverified, dirsUnverified := planOn(t, fUnverified)
	pUnverified, err := planUnverified()
	if err != nil || pUnverified.Task == nil {
		t.Fatalf("Gate A unverified PlanRound() = %+v, %v", pUnverified, err)
	}
	if err := finishSyncRecord(dirsUnverified.pr("kw", 7), *pUnverified.Task, task.Result{MergeParent: baseSHA, CleanMerge: true}, mergedHead, false); err != nil {
		t.Fatal(err)
	}
	if rec, _ := readPRRecord(dirsUnverified.pr("kw", 7)); rec.CleanMergeHead != "" {
		t.Fatalf("unverified CleanMerge set CleanMergeHead = %q", rec.CleanMergeHead)
	}

	// Gate A after Grace expired without a completed CodeRabbit review sets
	// DraftSynced without setting CleanMergeHead, so the synced head asks CodeRabbit.
	timedOutDraft := draftOnGitHub(askComment())
	timedOutDraft["mergeable"], timedOutDraft["mergeStateStatus"] = "MERGEABLE", "DRAFT"
	setBaseSHA(timedOutDraft, baseSHA)
	fTimedOut := &fakeGitHub{t: t, pr: timedOutDraft, behindBy: 1}
	planTimedOut, dirsTimedOut := planOn(t, fTimedOut)
	prTimedOutPath := dirsTimedOut.pr("kw", 7)
	if err := os.MkdirAll(filepath.Dir(prTimedOutPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writePRRecord(prTimedOutPath, prRecord{HeadSHA: sha, At: time.Now().Add(-reviewGrace - time.Minute)}); err != nil {
		t.Fatal(err)
	}
	pTimedOut, err := planTimedOut()
	if err != nil || pTimedOut.Task == nil {
		t.Fatalf("Gate A timed-out unreviewed draft PlanRound() = %+v, %v", pTimedOut, err)
	}
	if err := finishSyncRecord(prTimedOutPath, *pTimedOut.Task, task.Result{MergeParent: baseSHA, CleanMerge: true}, mergedHead, true); err != nil {
		t.Fatal(err)
	}
	if rec, _ := readPRRecord(prTimedOutPath); !rec.DraftSynced || rec.CleanMergeHead != "" {
		t.Fatalf("timed-out unreviewed Gate A sync record = %+v; want DraftSynced=true and empty CleanMergeHead", rec)
	}
	timedOutDraft["headRefOid"] = mergedHead
	setBaseSHA(timedOutDraft, nextBase)
	if pAfterTimeout, err := planTimedOut(); err != nil || !pAfterTimeout.Asked || pAfterTimeout.Promoted {
		t.Fatalf("synced head after unreviewed Gate A = %+v, %v; want Ask rather than promote", pAfterTimeout, err)
	}

	earlyDraft := draftOnGitHub(skipSummary())
	earlyDraft["mergeable"], earlyDraft["mergeStateStatus"] = "MERGEABLE", "DRAFT"
	setBaseSHA(earlyDraft, baseSHA)
	fEarly := &fakeGitHub{t: t, pr: earlyDraft, behindBy: 1}
	acEarly, cfgEarly, dirsEarly := appOn(t, fEarly)
	pEarly, err := PlanRoundWith(context.Background(), acEarly, cfgEarly, dirsEarly, 7, RoundOptions{Sync: true})
	if err != nil || pEarly.Task == nil {
		t.Fatalf("early draft --sync PlanRoundWith = %+v, %v", pEarly, err)
	}
	if err := finishSyncRecord(dirsEarly.pr("kw", 7), *pEarly.Task, task.Result{MergeParent: baseSHA, CleanMerge: true}, mergedHead, true); err != nil {
		t.Fatal(err)
	}
	if rec, _ := readPRRecord(dirsEarly.pr("kw", 7)); rec.CleanMergeHead != "" {
		t.Fatalf("non-Gate-A draft sync set CleanMergeHead = %q", rec.CleanMergeHead)
	}
	earlyDraft["headRefOid"] = mergedHead
	setBaseSHA(earlyDraft, nextBase)
	pAfterEarly, err := PlanRound(context.Background(), acEarly, cfgEarly, dirsEarly, 7)
	if err != nil || !pAfterEarly.Asked || pAfterEarly.Promoted {
		t.Fatalf("unreviewed draft after --sync = %+v, %v; want Ask rather than promote", pAfterEarly, err)
	}

	// Gate C + /sync watermarks: an approved ready PR syncs once per approval,
	// and an owner /sync comment syncs once per comment ID.
	approved := behindReady()
	approved["reviewDecision"] = "APPROVED"
	approved["reviews"] = map[string]any{"nodes": []any{map[string]any{
		"author": map[string]any{"login": "teammate", "__typename": "User"},
		"state":  "APPROVED", "submittedAt": "2026-10-13T12:08:00Z", "commit": map[string]any{"oid": sha},
	}}}
	fGateC := &fakeGitHub{t: t, pr: approved}
	planGateC, dirsGateC := planOn(t, fGateC)
	pGateC, err := planGateC()
	if err != nil || pGateC.Task == nil || pGateC.Task.PR.BaseSHA != baseSHA {
		t.Fatalf("Gate C PlanRound() = %+v, %v", pGateC, err)
	}
	if err := finishSyncRecord(dirsGateC.pr("kw", 7), *pGateC.Task, task.Result{MergeParent: baseSHA, CleanMerge: true}, mergedHead, true); err != nil {
		t.Fatal(err)
	}
	// Simulate the Gate C merge commit landing at 12:25:00Z, after an owner /sync
	// comment posted at 12:20:00Z while the pure sync was in flight.
	approved["commits"] = map[string]any{"nodes": []any{map[string]any{"commit": map[string]any{
		"oid": mergedHead, "message": "KW-1: sync main\n\nAgy-Sync: 1", "authoredDate": "2026-10-13T12:25:00Z",
	}}}}
	approved["headRefOid"] = mergedHead
	setBaseSHA(approved, nextBase)
	if pAgain, err := planGateC(); err != nil || pAgain.Task != nil {
		t.Fatalf("Gate C non-strict after syncing approval = %+v, %v", pAgain, err)
	}
	approved["comments"] = map[string]any{"nodes": []any{map[string]any{
		"databaseId": 77, "author": map[string]any{"login": "jkjamies", "__typename": "User"},
		"body": "/sync", "createdAt": "2026-10-13T12:20:00Z", "updatedAt": "2026-10-13T12:20:00Z",
	}}}
	pSlash, err := planGateC()
	if err != nil || pSlash.Task == nil || pSlash.Task.PR.BaseSHA != nextBase {
		t.Fatalf("/sync PlanRound() = %+v, %v", pSlash, err)
	}
	thirdHead := strings.Repeat("d", 40)
	thirdBase := strings.Repeat("e", 40)
	if err := finishSyncRecord(dirsGateC.pr("kw", 7), *pSlash.Task, task.Result{MergeParent: nextBase}, thirdHead, false); err != nil {
		t.Fatal(err)
	}
	approved["headRefOid"] = thirdHead
	setBaseSHA(approved, thirdBase)
	if pHandled, err := planGateC(); err != nil || pHandled.Task != nil {
		t.Fatalf("after /sync recorded = %+v, %v", pHandled, err)
	}

	// Three consecutive base-sync failures on the same (HeadSHA, BaseSHA) hand off.
	fFail := &fakeGitHub{t: t, pr: behindReady()}
	acFail, cfgFail, dirsFail := appOn(t, fFail)
	for minute := 1; minute <= 3; minute++ {
		pf, err := PlanRoundWith(context.Background(), acFail, cfgFail, dirsFail, 7, RoundOptions{Sync: true})
		if err != nil || pf.Task == nil {
			t.Fatalf("attempt %d PlanRoundWith = %+v, %v", minute, pf, err)
		}
		writeResult(t, dirsFail.out(pf.Task.ID), task.Result{
			TaskID: pf.Task.ID, Outcome: task.Failed, Reason: "merge check failed",
			FinishedAt: time.Now().Add(time.Duration(minute) * time.Minute),
		})
	}
	pf, err := PlanRoundWith(context.Background(), acFail, cfgFail, dirsFail, 7, RoundOptions{Sync: true})
	if err != nil || !pf.HandedOff || !strings.Contains(pf.Reason, "Base sync 1 failed 3 times") {
		t.Fatalf("4th pass after 3 sync failures = %+v, %v", pf, err)
	}

	// Gate A draft sync after 3 failures and an owner review lifting CapLabel sets
	// Unlabel=true, clears the prior 3 failures, removes needs-human, and plans the sync.
	cappedDraft := draftOnGitHub(reviewedSummary())
	cappedDraft["mergeable"], cappedDraft["mergeStateStatus"] = "MERGEABLE", "DRAFT"
	setBaseSHA(cappedDraft, baseSHA)
	fCappedDraft := &fakeGitHub{t: t, pr: cappedDraft, behindBy: 1}
	planCappedDraft, dirsCappedDraft := planOn(t, fCappedDraft)
	for minute := 1; minute <= 3; minute++ {
		pd, err := planCappedDraft()
		if err != nil || pd.Task == nil {
			t.Fatalf("Gate A fail attempt %d = %+v, %v", minute, pd, err)
		}
		writeResult(t, dirsCappedDraft.out(pd.Task.ID), task.Result{
			TaskID: pd.Task.ID, Outcome: task.Failed, Reason: "draft sync failed",
			FinishedAt: time.Now().Add(time.Duration(minute) * time.Minute),
		})
	}
	pdCap, err := planCappedDraft()
	if err != nil || !pdCap.HandedOff || !strings.Contains(pdCap.Reason, "Base sync 1 failed 3 times") {
		t.Fatalf("Gate A 4th pass after 3 failures = %+v, %v", pdCap, err)
	}
	cappedDraft["isDraft"] = true
	cappedDraft["labels"] = map[string]any{"nodes": []any{map[string]any{"name": "needs-human"}}}
	cappedDraft["timelineItems"] = map[string]any{"nodes": []any{map[string]any{
		"createdAt": "2026-10-13T12:10:00Z", "label": map[string]any{"name": "needs-human"},
	}}}
	cappedDraft["reviews"] = map[string]any{"nodes": []any{map[string]any{
		"author": map[string]any{"login": "jkjamies", "__typename": "User"},
		"state":  "COMMENTED", "body": "retry sync", "submittedAt": "2026-10-13T12:15:00Z", "commit": map[string]any{"oid": sha},
	}}}
	fCappedDraft.calls = nil
	pdUnlabeled, err := planCappedDraft()
	if err != nil || pdUnlabeled.Task == nil || !pdUnlabeled.Decision.Unlabel || pdUnlabeled.HandedOff {
		t.Fatalf("Gate A after owner review lifts cap = %+v, %v; want Task planned and Unlabel=true", pdUnlabeled, err)
	}
	if !strings.Contains(strings.Join(fCappedDraft.writes(), "\n"), "DELETE /repos/o/r/issues/7/labels/needs-human") {
		t.Fatalf("expected DELETE needs-human label on Gate A unlabel, got writes: %v", fCappedDraft.writes())
	}

	// Fix rounds carrying review threads do NOT reset their failure count when BaseSHA advances.
	threadComment := map[string]any{"databaseId": 91, "author": map[string]any{"login": "jkjamies", "__typename": "User"},
		"body": "fix this", "createdAt": "2026-10-13T12:03:00Z", "updatedAt": "2026-10-13T12:03:00Z"}
	piggy := behindReady()
	piggy["reviewThreads"] = map[string]any{"totalCount": 1, "nodes": []any{map[string]any{
		"id": "PRRT_p", "isResolved": false, "path": "a.ts", "line": 3,
		"first": map[string]any{"nodes": []any{threadComment}}, "recent": map[string]any{"nodes": []any{threadComment}},
	}}}
	fPiggy := &fakeGitHub{t: t, pr: piggy, behindBy: 1}
	planPiggy, dirsPiggy := planOn(t, fPiggy)
	for i, b := range []string{baseSHA, nextBase, thirdBase} {
		setBaseSHA(piggy, b)
		pp, err := planPiggy()
		if err != nil || pp.Task == nil || pp.Task.PR.BaseSHA != b {
			t.Fatalf("piggyback attempt %d = %+v, %v", i+1, pp, err)
		}
		writeResult(t, dirsPiggy.out(pp.Task.ID), task.Result{
			TaskID: pp.Task.ID, Outcome: task.Failed, Reason: "thread fix failed",
			FinishedAt: time.Now().Add(time.Duration(i+1) * time.Minute),
		})
	}
	setBaseSHA(piggy, strings.Repeat("9", 40))
	pp, err := planPiggy()
	if err != nil || !pp.HandedOff || !strings.Contains(pp.Reason, "Fix round 1 failed 3 times") {
		t.Fatalf("4th pass after 3 piggybacked thread failures across changing bases = %+v, %v", pp, err)
	}

	// Persisted RoundSeq in prs/<repo>-<N>.json keeps round IDs monotonic past 100
	// commits even when earlier trailered commits scroll out of commits(last:100),
	// while retrying an incomplete round on the same head keeps its ID.
	scrolled := behindReady()
	scrolled["commits"] = map[string]any{"nodes": []any{map[string]any{"commit": map[string]any{
		"oid": sha, "message": "upstream merge commit without Agy trailers", "authoredDate": "2026-10-13T12:00:00Z",
	}}}}
	fScrolled := &fakeGitHub{t: t, pr: scrolled}
	acSc, cfgSc, dirsSc := appOn(t, fScrolled)
	if err := writePRRecord(dirsSc.pr("kw", 7), prRecord{HeadSHA: strings.Repeat("0", 40), At: time.Now().Add(-time.Hour), RoundSeq: 100}); err != nil {
		t.Fatal(err)
	}
	p101, err := PlanRoundWith(context.Background(), acSc, cfgSc, dirsSc, 7, RoundOptions{Sync: true})
	if err != nil || p101.Task == nil || p101.Task.ID != "kw-pr7-r101" || p101.Task.PR.Round != 101 {
		t.Fatalf("PlanRoundWith past 100 commits = %+v, %v; want kw-pr7-r101", p101, err)
	}
	writeResult(t, dirsSc.out(p101.Task.ID), task.Result{
		TaskID: p101.Task.ID, Outcome: task.Failed, Reason: "transient failure",
		FinishedAt: time.Now().Add(time.Minute),
	})
	p101Retry, err := PlanRoundWith(context.Background(), acSc, cfgSc, dirsSc, 7, RoundOptions{Sync: true})
	if err != nil || p101Retry.Task == nil || p101Retry.Task.ID != "kw-pr7-r101" {
		t.Fatalf("PlanRoundWith retry on same head = %+v, %v; want kw-pr7-r101", p101Retry, err)
	}
	if err := finishRoundRecord(dirsSc.pr("kw", 7), p101Retry.Task.PR.Round); err != nil {
		t.Fatal(err)
	}
	scrolled["headRefOid"] = mergedHead
	p102, err := PlanRoundWith(context.Background(), acSc, cfgSc, dirsSc, 7, RoundOptions{Sync: true})
	if err != nil || p102.Task == nil || p102.Task.ID != "kw-pr7-r102" || p102.Task.PR.Round != 102 {
		t.Fatalf("PlanRoundWith next head = %+v, %v; want kw-pr7-r102", p102, err)
	}
}

func TestAConflictingPullRequestSettlesOrHandsOffWithoutBase(t *testing.T) {
	t.Parallel()
	// Without BaseSHA (even if a stale baseRefOid is present), PlanRound waits
	// for GitHub to populate baseRef.target.oid rather than handing off permanently.
	pr := draftOnGitHub()
	pr["isDraft"], pr["mergeable"], pr["baseRefOid"], pr["baseRef"] = false, "CONFLICTING", strings.Repeat("f", 40), nil
	f := &fakeGitHub{t: t, pr: pr}
	plan, _ := planOn(t, f)
	p, err := plan()
	if err != nil || p.HandedOff || p.Task != nil || !strings.Contains(p.Reason, "waiting for main base commit") {
		t.Fatalf("PlanRound() = %+v, %v", p, err)
	}
	if writes := f.writes(); len(writes) != 0 {
		t.Fatalf("writes = %v, want none while waiting for base OID", writes)
	}

	// With BaseSHA, PlanRound waits for main to settle, coalesces a newer
	// BaseSHA, preserves conflict timestamps across transient UNKNOWN polls,
	// plans conflict resolution once settled, and clears conflict timestamps
	// once mergeability becomes MERGEABLE.
	base1 := strings.Repeat("a", 40)
	base2 := strings.Repeat("b", 40)
	mergedHead := strings.Repeat("c", 40)
	manualHead := strings.Repeat("d", 40)
	pr2 := draftOnGitHub()
	pr2["isDraft"], pr2["mergeable"] = false, "CONFLICTING"
	setBaseSHA(pr2, base1)
	f2 := &fakeGitHub{t: t, pr: pr2, behindBy: 1}
	ac2, cfg2, dirs2 := appOn(t, f2)
	plan2 := func() (Plan, error) { return PlanRound(context.Background(), ac2, cfg2, dirs2, 7) }
	pWait, err := plan2()
	if err != nil || pWait.Task != nil || pWait.HandedOff || !strings.Contains(pWait.Reason, "waiting for main to settle") {
		t.Fatalf("first conflict sight = %+v, %v", pWait, err)
	}
	setBaseSHA(pr2, base2)
	if pWait2, err := plan2(); err != nil || pWait2.Task != nil {
		t.Fatalf("second conflict sight on newer base = %+v, %v", pWait2, err)
	}
	rec, err := readPRRecord(dirs2.pr("kw", 7))
	if err != nil || rec.ConflictBaseSHA != base2 {
		t.Fatalf("conflict record = %+v, %v", rec, err)
	}
	firstSeen := time.Now().Add(-15 * time.Minute).Truncate(time.Second)
	baseSeen := time.Now().Add(-11 * time.Minute).Truncate(time.Second)
	rec.ConflictFirstSeen = firstSeen
	rec.ConflictBaseSeen = baseSeen
	if err := writePRRecord(dirs2.pr("kw", 7), rec); err != nil {
		t.Fatal(err)
	}
	pr2["mergeable"] = "UNKNOWN"
	if pUnk, err := plan2(); err != nil || pUnk.Task != nil || pUnk.HandedOff {
		t.Fatalf("transient UNKNOWN poll = %+v, %v", pUnk, err)
	}
	if recUnk, err := readPRRecord(dirs2.pr("kw", 7)); err != nil || !recUnk.ConflictFirstSeen.Equal(firstSeen) || !recUnk.ConflictBaseSeen.Equal(baseSeen) {
		t.Fatalf("transient UNKNOWN wiped conflict timestamps: %+v, %v", recUnk, err)
	}
	pr2["mergeable"] = "CONFLICTING"
	pSettled, err := plan2()
	if err != nil || pSettled.Task == nil || pSettled.Task.PR.BaseSHA != base2 {
		t.Fatalf("settled conflict = %+v, %v", pSettled, err)
	}
	pr2["mergeable"] = "MERGEABLE"
	if _, err := plan2(); err != nil {
		t.Fatal(err)
	}
	if rec, _ := readPRRecord(dirs2.pr("kw", 7)); rec.ConflictHead != "" {
		t.Fatalf("conflict state not cleared once mergeable: %+v", rec)
	}

	// Recording the pushed merge commit as SyncedHead guards that commit against
	// stale CONFLICTING polls (even when compare is forbidden), while publish.Behind
	// also guards unrecorded manual merges whose head already contains BaseSHA.
	if err := finishSyncRecord(dirs2.pr("kw", 7), *pSettled.Task, task.Result{MergeParent: base2}, mergedHead, false); err != nil {
		t.Fatal(err)
	}
	if recSynced, err := readPRRecord(dirs2.pr("kw", 7)); err != nil || recSynced.SyncedHead != mergedHead || recSynced.SyncedBase != base2 {
		t.Fatalf("finishSyncRecord() = %+v, %v; want SyncedHead=%s SyncedBase=%s", recSynced, err, mergedHead, base2)
	}
	f2.compareStatus = http.StatusForbidden
	pr2["headRefOid"], pr2["mergeable"] = mergedHead, "CONFLICTING"
	if pSynced, err := plan2(); err != nil || pSynced.Task != nil || !strings.Contains(pSynced.Reason, "already synced") {
		t.Fatalf("merged head still conflicting = %+v, %v; want already synced", pSynced, err)
	}
	// Seed a stale ConflictHead and push an unrecorded manual merge that already
	// contains base2 (behindBy == 0) while GitHub still reports CONFLICTING.
	f2.compareStatus, f2.behindBy = 0, 0
	pr2["headRefOid"] = manualHead
	recManual, err := readPRRecord(dirs2.pr("kw", 7))
	if err != nil {
		t.Fatal(err)
	}
	recManual.ConflictHead, recManual.ConflictFirstSeen = manualHead, firstSeen
	recManual.ConflictBaseSHA, recManual.ConflictBaseSeen = base2, baseSeen
	if err := writePRRecord(dirs2.pr("kw", 7), recManual); err != nil {
		t.Fatal(err)
	}
	pManual, err := PlanRoundWith(context.Background(), ac2, cfg2, dirs2, 7, RoundOptions{Sync: true})
	if err != nil || pManual.Task != nil || !strings.Contains(pManual.Reason, "already synced") {
		t.Fatalf("manual merge head already containing base2 = %+v, %v; want already synced", pManual, err)
	}
	if recCleared, err := readPRRecord(dirs2.pr("kw", 7)); err != nil || recCleared.ConflictHead != "" {
		t.Fatalf("already-merged CONFLICTING poll did not clear ConflictHead: %+v, %v", recCleared, err)
	}
	// Transient compare 502 errors surface rather than misclassifying, while 404
	// (such as no common ancestor) falls back to conflict resolution.
	f2.compareStatus = http.StatusBadGateway
	if _, err := PlanRoundWith(context.Background(), ac2, cfg2, dirs2, 7, RoundOptions{Sync: true}); err == nil {
		t.Fatal("transient compare 502 on CONFLICTING must return an error")
	}
	f2.compareStatus = http.StatusNotFound
	pr2["headRefOid"] = sha
	pNoCommon, err := PlanRoundWith(context.Background(), ac2, cfg2, dirs2, 7, RoundOptions{Sync: true})
	if err != nil || pNoCommon.Task == nil || pNoCommon.Task.PR.BaseSHA != base2 {
		t.Fatalf("compare 404 fallback on CONFLICTING = %+v, %v; want sync task on %s", pNoCommon, err, base2)
	}
	f2.compareStatus, f2.behindBy = 0, 1
	pResetConflict, err := PlanRoundWith(context.Background(), ac2, cfg2, dirs2, 7, RoundOptions{Sync: true})
	if err != nil || pResetConflict.Task == nil || pResetConflict.Task.PR.BaseSHA != base2 {
		t.Fatalf("reset to pre-merge head (conflicting --sync) = %+v, %v; want re-sync on %s", pResetConflict, err, base2)
	}
	pr2["mergeable"], pr2["mergeStateStatus"] = "MERGEABLE", "BEHIND"
	pResetBehind, err := PlanRoundWith(context.Background(), ac2, cfg2, dirs2, 7, RoundOptions{Sync: true})
	if err != nil || pResetBehind.Task == nil || pResetBehind.Task.PR.BaseSHA != base2 {
		t.Fatalf("reset to pre-merge head (behind --sync) = %+v, %v; want re-sync on %s", pResetBehind, err, base2)
	}
}

func TestADraftWithNobodyToAskGoesReady(t *testing.T) {
	t.Parallel()
	// The owner is the only reviewer named, and GitHub won't ask them to
	// review a pull request in their own name.
	f := &fakeGitHub{t: t, pr: draftOnGitHub(reviewedSummary())}
	ac, cfg, dirs := appOn(t, f)
	cfg.Reviewers = []string{"JKJamies"}
	p, err := PlanRound(context.Background(), ac, cfg, dirs, 7)
	if err != nil || !p.Promoted {
		t.Fatalf("PlanRound() = %+v, %v", p, err)
	}
	want := "POST /repos/o/r/issues/7/comments|POST /graphql ready"
	if got := strings.Join(f.writes(), "|"); got != want {
		t.Fatalf("writes = %v, want %v", got, want)
	}
}

func TestADraftAsksCodeRabbitToReviewItsHeadOnce(t *testing.T) {
	t.Parallel()
	// CodeRabbit skipped it, as it does pull requests opened by bots.
	f := &fakeGitHub{t: t, pr: draftOnGitHub(skipSummary())}
	plan, _ := planOn(t, f)
	p, err := plan()
	if err != nil || !p.Asked || p.Promoted {
		t.Fatalf("PlanRound() = %+v, %v", p, err)
	}
	asks := f.commentBodies()
	if len(asks) != 1 || !strings.HasPrefix(asks[0], "@coderabbitai review\n") || !strings.Contains(asks[0], publish.AskMarker(sha)) {
		t.Fatalf("comments = %q; it asks CodeRabbit, tagged with the head", asks)
	}
	// The next pass finds the request and waits for the review.
	if p, err := plan(); err != nil || p.Asked || p.Promoted || !strings.Contains(p.Reason, "waiting") {
		t.Fatalf("PlanRound() = %+v, %v", p, err)
	}
	if n := len(f.commentBodies()); n != 1 {
		t.Fatalf("%d comments; a head is asked about once", n)
	}
}

func TestDraftVerifyPostsSeparatelyRetriesMidPassAndPersistsVerifyAskedAt(t *testing.T) {
	t.Parallel()
	// 1. Both review and verify enabled; mid-pass failure on verify persists
	// AskedAt and retries only verify on the next pass without double-posting review.
	f := &fakeGitHub{t: t, pr: draftOnGitHub(skipSummary()), failBody: "@coderabbitai verify"}
	ac, cfg, dirs := appOn(t, f)
	cfg.CodeRabbitVerify = true
	p, err := PlanRound(context.Background(), ac, cfg, dirs, 7)
	if err == nil || !errors.Is(err, ErrActing) || !p.Asked || !p.Decision.Ask || !p.Decision.AskVerify {
		t.Fatalf("first pass with verify failure = %+v, %v; want partial Asked=true and ErrActing", p, err)
	}
	rec, err := readPRRecord(dirs.pr("kw", 7))
	if err != nil || rec.AskedAt.IsZero() || !rec.VerifyAskedAt.IsZero() {
		t.Fatalf("after mid-pass failure: rec = %+v, %v; want AskedAt set and VerifyAskedAt zero", rec, err)
	}
	if bodies := f.commentBodies(); len(bodies) != 1 || !strings.HasPrefix(bodies[0], "@coderabbitai review\n") {
		t.Fatalf("comments after partial failure = %q; want only review comment", bodies)
	}
	// Retry after transient failure posts only @coderabbitai verify.
	f.failBody = ""
	p, err = PlanRound(context.Background(), ac, cfg, dirs, 7)
	if err != nil || !p.Asked || p.Decision.Ask || !p.Decision.AskVerify {
		t.Fatalf("retry pass = %+v, %v; want AskVerify alone", p, err)
	}
	rec, err = readPRRecord(dirs.pr("kw", 7))
	if err != nil || rec.VerifyAskedAt.IsZero() {
		t.Fatalf("after retry: rec = %+v, %v; want VerifyAskedAt set", rec, err)
	}
	bodies := f.commentBodies()
	if len(bodies) != 2 || !strings.HasPrefix(bodies[0], "@coderabbitai review\n") || !strings.HasPrefix(bodies[1], "@coderabbitai verify\n") || !strings.Contains(bodies[1], publish.VerifyMarker(sha)) {
		t.Fatalf("comments after retry = %q; want separate review and verify comments", bodies)
	}
	// Subsequent pass posts nothing more (even if comments scroll away).
	f.forget = true
	f.pr["comments"] = map[string]any{"nodes": []any{skipSummary()}}
	if p, err := PlanRound(context.Background(), ac, cfg, dirs, 7); err != nil || p.Asked || p.Promoted {
		t.Fatalf("after both persisted: %+v, %v", p, err)
	}
	// A new head commit (e.g. from a follow-up fix round) asks for review again
	// when needed, but preserves VerifyAskedAt and never re-posts @coderabbitai verify.
	nextHead := strings.Repeat("c", 40)
	f.pr["headRefOid"] = nextHead
	f.forget = false
	if p, err := PlanRound(context.Background(), ac, cfg, dirs, 7); err != nil || !p.Asked || !p.Decision.Ask || p.Decision.AskVerify {
		t.Fatalf("new head pass = %+v, %v; want Ask alone without re-posting AskVerify", p, err)
	}
	rec, err = readPRRecord(dirs.pr("kw", 7))
	if err != nil || rec.VerifyAskedAt.IsZero() {
		t.Fatalf("after new head: rec = %+v, %v; want VerifyAskedAt preserved", rec, err)
	}

	// 2. Held draft with coderabbit_off + coderabbit_verify posts only @coderabbitai verify once.
	fHeld := &fakeGitHub{t: t, pr: draftOnGitHub()}
	acHeld, cfgHeld, dirsHeld := appOn(t, fHeld)
	cfgHeld.CodeRabbitOff, cfgHeld.CodeRabbitVerify = true, true
	if err := setUnreviewed(dirsHeld.pr("kw", 7)); err != nil {
		t.Fatal(err)
	}
	if p, err := PlanRound(context.Background(), acHeld, cfgHeld, dirsHeld, 7); err != nil || !p.Asked || p.Promoted || p.Decision.Ask || !p.Decision.AskVerify {
		t.Fatalf("held draft (review off, verify on) = %+v, %v", p, err)
	}
	if bodies := fHeld.commentBodies(); len(bodies) != 1 || !strings.HasPrefix(bodies[0], "@coderabbitai verify\n") {
		t.Fatalf("held draft comments = %q; want only verify", bodies)
	}
	if p, err := PlanRound(context.Background(), acHeld, cfgHeld, dirsHeld, 7); err != nil || p.Asked || p.Promoted {
		t.Fatalf("held draft second pass = %+v, %v", p, err)
	}

	// 3. Without coderabbitai[bot] in review_bots, CodeRabbitVerify posts nothing.
	fNoBot := &fakeGitHub{t: t, pr: draftOnGitHub()}
	acNoBot, cfgNoBot, dirsNoBot := appOn(t, fNoBot, "other-bot[bot]")
	cfgNoBot.CodeRabbitVerify = true
	if p, err := PlanRound(context.Background(), acNoBot, cfgNoBot, dirsNoBot, 7); err != nil || p.Asked || !p.Promoted {
		t.Fatalf("without coderabbitai[bot] = %+v, %v; want immediate promotion without verify", p, err)
	}
}

func TestADraftThatFailedToGoReadyIsNotNotedTwice(t *testing.T) {
	t.Parallel()
	f := &fakeGitHub{t: t, pr: draftOnGitHub(reviewedSummary()), failOn: " ready"}
	plan, _ := planOn(t, f)
	if _, err := plan(); err == nil {
		t.Fatal("a draft that didn't go ready must be reported")
	}
	f.failOn = ""
	if p, err := plan(); err != nil || !p.Promoted {
		t.Fatalf("PlanRound() = %+v, %v", p, err)
	}
	if notes := f.commentBodies(); len(notes) != 1 {
		t.Fatalf("notes = %q; the retry must find the note the first try posted", notes)
	}
}

func TestADraftWaitsForCodeRabbitFromWhenItsHeadWasFirstSeen(t *testing.T) {
	t.Parallel()
	f := &fakeGitHub{t: t, pr: draftOnGitHub(askComment())}
	plan, dirs := planOn(t, f)
	before := time.Now()
	p, err := plan()
	if err != nil || p.Promoted || !strings.Contains(p.Reason, "waiting") {
		t.Fatalf("PlanRound() = %+v, %v", p, err)
	}
	if w := f.writes(); len(w) != 0 {
		t.Fatalf("writes = %v; a waiting draft is left alone", w)
	}
	rec, err := headSeen(dirs.pr("kw", 7), sha, time.Now())
	if err != nil || rec.At.Before(before) || rec.At.After(time.Now()) {
		t.Fatalf("first seen %v, %v; PlanRound records when it first saw the head", rec.At, err)
	}
	if _, err := plan(); err != nil {
		t.Fatal(err)
	}
	if again, _ := headSeen(dirs.pr("kw", 7), sha, time.Now()); !again.At.Equal(rec.At) {
		t.Fatalf("first seen moved from %v to %v; the wait counts from the first sight", rec.At, again.At)
	}
}

func TestADraftSeenLongAgoGoesReadyWithoutCodeRabbit(t *testing.T) {
	t.Parallel()
	f := &fakeGitHub{t: t, pr: draftOnGitHub(askComment())}
	plan, dirs := planOn(t, f)
	long := time.Now().Add(-reviewGrace - time.Minute)
	if err := os.MkdirAll(filepath.Dir(dirs.pr("kw", 7)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(dirs.pr("kw", 7), prRecord{HeadSHA: sha, At: long}); err != nil {
		t.Fatal(err)
	}
	p, err := plan()
	if err != nil || !p.Promoted {
		t.Fatalf("PlanRound() = %+v, %v; the wait counts from when the head was first seen", p, err)
	}
	if notes := f.commentBodies(); len(notes) != 1 || !strings.Contains(notes[0], "hasn't reviewed") {
		t.Fatalf("notes = %q", notes)
	}
}

func TestAFreshSummaryIsGivenTimeForItsThreads(t *testing.T) {
	t.Parallel()
	pr := draftOnGitHub(reviewedSummary())
	summary := pr["comments"].(map[string]any)["nodes"].([]any)[0].(map[string]any)
	summary["updatedAt"] = time.Now().UTC().Format(time.RFC3339)
	f := &fakeGitHub{t: t, pr: pr}
	plan, _ := planOn(t, f)
	if p, err := plan(); err != nil || p.Promoted || !strings.Contains(p.Reason, "threads to land") {
		t.Fatalf("PlanRound() = %+v, %v; a summary edited just now waits for its review's threads", p, err)
	}
}

func TestAHandoffCutShortIsFinished(t *testing.T) {
	t.Parallel()
	// The handoff comment fails after the label went on.
	f := &fakeGitHub{t: t, pr: draftAtTheCap(), failOn: "POST /repos/o/r/issues/7/comments"}
	plan, dirs := planOn(t, f)
	if _, err := plan(); !errors.Is(err, ErrActing) {
		t.Fatalf("PlanRound() error = %v; a failed handoff counts as acting", err)
	}
	if why, _ := pendingHandoff(dirs.pr("kw", 7)); !strings.Contains(why, "fix rounds") {
		t.Fatalf("pending handoff = %q", why)
	}
	// Labeled now, the next pass finishes it rather than wait for a person.
	f.failOn = ""
	p, err := plan()
	if err != nil || !p.HandedOff {
		t.Fatalf("PlanRound() = %+v, %v", p, err)
	}
	if notes := f.commentBodies(); len(notes) != 1 || !strings.HasPrefix(notes[0], publish.HandoffMarker) || !strings.Contains(notes[0], "rounds since") {
		t.Fatalf("comments = %q", notes)
	}
	if why, _ := pendingHandoff(dirs.pr("kw", 7)); why != "" {
		t.Fatalf("pending handoff = %q after it finished", why)
	}
}

func TestTheOrchestratorsHandoffReadiesTheDraft(t *testing.T) {
	t.Parallel()
	f := &fakeGitHub{t: t, pr: draftOnGitHub()}
	ac, cfg, dirs := appOn(t, f)
	if err := HandOff(context.Background(), ac, cfg, dirs, 7, "Fix round 2 failed 3 times."); err != nil {
		t.Fatal(err)
	}
	want := "POST /repos/o/r/issues/7/labels|POST /repos/o/r/issues/7/assignees|POST /graphql ready|POST /repos/o/r/issues/7/comments"
	if got := strings.Join(f.writes(), "|"); got != want {
		t.Fatalf("writes = %v, want %v", got, want)
	}
	if notes := f.commentBodies(); len(notes) != 1 || strings.Contains(notes[0], "still a draft") {
		t.Fatalf("comments = %q; the draft went ready, so the handoff doesn't say otherwise", notes)
	}
}

func TestAskingIsRecordedSoAHeadIsAskedAboutOnce(t *testing.T) {
	t.Parallel()
	// The request scrolls out of the comments the resolver reads.
	f := &fakeGitHub{t: t, pr: draftOnGitHub(skipSummary()), forget: true}
	plan, dirs := planOn(t, f)
	if p, err := plan(); err != nil || !p.Asked {
		t.Fatalf("PlanRound() = %+v, %v", p, err)
	}
	if rec, _ := readPRRecord(dirs.pr("kw", 7)); rec.AskedAt.IsZero() {
		t.Fatalf("record = %+v; the request is recorded", rec)
	}
	if p, err := plan(); err != nil || p.Asked {
		t.Fatalf("PlanRound() = %+v, %v; the record says it already asked", p, err)
	}
	if n := len(f.commentBodies()); n != 1 {
		t.Fatalf("%d comments; a head is asked about once", n)
	}
}

func TestAPendingHandoffIsFinishedOnlyWhileItStillApplies(t *testing.T) {
	t.Parallel()
	ownerReviewed := func() map[string]any {
		pr := draftAtTheCap()
		pr["labels"] = map[string]any{"nodes": []any{map[string]any{"name": "needs-human"}}}
		pr["timelineItems"] = map[string]any{"nodes": []any{map[string]any{"createdAt": "2026-10-13T12:06:00Z", "label": map[string]any{"name": "needs-human"}}}}
		pr["reviews"] = map[string]any{"nodes": []any{map[string]any{"author": map[string]any{"login": "jkjamies", "__typename": "User"},
			"state": "CHANGES_REQUESTED", "submittedAt": "2026-10-13T12:08:00Z", "commit": map[string]any{"oid": sha}}}}
		return pr
	}
	commented := func() map[string]any {
		pr := ownerReviewed()
		pr["reviews"] = map[string]any{"nodes": []any{}}
		comments := pr["comments"].(map[string]any)
		comments["nodes"] = append(comments["nodes"].([]any), map[string]any{"databaseId": 30,
			"author": map[string]any{"login": "jkjamies", "__typename": "User"}, "body": publish.Handoff("stale reason", nil),
			"createdAt": "2026-10-13T12:07:00Z", "updatedAt": "2026-10-13T12:07:00Z"})
		return pr
	}
	closed := func() map[string]any {
		pr := ownerReviewed()
		pr["reviews"], pr["state"] = map[string]any{"nodes": []any{}}, "CLOSED"
		return pr
	}
	for name, c := range map[string]struct {
		pr    map[string]any
		stale bool // the recorded reason is posted
	}{
		// No label: decided afresh, and the cap hands it off for its own reason.
		"the label never went on":  {draftAtTheCap(), false},
		"the owner reviewed since": {ownerReviewed(), false},
		"its comment went up":      {commented(), false},
		"the pull request closed":  {closed(), false},
	} {
		f := &fakeGitHub{t: t, pr: c.pr}
		plan, dirs := planOn(t, f)
		if err := setHandoff(dirs.pr("kw", 7), "stale reason"); err != nil {
			t.Fatal(err)
		}
		if _, err := plan(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for _, body := range f.commentBodies() {
			if strings.Contains(body, "stale reason") != c.stale {
				t.Errorf("%s: posted %q", name, body)
			}
		}
		if why, _ := pendingHandoff(dirs.pr("kw", 7)); why != "" {
			t.Errorf("%s: pending handoff %q is left", name, why)
		}
	}
}

func TestEveryWriteCountsAsActing(t *testing.T) {
	t.Parallel()
	// Asking CodeRabbit.
	f := &fakeGitHub{t: t, pr: draftOnGitHub(skipSummary()), failOn: "POST /repos/o/r/issues/7/comments"}
	plan, _ := planOn(t, f)
	if _, err := plan(); !errors.Is(err, ErrActing) {
		t.Fatalf("PlanRound() error = %v; a failed request counts as acting", err)
	}
	// Taking the label off after the owner's review, before a round.
	pr := draftOnGitHub()
	pr["labels"] = map[string]any{"nodes": []any{map[string]any{"name": "needs-human"}}}
	pr["timelineItems"] = map[string]any{"nodes": []any{map[string]any{"createdAt": "2026-10-13T12:06:00Z", "label": map[string]any{"name": "needs-human"}}}}
	pr["reviews"] = map[string]any{"nodes": []any{map[string]any{"author": map[string]any{"login": "jkjamies", "__typename": "User"},
		"state": "CHANGES_REQUESTED", "submittedAt": "2026-10-13T12:08:00Z", "commit": map[string]any{"oid": sha}}}}
	pr["reviewThreads"] = map[string]any{"totalCount": 1, "nodes": []any{map[string]any{"id": "T1", "isResolved": false, "path": "a.ts", "line": 3,
		"first":  map[string]any{"nodes": []any{map[string]any{"databaseId": 1, "author": map[string]any{"login": "jkjamies", "__typename": "User"}, "body": "rename", "createdAt": "2026-10-13T12:08:00Z"}}},
		"recent": map[string]any{"nodes": []any{}}}}}
	f = &fakeGitHub{t: t, pr: pr, failOn: "DELETE"}
	plan, _ = planOn(t, f)
	if _, err := plan(); !errors.Is(err, ErrActing) {
		t.Fatalf("PlanRound() error = %v; a failed unlabel counts as acting", err)
	}
}

func TestOnlyActingCountsAsActing(t *testing.T) {
	t.Parallel()
	f := &fakeGitHub{t: t, pr: draftOnGitHub(reviewedSummary()), failOn: " read"}
	plan, _ := planOn(t, f)
	if _, err := plan(); err == nil || errors.Is(err, ErrActing) {
		t.Fatalf("PlanRound() error = %v; a failed read is not acting", err)
	}
	f.failOn = " ready"
	if _, err := plan(); !errors.Is(err, ErrActing) {
		t.Fatalf("PlanRound() error = %v; a failed promotion is", err)
	}
}

func TestOnlyCodeRabbitsReviewIsWaitedFor(t *testing.T) {
	t.Parallel()
	// Another bot listed first, whose review of the head isn't CodeRabbit's.
	pr := draftOnGitHub()
	pr["reviews"] = map[string]any{"nodes": []any{map[string]any{"author": map[string]any{"login": "otherbot", "__typename": "Bot"},
		"state": "COMMENTED", "submittedAt": "2026-10-13T12:02:00Z", "commit": map[string]any{"oid": sha}}}}
	f := &fakeGitHub{t: t, pr: pr}
	plan, _ := planOn(t, f, "otherbot[bot]", "coderabbitai[bot]")
	if p, err := plan(); err != nil || p.Promoted {
		t.Fatalf("PlanRound() = %+v, %v; another bot's review must not stand in for CodeRabbit's", p, err)
	}
}

func TestADraftHandedOffGoesReadyWithTheHandoff(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		readied bool
		ready   bool
	}{
		"the draft it opened":           {false, true},
		"a draft that was ready before": {true, false},
	} {
		f := &fakeGitHub{t: t, pr: draftAtTheCap(), readied: c.readied}
		plan, _ := planOn(t, f)
		p, err := plan()
		if err != nil || !p.HandedOff || p.Promoted {
			t.Fatalf("%s: PlanRound() = %+v, %v", name, p, err)
		}
		want := "POST /repos/o/r/issues/7/labels|POST /repos/o/r/issues/7/assignees|POST /repos/o/r/issues/7/comments"
		if c.ready {
			want = "POST /repos/o/r/issues/7/labels|POST /repos/o/r/issues/7/assignees|POST /graphql ready|POST /repos/o/r/issues/7/comments"
		}
		if got := strings.Join(f.writes(), "|"); got != want {
			t.Errorf("%s: writes = %v, want %v", name, got, want)
		}
		if notes := f.commentBodies(); len(notes) != 1 || !strings.HasPrefix(notes[0], publish.HandoffMarker) || strings.Contains(notes[0], "still a draft") {
			t.Errorf("%s: comments = %q; the handoff says why, with no ready note, and readying didn't fail", name, notes)
		}
	}
}

// draftAtTheCap is a draft with the owner's thread open after three rounds.
func draftAtTheCap() map[string]any {
	pr := draftOnGitHub(skipSummary())
	var commits []any
	for n := 1; n <= 3; n++ {
		commits = append(commits, map[string]any{"commit": map[string]any{"oid": sha,
			"message": "KW-1: address review\n\nAgy-Round: " + strconv.Itoa(n), "authoredDate": "2026-10-13T12:0" + strconv.Itoa(n) + ":00Z"}})
	}
	pr["commits"] = map[string]any{"nodes": commits}
	pr["reviewThreads"] = map[string]any{"totalCount": 1, "nodes": []any{map[string]any{"id": "T1", "isResolved": false, "path": "a.ts", "line": 3,
		"first":  map[string]any{"nodes": []any{map[string]any{"databaseId": 1, "author": map[string]any{"login": "jkjamies", "__typename": "User"}, "body": "rename", "createdAt": "2026-10-13T12:05:00Z"}}},
		"recent": map[string]any{"nodes": []any{}}}}}
	return pr
}

func TestPromotingWritesNothingUntilTheNoteIsChecked(t *testing.T) {
	t.Parallel()
	f := &fakeGitHub{t: t}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	w := githubapp.Client{Auth: "token x", API: srv.URL}
	pr := resolve.PR{Number: 7, ID: "PR_kw", IsDraft: true, HeadSHA: sha}
	leak := "ghp_" + strings.Repeat("a1B2", 9)
	if err := promote(context.Background(), w, "o", "r", pr, []string{"teammate"}, resolve.Decision{Promote: true, Note: leak}); err == nil {
		t.Fatal("a note that looks like it holds a credential must be refused")
	}
	if len(f.calls) != 0 {
		t.Fatalf("calls = %v; nothing is written before the note is checked", f.calls)
	}
}

func TestAPromotionRetriedPostsItsNoteOnce(t *testing.T) {
	t.Parallel()
	f := &fakeGitHub{t: t, failOn: " ready"}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	w := githubapp.Client{Auth: "token x", API: srv.URL}
	pr := resolve.PR{Number: 7, ID: "PR_kw", IsDraft: true, HeadSHA: sha}
	d := resolve.Decision{Promote: true, Note: "CodeRabbit skipped reviewing this pull request."}
	if err := promote(context.Background(), w, "o", "r", pr, []string{"teammate"}, d); err == nil {
		t.Fatal("a draft that didn't go ready must be reported")
	}
	// The next try finds the note (Decide sets Noted) and doesn't post it again.
	f.failOn, d.Noted = "", true
	if err := promote(context.Background(), w, "o", "r", pr, []string{"teammate"}, d); err != nil {
		t.Fatal(err)
	}
	if notes := f.commentBodies(); len(notes) != 1 {
		t.Fatalf("notes = %q; one promotion posts one note", notes)
	}
	if w := f.writes(); w[len(w)-1] != "POST /graphql ready" {
		t.Fatalf("writes = %v; going ready comes last", w)
	}
}

// noDraftsAPI refuses drafts the way a repository that can't have them does.
type noDraftsAPI struct{ opened []map[string]any }

func (a *noDraftsAPI) Do(_ context.Context, method, path string, body, out any) error {
	m, _ := body.(map[string]any)
	a.opened = append(a.opened, m)
	if m["draft"] == true {
		return &githubapp.Error{Status: 422, Body: `{"message":"Validation Failed","errors":[{"resource":"PullRequest","code":"custom",` +
			`"message":"Draft pull requests are not supported in this repository."}]}`}
	}
	return json.Unmarshal([]byte(`{"number":7,"html_url":"https://github.com/o/r/pull/7","draft":false}`), out)
}

func TestARepositoryWithoutDraftsGetsAReadyPullRequest(t *testing.T) {
	t.Parallel()
	api := &noDraftsAPI{}
	opened, err := open(context.Background(), api, publish.PR{Owner: "o", Repo: "r", Head: "agy/KW-1", Base: "main", Title: "t", Body: "draft body", Draft: true}, "ready body")
	if err != nil || opened.Number != 7 || opened.Draft {
		t.Fatalf("open() = %+v, %v", opened, err)
	}
	if len(api.opened) != 2 || api.opened[1]["draft"] != false || api.opened[1]["body"] != "ready body" {
		t.Fatalf("requests = %v; the second must be ready, with the body that says so", api.opened)
	}
	// Any other refusal is just an error.
	other := &githubapp.Error{Status: 422, Body: "A pull request already exists"}
	if _, err := open(context.Background(), failAPI{other}, publish.PR{Draft: true}, "ready body"); !errors.Is(err, other) {
		t.Fatalf("open() = %v", err)
	}
}

type failAPI struct{ err error }

func (f failAPI) Do(context.Context, string, string, any, any) error { return f.err }

func TestStateReadsWhereAPullRequestStands(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		pull map[string]any
		want PRState
	}{
		{map[string]any{"state": "open", "merged": false}, PROpen},
		{map[string]any{"state": "closed", "merged": true}, PRMerged},
		{map[string]any{"state": "closed", "merged": false}, PRClosed},
	} {
		f := &fakeGitHub{t: t, pull: c.pull}
		ac, cfg, _ := appOn(t, f)
		if got, err := State(t.Context(), ac, cfg, 7); err != nil || got != c.want {
			t.Errorf("State() = %q, %v; want %q for %v", got, err, c.want, c.pull)
		}
		// Each pass reads it as the owner, with their login.
		f.mu.Lock()
		auth := f.auths["GET /repos/o/r/pulls/7"]
		f.mu.Unlock()
		if auth != "Bearer "+loginToken {
			t.Errorf("State read #7 with %q", auth)
		}
	}
	f := &fakeGitHub{t: t, failOn: "GET /repos/o/r/pulls/7"}
	ac, cfg, _ := appOn(t, f)
	if _, err := State(t.Context(), ac, cfg, 7); err == nil || !strings.Contains(err.Error(), "read o/r#7") {
		t.Fatalf("State() = %v", err)
	}
}

func TestHeadSeen(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "prs", "kw-7.json")
	t0 := time.Date(2026, 10, 13, 12, 0, 0, 0, time.UTC)
	if got, err := headSeen(path, sha, t0); err != nil || !got.At.Equal(t0) {
		t.Fatalf("first sight = %v, %v", got.At, err)
	}
	if err := setAsked(path, t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := setVerifyAsked(path, t0.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := setHandoff(path, "why"); err != nil {
		t.Fatal(err)
	}
	if got, _ := headSeen(path, sha, t0.Add(time.Hour)); !got.At.Equal(t0) || !got.AskedAt.Equal(t0.Add(time.Minute)) || !got.VerifyAskedAt.Equal(t0.Add(2*time.Minute)) {
		t.Fatalf("the same head seen again = %+v; it keeps its first sight and its asks", got)
	}
	if got, _ := headSeen(path, sha, t0.Add(90*time.Second)); !got.AskedAt.Equal(t0.Add(time.Minute)) || !got.VerifyAskedAt.IsZero() {
		t.Fatalf("future VerifyAskedAt = %+v; must clear when clock moves back", got)
	}
	other := strings.Repeat("f", 40)
	got, _ := headSeen(path, other, t0.Add(time.Hour))
	if !got.At.Equal(t0.Add(time.Hour)) || !got.AskedAt.IsZero() || !got.VerifyAskedAt.Equal(t0.Add(2*time.Minute)) {
		t.Fatalf("a new head = %+v; it starts its own review wait while keeping once-per-PR VerifyAskedAt", got)
	}
	if got.Handoff != "why" {
		t.Fatalf("a new head = %+v; a handoff in progress carries over", got)
	}
	// A time ahead of now, as a clock that went back leaves, starts again and clears future VerifyAskedAt.
	if got, _ := headSeen(path, other, t0); !got.At.Equal(t0) || !got.VerifyAskedAt.IsZero() {
		t.Fatalf("a recorded time in the future = %+v, want now and cleared future VerifyAskedAt", got)
	}
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := headSeen(path, sha, t0); err == nil {
		t.Fatal("a record that doesn't parse must be an error")
	}
}

func TestAdoptAndDisconnect(t *testing.T) {
	t.Parallel()
	pr := draftOnGitHub()
	pr["body"] = "Owner's own pull request without the agent marker."
	pr["headRefName"] = "feat/custom-login"
	pr["reviewThreads"] = map[string]any{
		"totalCount": 1,
		"nodes": []any{map[string]any{
			"id": "T1", "isResolved": false, "path": "a.go", "line": 10, "originalLine": 10,
			"first":  map[string]any{"nodes": []any{map[string]any{"databaseId": 1, "author": map[string]any{"login": "coderabbitai", "__typename": "Bot"}, "body": "fix this", "createdAt": "2026-10-13T12:01:00Z"}}},
			"recent": map[string]any{"nodes": []any{map[string]any{"databaseId": 1, "author": map[string]any{"login": "coderabbitai", "__typename": "Bot"}, "body": "fix this", "createdAt": "2026-10-13T12:01:00Z"}}},
		}},
	}
	f := &fakeGitHub{t: t, pr: pr}
	ac, cfg, dirs := appOn(t, f)
	cfg.BaseBranch = "main"

	// Before adoption, PlanRound ignores a non-agy PR without the agent marker.
	if p, err := PlanRound(t.Context(), ac, cfg, dirs, 7); err != nil || p.Task != nil {
		t.Fatalf("PlanRound before Adopt = %+v, %v", p, err)
	}

	got, err := Adopt(t.Context(), ac, cfg, dirs, 7, false)
	if err != nil || got.Number != 7 || got.HeadRef != "feat/custom-login" {
		t.Fatalf("Adopt() = %+v, %v", got, err)
	}
	if !strings.Contains(f.body("POST /repos/o/r/issues/7/labels"), publish.AgentLabel) {
		t.Fatalf("Adopt did not add %s label: %v", publish.AgentLabel, f.writes())
	}
	comments := f.commentBodies()
	if len(comments) == 0 || comments[len(comments)-1] != publish.TakeoverNote() {
		t.Fatalf("Adopt comments = %v, want TakeoverNote", comments)
	}

	// After adoption, PlanRound plans a fix round on the adopted branch, and
	// a new head commit preserves Adopted and Branch in the PR record.
	newSHA := strings.Repeat("b", 40)
	pr["headRefOid"] = newSHA
	plan, err := PlanRound(t.Context(), ac, cfg, dirs, 7)
	if err != nil || plan.Task == nil || plan.Task.PR.HeadRef != "feat/custom-login" {
		t.Fatalf("PlanRound after Adopt = %+v, %v", plan, err)
	}

	// Disconnect posts the disconnect note.
	if err := Disconnect(t.Context(), ac, cfg, 7); err != nil {
		t.Fatalf("Disconnect() = %v", err)
	}
	comments = f.commentBodies()
	if comments[len(comments)-1] != publish.DisconnectNote() {
		t.Fatalf("Disconnect comment = %q, want %q", comments[len(comments)-1], publish.DisconnectNote())
	}

	// Refusal gates on Adopt.
	if _, err := Adopt(t.Context(), ac, cfg, dirs, 0, false); err == nil {
		t.Fatal("Adopt(0) succeeded, want error")
	}
	if _, err := Adopt(t.Context(), ac, repoconfig.Config{Name: "kw", CloneURL: "bad"}, dirs, 7, false); err == nil {
		t.Fatal("Adopt(bad CloneURL) succeeded, want error")
	}
	if err := Disconnect(t.Context(), ac, cfg, 0); err == nil {
		t.Fatal("Disconnect(0) succeeded, want error")
	}
	if err := Disconnect(t.Context(), ac, repoconfig.Config{Name: "kw", CloneURL: "bad"}, 7); err == nil {
		t.Fatal("Disconnect(bad CloneURL) succeeded, want error")
	}
	for _, fail := range []string{"/graphql", "/labels", "/comments"} {
		prFail := draftOnGitHub()
		prFail["headRefName"] = "feat/ok"
		acF, cfgF, dirsF := appOn(t, &fakeGitHub{t: t, pr: prFail, failOn: fail})
		if _, err := Adopt(t.Context(), acF, cfgF, dirsF, 7, false); err == nil {
			t.Fatalf("Adopt(failOn %s) succeeded, want error", fail)
		}
	}
	for name, mutate := range map[string]func(map[string]any){
		"closed":    func(m map[string]any) { m["state"] = "CLOSED" },
		"fork":      func(m map[string]any) { m["isCrossRepository"] = true },
		"not owner": func(m map[string]any) { m["author"] = map[string]any{"login": "stranger", "__typename": "User"} },
		"needs-human": func(m map[string]any) {
			m["labels"] = map[string]any{"nodes": []any{map[string]any{"name": "needs-human"}}}
		},
		"main branch": func(m map[string]any) { m["headRefName"] = "main" },
		"base branch": func(m map[string]any) { m["baseRefName"], m["headRefName"] = "develop", "develop" },
	} {
		t.Run(name, func(t *testing.T) {
			bad := draftOnGitHub()
			bad["headRefName"] = "feat/ok"
			mutate(bad)
			ac2, cfg2, dirs2 := appOn(t, &fakeGitHub{t: t, pr: bad})
			cfg2.BaseBranch = "main"
			if _, err := Adopt(t.Context(), ac2, cfg2, dirs2, 7, false); err == nil {
				t.Fatalf("Adopt(%s) succeeded, want error", name)
			}
		})
	}
}

func TestResolveTaskBoundsCheckTextWithinQueueBudget(t *testing.T) {
	t.Parallel()
	ac := app.Config{Owner: "o", ReviewBots: []string{"coderabbitai"}}
	cfg := repoconfig.Config{Name: "demo", CloneURL: "https://example.com/demo.git", BaseBranch: "main"}.WithDefaults()
	pr := resolve.PR{Number: 12, HeadRef: "agy/T-1", HeadSHA: strings.Repeat("a", 40), BaseRef: "main", Title: "Fix"}

	// Summary stays ahead of Text, per-check Text is capped, and encoded queue
	// items (including Item framing + indentation) stay within queue.MaxItem.
	var checks []resolve.Check
	checks = append(checks, resolve.Check{
		Name:    "short-fail",
		State:   resolve.CheckFailed,
		Summary: "short summary",
		Text:    "brief error output",
	})
	for i := range 8 {
		checks = append(checks, resolve.Check{
			Name:    "suite-" + strconv.Itoa(i),
			State:   resolve.CheckFailed,
			Summary: strings.Repeat("S", maxCheckSummary+500),
			Text:    strings.Repeat("line\n<failed>&detail\n", 4500),
		})
	}
	tk := resolveTask(ac, cfg, pr, resolve.Decision{Seq: 1, BaseSHA: strings.Repeat("b", 40), Checks: checks})
	if len(tk.PR.Checks) != 9 {
		t.Fatalf("len(Checks) = %d, want 9", len(tk.PR.Checks))
	}
	if tk.PR.Checks[0].Text != "brief error output" {
		t.Fatalf("small check Text = %q, want preserved", tk.PR.Checks[0].Text)
	}
	for i := 1; i < len(tk.PR.Checks); i++ {
		if len([]rune(tk.PR.Checks[i].Summary)) > maxCheckSummary+10 {
			t.Fatalf("check %d summary unexpectedly large: %d runes", i, len([]rune(tk.PR.Checks[i].Summary)))
		}
		if tk.PR.Checks[i].Text == "" {
			t.Fatalf("check %d Text dropped unexpectedly", i)
		}
	}
	encoded, err := queue.EncodeItem(queue.Item{Task: tk, Enqueued: queuedItemSampleTimestamp, Claims: 3})
	if err != nil {
		t.Fatal(err)
	}
	if len(encoded) > queue.MaxItem {
		t.Fatalf("encoded queue item bytes = %d, exceeds queue.MaxItem (%d)", len(encoded), queue.MaxItem)
	}
	q := queue.Dir{Root: t.TempDir()}
	if err := q.Push(tk); err != nil {
		t.Fatalf("Push(tk): %v", err)
	}
	claimed, _, ok, err := q.Claim()
	if err != nil || !ok || claimed.Task.ID != tk.ID {
		t.Fatalf("Claim(tk) = %+v, %v, %v", claimed.Task.ID, ok, err)
	}

	// Even when many threads create significant indentation overhead (where
	// compact task JSON stays below 240 KiB), Push + Claim remain within queue.MaxItem.
	var threads []resolve.Thread
	asks := []resolve.Comment{
		{Author: "o", AuthorType: "User", Body: strings.Repeat("a", 90)},
		{Author: "coderabbitai", AuthorType: "Bot", Body: strings.Repeat("b", 90)},
		{Author: "o", AuthorType: "User", Body: strings.Repeat("c", 90)},
	}
	for i := range 250 {
		threads = append(threads, resolve.Thread{
			ID:       "TH-" + strconv.Itoa(i),
			Path:     "pkg/sub/file_" + strconv.Itoa(i) + ".go",
			Line:     i + 1,
			Comments: asks,
			Pending:  asks,
		})
	}
	tkIndented := resolveTask(ac, cfg, pr, resolve.Decision{
		Seq:     2,
		BaseSHA: strings.Repeat("b", 40),
		Threads: threads,
		Checks: []resolve.Check{
			{Name: "ci-1", State: resolve.CheckFailed, Summary: "failed", Text: strings.Repeat("L", maxCheckText)},
			{Name: "ci-2", State: resolve.CheckFailed, Summary: "failed", Text: strings.Repeat("M", maxCheckText)},
			{Name: "ci-3", State: resolve.CheckFailed, Summary: "failed", Text: strings.Repeat("N", maxCheckText)},
		},
	})
	q2 := queue.Dir{Root: t.TempDir()}
	if err := q2.Push(tkIndented); err != nil {
		t.Fatalf("Push(tkIndented): %v", err)
	}
	entries, err := os.ReadDir(filepath.Join(q2.Root, "pending"))
	if err != nil || len(entries) != 1 {
		t.Fatalf("pending = %v, %v", entries, err)
	}
	info, err := os.Stat(filepath.Join(q2.Root, "pending", entries[0].Name()))
	if err != nil || info.Size() > queue.MaxItem {
		t.Fatalf("queued pending file size = %d (err=%v), exceeds queue.MaxItem (%d)", info.Size(), err, queue.MaxItem)
	}
	claimed2, _, ok, err := q2.Claim()
	if err != nil || !ok || claimed2.Task.ID != tkIndented.ID {
		t.Fatalf("Claim(tkIndented) = %q, ok=%v, err=%v", claimed2.Task.ID, ok, err)
	}

	// Single huge CheckRun.text still respects maxCheckText.
	huge := resolveTask(ac, cfg, pr, resolve.Decision{Seq: 1, Checks: []resolve.Check{{
		Name: "big", State: resolve.CheckFailed, Summary: "failed", Text: strings.Repeat("x", maxCheckText*2),
	}}})
	if huge.PR.Checks[0].Text == "" || len([]rune(huge.PR.Checks[0].Text)) > maxCheckText+10 {
		t.Fatalf("huge check Text runes = %d, want bounded near %d", len([]rune(huge.PR.Checks[0].Text)), maxCheckText)
	}

	if got := fitJSONString("abc", 2, 10); got != "" {
		t.Fatalf("fitJSONString(maxJSONBytes=2) = %q, want empty", got)
	}
	if got := fitJSONString("abc", 10, 0); got != "" {
		t.Fatalf("fitJSONString(maxRunes=0) = %q, want empty", got)
	}
	if got := fitJSONString("\n\n\n", 3, 3); got != "" {
		t.Fatalf("fitJSONString(escaped overflow) = %q, want empty", got)
	}
	if got := fitJSONString("ééé", 5, 3); got != "é" {
		t.Fatalf("fitJSONString(utf8 shrink) = %q, want é", got)
	}
	overBase := tk
	overBase.Ticket.Body = strings.Repeat("B", queue.MaxItem)
	overBase.PR.Checks = []task.Check{{ID: "C1", Name: "c", Summary: "s"}}
	fitCheckText(&overBase, []resolve.Check{{Name: "c", Text: "detail"}})
	if overBase.PR.Checks[0].Text != "" {
		t.Fatalf("fitCheckText when baseSize >= MaxItem set Text = %q", overBase.PR.Checks[0].Text)
	}

	nearCap := resolveTask(ac, cfg, pr, resolve.Decision{Seq: 1, Checks: []resolve.Check{{Name: "c", State: resolve.CheckFailed, Summary: "s"}}})
	sz, err := encodedQueueItemSize(nearCap)
	if err != nil {
		t.Fatal(err)
	}
	nearCap.Ticket.Body = strings.Repeat("B", queue.MaxItem-sz-10)
	fitCheckText(&nearCap, []resolve.Check{{Name: "c", Text: "detail"}})
	if nearCap.PR.Checks[0].Text != "" {
		t.Fatalf("fitCheckText when share <= 0 set Text = %q", nearCap.PR.Checks[0].Text)
	}

	withPrior := resolveTaskWithPrior(ac, cfg, pr, resolve.Decision{
		Seq:     1,
		BaseSHA: strings.Repeat("b", 40),
		Checks:  []resolve.Check{{Name: "c", State: resolve.CheckFailed, Summary: "s"}},
	}, true)
	priorBase, err := encodedQueueItemSize(withPrior)
	if err != nil {
		t.Fatal(err)
	}
	withPrior.Ticket.Body = strings.Repeat("B", queue.MaxItem-priorBase-512)
	fitCheckText(&withPrior, []resolve.Check{{Name: "c", Text: strings.Repeat("D", 1024)}})
	priorFit, err := encodedQueueItemSize(withPrior)
	if err != nil {
		t.Fatal(err)
	}
	if !withPrior.PR.PriorReviewed || withPrior.PR.Checks[0].Text == "" || priorFit > queue.MaxItem {
		t.Fatalf("resolveTaskWithPrior(true) size = %d (MaxItem %d), prior = %v, text = %q", priorFit, queue.MaxItem, withPrior.PR.PriorReviewed, withPrior.PR.Checks[0].Text)
	}

	// fitJSONStringTail preserves trailing failure lines when trimming multi-line CI logs.
	multiLineLog := strings.Repeat("build noise line\n", 50) + "FAIL: TestImportant\nexit status 1"
	gotTail := fitJSONStringTail(multiLineLog, 44, 1000)
	if !strings.Contains(gotTail, "FAIL: TestImportant") || !strings.HasSuffix(gotTail, "exit status 1") || strings.Contains(gotTail, "build noise line") {
		t.Fatalf("fitJSONStringTail() = %q; want trailing failure lines preserved", gotTail)
	}
	if got := fitJSONStringTail("abc", 2, 10); got != "" {
		t.Fatalf("fitJSONStringTail(maxJSONBytes=2) = %q, want empty", got)
	}
	if got := fitJSONStringTail("abc", 10, 0); got != "" {
		t.Fatalf("fitJSONStringTail(maxRunes=0) = %q, want empty", got)
	}
	if got := fitJSONStringTail("\n\n\n", 3, 3); got != "" {
		t.Fatalf("fitJSONStringTail(escaped overflow) = %q, want empty", got)
	}
	if got := fitJSONStringTail("ééé", 5, 3); got != "é" {
		t.Fatalf("fitJSONStringTail(utf8 shrink) = %q, want é", got)
	}
	if got := tailRunes("a\nb\nc", 3); got != "b\nc" {
		t.Fatalf("tailRunes(exact line boundary) = %q, want b\\nc", got)
	}
}

func TestPlanRoundHydratesFailedActionsJobLogsAndFallsBackOnDenied(t *testing.T) {
	t.Parallel()
	blobSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			http.Error(w, "leaked auth", http.StatusBadRequest)
			return
		}
		_, _ = w.Write([]byte("step 1 ok\nFAIL: TestBuild\nexit status 2\n"))
	}))
	t.Cleanup(blobSrv.Close)

	ready := func() map[string]any {
		pr := draftOnGitHub()
		pr["isDraft"] = false
		return pr
	}
	failed := checkRun("go", "COMPLETED", "FAILURE", "github-actions")
	failed["title"], failed["summary"] = "", "failure .github: Process completed with exit code 2"
	failed["detailsUrl"] = "https://github.com/o/r/actions/runs/99/job/555"

	f := &fakeGitHub{
		t:            t,
		pr:           ready(),
		checks:       []any{failed},
		jobLogStatus: map[string]int{"/repos/o/r/actions/jobs/555/logs": http.StatusFound},
		jobLogs:      map[string]string{"/repos/o/r/actions/jobs/555/logs": blobSrv.URL + "/blob/555"},
	}
	plan, _ := planOn(t, f)
	p, err := plan()
	if err != nil || p.Task == nil || len(p.Task.PR.Checks) != 1 {
		t.Fatalf("PlanRound(actions log) = %+v, %v", p, err)
	}
	if got := p.Task.PR.Checks[0].Text; !strings.Contains(got, "FAIL: TestBuild") || !strings.Contains(got, "exit status 2") {
		t.Fatalf("hydrated Check.Text = %q, want job log tail", got)
	}

	// 403 Forbidden falls back cleanly to GraphQL Summary without blocking PlanRound.
	f403 := &fakeGitHub{
		t:            t,
		pr:           ready(),
		checks:       []any{failed},
		jobLogStatus: map[string]int{"/repos/o/r/actions/jobs/555/logs": http.StatusForbidden},
	}
	plan403, _ := planOn(t, f403)
	p403, err := plan403()
	if err != nil || p403.Task == nil || len(p403.Task.PR.Checks) != 1 || p403.Task.PR.Checks[0].Text != "" || !strings.Contains(p403.Task.PR.Checks[0].Summary, "exit code 2") {
		t.Fatalf("PlanRound(403 fallback) = %+v, %v", p403, err)
	}
}

func TestPlanRoundSyncPriorReviewed(t *testing.T) {
	t.Parallel()
	baseSHA := strings.Repeat("b", 40)
	otherSHA := strings.Repeat("c", 40)
	prBody := func(adopted, withReview, withTrailer bool) map[string]any {
		comments := []any{}
		if withReview {
			comments = append(comments, reviewedSummary())
		}
		commits := []any{map[string]any{"commit": map[string]any{"oid": sha, "message": "feature work", "authoredDate": "2026-10-13T12:00:00Z"}}}
		if withTrailer {
			commits = []any{map[string]any{"commit": map[string]any{"oid": sha, "message": "sync main\n\nAgy-Sync: 1", "authoredDate": "2026-10-13T12:00:00Z"}}}
		}
		headRef := "agy/KW-1"
		body := publish.AgentMarker + "\nThe change."
		if adopted {
			headRef = "feat/adopted"
			body = "Owner PR without agent marker."
		}
		return map[string]any{
			"id": "PR_kw", "isDraft": false, "number": 7, "url": "https://github.com/o/r/pull/7", "title": "Feat",
			"state": "OPEN", "headRefName": headRef, "headRefOid": sha, "baseRefName": "main", "baseRefOid": strings.Repeat("f", 40),
			"baseRef":   map[string]any{"target": map[string]any{"oid": baseSHA}},
			"mergeable": "CONFLICTING", "mergeStateStatus": "DIRTY",
			"author":        map[string]any{"login": "jkjamies", "__typename": "User"},
			"body":          body,
			"labels":        map[string]any{"nodes": []any{}},
			"timelineItems": map[string]any{"nodes": []any{}},
			"readied":       map[string]any{"nodes": []any{}},
			"reviews":       map[string]any{"nodes": []any{}},
			"commits":       map[string]any{"nodes": commits},
			"comments":      map[string]any{"nodes": comments},
			"reviewThreads": map[string]any{"totalCount": 0, "nodes": []any{}},
		}
	}

	cases := []struct {
		name           string
		adopted        bool
		publishedHead  string
		cleanMergeHead string
		syncedHead     string
		unreviewed     bool
		withReview     bool
		withTrailer    bool
		wantPrior      bool
	}{
		{name: "adopted without prior review", adopted: true, wantPrior: false},
		{name: "adopted with CodeRabbit summary review", adopted: true, withReview: true, wantPrior: true},
		{name: "adopted with prior agent trailer only", adopted: true, withTrailer: true, wantPrior: false},
		{name: "agent opened with matching published head", adopted: false, publishedHead: sha, wantPrior: true},
		{name: "agent opened with matching clean merge head", adopted: false, cleanMergeHead: sha, wantPrior: true},
		{name: "agent opened with matching synced head without review", adopted: false, syncedHead: sha, wantPrior: false},
		{name: "manual push on agent branch without prior review", adopted: false, publishedHead: otherSHA, withTrailer: true, wantPrior: false},
		{name: "manual push on agent branch with CodeRabbit summary review", adopted: false, publishedHead: otherSHA, withReview: true, wantPrior: true},
		{name: "agent branch without published head or review", adopted: false, wantPrior: false},
		{name: "agent held unreviewed without GitHub review", adopted: false, publishedHead: sha, unreviewed: true, wantPrior: false},
		{name: "agent held unreviewed with CodeRabbit summary review", adopted: false, publishedHead: sha, unreviewed: true, withReview: true, wantPrior: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeGitHub{t: t, pr: prBody(tc.adopted, tc.withReview, tc.withTrailer), behindBy: 1}
			ac, cfg, dirs := appOn(t, f)
			rec := prRecord{
				HeadSHA:        sha,
				At:             time.Now(),
				PublishedHead:  tc.publishedHead,
				CleanMergeHead: tc.cleanMergeHead,
				SyncedHead:     tc.syncedHead,
				Adopted:        tc.adopted,
				Unreviewed:     tc.unreviewed,
			}
			if tc.adopted {
				rec.Branch = "feat/adopted"
			}
			if err := writePRRecord(dirs.pr(cfg.Name, 7), rec); err != nil {
				t.Fatal(err)
			}
			plan, err := PlanRoundWith(context.Background(), ac, cfg, dirs, 7, RoundOptions{Sync: true})
			if err != nil || plan.Task == nil || plan.Task.PR == nil || plan.Task.PR.BaseSHA != baseSHA {
				t.Fatalf("PlanRoundWith = %+v, %v", plan, err)
			}
			if plan.Task.PR.PriorReviewed != tc.wantPrior {
				t.Fatalf("PR.PriorReviewed = %v, want %v", plan.Task.PR.PriorReviewed, tc.wantPrior)
			}
		})
	}

	t.Run("setPublishedHead updates watermark for PlanRoundWith", func(t *testing.T) {
		f := &fakeGitHub{t: t, pr: prBody(false, false, false), behindBy: 1}
		ac, cfg, dirs := appOn(t, f)
		prPath := dirs.pr(cfg.Name, 7)
		if err := setPublishedHead(prPath, sha); err != nil {
			t.Fatal(err)
		}
		plan, err := PlanRoundWith(context.Background(), ac, cfg, dirs, 7, RoundOptions{Sync: true})
		if err != nil || plan.Task == nil || plan.Task.PR == nil || !plan.Task.PR.PriorReviewed {
			t.Fatalf("PlanRoundWith after setPublishedHead = %+v, %v", plan, err)
		}
	})

	t.Run("finishSyncRecord requires prior coverage for clean merge PublishedHead", func(t *testing.T) {
		for _, tc := range []struct {
			name               string
			cleanMerge         bool
			verifiedCleanMerge bool
			priorReviewed      bool
			wantPublished      bool
		}{
			{name: "unreviewed clean merge does not mark PublishedHead", cleanMerge: true, verifiedCleanMerge: true, priorReviewed: false, wantPublished: false},
			{name: "reviewed clean merge records PublishedHead", cleanMerge: true, verifiedCleanMerge: true, priorReviewed: true, wantPublished: true},
			{name: "spoofed clean merge without publisher verification does not mark PublishedHead", cleanMerge: true, verifiedCleanMerge: false, priorReviewed: true, wantPublished: false},
			{name: "unreviewed non-clean merge records PublishedHead after CLI review", cleanMerge: false, verifiedCleanMerge: false, priorReviewed: false, wantPublished: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				nextBaseSHA := strings.Repeat("d", 40)
				pr := prBody(false, false, false)
				setBaseSHA(pr, nextBaseSHA)
				f := &fakeGitHub{t: t, pr: pr, behindBy: 1}
				ac, cfg, dirs := appOn(t, f)
				prPath := dirs.pr(cfg.Name, 7)
				if err := writePRRecord(prPath, prRecord{HeadSHA: otherSHA, At: time.Now()}); err != nil {
					t.Fatal(err)
				}
				tk := task.Task{
					ID: "kw-pr7-r1",
					PR: &task.PullRequest{Number: 7, HeadSHA: otherSHA, BaseSHA: baseSHA, Round: 1, PriorReviewed: tc.priorReviewed},
				}
				res := task.Result{MergeParent: baseSHA, CleanMerge: tc.cleanMerge}
				if err := finishSyncRecord(prPath, tk, res, sha, tc.verifiedCleanMerge); err != nil {
					t.Fatal(err)
				}
				rec, err := readPRRecord(prPath)
				if err != nil {
					t.Fatal(err)
				}
				wantHead := ""
				if tc.wantPublished {
					wantHead = sha
				}
				if rec.PublishedHead != wantHead || rec.SyncedHead != sha {
					t.Fatalf("prRecord = PublishedHead:%q SyncedHead:%q, want PublishedHead:%q SyncedHead:%q", rec.PublishedHead, rec.SyncedHead, wantHead, sha)
				}
				plan, err := PlanRoundWith(context.Background(), ac, cfg, dirs, 7, RoundOptions{Sync: true})
				if err != nil || plan.Task == nil || plan.Task.PR == nil {
					t.Fatalf("PlanRoundWith = %+v, %v", plan, err)
				}
				if plan.Task.PR.PriorReviewed != tc.wantPublished {
					t.Fatalf("PR.PriorReviewed = %v, want %v", plan.Task.PR.PriorReviewed, tc.wantPublished)
				}
			})
		}
	})

	t.Run("unsettled CodeRabbit summary does not grant PriorReviewed", func(t *testing.T) {
		pr := prBody(true, false, false)
		sum := reviewedSummary()
		sum["updatedAt"] = time.Now().UTC().Format(time.RFC3339)
		pr["comments"] = map[string]any{"nodes": []any{sum}}
		f := &fakeGitHub{t: t, pr: pr, behindBy: 1}
		ac, cfg, dirs := appOn(t, f)
		if err := writePRRecord(dirs.pr(cfg.Name, 7), prRecord{HeadSHA: sha, At: time.Now(), Adopted: true, Branch: "feat/adopted"}); err != nil {
			t.Fatal(err)
		}
		plan, err := PlanRoundWith(context.Background(), ac, cfg, dirs, 7, RoundOptions{Sync: true})
		if err != nil || plan.Task == nil || plan.Task.PR == nil {
			t.Fatalf("PlanRoundWith = %+v, %v", plan, err)
		}
		if plan.Task.PR.PriorReviewed {
			t.Fatalf("PR.PriorReviewed = true before settle elapsed, want false")
		}
	})
}

func TestPublishRefusesResolveWhenPRMergedOrClosed(t *testing.T) {
	t.Parallel()
	states := []struct {
		name string
		pull map[string]any
		want string
	}{
		{name: "merged", pull: map[string]any{"state": "closed", "merged": true}, want: "merged"},
		{name: "closed", pull: map[string]any{"state": "closed", "merged": false}, want: "closed"},
	}
	results := []struct {
		name string
		res  task.Result
	}{
		{
			name: "ReadyForPR patch",
			res: task.Result{
				Outcome: task.ReadyForPR,
				Reason:  "fixed the review item",
				BaseSHA: sha,
				Patch:   "change.patch",
				Threads: []task.ThreadOutcome{{ID: "T1", Verdict: task.VerdictFixed, Note: "done"}},
			},
		},
		{
			name: "answer-only",
			res: task.Result{
				Outcome: task.ReadyForPR,
				Reason:  "the agent answered every thread without changing anything",
				Threads: []task.ThreadOutcome{{ID: "T1", Verdict: task.VerdictInvalid, Note: "'feed' is the correct spelling"}},
			},
		},
		{
			name: "NeedsHuman",
			res: task.Result{
				Outcome: task.NeedsHuman,
				Reason:  "the ask is unclear",
			},
		},
	}
	for _, st := range states {
		for _, tc := range results {
			t.Run(st.name+" "+tc.name, func(t *testing.T) {
				f := &fakeGitHub{t: t, pull: st.pull}
				ac, cfg, dirs := appOn(t, f)
				pr, d := decision()
				tk := resolveTask(ac, cfg, pr, d)
				tk.Issued = issued
				res := tc.res
				res.TaskID = tk.ID
				writeResult(t, dirs.out(tk.ID), res)
				if res.Patch != "" {
					if err := os.WriteFile(filepath.Join(dirs.out(tk.ID), res.Patch), []byte("diff --git a/a b/a\n"), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				_, err := Publish(context.Background(), ac, tk, cfg, dirs)
				if !errors.Is(err, ErrPRNotOpen) {
					t.Fatalf("Publish() error = %v, want %v", err, ErrPRNotOpen)
				}
				if !strings.Contains(err.Error(), st.want) {
					t.Fatalf("Publish() error = %v, want %q in message", err, st.want)
				}
				if w := f.writes(); len(w) != 0 {
					t.Fatalf("writes = %v, want none when PR is %s", w, st.want)
				}
			})
		}
	}
}

func TestObservePRAndPlanRoundReviewTelemetryDedup(t *testing.T) {
	t.Parallel()
	pr := draftOnGitHub()
	pr["isDraft"], pr["mergeable"], pr["mergeStateStatus"] = false, "MERGEABLE", "BEHIND"
	setBaseSHA(pr, strings.Repeat("a", 40))
	pr["reviews"] = map[string]any{"nodes": []any{
		map[string]any{
			"author": map[string]any{"login": "coderabbitai", "__typename": "Bot"},
			"state":  "COMMENTED", "body": "ok", "submittedAt": "2026-10-13T12:04:00Z",
			"commit": map[string]any{"oid": sha},
		},
	}}
	pr["reviewThreads"] = map[string]any{"totalCount": 3, "nodes": []any{
		map[string]any{
			"id": "PRRT_cr1", "isResolved": false, "path": "a.go", "line": 10,
			"first": map[string]any{"nodes": []any{map[string]any{
				"databaseId": 101, "author": map[string]any{"login": "coderabbitai", "__typename": "Bot"},
				"body": "_⚠️ Potential issue_ | _🟠 Major_\nFix race", "createdAt": "2026-10-13T12:04:00Z", "updatedAt": "2026-10-13T12:04:00Z",
			}}},
			"recent": map[string]any{"nodes": []any{map[string]any{
				"databaseId": 101, "author": map[string]any{"login": "coderabbitai", "__typename": "Bot"},
				"body": "_⚠️ Potential issue_ | _🟠 Major_\nFix race", "createdAt": "2026-10-13T12:04:00Z", "updatedAt": "2026-10-13T12:04:00Z",
			}}},
		},
		map[string]any{
			"id": "PRRT_cr2", "isResolved": false, "path": "b.go", "line": 20,
			"first": map[string]any{"nodes": []any{map[string]any{
				"databaseId": 102, "author": map[string]any{"login": "coderabbitai", "__typename": "Bot"},
				"body": "_🧹 Nitpick (assertive)_\nRename var", "createdAt": "2026-10-13T12:04:00Z", "updatedAt": "2026-10-13T12:04:00Z",
			}}},
			"recent": map[string]any{"nodes": []any{map[string]any{
				"databaseId": 102, "author": map[string]any{"login": "coderabbitai", "__typename": "Bot"},
				"body": "_🧹 Nitpick (assertive)_\nRename var", "createdAt": "2026-10-13T12:04:00Z", "updatedAt": "2026-10-13T12:04:00Z",
			}}},
		},
		map[string]any{
			"id": "PRRT_copilot", "isResolved": false, "path": "c.go", "line": 5,
			"first": map[string]any{"nodes": []any{map[string]any{
				"databaseId": 103, "author": map[string]any{"login": "copilot-pull-request-reviewer", "__typename": "Bot"},
				"body": "**Critical**\nOther bot", "createdAt": "2026-10-13T12:04:00Z", "updatedAt": "2026-10-13T12:04:00Z",
			}}},
			"recent": map[string]any{"nodes": []any{map[string]any{
				"databaseId": 103, "author": map[string]any{"login": "copilot-pull-request-reviewer", "__typename": "Bot"},
				"body": "**Critical**\nOther bot", "createdAt": "2026-10-13T12:04:00Z", "updatedAt": "2026-10-13T12:04:00Z",
			}}},
		},
	}}
	f := &fakeGitHub{t: t, pr: pr, behindBy: 1}
	ac, cfg, dirs := appOn(t, f)

	plan, err := PlanRoundWith(context.Background(), ac, cfg, dirs, 7, RoundOptions{Sync: true})
	if err != nil || plan.Task == nil || plan.Task.PR == nil {
		t.Fatalf("PlanRoundWith = %+v, %v", plan, err)
	}
	wantDelta := task.ReviewStats{PRReviews: 1, Major: 1, Nitpick: 1}
	if plan.ReviewTelemetry.Delta != wantDelta {
		t.Fatalf("PlanRoundWith ReviewTelemetry.Delta = %+v, want %+v", plan.ReviewTelemetry.Delta, wantDelta)
	}
	if len(plan.Task.PR.Threads) != 2 {
		t.Fatalf("Task.PR.Threads len = %d, want 2 endorsed CodeRabbit threads", len(plan.Task.PR.Threads))
	}
	for _, th := range plan.Task.PR.Threads {
		if !th.ByCodeRabbit {
			t.Errorf("thread %+v ByCodeRabbit = false, want true", th)
		}
	}

	// Second pass deduplicates against CountedHeads / CountedThreads on disk.
	plan2, err := PlanRoundWith(context.Background(), ac, cfg, dirs, 7, RoundOptions{Sync: true})
	if err != nil {
		t.Fatalf("second PlanRoundWith error = %v", err)
	}
	if plan2.ReviewTelemetry.Delta != (task.ReviewStats{}) {
		t.Fatalf("second PlanRoundWith delta = %+v, want zero", plan2.ReviewTelemetry.Delta)
	}

	// New head & thread observed via ObservePRWith, skipping any IDs present in prior.
	head2 := strings.Repeat("d", 40)
	head3 := strings.Repeat("e", 40)
	pr["reviews"] = map[string]any{"nodes": []any{
		map[string]any{
			"author": map[string]any{"login": "coderabbitai", "__typename": "Bot"},
			"state":  "COMMENTED", "body": "r2", "submittedAt": "2026-10-13T12:10:00Z",
			"commit": map[string]any{"oid": head2},
		},
		map[string]any{
			"author": map[string]any{"login": "coderabbitai", "__typename": "Bot"},
			"state":  "COMMENTED", "body": "r3", "submittedAt": "2026-10-13T12:12:00Z",
			"commit": map[string]any{"oid": head3},
		},
	}}
	threads := pr["reviewThreads"].(map[string]any)["nodes"].([]any)
	threads = append(threads, map[string]any{
		"id": "PRRT_cr3", "isResolved": false, "path": "d.go", "line": 1,
		"first": map[string]any{"nodes": []any{map[string]any{
			"databaseId": 104, "author": map[string]any{"login": "coderabbitai", "__typename": "Bot"},
			"body": "_🔴 Critical_\nLeak", "createdAt": "2026-10-13T12:10:00Z", "updatedAt": "2026-10-13T12:10:00Z",
		}}},
		"recent": map[string]any{"nodes": []any{map[string]any{
			"databaseId": 104, "author": map[string]any{"login": "coderabbitai", "__typename": "Bot"},
			"body": "_🔴 Critical_\nLeak", "createdAt": "2026-10-13T12:10:00Z", "updatedAt": "2026-10-13T12:10:00Z",
		}}},
	})
	pr["reviewThreads"].(map[string]any)["nodes"] = threads

	obs, err := ObservePRWith(context.Background(), ac, cfg, dirs, 7, PRReviewSeen{Heads: []string{head3}})
	if err != nil {
		t.Fatalf("ObservePRWith error = %v", err)
	}
	wantObs := task.ReviewStats{PRReviews: 1, Critical: 1}
	if obs.Delta != wantObs {
		t.Fatalf("ObservePRWith Delta = %+v, want %+v", obs.Delta, wantObs)
	}
	if _, err := ObservePR(context.Background(), ac, cfg, dirs, 0); err == nil {
		t.Fatalf("ObservePR(0) = nil, want validation error")
	}
	obsRepeat, err := ObservePR(context.Background(), ac, cfg, dirs, 7)
	if err != nil {
		t.Fatalf("ObservePR repeat error = %v", err)
	}
	if obsRepeat.Delta != (task.ReviewStats{PRReviews: 1}) {
		t.Fatalf("ObservePR repeat Delta = %+v, want PRReviews=1 (head3)", obsRepeat.Delta)
	}
}

func TestPublishRecordsReviewDispositionsAndDedup(t *testing.T) {
	t.Parallel()
	f := &fakeGitHub{t: t}
	ac, cfg, dirs := appOn(t, f)
	tk := task.Task{
		ID:      "kw-pr7-r1",
		Kind:    task.KindResolve,
		Repo:    cfg.Name,
		BaseRef: "main",
		Issued:  issued,
		PR: &task.PullRequest{
			Number:  7,
			HeadRef: "agy/KW-1",
			HeadSHA: sha,
			Round:   1,
			Threads: []task.Thread{
				{ID: "T1", NodeID: "PRRT_1", CommentID: 1, Path: "a.go", Line: 1, ByBot: true, ByCodeRabbit: true},
				{ID: "T2", NodeID: "PRRT_2", CommentID: 2, Path: "b.go", Line: 2, ByBot: true, ByCodeRabbit: true},
				{ID: "T3", NodeID: "PRRT_3", CommentID: 3, Path: "c.go", Line: 3, ByBot: true, ByCodeRabbit: true},
				{ID: "T4", NodeID: "PRRT_copilot", CommentID: 4, Path: "d.go", Line: 4, ByBot: true, ByCodeRabbit: false},
			},
		},
	}
	// Pre-seed Commit & Problems so Publish answers threads without needing git push.
	seed := Published{
		PR:       7,
		Branch:   "agy/KW-1",
		Commit:   sha,
		Issued:   issued,
		Problems: []string{"previous temporary failure"},
	}
	if err := os.MkdirAll(filepath.Dir(dirs.record(tk.ID)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(dirs.record(tk.ID), seed); err != nil {
		t.Fatal(err)
	}
	writeResult(t, dirs.out(tk.ID), task.Result{
		TaskID:  tk.ID,
		Outcome: task.ReadyForPR,
		Reason:  "handled threads",
		Threads: []task.ThreadOutcome{
			{ID: "T1", Verdict: task.VerdictFixed, Note: "fixed"},
			{ID: "T2", Verdict: task.VerdictInvalid, Note: "false positive"},
			{ID: "T3", Verdict: task.VerdictNeedsPerson, Note: "unclear"},
			{ID: "T4", Verdict: task.VerdictFixed, Note: "copilot fixed"},
		},
	})
	pub, err := Publish(context.Background(), ac, tk, cfg, dirs)
	if err != nil {
		t.Fatalf("Publish() error = %v", err)
	}
	want := task.ReviewStats{Accepted: 1, Rejected: 1, Escalated: 1}
	if pub.ReviewStats != want {
		t.Fatalf("pub.ReviewStats = %+v, want %+v", pub.ReviewStats, want)
	}
	if len(pub.ReviewDispositions) != 3 {
		t.Fatalf("pub.ReviewDispositions = %+v, want 3 CodeRabbit dispositions", pub.ReviewDispositions)
	}
	// Calling Publish again returns ErrAlreadyPublished without duplicating counts.
	pub2, err := Publish(context.Background(), ac, tk, cfg, dirs)
	if !errors.Is(err, ErrAlreadyPublished) {
		t.Fatalf("second Publish() err = %v, want ErrAlreadyPublished", err)
	}
	if pub2.ReviewStats != want {
		t.Fatalf("second Publish().ReviewStats = %+v, want %+v", pub2.ReviewStats, want)
	}

	// Round 2 NeedsHuman handoff tallies CodeRabbit threads as Escalated once.
	tk2 := tk
	tk2.ID = "kw-pr7-r2"
	tk2.PR = &task.PullRequest{
		Number:  7,
		HeadRef: "agy/KW-1",
		HeadSHA: sha,
		Round:   2,
		Threads: []task.Thread{
			{ID: "T1", NodeID: "PRRT_1", CommentID: 1, Path: "a.go", Line: 1, ByBot: true, ByCodeRabbit: true},
			{ID: "T2", CommentID: 2, Path: "b.go", Line: 2, ByBot: false, ByCodeRabbit: true},
		},
	}
	writeResult(t, dirs.out(tk2.ID), task.Result{
		TaskID:  tk2.ID,
		Outcome: task.NeedsHuman,
		Reason:  "requires product call",
	})
	pubNH, err := Publish(context.Background(), ac, tk2, cfg, dirs)
	if err != nil {
		t.Fatalf("Publish(NeedsHuman) error = %v", err)
	}
	if pubNH.ReviewStats != (task.ReviewStats{Escalated: 2}) {
		t.Fatalf("NeedsHuman ReviewStats = %+v, want Escalated=2", pubNH.ReviewStats)
	}
	countedDisps, err := readCountedDispositions(dirs.pr(cfg.Name, 7))
	if err != nil {
		t.Fatalf("readCountedDispositions() error = %v", err)
	}
	for _, wantKey := range []string{"PRRT_1:2", "T2:2"} {
		if !countedDisps[wantKey] {
			t.Fatalf("CountedDispositions missing %q after NeedsHuman publish: %+v", wantKey, countedDisps)
		}
	}
	// Reissuing the same NeedsHuman round must not double-count those dispositions.
	tk2Retry := tk2
	tk2Retry.ID = "kw-pr7-r2-retry"
	writeResult(t, dirs.out(tk2Retry.ID), task.Result{
		TaskID:  tk2Retry.ID,
		Outcome: task.NeedsHuman,
		Reason:  "still needs human",
	})
	pubNH2, err := Publish(context.Background(), ac, tk2Retry, cfg, dirs)
	if err != nil {
		t.Fatalf("Publish(NeedsHuman retry) error = %v", err)
	}
	if pubNH2.ReviewStats != (task.ReviewStats{}) || len(pubNH2.ReviewDispositions) != 0 {
		t.Fatalf("NeedsHuman retry double-counted stats=%+v disps=%+v", pubNH2.ReviewStats, pubNH2.ReviewDispositions)
	}
}

func TestPlanRoundPRTelemetrySurvivesConflictAndFailure(t *testing.T) {
	t.Parallel()
	// Conflict timestamp update must not overwrite PR review telemetry, and a failed
	// acting step must leave CountedHeads/CountedThreads untouched for retry.
	pr := draftOnGitHub()
	pr["isDraft"], pr["mergeable"], pr["mergeStateStatus"] = false, "CONFLICTING", "DIRTY"
	setBaseSHA(pr, strings.Repeat("a", 40))
	pr["reviews"] = map[string]any{"nodes": []any{
		map[string]any{
			"author": map[string]any{"login": "coderabbitai", "__typename": "Bot"},
			"state":  "COMMENTED", "body": "ok", "submittedAt": "2020-01-01T00:00:00Z",
			"commit": map[string]any{"oid": sha},
		},
	}}
	pr["reviewThreads"] = map[string]any{"totalCount": 1, "nodes": []any{
		map[string]any{
			"id": "PRRT_cr_conf", "isResolved": true, "path": "a.go", "line": 1,
			"first": map[string]any{"nodes": []any{map[string]any{
				"databaseId": 201, "author": map[string]any{"login": "coderabbitai", "__typename": "Bot"},
				"body": "_🟡 Minor_\nResolve conflict", "createdAt": "2020-01-01T00:00:00Z", "updatedAt": "2020-01-01T00:00:00Z",
			}}},
			"recent": map[string]any{"nodes": []any{map[string]any{
				"databaseId": 201, "author": map[string]any{"login": "coderabbitai", "__typename": "Bot"},
				"body": "_🟡 Minor_\nResolve conflict", "createdAt": "2020-01-01T00:00:00Z", "updatedAt": "2020-01-01T00:00:00Z",
			}}},
		},
	}}
	f := &fakeGitHub{t: t, pr: pr, behindBy: 1}
	ac, cfg, dirs := appOn(t, f)

	plan1, err := PlanRound(context.Background(), ac, cfg, dirs, 7)
	if err != nil {
		t.Fatalf("conflict PlanRound error = %v", err)
	}
	want := task.ReviewStats{PRReviews: 1, Minor: 1}
	if plan1.ReviewTelemetry.Delta != want {
		t.Fatalf("conflict PlanRound Delta = %+v, want %+v", plan1.ReviewTelemetry.Delta, want)
	}
	rec, err := readPRRecord(dirs.pr(cfg.Name, 7))
	if err != nil {
		t.Fatal(err)
	}
	if rec.ConflictFirstSeen.IsZero() || len(rec.CountedHeads) != 1 || len(rec.CountedThreads) != 1 {
		t.Fatalf("prRecord after conflict PlanRound = %+v, want ConflictFirstSeen + CountedHeads + CountedThreads", rec)
	}
	plan2, err := PlanRound(context.Background(), ac, cfg, dirs, 7)
	if err != nil {
		t.Fatalf("second conflict PlanRound error = %v", err)
	}
	if plan2.ReviewTelemetry.Delta != (task.ReviewStats{}) || len(plan2.ReviewTelemetry.Telemetry.ReviewedHeads) != 1 || len(plan2.ReviewTelemetry.Telemetry.BotThreads) != 1 {
		t.Fatalf("second PlanRound ReviewTelemetry = %+v, want empty Delta with full Telemetry snapshot", plan2.ReviewTelemetry)
	}

	// Failing promote (ErrActing) must not mark CountedHeads/CountedThreads on disk.
	prDraft := draftOnGitHub()
	prDraft["comments"] = map[string]any{"nodes": []any{reviewedSummary()}}
	prDraft["reviews"] = pr["reviews"]
	prDraft["reviewThreads"] = map[string]any{"totalCount": 1, "nodes": []any{
		map[string]any{
			"id": "PRRT_cr_fail", "isResolved": true, "path": "b.go", "line": 2,
			"first": map[string]any{"nodes": []any{map[string]any{
				"databaseId": 202, "author": map[string]any{"login": "coderabbitai", "__typename": "Bot"},
				"body": "_🔴 Critical_\nFix", "createdAt": "2020-01-01T00:00:00Z", "updatedAt": "2020-01-01T00:00:00Z",
			}}},
			"recent": map[string]any{"nodes": []any{map[string]any{
				"databaseId": 202, "author": map[string]any{"login": "coderabbitai", "__typename": "Bot"},
				"body": "_🔴 Critical_\nFix", "createdAt": "2020-01-01T00:00:00Z", "updatedAt": "2020-01-01T00:00:00Z",
			}}},
		},
	}}
	f2 := &fakeGitHub{t: t, pr: prDraft, failOn: "ready"}
	ac2, cfg2, dirs2 := appOn(t, f2)
	if _, err := PlanRound(context.Background(), ac2, cfg2, dirs2, 7); !errors.Is(err, ErrActing) {
		t.Fatalf("failing promote PlanRound err = %v, want ErrActing", err)
	}
	rec2, err := readPRRecord(dirs2.pr(cfg2.Name, 7))
	if err != nil {
		t.Fatal(err)
	}
	if len(rec2.CountedHeads) != 0 || len(rec2.CountedThreads) != 0 {
		t.Fatalf("after failed PlanRound CountedHeads=%v CountedThreads=%v, want empty", rec2.CountedHeads, rec2.CountedThreads)
	}
	f2.failOn = ""
	planRetry, err := PlanRound(context.Background(), ac2, cfg2, dirs2, 7)
	if err != nil {
		t.Fatalf("retry PlanRound error = %v", err)
	}
	if !planRetry.Promoted || planRetry.ReviewTelemetry.Delta != (task.ReviewStats{PRReviews: 1, Critical: 1}) {
		t.Fatalf("retry PlanRound = Promoted=%v Delta=%+v, want Promoted + PRReviews=1 Critical=1", planRetry.Promoted, planRetry.ReviewTelemetry.Delta)
	}
}

func TestSaveResolvePublishedWaitsForMarker(t *testing.T) {
	t.Parallel()
	dirs := dirsFor(t)
	prPath := dirs.pr("repo", 7)
	if err := writePRRecord(prPath, prRecord{}); err != nil {
		t.Fatal(err)
	}
	pub := Published{
		PR:                 7,
		Answered:           true,
		ReviewStats:        task.ReviewStats{Accepted: 1},
		ReviewDispositions: []ReviewDisposition{{Key: "PRRT_1:1", Verdict: task.VerdictFixed}},
	}
	parentFile := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(parentFile, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := saveResolvePublished(filepath.Join(parentFile, "marker.json"), prPath, &pub); err == nil {
		t.Fatal("saveResolvePublished to unwritable marker succeeded, want error")
	}
	seenBefore, err := readCountedDispositions(prPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(seenBefore) != 0 {
		t.Fatalf("CountedDispositions recorded before marker saved: %v", seenBefore)
	}
	markerPath := dirs.record("task-f5")
	if err := os.MkdirAll(filepath.Dir(markerPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := saveResolvePublished(markerPath, prPath, &pub); err != nil {
		t.Fatalf("saveResolvePublished to valid marker error = %v", err)
	}
	seenAfter, err := readCountedDispositions(prPath)
	if err != nil {
		t.Fatal(err)
	}
	if !seenAfter["PRRT_1:1"] {
		t.Fatalf("CountedDispositions after marker save = %v, want PRRT_1:1", seenAfter)
	}
}
