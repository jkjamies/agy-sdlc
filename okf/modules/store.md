---
type: Package
title: store
description: The orchestrator's task table, with one record per ticket from intake to merge, every state change kept with its reason, and the states a record moves through.
tags: [state, task-table, records]
resource: internal/orchestrator/store
sensitivity: internal
bundle: agy-sdlc
status: draft
generated: { by: human:jkjamies, at: 2026-11-06T21:15:00Z }
verified:
  - { by: human:jkjamies, at: 2026-11-11T20:55:00Z }
  - { by: agent:antigravity, at: 2026-11-16T15:52:00Z }
---

# store

`internal/orchestrator/store` is the [orchestrator's](/workflows/orchestrate.md) task
table. A record holds:
- the ticket and the source that found it, and `NoPR` when a scheduled run pushes to `agy/sched-<id>` without opening a pull request;
- triage's kind and risk, optional verified `TriageContext` (`triage_context,omitempty` in `store/triage_context.go`, cloned via `Clone()`, compared via `EqualTriageContext`, formatted via `FormatTriageContext`, and reset alongside `Kind`/`Risk` by `ClearTriage()`, carrying scrubbed inline notes, verified `RelevantFiles`, and staged attachment metadata for the unified `Kind: "triage"` context bridge), the plan, optional `PlanBaseSHA` (`plan_base_sha,omitempty`, the checkout `HEAD` commit SHA inspected during planning) and `PlanTargets` (`plan_targets,omitempty`, bounded verified `[]task.PlanTarget` symbol-anchored hints carried to the worker and cleared whenever the plan is invalidated, dropped, edited, replanned, reset, or repo-changed), `Questions` when the grill-me planning pass surfaced open questions for the owner, `DiscussionRounds` (`[]DiscussionRound` in `store/discussion.go`, with monotonic `DiscussionRev`, `ClearDiscussion()`, and legacy `Discussion` read compatibility) holding the prior question-and-reply or `/replan` rounds on the ticket, transient `PriorPlan` (`prior_plan,omitempty`, bounded to `MaxPriorPlan = 8,000` bytes via `ClipBytes`), `PriorTicket` (`prior_ticket,omitempty`, bounded to `MaxPriorTicket = 24 KiB` via `TicketSnapshot`, normalizing line endings to LF), and `PriorTargets` (`prior_targets,omitempty`, the verified `[]task.PlanTarget` hints from the last completed plan, kept out of worker dispatch) capturing the last completed plan, target hints, and the ticket title+body snapshot they were built for to seed incremental delta replans until repository change, unshowable plan drop, worker dispatch, pre-PR drop, or owner reset, `KeepPlan` when a clean-checkout `Retry` preserves an approved plan and discussion across re-dispatch without re-approval (subject to ticket-edit invalidation), and `UnverifiedCheckpoint` when a queued or running task resumed from a partial checkpoint whose patch had not yet passed repository checks, so a second non-transient failure without a check-verified patch pauses in `waiting` with the saved patch preserved for the owner rather than falling back to a clean checkout. `Kinds` and `Risks` are what
  triage may answer, which the rules that choose a model match on;
- the model the owner picked for the ticket's runs, if they did, and why
  the task queued now got its model;
- for approval: `AskedAt` (strictly when the ticket system recorded the request
  by its own clock, left zero if the source omitted a timestamp), `AskedLocalAt`
  (`asked_local_at,omitzero`, when this machine recorded posting the request,
  used by `HasAsked()` and `ApprovalStamp()` so local CLI and page approval
  still recognize posted requests and detect replans without mixing local and
  remote clocks), `ApprovedLocally` (an approval given on this machine, at the
  command line or on the page), and `Replans` (how often the ticket changed
  while it waited);
- for Teams updates: `TeamsSent` and `TeamsAttempts`, plus `TeamsThreadPosted`
  (`teams_thread_posted,omitempty`) and `TeamsThreadFailed`
  (`teams_thread_failed,omitempty`) with `HasTeamsThread()` (`TeamsThreadPosted
  && !TeamsThreadFailed`) so replies are never sent before a root thread
  succeeds;
- the task last handed to the worker, with how often it was handed over, and `RetryAfter` (`retry_after`) when a queued task or published fix round waits in automatic retry cooldown before the next attempt dispatches;
- the pull request, whether it is linked on the ticket, and since when
  reading it has failed, if it is failing;
- the tokens and CodeRabbit reviews its active runs have used, as their results
  report, against the repo's spend cap, with `CountedAt` (when the last counted
  result finished, so each counts once) and `OwnerActivityAt` (the latest owner
  review or comment timestamp on the pull request, dropping pre-activity active
  `Tokens` / `Reviews` spend while retaining usage from counted runs that
  finished after `OwnerActivityAt` and leaving `Total` intact);
- each counted run (`Runs`, the last 20 of them, oldest first, plus `LastWorkerRun()` to find the latest finished run with `TaskID != ""` and `!InProgress`): its `Issued` timestamp (keying active worker runs by `(TaskID, Issued)`), `InProgress` (`in_progress`) flag while a worker task is checkpointed mid-run, its `Stage` (`StageHydrate` `"hydrate"`, `StageRoute` `"route"`, `StageTriage` `"triage"`, `StageRepro` `"repro"`, `StagePlan` `"plan"`, `StageRun` `"run"`, or `StageFix` `"fix"`, with unset treated as `StageRun` via `StageName()`), its `Mode` (worker pass mode: `implementing`, `continue`, or `fix round K`), when it finished (or last checkpointed while `InProgress`) and how, the model it ran on and why it got it, its rounds, its structured `Usage` (tokens by kind, with `Run.Tokens()` returning `Usage.BudgetTokens()`: clamped `Input + Output + CacheRead/10`), its bounded integer `ReviewStats` (`CLIReviews` feeding active CLI spend caps, finding severities, and dispositions, with `PRReviews` forced to `0` on worker results), and how long its agent, its checks, its reviews, its bug reproduction (`ReproSeconds`), and its UI verification (`VerifySeconds`) ran. Pre-worker stage runs (`hydrate`, `route`, `triage`, `plan`) record their own `Run` entries in `Runs` and `Total` (plus `TotalByModel` and `TotalByStage`) via `AddRun` without incrementing worker `Attempts`, and the orchestrator adds their `Run.Tokens()` to active `rec.Tokens` when `FinishedAt` is after `OwnerActivityAt`. Active and finished worker runs are recorded through idempotent `UpsertRun(run)`, which inserts on first checkpoint (`Total.Runs++`, updating `TotalByModel` and `TotalByStage`) and updates the matching `(TaskID, Issued)` entry in place (cloning `Runs`, `TotalByModel`, and `TotalByStage` so value snapshots remain isolated) with monotonic non-negative deltas (`max(new - prev, 0)`) into `Total`, `TotalByModel`, and `TotalByStage`—migrating previously accrued totals out of the prior bucket (deleting any zeroed bucket) whenever a checkpoint resolves `Model.ID` or `Stage` to a new key, ignoring runs missing `TaskID` or `Issued` (pre-worker stage runs use `AddRun`), and refusing to regress a finalized run back to `InProgress`. `Dir.Get` stays tolerant of archived `table/*.json` records carrying removed scalar `Run`/`Total` keys via `json.Unmarshal`. A worker result or progress checkpoint is the worker's word, so the orchestrator cuts each figure to what a run can spend before it keeps it, each time to a day, and scrubs and cuts the model's names to a line; the page shows them as text;
- pre-planning bug reproduction state (`Record.Repro *ReproState` in `store/repro.go`, cloned via `CloneReproState` and compared via `EqualReproState`): tracks `Needed`, `Hypothesis`, `Status` (`reproduced`, `not_reproduced`, `unverifiable`), `BaseSHA`, `Summary`, `Observed`, `StepsTried`, `FlowYAML`, `Screenshots`, `Attempts`, `AutoAttempts`, `Skipped`, `PostedHold`, `InputFingerprint`, `AttachmentFingerprint`, `AskedAt`, `CheckedAt` (watermark gating attachment re-hydration checks), and `Held()` so the orchestrator can gate `Triaged → Reproducing → Plan` and bounded update-triggered retries;
- timestamped GitHub pull request review telemetry (`PRReviews`, bounded to the latest 200 `PRReviewEvent`s) plus bounded deduplication identifiers (`PRReviewHeadSHAs`, `PRReviewThreadIDs`, `PRReviewDispositions`) maintained via `AddPRReviewStats` and `SyncPRReviewSeen` so polling passes, re-adopted pull requests, and publish retries never double-count the same `coderabbitai[bot]` review head, bot thread, or round disposition; when `resolveTaskID` matches a kept `Run`, `AddPRReviewStats` folds the delta directly into that `Run.ReviewStats` and that run's `TotalByModel` and `TotalByStage` buckets (cloning `Runs` and both maps; so windowed and all-time per-model/per-stage usage stay consistent and `at` is intentionally discarded rather than double-counting `PRReviews`), recording an `at`-timestamped `PRReviewEvent` only when no kept run matches (leaving unmatched `PRReviews` on `Total` and repo rollups only);
- structured human PR review state (`PRReview` `*PRReview`, cloned via `ClonePRReview` and compared via `EqualPRReview`), storing `Status` (`draft`, `waiting_for_review`, `changes_requested`, `unbacked_threads`, `new_comment`, `ready_to_merge`), `UnbackedThreads`, `Approved`, `ReadyToMerge`, `Seeded`, and notification watermarks (`NotifiedReady`, `NotifiedApprovedAt`, `NotifiedChangesRequestedAt`, `NotifiedFeedbackAt`, `NotifiedCommentID`, and bounded `NotifiedThreadIDs` via `MergePRReviewThreadIDs`) without storing untrusted comment text;
- whether its files were pruned, some days after it finished, which leaves
  the record itself ([orchestrate](/workflows/orchestrate.md));
- `Total`, all of its counted runs summed, the dropped ones too, including `Total.ReviewStats` combining worker CLI runs, GitHub PR reviews, severities, and dispositions across the record's lifetime, alongside `TotalByModel` (`total_by_model,omitempty`, keyed by `run.Model.ID`, storing unnamed runs under `""`) and `TotalByStage` (`total_by_stage,omitempty`, keyed by `run.StageName()`), keeping `Total` flat and comparable while bounding key lengths (`100` runes for model ID, `40` for stage) and per-record map cardinality (`64` models and `16` stages, folding unseen overflow keys into `""` / `StageRun`) and cloning both maps on mutation (and in `orchestrator`'s `cloneRecord`); `AddRun`, `UpsertRun`, and matched `AddPRReviewStats` maintain them and 14-day pruning never clears them, for all-time usage ([usage](/modules/usage.md));
- the last worker report applied, so one seen again, after a pass that
  saved the record but couldn't acknowledge it, isn't applied twice;
- `CancelPending` (`cancel_pending`) when cancelling a fix task after its pull request merged or
  closed failed and must be retried while the task remains pending or claimed in
  the queue, when a pre-PR dropped task (`closed` with `PR == 0`) still has
  a pending/claimed run or unacknowledged queue report (preventing premature
  reopening until drained), or when an active `PR == 0` record was halted by an
  unfinished `Reset`, `Retry`, or failed `Drop` unlabel until queue items drain
  and any pending unlabel settles;
- `UnlabelPending` (`unlabel_pending`) when a pre-PR `Drop` attempted `"trigger"`
  (`Unlabel`) or `"repo"` (`UnlabelRepo`) on a ticket-backed record and got an
  unknown-outcome error, keeping `step` from advancing (including `Publish`)
  and refusing `Reset` until `Drop` retries cleanly and confirms removal (a
  source read showing the label still present does not clear the barrier);
- `SuppressRepickup` (`suppress_repickup`) when a pre-PR multi-repo record is
  dropped while an active sibling still holds the shared trigger label and
  either no `repo:<repo>` label was present to strip or the ticket still routes
  to that repository after removal, preventing immediate re-intake until
  the ticket leaves a healthy `Find` pass or its `repo:<repo>` label returns;
- the reason for the record's current state, and its whole history.

`Move(to, why, now)` is the only way a record changes state, and it appends
an event with the old and new states, the time and the reason. `Remark(why,
now)` appends one that leaves the state and its reason as they are, for
what happens on a record that stays put, such as picking its model or giving
up on an undeliverable message after its retries. A reason is
cut at 1,000 bytes, since reasons quote errors and a record is read on every
pass. A record
explains itself: `agy-orchestrator list` shows each one's state and why.

The states are `found`, `triaged`, `reproducing`, `planned`, `approval`, `queued`,
`verified`, `published`, `fixing` and `waiting`, `dropped` when the owner
disconnects a record from its pull request, and finally `merged`,
`closed` or `declined`. A finished or `dropped` record stays in the table so
completed pull-request, `declined`, and `dropped` tickets do not start again
on intake (while `dropped` is not `Final()`, so pruning leaves its files and
pull request state in place for `adopt`); an unclaimed `PR == 0` `closed`
record with empty `Notes` can reopen to `found` on `intake` when its ticket
qualifies again (on re-adding the trigger or `repo:<repo>` label, or without
another label edit once `SuppressRepickup` clears after a healthy `Find` scan
no longer finds the ticket) ([orchestrate](/workflows/orchestrate.md)).

**The local table** is a directory, `<state>/table/`, with one JSON file per
record:
- each file is written through a temporary file and a rename;
- names are lowercased, so they behave the same on macOS file systems that
  ignore case;
- IDs must match `^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`;
- `List` returns records oldest first, then by ID. A file it can't read is
  reported, and doesn't hide the other records.

Records also count the failures that send work to a person, and hold the
messages waiting to be posted: `Notes` (bounded FIFO queue with `NoteAttempts`
on `Notes[0]`) for the ticket, and `HandOff` (with `PostAttempts`) for the pull
request ([orchestrate](/workflows/orchestrate.md)).

One orchestrator writes the table at a time, behind its lock. In the cloud the
table is Firestore ([Target architecture](/orientation/target-architecture.md)).
