package main

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/store"
	"github.com/jkjamies/agy-sdlc/internal/usage"
)

// usageCmd prints what the work used, as the page's Usage does: the last 7
// and 30 days, by model and by repo, and all time. It only reads, so it runs
// with the orchestrator running too.
func usageCmd(args []string) (int, error) {
	fs, e := newFlags("usage")
	if err := fs.Parse(args); err != nil {
		return 1, err
	}
	if fs.NArg() > 0 {
		return 1, errors.New("usage takes no arguments")
	}
	dirs, err := e.dirs()
	if err != nil {
		return 1, err
	}
	recs, err := store.Dir{Root: filepath.Join(dirs.Own, "table")}.List()
	if err != nil {
		return 1, err
	}
	fmt.Print(describeUsage(usage.Of(recs, time.Now())))
	return 0, nil
}

// describeUsage is a summary as usage prints it: a table for each window,
// and one for all time.
func describeUsage(s usage.Summary) string {
	var b strings.Builder
	table := func(title string, lines []usage.Line) {
		fmt.Fprintf(&b, "%s\n", title)
		w := tabwriter.NewWriter(&b, 0, 0, 2, ' ', tabwriter.AlignRight)
		fmt.Fprintln(w, "\truns\trounds\tinput\toutput\tthinking\tcache reads\treviews\tagent\tchecks\treviewing\t")
		for _, l := range lines {
			key := l.Key
			if key == "" {
				key = "every run"
			}
			fmt.Fprintf(w, "%s\t%d\t%d\t%s\t%s\t%s\t%s\t%d\t%s\t%s\t%s\t\n", printable(key), l.Runs, l.Rounds, count(l.Usage.Input), count(l.Usage.Output),
				count(l.Usage.Thinking), count(l.Usage.CacheRead), l.Reviews, took(l.AgentSeconds), took(l.CheckSeconds), took(l.ReviewSeconds))
		}
		_ = w.Flush()
		b.WriteString("\n")
	}
	for _, win := range s.Windows {
		if win.All.Runs == 0 {
			fmt.Fprintf(&b, "The last %d days: no run finished.\n\n", win.Days)
			continue
		}
		table(fmt.Sprintf("The last %d days:", win.Days), append([]usage.Line{win.All}, win.ByModel...))
		table(fmt.Sprintf("The last %d days, by repo:", win.Days), win.ByRepo)
	}
	if s.AllTime.Runs == 0 {
		b.WriteString("All time: no run counted yet.\n")
	} else {
		table("All time, since records kept a total:", []usage.Line{s.AllTime})
	}
	return b.String()
}

// count is n with its thousands marked.
func count(n int64) string {
	s := fmt.Sprint(n)
	for i := len(s) - 3; i > 0 && s[i-1] != '-'; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

// took is a time in seconds, as a person reads it.
func took(s float64) string {
	return time.Duration(s * float64(time.Second)).Round(time.Second).String()
}
