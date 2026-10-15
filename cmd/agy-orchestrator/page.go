package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator"
	"github.com/jkjamies/agy-sdlc/internal/page"
	"github.com/jkjamies/agy-sdlc/internal/queue"
	"github.com/jkjamies/agy-sdlc/internal/store"
)

// defaultPage is where start serves the page.
const defaultPage = "127.0.0.1:8249"

// The page's files, in the orchestrator's state: its key, kept across
// restarts so a link stays good, and its link, written each time it starts.
const (
	pageKeyFile = "page.key"
	pageURLFile = "page.url"
)

// loopback refuses an address the page mustn't listen on: anything but a
// loopback IP and a port. A name, even localhost, could resolve elsewhere,
// and the page answers to the address it was given alone.
func loopback(addr string) error {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("--page %q must be a loopback address and a port, such as %s", addr, defaultPage)
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return fmt.Errorf("--page %q must listen on a loopback address, such as 127.0.0.1, so only this machine reaches it", addr)
	}
	if _, err := net.LookupPort("tcp", port); err != nil {
		return fmt.Errorf("--page %q: %w", addr, err)
	}
	return nil
}

// keyPattern is what a key the page made looks like: at least 32 bytes, in
// base64 that is safe in a path.
var keyPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{43,}$`)

// pageKey reads the page's key, or makes one: 32 random bytes, which no one
// can guess. A key other users could read is refused, as any secret is, and
// so is one the page couldn't have made.
func pageKey(path string) (string, error) {
	key, err := readSecret(path)
	if err == nil {
		if !keyPattern.MatchString(key) {
			return "", fmt.Errorf("the page's key in %s isn't one it makes; delete it, and a new one is made", path)
		}
		return key, nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	key = base64.RawURLEncoding.EncodeToString(b)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", err
	}
	_, werr := f.WriteString(key + "\n")
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	return key, werr
}

// writePrivate writes a file only its owner can read, through a temporary
// file and a rename, so no reader sees half of it.
func writePrivate(path, body string) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, werr := f.WriteString(body)
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Chmod(tmp, 0o600)
	}
	if werr == nil {
		werr = os.Rename(tmp, path)
	}
	if werr != nil {
		_ = os.Remove(tmp)
	}
	return werr
}

// passStatus is how the passes stand, for the page.
type passStatus struct {
	mu sync.Mutex
	p  page.Passes
}

func (s *passStatus) get() page.Passes {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.p
	p.Errors = append([]string(nil), s.p.Errors...)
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

// actionWait is how long an action waits for a pass running now to end
// before the page says it will apply when it does.
var actionWait = 5 * time.Second

// act applies the page's actions. Retry and approve change a record, so
// they go to the passes, between them; pause and resume are the queue's,
// and apply at once.
func act(o *orchestrator.Orchestrator, q queue.Dir, between chan<- func() bool) func(ctx context.Context, a page.Action) (string, error) {
	return func(ctx context.Context, a page.Action) (string, error) {
		switch a.Kind {
		case "pause":
			if err := q.Pause(); err != nil {
				return "", err
			}
			return "Paused. A pass running now finishes, and so does a task; no other pass runs, and no task starts, until you resume.", nil
		case "resume":
			if err := q.Resume(); err != nil {
				return "", err
			}
			select {
			case between <- func() bool { return true }:
			default: // a pass is due already
			}
			return "Resumed. A pass starts within a minute.", nil
		case "retry", "approve":
		default:
			return "", fmt.Errorf("there is no action %q", a.Kind)
		}
		type result struct {
			said string
			err  error
		}
		done := make(chan result, 1)
		f := func() bool {
			var r result
			if a.Kind == "retry" {
				r.err = o.Retry(a.ID)
				r.said = a.ID + " starts over on the next pass, within a minute."
			} else {
				var rec store.Record
				rec, r.err = o.Approve(a.ID)
				r.said = rec.ID + " is approved, with the plan in its request on the ticket. It starts on the next pass, within a minute, unless the ticket changes first."
			}
			if r.err != nil {
				logLine(os.Stderr, "the page's %s of %s: %v", a.Kind, a.ID, r.err)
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
		case <-time.After(actionWait):
			return fmt.Sprintf("A pass is running. The %s of %s applies as soon as it ends; this page shows it then.", a.Kind, a.ID), nil
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
}

// startPage serves the page on addr, a loopback address, until stop. Its
// link, with the key, is written to the state's page.url, which only this
// user can read, and removed at stop.
func (e *env) startPage(addr string, o *orchestrator.Orchestrator, q queue.Dir, status *passStatus, between chan<- func() bool, setup *page.Setup) (stop func(), err error) {
	if err := loopback(addr); err != nil {
		return nil, err
	}
	dirs, err := e.dirs()
	if err != nil {
		return nil, err
	}
	key, err := pageKey(filepath.Join(dirs.Own, pageKeyFile))
	if err != nil {
		return nil, fmt.Errorf("the page's key: %w", err)
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("--page: %w", err)
	}
	listening := ln.Addr().String()
	table := store.Dir{Root: filepath.Join(dirs.Own, "table")}
	p := &page.Page{
		Key: key, Addr: listening,
		Records: table.List,
		Queue:   q.Snapshot,
		Passes:  status.get,
		Act:     act(o, q, between),
		Setup:   setup,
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
