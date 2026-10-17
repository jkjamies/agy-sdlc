package main

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"github.com/jkjamies/agy-sdlc/internal/flow"
	"github.com/jkjamies/agy-sdlc/internal/page"
	"github.com/jkjamies/agy-sdlc/internal/store"
)

const showUsage = "usage: agy-orchestrator show ID"

// showCmd prints what a record's last run left, as its page shows it: how
// it ended and why, the agent's summary, its last round's checks, the end
// of a failing one's log, the review's findings, and the patch. It only
// reads, so it runs with the orchestrator running too.
func showCmd(args []string) (int, error) {
	pos, rest := leading(args)
	fs, e := newFlags("show")
	if err := fs.Parse(rest); err != nil {
		return 1, err
	}
	if pos = append(pos, fs.Args()...); len(pos) != 1 {
		return 1, errors.New(showUsage)
	}
	dirs, err := e.dirs()
	if err != nil {
		return 1, err
	}
	rec, ok, err := store.Dir{Root: filepath.Join(dirs.Own, "table")}.Get(pos[0])
	if err != nil {
		return 1, err
	}
	if !ok {
		return 1, fmt.Errorf("no record %s", pos[0])
	}
	if len(rec.Runs) == 0 {
		return 1, fmt.Errorf("%s has no finished run to show yet", rec.ID)
	}
	run := rec.Runs[len(rec.Runs)-1]
	l, err := dirs.Left(run.TaskID)
	if err != nil {
		return 1, fmt.Errorf("what %s's last run left can't be read: %w", rec.ID, err)
	}
	fmt.Print(describeLeft(rec.ID, run, l))
	return 0, nil
}

// describeLeft is what a run left, as show prints it: the summary first,
// and the patch last, as git show prints a commit.
func describeLeft(id string, run store.Run, l flow.Left) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s's last run, of %s, finished %s. All of it is the worker's word.\n\n", printable(id), printable(run.TaskID),
		run.FinishedAt.Local().Format("2006-01-02 15:04"))
	fmt.Fprintf(&b, "Outcome: %s\n", printable(l.Outcome))
	if l.Reason != "" {
		fmt.Fprintf(&b, "Why: %s\n", printableText(l.Reason))
	}
	if l.Summary != "" {
		fmt.Fprintf(&b, "The agent's summary: %s\n", printableText(l.Summary))
	}
	if len(l.Missing) > 0 {
		fmt.Fprintf(&b, "Not in its outputs: %s.\n", printable(strings.Join(l.Missing, "; ")))
	}
	if len(l.Checks) > 0 {
		b.WriteString("\nIts last round's checks:\n")
		for _, c := range l.Checks {
			result := "passed"
			if !c.OK {
				result = "FAILED"
			}
			fmt.Fprintf(&b, "  %-6s  %s, in %s\n", result, printable(c.Name), time.Duration(c.Seconds*float64(time.Second)).Round(time.Second))
		}
	}
	if l.Tail != "" {
		fmt.Fprintf(&b, "\nThe end of %s's log", printable(l.Failed))
		if l.TailAt != "" {
			fmt.Fprintf(&b, ", at %s", printable(l.TailAt))
		}
		fmt.Fprintf(&b, ":\n%s\n", strings.TrimRight(printableText(l.Tail), "\n"))
	}
	if len(l.Findings) > 0 {
		b.WriteString("\nThe review's findings:\n")
		for _, f := range l.Findings {
			where := printable(f.File)
			if f.Line > 0 {
				where += fmt.Sprintf(":%d", f.Line)
			}
			fmt.Fprintf(&b, "  %-8s  %s  %s\n", printable(f.Severity), where, printable(f.Title))
		}
	}
	if l.Patch != "" {
		b.WriteString("\nThe patch")
		if l.PatchAt != "" {
			fmt.Fprintf(&b, ", whole at %s", printable(l.PatchAt))
		}
		if l.PatchCut {
			b.WriteString("; only its start is here, as it runs longer")
		}
		fmt.Fprintf(&b, ":\n%s\n", strings.TrimRight(printableText(l.Patch), "\n"))
	}
	return b.String()
}

// printableText is printable for text of many lines, such as a log or a
// patch: it keeps line ends and tabs, and, as the page does, drops format
// characters, which could reorder what the terminal shows.
func printableText(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\t':
			return r
		case unicode.IsControl(r) || unicode.Is(unicode.Cf, r):
			return -1
		}
		return r
	}, s)
}

// pageLeft is what a run left, as the page shows it.
func pageLeft(l flow.Left) page.RunLeft {
	p := page.RunLeft{TaskID: l.TaskID, Outcome: l.Outcome, Reason: l.Reason, Summary: l.Summary, Failed: l.Failed, Tail: l.Tail, TailAt: l.TailAt,
		Patch: l.Patch, PatchCut: l.PatchCut, PatchAt: l.PatchAt, Missing: l.Missing}
	for _, c := range l.Checks {
		p.Checks = append(p.Checks, page.LeftCheck{Name: c.Name, OK: c.OK, Took: time.Duration(c.Seconds * float64(time.Second))})
	}
	for _, f := range l.Findings {
		p.Findings = append(p.Findings, page.LeftFinding{Severity: f.Severity, File: f.File, Title: f.Title, Line: f.Line})
	}
	return p
}
