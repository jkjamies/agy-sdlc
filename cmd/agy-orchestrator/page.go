package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/hydrator/hydrator"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/orchestrator"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/page"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/platform/app"
	"github.com/jkjamies/agy-sdlc/internal/platform/ctxbundle"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/queue"
)

// defaultPage is where start serves the page.
const defaultPage = "127.0.0.1:8249"

// pageURLFile, in the orchestrator's state, holds the page's link while
// serve offers it.
const pageURLFile = "page.url"

// loopback refuses an address the page mustn't listen on: anything but a
// loopback IP and a port. A name, even localhost, could resolve elsewhere,
// and the page answers to the address it was given alone. Port 80 is
// refused too: browsers leave it out of the address they send, which the
// page would then refuse.
func loopback(addr string) error {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("--page %q must be a loopback address and a port, such as %s", addr, defaultPage)
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return fmt.Errorf("--page %q must listen on a loopback address, such as 127.0.0.1, so only this machine reaches it", addr)
	}
	n, err := net.LookupPort("tcp", port)
	if err != nil {
		return fmt.Errorf("--page %q: %w", addr, err)
	}
	if n == 80 {
		return fmt.Errorf("--page %q: port 80 is one browsers leave out of the address they send, which the page checks; use another, such as %s", addr, defaultPage)
	}
	return nil
}

// newKey is a key for one run of the page: 32 random bytes, which no one can
// guess, in base64 that is safe in a path. It is never kept: another user
// can take the page's port while serve is down, and be sent the link by an
// open tab, so a key must die with the run that made it.
func newKey() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// writePrivate writes a file only its owner can read, through a temporary
// file and a rename, so no reader sees half of it.
func writePrivate(path, body string) error {
	f, err := os.CreateTemp(filepath.Dir(path), layout.TempFilePattern)
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, werr := f.WriteString(body)
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Chmod(tmp, layout.FileMode)
	}
	if werr == nil {
		werr = os.Rename(tmp, path)
	}
	if werr != nil {
		_ = os.Remove(tmp)
	}
	return werr
}

// passStatus is how the passes stand, for the page, with whether tasks
// wait that nothing takes, when untaken watches for that.
type passStatus struct {
	mu      sync.Mutex
	p       page.Passes
	untaken *untaken
}

func (s *passStatus) get() page.Passes {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.p
	p.Errors = append([]string(nil), s.p.Errors...)
	if s.untaken != nil {
		p.Untaken = s.untaken.text()
	}
	return p
}

// maxErrorLines and maxErrorLine bound what the page keeps of a pass's
// errors, which can quote whatever a server sent.
const (
	maxErrorLines = 50
	maxErrorLine  = 500
)

// pass runs tick as one pass, unless the queue is paused, and keeps how it
// went for the page.
func (s *passStatus) pass(q queue.Dir, tick func(context.Context) error) func(context.Context) error {
	return func(ctx context.Context) error {
		// A pause that can't be read is a pause too.
		if _, paused, err := q.Paused(); err != nil || paused {
			return err
		}
		started := time.Now()
		s.mu.Lock()
		s.p.Running, s.p.Last = true, started
		s.mu.Unlock()
		err := tick(ctx)
		var lines []string
		if err != nil {
			for _, l := range strings.Split(printableLines(err.Error()), "\n") {
				if len(lines) == maxErrorLines {
					break
				}
				if len(l) > maxErrorLine {
					l = strings.ToValidUTF8(l[:maxErrorLine], "") + "…"
				}
				lines = append(lines, l)
			}
		}
		s.mu.Lock()
		s.p.Running, s.p.Took, s.p.Errors = false, time.Since(started), lines
		s.mu.Unlock()
		return err
	}
}

// actionWait is how long the page's action waits for a pass running now to
// end before the page says it will apply when it does.
var actionWait = 5 * time.Second

// errStopping refuses an action once serve is stopping: nothing would
// apply it.
var errStopping = errors.New("the orchestrator is stopping, so nothing was done; try again once it is back")

// act applies the page's actions, and the CLI's requests. Retry and approve
// change a record, so they go to the passes, between them, waiting up to
// wait for a pass running now to end before saying they apply once it does;
// pause and resume are the queue's, and apply at once. Once stopping is
// closed, as serve stops, the passes take nothing more, and neither does
// act.
func act(o *orchestrator.Orchestrator, q queue.Dir, between chan<- func() bool, stopping <-chan struct{}, wait time.Duration) func(ctx context.Context, a page.Action) (string, error) {
	return actWithNotify(o, q, between, stopping, wait, nil)
}

func actWithNotify(o *orchestrator.Orchestrator, q queue.Dir, between chan<- func() bool, stopping <-chan struct{}, wait time.Duration, onDone func(recordID string)) func(ctx context.Context, a page.Action) (string, error) {
	return func(ctx context.Context, a page.Action) (string, error) {
		select {
		case <-stopping:
			return "", errStopping
		default:
		}
		// When the next pass is: once the pause is lifted, while there is one.
		next := "on the next pass, within a minute"
		if _, paused, _ := q.Paused(); paused {
			next = "once you resume: the work is paused"
		}
		switch a.Kind {
		case page.ActionPause:
			if err := q.Pause(); err != nil {
				return "", err
			}
			return "Paused. A pass running now finishes, and so does a task; no other pass runs, and no task starts, until you resume.", nil
		case page.ActionResume:
			if err := q.Resume(); err != nil {
				return "", err
			}
			// A full channel holds a retry or an approval, which asks for
			// a pass itself.
			select {
			case between <- func() bool { return true }:
			default:
			}
			return "Resumed. A pass starts within a minute.", nil
		case page.ActionRetry, page.ActionReset, page.ActionContinue, page.ActionApprove, page.ActionModel, page.ActionPauseRecord, page.ActionCancel, page.ActionAdopt, page.ActionDrop, page.ActionScheduleRun, page.ActionRetryRepro, page.ActionSkipRepro:
		default:
			return "", fmt.Errorf("there is no action %q", a.Kind)
		}
		type result struct {
			said string
			err  error
		}
		done := make(chan result, 1)
		// Whether the passes run the action or act gives it up as serve
		// stops is settled once: the pass loop can take an action after
		// stopping has closed, since its select picks among ready cases at
		// random, and the page must not say nothing was done of one that
		// ran.
		var claim atomic.Int32 // 0 waiting, 1 run by the passes, 2 given up
		f := func() bool {
			if !claim.CompareAndSwap(0, 1) {
				return false
			}
			var r result
			switch a.Kind {
			case page.ActionRetry:
				r.err = o.Retry(a.ID)
				r.said = a.ID + " retries " + next + "."
			case page.ActionReset:
				r.err = o.Reset(a.ID)
				r.said = a.ID + " starts over " + next + "."
			case page.ActionContinue:
				r.err = o.Continue(a.ID)
				r.said = a.ID + " continues from its saved patch " + next + "."
			case page.ActionRetryRepro:
				r.err = o.RetryRepro(a.ID)
				r.said = a.ID + " retries bug reproduction " + next + "."
			case page.ActionSkipRepro:
				r.err = o.SkipRepro(a.ID)
				r.said = a.ID + " skips bug reproduction and plans " + next + "."
			case page.ActionModel:
				var rec store.Record
				if rec, r.err = o.Pick(a.ID, a.Model); r.err == nil {
					r.said = picked(rec)
				}
			case page.ActionPauseRecord:
				r.said, r.err = o.Pause(a.ID)
			case page.ActionCancel:
				actCtx, cancel := context.WithTimeout(context.Background(), installedWait)
				r.said, r.err = o.Cancel(actCtx, a.ID)
				cancel()
			case page.ActionAdopt:
				actCtx, cancel := context.WithTimeout(context.Background(), installedWait)
				r.said, r.err = o.Adopt(actCtx, a.ID)
				cancel()
			case page.ActionDrop:
				actCtx, cancel := context.WithTimeout(context.Background(), installedWait)
				r.said, r.err = o.Drop(actCtx, a.ID)
				cancel()
			case page.ActionScheduleRun:
				actCtx, cancel := context.WithTimeout(context.Background(), installedWait)
				var rec store.Record
				rec, r.err = o.RunSchedule(actCtx, a.ID)
				cancel()
				if r.err == nil {
					r.said = fmt.Sprintf("Queued %s for schedule %s (%s).", rec.ID, a.ID, rec.Ticket.Repo)
				}
			default:
				r.said, r.err = approve(o, a)
				r.said += " It starts " + next + ", unless the ticket changes first."
			}
			if r.err != nil {
				logLine(os.Stderr, "the page's %s of %s: %v", a.Kind, a.ID, r.err)
			} else if onDone != nil {
				onDone(a.ID)
			}
			done <- r
			return r.err == nil
		}
		select {
		case between <- f:
		default:
			return "", errors.New("too many actions are waiting for the pass running now; try again once it ends")
		}
		select {
		case r := <-done:
			return r.said, r.err
		case <-stopping:
			// Give the action up, unless the passes have already taken it:
			// then its answer is the one to give.
			if claim.CompareAndSwap(0, 2) {
				return "", errStopping
			}
			r := <-done
			return r.said, r.err
		case <-time.After(wait):
			return fmt.Sprintf("A pass is running. The %s of %s applies as soon as it ends, and its record shows it then.", a.Kind, a.ID), nil
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
}

// approve approves the plan the page showed, and no other: a ticket edited
// since was planned again, with a request of its own, which the owner
// hasn't seen.
func approve(o *orchestrator.Orchestrator, a page.Action) (string, error) {
	rec, ok, err := o.Table.Get(a.ID)
	if err != nil {
		return "", err
	}
	if ok && a.Asked != "" && rec.ApprovalStamp() != a.Asked {
		return "", fmt.Errorf("%s has a new plan since this page showed it, so nothing was approved; look at it again", a.ID)
	}
	rec, err = o.Approve(a.ID)
	if err != nil {
		return "", err
	}
	return rec.ID + " is approved, with the plan in its request on the ticket.", nil
}

// startPage serves the page on addr, a loopback address, until stop, with a
// key of its own. Its link is written to the state's page.url, which only
// this user can read, and removed at stop.
func (e *env) startPage(addr string, o *orchestrator.Orchestrator, q queue.Dir, status *passStatus, between chan<- func() bool, stopping <-chan struct{}, setup *page.Setup) (stop func(), err error) {
	if err := loopback(addr); err != nil {
		return nil, err
	}
	dirs, err := e.dirs()
	if err != nil {
		return nil, err
	}
	key, err := newKey()
	if err != nil {
		return nil, fmt.Errorf("the page's key: %w", err)
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("--page: %w", err)
	}
	listening := ln.Addr().String()
	table := store.Dir{Root: filepath.Join(dirs.Own, layout.TableDir)}
	ctxStore := hydrator.Store{Root: filepath.Join(dirs.Own, "context")}
	p := &page.Page{
		Key: key, Addr: listening,
		Records:     table.List,
		Queue:       q.Snapshot,
		Passes:      status.get,
		CanContinue: o.CanContinue,
		Progress: func(taskID string) (page.RunProgress, bool, error) {
			pr, found, perr := dirs.Progress(taskID)
			if !found || perr != nil {
				return page.RunProgress{}, found, perr
			}
			return pageProgress(pr), true, nil
		},
		PlanProgress: func(recordID string) (page.PlanProgress, bool, error) {
			pp, found, perr := dirs.PlanProgress(recordID)
			if !found || perr != nil {
				return page.PlanProgress{}, found, perr
			}
			return pagePlanProgress(pp), true, nil
		},
		Hydration: func(recordID string) (page.HydrationInfo, error) {
			disabled := !hydrationEnabled(o)
			info := page.HydrationInfo{
				NativeDisabled: disabled,
				MCPDisabled:    disabled,
			}
			edits.Lock()
			cfg, cerr := loadConfig(e.orchPath)
			edits.Unlock()
			if cerr == nil {
				mcpCfg := cfg.hydratorConfig().MCP
				info.MCPTools = mcpCfg.Count()
			}
			b, ok, err := ctxStore.Load(recordID)
			if err != nil || !ok {
				return info, nil
			}
			info.HasBundle = true
			for _, it := range b.Items {
				if ctxbundle.IsDiscussionItem(it) || ctxbundle.IsTriageItem(it) {
					continue
				}
				if it.Kind == "mcp" || strings.HasPrefix(it.Source, "mcp:") {
					info.MCPItems++
				} else {
					info.NativeItems++
				}
			}
			for _, att := range b.Attachments {
				if att.Kind != "skipped" && att.SHA256 != "" && ctxbundle.ValidAttachmentName(att.Name) && !strings.HasPrefix(att.SourceID, "overflow:") {
					info.StagedFiles++
				}
			}
			for _, link := range b.UnresolvedLinks {
				if strings.TrimSpace(link.URL) == "" {
					continue
				}
				info.TotalLinks++
				if link.Hydrated {
					info.HydratedLinks++
				} else if strings.TrimSpace(link.Warning) != "" {
					info.LinkWarnings++
				}
			}
			for _, warn := range b.Warnings {
				low := strings.ToLower(strings.TrimSpace(warn))
				if strings.HasPrefix(low, "mcp ") || strings.Contains(low, "mcp hydration") || strings.HasPrefix(low, "agy denied ") {
					info.MCPWarnings++
				}
			}
			return info, nil
		},
		DiscussionText: func(recordID string, rounds []store.DiscussionRound) []string {
			out := make([]string, 0, len(rounds))
			for _, rd := range rounds {
				if rd.StagedFile != "" {
					if full, ok := ctxStore.ReadDiscussionRound(recordID, rd.StagedFile); ok && full != "" {
						out = append(out, full)
						continue
					}
				}
				if txt := store.FormatDiscussionRound(rd, ""); txt != "" {
					out = append(out, txt)
				}
			}
			return out
		},
		Left: func(id string) (page.RunLeft, error) {
			l, err := dirs.Left(id)
			return pageLeft(l), err
		},
		TaskPasses: func(id string) ([]page.PassLeft, error) {
			got, err := dirs.Passes(id)
			if err != nil {
				return nil, err
			}
			out := make([]page.PassLeft, 0, len(got))
			for _, pl := range got {
				out = append(out, pagePassLeft(pl))
			}
			return out, nil
		},
		VerifyDir: dirs.VerifyDir,
		ReproDir:  dirs.ReproDir,
		Setup:     setup,
		Identity:  e.pageIdentityMap,
	}
	p.Act = actWithNotify(o, q, between, stopping, actionWait, p.NotifyBoard)
	if setup != nil && setup.OnReady != nil {
		setup.OnReady(p.NotifySetup)
	}
	if o.Pool != nil {
		p.ModelWaiting = o.Pool.Waiting
		p.ModelInFlight = o.Pool.InFlight
	}
	srv := &http.Server{
		Handler:           p,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    64 << 10,
	}
	urlFile := filepath.Join(dirs.Own, pageURLFile)
	if err := writePrivate(urlFile, pageURL(listening, key)+"\n"); err != nil {
		ln.Close()
		return nil, fmt.Errorf("the page's link: %w", err)
	}
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logLine(os.Stderr, "the page: %v", err)
		}
	}()
	return func() {
		p.Close()
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if srv.Shutdown(ctx) != nil {
			_ = srv.Close()
		}
		_ = os.Remove(urlFile)
	}, nil
}

// pageURL is the page's link: its address, and the key that opens it.
func pageURL(addr, key string) string { return "http://" + addr + "/" + key + "/" }

func (e *env) pageIdentityMap() page.IdentityMap {
	m := page.IdentityMap{
		AccountOwners: map[string]string{},
		RepoAccounts:  map[string]string{},
		RepoFullNames: map[string]string{},
	}
	webs := map[string]string{}
	if reg, err := e.registry(); err == nil {
		for _, id := range reg.Order {
			if ac, rerr := reg.ResolveAccount(id); rerr == nil {
				m.AccountOwners[id] = ac.Owner
				webs[id] = ac.Web
			}
		}
	}
	edits.Lock()
	c, cerr := loadConfig(e.orchPath)
	edits.Unlock()
	if cerr == nil {
		for _, g := range c.GitHub {
			if g.Account != "" && !g.Ambiguous {
				m.RepoAccounts[g.Repo] = g.Account
			}
			full := g.FullName
			if full == "" && g.CloneURL != "" {
				if o, r, gerr := app.GitHubRepoFor("", g.CloneURL, webs[g.Account]); gerr == nil {
					full = o + "/" + r
				}
			}
			if full != "" {
				m.RepoFullNames[g.Repo] = full
			}
		}
	}
	return m
}

func hydrationEnabled(o *orchestrator.Orchestrator) bool {
	if o == nil {
		return false
	}
	if o.Hydrate != nil {
		return true
	}
	for _, v := range []any{o.Triager, o.Planner} {
		if h, ok := v.(orchestrator.CheckoutHydrator); ok && h.HandlesHydration() {
			return true
		}
	}
	return false
}
