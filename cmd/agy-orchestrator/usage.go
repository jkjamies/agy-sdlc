package main

import (
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/usage"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
)

// usageCmd prints what the work used, as the page's Usage does: the last 7
// and 30 days and all time, by model, by repo and by stage. It only reads, so
// it runs with the orchestrator running too.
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
	recs, err := store.Dir{Root: filepath.Join(dirs.Own, layout.TableDir)}.List()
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
	writeUsageWindows(&b, s.Windows)
	writeAllTimeUsage(&b, s)
	writeRecordUsage(&b, s)
	b.WriteByte('\n')
	writePRUsage(&b, s)
	return b.String()
}

func writeUsageTable(dst io.Writer, title string, lines []usage.Line) {
	fmt.Fprintf(dst, "%s\n", title)
	w := tabwriter.NewWriter(dst, 0, 0, 2, ' ', tabwriter.AlignRight)
	fmt.Fprintln(w, "\truns\trounds\tinput\toutput\tthinking\tcache reads\treviews\tagent\tchecks\treviewing\t")
	for _, l := range lines {
		key := l.Key
		if key == "" {
			key = "every run"
		}
		fmt.Fprintf(w, "%s\t%d\t%d\t%s\t%s\t%s\t%s\t%d\t%s\t%s\t%s\t\n", printable(key), l.Runs, l.Rounds, count(l.Usage.Input), count(l.Usage.Output),
			count(l.Usage.Thinking), count(l.Usage.CacheRead), l.ReviewStats.CLIReviews, took(l.AgentSeconds), took(l.CheckSeconds), took(l.ReviewSeconds))
	}
	_ = w.Flush()
	fmt.Fprintln(dst)
}

func writeReviewStatsTable(dst io.Writer, title string, lines []usage.Line) {
	fmt.Fprintf(dst, "%s\n", title)
	w := tabwriter.NewWriter(dst, 0, 0, 2, ' ', tabwriter.AlignRight)
	fmt.Fprintln(w, "\tcli\tpr\ttotal\tcritical\tmajor\tminor\tnitpick\taccepted\trejected\tescalated\t")
	for _, l := range lines {
		rs := l.ReviewStats
		fmt.Fprintf(w, "%s\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t\n",
			printable(l.Key), rs.CLIReviews, rs.PRReviews, rs.TotalRuns(),
			rs.Critical, rs.Major, rs.Minor, rs.Nitpick,
			rs.Accepted, rs.Rejected, rs.Escalated)
	}
	_ = w.Flush()
	fmt.Fprintln(dst)
}

func prefixUsageLines(prefix string, lines []usage.Line) []usage.Line {
	out := make([]usage.Line, 0, len(lines))
	for _, l := range lines {
		l.Key = prefix + l.Key
		out = append(out, l)
	}
	return out
}

func writeUsageWindows(dst io.Writer, windows []usage.Window) {
	for _, win := range windows {
		if win.All.Runs == 0 && !win.All.ReviewStats.HasActivity() {
			fmt.Fprintf(dst, "The last %d days: no run finished.\n\n", win.Days)
			continue
		}
		if win.All.Runs == 0 {
			fmt.Fprintf(dst, "The last %d days: no run finished.\n\n", win.Days)
		} else {
			writeUsageTable(dst, fmt.Sprintf("The last %d days:", win.Days), append([]usage.Line{win.All}, win.ByModel...))
			writeUsageTable(dst, fmt.Sprintf("The last %d days, by repo:", win.Days), win.ByRepo)
			if len(win.ByStage) > 0 {
				writeUsageTable(dst, fmt.Sprintf("The last %d days, by stage:", win.Days), win.ByStage)
			}
		}
		revRows := append([]usage.Line{{Key: "overall", ReviewStats: win.All.ReviewStats}},
			prefixUsageLines("repo: ", win.ByRepo)...)
		writeReviewStatsTable(dst, fmt.Sprintf("CodeRabbit reviews, the last %d days:", win.Days), revRows)
	}
}

func writeAllTimeUsage(dst io.Writer, s usage.Summary) {
	if s.AllTime.Runs == 0 {
		fmt.Fprint(dst, "All time: no run counted yet.\n")
	} else {
		writeUsageTable(dst, "All time, since records kept a total:", append([]usage.Line{s.AllTime}, s.AllTimeByModel...))
		if len(s.AllTimeByRepo) > 0 {
			writeUsageTable(dst, "All time, by repo:", s.AllTimeByRepo)
		}
		if len(s.AllTimeByStage) > 0 {
			writeUsageTable(dst, "All time, by stage:", s.AllTimeByStage)
		}
	}
	hasAllTimeReviews := s.AllTime.ReviewStats.HasActivity()
	if s.AllTime.Runs > 0 || hasAllTimeReviews {
		if s.AllTime.Runs == 0 {
			fmt.Fprintln(dst)
		}
		revRows := append([]usage.Line{{Key: "overall", ReviewStats: s.AllTime.ReviewStats}},
			prefixUsageLines("repo: ", s.AllTimeByRepo)...)
		writeReviewStatsTable(dst, "CodeRabbit reviews, all time:", revRows)
	}
	if s.AllTime.Runs == 0 && !hasAllTimeReviews {
		fmt.Fprintln(dst)
	}
}

func writeRecordUsage(dst io.Writer, s usage.Summary) {
	if s.Records.Total == 0 {
		fmt.Fprint(dst, "Tickets and records: none tracked yet.\n")
		return
	}
	fmt.Fprint(dst, "Tickets and records, all time:\n")
	w := tabwriter.NewWriter(dst, 0, 0, 2, ' ', tabwriter.AlignRight)
	fmt.Fprintln(w, "\ttotal\tdone\tmerged\tclosed\tdeclined\topen pr\tactive\t")
	fmt.Fprintf(w, "every repo\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t\n",
		s.Records.Total, s.Records.Done, s.Records.Merged, s.Records.Closed, s.Records.Declined, s.Records.OpenPR, s.Records.Active)
	for _, r := range s.Records.ByRepo {
		fmt.Fprintf(w, "%s\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t\n",
			printable(r.Repo), r.Total, r.Done, r.Merged, r.Closed, r.Declined, r.OpenPR, r.Active)
	}
	_ = w.Flush()
	fmt.Fprint(dst, "\nTicket activity:\n")
	w = tabwriter.NewWriter(dst, 0, 0, 2, ' ', tabwriter.AlignRight)
	fmt.Fprintln(w, "\tfinished\tmerged\tclosed\tdeclined\t")
	for _, win := range s.Windows {
		fmt.Fprintf(w, "last %d days (every repo)\t%d\t%d\t%d\t%d\t\n",
			win.Days, win.Records.Finished, win.Records.Merged, win.Records.Closed, win.Records.Declined)
		for _, r := range win.RecordsByRepo {
			fmt.Fprintf(w, "last %d days, %s\t%d\t%d\t%d\t%d\t\n",
				win.Days, printable(r.Repo), r.Finished, r.Merged, r.Closed, r.Declined)
		}
	}
	_ = w.Flush()
}

func writePRUsage(dst io.Writer, s usage.Summary) {
	if s.PR.Total == 0 {
		fmt.Fprint(dst, "Pull requests: none addressed yet.\n")
		return
	}
	fmt.Fprint(dst, "Pull requests, all time:\n")
	w := tabwriter.NewWriter(dst, 0, 0, 2, ' ', tabwriter.AlignRight)
	fmt.Fprintln(w, "\ttotal\tmerged\topen\tclosed\t")
	fmt.Fprintf(w, "every repo\t%d\t%d\t%d\t%d\t\n", s.PR.Total, s.PR.Merged, s.PR.Open, s.PR.Closed)
	for _, r := range s.PR.ByRepo {
		fmt.Fprintf(w, "%s\t%d\t%d\t%d\t%d\t\n", printable(r.Repo), r.Total, r.Merged, r.Open, r.Closed)
	}
	_ = w.Flush()
	fmt.Fprint(dst, "\nPull request activity:\n")
	w = tabwriter.NewWriter(dst, 0, 0, 2, ' ', tabwriter.AlignRight)
	fmt.Fprintln(w, "\topened\tmerged\t")
	for _, win := range s.Windows {
		fmt.Fprintf(w, "last %d days (every repo)\t%d\t%d\t\n", win.Days, win.PR.Opened, win.PR.Merged)
		for _, r := range win.PRByRepo {
			fmt.Fprintf(w, "last %d days, %s\t%d\t%d\t\n", win.Days, printable(r.Repo), r.Opened, r.Merged)
		}
	}
	_ = w.Flush()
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
