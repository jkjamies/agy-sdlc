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
		CapLabel: "needs-human", CommitAuthor: "bot", API: srv.URL}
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

func TestWithoutDraftsANewPullRequestOpensReadyWithoutAskingHumanReviewers(t *testing.T) {
	t.Parallel()
	f := &fakeGitHub{t: t, noDrafts: true}
	p, err := publishPushed(t, f, Published{})
	if err != nil || p.PR != 7 || p.Draft || !p.Labeled || p.ReviewRequested {
		t.Fatalf("Publish() = %+v, %v", p, err)
	}
	want := "POST /repos/o/r/pulls|POST /repos/o/r/pulls|POST /repos/o/r/issues/7/labels"
	if got := strings.Join(f.writes(), "|"); got != want {
		t.Fatalf("writes = %v, want %v", got, want)
	}
}

func TestARetryLabelsAPullRequestOpenedReady(t *testing.T) {
	t.Parallel()
	// Opened ready, as where a repository can't have drafts, and the
	// publisher stopped before labelling it.
	f := &fakeGitHub{t: t}
	p, err := publishPushed(t, f, Published{PR: 7, URL: "https://github.com/o/r/pull/7"})
	if err != nil || !p.Labeled || p.ReviewRequested {
		t.Fatalf("Publish() = %+v, %v", p, err)
	}
	want := "POST /repos/o/r/issues/7/labels"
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

func readyOnGitHub(comments ...map[string]any) map[string]any {
	pr := draftOnGitHub(comments...)
	pr["isDraft"] = false
	return pr
}

func readyNoteComment(head string) map[string]any {
	return map[string]any{
		"databaseId": 55,
		"author":     map[string]any{"login": "jkjamies", "__typename": "User"},
		"body":       publish.ReadyNote(head, "CodeRabbit reviewed it."),
		"createdAt":  "2026-10-13T12:04:00Z",
		"updatedAt":  "2026-10-13T12:04:00Z",
	}
}

func TestDraftToReadyTwoStepHandoff(t *testing.T) {
	t.Parallel()
	// Draft CI-fix round spends zero CodeRabbit asks while Draft.
	failedCI := checkRun("ci", "COMPLETED", "FAILURE", "github-actions")
	failedCI["title"], failedCI["summary"] = "build failed", "exit status 1"
	fCI := &fakeGitHub{t: t, pr: draftOnGitHub(), checks: []any{failedCI}}
	acCI, cfgCI, dirsCI := appOn(t, fCI)
	cfgCI.CodeRabbitVerify = true
	pCI, err := PlanRoundWith(context.Background(), acCI, cfgCI, dirsCI, 7, RoundOptions{Risk: "high"})
	if err != nil || pCI.Task == nil || pCI.Asked || pCI.MarkedReady || pCI.Promoted || len(fCI.writes()) != 0 {
		t.Fatalf("Draft CI-fix PlanRoundWith = %+v, %v, writes=%v; want fix task with zero CodeRabbit asks", pCI, err, fCI.writes())
	}

	// Step 1: once Draft checks settle, MarkReady runs without asking CodeRabbit
	// or requesting human reviewers yet, and records ReadyAt.
	pr := draftOnGitHub()
	f := &fakeGitHub{t: t, pr: pr}
	plan, dirs := planOn(t, f)
	p1, err := plan()
	if err != nil || !p1.MarkedReady || p1.Promoted || p1.Asked || p1.Task != nil || p1.HandedOff {
		t.Fatalf("Step 1 PlanRound() = %+v, %v", p1, err)
	}
	if got := strings.Join(f.writes(), "|"); got != "POST /graphql ready" {
		t.Fatalf("Step 1 writes = %v, want POST /graphql ready alone", got)
	}
	rec, err := readPRRecord(dirs.prPath("kw", 7, "", "o", "r"))
	if err != nil || rec.ReadyAt.IsZero() || rec.ReadyHandedOff {
		t.Fatalf("prRecord after Step 1 = %+v, %v; want ReadyAt set and ReadyHandedOff false", rec, err)
	}

	// Ready pass 1 (unreviewed): posts @coderabbitai review once.
	pr["isDraft"] = false
	pAsk, err := plan()
	if err != nil || !pAsk.Asked || pAsk.MarkedReady || pAsk.Promoted {
		t.Fatalf("Ready ask PlanRound() = %+v, %v", pAsk, err)
	}
	if bodies := f.commentBodies(); len(bodies) != 1 || !strings.HasPrefix(bodies[0], "@coderabbitai review\n") {
		t.Fatalf("Ready ask comments = %q", bodies)
	}

	// Ready pass 2 (CodeRabbit reviewed): Step 2 requests reviewers, posts ReadyNote,
	// and persists ReadyHandedOff.
	pr["comments"] = map[string]any{"nodes": []any{reviewedSummary()}}
	p2, err := plan()
	if err != nil || !p2.Promoted || p2.MarkedReady || p2.Asked || p2.Task != nil || p2.HandedOff {
		t.Fatalf("Step 2 PlanRound() = %+v, %v", p2, err)
	}
	want := "POST /graphql ready|POST /repos/o/r/issues/7/comments|POST /repos/o/r/pulls/7/requested_reviewers|POST /repos/o/r/issues/7/comments"
	if got := strings.Join(f.writes(), "|"); got != want {
		t.Fatalf("writes = %v, want %v", got, want)
	}
	if asked := f.body("POST /repos/o/r/pulls/7/requested_reviewers"); !strings.Contains(asked, `"reviewers":["teammate"]`) {
		t.Fatalf("asked %s", asked)
	}
	notes := f.commentBodies()
	if len(notes) != 2 || !strings.HasPrefix(notes[1], publish.ReadyMarker(sha)) || !strings.Contains(notes[1], "reviewed 0123456") {
		t.Fatalf("notes = %q", notes)
	}
	rec, err = readPRRecord(dirs.prPath("kw", 7, "", "o", "r"))
	if err != nil || !rec.ReadyHandedOff {
		t.Fatalf("prRecord after Step 2 = %+v, %v; want ReadyHandedOff true", rec, err)
	}
	// Subsequent Ready pass after Step 2 stays quiet.
	if pQuiet, err := plan(); err != nil || pQuiet.Promoted || pQuiet.Asked || pQuiet.MarkedReady || pQuiet.Task != nil {
		t.Fatalf("post-Step-2 PlanRound() = %+v, %v; want quiet", pQuiet, err)
	}

	// Already-reviewed Ready head (target repo left draft auto-review enabled)
	// skips posting @coderabbitai review and completes Step 2 directly.
	fAlready := &fakeGitHub{t: t, pr: readyOnGitHub(reviewedSummary())}
	planAlready, _ := planOn(t, fAlready)
	pAlready, err := planAlready()
	if err != nil || !pAlready.Promoted || pAlready.Asked {
		t.Fatalf("already-reviewed Ready head = %+v, %v; want Promoted without Ask", pAlready, err)
	}
	wantAlready := "POST /repos/o/r/pulls/7/requested_reviewers|POST /repos/o/r/issues/7/comments"
	if got := strings.Join(fAlready.writes(), "|"); got != wantAlready {
		t.Fatalf("already-reviewed writes = %v, want %v", got, wantAlready)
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
	f := &fakeGitHub{t: t, pr: draftOnGitHub(), checks: []any{checkRun("test", "COMPLETED", "SUCCESS", "github-actions"), running}}
	ac, cfg, dirs := appOn(t, f)
	p, err := PlanRound(context.Background(), ac, cfg, dirs, 7)
	if err != nil || p.MarkedReady || p.Asked || !strings.Contains(p.Reason, "waiting for its checks on 0123456 to finish: e2e") || len(f.writes()) != 0 {
		t.Fatalf("PlanRound() = %+v, %v, writes %v; e2e still runs on draft", p, err, f.writes())
	}
	// A check the repo config ignores holds nothing back, nor does
	// CodeRabbit's own check.
	f.checks = []any{running, map[string]any{"__typename": "StatusContext", "context": "CodeRabbit", "state": "PENDING",
		"creator": map[string]any{"login": "coderabbitai"}}}
	cfg.IgnoreChecks = []string{"E2E"}
	if p, err := PlanRound(context.Background(), ac, cfg, dirs, 7); err != nil || !p.MarkedReady || p.Asked {
		t.Fatalf("PlanRound() = %+v, %v; an ignored check and CodeRabbit's own hold nothing back", p, err)
	}
}

func TestAReadyPRHandsOffWithItsChecksStillRunningAfterItsWait(t *testing.T) {
	t.Parallel()
	f := &fakeGitHub{t: t, pr: readyOnGitHub(reviewedSummary()), checks: []any{checkRun("e2e", "QUEUED", "", "github-actions")}}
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
	f := &fakeGitHub{t: t, pr: draftOnGitHub(), checks: []any{checkRun("e2e", "IN_PROGRESS", "", "github-actions")}, checksRefused: true}
	plan, _ := planOn(t, f)
	if p, err := plan(); err != nil || !p.MarkedReady {
		t.Fatalf("PlanRound() = %+v, %v", p, err)
	}
	// Any other failure to read them fails the pass, which tries again.
	f = &fakeGitHub{t: t, pr: draftOnGitHub(), failOn: " checks"}
	plan, _ = planOn(t, f)
	if p, err := plan(); err == nil || p.MarkedReady || len(f.writes()) != 0 {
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
	if err := setAnswered(dirs.prPath("kw", 7, "", "o", "r"), sha, []string{"e2e"}); err != nil {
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

	// Unapproved ready PRs (already reviewed and handed off) stay quiet when behind main, even on strict repos.
	behindReady := func() map[string]any {
		pr := readyOnGitHub(reviewedSummary(), readyNoteComment(sha))
		pr["mergeable"], pr["mergeStateStatus"] = "MERGEABLE", "BEHIND"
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

	// Gate A: a behind draft runs one base sync while still Draft (zero CodeRabbit
	// asks); once DraftSynced is recorded, Step 1 marks it Ready without chasing
	// another commit on main, and Ready then posts @coderabbitai review.
	draft := draftOnGitHub()
	draft["mergeable"], draft["mergeStateStatus"] = "MERGEABLE", "DRAFT"
	setBaseSHA(draft, baseSHA)
	fDraft := &fakeGitHub{t: t, pr: draft, behindBy: 2}
	planDraft, dirsDraft := planOn(t, fDraft)
	pGateA, err := planDraft()
	if err != nil || pGateA.Task == nil || pGateA.Task.PR.BaseSHA != baseSHA || pGateA.MarkedReady || pGateA.Asked {
		t.Fatalf("Gate A PlanRound() = %+v, %v", pGateA, err)
	}
	draftPR := dirsDraft.prPath("kw", 7, "", "o", "r")
	if err := finishSyncRecord(draftPR, *pGateA.Task, task.Result{MergeParent: baseSHA, CleanMerge: true}, mergedHead, true); err != nil {
		t.Fatal(err)
	}
	if rec, _ := readPRRecord(draftPR); !rec.DraftSynced || rec.CleanMergeHead != "" {
		t.Fatalf("Gate A draft sync record = %+v; want DraftSynced=true and empty CleanMergeHead", rec)
	}
	draft["headRefOid"] = mergedHead
	setBaseSHA(draft, nextBase)
	pMarkReady, err := planDraft()
	if err != nil || !pMarkReady.MarkedReady || pMarkReady.Asked || pMarkReady.Task != nil {
		t.Fatalf("Step 1 after Gate A draft sync = %+v, %v", pMarkReady, err)
	}
	draft["isDraft"] = false
	pAskReady, err := planDraft()
	if err != nil || !pAskReady.Asked || pAskReady.Promoted {
		t.Fatalf("Ready pass after Gate A draft sync = %+v, %v; want Ask", pAskReady, err)
	}

	// Ready clean-merge fast path: after CodeRabbit reviews a Ready head (recorded
	// in CountedHeads), a verified clean pure sync sets CleanMergeHead so Ready
	// skips re-asking CodeRabbit; an unverified CleanMerge claim does not.
	readySync := readyOnGitHub(reviewedSummary())
	readySync["mergeable"], readySync["mergeStateStatus"] = "MERGEABLE", "BEHIND"
	setBaseSHA(readySync, baseSHA)
	fReadySync := &fakeGitHub{t: t, pr: readySync, behindBy: 1}
	acRS, cfgRS, dirsRS := appOn(t, fReadySync)
	pRS, err := PlanRoundWith(context.Background(), acRS, cfgRS, dirsRS, 7, RoundOptions{Sync: true})
	if err != nil || pRS.Task == nil {
		t.Fatalf("Ready --sync PlanRoundWith = %+v, %v", pRS, err)
	}
	rsPR := dirsRS.prPath("kw", 7, acRS.Web, "o", "r")
	if err := finishSyncRecord(rsPR, *pRS.Task, task.Result{MergeParent: baseSHA, CleanMerge: true}, mergedHead, false); err != nil {
		t.Fatal(err)
	}
	if rec, _ := readPRRecord(rsPR); rec.CleanMergeHead != "" {
		t.Fatalf("unverified CleanMerge set CleanMergeHead = %q", rec.CleanMergeHead)
	}
	if err := finishSyncRecord(rsPR, *pRS.Task, task.Result{MergeParent: baseSHA, CleanMerge: true}, mergedHead, true); err != nil {
		t.Fatal(err)
	}
	if rec, _ := readPRRecord(rsPR); rec.CleanMergeHead != mergedHead {
		t.Fatalf("verified Ready CleanMerge record = %+v; want CleanMergeHead=%s", rec, mergedHead)
	}
	readySync["headRefOid"] = mergedHead
	setBaseSHA(readySync, nextBase)
	pCleanHandOff, err := PlanRound(context.Background(), acRS, cfgRS, dirsRS, 7)
	if err != nil || !pCleanHandOff.Promoted || pCleanHandOff.Asked {
		t.Fatalf("Ready pass after verified CleanMerge = %+v, %v; want Promoted without Ask", pCleanHandOff, err)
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
	gateCPR := dirsGateC.prPath("kw", 7, "", "o", "r")
	if err := finishSyncRecord(gateCPR, *pGateC.Task, task.Result{MergeParent: baseSHA, CleanMerge: true}, mergedHead, true); err != nil {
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
	if err := finishSyncRecord(gateCPR, *pSlash.Task, task.Result{MergeParent: nextBase}, thirdHead, false); err != nil {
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
	want101 := task.RoundTaskID("kw", acSc.Web, "o", "r", 7, 101)
	p101, err := PlanRoundWith(context.Background(), acSc, cfgSc, dirsSc, 7, RoundOptions{Sync: true})
	if err != nil || p101.Task == nil || p101.Task.ID != want101 || p101.Task.PR.Round != 101 {
		t.Fatalf("PlanRoundWith past 100 commits = %+v, %v; want %s", p101, err, want101)
	}
	writeResult(t, dirsSc.out(p101.Task.ID), task.Result{
		TaskID: p101.Task.ID, Outcome: task.Failed, Reason: "transient failure",
		FinishedAt: time.Now().Add(time.Minute),
	})
	p101Retry, err := PlanRoundWith(context.Background(), acSc, cfgSc, dirsSc, 7, RoundOptions{Sync: true})
	if err != nil || p101Retry.Task == nil || p101Retry.Task.ID != want101 {
		t.Fatalf("PlanRoundWith retry on same head = %+v, %v; want %s", p101Retry, err, want101)
	}
	if err := finishRoundRecord(dirsSc.pr("kw", 7), p101Retry.Task.PR.Round); err != nil {
		t.Fatal(err)
	}
	scrolled["headRefOid"] = mergedHead
	want102 := task.RoundTaskID("kw", acSc.Web, "o", "r", 7, 102)
	p102, err := PlanRoundWith(context.Background(), acSc, cfgSc, dirsSc, 7, RoundOptions{Sync: true})
	if err != nil || p102.Task == nil || p102.Task.ID != want102 || p102.Task.PR.Round != 102 {
		t.Fatalf("PlanRoundWith next head = %+v, %v; want %s", p102, err, want102)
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
	pr2Path := dirs2.prPath("kw", 7, ac2.Web, "o", "r")
	rec, err := readPRRecord(pr2Path)
	if err != nil || rec.ConflictBaseSHA != base2 {
		t.Fatalf("conflict record = %+v, %v", rec, err)
	}
	firstSeen := time.Now().Add(-15 * time.Minute).Truncate(time.Second)
	baseSeen := time.Now().Add(-11 * time.Minute).Truncate(time.Second)
	rec.ConflictFirstSeen = firstSeen
	rec.ConflictBaseSeen = baseSeen
	if err := writePRRecord(pr2Path, rec); err != nil {
		t.Fatal(err)
	}
	pr2["mergeable"] = "UNKNOWN"
	if pUnk, err := plan2(); err != nil || pUnk.Task != nil || pUnk.HandedOff {
		t.Fatalf("transient UNKNOWN poll = %+v, %v", pUnk, err)
	}
	if recUnk, err := readPRRecord(pr2Path); err != nil || !recUnk.ConflictFirstSeen.Equal(firstSeen) || !recUnk.ConflictBaseSeen.Equal(baseSeen) {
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
	if rec, _ := readPRRecord(pr2Path); rec.ConflictHead != "" {
		t.Fatalf("conflict state not cleared once mergeable: %+v", rec)
	}

	// Recording the pushed merge commit as SyncedHead guards that commit against
	// stale CONFLICTING polls (even when compare is forbidden), while publish.Behind
	// also guards unrecorded manual merges whose head already contains BaseSHA.
	if err := finishSyncRecord(pr2Path, *pSettled.Task, task.Result{MergeParent: base2}, mergedHead, false); err != nil {
		t.Fatal(err)
	}
	if recSynced, err := readPRRecord(pr2Path); err != nil || recSynced.SyncedHead != mergedHead || recSynced.SyncedBase != base2 {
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
	recManual, err := readPRRecord(pr2Path)
	if err != nil {
		t.Fatal(err)
	}
	recManual.ConflictHead, recManual.ConflictFirstSeen = manualHead, firstSeen
	recManual.ConflictBaseSHA, recManual.ConflictBaseSeen = base2, baseSeen
	if err := writePRRecord(pr2Path, recManual); err != nil {
		t.Fatal(err)
	}
	pManual, err := PlanRoundWith(context.Background(), ac2, cfg2, dirs2, 7, RoundOptions{Sync: true})
	if err != nil || pManual.Task != nil || !strings.Contains(pManual.Reason, "already synced") {
		t.Fatalf("manual merge head already containing base2 = %+v, %v; want already synced", pManual, err)
	}
	if recCleared, err := readPRRecord(pr2Path); err != nil || recCleared.ConflictHead != "" {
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

func TestAReadyPRWithNobodyToAskHandsOff(t *testing.T) {
	t.Parallel()
	// The owner is the only reviewer named, and GitHub won't ask them to
	// review a pull request in their own name.
	f := &fakeGitHub{t: t, pr: readyOnGitHub(reviewedSummary())}
	ac, cfg, dirs := appOn(t, f)
	cfg.Reviewers = []string{"JKJamies"}
	p, err := PlanRound(context.Background(), ac, cfg, dirs, 7)
	if err != nil || !p.Promoted {
		t.Fatalf("PlanRound() = %+v, %v", p, err)
	}
	want := "POST /repos/o/r/issues/7/comments"
	if got := strings.Join(f.writes(), "|"); got != want {
		t.Fatalf("writes = %v, want %v", got, want)
	}
}

func TestAReadyPRAsksCodeRabbitToReviewItsHeadOnce(t *testing.T) {
	t.Parallel()
	// CodeRabbit skipped it while Draft; once Ready it is asked once.
	f := &fakeGitHub{t: t, pr: readyOnGitHub(skipSummary())}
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

func TestReadyVerifyPostsSeparatelyRetriesMidPassRiskGatingAndPersistsVerifyAskedAt(t *testing.T) {
	t.Parallel()
	// 1. Medium/high risk Ready PR with both review and verify enabled; mid-pass
	// failure on verify persists AskedAt and retries only verify on the next pass.
	f := &fakeGitHub{t: t, pr: readyOnGitHub(skipSummary()), failBody: "@coderabbitai verify"}
	ac, cfg, dirs := appOn(t, f)
	cfg.CodeRabbitVerify = true
	p, err := PlanRoundWith(context.Background(), ac, cfg, dirs, 7, RoundOptions{Risk: "high"})
	if err == nil || !errors.Is(err, ErrActing) || !p.Asked || !p.Decision.Ask || !p.Decision.AskVerify {
		t.Fatalf("first pass with verify failure = %+v, %v; want partial Asked=true and ErrActing", p, err)
	}
	rec, err := readPRRecord(dirs.prPath("kw", 7, "", "o", "r"))
	if err != nil || rec.AskedAt.IsZero() || !rec.VerifyAskedAt.IsZero() {
		t.Fatalf("after mid-pass failure: rec = %+v, %v; want AskedAt set and VerifyAskedAt zero", rec, err)
	}
	if bodies := f.commentBodies(); len(bodies) != 1 || !strings.HasPrefix(bodies[0], "@coderabbitai review\n") {
		t.Fatalf("comments after partial failure = %q; want only review comment", bodies)
	}
	// Retry after transient failure posts only @coderabbitai verify.
	f.failBody = ""
	p, err = PlanRoundWith(context.Background(), ac, cfg, dirs, 7, RoundOptions{Risk: "high"})
	if err != nil || !p.Asked || p.Decision.Ask || !p.Decision.AskVerify {
		t.Fatalf("retry pass = %+v, %v; want AskVerify alone", p, err)
	}
	rec, err = readPRRecord(dirs.prPath("kw", 7, "", "o", "r"))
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
	if p, err := PlanRoundWith(context.Background(), ac, cfg, dirs, 7, RoundOptions{Risk: "high"}); err != nil || p.Asked || p.Promoted {
		t.Fatalf("after both persisted: %+v, %v", p, err)
	}
	// A new head commit asks for review again when needed, but preserves
	// VerifyAskedAt and never re-posts @coderabbitai verify.
	nextHead := strings.Repeat("c", 40)
	f.pr["headRefOid"] = nextHead
	f.forget = false
	if p, err := PlanRoundWith(context.Background(), ac, cfg, dirs, 7, RoundOptions{Risk: "high"}); err != nil || !p.Asked || !p.Decision.Ask || p.Decision.AskVerify {
		t.Fatalf("new head pass = %+v, %v; want Ask alone without re-posting AskVerify", p, err)
	}
	rec, err = readPRRecord(dirs.prPath("kw", 7, "", "o", "r"))
	if err != nil || rec.VerifyAskedAt.IsZero() {
		t.Fatalf("after new head: rec = %+v, %v; want VerifyAskedAt preserved", rec, err)
	}

	// 2. Low-risk and untriaged Ready PRs skip @coderabbitai verify even when
	// coderabbit_verify is enabled.
	for _, risk := range []string{"low", ""} {
		fSkip := &fakeGitHub{t: t, pr: readyOnGitHub()}
		acSkip, cfgSkip, dirsSkip := appOn(t, fSkip)
		cfgSkip.CodeRabbitVerify = true
		pSkip, err := PlanRoundWith(context.Background(), acSkip, cfgSkip, dirsSkip, 7, RoundOptions{Risk: risk})
		if err != nil || !pSkip.Asked || !pSkip.Decision.Ask || pSkip.Decision.AskVerify {
			t.Fatalf("risk=%q PlanRoundWith = %+v, %v; want Ask alone without AskVerify", risk, pSkip, err)
		}
		if bodies := fSkip.commentBodies(); len(bodies) != 1 || !strings.HasPrefix(bodies[0], "@coderabbitai review\n") {
			t.Fatalf("risk=%q comments = %q; want review alone", risk, bodies)
		}
	}

	// 3. Ready PR with coderabbit_off + coderabbit_verify on medium risk posts
	// @coderabbitai verify once and hands off immediately without waiting on CodeRabbit.
	fOff := &fakeGitHub{t: t, pr: readyOnGitHub()}
	acOff, cfgOff, dirsOff := appOn(t, fOff)
	cfgOff.CodeRabbitOff, cfgOff.CodeRabbitVerify = true, true
	if p, err := PlanRoundWith(context.Background(), acOff, cfgOff, dirsOff, 7, RoundOptions{Risk: "medium"}); err != nil || !p.Asked || p.Promoted || p.Decision.Ask || !p.Decision.AskVerify {
		t.Fatalf("Ready (review off, verify on, medium) = %+v, %v", p, err)
	}
	if bodies := fOff.commentBodies(); len(bodies) != 1 || !strings.HasPrefix(bodies[0], "@coderabbitai verify\n") {
		t.Fatalf("Ready (review off, verify on) comments = %q; want only verify", bodies)
	}
	if p, err := PlanRoundWith(context.Background(), acOff, cfgOff, dirsOff, 7, RoundOptions{Risk: "medium"}); err != nil || p.Asked || !p.Promoted {
		t.Fatalf("Ready (review off, verify on) second pass = %+v, %v; want immediate Step 2 handoff", p, err)
	}

	// 4. Without coderabbitai[bot] in review_bots, Ready hands off immediately without asking.
	fNoBot := &fakeGitHub{t: t, pr: readyOnGitHub()}
	acNoBot, cfgNoBot, dirsNoBot := appOn(t, fNoBot, "other-bot[bot]")
	cfgNoBot.CodeRabbitVerify = true
	if p, err := PlanRoundWith(context.Background(), acNoBot, cfgNoBot, dirsNoBot, 7, RoundOptions{Risk: "high"}); err != nil || p.Asked || !p.Promoted {
		t.Fatalf("without coderabbitai[bot] = %+v, %v; want immediate Step 2 handoff without asks", p, err)
	}

	// 5. With review_provider "agy" or "off", Ready never posts @coderabbitai review or verify
	// even if CodeRabbitVerify is set.
	for _, prov := range []string{repoconfig.ReviewProviderAgy, repoconfig.ReviewProviderOff} {
		fProv := &fakeGitHub{t: t, pr: readyOnGitHub()}
		acProv, cfgProv, dirsProv := appOn(t, fProv)
		cfgProv.ReviewProvider = prov
		cfgProv.CodeRabbitVerify = true
		p, err := PlanRoundWith(context.Background(), acProv, cfgProv, dirsProv, 7, RoundOptions{Risk: "high"})
		if err != nil || p.Asked || p.Decision.Ask || p.Decision.AskVerify || !p.Promoted {
			t.Fatalf("review_provider=%q Ready = %+v, %v; want immediate handoff with zero CodeRabbit asks", prov, p, err)
		}
		for _, body := range fProv.commentBodies() {
			if strings.Contains(body, "@coderabbitai") {
				t.Fatalf("review_provider=%q posted CodeRabbit trigger %q; want none", prov, body)
			}
		}
	}
}

func TestAStep2HandOffFailureRetriesCleanlyWithoutDuplicateNotes(t *testing.T) {
	t.Parallel()
	// Failure while requesting reviewers posts no note; retry completes Step 2 once.
	f := &fakeGitHub{t: t, pr: readyOnGitHub(reviewedSummary()), failOn: "/requested_reviewers"}
	plan, dirs := planOn(t, f)
	if _, err := plan(); !errors.Is(err, ErrActing) {
		t.Fatal("a failed reviewer request must be reported as ErrActing")
	}
	if notes := f.commentBodies(); len(notes) != 0 {
		t.Fatalf("notes after failed RequestReview = %q; want none", notes)
	}
	f.failOn = ""
	if p, err := plan(); err != nil || !p.Promoted {
		t.Fatalf("PlanRound() retry = %+v, %v", p, err)
	}
	if notes := f.commentBodies(); len(notes) != 1 {
		t.Fatalf("notes = %q; want exactly one ready note", notes)
	}
	// Even if ReadyHandedOff is cleared on disk, ReadyMarkerPrefix in comments prevents repeating Step 2.
	if err := writePRRecord(dirs.pr("kw", 7), prRecord{HeadSHA: sha, At: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if p, err := plan(); err != nil || p.Promoted {
		t.Fatalf("after ReadyHandedOff cleared on disk, PlanRound() = %+v, %v; ReadyMarkerPrefix must suppress duplicate handoff", p, err)
	}
}

func TestAReadyPRWaitsForCodeRabbitFromWhenItsHeadWasFirstSeen(t *testing.T) {
	t.Parallel()
	f := &fakeGitHub{t: t, pr: readyOnGitHub(askComment())}
	plan, dirs := planOn(t, f)
	before := time.Now()
	p, err := plan()
	if err != nil || p.Promoted || !strings.Contains(p.Reason, "waiting") {
		t.Fatalf("PlanRound() = %+v, %v", p, err)
	}
	if w := f.writes(); len(w) != 0 {
		t.Fatalf("writes = %v; a waiting ready PR is left alone", w)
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

func TestAReadyPRSeenLongAgoHandsOffWithoutCodeRabbit(t *testing.T) {
	t.Parallel()
	f := &fakeGitHub{t: t, pr: readyOnGitHub(askComment())}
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
	pr := readyOnGitHub(reviewedSummary())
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
	if why, _ := pendingHandoff(dirs.prPath("kw", 7, "", "o", "r")); !strings.Contains(why, "fix rounds") {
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
	if why, _ := pendingHandoff(dirs.prPath("kw", 7, "", "o", "r")); why != "" {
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
	f := &fakeGitHub{t: t, pr: readyOnGitHub(skipSummary()), forget: true}
	plan, dirs := planOn(t, f)
	if p, err := plan(); err != nil || !p.Asked {
		t.Fatalf("PlanRound() = %+v, %v", p, err)
	}
	if rec, _ := readPRRecord(dirs.prPath("kw", 7, "", "o", "r")); rec.AskedAt.IsZero() {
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
	// Asking CodeRabbit on Ready.
	f := &fakeGitHub{t: t, pr: readyOnGitHub(skipSummary()), failOn: "POST /repos/o/r/issues/7/comments"}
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

func TestHandOffReviewWritesNothingUntilTheNoteIsChecked(t *testing.T) {
	t.Parallel()
	f := &fakeGitHub{t: t}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	w := githubapp.Client{Auth: "token x", API: srv.URL}
	pr := resolve.PR{Number: 7, ID: "PR_kw", HeadSHA: sha}
	leak := "ghp_" + strings.Repeat("a1B2", 9)
	if err := handOffReview(context.Background(), w, "o", "r", pr, []string{"teammate"}, resolve.Decision{HandOffReview: true, Note: leak}); err == nil {
		t.Fatal("a note that looks like it holds a credential must be refused")
	}
	if len(f.calls) != 0 {
		t.Fatalf("calls = %v; nothing is written before the note is checked", f.calls)
	}
}

func TestHandOffReviewRequestsReviewersBeforePostingNote(t *testing.T) {
	t.Parallel()
	f := &fakeGitHub{t: t, failOn: "/requested_reviewers"}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	w := githubapp.Client{Auth: "token x", API: srv.URL}
	pr := resolve.PR{Number: 7, ID: "PR_kw", HeadSHA: sha}
	d := resolve.Decision{HandOffReview: true, Note: "CodeRabbit reviewed " + sha[:7] + "."}
	if err := handOffReview(context.Background(), w, "o", "r", pr, []string{"teammate"}, d); err == nil {
		t.Fatal("a failed reviewer request must be reported")
	}
	if notes := f.commentBodies(); len(notes) != 0 {
		t.Fatalf("notes = %q; failed RequestReview must post no note", notes)
	}
	f.failOn = ""
	if err := handOffReview(context.Background(), w, "o", "r", pr, []string{"teammate"}, d); err != nil {
		t.Fatal(err)
	}
	if notes := f.commentBodies(); len(notes) != 1 {
		t.Fatalf("notes = %q; one handoff posts one note", notes)
	}
	want := "POST /repos/o/r/pulls/7/requested_reviewers|POST /repos/o/r/pulls/7/requested_reviewers|POST /repos/o/r/issues/7/comments"
	if got := strings.Join(f.writes(), "|"); got != want {
		t.Fatalf("writes = %v, want %v", got, want)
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

	// Idle/waiting PR (held by needs-human label so Decide does not plan a fix round)
	// must make zero JobLogTail requests even when a check is failing.
	idlePR := ready()
	idlePR["labels"] = map[string]any{"nodes": []any{map[string]any{"name": "needs-human"}}}
	fIdle := &fakeGitHub{
		t:            t,
		pr:           idlePR,
		checks:       []any{failed},
		jobLogStatus: map[string]int{"/repos/o/r/actions/jobs/555/logs": http.StatusFound},
		jobLogs:      map[string]string{"/repos/o/r/actions/jobs/555/logs": blobSrv.URL + "/blob/555"},
	}
	planIdle, _ := planOn(t, fIdle)
	pIdle, err := planIdle()
	if err != nil || pIdle.Task != nil {
		t.Fatalf("PlanRound(idle PR) = %+v, %v", pIdle, err)
	}
	for _, c := range fIdle.calls {
		if strings.Contains(c, "/actions/jobs/") && strings.HasSuffix(c, "/logs") {
			t.Fatalf("idle PR unexpectedly fetched job logs: %v", fIdle.calls)
		}
	}

	// A PR that has hit maxFailures and hands off must also skip JobLogTail on the handoff pass.
	fHandoff := &fakeGitHub{
		t:            t,
		pr:           ready(),
		checks:       []any{failed},
		jobLogStatus: map[string]int{"/repos/o/r/actions/jobs/555/logs": http.StatusFound},
		jobLogs:      map[string]string{"/repos/o/r/actions/jobs/555/logs": blobSrv.URL + "/blob/555"},
	}
	planHandoff, dirsHandoff := planOn(t, fHandoff)
	for i := range maxFailures {
		ph, err := planHandoff()
		if err != nil || ph.Task == nil {
			t.Fatalf("PlanRound(handoff setup %d) = %+v, %v", i+1, ph, err)
		}
		writeResult(t, dirsHandoff.out(ph.Task.ID), task.Result{
			TaskID: ph.Task.ID, Outcome: task.Failed, Reason: "check fix failed",
			FinishedAt: time.Now().Add(time.Duration(i+1) * time.Minute),
		})
	}
	fHandoff.calls = nil
	pHand, err := planHandoff()
	if err != nil || !pHand.HandedOff || pHand.Task != nil {
		t.Fatalf("PlanRound(maxFailures handoff) = %+v, %v", pHand, err)
	}
	for _, c := range fHandoff.calls {
		if strings.Contains(c, "/actions/jobs/") && strings.HasSuffix(c, "/logs") {
			t.Fatalf("maxFailures handoff unexpectedly fetched job logs: %v", fHandoff.calls)
		}
	}
}

func TestAdoptDraftAndReadyPullRequestsAndCleanMergeCoverage(t *testing.T) {
	t.Parallel()
	// 1. Adopting an external already-Ready PR marks ReadyHandedOff=true so Step 2
	// skips re-pinging reviewers / posting ReadyNote, while still posting
	// @coderabbitai review on unreviewed heads and skipping Verify (Risk == "").
	readyExt := readyOnGitHub()
	readyExt["headRefName"] = "feat/already-ready"
	readyExt["body"] = "Owner ready PR."
	fReady := &fakeGitHub{t: t, pr: readyExt}
	acR, cfgR, dirsR := appOn(t, fReady)
	cfgR.CodeRabbitVerify = true
	if _, err := Adopt(t.Context(), acR, cfgR, dirsR, 7, false); err != nil {
		t.Fatalf("Adopt(external Ready) = %v", err)
	}
	recR, err := readPRRecord(dirsR.prPath("kw", 7, acR.Web, "o", "r"))
	if err != nil || !recR.ReadyHandedOff {
		t.Fatalf("adopted external Ready prRecord = %+v, %v; want ReadyHandedOff=true", recR, err)
	}
	pR1, err := PlanRound(t.Context(), acR, cfgR, dirsR, 7)
	if err != nil || !pR1.Asked || !pR1.Decision.Ask || pR1.Decision.AskVerify || pR1.Promoted {
		t.Fatalf("adopted Ready pass 1 = %+v, %v; want Ask alone without Verify or Promoted", pR1, err)
	}
	readyExt["comments"] = map[string]any{"nodes": []any{reviewedSummary()}}
	pR2, err := PlanRound(t.Context(), acR, cfgR, dirsR, 7)
	if err != nil || pR2.Promoted || pR2.Asked {
		t.Fatalf("adopted Ready pass 2 after review = %+v, %v; want quiet without re-requesting reviewers", pR2, err)
	}

	// 2. Adopting an external Draft PR leaves ReadyHandedOff=false and runs the
	// full Draft -> Step 1 -> Ready review -> Step 2 handoff flow (skipping Verify).
	draftExt := draftOnGitHub()
	draftExt["headRefName"] = "feat/adopted-draft"
	draftExt["body"] = "Owner draft PR."
	fDraft := &fakeGitHub{t: t, pr: draftExt}
	acD, cfgD, dirsD := appOn(t, fDraft)
	cfgD.CodeRabbitVerify = true
	if _, err := Adopt(t.Context(), acD, cfgD, dirsD, 7, false); err != nil {
		t.Fatalf("Adopt(external Draft) = %v", err)
	}
	recD, err := readPRRecord(dirsD.prPath("kw", 7, acD.Web, "o", "r"))
	if err != nil || recD.ReadyHandedOff {
		t.Fatalf("adopted external Draft prRecord = %+v, %v; want ReadyHandedOff=false", recD, err)
	}
	pD1, err := PlanRound(t.Context(), acD, cfgD, dirsD, 7)
	if err != nil || !pD1.MarkedReady || pD1.Asked || pD1.Promoted {
		t.Fatalf("adopted Draft Step 1 = %+v, %v; want MarkedReady", pD1, err)
	}
	draftExt["isDraft"] = false
	pD2, err := PlanRound(t.Context(), acD, cfgD, dirsD, 7)
	if err != nil || !pD2.Asked || !pD2.Decision.Ask || pD2.Decision.AskVerify || pD2.Promoted {
		t.Fatalf("adopted Draft Ready ask = %+v, %v; want Ask alone without Verify", pD2, err)
	}
	draftExt["comments"] = map[string]any{"nodes": []any{reviewedSummary()}}
	pD3, err := PlanRound(t.Context(), acD, cfgD, dirsD, 7)
	if err != nil || !pD3.Promoted {
		t.Fatalf("adopted Draft Step 2 = %+v, %v; want Promoted", pD3, err)
	}

	// 3. finishSyncRecord records CleanMergeHead only for non-draft verified clean
	// pure syncs whose prior head already had CodeRabbit review coverage.
	baseSHA := strings.Repeat("b", 40)
	otherSHA := strings.Repeat("c", 40)
	for _, tc := range []struct {
		name               string
		seed               prRecord
		cleanMerge         bool
		verifiedCleanMerge bool
		wantClean          bool
		wantDraftSynced    bool
	}{
		{name: "unreviewed prior Ready head", seed: prRecord{HeadSHA: otherSHA, ReadyAt: time.Now()}, cleanMerge: true, verifiedCleanMerge: true, wantClean: false},
		{name: "Gate A draft sync never sets CleanMergeHead", seed: prRecord{HeadSHA: otherSHA, PlannedSyncTask: "kw-pr7-r1", PlannedDraftSync: true, PlannedSyncDraft: true, CountedHeads: []string{otherSHA}}, cleanMerge: true, verifiedCleanMerge: true, wantClean: false, wantDraftSynced: true},
		{name: "explicit --sync on auto-reviewed draft never sets CleanMergeHead or Gate A", seed: prRecord{HeadSHA: otherSHA, PlannedSyncTask: "kw-pr7-r1", PlannedDraftSync: false, PlannedSyncDraft: true, CountedHeads: []string{otherSHA}}, cleanMerge: true, verifiedCleanMerge: true, wantClean: false, wantDraftSynced: false},
		{name: "Ready clean merge after manual Ready without ReadyAt preserves coverage", seed: prRecord{HeadSHA: otherSHA, DraftSynced: true, PlannedSyncTask: "kw-pr7-r1", PlannedSyncDraft: false, ReviewedHead: otherSHA}, cleanMerge: true, verifiedCleanMerge: true, wantClean: true, wantDraftSynced: true},
		{name: "Ready clean merge after CountedHeads review", seed: prRecord{HeadSHA: otherSHA, ReadyAt: time.Now(), CountedHeads: []string{otherSHA}}, cleanMerge: true, verifiedCleanMerge: true, wantClean: true},
		{name: "Ready clean merge chained from CleanMergeHead", seed: prRecord{HeadSHA: otherSHA, ReadyAt: time.Now(), CleanMergeHead: otherSHA}, cleanMerge: true, verifiedCleanMerge: true, wantClean: true},
		{name: "spoofed clean merge without publisher verification", seed: prRecord{HeadSHA: otherSHA, ReadyAt: time.Now(), CountedHeads: []string{otherSHA}}, cleanMerge: true, verifiedCleanMerge: false, wantClean: false},
		{name: "non-clean merge with agent edits", seed: prRecord{HeadSHA: otherSHA, ReadyAt: time.Now(), CountedHeads: []string{otherSHA}}, cleanMerge: false, verifiedCleanMerge: false, wantClean: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dirs := dirsFor(t)
			prPath := dirs.pr("kw", 7)
			if err := writePRRecord(prPath, tc.seed); err != nil {
				t.Fatal(err)
			}
			tk := task.Task{
				ID: "kw-pr7-r1",
				PR: &task.PullRequest{Number: 7, HeadSHA: otherSHA, BaseSHA: baseSHA, Round: 1},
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
			if tc.wantClean {
				wantHead = sha
			}
			if rec.CleanMergeHead != wantHead || rec.SyncedHead != sha || rec.DraftSynced != tc.wantDraftSynced {
				t.Fatalf("prRecord = CleanMergeHead:%q SyncedHead:%q DraftSynced:%v, want CleanMergeHead:%q SyncedHead:%q DraftSynced:%v",
					rec.CleanMergeHead, rec.SyncedHead, rec.DraftSynced, wantHead, sha, tc.wantDraftSynced)
			}
		})
	}

	// 4. End-to-end: explicit --sync on an auto-reviewed Draft records
	// PlannedSyncDraft=true and never grants CleanMergeHead (even on retry).
	draftAuto := draftOnGitHub(reviewedSummary())
	draftAuto["mergeable"], draftAuto["mergeStateStatus"] = "MERGEABLE", "DRAFT"
	setBaseSHA(draftAuto, baseSHA)
	fDraftAuto := &fakeGitHub{t: t, pr: draftAuto, behindBy: 1}
	acDA, cfgDA, dirsDA := appOn(t, fDraftAuto)
	pDA, err := PlanRoundWith(t.Context(), acDA, cfgDA, dirsDA, 7, RoundOptions{Sync: true})
	if err != nil || pDA.Task == nil {
		t.Fatalf("PlanRoundWith(auto-reviewed draft --sync) = %+v, %v", pDA, err)
	}
	daPR := dirsDA.prPath("kw", 7, acDA.Web, "o", "r")
	if recDA, _ := readPRRecord(daPR); !recDA.PlannedSyncDraft || recDA.PlannedDraftSync || recDA.ReviewedHead != "" {
		t.Fatalf("draft --sync prRecord = %+v; want PlannedSyncDraft=true, PlannedDraftSync=false, ReviewedHead empty", recDA)
	}
	for pass := range 2 {
		if err := finishSyncRecord(daPR, *pDA.Task, task.Result{MergeParent: baseSHA, CleanMerge: true}, otherSHA, true); err != nil {
			t.Fatalf("finishSyncRecord pass %d: %v", pass, err)
		}
		if recDA, _ := readPRRecord(daPR); recDA.CleanMergeHead != "" || recDA.DraftSynced || !recDA.SyncedDraft {
			t.Fatalf("after draft --sync pass %d prRecord = %+v; want no CleanMergeHead, DraftSynced=false, SyncedDraft=true", pass, recDA)
		}
	}

	// 5. End-to-end: Ready pure sync preserves CleanMergeHead via ReviewedHead
	// even when RoundOptions.Seen.Heads suppresses CountedHeads telemetry.
	readySeen := readyOnGitHub(reviewedSummary())
	readySeen["mergeable"], readySeen["mergeStateStatus"] = "MERGEABLE", "BEHIND"
	setBaseSHA(readySeen, baseSHA)
	fReadySeen := &fakeGitHub{t: t, pr: readySeen, behindBy: 1}
	acRS, cfgRS, dirsRS := appOn(t, fReadySeen)
	pRS, err := PlanRoundWith(t.Context(), acRS, cfgRS, dirsRS, 7, RoundOptions{
		Sync: true,
		Seen: PRReviewSeen{Heads: []string{sha}},
	})
	if err != nil || pRS.Task == nil || pRS.ReviewTelemetry.Delta.PRReviews != 0 {
		t.Fatalf("PlanRoundWith(Seen.Heads Ready --sync) = %+v, %v; want task and PRReviews=0", pRS, err)
	}
	rsPR := dirsRS.prPath("kw", 7, acRS.Web, "o", "r")
	if recRS, _ := readPRRecord(rsPR); len(recRS.CountedHeads) != 0 || recRS.ReviewedHead != sha || recRS.PlannedSyncDraft {
		t.Fatalf("prRecord after Seen.Heads Ready --sync = %+v; want CountedHeads empty, ReviewedHead=%s, PlannedSyncDraft=false", recRS, sha)
	}
	if err := finishSyncRecord(rsPR, *pRS.Task, task.Result{MergeParent: baseSHA, CleanMerge: true}, otherSHA, true); err != nil {
		t.Fatal(err)
	}
	if recRS, _ := readPRRecord(rsPR); recRS.CleanMergeHead != otherSHA {
		t.Fatalf("prRecord after finishSyncRecord = %+v; want CleanMergeHead=%s", recRS, otherSHA)
	}

	// 6. Step 1 persists ReadyAt before mutating GitHub so a MarkReady response
	// drop or post-mutation crash preserves the Ready transition timestamp.
	fFailReady := &fakeGitHub{t: t, pr: draftOnGitHub(), failBody: "markPullRequestReadyForReview"}
	acFR, cfgFR, dirsFR := appOn(t, fFailReady)
	if _, err := PlanRound(t.Context(), acFR, cfgFR, dirsFR, 7); !errors.Is(err, ErrActing) {
		t.Fatalf("PlanRound(failed MarkReady) err = %v, want ErrActing", err)
	}
	if recFR, _ := readPRRecord(dirsFR.prPath("kw", 7, acFR.Web, "o", "r")); recFR.ReadyAt.IsZero() {
		t.Fatalf("prRecord after failed MarkReady = %+v; want ReadyAt checkpoint persisted before mutation", recFR)
	}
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
	countedDisps, err := readCountedDispositions(dirs.prPath(cfg.Name, 7, ac.Web, "o", "r"))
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
	rec, err := readPRRecord(dirs.prPath(cfg.Name, 7, ac.Web, "o", "r"))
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

	// Failing Step 2 handoff (ErrActing) must not mark CountedHeads/CountedThreads on disk.
	prReady := readyOnGitHub(reviewedSummary())
	prReady["reviews"] = pr["reviews"]
	prReady["reviewThreads"] = map[string]any{"totalCount": 1, "nodes": []any{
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
	f2 := &fakeGitHub{t: t, pr: prReady, failOn: "/requested_reviewers"}
	ac2, cfg2, dirs2 := appOn(t, f2)
	if _, err := PlanRound(context.Background(), ac2, cfg2, dirs2, 7); !errors.Is(err, ErrActing) {
		t.Fatalf("failing promote PlanRound err = %v, want ErrActing", err)
	}
	rec2, err := readPRRecord(dirs2.prPath(cfg2.Name, 7, ac2.Web, "o", "r"))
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

func TestNormalizeReviewSkippedReasonAndStandaloneRiskFallback(t *testing.T) {
	t.Parallel()
	highNew := task.Task{Kind: task.KindNew, Risk: task.RiskHigh}
	lowNew := task.Task{Kind: task.KindNew, Risk: task.RiskLow}
	lowNoPR := task.Task{Kind: task.KindNew, Risk: task.RiskLow, NoPR: true}
	resolveTk := task.Task{Kind: task.KindResolve}

	if got := normalizeReviewSkippedReason(lowNew, task.ReviewSkippedLowRisk); got != task.ReviewSkippedLowRisk {
		t.Fatalf("normalize(low new, low_risk) = %q, want %q", got, task.ReviewSkippedLowRisk)
	}
	if got := normalizeReviewSkippedReason(highNew, task.ReviewSkippedLowRisk); got != "" {
		t.Fatalf("normalize(high new, spoofed low_risk) = %q, want empty", got)
	}
	if got := normalizeReviewSkippedReason(lowNoPR, task.ReviewSkippedLowRisk); got != "" {
		t.Fatalf("normalize(low NoPR, low_risk) = %q, want empty", got)
	}
	if got := normalizeReviewSkippedReason(highNew, "arbitrary"); got != "" {
		t.Fatalf("normalize(high new, arbitrary) = %q, want empty", got)
	}
	if got := normalizeReviewSkippedReason(resolveTk, task.ReviewSkippedResolve); got != task.ReviewSkippedResolve {
		t.Fatalf("normalize(resolve, resolve) = %q, want %q", got, task.ReviewSkippedResolve)
	}
	if got := normalizeReviewSkippedReason(lowNew, task.ReviewSkippedResolve); got != "" {
		t.Fatalf("normalize(new, resolve) = %q, want empty", got)
	}

	// Persisted prRecord.Risk enables Ready @coderabbitai verify when standalone PlanRound omits RoundOptions.Risk.
	f := &fakeGitHub{t: t, pr: readyOnGitHub()}
	ac, cfg, dirs := appOn(t, f)
	cfg.CodeRabbitVerify = true
	if err := setPRMeta(dirs.pr("kw", 7), task.RiskHigh, ""); err != nil {
		t.Fatal(err)
	}
	p, err := PlanRound(context.Background(), ac, cfg, dirs, 7)
	if err != nil || !p.Asked || !p.Decision.AskVerify {
		t.Fatalf("standalone PlanRound with persisted high risk = %+v, %v; want AskVerify=true", p, err)
	}

	// Manual Draft -> Ready transition after an older draft establishes a fresh ReadyAt baseline
	// (including when a PR returned to Draft before handoff with an earlier ReadyAt) so
	// ready_for_review CI checks do not immediately expire CheckGrace.
	fMan := &fakeGitHub{t: t, pr: readyOnGitHub(reviewedSummary()), checks: []any{checkRun("ready-ci", "IN_PROGRESS", "", "github-actions")}}
	acMan, cfgMan, dirsMan := appOn(t, fMan)
	staleReady := time.Now().Add(-checkGrace - 5*time.Minute)
	oldDraft := prRecord{HeadSHA: sha, At: time.Now().Add(-checkGrace - 10*time.Minute), ReadyAt: staleReady, SeenDraft: true}
	if err := writePRRecord(dirsMan.pr("kw", 7), oldDraft); err != nil {
		t.Fatal(err)
	}
	pMan, err := PlanRound(context.Background(), acMan, cfgMan, dirsMan, 7)
	if err != nil || pMan.Promoted {
		t.Fatalf("manual Ready with fresh ready-ci check = %+v, %v; want wait rather than immediate CheckGrace expiry", pMan, err)
	}
	recMan, err := readPRRecord(dirsMan.pr("kw", 7))
	if err != nil || !recMan.ReadyAt.After(staleReady) || recMan.SeenDraft {
		t.Fatalf("prRecord after manual Ready = %+v, %v; want ReadyAt refreshed after %v and SeenDraft cleared", recMan, err, staleReady)
	}

	// Bare owner review lifting needs-human on a Ready PR removes the label even without a fix task.
	prHeld := readyOnGitHub(reviewedSummary())
	prHeld["labels"] = map[string]any{"nodes": []any{map[string]any{"name": "needs-human"}}}
	prHeld["timelineItems"] = map[string]any{"nodes": []any{map[string]any{
		"createdAt": time.Now().Add(-10 * time.Minute).UTC().Format(time.RFC3339),
		"label":     map[string]any{"name": "needs-human"},
	}}}
	prHeld["reviews"] = map[string]any{"nodes": []any{
		map[string]any{"author": map[string]any{"login": "jkjamies", "__typename": "User"}, "state": "COMMENTED", "submittedAt": time.Now().Add(-time.Minute).UTC().Format(time.RFC3339), "body": "releasing hold", "comments": map[string]any{"totalCount": 0, "nodes": []any{}}},
	}}
	fHeld := &fakeGitHub{t: t, pr: prHeld}
	acHeld, cfgHeld, dirsHeld := appOn(t, fHeld)
	cfgHeld.CodeRabbitOff = true
	pHeld, err := PlanRound(context.Background(), acHeld, cfgHeld, dirsHeld, 7)
	if err != nil || !pHeld.Promoted || !pHeld.Unlabeled {
		t.Fatalf("PlanRound on held Ready PR after bare owner review = %+v, %v; want Promoted=true Unlabeled=true", pHeld, err)
	}
}

func TestPRRecordPinsAccountAndRefusesMismatch(t *testing.T) {
	f := &fakeGitHub{t: t, pr: readyOnGitHub(reviewedSummary())}
	ac, cfg, dirs := appOn(t, f)
	ac.AccountID = "alice-app"
	cfg.Account = "alice-app"
	cfg.CodeRabbitOff = true
	if _, err := PlanRound(context.Background(), ac, cfg, dirs, 7); err != nil {
		t.Fatalf("PlanRound(alice-app) = %v", err)
	}
	if got, err := dirs.PRAccount("kw", 7); err != nil || got != "alice-app" {
		t.Fatalf("PRAccount() = %q, %v; want alice-app, nil", got, err)
	}
	// Attempting to operate on the pinned PR with a different account must fail closed.
	other := ac
	other.AccountID = "bob-token"
	if _, err := PlanRound(context.Background(), other, cfg, dirs, 7); err == nil || !strings.Contains(err.Error(), "pinned to account alice-app") {
		t.Fatalf("PlanRound(wrong account) = %v; want pinned-account refusal", err)
	}
	if _, err := Adopt(context.Background(), other, cfg, dirs, 7, true); err == nil || !strings.Contains(err.Error(), "pinned to account alice-app") {
		t.Fatalf("Adopt(wrong account) = %v; want pinned-account refusal", err)
	}
}

func TestPlanRoundPopulatesHumanReviewSnapshot(t *testing.T) {
	t.Parallel()
	pr := readyOnGitHub(reviewedSummary())
	pr["reviewDecision"] = "APPROVED"
	pr["mergeable"] = "MERGEABLE"
	pr["reviews"] = map[string]any{"nodes": []any{
		map[string]any{
			"author":      map[string]any{"login": "alice", "__typename": "User"},
			"state":       "APPROVED",
			"submittedAt": time.Now().Add(-2 * time.Minute).UTC().Format(time.RFC3339),
			"commit":      map[string]any{"oid": sha},
			"body":        "LGTM",
			"comments":    map[string]any{"totalCount": 0, "nodes": []any{}},
		},
	}}
	f := &fakeGitHub{t: t, pr: pr}
	ac, cfg, dirs := appOn(t, f)
	cfg.CodeRabbitOff = true
	p, err := PlanRound(context.Background(), ac, cfg, dirs, 7)
	if err != nil {
		t.Fatalf("PlanRound() = %v", err)
	}
	if p.HumanReview.Status != resolve.ReviewStatusReadyToMerge || !p.HumanReview.Approved || !p.HumanReview.ReadyToMerge {
		t.Fatalf("Plan.HumanReview = %+v, want ready_to_merge", p.HumanReview)
	}
}

func TestPRRecordScopedByOriginAndRepoIdentity(t *testing.T) {
	t.Parallel()
	f := &fakeGitHub{t: t, pr: readyOnGitHub(reviewedSummary())}
	acBase, _, dirs := appOn(t, f)

	// 1. Adopting PR #7 under alias "demo" on an enterprise host writes an origin-scoped checkpoint.
	acGHE := acBase
	acGHE.AccountID = "work-ghe"
	acGHE.Web = "https://ghe.example.com"
	cfgGHE := repoconfig.Config{
		Name:       "demo",
		Account:    "work-ghe",
		FullName:   "acme/svc",
		CloneURL:   "https://ghe.example.com/acme/svc.git",
		BaseBranch: "main",
	}
	if _, err := Adopt(context.Background(), acGHE, cfgGHE, dirs, 7, false); err != nil {
		t.Fatalf("Adopt(work-ghe) = %v", err)
	}
	if got, err := dirs.PRAccount("demo", 7); err != nil || got != "work-ghe" {
		t.Fatalf("PRAccount(sole scoped demo#7) = (%q, %v), want work-ghe", got, err)
	}

	// 2. Rebinding alias "demo" to personal (github.com) and adopting PR #7 succeeds on its own checkpoint.
	acGH := acBase
	acGH.AccountID = "personal"
	acGH.Web = ""
	cfgGH := repoconfig.Config{
		Name:       "demo",
		Account:    "personal",
		FullName:   "acme/svc",
		CloneURL:   "https://github.com/acme/svc.git",
		BaseBranch: "main",
	}
	if _, err := Adopt(context.Background(), acGH, cfgGH, dirs, 7, false); err != nil {
		t.Fatalf("Adopt(personal after rebind) = %v", err)
	}
	if got, err := dirs.PRAccountFor("demo", 7, acGHE.Web, "acme", "svc"); err != nil || got != "work-ghe" {
		t.Fatalf("PRAccountFor(ghe) = (%q, %v), want work-ghe", got, err)
	}
	if got, err := dirs.PRAccountFor("demo", 7, acGH.Web, "acme", "svc"); err != nil || got != "personal" {
		t.Fatalf("PRAccountFor(github.com) = (%q, %v), want personal", got, err)
	}
	// Ambiguous unscoped PRAccount must not guess between two origins.
	if got, err := dirs.PRAccount("demo", 7); err != nil || got != "" {
		t.Fatalf("PRAccount(ambiguous demo#7) = (%q, %v), want empty", got, err)
	}

	// 3. Moving "demo" from acme/svc to acme/other on the same enterprise host gets a distinct checkpoint.
	cfgGHEOther := cfgGHE
	cfgGHEOther.FullName = "acme/other"
	cfgGHEOther.CloneURL = "https://ghe.example.com/acme/other.git"
	acGHE2 := acGHE
	acGHE2.AccountID = "work-ghe-2"
	if _, err := Adopt(context.Background(), acGHE2, cfgGHEOther, dirs, 7, false); err != nil {
		t.Fatalf("Adopt(same host, acme/other) = %v", err)
	}
	if got, err := dirs.PRAccountFor("demo", 7, acGHE2.Web, "acme", "other"); err != nil || got != "work-ghe-2" {
		t.Fatalf("PRAccountFor(ghe acme/other) = (%q, %v), want work-ghe-2", got, err)
	}
	if got, err := dirs.PRAccountFor("demo", 7, acGHE.Web, "acme", "svc"); err != nil || got != "work-ghe" {
		t.Fatalf("PRAccountFor(ghe acme/svc) after acme/other adopt = (%q, %v), want work-ghe", got, err)
	}

	// 4. A legacy prs/<repo>-<N>.json without Origin/FullName is preserved for github.com
	//    but never shared with an enterprise origin.
	legacyDirs := dirsFor(t)
	if err := writePRRecord(legacyDirs.pr("demo", 9), prRecord{Account: "personal", HeadSHA: sha, Adopted: true, OwnerCommentID: 42}); err != nil {
		t.Fatal(err)
	}
	if _, err := Adopt(context.Background(), acGHE, cfgGHE, legacyDirs, 9, false); err != nil {
		t.Fatalf("Adopt(work-ghe with legacy github.com checkpoint) = %v", err)
	}
	if got, err := legacyDirs.PRAccountFor("demo", 9, acGHE.Web, "acme", "svc"); err != nil || got != "work-ghe" {
		t.Fatalf("PRAccountFor(ghe #9) = (%q, %v), want work-ghe", got, err)
	}
	// On github.com, the legacy checkpoint still pins personal and refuses another account.
	acOtherGH := acGH
	acOtherGH.AccountID = "other-gh"
	if _, err := Adopt(context.Background(), acOtherGH, cfgGH, legacyDirs, 9, false); err == nil || !strings.Contains(err.Error(), "pinned to account personal") {
		t.Fatalf("Adopt(wrong github.com account against legacy checkpoint) = %v; want pinned-account refusal", err)
	}
	if _, err := Adopt(context.Background(), acGH, cfgGH, legacyDirs, 9, true); err != nil {
		t.Fatalf("Adopt(matching personal against legacy checkpoint) = %v", err)
	}
	legacyRec, err := readPRRecord(legacyDirs.pr("demo", 9))
	if err != nil || legacyRec.OwnerCommentID != 42 || legacyRec.Origin != "https://github.com" || legacyRec.FullName != "acme/svc" {
		t.Fatalf("legacy checkpoint after github.com adopt = (%+v, %v)", legacyRec, err)
	}
}

func TestRoundArtifactsScopedByPRIdentity(t *testing.T) {
	t.Parallel()
	newPR := func(urlStr string) map[string]any {
		pr := draftOnGitHub()
		pr["url"] = urlStr
		pr["reviewThreads"] = map[string]any{"totalCount": 1, "nodes": []any{map[string]any{
			"id": "PRRT_1", "isResolved": false, "path": "a.go", "line": 1,
			"first": map[string]any{"nodes": []any{map[string]any{
				"databaseId": 41, "author": map[string]any{"login": "jkjamies", "__typename": "User"},
				"body": "fix it", "createdAt": "2026-10-13T12:01:00Z", "reactions": map[string]any{"nodes": []any{}},
			}}},
			"last": map[string]any{"nodes": []any{}},
		}}}
		return pr
	}
	f := &fakeGitHub{t: t, pr: newPR("https://ghe.example.com/acme/old/pull/7")}
	acBase, _, dirs := appOn(t, f)

	// 1. Fail round 1 twice on enterprise acme/old#7 under alias "demo".
	acOld := acBase
	acOld.AccountID = "work-ghe"
	acOld.Web = "https://ghe.example.com"
	cfgOld := repoconfig.Config{
		Name: "demo", Account: "work-ghe", FullName: "acme/old",
		CloneURL: "https://ghe.example.com/acme/old.git", BaseBranch: "main",
	}
	var oldTaskID string
	for i := range 2 {
		p, err := PlanRound(context.Background(), acOld, cfgOld, dirs, 7)
		if err != nil || p.Task == nil || p.HandedOff {
			t.Fatalf("acme/old pass %d = (%+v, %v), want planned task", i+1, p, err)
		}
		if i == 0 {
			oldTaskID = p.Task.ID
		} else if p.Task.ID != oldTaskID {
			t.Fatalf("acme/old retry changed task ID: %q vs %q", p.Task.ID, oldTaskID)
		}
		writeResult(t, dirs.out(p.Task.ID), task.Result{
			TaskID: p.Task.ID, Outcome: task.Failed, Reason: "old repo failure",
			FinishedAt: time.Now().Add(time.Duration(i+1) * time.Minute),
		})
	}
	// Third plan sees 2 prior failures, still plans round 1; after 3rd failure, acme/old hands off.
	pOld3, err := PlanRound(context.Background(), acOld, cfgOld, dirs, 7)
	if err != nil || pOld3.Task == nil || pOld3.Task.ID != oldTaskID || pOld3.HandedOff {
		t.Fatalf("acme/old pass 3 = (%+v, %v), want retry %s", pOld3, err, oldTaskID)
	}

	// 2. Rebind alias "demo" to acme/new on the same host sharing the exact same HeadSHA.
	//    Its round 1 must use a distinct task ID and must NOT inherit acme/old's 2 failures.
	f.pr = newPR("https://ghe.example.com/acme/new/pull/7")
	cfgNew := repoconfig.Config{
		Name: "demo", Account: "work-ghe", FullName: "acme/new",
		CloneURL: "https://ghe.example.com/acme/new.git", BaseBranch: "main",
	}
	pNew1, err := PlanRound(context.Background(), acOld, cfgNew, dirs, 7)
	if err != nil || pNew1.Task == nil || pNew1.HandedOff {
		t.Fatalf("acme/new pass 1 = (%+v, %v), want planned task", pNew1, err)
	}
	if pNew1.Task.ID == oldTaskID {
		t.Fatalf("acme/new reused acme/old task ID %q", oldTaskID)
	}
	// One failure on acme/new must NOT trigger the 3-failure handoff.
	writeResult(t, dirs.out(pNew1.Task.ID), task.Result{
		TaskID: pNew1.Task.ID, Outcome: task.Failed, Reason: "new repo failure 1",
		FinishedAt: time.Now().Add(4 * time.Minute),
	})
	pNew2, err := PlanRound(context.Background(), acOld, cfgNew, dirs, 7)
	if err != nil || pNew2.Task == nil || pNew2.Task.ID != pNew1.Task.ID || pNew2.HandedOff {
		t.Fatalf("acme/new pass 2 after 1 failure = (%+v, %v), want retry %s without handoff", pNew2, err, pNew1.Task.ID)
	}
	// Two more failures within acme/new (total 3) do hand off acme/new.
	for i := range 2 {
		writeResult(t, dirs.out(pNew1.Task.ID), task.Result{
			TaskID: pNew1.Task.ID, Outcome: task.Failed, Reason: "new repo failure",
			FinishedAt: time.Now().Add(time.Duration(5+i) * time.Minute),
		})
		if i == 0 {
			pRetry, err := PlanRound(context.Background(), acOld, cfgNew, dirs, 7)
			if err != nil || pRetry.Task == nil || pRetry.Task.ID != pNew1.Task.ID || pRetry.HandedOff {
				t.Fatalf("acme/new pass 3 = (%+v, %v), want retry %s", pRetry, err, pNew1.Task.ID)
			}
		}
	}
	pNewHandoff, err := PlanRound(context.Background(), acOld, cfgNew, dirs, 7)
	if err != nil || !pNewHandoff.HandedOff || !strings.Contains(pNewHandoff.Reason, "Fix round 1 failed 3 times") {
		t.Fatalf("acme/new pass 4 after 3 failures = (%+v, %v), want handoff", pNewHandoff, err)
	}

	// 3. Rebinding alias "demo" to acme/old on github.com (different origin, same OWNER/REPO and HeadSHA)
	//    gets its own scoped round ID and does not inherit enterprise acme/old's attempts.
	f.pr = newPR("https://github.com/acme/old/pull/7")
	acGH := acBase
	acGH.AccountID = "personal"
	acGH.Web = ""
	cfgGH := repoconfig.Config{
		Name: "demo", Account: "personal", FullName: "acme/old",
		CloneURL: "https://github.com/acme/old.git", BaseBranch: "main",
	}
	pGH, err := PlanRound(context.Background(), acGH, cfgGH, dirs, 7)
	if err != nil || pGH.Task == nil || pGH.HandedOff {
		t.Fatalf("github.com acme/old pass 1 = (%+v, %v), want planned task", pGH, err)
	}
	if pGH.Task.ID == oldTaskID || pGH.Task.ID == pNew1.Task.ID {
		t.Fatalf("github.com acme/old task ID %q collided with enterprise IDs (%q, %q)", pGH.Task.ID, oldTaskID, pNew1.Task.ID)
	}
}

func TestCodeRabbitPROffAndMinSeverityInPlanRound(t *testing.T) {
	t.Parallel()
	// 1. coderabbit_pr_off skips @coderabbitai review while keeping coderabbit_off=false
	//    and still allows @coderabbitai verify on medium risk when coderabbit_verify=true.
	f := &fakeGitHub{t: t, pr: readyOnGitHub()}
	ac, cfg, dirs := appOn(t, f)
	cfg.CodeRabbitPROff = true
	cfg.CodeRabbitVerify = true
	if p, err := PlanRoundWith(context.Background(), ac, cfg, dirs, 7, RoundOptions{Risk: "medium"}); err != nil || !p.Asked || p.Promoted || p.Decision.Ask || !p.Decision.AskVerify {
		t.Fatalf("Ready (pr_off, verify on, medium) = %+v, %v", p, err)
	}
	if bodies := f.commentBodies(); len(bodies) != 1 || !strings.HasPrefix(bodies[0], "@coderabbitai verify\n") {
		t.Fatalf("Ready (pr_off, verify on) comments = %q; want only verify", bodies)
	}
	if p, err := PlanRoundWith(context.Background(), ac, cfg, dirs, 7, RoundOptions{Risk: "medium"}); err != nil || p.Asked || !p.Promoted {
		t.Fatalf("Ready (pr_off, verify on) second pass = %+v, %v; want immediate handoff", p, err)
	}

	// 2. coderabbit_min_severity filters out minor/nitpick/Question bot threads while
	//    still starting a fix round for major threads or owner-endorsed nitpicks.
	prFiltered := readyOnGitHub(reviewedSummary())
	prFiltered["reviewThreads"] = map[string]any{"totalCount": 3, "nodes": []any{
		map[string]any{
			"id": "PRRT_nit", "isResolved": false, "path": "a.go", "line": 1,
			"first":  map[string]any{"nodes": []any{map[string]any{"databaseId": 1, "author": map[string]any{"login": "coderabbitai", "__typename": "Bot"}, "body": "_🧹 Nitpick (assertive)_\nRename", "createdAt": "2026-10-13T12:04:00Z", "updatedAt": "2026-10-13T12:04:00Z"}}},
			"recent": map[string]any{"nodes": []any{map[string]any{"databaseId": 1, "author": map[string]any{"login": "coderabbitai", "__typename": "Bot"}, "body": "_🧹 Nitpick (assertive)_\nRename", "createdAt": "2026-10-13T12:04:00Z", "updatedAt": "2026-10-13T12:04:00Z"}}},
		},
		map[string]any{
			"id": "PRRT_min", "isResolved": false, "path": "a.go", "line": 2,
			"first":  map[string]any{"nodes": []any{map[string]any{"databaseId": 2, "author": map[string]any{"login": "coderabbitai", "__typename": "Bot"}, "body": "_🟡 Minor_\nCleanup", "createdAt": "2026-10-13T12:04:00Z", "updatedAt": "2026-10-13T12:04:00Z"}}},
			"recent": map[string]any{"nodes": []any{map[string]any{"databaseId": 2, "author": map[string]any{"login": "coderabbitai", "__typename": "Bot"}, "body": "_🟡 Minor_\nCleanup", "createdAt": "2026-10-13T12:04:00Z", "updatedAt": "2026-10-13T12:04:00Z"}}},
		},
		map[string]any{
			"id": "PRRT_q", "isResolved": false, "path": "a.go", "line": 3,
			"first":  map[string]any{"nodes": []any{map[string]any{"databaseId": 3, "author": map[string]any{"login": "coderabbitai", "__typename": "Bot"}, "body": "_🟠 Major_\n\nQuestion: Intentional?", "createdAt": "2026-10-13T12:04:00Z", "updatedAt": "2026-10-13T12:04:00Z"}}},
			"recent": map[string]any{"nodes": []any{map[string]any{"databaseId": 3, "author": map[string]any{"login": "coderabbitai", "__typename": "Bot"}, "body": "_🟠 Major_\n\nQuestion: Intentional?", "createdAt": "2026-10-13T12:04:00Z", "updatedAt": "2026-10-13T12:04:00Z"}}},
		},
	}}
	fFloor := &fakeGitHub{t: t, pr: prFiltered}
	acF, cfgF, dirsF := appOn(t, fFloor)
	cfgF.CodeRabbitMinSeverity = "major"
	if p, err := PlanRound(context.Background(), acF, cfgF, dirsF, 7); err != nil || p.Task != nil || p.Decision.Act {
		t.Fatalf("PlanRound(min_severity=major, only skipped threads) = %+v, %v; want no fix round", p, err)
	}
	// Adding a major thread plans a fix round for that thread alone.
	nodes := prFiltered["reviewThreads"].(map[string]any)["nodes"].([]any)
	nodes = append(nodes, map[string]any{
		"id": "PRRT_maj", "isResolved": false, "path": "b.go", "line": 4,
		"first":  map[string]any{"nodes": []any{map[string]any{"databaseId": 4, "author": map[string]any{"login": "coderabbitai", "__typename": "Bot"}, "body": "_🟠 Major_\nFix race", "createdAt": "2026-10-13T12:04:00Z", "updatedAt": "2026-10-13T12:04:00Z"}}},
		"recent": map[string]any{"nodes": []any{map[string]any{"databaseId": 4, "author": map[string]any{"login": "coderabbitai", "__typename": "Bot"}, "body": "_🟠 Major_\nFix race", "createdAt": "2026-10-13T12:04:00Z", "updatedAt": "2026-10-13T12:04:00Z"}}},
	})
	prFiltered["reviewThreads"] = map[string]any{"totalCount": 4, "nodes": nodes}
	if p, err := PlanRound(context.Background(), acF, cfgF, dirsF, 7); err != nil || p.Task == nil || len(p.Decision.Threads) != 1 || p.Decision.Threads[0].ID != "PRRT_maj" {
		t.Fatalf("PlanRound(min_severity=major, with major thread) = %+v, %v; want only PRRT_maj", p, err)
	}

	// 3. Case-insensitive review_provider="AGY" suppresses both @coderabbitai review
	//    and @coderabbitai verify even when coderabbit_verify=true.
	fAgy := &fakeGitHub{t: t, pr: readyOnGitHub()}
	acA, cfgA, dirsA := appOn(t, fAgy)
	cfgA.ReviewProvider = "  AGY  "
	cfgA.CodeRabbitVerify = true
	if p, err := PlanRoundWith(context.Background(), acA, cfgA, dirsA, 7, RoundOptions{Risk: "medium"}); err != nil || p.Asked || !p.Promoted || p.Decision.Ask || p.Decision.AskVerify {
		t.Fatalf("Ready (review_provider=AGY, verify=true) = %+v, %v; want immediate promotion with no CodeRabbit asks", p, err)
	}
	for _, body := range fAgy.commentBodies() {
		if strings.Contains(body, "@coderabbitai") {
			t.Fatalf("Ready (review_provider=AGY) posted unexpected @coderabbitai comment = %q", body)
		}
	}
}
