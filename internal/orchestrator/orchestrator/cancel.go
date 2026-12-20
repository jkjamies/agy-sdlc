package orchestrator

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/tickets"
	"github.com/jkjamies/agy-sdlc/internal/platform/app"
	"github.com/jkjamies/agy-sdlc/internal/platform/ghname"
	"github.com/jkjamies/agy-sdlc/internal/platform/gitx"
	"github.com/jkjamies/agy-sdlc/internal/platform/queue"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/publisher/resolve"
)

// Pause stops the task a record has queued or running, or an in-flight or
// pending model step in Found or Triaged, at the owner's word on the page or
// at the command line. Either way it leaves the record waiting for the owner,
// keeping the trigger label, plan, and checkpoint intact, not counted as a
// failure and resumable via continue or retry. It says which.
func (o *Orchestrator) Pause(id string) (string, error) {
	rec, ok, err := o.Table.Get(id)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", fmt.Errorf("no record %s", id)
	}
	if rec.State == store.Found || rec.State == store.Triaged {
		return o.pauseModelStage(rec, id)
	}
	if rec.State == store.Queued && !rec.RetryAfter.IsZero() {
		if msg, handled, err := o.pauseRetryCooldown(rec, id); handled || err != nil {
			return msg, err
		}
	}
	return o.pauseActiveTask(rec, id)
}

func (o *Orchestrator) pauseModelStage(rec store.Record, id string) (string, error) {
	active := o.Pool != nil && o.Pool.Cancel(rec.ID)
	rec.Failures = 0
	rec.RetryAfter = time.Time{}
	rec.Move(store.Waiting, "paused by the owner", o.Now())
	if err := o.Table.Put(rec); err != nil {
		return "", err
	}
	if active {
		return id + " was paused and waits for you until you retry.", nil
	}
	return id + " was paused and moved to waiting; it waits for you until you retry.", nil
}

func (o *Orchestrator) pauseRetryCooldown(rec store.Record, id string) (string, bool, error) {
	active := false
	if o.Queue != nil && rec.Task.ID != "" {
		pending, err := o.Queue.Pending(rec.Task.ID)
		if err != nil {
			return "", false, err
		}
		active = pending
		if !active {
			finished, err := o.Queue.Finished(rec.Task.ID)
			if err != nil {
				return "", false, err
			}
			active = finished
		}
	}
	if active {
		return "", false, nil
	}
	rec.RetryAfter = time.Time{}
	rec.Resume, rec.KeepPlan, rec.UnverifiedCheckpoint = false, false, false
	rec.Task.Resume = false
	rec.Move(store.Waiting, "the owner paused it before its next retry", o.Now())
	if err := o.Table.Put(rec); err != nil {
		return "", false, err
	}
	return id + "'s scheduled retry was paused; it waits for you until you retry.", true, nil
}

func (o *Orchestrator) pauseActiveTask(rec store.Record, id string) (string, error) {
	if waiting([]store.Record{rec}, rec.Task.ID) == nil {
		return "", fmt.Errorf("%s has no task queued or running: it is %s", id, rec.State)
	}
	c, err := o.Queue.Cancel(rec.Task.ID)
	if err != nil {
		return "", err
	}
	switch c {
	case queue.Dropped:
		rec.RetryAfter = time.Time{}
		rec.Remark("the owner paused its task before it ran", o.Now())
		return id + "'s task was paused before it ran; it waits for you from the next pass.", o.Table.Put(rec)
	case queue.Stopping:
		rec.RetryAfter = time.Time{}
		rec.Remark("the owner paused its run, which stops within seconds", o.Now())
		return id + "'s run is pausing; it waits for you once it stops.", o.Table.Put(rec)
	}
	return "", fmt.Errorf("%s's task is neither queued nor running: its result is in, for the next pass", id)
}

var prRefRepo = regexp.MustCompile(`^[A-Za-z0-9._-]{1,100}$`)

func validOwnerRepo(owner, repo string) bool {
	return ghname.IsLogin(owner) && prRefRepo.MatchString(repo) && strings.Trim(repo, ".") != ""
}

func parsePRRef(s string) (origin, owner, repo string, number int, ok bool) {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "https://") || strings.HasPrefix(s, "http://") {
		orig, err := gitx.HTTPSOrigin(s)
		if err != nil {
			return "", "", "", 0, false
		}
		u, err := url.Parse(s)
		if err != nil || u.RawQuery != "" || u.Fragment != "" {
			return "", "", "", 0, false
		}
		parts := strings.Split(strings.Trim(u.Path, "/"), "/")
		if len(parts) != 4 || parts[2] != "pull" {
			return "", "", "", 0, false
		}
		n, err := strconv.Atoi(parts[3])
		if err != nil || n < 1 || !validOwnerRepo(parts[0], parts[1]) {
			return "", "", "", 0, false
		}
		return orig, parts[0], parts[1], n, true
	}
	full, numStr, hasHash := strings.Cut(s, "#")
	owner, repo, hasSlash := strings.Cut(full, "/")
	if !hasHash || !hasSlash || strings.Contains(repo, "/") {
		return "", "", "", 0, false
	}
	n, err := strconv.Atoi(numStr)
	if err != nil || n < 1 || !validOwnerRepo(owner, repo) {
		return "", "", "", 0, false
	}
	return "", owner, repo, n, true
}

func cloneURLWebOrigin(raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", false
	}
	if orig, err := gitx.HTTPSOrigin(raw); err == nil {
		return orig, true
	}
	if rest, ok := strings.CutPrefix(raw, "git@"); ok {
		host, _, ok := strings.Cut(rest, ":")
		if !ok || host == "" {
			return "", false
		}
		orig, err := gitx.HTTPSOrigin("https://" + host)
		return orig, err == nil
	}
	if u, err := url.Parse(raw); err == nil && strings.EqualFold(u.Scheme, "ssh") && u.Hostname() != "" {
		orig, err := gitx.HTTPSOrigin("https://" + u.Hostname())
		return orig, err == nil
	}
	return "", false
}

func (o *Orchestrator) accountOrigin(account string) (string, bool) {
	if o.AccountWeb == nil || strings.TrimSpace(account) == "" {
		return "", false
	}
	web, err := o.AccountWeb(account)
	if err != nil {
		return "", false
	}
	web = strings.TrimSpace(web)
	if web == "" {
		return "https://github.com", true
	}
	orig, err := gitx.HTTPSOrigin(web)
	if err != nil {
		return "", false
	}
	return orig, true
}

func (o *Orchestrator) accountWebOrigin(cfg repoconfig.Config) (string, bool) {
	if o.AccountWeb != nil {
		return o.accountOrigin(cfg.Account)
	}
	if cfg.CloneURL == "" {
		return "https://github.com", true
	}
	return cloneURLWebOrigin(cfg.CloneURL)
}

func (o *Orchestrator) recordOrigin(r store.Record) (string, bool) {
	var urlOrigin string
	if strings.TrimSpace(r.PRURL) != "" {
		orig, err := gitx.HTTPSOrigin(r.PRURL)
		if err != nil {
			return "", false
		}
		urlOrigin = orig
	}
	if strings.TrimSpace(r.Account) != "" && o.AccountWeb != nil {
		acctOrigin, ok := o.accountOrigin(r.Account)
		if urlOrigin != "" {
			if ok && acctOrigin != urlOrigin {
				return "", false
			}
			return urlOrigin, true
		}
		return acctOrigin, ok
	}
	if urlOrigin != "" {
		return urlOrigin, true
	}
	return "", false
}

func (o *Orchestrator) recordMatchesOrigin(r store.Record, wantOrigin string) bool {
	if wantOrigin == "" {
		return true
	}
	recOrigin, ok := o.recordOrigin(r)
	return ok && recOrigin == wantOrigin
}

func recordMatchesStoredPR(r store.Record, wantOrigin, owner, repo string, number int) (matched, hasStoredURL bool) {
	if strings.TrimSpace(r.PRURL) == "" {
		return false, false
	}
	ro, rowner, rrepo, rnum, ok := parsePRRef(r.PRURL)
	if !ok || rnum != number {
		return false, true
	}
	if wantOrigin != "" && ro != wantOrigin {
		return false, true
	}
	if owner != "" && repo != "" && (!strings.EqualFold(rowner, owner) || !strings.EqualFold(rrepo, repo)) {
		return false, true
	}
	return true, true
}

func recordKeyConflictsRepo(r store.Record, owner, repo string) bool {
	if owner == "" || repo == "" {
		return false
	}
	if _, kowner, krepo, _, ok := parsePRRef(r.Ticket.Key); ok {
		return !strings.EqualFold(kowner, owner) || !strings.EqualFold(krepo, repo)
	}
	return false
}

func (o *Orchestrator) matchRepoConfig(cfg repoconfig.Config, wantOrigin, owner, repo string) (ghOwner, ghRepo, webOrigin string, ok bool) {
	web, hasWeb := o.accountWebOrigin(cfg)
	if wantOrigin != "" {
		if !hasWeb || web != wantOrigin {
			return "", "", "", false
		}
	}
	ghO, ghR, err := app.GitHubRepoFor(cfg.FullName, cfg.CloneURL, web)
	if err != nil || !strings.EqualFold(ghO, owner) || !strings.EqualFold(ghR, repo) {
		return "", "", "", false
	}
	return ghO, ghR, web, true
}

func (o *Orchestrator) matchRepo(wantOrigin, owner, repo string) (repoconfig.Config, string, string, string, error) {
	if o.RepoList != nil {
		list, err := o.RepoList()
		if err != nil {
			return repoconfig.Config{}, "", "", "", err
		}
		for _, cfg := range list {
			if ghOwner, ghRepo, web, ok := o.matchRepoConfig(cfg, wantOrigin, owner, repo); ok {
				return cfg, ghOwner, ghRepo, web, nil
			}
		}
	}
	if o.Repos != nil {
		for _, try := range []string{repoconfig.ConfigName(repo), repoconfig.ConfigName(owner + "-" + repo)} {
			cfg, err := o.Repos(try)
			if err != nil {
				continue
			}
			if ghOwner, ghRepo, web, ok := o.matchRepoConfig(cfg, wantOrigin, owner, repo); ok {
				return cfg, ghOwner, ghRepo, web, nil
			}
		}
	}
	if wantOrigin != "" {
		return repoconfig.Config{}, "", "", "", fmt.Errorf("no repo for %s/%s/%s; install the App on it first", wantOrigin, owner, repo)
	}
	return repoconfig.Config{}, "", "", "", fmt.Errorf("no repo for %s/%s; install the App on it first", owner, repo)
}

type adoptTarget struct {
	cfg      repoconfig.Config
	owner    string
	repo     string
	web      string
	number   int
	id       string
	existing *store.Record
}

func (o *Orchestrator) resolveAdoptTarget(target string, recs []store.Record) (adoptTarget, error) {
	var (
		tgt          adoptTarget
		wantOrigin   string
		strictOrigin bool
	)
	if prOrigin, prOwner, prRepo, prNum, ok := parsePRRef(target); ok {
		cfg, owner, repo, web, err := o.matchRepo(prOrigin, prOwner, prRepo)
		if err != nil {
			return adoptTarget{}, err
		}
		tgt = adoptTarget{cfg: cfg, owner: owner, repo: repo, web: web, number: prNum}
		wantOrigin = cmp.Or(prOrigin, web)
		strictOrigin = prOrigin != ""
	} else if store.ValidID(target) {
		rec, found, err := o.Table.Get(target)
		if err != nil {
			return adoptTarget{}, err
		}
		if !found {
			return adoptTarget{}, fmt.Errorf("no record %s", target)
		}
		if rec.State != store.Dropped {
			if rec.PR > 0 && !rec.State.Final() {
				return adoptTarget{}, fmt.Errorf("%s already tracks pull request #%d (%s)", rec.ID, rec.PR, rec.State)
			}
			return adoptTarget{}, fmt.Errorf("%s is %s; only a dropped record can be re-adopted by ID", rec.ID, rec.State)
		}
		if rec.PR < 1 || rec.Ticket.Repo == "" {
			return adoptTarget{}, fmt.Errorf("%s has no pull request to adopt", rec.ID)
		}
		cfg := repoconfig.Config{Name: rec.Ticket.Repo}
		hasRepoCfg := false
		if o.Repos != nil {
			cfg, err = o.Repos(rec.Ticket.Repo)
			if err != nil {
				return adoptTarget{}, err
			}
			hasRepoCfg = true
		}
		cfgWeb, hasCfgWeb := o.accountWebOrigin(cfg)
		web := cfgWeb
		if recOrigin, ok := o.recordOrigin(rec); ok {
			if hasRepoCfg && hasCfgWeb && cfgWeb != recOrigin {
				return adoptTarget{}, fmt.Errorf("%s tracks pull request #%d on %s, not %s (%s)", rec.ID, rec.PR, recOrigin, rec.Ticket.Repo, cfgWeb)
			}
			web = recOrigin
		}
		owner, repo, _ := app.GitHubRepoFor(cfg.FullName, cfg.CloneURL, web)
		if hasRepoCfg {
			if matched, hasURL := recordMatchesStoredPR(rec, web, owner, repo, rec.PR); hasURL {
				if !matched {
					return adoptTarget{}, fmt.Errorf("%s tracks a different pull request than %s", rec.ID, rec.Ticket.Repo)
				}
			} else if recordKeyConflictsRepo(rec, owner, repo) {
				return adoptTarget{}, fmt.Errorf("%s tracks a different repository than %s", rec.ID, rec.Ticket.Repo)
			}
		}
		tgt = adoptTarget{cfg: cfg, owner: owner, repo: repo, web: web, number: rec.PR, existing: &rec}
		wantOrigin = web
	} else {
		return adoptTarget{}, fmt.Errorf("%q isn't a pull request: give OWNER/REPO#N or https://github.com/OWNER/REPO/pull/N", target)
	}
	for i := range recs {
		r := &recs[i]
		if r.Ticket.Repo != tgt.cfg.Name || r.PR != tgt.number {
			continue
		}
		if matched, hasURL := recordMatchesStoredPR(*r, wantOrigin, tgt.owner, tgt.repo, tgt.number); hasURL {
			if !matched {
				continue
			}
		} else if recordKeyConflictsRepo(*r, tgt.owner, tgt.repo) {
			continue
		}
		hasPinned := strings.TrimSpace(r.PRURL) != "" || strings.TrimSpace(r.Account) != ""
		if wantOrigin != "" && (strictOrigin || hasPinned) && !o.recordMatchesOrigin(*r, wantOrigin) {
			continue
		}
		if r.State != store.Dropped && !r.State.Final() {
			return adoptTarget{}, fmt.Errorf("pull request %s/%s#%d is already tracked by %s (%s)", tgt.owner, tgt.repo, tgt.number, r.ID, r.State)
		}
		if r.State == store.Dropped && tgt.existing == nil {
			tgt.existing = r
		}
	}
	if tgt.existing == nil {
		key := fmt.Sprintf("%s/%s#%d", tgt.owner, tgt.repo, tgt.number)
		id := RecordID(tickets.Ticket{Key: key})
		if slices.ContainsFunc(recs, func(r store.Record) bool { return r.ID == id }) {
			webOrigin := cmp.Or(tgt.web, "https://github.com")
			id = RecordID(tickets.Ticket{Key: webOrigin + "/" + key})
		}
		tgt.id = id
	}
	return tgt, nil
}

func buildAdoptedRecord(tgt adoptTarget, pr resolve.PR, now time.Time) store.Record {
	if tgt.existing != nil {
		rec := *tgt.existing
		rec.Account = cmp.Or(rec.Account, tgt.cfg.Account)
		rec.PRURL = cmp.Or(pr.URL, rec.PRURL)
		if rec.Ticket.Source == task.SourceGitHubPR {
			rec.Ticket.Title = cmp.Or(pr.Title, rec.Ticket.Title)
			rec.Ticket.Body = pr.Body
			rec.Ticket.Updated = now
		}
		rec.Notes, rec.NoteAttempts = nil, 0
		rec.HandOff, rec.PostAttempts = "", 0
		rec.Failures, rec.ReadFailingSince, rec.RetryAfter = 0, time.Time{}, time.Time{}
		rec.PRReview = nil
		rec.Move(store.Published, "re-adopted by the owner", now)
		return rec
	}
	key := fmt.Sprintf("%s/%s#%d", tgt.owner, tgt.repo, tgt.number)
	webOrigin := cmp.Or(tgt.web, "https://github.com")
	urlStr := cmp.Or(pr.URL, fmt.Sprintf("%s/%s/%s/pull/%d", webOrigin, tgt.owner, tgt.repo, tgt.number))
	tk := tickets.Ticket{
		Source:  task.SourceGitHubPR,
		Key:     key,
		Title:   cmp.Or(pr.Title, fmt.Sprintf("PR #%d", tgt.number)),
		Body:    pr.Body,
		Repo:    tgt.cfg.Name,
		Updated: now,
	}
	rec := store.Record{
		ID:      cmp.Or(tgt.id, RecordID(tk)),
		Source:  task.SourceGitHubPR + ":" + tgt.cfg.Name,
		Account: tgt.cfg.Account,
		PR:      tgt.number,
		PRURL:   urlStr,
		Linked:  true,
		Ticket:  tk,
		Created: now,
	}
	rec.Move(store.Published, "adopted by the owner", now)
	return rec
}

// Adopt hands an open pull request on GitHub to the orchestrator, or
// reconnects a dropped record, by OWNER/REPO#N, its pull request URL, or a
// dropped record's ID.
func (o *Orchestrator) Adopt(ctx context.Context, target string) (string, error) {
	target = strings.TrimSpace(target)
	if target == "" {
		return "", errors.New("give a pull request as OWNER/REPO#N or its GitHub URL, or a dropped record's ID")
	}
	recs, err := o.Table.List()
	if err != nil {
		return "", err
	}
	tgt, err := o.resolveAdoptTarget(target, recs)
	if err != nil {
		return "", err
	}
	agentOpened := tgt.existing != nil && tgt.existing.Ticket.Source != task.SourceGitHubPR
	account := tgt.cfg.Account
	if tgt.existing != nil && tgt.existing.Account != "" {
		account = tgt.existing.Account
	}
	pr, err := o.GitHub.Adopt(ctx, tgt.cfg.Name, account, tgt.number, agentOpened)
	if err != nil {
		return "", err
	}
	now := o.Now()
	rec := buildAdoptedRecord(tgt, pr, now)
	if obs, oerr := o.GitHub.ObservePR(ctx, tgt.cfg.Name, rec.Account, tgt.number); oerr == nil {
		applyObservedPRTelemetry(&rec, obs, now)
	}
	if err := o.Table.Put(rec); err != nil {
		return "", err
	}
	beforeTeams := rec
	_ = o.postTeams(ctx, &rec)
	if changed(beforeTeams, rec) {
		_ = o.Table.Put(rec)
	}
	label := cmp.Or(rec.Ticket.Key, rec.ID)
	if tgt.existing != nil {
		return fmt.Sprintf("Re-adopted %s (pull request #%d).", label, rec.PR), nil
	}
	return fmt.Sprintf("Adopted %s as %s.", label, rec.ID), nil
}

func (o *Orchestrator) findRecord(id string) (store.Record, bool, error) {
	id = strings.TrimSpace(id)
	if store.ValidID(id) {
		rec, ok, err := o.Table.Get(id)
		if err != nil || ok {
			return rec, ok, err
		}
	}
	recs, err := o.Table.List()
	if err != nil && len(recs) == 0 {
		return store.Record{}, false, err
	}
	origin, owner, repo, number, isRef := parsePRRef(id)
	var cfg repoconfig.Config
	if isRef {
		id = fmt.Sprintf("%s/%s#%d", owner, repo, number)
		cfg, _, _, _, _ = o.matchRepo(origin, owner, repo)
	}
	for _, r := range recs {
		if isRef && origin != "" {
			if !o.recordMatchesOrigin(r, origin) {
				continue
			}
			if matched, hasURL := recordMatchesStoredPR(r, origin, owner, repo, number); hasURL {
				if matched {
					return r, true, nil
				}
				continue
			}
			if r.PR != number {
				continue
			}
			if (cfg.Name != "" && r.Ticket.Repo == cfg.Name && !recordKeyConflictsRepo(r, owner, repo)) || strings.EqualFold(r.Ticket.Key, id) {
				return r, true, nil
			}
			continue
		}
		if strings.EqualFold(r.Ticket.Key, id) {
			return r, true, nil
		}
		if isRef && cfg.Name != "" && r.Ticket.Repo == cfg.Name && r.PR == number {
			if matched, hasURL := recordMatchesStoredPR(r, "", owner, repo, number); hasURL {
				if matched {
					return r, true, nil
				}
				continue
			}
			if !recordKeyConflictsRepo(r, owner, repo) {
				return r, true, nil
			}
		}
	}
	return store.Record{}, false, err
}

// Cancel aborts a pre-PR record: it removes its trigger or repo label at the
// ticket source (when ticket-backed), cancels any queued or running work,
// clears local outputs via ClearState once settled, and closes the record so
// it leaves active queues without re-entering on the next poll. Records that
// already have an open pull request (or whose publish run opened one) are
// refused and directed to Drop.
func (o *Orchestrator) Cancel(ctx context.Context, id string) (string, error) {
	rec, ok, err := o.findRecord(id)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", fmt.Errorf("no record %s", id)
	}
	if rec.State == store.Dropped {
		return "", fmt.Errorf("%s is already dropped", rec.ID)
	}
	if rec.State.Final() {
		return "", fmt.Errorf("%s is %s and already finished", rec.ID, rec.State)
	}
	if rec.PR > 0 {
		return "", fmt.Errorf("%s already opened pull request #%d; use drop to disconnect it", rec.ID, rec.PR)
	}
	if rec.Task.Kind == task.KindNew && !rec.NoPR && rec.Task.ID != "" {
		pr, prURL, err := o.publishedPR(ctx, rec)
		if err != nil {
			return "", err
		}
		if pr > 0 {
			rec.PR, rec.PRURL = pr, prURL
			refusal := fmt.Errorf("%s already opened pull request #%d; use drop to disconnect it", rec.ID, rec.PR)
			if putErr := o.Table.Put(rec); putErr != nil {
				return "", errors.Join(refusal, putErr)
			}
			return "", refusal
		}
	}
	return o.cancelPrePR(ctx, rec)
}

// Drop disconnects an open pull request record from the orchestrator: it
// cancels any queued or running fix round, posts a best-effort disconnect note
// on GitHub, and moves the record to dropped while keeping the pull request,
// branch, JSON record, and trigger label intact so Adopt can reconnect it.
// Pre-PR records (PR == 0) are refused and directed to Cancel.
func (o *Orchestrator) Drop(ctx context.Context, id string) (string, error) {
	rec, ok, err := o.findRecord(id)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", fmt.Errorf("no record %s", id)
	}
	if rec.State == store.Dropped {
		return "", fmt.Errorf("%s is already dropped", rec.ID)
	}
	if rec.State.Final() {
		return "", fmt.Errorf("%s is %s and already finished", rec.ID, rec.State)
	}
	if rec.PR == 0 && rec.Task.Kind == task.KindNew && !rec.NoPR && rec.Task.ID != "" {
		pr, prURL, err := o.publishedPR(ctx, rec)
		if err != nil {
			return "", err
		}
		if pr > 0 {
			rec.PR, rec.PRURL = pr, prURL
		}
	}
	if rec.PR == 0 {
		return "", fmt.Errorf("%s has no pull request yet; use cancel to abort the ticket and remove its trigger label", rec.ID)
	}
	return o.dropPR(ctx, rec)
}

type publishedPRFinder interface {
	PublishedPR(ctx context.Context, account string, t task.Task) (int, string, error)
}

func (o *Orchestrator) publishedPR(ctx context.Context, rec store.Record) (int, string, error) {
	if o.GitHub == nil {
		if rec.State == store.Verified {
			return 0, "", fmt.Errorf("check whether %s already opened a pull request: GitHub client is not configured", rec.ID)
		}
		return 0, "", nil
	}
	finder, ok := o.GitHub.(publishedPRFinder)
	if !ok {
		return 0, "", nil
	}
	t := rec.Task
	if t.Repo == "" {
		t.Repo = rec.Ticket.Repo
	}
	return finder.PublishedPR(ctx, rec.Account, t)
}

const (
	unlabelTrigger = "trigger"
	unlabelRepo    = "repo"
)

func (o *Orchestrator) dropPR(ctx context.Context, rec store.Record) (string, error) {
	if _, err := o.cancelQueueForDrop(rec, false); err != nil {
		return "", err
	}
	o.cancelModel(rec.ID)
	rec.Notes, rec.NoteAttempts = nil, 0
	rec.HandOff, rec.PostAttempts = "", 0
	rec.CancelPending = false
	rec.UnlabelPending = ""
	rec.RetryAfter = time.Time{}
	rec.PRReview = nil
	rec.Move(store.Dropped, "dropped by the owner", o.Now())
	if err := o.Table.Put(rec); err != nil {
		return "", err
	}
	if o.GitHub != nil && rec.Ticket.Repo != "" {
		_ = o.GitHub.Disconnect(ctx, rec.Ticket.Repo, rec.Account, rec.PR)
	}
	return fmt.Sprintf("Dropped %s (pull request #%d). It won't be touched again unless you re-adopt it.", rec.ID, rec.PR), nil
}

type dropUnlabelResult struct {
	label            string
	suppressRepickup bool
	sibling          bool
	repoRemoved      bool
}

func (o *Orchestrator) persistCancelFailure(rec store.Record, unlabelKind string, suppressRepickup bool, cause error) error {
	rec.Notes, rec.NoteAttempts = nil, 0
	rec.HandOff, rec.PostAttempts = "", 0
	rec.CancelPending = true
	rec.UnlabelPending = unlabelKind
	rec.RetryAfter = time.Time{}
	rec.ApprovedLocally = false
	rec.SuppressRepickup = suppressRepickup
	if putErr := o.Table.Put(rec); putErr != nil {
		return errors.Join(cause, putErr)
	}
	return cause
}

func formatCancelMessage(rec store.Record, unlabeled dropUnlabelResult) string {
	if !hasTicket(rec) {
		return fmt.Sprintf("Cancelled %s.", rec.ID)
	}
	if unlabeled.suppressRepickup {
		heldLabel := unlabeled.label
		if heldLabel == "" {
			heldLabel = "the trigger label"
		}
		repoLabel := "its repo label"
		if rec.Ticket.Repo != "" {
			repoLabel = "repo:" + rec.Ticket.Repo
		}
		prefix := fmt.Sprintf("Cancelled %s.", rec.ID)
		if unlabeled.repoRemoved && rec.Ticket.Repo != "" {
			prefix = fmt.Sprintf("Cancelled %s and removed repo:%s from %s.", rec.ID, rec.Ticket.Repo, rec.Ticket.Key)
		}
		return fmt.Sprintf("%s Left %s on %s for active sibling work; this repository stays suppressed until %s is re-added or a healthy scan no longer finds the ticket (after which it can qualify and reopen without a repo label).", prefix, heldLabel, rec.Ticket.Key, repoLabel)
	}
	if unlabeled.sibling {
		if unlabeled.repoRemoved {
			return fmt.Sprintf("Cancelled %s and removed repo:%s from %s.", rec.ID, rec.Ticket.Repo, rec.Ticket.Key)
		}
		if rec.Ticket.Repo != "" {
			return fmt.Sprintf("Cancelled %s (repo:%s was already absent from %s).", rec.ID, rec.Ticket.Repo, rec.Ticket.Key)
		}
		return fmt.Sprintf("Cancelled %s (repo label was already absent from %s).", rec.ID, rec.Ticket.Key)
	}
	if unlabeled.label != "" {
		return fmt.Sprintf("Cancelled %s and removed %s from %s.", rec.ID, unlabeled.label, rec.Ticket.Key)
	}
	return fmt.Sprintf("Cancelled %s and removed the trigger label from %s.", rec.ID, rec.Ticket.Key)
}

func (o *Orchestrator) cancelPrePR(ctx context.Context, rec store.Record) (string, error) {
	var (
		src          tickets.Source
		triggerLabel string
		unlabelKind  string
	)
	if hasTicket(rec) {
		var err error
		src, triggerLabel, unlabelKind, err = o.prepareDropUnlabel(ctx, rec)
		if err != nil {
			return "", err
		}
	}
	priorCancelPending, priorUnlabelPending := rec.CancelPending, rec.UnlabelPending
	if !rec.CancelPending || rec.UnlabelPending != unlabelKind {
		rec.CancelPending = true
		rec.UnlabelPending = unlabelKind
		if err := o.Table.Put(rec); err != nil {
			return "", err
		}
	}
	unlabeled, err := o.executeDropUnlabel(ctx, rec, src, triggerLabel, unlabelKind)
	if err != nil {
		if tickets.UnlabelRejectedBeforeChange(err) && (rec.CancelPending != priorCancelPending || rec.UnlabelPending != priorUnlabelPending) {
			rec.CancelPending = priorCancelPending
			rec.UnlabelPending = priorUnlabelPending
			if rbErr := o.Table.Put(rec); rbErr != nil {
				return "", errors.Join(err, rbErr)
			}
		}
		return "", err
	}
	cancelPending, err := o.cancelQueueForDrop(rec, true)
	if err != nil {
		o.cancelModel(rec.ID)
		return "", o.persistCancelFailure(rec, unlabelKind, unlabeled.suppressRepickup, err)
	}
	o.cancelModel(rec.ID)
	if !cancelPending && o.ClearState != nil {
		if err := o.ClearState(rec); err != nil {
			return "", o.persistCancelFailure(rec, unlabelKind, unlabeled.suppressRepickup, err)
		}
	}
	o.closePrePRCancel(&rec, cancelPending, unlabeled.suppressRepickup)
	if err := o.Table.Put(rec); err != nil {
		return "", err
	}
	return formatCancelMessage(rec, unlabeled), nil
}

func (o *Orchestrator) closePrePRCancel(rec *store.Record, cancelPending, suppressRepickup bool) {
	o.cancelModel(rec.ID)
	rec.Notes, rec.NoteAttempts = nil, 0
	rec.HandOff, rec.PostAttempts = "", 0
	rec.CancelPending = cancelPending
	rec.UnlabelPending = ""
	rec.RetryAfter = time.Time{}
	rec.Kind, rec.Risk, rec.Plan = "", "", ""
	rec.PlanBaseSHA, rec.PlanTargets, rec.VerificationPlan, rec.VerificationSkipReason = "", nil, nil, ""
	rec.PriorPlan, rec.PriorTicket, rec.PriorTargets, rec.PriorVerificationPlan = "", "", nil, nil
	rec.Questions = nil
	rec.ClearDiscussion()
	rec.AskedAt, rec.AskedLocalAt, rec.ApprovedLocally = time.Time{}, time.Time{}, false
	rec.Resume, rec.KeepPlan, rec.UnverifiedCheckpoint, rec.Task = false, false, false, task.Task{}
	rec.SuppressRepickup = suppressRepickup
	rec.Move(store.Closed, "cancelled by the owner", o.Now())
}

func (o *Orchestrator) cancelQueueForDrop(rec store.Record, checkFinished bool) (bool, error) {
	if o.Queue == nil || rec.Task.ID == "" {
		return false, nil
	}
	cancelTask := waiting([]store.Record{rec}, rec.Task.ID) != nil
	if !cancelTask {
		pending, err := o.Queue.Pending(rec.Task.ID)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return false, err
		}
		cancelTask = pending
	}
	if cancelTask {
		outcome, err := o.Queue.Cancel(rec.Task.ID)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return false, err
		}
		if outcome != queue.NotQueued {
			return true, nil
		}
	}
	if !checkFinished {
		return false, nil
	}
	finished, err := o.Queue.Finished(rec.Task.ID)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	return finished, nil
}

func (o *Orchestrator) prepareDropUnlabel(ctx context.Context, rec store.Record) (tickets.Source, string, string, error) {
	if o.Sources == nil {
		return nil, "", "", fmt.Errorf("cannot remove trigger label from %s: ticket sources are unavailable", rec.ID)
	}
	sources, srcErr := o.Sources(ctx)
	src, findErr := find(sources, rec.Source)
	if findErr != nil {
		if srcErr != nil {
			return nil, "", "", fmt.Errorf("remove trigger label from %s: %w", rec.ID, errors.Join(srcErr, findErr))
		}
		return nil, "", "", fmt.Errorf("remove trigger label from %s: %w", rec.ID, findErr)
	}
	label := o.sourceTriggerLabel(src)
	sibling, err := o.hasActiveSibling(rec)
	if err != nil {
		return nil, "", "", err
	}
	if sibling {
		return src, label, unlabelRepo, nil
	}
	return src, label, unlabelTrigger, nil
}

func (o *Orchestrator) executeDropUnlabel(ctx context.Context, rec store.Record, src tickets.Source, label, kind string) (dropUnlabelResult, error) {
	if kind == "" {
		return dropUnlabelResult{}, nil
	}
	if kind == unlabelRepo {
		removed, err := src.UnlabelRepo(ctx, rec.Ticket.Key, rec.Ticket.Repo)
		if err != nil {
			return dropUnlabelResult{}, fmt.Errorf("remove repo label for %s on %s: %w", rec.ID, rec.Ticket.Key, err)
		}
		t, ok, getErr := src.Get(ctx, rec.Ticket.Key)
		// If UnlabelRepo removed nothing (e.g. a retried Drop after an earlier
		// unlabel) yet we can still read the ticket and it no longer routes to
		// rec.Ticket.Repo, don't spuriously suppress repickup.
		suppress := getErr != nil || (!removed && !ok) || (ok && ticketRoutesToRepo(t, rec.Ticket.Repo))
		return dropUnlabelResult{label: label, suppressRepickup: suppress, sibling: true, repoRemoved: removed}, nil
	}
	if err := src.Unlabel(ctx, rec.Ticket.Key); err != nil {
		return dropUnlabelResult{}, fmt.Errorf("remove trigger label from %s: %w", rec.ID, err)
	}
	return dropUnlabelResult{label: label}, nil
}

func (o *Orchestrator) hasActiveSibling(rec store.Record) (bool, error) {
	recs, err := o.Table.List()
	if err != nil {
		return false, err
	}
	for _, other := range recs {
		if other.ID == rec.ID || !hasTicket(other) {
			continue
		}
		if other.Source != rec.Source || other.Ticket.Key != rec.Ticket.Key {
			continue
		}
		if !other.State.Final() && other.State != store.Dropped {
			return true, nil
		}
	}
	return false, nil
}

func ticketRoutesToRepo(t tickets.Ticket, repo string) bool {
	repo = strings.TrimSpace(repo)
	if repo == "" {
		return t.Repo == "" && len(t.Repos) == 0 && !tickets.HasRepoLabel(t.Labels)
	}
	if slices.ContainsFunc(t.Components, func(c string) bool { return strings.EqualFold(strings.TrimSpace(c), repo) }) {
		return true
	}
	if len(t.Repos) > 0 {
		return slices.ContainsFunc(t.Repos, func(r string) bool { return strings.EqualFold(r, repo) })
	}
	if t.Repo != "" {
		return strings.EqualFold(t.Repo, repo)
	}
	return !tickets.HasRepoLabel(t.Labels)
}
