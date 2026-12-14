package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/page"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
)

// The CLI acts on records while the orchestrator runs through requests: a
// request is a file in the orchestrator's own state, which only its owner
// can write, that serve takes up between passes, through the same actions
// as the page's, and answers beside it. retry, approve and model pick
// otherwise change a record with the orchestrator stopped, and stopping it
// puts a running task back in the queue.

// requestsFolder is where requests go, under the orchestrator's own state.
const requestsFolder = "requests"

const (
	maxRequest = 4 << 10 // a request is a kind, an ID and a model
	// answerKept is how long an answer nobody took stays, as when the CLI
	// gave up waiting before the pass ended.
	answerKept = time.Hour
)

// requestPoll is how often serve looks for requests, and requestWait how
// long the CLI waits for an answer. requestActWait is how long serve waits
// for a pass running now to take a request's action up before it answers
// that it will once the pass ends: within requestWait, so the CLI hears
// that answer rather than give up first. Tests shorten them.
var (
	requestPoll    = time.Second
	requestWait    = 90 * time.Second
	requestActWait = 80 * time.Second
)

// request is one action asked of a running orchestrator.
type request struct {
	Kind  string `json:"kind"`
	ID    string `json:"id"`
	Model string `json:"model,omitempty"`
}

// answer is what came of a request.
type answer struct {
	Said  string `json:"said,omitempty"`
	Error string `json:"error,omitempty"`
}

// requestName is a request's file: when it was made, and a random part, so
// two made at once don't meet.
var requestName = regexp.MustCompile(`^[0-9]{20}-[0-9a-f]{16}\.json$`)

// requestKinds are the actions a request may ask: those that change a
// record, which the CLI otherwise makes with the orchestrator stopped.
var requestKinds = []string{page.ActionRetry, page.ActionReset, page.ActionContinue, page.ActionApprove, page.ActionModel, page.ActionPauseRecord, page.ActionCancel, page.ActionAdopt, page.ActionDrop, page.ActionScheduleRun, page.ActionRetryRepro, page.ActionSkipRepro}

// requestsDir is the folder requests go in, made private if it isn't there
// yet, and refused if it is anything but a folder only its owner can use.
func requestsDir(own string) (string, error) {
	dir := filepath.Join(own, requestsFolder)
	if err := os.MkdirAll(dir, layout.DirMode); err != nil {
		return "", err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return "", err
	}
	if !info.IsDir() || info.Mode().Perm()&layout.PrivatePermMask != 0 {
		return "", fmt.Errorf("%s must be a folder only you can use: chmod 700 it", dir)
	}
	return dir, nil
}

// ask hands r to the running orchestrator, and waits for what came of it.
func (e *env) ask(ctx context.Context, r request) (string, error) {
	dirs, err := e.dirs()
	if err != nil {
		return "", err
	}
	dir, err := requestsDir(dirs.Own)
	if err != nil {
		return "", err
	}
	var random [8]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", err
	}
	name := fmt.Sprintf("%020d-%s.json", time.Now().UnixNano(), hex.EncodeToString(random[:]))
	b, err := json.Marshal(r)
	if err != nil {
		return "", err
	}
	// Written whole, then renamed: serve never reads half of one.
	if err := writePrivate(filepath.Join(dir, name), string(b)); err != nil {
		return "", err
	}
	answerPath := filepath.Join(dir, strings.TrimSuffix(name, ".json")+".answer")
	wait := time.NewTimer(requestWait)
	defer wait.Stop()
	for {
		if b, err := os.ReadFile(answerPath); err == nil {
			_ = os.Remove(answerPath)
			var a answer
			if err := json.Unmarshal(b, &a); err != nil {
				return "", fmt.Errorf("the orchestrator's answer can't be read: %w", err)
			}
			if a.Error != "" {
				return "", errors.New(a.Error)
			}
			return a.Said, nil
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-wait.C:
			return "", fmt.Errorf("the orchestrator hasn't taken up the %s of %s within %s. It takes it up between passes; list shows what came of it",
				r.Kind, r.ID, requestWait)
		case <-time.After(requestPoll / 5):
		}
	}
}

// serveRequests takes up the requests in dir until ctx is done, looking
// every poll, oldest first, each through do, as the page's actions are, and
// answers each beside it.
func serveRequests(ctx context.Context, dir string, poll time.Duration, do func(context.Context, page.Action) (string, error)) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(poll):
		}
		takeRequests(ctx, dir, do)
	}
}

// takeRequests takes up the requests waiting in dir, and clears the answers
// nobody took.
func takeRequests(ctx context.Context, dir string, do func(context.Context, page.Action) (string, error)) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	names := make([]string, 0, len(entries))
	for _, en := range entries {
		names = append(names, en.Name())
	}
	slices.Sort(names)
	for _, name := range names {
		path := filepath.Join(dir, name)
		if strings.HasSuffix(name, ".answer") {
			if info, err := os.Lstat(path); err == nil && time.Since(info.ModTime()) > answerKept {
				_ = os.Remove(path)
			}
			continue
		}
		if !requestName.MatchString(name) {
			continue
		}
		r, err := readRequest(path)
		_ = os.Remove(path)
		var a answer
		if err != nil {
			a.Error = err.Error()
		} else {
			said, err := do(ctx, page.Action{Kind: r.Kind, ID: r.ID, Model: r.Model})
			a.Said = said
			if err != nil {
				a.Error = err.Error()
			}
		}
		b, _ := json.Marshal(a)
		_ = writePrivate(filepath.Join(dir, strings.TrimSuffix(name, ".json")+".answer"), string(b))
	}
}

// readRequest reads a request: a regular file, not a link, of a kind a
// request may ask.
func readRequest(path string) (request, error) {
	var r request
	info, err := os.Lstat(path)
	if err != nil {
		return r, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxRequest {
		return r, errors.New("the request isn't a small regular file")
	}
	f, err := os.Open(path)
	if err != nil {
		return r, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxRequest))
	if err != nil {
		return r, err
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return r, fmt.Errorf("the request can't be read: %w", err)
	}
	if !slices.Contains(requestKinds, r.Kind) {
		return r, fmt.Errorf("a request can't ask %q", r.Kind)
	}
	return r, nil
}
