package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/queue"
	"github.com/jkjamies/agy-sdlc/internal/publisher/flow"
)

const showUsage = "usage: agy-orchestrator show ID"

type showInput struct {
	rec            store.Record
	snap           queue.Snapshot
	now            time.Time
	cooldown       string
	attemptRuns    []store.Run
	archivedPasses []flow.PassLeft
	prog           flow.Progress
	hasProg        bool
	progErr        error
	planProg       flow.PlanProgress
	hasPlanProg    bool
	planErr        error
	activePassNum  int
	run            store.Run
	hasRun         bool
	left           flow.Left
	leftErr        error
}

func (s *showInput) liveProgress() *flow.Progress {
	if !s.hasProg {
		return nil
	}
	return &s.prog
}

// showCmd prints what a record's current or last run left, as its page shows
// it: live progress and budget gauges when in flight, round-by-round history,
// how it ended and why, the agent's summary, per-round checks and failing log
// tails, per-round review findings, and the patch. It only reads, so it runs
// with the orchestrator running too.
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
	rec, ok, err := store.Dir{Root: filepath.Join(dirs.Own, layout.TableDir)}.Get(pos[0])
	if err != nil {
		return 1, err
	}
	if !ok {
		return 1, fmt.Errorf("no record %s", pos[0])
	}
	in := loadShowInput(dirs, e.queueDir, rec, time.Now())
	if err := renderShow(os.Stdout, &in); err != nil {
		return 1, err
	}
	return 0, nil
}

func loadShowInput(dirs flow.Dirs, queueDir string, rec store.Record, nowTime time.Time) showInput {
	snap, _ := (queue.Dir{Root: queueDir}).Snapshot()
	in := showInput{
		rec:  rec,
		snap: snap,
		now:  nowTime,
	}
	switch rec.State {
	case store.Queued, store.Fixing:
		if tid := flow.ActiveTaskID(activeRecord(rec), snap); tid != "" {
			in.prog, in.hasProg, in.progErr = dirs.Progress(tid)
		}
	case store.Found, store.Triaged:
		in.planProg, in.hasPlanProg, in.planErr = dirs.PlanProgress(rec.ID)
	}
	in.cooldown = cooldownShowLine(rec, snap, nowTime)
	var (
		hasReset bool
		resetAt  time.Time
	)
	in.attemptRuns, hasReset, resetAt = currentShowRuns(rec)
	in.archivedPasses = loadShowPasses(dirs, rec, in.attemptRuns, hasReset, resetAt)
	if in.hasProg && liveMatchesArchivedPass(in.prog, in.archivedPasses) {
		in.hasProg = false
	}
	mergedWorkers := mergeShowWorkerPasses(in.attemptRuns, in.archivedPasses, in.liveProgress())
	in.activePassNum = len(mergedWorkers) + 1
	in.run, in.hasRun = rec.LastWorkerRun()
	if in.hasRun {
		in.left, in.leftErr = dirs.Left(in.run.TaskID)
	}
	return in
}

func renderShow(w io.Writer, in *showInput) error {
	if !in.hasRun {
		return renderShowNoRun(w, in)
	}
	if in.leftErr != nil {
		return renderShowUnreadableLeft(w, in)
	}
	switch {
	case in.cooldown != "":
		fmt.Fprint(w, in.cooldown)
		fmt.Fprintln(w)
	case in.hasProg:
		fmt.Fprint(w, describeProgressPassFor(in.rec, in.prog, in.snap, in.now, in.activePassNum))
		fmt.Fprintln(w)
	case in.hasPlanProg:
		fmt.Fprint(w, describePlanProgress(in.rec.ID, in.planProg, in.now))
		fmt.Fprintln(w)
	}
	if rev := describeCodeRabbitReviews(in.rec); rev != "" {
		fmt.Fprint(w, rev)
	}
	runLeft, separateOut := matchShowLeft(in.run, in.left, in.archivedPasses)
	if separateOut != nil {
		fmt.Fprint(w, describeSeparateLeft(in.rec.ID, in.run, *separateOut))
		if runLeft != nil {
			fmt.Fprintln(w)
		}
	}
	if runLeft != nil {
		fmt.Fprint(w, describeLeft(in.rec.ID, in.run, *runLeft))
	}
	if mp := describeMultiPass(in.rec, in.attemptRuns, in.archivedPasses, in.liveProgress(), in.now); mp != "" {
		fmt.Fprintln(w)
		fmt.Fprint(w, mp)
	}
	return nil
}

func renderShowNoRun(w io.Writer, in *showInput) error {
	if writeShowActiveFallback(w, in) {
		return nil
	}
	switch {
	case in.progErr != nil:
		return fmt.Errorf("%s's live progress can't be read: %w", in.rec.ID, in.progErr)
	case in.planErr != nil:
		return fmt.Errorf("%s's live planning progress can't be read: %w", in.rec.ID, in.planErr)
	case len(in.archivedPasses) > 0:
		if rev := describeCodeRabbitReviews(in.rec); rev != "" {
			fmt.Fprint(w, rev)
		}
		fmt.Fprint(w, describeMultiPass(in.rec, in.attemptRuns, in.archivedPasses, nil, in.now))
		return nil
	case recordReviewStats(in.rec).HasActivity():
		fmt.Fprint(w, describeCodeRabbitReviews(in.rec))
		return nil
	default:
		return fmt.Errorf("%s has no finished run to show yet", in.rec.ID)
	}
}

func renderShowUnreadableLeft(w io.Writer, in *showInput) error {
	if writeShowActiveFallback(w, in) {
		return nil
	}
	if len(in.archivedPasses) > 0 {
		fmt.Fprintf(w, "Latest run output for %s could not be read: %s\n\n", printable(in.rec.ID), printable(in.leftErr.Error()))
		if rev := describeCodeRabbitReviews(in.rec); rev != "" {
			fmt.Fprint(w, rev)
		}
		fmt.Fprint(w, describeMultiPass(in.rec, in.attemptRuns, in.archivedPasses, nil, in.now))
		return nil
	}
	return fmt.Errorf("what %s's last run left can't be read: %w", in.rec.ID, in.leftErr)
}

func writeShowActiveFallback(w io.Writer, in *showInput) bool {
	switch {
	case in.cooldown != "":
		fmt.Fprint(w, in.cooldown)
		rev := describeCodeRabbitReviews(in.rec)
		if rev != "" {
			fmt.Fprint(w, rev)
		}
		if len(in.archivedPasses) > 0 {
			if mp := describeMultiPass(in.rec, in.attemptRuns, in.archivedPasses, nil, in.now); mp != "" {
				if rev == "" {
					fmt.Fprintln(w)
				}
				fmt.Fprint(w, mp)
			}
		}
		return true
	case in.hasProg:
		fmt.Fprint(w, describeProgressPassFor(in.rec, in.prog, in.snap, in.now, in.activePassNum))
		if mp := describeMultiPass(in.rec, in.attemptRuns, in.archivedPasses, &in.prog, in.now); mp != "" {
			fmt.Fprintln(w)
			fmt.Fprint(w, mp)
		}
		return true
	case in.hasPlanProg:
		fmt.Fprint(w, describePlanProgress(in.rec.ID, in.planProg, in.now))
		return true
	}
	return false
}
