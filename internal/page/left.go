package page

import (
	"net/http"
	"strings"
	"time"
)

// RunLeft is what a task's last run left for the owner to read, from the
// worker's outputs: its outcome and why, the agent's summary, its last
// round's checks, with the end of a failing one's log, the review's
// findings, and the patch. All of it is the worker's word, shown as text.
type RunLeft struct {
	TaskID   string
	Outcome  string
	Reason   string
	Summary  string
	Checks   []LeftCheck
	Failed   string // the first check that failed in the last round, if one did
	Tail     string // the end of its log
	TailAt   string // where its log is
	Findings []LeftFinding
	Patch    string
	PatchCut bool   // the patch ran past what is shown
	PatchAt  string // where the patch is, whole
	// Missing says what the outputs don't hold that the result names.
	Missing []string
}

// LeftCheck is one check of the run's last round.
type LeftCheck struct {
	Name string
	OK   bool
	Took time.Duration
}

// LeftFinding is one of the last review's findings.
type LeftFinding struct {
	Severity, File, Title string
	Line                  int
}

// left shows what a record's last counted run left, read as the page is
// asked for it.
func (p *Page) left(w http.ResponseWriter, r *http.Request, id string) {
	row, ok := p.row(w, r, id)
	if !ok {
		return
	}
	data := map[string]any{"Key": p.Key, "Now": p.now(), "Row": row, "Setup": p.Setup != nil}
	switch n := len(row.Runs); {
	case row.Pruned:
		data["Problem"] = "Its files were cleared some days after it finished, as every finished record's are. The record stays, with its history and its runs' figures."
	case n == 0:
		data["Problem"] = "It has no finished run to show yet."
	default:
		run := row.Runs[n-1]
		data["Run"] = run
		if l, err := p.Left(run.TaskID); err != nil {
			data["Problem"] = "What its last run left can't be read: " + err.Error()
		} else {
			data["Left"] = &l
		}
	}
	p.render(w, http.StatusOK, "left", data)
}

// diffLine is one line of a patch, and what kind of line it is: a file's
// header, a hunk's, one added or removed, or context, for "".
type diffLine struct{ Kind, Text string }

// diff splits a patch into its lines, each with its kind. A file's header
// runs from its diff --git line to its first hunk, so a removed line that
// starts "--" is still a removed line.
func diff(patch string) []diffLine {
	var lines []diffLine
	header := false
	for l := range strings.SplitAfterSeq(patch, "\n") {
		if l == "" {
			continue
		}
		kind := ""
		switch {
		case strings.HasPrefix(l, "diff --git "):
			header, kind = true, "file"
		case strings.HasPrefix(l, "@@"):
			header, kind = false, "hunk"
		case header:
			kind = "file"
		case strings.HasPrefix(l, "+"):
			kind = "add"
		case strings.HasPrefix(l, "-"):
			kind = "del"
		}
		lines = append(lines, diffLine{Kind: kind, Text: plain(l)})
	}
	return lines
}
