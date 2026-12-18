package main

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/orchestrator"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/page"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/lock"
	"github.com/jkjamies/agy-sdlc/internal/platform/queue"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/publisher/flow"
)

func listCmd(args []string) (int, error) {
	fs, e := newFlags("list")
	all := fs.Bool("all", false, "include finished records")
	if err := fs.Parse(args); err != nil {
		return 1, err
	}
	dirs, err := e.dirs()
	if err != nil {
		return 1, err
	}
	recs, err := store.Dir{Root: filepath.Join(dirs.Own, layout.TableDir)}.List()
	snap, qerr := (queue.Dir{Root: e.queueDir}).Snapshot()
	nowTime := time.Now()
	omitted := 0
	for _, r := range recs {
		if !*all && r.State.Final() {
			omitted++
			continue
		}
		pr := ""
		if r.PR != 0 {
			pr = fmt.Sprintf(" #%d", r.PR)
		}
		note := r.Reason
		if live := liveListNote(dirs, snap, r, nowTime); live != "" {
			note = live
		}
		fmt.Printf("%-28s %-10s%s  %s  %s\n", printable(r.ID), listDisplayState(dirs, snap, qerr, r, nowTime), pr, r.Updated.Format("2006-01-02 15:04"), printable(note))
	}
	if omitted > 0 {
		fmt.Printf("%d finished omitted (use --all to show)\n", omitted)
	}
	if err != nil {
		return 1, err
	}
	return 0, nil
}

func claimedFresh(tid string, snap queue.Snapshot, nowTime time.Time) bool {
	for _, e := range snap.Claimed {
		if strings.EqualFold(e.TaskID, tid) && !e.Seen.IsZero() && nowTime.Sub(e.Seen) < queue.ClaimLapse {
			return true
		}
	}
	return false
}

func listDisplayState(dirs flow.Dirs, snap queue.Snapshot, qerr error, r store.Record, nowTime time.Time) string {
	switch r.State {
	case store.Queued:
		if qerr != nil {
			return string(r.State)
		}
		tid := flow.ActiveTaskID(activeRecord(r), snap)
		qStatus := flow.TaskQueueStatus(tid, snap)
		if qStatus == flow.QueueClaimed {
			if claimedFresh(tid, snap, nowTime) {
				return "running"
			}
			return string(r.State)
		}
		if snap.Paused || qStatus == flow.QueueWaiting || tid == "" || !r.RetryAfter.IsZero() {
			return string(r.State)
		}
		if _, found, perr := dirs.Progress(tid); perr == nil && found {
			return "running"
		}
	case store.Found, store.Triaged:
		if snap.Paused || qerr != nil {
			return string(r.State)
		}
		if pp, found, perr := dirs.PlanProgress(r.ID); perr == nil && found {
			return planDisplayStage(r.State, pp.Stage)
		}
	}
	return string(r.State)
}

func planDisplayStage(state store.State, stage string) string {
	switch strings.ToLower(strings.TrimSpace(stage)) {
	case store.StageHydrate, task.StageHydrating:
		return task.StageHydrating
	}
	if state == store.Triaged {
		return task.StagePlanning
	}
	return task.StageTriaging
}

func liveListNote(dirs flow.Dirs, snap queue.Snapshot, r store.Record, nowTime time.Time) string {
	switch r.State {
	case store.Queued, store.Fixing, store.Reproducing:
		tid := flow.ActiveTaskID(activeRecord(r), snap)
		qStatus := flow.TaskQueueStatus(tid, snap)
		if r.State == store.Queued && qStatus == flow.QueueUnknown {
			if note := cooldownListNote(r, nowTime); note != "" {
				return note
			}
		}
		if tid == "" || qStatus == flow.QueueWaiting {
			return ""
		}
		if prog, found, perr := dirs.Progress(tid); perr == nil && found {
			return page.FormatRunLine(nowTime, pageProgress(prog))
		}
	case store.Published:
		if note := cooldownListNote(r, nowTime); note != "" {
			return note
		}
	case store.Found, store.Triaged:
		if pp, found, perr := dirs.PlanProgress(r.ID); perr == nil && found {
			return page.FormatPlanLine(nowTime, pagePlanProgress(pp))
		}
	}
	return ""
}

func cooldownListNote(r store.Record, nowTime time.Time) string {
	in := page.RetryCooldown(nowTime, r.RetryAfter)
	if in == "" {
		return ""
	}
	if r.Reason == "" {
		return "retrying in " + in
	}
	return fmt.Sprintf("retrying in %s (%s)", in, r.Reason)
}

// printableLines is printable for each line of a text, such as joined errors.
func printableLines(s string) string {
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = printable(l)
	}
	return strings.Join(lines, "\n")
}

// printable drops control characters, so text a ticket or the agent wrote
// can't drive the operator's terminal with escape sequences, and, as the
// page does, format characters, such as a right-to-left override, which
// could reorder what the terminal shows.
func printable(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || (r >= 0x80 && r < 0xa0) || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, s)
}

func retryCmd(args []string) (int, error) {
	fs, e := newFlags("retry")
	id := fs.String("id", "", "the record to retry, reset or continue")
	cont := fs.Bool("continue", false, "continue from the last run's saved patch and plan")
	reset := fs.Bool("reset", false, "wipe triage, plan, discussion and task back to Found to start over")
	retryRepro := fs.Bool("repro", false, "retry pre-planning bug reproduction on base_branch")
	skipRepro := fs.Bool("skip-repro", false, "skip bug reproduction and advance to planning")
	if err := fs.Parse(args); err != nil {
		return 1, err
	}
	if *id == "" {
		return 1, errors.New("--id is required")
	}
	modes := 0
	for _, set := range []bool{*cont, *reset, *retryRepro, *skipRepro} {
		if set {
			modes++
		}
	}
	if modes > 1 {
		return 1, errors.New("give one of --continue or --reset (or --repro / --skip-repro)")
	}
	if fs.NArg() > 0 {
		return 1, errors.New("usage: agy-orchestrator retry --id ID [--continue | --reset | --repro | --skip-repro]")
	}
	dirs, err := e.dirs()
	if err != nil {
		return 1, err
	}
	release, err := lock.Acquire(filepath.Join(dirs.Own, layout.LocksDir), "orchestrator")
	if errors.Is(err, lock.ErrBusy) {
		// The orchestrator is running: it takes the retry, reset, continuation, or repro action up between passes.
		kind := page.ActionRetry
		switch {
		case *cont:
			kind = page.ActionContinue
		case *reset:
			kind = page.ActionReset
		case *retryRepro:
			kind = page.ActionRetryRepro
		case *skipRepro:
			kind = page.ActionSkipRepro
		}
		return printAnswer(e.ask(context.Background(), request{Kind: kind, ID: *id}))
	}
	if err != nil {
		return 1, err
	}
	defer release()
	o := &orchestrator.Orchestrator{
		Table:    store.Dir{Root: filepath.Join(dirs.Own, layout.TableDir)},
		Queue:    queue.Dir{Root: filepath.Join(dirs.Own, "queue")},
		Results:  dirs.Result,
		HasPatch: dirs.HasPatch,
		ClearState: func(rec store.Record) error {
			return dirs.ClearReset(pruneTarget(rec))
		},
		Now: time.Now,
	}
	if *cont {
		if err := o.Continue(*id); err != nil {
			return 1, err
		}
		fmt.Printf("%s continues from its saved patch on the next pass\n", printable(*id))
		return 0, nil
	}
	if *reset {
		if err := o.Reset(*id); err != nil {
			return 1, err
		}
		fmt.Printf("%s starts over on the next pass\n", printable(*id))
		return 0, nil
	}
	if *retryRepro {
		if err := o.RetryRepro(*id); err != nil {
			return 1, err
		}
		fmt.Printf("%s retries bug reproduction on the next pass\n", printable(*id))
		return 0, nil
	}
	if *skipRepro {
		if err := o.SkipRepro(*id); err != nil {
			return 1, err
		}
		fmt.Printf("%s skips bug reproduction and plans on the next pass\n", printable(*id))
		return 0, nil
	}
	if err := o.Retry(*id); err != nil {
		return 1, err
	}
	fmt.Printf("%s retries on the next pass\n", printable(*id))
	return 0, nil
}

// printAnswer prints what came of a request to the running orchestrator.
func printAnswer(said string, err error) (int, error) {
	if err != nil {
		return 1, err
	}
	fmt.Println(printable(said))
	return 0, nil
}

func approveCmd(args []string) (int, error) {
	fs, e := newFlags("approve")
	id := fs.String("id", "", "the record whose plan to approve")
	if err := fs.Parse(args); err != nil {
		return 1, err
	}
	if *id == "" {
		return 1, errors.New("--id is required")
	}
	dirs, err := e.dirs()
	if err != nil {
		return 1, err
	}
	release, err := lock.Acquire(filepath.Join(dirs.Own, layout.LocksDir), "orchestrator")
	if errors.Is(err, lock.ErrBusy) {
		// The orchestrator is running: it takes the approval up between passes.
		return printAnswer(e.ask(context.Background(), request{Kind: page.ActionApprove, ID: *id}))
	}
	if err != nil {
		return 1, err
	}
	defer release()
	o := &orchestrator.Orchestrator{Table: store.Dir{Root: filepath.Join(dirs.Own, layout.TableDir)}, Now: time.Now}
	rec, err := o.Approve(*id)
	if err != nil {
		return 1, err
	}
	fmt.Printf("%s is approved, with the plan in its request on %s; it starts on the next pass unless the ticket changes first\n", printable(rec.ID), printable(rec.Ticket.URL))
	return 0, nil
}
