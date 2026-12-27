package flow

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/jkjamies/agy-sdlc/internal/platform/coderabbit"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/publisher/publish"
)

// maxUnreviewed bounds the worker's reason a record keeps for a change that
// went up unreviewed.
const maxUnreviewed = 500

// oneLine is s on one line, cut to n characters: the worker's text, which
// the record keeps and the orchestrator reads back.
func oneLine(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		s = string(r[:n])
	}
	return s
}

func set(xs []string) map[string]bool {
	m := map[string]bool{}
	for _, x := range xs {
		m[x] = true
	}
	return m
}

func scrubPaths(paths []string) string {
	out := make([]string, len(paths))
	for i, p := range paths {
		out[i] = publish.Scrub(p)
	}
	return strings.Join(out, ", ")
}

// Result reads the result of the task with id from the worker's outputs,
// for what its run used. Like everything there, it is the worker's claim.
func (d Dirs) Result(id string) (task.Result, error) {
	return readResult(d.out(id), task.Task{ID: id})
}

// readResult reads a task's result.json and checks that it belongs to the
// task.
func readResult(out string, t task.Task) (task.Result, error) {
	b, err := os.ReadFile(filepath.Join(out, layout.ResultFile))
	if err != nil {
		return task.Result{}, err
	}
	return parseResult(b, t)
}

// parseResult reads result.json's contents, b, and checks that they belong
// to the task.
func parseResult(b []byte, t task.Task) (task.Result, error) {
	var res task.Result
	if err := json.Unmarshal(b, &res); err != nil {
		return res, fmt.Errorf("parse result.json: %w", err)
	}
	if res.TaskID != t.ID {
		return res, fmt.Errorf("result.json is for task %s, not %s", res.TaskID, t.ID)
	}
	return res, nil
}

// reviewFindings reads the findings of the latest review that ran on the
// change. A final settlement turn that left the working tree unchanged has no
// review of its own, so the last round with a review log holds them.
func reviewFindings(out string, res task.Result) ([]coderabbit.Finding, error) {
	for i := len(res.Rounds) - 1; i >= 0; i-- {
		if res.Rounds[i].Review == nil || res.Rounds[i].Review.Log == "" {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(out, layout.LogsDir, filepath.Base(res.Rounds[i].Review.Log)))
		if err != nil {
			return nil, err
		}
		return coderabbit.Parse(raw).Findings, nil
	}
	return nil, nil
}

// readPublished reads the record at path. One that doesn't parse says
// nothing: what json fills in before the error was never checked.
func readPublished(path string) (Published, error) {
	var p Published
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return p, nil
	}
	if err != nil {
		return p, err
	}
	if err := json.Unmarshal(b, &p); err != nil {
		return Published{}, fmt.Errorf("parse %s: %w", path, err)
	}
	return p, nil
}

// done reports whether every step of publishing t has happened: a handoff
// without a push, or a push followed by an open, labeled pull request (and
// handed off to the owner when unreviewed or held), or every thread of a fix
// round answered, with or without a push.
func (p Published) done(t task.Task) bool {
	switch {
	case t.Kind == task.KindResolve && p.Answered:
		return true
	case p.Commit == "":
		return p.HandedOff
	case t.NoPR:
		return true
	case t.Kind == task.KindNew && (p.Unreviewed != "" || p.Bypassed != "" || p.Protected != "" || p.UIUnverified != ""):
		return p.PR != 0 && p.Labeled && p.HandedOff
	case t.Kind == task.KindNew:
		return p.PR != 0 && p.Labeled
	default:
		return p.Answered
	}
}

// saveProblems records p, and turns its problems into the error.
func saveProblems(path string, p Published) error {
	err := writeJSON(path, p)
	if len(p.Problems) > 0 {
		return errors.Join(fmt.Errorf("these steps failed and run again on the next publish: %s", strings.Join(p.Problems, "; ")), err)
	}
	return err
}

// writeJSON writes v through a new temporary file and a rename. The
// temporary file is created fresh, never opened by a known name, so a file
// or link planted where it would go can't redirect the write.
func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), layout.TempFilePattern)
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, werr := f.Write(append(b, '\n'))
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Rename(tmp, path)
	}
	if werr != nil {
		_ = os.Remove(tmp)
	}
	return werr
}

var (
	fullSHA   = regexp.MustCompile(`^[0-9a-f]{40}$`)
	prURLPath = regexp.MustCompile(`^/([A-Za-z0-9_.-]+)/([A-Za-z0-9_.-]+)/pull/([0-9]+)$`)
)

func prURLMatches(raw, web, owner, repo string, number int) bool {
	base := strings.TrimRight(strings.TrimSpace(web), "/")
	if base == "" {
		base = "https://github.com"
	}
	bu, err := url.Parse(base)
	if err != nil || bu.User != nil || bu.Host == "" || (bu.Scheme != "https" && bu.Scheme != "http") {
		return false
	}
	pu, err := url.Parse(raw)
	if err != nil || pu.User != nil || pu.RawQuery != "" || pu.Fragment != "" || !strings.EqualFold(pu.Scheme, bu.Scheme) || !strings.EqualFold(pu.Host, bu.Host) {
		return false
	}
	m := prURLPath.FindStringSubmatch(pu.EscapedPath())
	return m != nil && strings.EqualFold(m[1], owner) && strings.EqualFold(m[2], repo) && m[3] == strconv.Itoa(number)
}

// check refuses a record that says anything this publisher couldn't have
// written for t: a commit that isn't a full SHA, a branch other than the
// task's, another pull request, a URL elsewhere, or a thread the task
// doesn't have.
func (p Published) check(t task.Task, owner, repo, web string) error {
	if p.Commit != "" && !fullSHA.MatchString(p.Commit) {
		return fmt.Errorf("the recorded commit %q is not a full SHA", p.Commit)
	}
	branch := publish.BranchFor(t.Ticket.Key)
	if t.Kind == task.KindResolve {
		branch = t.PR.HeadRef
	} else if t.NoPR && t.ScheduleBranch != "" {
		branch = t.ScheduleBranch
	}
	if p.Branch != "" && p.Branch != branch {
		return fmt.Errorf("the recorded branch %q is not %q", p.Branch, branch)
	}
	if p.PR < 0 || (t.Kind == task.KindResolve && p.PR != 0 && p.PR != t.PR.Number) {
		return fmt.Errorf("the recorded pull request #%d is not this task's", p.PR)
	}
	if p.URL != "" && !prURLMatches(p.URL, web, owner, repo, p.PR) {
		return fmt.Errorf("the recorded URL %q is not pull request #%d in %s/%s", p.URL, p.PR, owner, repo)
	}
	if len(p.Replied)+len(p.Resolved) > 0 {
		ids := map[string]bool{}
		if t.PR != nil {
			for _, th := range t.PR.Threads {
				ids[th.ID] = true
			}
		}
		for _, id := range append(append([]string{}, p.Replied...), p.Resolved...) {
			if !ids[id] {
				return fmt.Errorf("the record answered a thread %q the task doesn't have", id)
			}
		}
	}
	return nil
}

func saveResolvePublished(marker, prPath string, p *Published) error {
	writeErr := writeJSON(marker, *p)
	if writeErr == nil && prPath != "" && len(p.ReviewDispositions) > 0 {
		keys := make([]string, 0, len(p.ReviewDispositions))
		for _, d := range p.ReviewDispositions {
			if d.Key != "" {
				keys = append(keys, d.Key)
			}
		}
		if err := recordCountedDispositions(prPath, keys); err != nil {
			p.Problems = append(p.Problems, "record counted dispositions: "+err.Error())
			writeErr = writeJSON(marker, *p)
		}
	}
	if len(p.Problems) > 0 {
		return errors.Join(fmt.Errorf("these steps failed and run again on the next publish: %s", strings.Join(p.Problems, "; ")), writeErr)
	}
	return writeErr
}
