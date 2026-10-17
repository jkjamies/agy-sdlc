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

	"github.com/jkjamies/agy-sdlc/internal/app"
	"github.com/jkjamies/agy-sdlc/internal/githubapp"
	"github.com/jkjamies/agy-sdlc/internal/githubauth"
	"github.com/jkjamies/agy-sdlc/internal/publish"
	"github.com/jkjamies/agy-sdlc/internal/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/resolve"
	"github.com/jkjamies/agy-sdlc/internal/task"
)

// fakeGitHub is GitHub for one pull request, #7 in o/r: it answers the
// resolver's read of the pull request with pr, and records every call and
// the login it was made with.
type fakeGitHub struct {
	t       *testing.T
	mu      sync.Mutex
	pr      map[string]any // the pull request, as the resolver's query reads it
	calls   []string
	bodies  []string
	failOn  string // a call that gets a 502
	readied bool   // the pull request has been ready before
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
	pull map[string]any
	// checks are the head's check runs and statuses, as the resolver's
	// query of them reads them: none, by default. checksRefused answers that
	// query as GitHub does an App without the permissions for it.
	checks        []any
	checksRefused bool
	// requiresCurrent is the base's ruleset requiring a branch to be current
	// before it merges, and protected its classic branch protection
	// requiring it.
	requiresCurrent, protected bool
}

func (f *fakeGitHub) serve(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	call := r.Method + " " + r.URL.Path
	if r.URL.Path == "/graphql" {
		switch q := string(b); {
		case strings.Contains(q, "markPullRequestReadyForReview"):
			call += " ready"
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
		reply(map[string]any{"data": map[string]any{"repository": map[string]any{"pullRequest": map[string]any{
			"id": f.pr["id"], "isDraft": f.pr["isDraft"], "readied": map[string]any{"nodes": readied}}}}})
	case strings.HasSuffix(call, " ready"):
		reply(map[string]any{"data": map[string]any{"markPullRequestReadyForReview": map[string]any{"pullRequest": map[string]any{"isDraft": false}}}})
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
	case call == "GET /repos/o/r/pulls":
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
		if strings.HasPrefix(c, "POST /repos/") || strings.HasPrefix(c, "PUT /repos/") || strings.HasSuffix(c, " ready") || strings.HasPrefix(c, "DELETE ") {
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
	cfg := repoconfig.Config{Name: "kw", CloneURL: "https://github.com/o/r.git", Reviewers: []string{"teammate"}}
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
	// The earlier run answered a thread this run's plan doesn't have.
	f := &fakeGitHub{t: t}
	p, err := publishFix(t, f, Published{PR: 7, Commit: sha, Branch: "agy/KW-1", Replied: []string{"T9"}, Issued: issued.Add(-time.Hour)})
	if err != nil || !p.HandedOff {
		t.Fatalf("Publish() = %+v, %v; what an earlier run did can't stop this one", p, err)
	}
}

func TestOnlyTheTaskSaysWhichRunARecordIsFor(t *testing.T) {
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

func TestABranchBehindItsBaseIsUpdatedOncePerHead(t *testing.T) {
	behind := func() map[string]any {
		pr := draftOnGitHub()
		pr["isDraft"], pr["mergeable"], pr["mergeStateStatus"] = false, "MERGEABLE", "BEHIND"
		return pr
	}
	// A base that doesn't require it is left as it is, with no merge commit.
	f := &fakeGitHub{t: t, pr: behind()}
	plan, _ := planOn(t, f)
	if p, err := plan(); err != nil || p.Updated || len(f.writes()) != 0 {
		t.Fatalf("PlanRound() of a base that doesn't require it = %+v, %v, writes %v", p, err, f.writes())
	}
	// Its branch protection requiring it does, as its ruleset does below.
	f = &fakeGitHub{t: t, pr: behind(), protected: true}
	plan, _ = planOn(t, f)
	if p, err := plan(); err != nil || !p.Updated {
		t.Fatalf("PlanRound() of a protected base = %+v, %v", p, err)
	}
	f = &fakeGitHub{t: t, pr: behind(), requiresCurrent: true}
	plan, _ = planOn(t, f)
	p, err := plan()
	if err != nil || !p.Updated || p.Task != nil {
		t.Fatalf("PlanRound() = %+v, %v", p, err)
	}
	if w := f.writes(); len(w) != 1 || w[0] != "PUT /repos/o/r/pulls/7/update-branch" || f.body(w[0]) != `{"expected_head_sha":"`+sha+`"}` {
		t.Fatalf("writes = %v, %s; a merge, and only while the branch is at the head read", w, f.body("PUT /repos/o/r/pulls/7/update-branch"))
	}
	// Asked once for this head, it isn't asked again.
	if p, err := plan(); err != nil || p.Updated || len(f.writes()) != 1 {
		t.Fatalf("PlanRound() again = %+v, %v, writes %v", p, err, f.writes())
	}
	// GitHub refusing, as for a base that changed its workflows, is acting
	// that failed, which goes to a person once it keeps failing.
	f = &fakeGitHub{t: t, pr: behind(), requiresCurrent: true, failOn: "update-branch"}
	plan, _ = planOn(t, f)
	if p, err := plan(); !errors.Is(err, ErrActing) || p.Updated {
		t.Fatalf("PlanRound() = %+v, %v", p, err)
	}
}

func TestAConflictingPullRequestGoesToTheOwner(t *testing.T) {
	pr := draftOnGitHub()
	pr["isDraft"], pr["mergeable"] = false, "CONFLICTING"
	f := &fakeGitHub{t: t, pr: pr}
	plan, _ := planOn(t, f)
	p, err := plan()
	if err != nil || !p.HandedOff || !strings.Contains(p.Reason, "conflicts with main") {
		t.Fatalf("PlanRound() = %+v, %v", p, err)
	}
	if notes := f.commentBodies(); len(notes) != 1 || !strings.Contains(notes[0], "it conflicts with main, which the owner settles") {
		t.Fatalf("notes = %q", notes)
	}
}

func TestADraftWithNobodyToAskGoesReady(t *testing.T) {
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

func TestADraftThatFailedToGoReadyIsNotNotedTwice(t *testing.T) {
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
	path := filepath.Join(t.TempDir(), "prs", "kw-7.json")
	t0 := time.Date(2026, 10, 13, 12, 0, 0, 0, time.UTC)
	if got, err := headSeen(path, sha, t0); err != nil || !got.At.Equal(t0) {
		t.Fatalf("first sight = %v, %v", got.At, err)
	}
	if err := setAsked(path, t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := setHandoff(path, "why"); err != nil {
		t.Fatal(err)
	}
	if got, _ := headSeen(path, sha, t0.Add(time.Hour)); !got.At.Equal(t0) || !got.AskedAt.Equal(t0.Add(time.Minute)) {
		t.Fatalf("the same head seen again = %+v; it keeps its first sight and its ask", got)
	}
	other := strings.Repeat("f", 40)
	got, _ := headSeen(path, other, t0.Add(time.Hour))
	if !got.At.Equal(t0.Add(time.Hour)) || !got.AskedAt.IsZero() {
		t.Fatalf("a new head = %+v; it starts its own wait, unasked", got)
	}
	if got.Handoff != "why" {
		t.Fatalf("a new head = %+v; a handoff in progress carries over", got)
	}
	// A time ahead of now, as a clock that went back leaves, starts again.
	if got, _ := headSeen(path, other, t0); !got.At.Equal(t0) {
		t.Fatalf("a recorded time in the future = %v, want now", got.At)
	}
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := headSeen(path, sha, t0); err == nil {
		t.Fatal("a record that doesn't parse must be an error")
	}
}
