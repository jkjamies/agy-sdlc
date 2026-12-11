package orchestrator

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/tickets"
	"github.com/jkjamies/agy-sdlc/internal/platform/queue"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/publisher/flow"
	"github.com/jkjamies/agy-sdlc/internal/publisher/resolve"
)

func TestDispatchCallsPrepareMirrorAndSetsSeedBaseSHAOnResume(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	shaBase := strings.Repeat("a", 40)
	shaSeed := strings.Repeat("b", 40)
	const wantKey = "kw-0123456789ab"

	var calls []task.Task
	e.o.Results = func(taskID string) (task.Result, error) {
		return task.Result{TaskID: taskID, BaseSHA: shaSeed}, nil
	}
	e.o.PrepareMirror = func(_ context.Context, _ string, _ repoconfig.Config, tk *task.Task) error {
		tk.BaseSHA = shaBase
		tk.MirrorKey = wantKey
		calls = append(calls, *tk)
		return nil
	}

	e.tick(t) // intake + triage
	e.tick(t) // plan
	e.tick(t) // dispatch KindNew
	r := e.want(t, store.Queued)
	if r.Task.BaseSHA != shaBase || r.Task.MirrorKey != wantKey || r.Task.SeedBaseSHA != "" {
		t.Fatalf("new task mirror metadata = (base=%q key=%q seed=%q)", r.Task.BaseSHA, r.Task.MirrorKey, r.Task.SeedBaseSHA)
	}
	if len(calls) != 1 {
		t.Fatalf("PrepareMirror calls = %d, want 1", len(calls))
	}

	// Simulate a resumed dispatch: SeedBaseSHA must be populated from o.Results before PrepareMirror runs.
	r.Task.Resume = true
	r.State = store.Planned
	r.Resume = true
	if _, err := e.o.Queue.Cancel(r.Task.ID); err != nil {
		t.Fatal(err)
	}
	if err := e.o.dispatch(context.Background(), &r, store.Queued, "resumed"); err != nil {
		t.Fatalf("dispatch(resume): %v", err)
	}
	if len(calls) != 2 || calls[1].SeedBaseSHA != shaSeed || r.Task.SeedBaseSHA != shaSeed {
		t.Fatalf("resumed PrepareMirror = %+v, want SeedBaseSHA=%s", calls, shaSeed)
	}
}

func TestBranchExistsForTakesPrecedence(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	var gotAcct, gotBranch string
	e.o.BranchExistsFor = func(_ context.Context, account string, _ repoconfig.Config, branch string) (bool, error) {
		gotAcct, gotBranch = account, branch
		return true, nil
	}
	ok, err := e.o.branchExistsFor(context.Background(), "work-pat", repoconfig.Config{Name: "kw", CloneURL: "https://github.com/o/r.git"}, "agy/sched-nightly")
	if err != nil || !ok {
		t.Fatalf("branchExistsFor = (%v, %v), want (true, nil)", ok, err)
	}
	if gotAcct != "work-pat" || gotBranch != "agy/sched-nightly" {
		t.Fatalf("BranchExistsFor saw (%q, %q)", gotAcct, gotBranch)
	}
}

func TestDispatchRefitsOrRejectsResolveRoundOverMaxItemAfterPrepareMirror(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	shaHead := strings.Repeat("a", 40)
	shaBase := strings.Repeat("b", 40)
	const wantKey = "very-long-repository-mirror-key-name-0123456789ab"

	e.o.PrepareMirror = func(_ context.Context, _ string, _ repoconfig.Config, tk *task.Task) error {
		tk.MirrorKey = wantKey
		return nil
	}

	// Build a resolve task with Context == nil packed right up to queue.MaxItem before MirrorKey.
	rec := store.Record{
		ID:     "kw-pr7-r1",
		Ticket: tickets.Ticket{Repo: "kw", Key: "KW-7"},
		PR:     7,
		Task: task.Task{
			ID:      "kw-pr7-r1",
			Kind:    task.KindResolve,
			Repo:    "kw",
			BaseRef: "main",
			Ticket:  task.Ticket{Source: task.SourceGitHubPR, Key: "KW-7", Title: "Fix"},
			PR: &task.PullRequest{
				Number:   7,
				HeadRef:  "agy/KW-7",
				HeadSHA:  shaHead,
				BaseSHA:  shaBase,
				Round:    1,
				Comments: []task.PRComment{{ID: "P1", CommentID: 10, Author: "owner", Body: strings.Repeat("x", queue.MaxItem)}},
			},
		},
	}
	if !flow.FitResolveTask(&rec.Task) {
		t.Fatal("pre-dispatch FitResolveTask failed")
	}
	if err := e.o.dispatch(context.Background(), &rec, store.Fixing, "fix round 1"); err != nil {
		t.Fatalf("dispatch(refit resolve): %v", err)
	}
	if rec.Task.MirrorKey != wantKey {
		t.Fatalf("mirror key = %q, want %q", rec.Task.MirrorKey, wantKey)
	}
	// Claiming from queue proves the written file is strictly <= queue.MaxItem.
	it, _, ok, err := e.q.Claim()
	if err != nil || !ok {
		t.Fatalf("Claim() = (%+v, %v, %v), want ok", it, ok, err)
	}
	if it.Task.ID != rec.Task.ID {
		t.Fatalf("claimed ID = %q, want %q", it.Task.ID, rec.Task.ID)
	}
	if err := it.Task.Validate(); err != nil {
		t.Fatalf("claimed task Validate(): %v", err)
	}

	// An unshrinkable resolve task still exceeding queue.MaxItem must be rejected before Queue.Push.
	oversized := store.Record{
		ID:     "kw-pr8-r1",
		Ticket: tickets.Ticket{Repo: "kw", Key: "KW-8"},
		PR:     8,
		Task: task.Task{
			ID:      "kw-pr8-r1",
			Kind:    task.KindResolve,
			Repo:    "kw",
			BaseRef: "main",
			Ticket:  task.Ticket{Source: task.SourceGitHubPR, Key: "KW-8", Title: "Too big"},
			PR: &task.PullRequest{
				Number:  8,
				HeadRef: "agy/KW-8",
				HeadSHA: shaHead,
				Round:   1,
				Threads: []task.Thread{{ID: "T1", Asks: []task.Ask{{Body: strings.Repeat("y", queue.MaxItem+1024)}}}},
			},
		},
	}
	if err := e.o.dispatch(context.Background(), &oversized, store.Fixing, "fix round 1"); err == nil {
		t.Fatal("expected dispatch to reject oversized resolve task")
	}
	if pending, err := e.q.Pending(oversized.Task.ID); err != nil || pending {
		t.Fatalf("oversized resolve task should not be queued: pending=%v err=%v", pending, err)
	}

	// An oversized non-resolve task must also be rejected before Queue.Push.
	oversizedNew := store.Record{
		ID:     "KW-9",
		Ticket: tickets.Ticket{Repo: "kw", Key: "KW-9"},
		Task: task.Task{
			ID:      "KW-9",
			Kind:    task.KindNew,
			Repo:    "kw",
			BaseRef: "main",
			Ticket:  task.Ticket{Source: task.SourceGitHub, Key: "KW-9", Title: "Big", Body: strings.Repeat("z", queue.MaxItem+1024)},
		},
	}
	if err := e.o.dispatch(context.Background(), &oversizedNew, store.Queued, "new"); err == nil {
		t.Fatal("expected dispatch to reject oversized new task")
	}
}

func TestAdoptMatchesPRURLHostAgainstAccountWeb(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	delete(e.src.tickets, "KW-12")

	gheCfg := repoconfig.Config{
		Name:       "widget",
		Account:    "work-ghe",
		FullName:   "acme/widget",
		CloneURL:   "https://ghe.example.com/acme/widget.git",
		BaseBranch: "main",
	}
	ghCfg := repoconfig.Config{
		Name:       "gh-widget",
		Account:    "personal",
		FullName:   "acme/widget",
		CloneURL:   "https://github.com/acme/widget.git",
		BaseBranch: "main",
	}
	e.o.AccountWeb = func(account string) (string, error) {
		switch account {
		case "work-ghe":
			return "https://ghe.example.com", nil
		case "personal":
			return "", nil
		default:
			return "", os.ErrNotExist
		}
	}
	e.o.RepoList = func() ([]repoconfig.Config, error) {
		return []repoconfig.Config{gheCfg}, nil
	}
	e.o.Repos = func(name string) (repoconfig.Config, error) {
		switch name {
		case "widget":
			return gheCfg, nil
		case "gh-widget":
			return ghCfg, nil
		default:
			return repoconfig.Config{}, os.ErrNotExist
		}
	}

	// 1. A github.com PR URL must NOT match an enterprise-host repo with the same FullName.
	if _, err := e.o.Adopt(ctx, "https://github.com/acme/widget/pull/7"); err == nil {
		t.Fatal("Adopt(github.com URL) matched enterprise repo via RepoList; want error")
	}
	// Same rejection on the Repos fallback branch when RepoList is nil.
	savedList := e.o.RepoList
	e.o.RepoList = nil
	if _, err := e.o.Adopt(ctx, "https://github.com/acme/widget/pull/7"); err == nil {
		t.Fatal("Adopt(github.com URL) matched enterprise repo via Repos fallback; want error")
	}
	// Matching enterprise URL succeeds on the Repos fallback branch too.
	e.gh.adoptedPR = resolve.PR{
		Number:  7,
		URL:     "https://ghe.example.com/acme/widget/pull/7",
		Title:   "Enterprise PR",
		Body:    "Description",
		HeadRef: "feat/x",
		BaseRef: "main",
	}
	if said, err := e.o.Adopt(ctx, "https://ghe.example.com/acme/widget/pull/7"); err != nil || !strings.Contains(said, "Adopted acme/widget#7") {
		t.Fatalf("Adopt(enterprise URL via Repos) = (%q, %v)", said, err)
	}
	// Drop with wrong host URL must not match the enterprise record; matching host URL drops it.
	if _, err := e.o.Drop(ctx, "https://github.com/acme/widget/pull/7"); err == nil {
		t.Fatal("Drop(github.com URL) matched enterprise record; want error")
	}
	if _, err := e.o.Drop(ctx, "https://ghe.example.com/acme/widget/pull/7"); err != nil {
		t.Fatalf("Drop(enterprise URL) = %v", err)
	}
	e.gh.adoptedPR = resolve.PR{}
	e.o.RepoList = savedList

	// 2. With both enterprise and github.com repos sharing FullName, github.com URL selects the github.com repo.
	e.o.RepoList = func() ([]repoconfig.Config, error) {
		return []repoconfig.Config{gheCfg, ghCfg}, nil
	}
	if said, err := e.o.Adopt(ctx, "https://github.com/acme/widget/pull/9"); err != nil || !strings.Contains(said, "Adopted acme/widget#9") {
		t.Fatalf("Adopt(github.com URL with both configs) = (%q, %v)", said, err)
	}
	recs, err := e.table.List()
	if err != nil {
		t.Fatal(err)
	}
	var gotGH store.Record
	for _, r := range recs {
		if r.PR == 9 {
			gotGH = r
		}
	}
	if gotGH.Ticket.Repo != "gh-widget" || gotGH.Account != "personal" {
		t.Fatalf("adopted github.com PR record = (repo=%q, account=%q), want (gh-widget, personal)", gotGH.Ticket.Repo, gotGH.Account)
	}

	// 3. Hostless OWNER/REPO#N stays on its separate matching path.
	if said, err := e.o.Adopt(ctx, "acme/widget#11"); err != nil || !strings.Contains(said, "Adopted acme/widget#11") {
		t.Fatalf("Adopt(hostless) = (%q, %v)", said, err)
	}

	// 4. Even when AccountWeb is nil, cloneURLWebOrigin rejects mismatched enterprise clone URLs.
	e.o.AccountWeb = nil
	for _, cloneURL := range []string{
		"https://ghe.example.com/acme/widget.git",
		"git@ghe.example.com:acme/widget.git",
		"ssh://git@ghe.example.com/acme/widget.git",
	} {
		ent := gheCfg
		ent.CloneURL = cloneURL
		e.o.RepoList = func() ([]repoconfig.Config, error) { return []repoconfig.Config{ent}, nil }
		e.o.Repos = func(string) (repoconfig.Config, error) { return repoconfig.Config{}, os.ErrNotExist }
		if _, err := e.o.Adopt(ctx, "https://github.com/acme/widget/pull/15"); err == nil {
			t.Fatalf("Adopt(github.com URL) with AccountWeb=nil matched %s; want error", cloneURL)
		}
	}
}

func TestReboundRepoOriginIsolationInDropAndAdopt(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	delete(e.src.tickets, "KW-12")

	gheCfg := repoconfig.Config{
		Name:       "demo",
		Account:    "work-ghe",
		FullName:   "acme/svc",
		CloneURL:   "https://ghe.example.com/acme/svc.git",
		BaseBranch: "main",
	}
	ghCfg := repoconfig.Config{
		Name:       "demo",
		Account:    "personal",
		FullName:   "acme/svc",
		CloneURL:   "https://github.com/acme/svc.git",
		BaseBranch: "main",
	}
	e.o.AccountWeb = func(account string) (string, error) {
		switch account {
		case "work-ghe":
			return "https://ghe.example.com", nil
		case "personal":
			return "", nil
		default:
			return "", os.ErrNotExist
		}
	}
	current := gheCfg
	e.o.RepoList = func() ([]repoconfig.Config, error) {
		return []repoconfig.Config{current}, nil
	}
	e.o.Repos = func(name string) (repoconfig.Config, error) {
		if name == "demo" {
			return current, nil
		}
		return repoconfig.Config{}, os.ErrNotExist
	}

	// 1. Adopt enterprise PR #7 under alias "demo".
	e.gh.adoptedPR = resolve.PR{
		Number:  7,
		URL:     "https://ghe.example.com/acme/svc/pull/7",
		Title:   "Enterprise PR",
		Body:    "Description",
		HeadRef: "feat/x",
		BaseRef: "main",
	}
	if said, err := e.o.Adopt(ctx, "https://ghe.example.com/acme/svc/pull/7"); err != nil || !strings.Contains(said, "Adopted acme/svc#7") {
		t.Fatalf("Adopt(enterprise PR #7) = (%q, %v)", said, err)
	}
	recs, err := e.table.List()
	if err != nil || len(recs) != 1 {
		t.Fatalf("records after enterprise adopt = (%+v, %v)", recs, err)
	}
	entID := recs[0].ID

	// 2. Rebind alias "demo" from work-ghe to personal (github.com).
	current = ghCfg

	// Dropping github.com PR #7 must NOT drop the enterprise record even though repo alias and PR number match.
	if _, err := e.o.Drop(ctx, "https://github.com/acme/svc/pull/7"); err == nil {
		t.Fatal("Drop(github.com URL) matched rebound enterprise record; want error")
	}
	entRec, ok, err := e.table.Get(entID)
	if err != nil || !ok || entRec.State != store.Published {
		t.Fatalf("enterprise record after wrong-origin Drop = (%+v, %v, %v), want Published", entRec, ok, err)
	}

	// Dropping by the enterprise URL still drops the enterprise record.
	if _, err := e.o.Drop(ctx, "https://ghe.example.com/acme/svc/pull/7"); err != nil {
		t.Fatalf("Drop(enterprise URL after rebind) = %v", err)
	}
	entRec, _, err = e.table.Get(entID)
	if err != nil || entRec.State != store.Dropped {
		t.Fatalf("enterprise record after enterprise Drop = (%+v, %v), want Dropped", entRec, err)
	}

	// 3. Adopting github.com PR #7 must NOT reuse or overwrite the dropped enterprise record.
	e.gh.adoptedPR = resolve.PR{
		Number:  7,
		URL:     "https://github.com/acme/svc/pull/7",
		Title:   "GitHub.com PR",
		Body:    "Description",
		HeadRef: "feat/y",
		BaseRef: "main",
	}
	said, err := e.o.Adopt(ctx, "https://github.com/acme/svc/pull/7")
	if err != nil || !strings.Contains(said, "Adopted acme/svc#7") {
		t.Fatalf("Adopt(github.com PR #7 after rebind) = (%q, %v), want new Adopted record", said, err)
	}
	if gotAcct := e.gh.adoptAccounts[len(e.gh.adoptAccounts)-1]; gotAcct != "personal" {
		t.Fatalf("Adopt(github.com PR #7) account = %q, want personal", gotAcct)
	}
	entRec, ok, err = e.table.Get(entID)
	if err != nil || !ok || entRec.State != store.Dropped || entRec.Account != "work-ghe" || entRec.PRURL != "https://ghe.example.com/acme/svc/pull/7" {
		t.Fatalf("dropped enterprise record altered by github.com Adopt = (%+v, %v, %v)", entRec, ok, err)
	}
	recs, err = e.table.List()
	if err != nil || len(recs) != 2 {
		t.Fatalf("records after github.com Adopt = %d (err=%v), want 2 distinct records", len(recs), err)
	}
	var ghID string
	for _, r := range recs {
		if r.ID != entID {
			ghID = r.ID
			if r.Account != "personal" || r.PRURL != "https://github.com/acme/svc/pull/7" || r.State != store.Published {
				t.Fatalf("new github.com record = %+v", r)
			}
		}
	}

	// Dropping and re-adopting github.com PR #7 operates on the github.com record, never the enterprise record.
	if _, err := e.o.Drop(ctx, "https://github.com/acme/svc/pull/7"); err != nil {
		t.Fatalf("Drop(github.com PR #7) = %v", err)
	}
	ghRec, _, _ := e.table.Get(ghID)
	if ghRec.State != store.Dropped {
		t.Fatalf("github.com record state after Drop = %s, want dropped", ghRec.State)
	}
	if said, err := e.o.Adopt(ctx, "https://github.com/acme/svc/pull/7"); err != nil || !strings.Contains(said, "Re-adopted acme/svc#7") {
		t.Fatalf("re-Adopt(github.com PR #7) = (%q, %v), want Re-adopted", said, err)
	}
	if gotAcct := e.gh.adoptAccounts[len(e.gh.adoptAccounts)-1]; gotAcct != "personal" {
		t.Fatalf("re-Adopt(github.com PR #7) account = %q, want personal", gotAcct)
	}
	entRec, _, _ = e.table.Get(entID)
	if entRec.State != store.Dropped {
		t.Fatalf("enterprise record state after github.com re-Adopt = %s, want dropped", entRec.State)
	}

	// Re-adopting the dropped enterprise record by ID must fail while alias "demo" is rebound to github.com.
	callsBefore := len(e.gh.adoptedCalls)
	if _, err := e.o.Adopt(ctx, entID); err == nil {
		t.Fatal("Adopt(enterprise record ID while alias rebound to github.com) succeeded; want error")
	}
	if len(e.gh.adoptedCalls) != callsBefore {
		t.Fatalf("Adopt(mismatched origin ID) called GitHub: %v", e.gh.adoptedCalls)
	}

	// 4. An enterprise record pinned only by Account (empty PRURL) is also rejected for github.com Drop/Adopt.
	acctOnly := store.Record{
		ID:      "ENT-12",
		State:   store.Published,
		Account: "work-ghe",
		PR:      12,
		Ticket:  tickets.Ticket{Source: "jira", Key: "ENT-12", Repo: "demo"},
	}
	if err := e.table.Put(acctOnly); err != nil {
		t.Fatal(err)
	}
	if _, err := e.o.Drop(ctx, "https://github.com/acme/svc/pull/12"); err == nil {
		t.Fatal("Drop(github.com URL) matched account-only enterprise record; want error")
	}
	gotAcctOnly, _, err := e.table.Get("ENT-12")
	if err != nil || gotAcctOnly.State != store.Published {
		t.Fatalf("ENT-12 after wrong-origin Drop = (%+v, %v), want Published", gotAcctOnly, err)
	}
}

func TestSameHostAliasMoveAndIssuePRURLIsolation(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	delete(e.src.tickets, "KW-12")

	oldCfg := repoconfig.Config{
		Name:       "demo",
		Account:    "work-ghe",
		FullName:   "acme/old",
		CloneURL:   "https://ghe.example.com/acme/old.git",
		BaseBranch: "main",
	}
	newCfg := repoconfig.Config{
		Name:       "demo",
		Account:    "work-ghe",
		FullName:   "acme/new",
		CloneURL:   "https://ghe.example.com/acme/new.git",
		BaseBranch: "main",
	}
	e.o.AccountWeb = func(account string) (string, error) {
		switch account {
		case "work-ghe":
			return "https://ghe.example.com", nil
		case "personal":
			return "", nil
		default:
			return "", os.ErrNotExist
		}
	}
	current := oldCfg
	e.o.RepoList = func() ([]repoconfig.Config, error) { return []repoconfig.Config{current}, nil }
	e.o.Repos = func(name string) (repoconfig.Config, error) {
		if name == "demo" {
			return current, nil
		}
		return repoconfig.Config{}, os.ErrNotExist
	}

	ctx := t.Context()
	// 1. Adopt acme/old#7 on enterprise host under alias "demo".
	e.gh.adoptedPR = resolve.PR{
		Number:  7,
		URL:     "https://ghe.example.com/acme/old/pull/7",
		Title:   "Old repo PR",
		HeadRef: "feat/old",
		BaseRef: "main",
	}
	if said, err := e.o.Adopt(ctx, "https://ghe.example.com/acme/old/pull/7"); err != nil || !strings.Contains(said, "Adopted acme/old#7") {
		t.Fatalf("Adopt(acme/old#7) = (%q, %v)", said, err)
	}
	recs, err := e.table.List()
	if err != nil || len(recs) != 1 {
		t.Fatalf("records after acme/old adopt = (%+v, %v)", recs, err)
	}
	oldID := recs[0].ID

	// 2. Move alias "demo" from acme/old to acme/new on the same enterprise host.
	current = newCfg

	// Drop with acme/new/pull/7 must NOT select or drop acme/old/pull/7.
	if _, err := e.o.Drop(ctx, "https://ghe.example.com/acme/new/pull/7"); err == nil {
		t.Fatal("Drop(acme/new/pull/7) matched acme/old/pull/7; want error")
	}
	oldRec, _, err := e.table.Get(oldID)
	if err != nil || oldRec.State != store.Published {
		t.Fatalf("old record after acme/new Drop = (%+v, %v), want Published", oldRec, err)
	}

	// Drop with acme/old/pull/7 drops the old record.
	if _, err := e.o.Drop(ctx, "https://ghe.example.com/acme/old/pull/7"); err != nil {
		t.Fatalf("Drop(acme/old/pull/7) = %v", err)
	}

	// 3. Adopting acme/new/pull/7 must NOT reuse the dropped acme/old/pull/7 record.
	e.gh.adoptedPR = resolve.PR{
		Number:  7,
		URL:     "https://ghe.example.com/acme/new/pull/7",
		Title:   "New repo PR",
		HeadRef: "feat/new",
		BaseRef: "main",
	}
	if said, err := e.o.Adopt(ctx, "https://ghe.example.com/acme/new/pull/7"); err != nil || !strings.Contains(said, "Adopted acme/new#7") {
		t.Fatalf("Adopt(acme/new/pull/7) = (%q, %v), want new Adopted record", said, err)
	}
	oldRec, _, err = e.table.Get(oldID)
	if err != nil || oldRec.State != store.Dropped || oldRec.PRURL != "https://ghe.example.com/acme/old/pull/7" || oldRec.Ticket.Key != "acme/old#7" {
		t.Fatalf("dropped old record overwritten by acme/new adopt = (%+v, %v)", oldRec, err)
	}
	recs, err = e.table.List()
	if err != nil || len(recs) != 2 {
		t.Fatalf("records after acme/new adopt = %d (err=%v), want 2", len(recs), err)
	}

	// Dropping and re-adopting acme/new/pull/7 reconnects the acme/new record and preserves its ID.
	var newID string
	for _, r := range recs {
		if r.ID != oldID {
			newID = r.ID
		}
	}
	if _, err := e.o.Drop(ctx, "https://ghe.example.com/acme/new/pull/7"); err != nil {
		t.Fatalf("Drop(acme/new/pull/7) = %v", err)
	}
	if said, err := e.o.Adopt(ctx, "https://ghe.example.com/acme/new/pull/7"); err != nil || !strings.Contains(said, "Re-adopted acme/new#7") {
		t.Fatalf("re-Adopt(acme/new/pull/7) = (%q, %v), want Re-adopted", said, err)
	}
	newRec, _, err := e.table.Get(newID)
	if err != nil || newRec.State != store.Published || newRec.PRURL != "https://ghe.example.com/acme/new/pull/7" {
		t.Fatalf("reconnected acme/new record = (%+v, %v)", newRec, err)
	}

	// Re-adopting the dropped acme/old record by ID must fail while alias "demo" points to acme/new,
	// both when PRURL is set and for a legacy record whose identity is only in Ticket.Key.
	callsBefore := len(e.gh.adoptedCalls)
	if _, err := e.o.Adopt(ctx, oldID); err == nil {
		t.Fatal("Adopt(dropped acme/old ID while alias points to acme/new) succeeded; want error")
	}
	legacyKeyOnly := store.Record{
		ID:      "OLD-KEY-7",
		State:   store.Dropped,
		Account: "work-ghe",
		PR:      7,
		Ticket:  tickets.Ticket{Source: task.SourceGitHubPR, Key: "acme/old#7", Repo: "demo"},
	}
	if err := e.table.Put(legacyKeyOnly); err != nil {
		t.Fatal(err)
	}
	if _, err := e.o.Adopt(ctx, "OLD-KEY-7"); err == nil {
		t.Fatal("Adopt(dropped key-only acme/old ID while alias points to acme/new) succeeded; want error")
	}
	if len(e.gh.adoptedCalls) != callsBefore {
		t.Fatalf("Adopt(mismatched repo ID) called GitHub: %v", e.gh.adoptedCalls)
	}
	// Re-adopting acme/new by ID still succeeds after dropping it when the alias matches.
	if _, err := e.o.Drop(ctx, newID); err != nil {
		t.Fatalf("Drop(newID) = %v", err)
	}
	if said, err := e.o.Adopt(ctx, newID); err != nil || !strings.Contains(said, "Re-adopted acme/new#7") {
		t.Fatalf("Adopt(matching newID) = (%q, %v), want Re-adopted", said, err)
	}

	// 4. A PR URL must not resolve to an active issue-only record (PR == 0, empty PRURL),
	//    while non-URL OWNER/REPO#N still cancels it.
	issueRec := store.Record{
		ID:      "acme-svc-7",
		Source:  "github:svc",
		Account: "personal",
		State:   store.Found,
		Ticket:  tickets.Ticket{Source: "github", Key: "acme/svc#7", Repo: "svc"},
	}
	if err := e.table.Put(issueRec); err != nil {
		t.Fatal(err)
	}
	if _, err := e.o.Cancel(ctx, "https://github.com/acme/svc/pull/7"); err == nil {
		t.Fatal("Cancel(PR URL) matched issue-only record; want error")
	}
	stillOpen, _, err := e.table.Get("acme-svc-7")
	if err != nil || stillOpen.State != store.Found {
		t.Fatalf("issue-only record after PR URL Cancel = (%+v, %v), want Found", stillOpen, err)
	}
	if rec, ok, err := e.o.findRecord("acme/svc#7"); err != nil || !ok || rec.ID != "acme-svc-7" {
		t.Fatalf("findRecord(non-URL acme/svc#7) = (%+v, %v, %v), want acme-svc-7", rec, ok, err)
	}
}
