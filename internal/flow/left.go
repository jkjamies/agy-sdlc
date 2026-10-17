package flow

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/jkjamies/agy-sdlc/internal/coderabbit"
	"github.com/jkjamies/agy-sdlc/internal/secretscan"
	"github.com/jkjamies/agy-sdlc/internal/task"
)

// Left is what a task's last run left for a person to read, from the
// worker's outputs: its outcome and why, the agent's summary, its last
// round's checks, with the end of a failing one's log, the review's
// findings, and the patch. All of it is the worker's, written by the agent
// or by code it wrote, so it is text to show as such, cut to a size, and a
// part that looks like it holds a credential is withheld whole.
type Left struct {
	TaskID   string
	Outcome  string
	Reason   string
	Summary  string
	Checks   []LeftCheck
	Failed   string // the first check that failed in the last round, if one did
	Tail     string // the end of its log, from a line's start
	TailAt   string // where its log is
	Findings []LeftFinding
	Patch    string
	PatchCut bool   // the patch runs past what is shown, which ends at a line's end
	PatchAt  string // where the patch is, whole, for the owner to read or apply
	// Missing says what the outputs don't hold that the result names, such
	// as a log a worker of its own user didn't hand over.
	Missing []string
}

// LeftCheck is one check of the last round.
type LeftCheck struct {
	Name    string
	OK      bool
	Seconds float64
}

// LeftFinding is one of the last review's findings.
type LeftFinding struct {
	Severity, File, Title string
	Line                  int
}

// What Left shows of each part, at most.
const (
	maxLeftPatch    = 256 << 10
	maxLeftTail     = 16 << 10
	maxLeftFindings = 100
	maxLeftText     = 2000 // characters of a reason, a summary or a finding's title
)

// leftWithheld stands in for text that looks like it holds a credential.
const leftWithheld = "(withheld: it looked like it held a credential)"

// Left reads what task id's last run left in the worker's outputs. Only a
// regular file inside the task's own output directory is read, never a
// link, so nothing written there can point the page elsewhere.
func (d Dirs) Left(id string) (Left, error) {
	if !task.ValidID(id) {
		return Left{}, fmt.Errorf("%q can't name a task", id)
	}
	out := d.out(id)
	root, err := os.OpenRoot(out)
	if err != nil {
		return Left{}, fmt.Errorf("%s left nothing to read: %w", id, err)
	}
	defer root.Close()
	b, _, err := readRegular(root, "result.json", 1<<20, false)
	if err != nil {
		return Left{}, fmt.Errorf("%s's result: %w", id, err)
	}
	res, err := parseResult(b, task.Task{ID: id})
	if err != nil {
		return Left{}, err
	}
	l := Left{TaskID: id, Outcome: leftText(string(res.Outcome), 40), Reason: leftText(res.Reason, maxLeftText),
		Summary: leftText(res.AgentSummary, maxLeftText)}
	if n := len(res.Rounds); n > 0 {
		last := res.Rounds[n-1]
		for _, c := range last.Checks {
			name := leftText(c.Name, 100)
			l.Checks = append(l.Checks, LeftCheck{Name: name, OK: c.OK, Seconds: c.Seconds})
			if c.OK || l.Failed != "" {
				continue
			}
			l.Failed = name
			tail, cut, err := readRegular(root, logName(c.Log), maxLeftTail, true)
			if err != nil {
				l.Missing = append(l.Missing, "the log of "+name)
				continue
			}
			if cut {
				tail = fromLineStart(tail)
			}
			l.Tail, l.TailAt = leftText(string(tail), maxLeftTail), filepath.Join(out, filepath.FromSlash(logName(c.Log)))
		}
		if r := last.Review; r != nil && r.Log != "" {
			if raw, _, err := readRegular(root, logName(r.Log), 8<<20, false); err == nil {
				for _, f := range coderabbit.Parse(raw).Findings {
					if len(l.Findings) == maxLeftFindings {
						break
					}
					l.Findings = append(l.Findings, LeftFinding{Severity: leftText(strings.ToLower(strings.TrimSpace(f.Severity)), 20),
						File: leftText(f.FileName, maxLeftText), Line: f.StartLine, Title: leftText(findingTitle(f), maxLeftText)})
				}
			} else {
				l.Missing = append(l.Missing, "the review's log")
			}
		}
	}
	if res.Patch != "" {
		name := path.Base(res.Patch)
		patch, cut, err := readRegular(root, name, maxLeftPatch, false)
		if err != nil {
			l.Missing = append(l.Missing, "the patch")
			return l, nil
		}
		if cut {
			patch = toLineEnd(patch)
		}
		l.Patch, l.PatchAt = leftText(string(patch), maxLeftPatch), filepath.Join(out, name)
		l.PatchCut = cut && l.Patch != leftWithheld
	}
	return l, nil
}

// logName is the file a result names in the outputs' logs, by its base name
// alone, so a result can't name one elsewhere.
func logName(name string) string { return "logs/" + path.Base(name) }

// findingTitle is a finding's title, or with none, the first line of what
// it says.
func findingTitle(f coderabbit.Finding) string {
	if f.Title != "" {
		return f.Title
	}
	body := f.Comment
	if body == "" {
		body = f.CodegenInstructions
	}
	title, _, _ := strings.Cut(strings.TrimSpace(body), "\n")
	return title
}

// readRegular reads name under root, a regular file and not a link, up to
// limit bytes: its start, or with tail its end. cut says it held more.
func readRegular(root *os.Root, name string, limit int64, tail bool) ([]byte, bool, error) {
	info, err := root.Lstat(name)
	if err != nil {
		return nil, false, err
	}
	if !info.Mode().IsRegular() {
		return nil, false, fmt.Errorf("%s is not a regular file", name)
	}
	f, err := root.Open(name)
	if err != nil {
		return nil, false, err
	}
	defer f.Close()
	if got, err := f.Stat(); err != nil || !os.SameFile(info, got) {
		return nil, false, errors.New(name + " changed while it was read")
	}
	cut := info.Size() > limit
	if cut && tail {
		if _, err := f.Seek(info.Size()-limit, io.SeekStart); err != nil {
			return nil, false, err
		}
	}
	b, err := io.ReadAll(io.LimitReader(f, limit))
	return b, cut, err
}

// fromLineStart is b from its first whole line, where it has a line end:
// the end of a log, cut, starts with part of a line.
func fromLineStart(b []byte) []byte {
	if i := bytes.IndexByte(b, '\n'); i >= 0 {
		return b[i+1:]
	}
	return b
}

// toLineEnd is b through its last whole line, where it has a line end: the
// start of a patch, cut, ends with part of one.
func toLineEnd(b []byte) []byte {
	if i := bytes.LastIndexByte(b, '\n'); i >= 0 {
		return b[:i+1]
	}
	return b
}

// leftText is one piece of the worker's text, cut to n characters, and
// withheld whole where it looks like it holds a credential. A log is
// withheld whole too, not line by line: a private key spans lines, and its
// lines alone don't look like one.
func leftText(s string, n int) string {
	if len(secretscan.Found(s)) > 0 {
		return leftWithheld
	}
	return cutRunes(strings.ToValidUTF8(s, "�"), n)
}

// cutRunes is s cut to n characters.
func cutRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}
