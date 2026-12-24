---
type: Workflow
title: orchestrate
description: How the orchestrator moves tickets, scheduled prompts, and adopted pull requests through async ModelPool planning, unified hydration, approval, worker execution, publishing, and review rounds.
tags: [orchestrator, state-machine, tickets, queue]
resource: internal/orchestrator/orchestrator
sensitivity: internal
bundle: agy-sdlc
status: draft
generated: { by: human:jkjamies, at: 2026-11-09T20:30:00Z }
verified:
  - { by: human:jkjamies, at: 2026-11-11T20:55:00Z }
  - { by: agent:antigravity, at: 2026-11-14T02:30:00Z }
  - { by: agent:antigravity, at: 2026-11-16T15:52:00Z }
---

# orchestrate

```sh
agy-orchestrator init               # make the folders and first configs, keeping what is there
agy-orchestrator doctor             # check this machine is ready, and say how to fix what isn't
agy-orchestrator start              # serve under launchd, with the page, and open it; on a Mac
agy-orchestrator stop               # stop it, and keep it from starting at login
agy-orchestrator page               # open the page: what is running, what waits on you
agy-orchestrator pause [ID] | resume # hold every pass and task, pause one active record, or let them go again
agy-orchestrator tick               # one pass
agy-orchestrator serve [--every 2m] [--concurrency 3] # a pass every interval, with up to N async model calls
agy-orchestrator serve --shared-user [--concurrency 3] # the same, also running up to N tasks at once, on a single-user Mac
agy-orchestrator serve --page 127.0.0.1:8249 # the same, with the page
agy-orchestrator list [--all]        # active records in the task table (or --all with finished)
agy-orchestrator schedule           # list, add, enable, pause, run or remove scheduled prompts
agy-orchestrator adopt OWNER/REPO#N # take over an open pull request, or reconnect one dropped
agy-orchestrator cancel KW-12       # abort a pre-PR ticket (remove trigger label, clear local outputs, close)
agy-orchestrator drop KW-12         # disconnect an open pull request (keeping PR, branch, and label for adopt)
agy-orchestrator retry --id KW-12 [--continue | --reset | --repro | --skip-repro] # retry keeping approved plan, continue from saved patch, reset to re-triage, retry repro, or plan without repro
agy-orchestrator approve --id KW-12 # approve a plan, as /approve would
agy-orchestrator login              # log in to GitHub as yourself, through the App
agy-orchestrator whoami             # whose the GitHub login is
agy-orchestrator logout             # forget the GitHub login here
agy-worker serve [--queue DIR] [--concurrency 3] # the worker side, as a program of its own
```

The orchestrator decides when work starts and moves it along. It holds the
owner's GitHub login and acts on GitHub in their name. The worker runs the
agent-written code, taking tasks from the queue. Where it runs is up to the
machine ([Machine setup](/tooling/machine-setup.md)):
- **as a user that can't read the login,** `agent-runner`, reaching the
  queue through a socket `serve --worker-socket` offers it;
- **in the orchestrator,** on a single-user Mac, with `serve --shared-user`.
  Only then does the orchestrator run agent-written code.

## A pass

```mermaid
flowchart TD
    START["Orchestrator.Tick (every 2m default, or woken by webhook / ModelPool / worker / UI)"]
    INT["1. Intake<br/>poll GitHub Issues & Jira (skipping off sources)<br/>+ evaluate wake-aware scheduled prompts"]
    COL["2. Collect Results<br/>apply worker reports (done/) + drain completed ModelPool results"]
    STEP["3. Step loop (at most 1 step per non-idle record)<br/>dispatch ModelPool / enqueue worker / publish / resolve PR<br/>+ drain FIFO ticket Notes (15s budget), HandOff, Teams (circuit breaker)<br/>+ second sweep for newly spawned multi-repo child records"]
    PRUNE["4. Daily Prune<br/>remove finished record artifacts after prune_days (14d)<br/>including out/, attempts/, prs/, plans/, and context/"]

    START --> INT --> COL --> STEP --> PRUNE
```

Each `tick` runs in deterministic order, and a failure in one record doesn't stop the
others:

1. **Intake.** Every [ticket source](/modules/tickets.md) lists what
   qualifies now: open, or on Jira in any status outside the Done category,
   assigned to the owner, and labeled `AGY`, matched without regard to case.
   A ticket without a record gets one, in state
   `found`. Records are keyed by the ticket (a Jira key as it is, or a GitHub
   issue's owner, repo and number), so a ticket never starts twice. When a
   ticket matches an unclaimed `closed` record with `PR == 0` and empty `Notes`
   (such as a cancelled or lapsed pre-PR ticket whose owner re-applied `AGY`),
   intake resets run/plan/triage counters cleanly and moves it back to `found`
   unless `SuppressRepickup` is set without an explicit `repo:<repo>` label;
   `SuppressRepickup` clears when a ticket leaves an enabled, healthy `Find`
   pass (`tickets.IntakeEnabled(src)`, so turning a source off keeps suppression
   intact) or its `repo:<repo>` label is present again (and cancelled child
   `closed` records stay attached to their own repo IDs rather than hijacking
   the primary record). Each enabled scheduled prompt (`schedules` in
   `orchestrator.json`) is evaluated
   with wake-aware anti-stacking guards and spawns at most one record for the
   current window (`SCHED-<id>-<YYYYMMDD>` for `daily`/`weekly`,
   `SCHED-<id>-<YYYYMMDD>-<HH>` for `1h`/`3h`/`6h`/`12h`, or `SCHED-<id>-1` for
   `once`, which then pauses itself), only when no record for that schedule is
   still active.
2. **Results.** Each report the worker left in the [queue](/modules/queue.md)
   moves its record on, and is then removed. A report moves only the record
   waiting for that very task, `queued` for a new task or `fixing` for a fix
   round, and only once. A report that is stale, forged, unreadable or for a
   record that isn't waiting moves nothing. When `Queue.Results()` or
   `Table.List()` returns partial results alongside a read error, `collect`
   retains and returns the error while still applying every valid loaded report
   (and matching `settledFixing` records), and skips `Queue.Ack` on unmatched
   reports whenever `Table.List()` reported an error so completed work whose
   record failed to read stays queued until the table reads cleanly. When `serve` enables the bounded
   asynchronous model pool (`Orchestrator.Pool`), `collectModels` also drains
   completed routing/triage and planning results on the pass goroutine right
   after worker results: each result reloads its record from the table, discards
   cancelled or stale results whose state, ticket snapshot (`Title`, `Body`,
   `Labels`, `Components`, `Repo`, `Repos`) or, for planning, `Kind`, `Risk`
   and `Discussion` changed in flight, or whose record has a newer call in
   flight (`found` and `triaged` results, including failures, are checked
   against a fresh reread of the ticket—closing an ineligible ticket directly
   and discarding results whose ticket changed—and a triage outcome is applied
   only when its triaged repository matches the assigned primary repository), and
   applies its outcome (`spawnRepoRecord` multi-repo fan-out, `Declined`,
   `Triaged`, `Planned`, `stepFailed`) so a record whose triage just finished
   dispatches planning and one whose plan just finished advances to `approval`
   or `queued` in the same pass.
3. **Steps.** Every record that isn't finished takes at most one step.
   - In standalone `tick` (`Pool == nil`), steps that call a model (`found`
     `Route`+`Triage`, `triaged` `GrillPlan`/`Plan`) run synchronously and go
     last, so a slow or hung model holds nothing else up; once one model
     call fails, remaining model-bound records wait for the next pass, and
     `lock.ErrBusy` leaves a record in place for the next pass without counting
     a failure or marking the model down.
   - In `serve`, `Orchestrator.Pool` (`max_concurrent` or `--concurrency`, `1..8`,
     default `3`, independent of `--shared-user` worker task slots) runs
     routing/triage and planning concurrently off the pass loop so passes
     finish in seconds and intake, worker result collection, PR promotions,
     and UI/CLI actions never stall behind slow model calls. A `found` or
     `triaged` record first re-reads its ticket, closing the record and
     cancelling any in-flight model context if it stopped qualifying (or
     resetting on `triaged` ticket edits); if paused, already in flight, or all
     model slots are occupied, it stays in place without counting a failure or
     setting `modelDown`. Otherwise, a deep value copy of the record is
     submitted to `ModelPool`, which wakes `serveLoop` (`soon`) on completion.
     On shutdown, `serveLoop` cancels all in-flight model contexts and calls
     `Close()` to wait for background goroutines before releasing the
     orchestrator lock.

Each step is saved before the next begins, so a restart, or a pass that
stops halfway, resumes where it was. `Route` runs first on ticket intake
(`Title`, `Body`, `Labels`, `Components`) plus `REPO-FILES` with zero hydration,
so unroutable or ambiguous tickets never download attachments, fetch external
GitHub refs, or spend MCP tokens (and `approval` Q&A/`/replan` replies never
block the synchronous `Tick` loop with network hydration). Once a target
repository is confirmed, [hydrator](/modules/hydrator.md) runs as a single
unified post-route black-box (`Hydrator.HydrateAll`) covering Layer 1
deterministic native context (pre-pickup comments, parent/linked issues and
recent comments, remote links, `Discussion` URLs, explicitly cited GitHub
PRs/commits/`blob/<sha>` permalinks with checkout-local regular-file reads, and
bounded image/file attachments) into `<own>/context/<lower(record-id)>/`
followed by Layer 2 opt-in read-only MCP hydration when `hydrator.mcp` enables
tools and the bundle's SHA-256 `MCPFingerprint` is missing or changed: when the
active triager or planner implements `CheckoutHydrator` (`HandlesHydration() ==
true`, such as `planner.Agy` with `Agy.Hydrate` wired in `serve --shared-user`),
hydration runs once inside the single read-only planning checkout via
`HydrateScope` (`triage` on `Found`, or `plan` on `Triaged` / Q&A /
`/replan`) without invoking `o.Hydrate` separately and returns its `HydrateRun`
telemetry alongside `StageRun`; otherwise (non-checkout planners such as ADK
`planner.Agents`, or `Triager == nil`), `ModelPool` (`runFound` and `runPlan`,
gated by slot availability off the tick loop) or standalone `tick`
(`stepFoundSync` and `stepTriagedSync`) invokes the single post-route
`Orchestrator.Hydrate` callback. Each headless MCP pass records a bounded
`Stage: "hydrate"` entry in `rec.Runs` and `rec.Total` (without incrementing
worker `Attempts` or active worker spend), fast-skips unchanged `Triaged` or
replan passes via `MCPFingerprint` (excluding `Kind: "triage"` handoff notes
from the fingerprint so verified triage codebase notes staged via
`Orchestrator.StageTriage` and persisted on `Record.TriageContext` bridge
seamlessly into `Plan` and `KindRepro` through the unified context workspace
without re-running MCP hydration, and are cleared on ticket edits, unworkable
triage, repo changes, cancel, reset, or retry), and retries any remaining
unhydrated links when the ticket or discussion changes. Subsequent `Continue`,
`Retry`, worker execution, and PR `resolve` rounds recycle the cached
`bundle.json` and attachments (trimmed via `fitTaskContext` before
`rec.Task.Validate()` in both `Orchestrator.start` and `startRepro` so merged
discussion or triage previews fit within `ctxbundle.MaxInlineJSONBytes`
(`64 KiB`) and `queue.MaxItem` before validation and queueing) without
re-polling Jira or GitHub or re-calling MCP tools.

**When passes run:** `serve` runs one every interval, two minutes by
default. With `webhooks` in the config it also listens, and a signed event
from GitHub or Jira starts a pass sooner: 5 seconds after it, and no sooner
than 30 seconds after the last ([intake](/modules/intake.md)). Polling goes
on either way, so a lost event only means a later pass. Completed background
model calls in `ModelPool` trigger a pass wake (`soon`), and when `serve`
runs the tasks itself, a report from its worker starts a pass sooner too, as
do Resume orchestrator, Continue, Retry, Reset, Pause, Cancel, Drop, and Approve on the page.

**Pausing:** `agy-orchestrator pause`, or **Pause orchestrator** on the page,
holds everything: no pass runs,
`tick` included, and no task or new background model call starts, whichever
worker would take it ([queue](/modules/queue.md)). A pass or a task already
running finishes, and the report waits; already-running model calls finish or
are cancelled on shutdown/pause, with `collectModels` collecting their
results when passes resume. `agy-orchestrator resume` (**Resume orchestrator**)
lets it all go again. The global pause lasts across restarts.
Passing a record ID (`agy-orchestrator pause ID` or a row's **Pause** button)
instead pauses that single active record (`found`, `triaged`, `queued`, or
`fixing`) into `waiting`, keeping its `AGY` label, plan, and checkpoint intact.

## The page

`serve --page` offers a page on a loopback address, and `start` runs `serve`
with it under launchd and opens it ([page](/modules/page.md),
[launchd](/modules/launchd.md)). It shows what waits on the owner, what is
working and queued, the open pull requests, what is done, and each
record's history. The owner can approve a plan, continue a stopped record from
its saved patch, retry it on a clean checkout keeping its approved plan, or
reset it (`--reset` / **Start over**) from scratch, pick its model, pause a
queued/running task or a `found`/`triaged` record (`pause ID` / **Pause**,
stopping any in-flight model or worker call and moving it to `waiting` without
removing `AGY` or counting as a failure), cancel a pre-PR ticket (`cancel ID` /
**Cancel**, removing `AGY`/`repo:<name>`, clearing local outputs via
`ClearState` once settled, and closing to `closed`), adopt an open pull request,
drop a pull request (`drop ID` / **Drop**, disconnecting an open PR into
`dropped` while keeping PR, branch, JSON, and `AGY` for **Adopt**), and pause
or resume the orchestrator globally there.
- **Continue, retry, reset, approve, a model's pick, a record pause, a cancel, an adopt and a drop run between passes,** never
  during one, since a pass may be changing the same record. They do what
  the commands do, which while `serve` runs go to it as requests it takes
  up the same way ([page](/modules/page.md)).
- **Only this machine, and only its link,** open it: its key is in every
  path, it answers to its own address alone, and its actions are POSTs from
  the page itself ([Security](/standards/security.md)).
- **It keeps no state:** it reads the task table and the queue.
- **Setup is on it too:** multi-account GitHub connections (per-account App
  device flows and fine-grained PAT sign-in, refresh, sync-all, edit, logout,
  and remove), shared `github-app.json` defaults, Jira with a test before
  anything is saved, categorized account filtering and quick-binding for
  repositories, which repos' issues are tickets, a test notification, and every
  `doctor` check. What it saves takes effect on the next pass. A setting
  changed by hand waits for the orchestrator to start again, which the page
  does itself under launchd.

**The ticket sources are read from the config on every pass,** with Jira's
token file, so a change to them, the page's or by hand, holds from the
next pass. A config that can't be read leaves them as they were, and the
pass says so.

**A source that is off takes no new tickets,** a repo's GitHub issues with
`"off": true` in its `github` entry, or Jira with `"off": true` in `jira`.
It is still built each pass, and serves the tickets it took: a record finds
its source by name to read its ticket again, comment and link its pull
request, so those go on to the end, where a source taken out would leave
each failing on every pass. One that can't be built while off goes unsaid.

## Two rules for running unattended

**Nothing the worker writes is a fact about a record.** The worker runs
agent-written code, so its reports, results and patches are claims, in its
own process or the orchestrator's. A report can move only the record waiting
for it, and [publishing](/workflows/publish.md) re-checks the rest. The
orchestrator keeps its own records apart from the worker's outputs.

**Every step that can fail has a limit, after which a person takes over:**

| What fails | Limit | Then |
|---|---|---|
| a new task's run, including a task lost from the queue. `serve` and `start` configure `RetryBackoff` (`30s`, `2m`) so automatic re-attempts in `queued` wait until `Record.RetryAfter` before queueing again (preserving prepared `Task.Resume` and `UnverifiedCheckpoint` while keeping `Pause` and `Cancel` available; `Retry`, `Continue`, `Reset`, `Approve`, `Pause`, `Cancel`, and `waiting`/terminal transitions clear `RetryAfter`) | `max_attempts`, 3 | a note on the ticket, `waiting` |
| each run's check-fix turns, tokens and wall-clock time, which the worker enforces (alongside the risk-tiered `0`-or-`1` local CodeRabbit CLI review policy driven by `Task.Risk` threaded from `rec.Risk` on `new` tasks), with a limit on each step of the run as well ([run](/workflows/run.md)); a run tried again starts afresh | the repo config's `budget` | `needs_human`: a note on the ticket, plus a fix round's handoff on the pull request when one is open, `waiting` |
| a ticket's tokens and CodeRabbit reviews over all its runs (counted via `Usage.BudgetTokens()`, input + output + 10% of cache reads), checkpointed per completed worker round from bounded `Dirs.Progress` (`Orchestrator.Progress`, filling missing post-agent phase durations from completed round summaries independently of run-wide `Usage`) while a `queued`/`fixing` task is active and finalized in `count()` (or on lost claims, checking `out/result.json` and `Dirs.LatestAttemptResult` before falling back to `progress.json` or an in-progress checkpoint) from `out/result.json`, `Dirs.LatestAttemptResult` (`Orchestrator.LatestAttemptResult`) on `keep_outputs` reports, bounded `Done.Telemetry`, or the last `progress.json` / in-progress run snapshot, and charged for pre-worker `hydrate`, `route`, `triage`, and `plan` stage runs via `recordStageRun` (clamped to the repo's `cfg.Budget`, including discarded stale async model results via `recordDiscardedModelRuns`). Checked via `overSpent` / `holdOverSpent` before `dispatch`, `startRepro`, and sync/async triage and planning once the repo is known. Active checkpoints update the `(TaskID, Issued)` `store.Run` in place via `store.Record.UpsertRun` (without advancing `CountedAt` until finalization), adding only clamped non-negative deltas to `Total`, active `Tokens`, and active `Reviews`, so rolled-back `Continue` attempts (`Done.KeepOutputs`) and mid-run worker crashes retain spent telemetry without overwriting preserved `out/change.patch` or double-counting. Each claim is cut to what a run can spend: twice its token budget (`2×`), `100×` that (`200×` token budget) for cache reads, at most `1` local CLI review per run (`spend.max_reviews` remains governed across worker CLI runs), at most `1,000` per review-stat counter, `Budget.MaxRounds()` (`(CheckFixes + 1) * 2`) rounds, `2×` wall-clock budget per phase duration (capped at a day), bounded string lengths scrubbed via `publish.Scrub`, and rejected past `clockSkew` (1 hour). Bounded integer `ReviewStats` from worker runs flow into `store.Run` (with `PRReviews` forced to `0`), while `PlanRound`, `ObservePR` (on `Adopt` and before PR close/merge), and `KindResolve` `Publish` outcomes fold deduplicated GitHub `coderabbitai[bot]` PR review runs, normalized bot thread severities, and per-thread/round dispositions (`PRReviewEvent` and `PRReviewHeadSHAs`/`PRReviewThreadIDs`/`PRReviewDispositions`) into `store.Record` and `Record.Total.ReviewStats` without retaining untrusted finding text. Any new review or reply from the owner on an open `published` pull request (`Decision.OwnerActivityAt` advancing past `Record.OwnerActivityAt`, dropping active spend from runs—including pre-worker stage runs—that finished at or before `Decision.OwnerActivityAt` while retaining usage from runs that finished after it), as well as the owner's review that lifts the cap label or `retry`, resets active `Record.Tokens` and `Record.Reviews` (while keeping `Record.Total` intact) | the repo config's `spend`: 75,000,000 tokens and 60 reviews | a note on the ticket, plus a handoff on the pull request when one is open, `waiting` |
| a fix round or base sync, counted on one pull request head (or one `(head_sha, base_sha)` sync pair), whether or not the worker left a result. While `RetryBackoff` (`30s`, `2m`) holds `RetryAfter` on `published`, `step` still runs settled/closed-PR checks (`closePR`) immediately and waits until `!now.Before(RetryAfter)` before calling `PlanRound` (`Drop` and `Adopt` clear `RetryAfter`) | 3 | the pull request is handed off and a note goes on the ticket, `waiting` |
| triage or planning, in a row | 3 | a note, `waiting` |
| posting the request for approval | 5 | a note, `waiting` |
| reading the ticket or its comments while it waits for approval, in a row | 10 | a note, `waiting` |
| edits to the ticket while it waits for approval, each triaged and planned again | 5 | a note, `waiting` |
| publishing, in a row. A pull request it opened before a later step failed is the record's from then on, so a handoff goes on it, and `retry`, which would start the ticket over beside it, is refused | 10, since GitHub's outages are usually short | a note on the ticket, plus a handoff on the pull request when one was opened, `waiting` |
| acting on a published pull request's review on GitHub, such as making a draft ready, in a row; a read that fails is retried without counting | 10 | the pull request is handed off and a note goes on the ticket, `waiting` |
| reading a published pull request, its state or its review, failing on every pass with none that worked between, as no outage lasts | 24 hours | the pull request is handed off with the last error and a note goes on the ticket, `waiting` |
| posting one message | 5 | dropped, with the reason in the record's history |
| linking the pull request on the ticket | 5 | left unlinked; GitHub links it through `Closes` anyway |

**The ticket hears at key milestones, without review-round churn:**
- **When work starts:** a comment that the agent picked it up and that its pull
  request will be linked there, posted as the task is first queued, and again,
  saying so, when the owner's retry starts it over. A run queued again after a
  failure says nothing new. A note still waiting to be posted, such as why a run
  stopped, is kept, and this pickup comment isn't posted then (`len(rec.Notes) == 0`
  guards it, even though a record holds up to 8 pending notes plus 1 closing slot).
  `"picked_up": false` in the config turns it off.
- **When the pull request opens:** on non-GitHub ticket sources such as Jira
  (where `Link` adds a remote link without a comment), a concise comment names
  the pull request URL (noting when it opened as a draft while checks and review
  run); on GitHub Issues, `GitHub.Link` already posts `"The agent opened <URL>."`
  ([tickets](/modules/tickets.md)), so no second open comment is queued. When a
  new pull request opens straight into `waiting` (such as an `unreviewed`
  change), non-GitHub tickets receive a single combined comment naming the pull
  request URL and why it waits for a person.
- **When a draft goes ready for review:** a comment names the pull request URL
  and quotes why it went ready.
- **When an open pull request pauses for a person (`waiting`):** whether from a
  fix round needing a decision or `needs_human`, an unreviewed fix round, a
  review-round handoff (`plan.HandedOff`), repeated fix/publish/act/read
  failures, or the ticket's spend cap, a comment names the pull request URL and
  quotes why it needs a person, once per transition into `waiting`.
- **When an active pull request merges or closes:** when a `published`,
  `waiting`, `fixing`, or resolve `verified` pull request merges or closes
  without merging, `closePR` clears any pending `HandOff` or read-failure state,
  queues a closing comment on both GitHub Issues and Jira naming the pull request
  URL (`"The agent's pull request <URL> merged."` or `"The agent's pull request
  <URL> closed without merging."`, falling back without a URL when none is
  valid), using a reserved terminal slot in `Notes` so a full pending queue
  never drops the closing comment, and moves directly to `merged` or `closed`.
  If the ticket source fails transiently on that pass, `!idle(rec)` keeps
  retrying `Notes` across later passes after `State` is `merged` or `closed`,
  up to the 5-try limit. Intermediate draft review asks, branch updates and clean fix rounds stay off the ticket, and `dropped` records, scheduled prompts and standalone adopted `github-pr` records post no ticket notes. Every agent comment uses a fixed `"The agent ..."` or `"The agent's pull request ..."` lead (or the unrouted repo guide suffix) so approval and open-question polling ignores it while keeping owner replies that mention `"The agent ..."`.

**Messages never hold the work back.** Comments for the ticket (`Notes`, up to
8 pending non-terminal comments in FIFO order with `NoteAttempts` on `Notes[0]`,
plus 1 reserved terminal slot for the closing merged or closed milestone) and a
handoff for the pull request (`HandOff`, with
`PostAttempts`) are saved with the record, which moves on at once, and are
delivered independently on this pass or a later one—preserving an undelivered
milestone note and its retry count if a later step advances before the ticket
system recovers, clearing whichever channel succeeded so an outage on Jira
neither blocks nor duplicates a GitHub handoff and vice versa, and deferring
follow-up queued notes cleanly when the local per-pass drain deadline (`15s`
per record) elapses
(`post` swallows `noteErr` after at least one note was sent only when the error
itself matches `context.DeadlineExceeded` or `context.Canceled` under a live
parent context, never swallowing unrelated HTTP or delivery errors). Teams
updates use a per-pass `teamsDown` circuit breaker (aborting remaining Teams
sends for the pass after a single failure and skipping redundant transition
events via `skipTeamsEvent`) and track root thread creation explicitly (`TeamsThreadPosted` and
`TeamsThreadFailed`, checked strictly via `HasTeamsThread()`), so if the initial `PostThread` gives up after 5 tries,
subsequent events still call `PostThread` first after Teams recovers and never
send `PostReply` against a non-existent thread. After 5 failed
tries on a message, it is dropped with a `Remark` in the record's history
(leaving `rec.Reason` intact). A crash between posting and saving can
post a message twice, and a record that can't be saved posts it again on
each pass until it can be, but neither loses it. Untrusted worker reasons are
scrubbed for credentials (`publish.Scrub`) before truncation, and every message
is defused, scanned for credentials and clipped to fit the comment limits
([publish package](/modules/publish.md)).

## Telling the owner

The agent acts on GitHub in the owner's name, and GitHub doesn't notify
people of their own actions. So the owner would hear nothing of a pull
request going ready, or of one handed back to them. On a Mac, the
orchestrator shows a notification ([notify](/modules/notify.md)) when:
- a record comes to `waiting`, for any reason: "KW-12 needs you", and the
  reason. That includes a change that went up unreviewed, as a draft for
  the owner, and the reason says why no review covers it. *Why:* a CLI
  that broke would otherwise make every pull request unreviewed, unseen;
- a record comes to `approval`: "KW-12 waits for your approval";
- a draft goes ready for review: "KW-12 is ready for review", and why;
- human PR review progress changes on a seeded open pull request (coalesced to
  at most one alert per pass under macOS group `<id>.review`, paired with a
  `Remark` in `History` that triggers a Teams thread reply when Teams is
  enabled, filtering strictly to non-owner human `User` accounts):
  `"is ready to merge"` (resetting `NotifiedReady` whenever `ReadyToMerge`
  becomes false—such as during a check rerun—so recovery re-notifies while
  repeated ready observations stay silent), `"has changes requested"`, or `"has new review feedback"`
  (new `COMMENTED` review body, unbacked inline thread, follow-up thread reply
  after an agent reply or endorsement, or top-level comment when newer than the
  owner's last activity). Pre-existing and newly adopted or
  re-adopted pull requests (`PRReview == nil` / `!Seeded`, cleared on `Drop`)
  seed silently on first `PlanRound` observation without firing a burst of old
  alerts, whereas newly published pull requests start `Seeded: true`;
- tasks have waited 5 minutes in the queue with none running and no pause:
  "Nothing is taking tasks", and what to do, by what was meant to take
  them ([page](/modules/page.md)). It goes out once a stretch, which a task
  taken, a pause or an empty queue ends. It names no ticket and opens
  nothing when clicked, since the page's link holds its key.

A record's notice goes out once, as the record changes, named by the
ticket's key. With terminal-notifier installed, a click opens the pull
request, or the ticket before there is one, and a later notice in the same
group (`<id>` for record state notices, `<id>.review` for human PR review
progress pings) replaces the earlier one in that group. One that can't be shown is reported
with the pass's errors and holds nothing back. They are on by default on
macOS, and `"notify": false` in the config turns them off. Elsewhere there
are none.

## The states

| State | What happens next |
|---|---|
| `found` | The ticket is read again, and must still qualify (clearing `Discussion`, `PriorPlan`, `PriorTicket`, `PriorTargets`, `PlanBaseSHA`, and `PlanTargets` if its repository changed), then triaged (`serve` runs `RouteStage`+`TriageStage` asynchronously via `ModelPool`; `tick` runs them synchronously), recording bounded `store.Run` entries (`"route"` whenever `RouteStage` runs across configured candidates, `"hydrate"` when unified post-route hydration runs Layer 2 MCP, and `"triage"` for triage workability/decline/failure) into `rec.Runs` and `rec.Total` without incrementing worker `Attempts` or active worker spend. Workable tickets move to `triaged` so optional pre-plan stages and `Plan` run modularly; triage can decline the ticket with a note on the ticket (`declined`, clearing `PlanBaseSHA` and `PlanTargets`). When a Jira ticket names no repository explicitly (`Repo` is empty) and carries no invalid `repo:` label, a configured `Router` ([planner](/modules/planner.md)) infers the target repository or repositories across `RouteRepos` (active, starred, configured or scheduled repositories in `token` mode, where `tickets.Jira.Repos` is narrowed to the same active set so unstarred shells are neither matched by generic Jira component names nor listed in unrouted ticket comments while `KnownRepos` still resolves explicit `repo:<name>` labels across every configured repository, or `RepoList` in `app` mode; an unreadable or malformed `github-app.json` fails `RouteRepos` closed rather than falling back to `app` mode), spawning `<key>-<repo>` records when several apply; if none can be inferred, it goes to `waiting` with a note saying how to name one ([tickets](/modules/tickets.md)) |
| `triaged` | When `ui_verify.reproduce_bugs` is enabled and triage flagged a `bugfix` with `needs_ui_repro: true` (and `Record.Repro` is not yet `reproduced` or `Skipped`), the orchestrator dispatches a worker `task.KindRepro` on the clean unpatched `base_branch` (`reproducing`) instead of calling the planner. Otherwise, a plan is written (and, when the planner implements `StageTargetGriller` or `Griller`, open questions with recommended defaults—and for `StageTargetGriller`, inspected `PlanBaseSHA`, verified `PlanTargets`, and optional `VerificationPlan`—are surfaced against the codebase, seeded with any preserved `PriorPlan`, `PriorTargets`, `Discussion`, and reproduced `BUG-REPRO` findings/screenshots on Q&A/`/replan` rounds without duplicating unchanged ticket text); `serve` runs `TargetPlanStage`/`GrillPlanStage`/`PlanStage` asynchronously via `ModelPool` (`tick` runs it synchronously) and records its bounded `"plan"` `store.Run` entry (including `/replan` turns) into `rec.Runs` and `rec.Total`, persisted whenever `Runs` or `Total` changes (`changed`). `applyPlanOutcome` atomically records `PlanBaseSHA`, `PlanTargets`, bounded `PriorPlan`, `PriorTicket` (`store.TicketSnapshot(rec.Ticket)`), and `PriorTargets` whenever a non-empty plan succeeds (replacing prior target hints on every replan); in async `stepTriagedAsync`, label-only or component-only ticket edits cancel any in-flight plan call and update `rec.Ticket` without moving back to `found` or incrementing `Replans`, whereas title, body, or repo edits (`requeueEditedTriaged`) clear `Kind`, `Risk`, `Plan`, `PlanBaseSHA`, `PlanTargets`, and `Questions` while keeping `(PriorPlan, PriorTicket, PriorTargets)` on same-repo edits, incrementing `Replans` (capped at `5`), and moving to `found` (clearing `PriorPlan`, `PriorTicket`, `PriorTargets`, and `Discussion` if the repository changed) |
| `reproducing` | The worker runs a pre-planning Maestro bug reproduction (`task.KindRepro`, task ID `<record-id>-repro`) against the clean unpatched `base_branch` (`BaseSHA`). If the ticket becomes ineligible or is edited while reproducing, the queued/running task is cancelled via `Queue.Cancel`—retaining `rec.Task` and `CancelPending` until the cancelled item and any `done/` report drain cleanly before closing or starting replacement work (`closed` or reset to `found`). When the worker reports back (`collect` → `applyRepro`, matching task issuance and rejecting stale or `KeepOutputs` artifacts), a `StageRepro` run with `ReproSeconds` and `ReproUsage` is recorded: `reproduced` saves the validated `repro.yaml`, observed summary, validated hex `BaseSHA`, and screenshot list on `Record.Repro` and returns to `triaged` so `Plan` runs with `BUG-REPRO` context and the subsequent coding task carries `ReproFlow`/`ReproScreenshots` for post-review Red→Green replay; `not_reproduced` moves to `waiting`, posts a single defused, text-only ticket comment (`publish.ReproNotReproducedNote`, noting that local screenshots/video remain on the owner's dashboard because binary media cannot be reliably scanned for secrets), and auto-retries only on owner comment, ticket edit, or attachment change (capped at `2` automatic attempts); `unverifiable` moves to `waiting` locally without commenting on the ticket; and `cancelled` moves to `waiting` recoverable immediately via `RetryRepro` or `SkipRepro`. While held or paused in `waiting`, the owner can force another run via **Retry repro** (`retry --id ID --repro`); while held, paused, or actively `reproducing`, the owner can bypass reproduction via **Plan without repro** (`retry --id ID --skip-repro`, retaining `CancelPending` until any running repro task drains) |
| `planned` | A checkpoint continuation (`rec.Resume`, moved to `planned` with `"continued by the owner"`) or plan-preserving clean retry (`rec.KeepPlan`, moved to `planned` by `Retry`) first rereads its ticket when it has one—closing the record if it no longer qualifies, or clearing `Resume`, `KeepPlan`, `UnverifiedCheckpoint`, `Task`, `Plan`, `PlanBaseSHA`, `PlanTargets`, `Questions`, `AskedAt`, and `AskedLocalAt` (and clearing `Discussion`, `PriorPlan`, `PriorTicket`, and `PriorTargets` if the repository changed) and sending it back to `found` (up to `maxReplans`, 5) if the ticket's title, body or normalized repository set (`Repo` and unspawned `Repos`) changed. For `rec.Resume`, `resumePlanned` re-verifies that the saved checkpoint still matches the record's current repository and ticket scope (`HasPatch`), and otherwise preserves `Plan`, `PlanBaseSHA`, `PlanTargets`, `Questions`, and `Discussion` without re-asking for approval or posting a duplicate pickup note, queuing the [task](/modules/task.md) (`queued`, clearing `PriorPlan`, `PriorTicket`, and `PriorTargets` once dispatched) with `Task.Resume: true` and `"handed to the worker, continuing from the last run's patch"`. For `rec.KeepPlan`, `resumePlanned` queues directly via `o.start` on a clean checkout (`Task.Resume: false`) preserving `Plan`, `PlanBaseSHA`, `PlanTargets`, `Questions`, and `Discussion` without re-asking for approval. Normal work that surfaced open questions (`rec.Questions`) or needs the owner's approval moves to `approval`, and `o.ask()` posts the request in the **same tick** (with any open questions and the draft plan, dropping them if over length, over `task.MaxQuestions = 10`, or credential-bearing, clearing `Plan`, `PlanBaseSHA`, `PlanTargets`, `Questions`, `PriorPlan`, `PriorTicket`, and `PriorTargets` if dropped); anything else becomes a task in the queue (`queued`, copying `PlanBaseSHA`, `PlanTargets`—never `PriorTargets`—cleaned `Questions`, reproduced `ReproFlow`/`ReproSummary`/`ReproScreenshots`, and `fitTaskContext`-bounded context onto `Task` and clearing `PriorPlan`, `PriorTicket`, and `PriorTargets`) |
| `approval` | Each pass reads the ticket again (`reread` and `applyMultiRepo` normalize both single-repo `Ticket.Repo` and multi-repo `Ticket.Repos` via `effectiveRepos`, enforcing `claimedByChild` consistently so switching a multi-repo ticket to a single child-owned repo closes the primary record instead of queueing duplicate work). One that stops qualifying is `closed`; an edit, or a change to its repository set, clears superseded `rec.Questions`, `rec.Plan`, `rec.PlanBaseSHA`, `rec.PlanTargets`, `rec.AskedAt`, and `rec.AskedLocalAt` for approval safety without appending a synthetic reply into `rec.Discussion` (clearing `rec.Discussion`, `PriorPlan`, `PriorTicket`, and `PriorTargets` only when `t.Repo != rec.Ticket.Repo` so same-repo edits keep the last completed `(PriorPlan, PriorTicket, PriorTargets)` set intact across back-to-back or cancelled mid-flight edits) and sends it back to `found`, to be triaged and planned again. A comment from the owner answering open questions (or `/replan` with optional feedback) appends the round to `rec.Discussion` (capping question text first so long questions never truncate the owner's reply within `maxDiscussionRound`), clears `Plan`, `PlanBaseSHA`, `PlanTargets`, `Questions`, `AskedAt`, and `AskedLocalAt` while keeping `(PriorPlan, PriorTicket, PriorTargets)`, and moves the record back to `triaged` to plan again (up to `maxReplans`, 5); an exact `/approve` (after a non-zero source-clock `AskedAt`) or local `ApprovedLocally` starts the task via `o.start` (`queued`, copying `PlanBaseSHA`, `PlanTargets`, cleaned approved `Questions`, and any reproduced `ReproFlow`/`ReproSummary`/`ReproScreenshots` onto `Task`, clearing `ApprovedLocally` only after `start` succeeds, and clearing `PriorPlan`, `PriorTicket`, and `PriorTargets`) |
| `queued` | The worker runs it (with `dispatch` stamping `Task.Issued = o.Now()` on each queued run). A task that left the queue without a result is queued again, within its limit |
| `verified` | For a resolve task whose pull request (`PR != 0`) is checked via `GitHub.State` before publishing, if it has already merged or closed, `Publish` is skipped and the record moves via `closePR` directly to `merged` or `closed` with its closing milestone note and courtesy `link` (transient `State` read errors go through `stepFailed`); if `Publish` still races with a merge or close (`flow.ErrPRNotOpen`), `Failures` clears and the record returns to `published` so the next pass reads and closes it. Otherwise the change is [published](/workflows/publish.md): the pull request opens, is linked on the ticket, and (for non-GitHub ticket sources) a milestone note announces the pull request URL |
| `published` | Each pass reads the pull request. Merged or closed queues a closing milestone note on the ticket and ends the record (`merged` or `closed`); review threads, failing CI checks, unedited top-level owner comments, settled merge conflicts, behind-base lifecycle gates, or an owner `/sync` comment that [resolve](/workflows/resolve.md) plans a round for becomes a fix or base-sync task (`fixing`, loading cached hydrated context unless `IsPureSync()`). Promotion is two-step: Draft pull requests spend zero CodeRabbit PR comments—once Draft CI checks and Gate A base sync settle, **Step 1 (`MarkReady` / `plan.MarkedReady`)** converts the draft to Ready for Review and logs a history remark quietly without asking CodeRabbit, requesting reviewers, or notifying the owner; on Ready, CodeRabbit is asked (`@coderabbitai review` per unreviewed non-clean-merge head unless `coderabbit_off`, plus once-per-PR `@coderabbitai verify` for `medium`/`high` risk when `coderabbit_verify` is enabled), and once checks and review settle, **Step 2 (`HandOffReview` / `plan.Promoted`)** requests the repository's configured reviewers, posts `ReadyNote`, queues the ticket ready-for-review note, and notifies the owner |
| `fixing` | Each pass runs courtesy `link` and checks `GitHub.State` when `PR != 0`. If the pull request merged or closed while the fix round was queued or running, `step` clears `Applied` and any pending `HandOff`, queues the closing milestone note, moves via `closePR` directly to `merged` or `closed`, and calls `Queue.Cancel(rec.Task.ID)` (dropping queued tasks and signalling active workers to stop). If `Queue.Cancel` fails, `CancelPending` is set and the error is surfaced on the pass without reopening the record or delaying the closing milestone; subsequent passes treat the record as non-idle (`!idle(rec)`) and check `Queue.Pending(rec.Task.ID)` to retry `Queue.Cancel` while the task remains pending or claimed until cancellation succeeds or the task leaves the queue. Any late `queue.Done` (`task.Cancelled` or already-written result) arriving for that settled `Fixing` task in `collect` (`settledFixing`) counts valid `result.json` usage (`o.count`), records `Applied`, and is acknowledged without reopening the terminal record. If `GitHub.State` fails transiently while the round is open or active, `step` falls through to normal `Queue.Pending`/`Queue.Finished`/`failFix` handling without cancelling or failing active work. Otherwise the worker runs the fix round, which is then published like the first change. A fix round lost from the queue counts as a failed one. One whose branch moved while it ran, as when someone pushed to it or updated it, goes back to `published`, so the pull request is read again: the round is planned again on its head as it is now, or, where the branch was deleted, GitHub has closed the pull request, and the record closes with it. It isn't counted as a failure, and the ticket's spend cap still bounds its runs |
| `waiting` | A person has it. With a pull request, merging or closing queues a closing milestone note on the ticket and ends the record (`merged` or `closed`), and the owner's next review starts a round again; without one, **Continue** (`retry --id ID --continue` or the page's button, gated by `Orchestrator.CanContinue` on the same `waiting`, no-PR, unpruned, `sameTaskScope` and `flow.Dirs.HasPatch` checks as `Orchestrator.Continue` ([flow](/modules/flow.md), [page](/modules/page.md)), with `<outputs>/<task>/out/` preserved across resumed remote execution errors or checkpoint rejections via `Done.KeepOutputs` ([queue](/modules/queue.md))) resumes from the last run's saved `change.patch` and approved plan (preserving `Questions` and `DiscussionRounds`) on a fresh budget; **Retry** (`retry --id ID` or the page's button) on an in-scope `waiting` record that already reached worker execution (`rec.Task.ID != ""` and `sameTaskScope`) keeps `Kind`, `Risk`, `Plan`, `Questions`, and `DiscussionRounds`, resets counters and `Resume` / `UnverifiedCheckpoint`, sets `KeepPlan: true`, and moves to `planned` (freshness-checked via `resumePlanned` before queuing a clean checkout without re-approval unless edited, while pre-execution `waiting` or `declined` records restart from `found`); and **Start over** (`retry --id ID --reset` or the page's button on `waiting` or `declined` records with `PR == 0`) invokes `Orchestrator.ClearState` (`flow.Dirs.ClearReset`, clearing plan logs and non-active task directories first and returning before deleting the active task's saved checkpoint and `attempts/` archives if cleanup fails) and, once cleanup succeeds, clears `Kind`, `Risk`, `Plan`, `Questions`, `DiscussionRounds` (via `ClearDiscussion()`), `AskedAt`, `AskedLocalAt`, `ApprovedLocally`, `Resume`, `KeepPlan`, `UnverifiedCheckpoint`, and `Task` back to `found`; if cleanup fails, `Reset` returns the error and leaves the record unchanged in `waiting` or `declined` (preserving the active checkpoint when plan-log or prior-task cleanup failed, while leaving the record recoverable via **Start over** or **Retry**). A ticket that waits only for its repo to be named returns to `found` automatically once the pass finds a repository named **or** sees its `Title` or `Body` edited (up to `maxReplans`, `5`) |
| `dropped` | Disconnected from its pull request by the owner (`drop`). Passes never plan rounds or touch the pull request on GitHub, and intake never takes its ticket again; each pass only checks whether the pull request merged or closed (moving it to `merged` or `closed`), while its runs, files and pull request record stay in place so `adopt` can reconnect it |
| `merged`, `closed`, `declined` | Finished. `merged`, `declined`, and PR-backed `closed` records never re-enter intake (`closed` records with `PR == 0` and empty `Notes` re-enter `found` only if the ticket qualifies again on a future poll, is not gated by `SuppressRepickup`, and has no pending/claimed task, unacknowledged queue report, or unsettled `CancelPending` from a prior attempt). If `CancelPending` is set on a `merged` or `closed` record, each pass checks `Queue.Pending` (and `Queue.Finished` for pre-PR `closed` records), retries `Queue.Cancel` while queued, and for settled pre-PR `closed` records runs `Orchestrator.ClearState` (`flow.Dirs.ClearReset`) before clearing `CancelPending` and allowing `intake` to reopen the ticket |

Worker outcomes:

| Outcome | A new task | A fix round |
|---|---|---|
| `ready_for_pr` | `verified` (then `published` for PR tasks, `merged` directly for branch-only `no_pr` schedules, or `waiting` after publishing when bypassed blocking CLI findings or modified review-held files hold the draft) | `verified` (or `waiting` after publishing when bypassed blocking CLI findings or modified review-held files hold the pull request) |
| `unreviewed` | `verified`, then `merged` for `no_pr` schedules (noting unreviewed in reason) or published as a held draft PR for the owner (`waiting`, a combined open-and-waiting note on non-GitHub tickets or handoff note beside `GitHub.Link` on GitHub Issues, appending `Published.Protected` when review-held files changed too) | `verified`, so publishing pushes the fix, hands the pull request to the owner (a draft kept one, or converted back to a draft when review-held files changed), and posts a handoff note on the ticket |
| `needs_human` | a note on the ticket, then `waiting` | `verified`, so publishing hands the pull request to the owner with the agent's notes and posts a handoff note on the ticket |
| `failed` | held in `queued` behind `RetryBackoff` (`30s`, `2m` via `RetryAfter`) and queued again via `dispatch` (which stamps `Task.Issued = o.Now()`), up to `max_attempts` (3), auto-resuming (`Task.Resume: true`, tracking `UnverifiedCheckpoint: !res.PatchVerified`) whenever `HasPatch` and `sameTaskScope` match a saved checkpoint and—for an unresumed attempt—the saved checkpoint result has `Patch != ""` newer than `Task.Issued` (`FinishedAt` and any non-zero `StartedAt` not before `Task.Issued`). Pre-check infrastructure failures (`task.IsPreCheckInfraFailure`: failures that produce no result such as worker lock timeouts, zero-round runner/setup errors, or final rounds with no checks/review run due to `agent:` / `agent run untrusted:` / `agent failed to run` / `continuation failed` process/stall failures—with saved-patch errors in `reason` or `res.Reason` always taking precedence and never classified as pre-check failures) do not count as bad-patch strikes and preserve `Task.Resume: true` and `UnverifiedCheckpoint` across automatic retries. When a resumed run hits a non-transient second unverified failure (`unverifiedSecondFail`) or fails to apply the saved checkpoint (`applySeedFailed`), the orchestrator pauses the record in `waiting` with a ticket note keeping `out/change.patch` intact for manual Continue, Retry, or Reset rather than silently restarting from `main`; past `max_attempts`, a note and `waiting`. Counted worker runs also persist `store.Run.Mode` (`implementing`, `continue`, or `fix round K`) | counted on the pull request's head (or `(head_sha, base_sha)` sync pair), then `published` behind `RetryBackoff` (`RetryAfter`) to plan the round again; the third failure hands the pull request off and posts a handoff note on the ticket |
| `cancelled` | `waiting`, not counted as a failure: the owner paused it, before it ran or while it ran ([queue](/modules/queue.md)) | the pull request is handed to the owner (`"The owner paused fix round N."`, moving to `waiting` without queueing a ticket comment), so it isn't planned straight back: their review or unedited PR comment starts it again |

*Why `retry` is explicit:* a ticket's update time can't tell the owner's
edit from the agent's own comment, so restarting on a change could loop.
A ticket waiting for its repo to be named is the one exception: whether it
names one is decided by its labels and components, which the agent's own
note doesn't change, so going on when it does can't loop. Its note goes
once, and the owner is told once, as for any record that comes to
`waiting`.

## Adopting and dropping a pull request

**Adopting (`adopt`).** From the page's **Adopt a pull request** form or
with `agy-orchestrator adopt OWNER/REPO#N|URL|ID`, the owner hands an open
pull request on GitHub to the orchestrator, or reconnects a `dropped`
record:
- **Repository:** `<owner>/<repo>` must match a configured or installed
  repository's `full_name` or `clone_url` (against `github.com` or the bound
  account's `web` host), without regard to case; otherwise adoption refuses
  and says to check that the GitHub App is installed on `<owner>/<repo>`.
  A full pull request URL (`https://.../OWNER/REPO/pull/N`) also pins the
  requested canonical origin (`scheme://host[:port]`) and only matches a
  configured repository whose bound account `web` origin (or clone URL origin
  when `AccountWeb` is unset) agrees; hostless `OWNER/REPO#N` matches by
  `<owner>/<repo>` without restricting the host and then uses the matched
  repository's origin.
- **No duplicate record:** if an active (non-`dropped`, non-final) record
  already tracks that repo alias, pull request number, repository identity
  (`OWNER/REPO`), and origin, adoption refuses and names it. If a `dropped`
  record already tracks that same pull request—matching repo alias, pull
  request number, stored `PRURL` / key repository identity, and origin
  (enforced strictly for PR URLs and whenever the candidate record pins a
  `PRURL` or `Account`, while still allowing unpinned legacy records on
  hostless `OWNER/REPO#N`)—whether it came from Jira, a GitHub issue, or an
  earlier adoption, adopting reconnects that record instead of making a second
  one. Re-adopting a `dropped` record by record ID also checks that its stored
  `PRURL` / key repository identity and pinned origin match the repo alias's
  current binding, refusing when the alias was rebound to another repository or
  origin. Records from another origin or a different repository formerly bound
  to the same alias are never reused; a new adoption whose default record ID
  collides with another origin's record allocates an origin-qualified ID.
- **Pull request gates:** the pull request is read from GitHub as the
  owner ([resolve](/workflows/resolve.md)). It must be open, not from a
  fork, and either opened by the owner's account (`User`) or reconnecting a
  record whose pull request the agent opened; it must not carry the cap
  label (`needs-human`); and its head branch must be a valid git branch name
  that is not `main`, `master`, the pull request's base branch, or the repo
  config's `base_branch`.
- **Takeover:** `flow.Adopt` records the pull request in its identity-scoped
  checkpoint (`prs/<repo>-<hash>-<N>.json`, or matching legacy
  `prs/<repo>-<N>.json`) with `Adopted: true`, `Origin`, `FullName`, and
  `Branch` set to its head branch, puts the `agent-authored` label on the
  pull request, and posts a takeover comment tagged with the agent's marker
  ([flow](/modules/flow.md), [publish package](/modules/publish.md)). A newly
  adopted pull request gets a `published` record with source
  `github-pr:<repo>` and key `<owner>/<repo>#<N>`; a reconnected `dropped`
  record moves back to `published`, keeping its ID, ticket, runs and Teams
  thread.

**Pausing a record (`pause ID`).** From a row's **Pause** button (`ActionPauseRecord`)
or `agy-orchestrator pause ID`, the owner stops active work on a `found`,
`triaged`, `queued` (`KindNew`), or `fixing` (`KindResolve`) record without
removing its `AGY` label or deleting local state. Model calls in `ModelPool`
cancel and move to `waiting` (`"paused by the owner"`). A `queued` record
sitting in `RetryAfter` cooldown with no pending or finished queue task moves
directly to `waiting` (`"the owner paused it before its next retry"`) without
touching the queue; an actively queued or claimed task calls `Queue.Cancel`,
records a `Remark`, and stays in `queued` or `fixing` until `collect` receives
the worker's `cancelled` report (moving `KindNew` to `waiting` with checkpoints
preserved for **Continue** / **Retry** / **Start over**, or handing a paused
fix round to the owner with `"The owner paused fix round N."`). Records without
active model or worker work are refused. `cancel`, `drop`, and `pause` resolve
targets by record ID, case-insensitive ticket key, `OWNER/REPO#N`, or GitHub PR
URL (where a PR URL requires a matching PR identity and origin—preferring the
stored `PRURL` over alias fallback and never resolving to an issue-only record
with `PR == 0`).

**Cancelling a pre-PR ticket (`cancel ID`).** From a pre-PR row's **Cancel**
button (`ActionCancel`, `Row.Can("cancel")`) or `agy-orchestrator cancel ID`,
the owner aborts any non-final, non-`dropped` pre-PR record (`PR == 0`);
records that already have `PR > 0` are refused with a pointer to `drop`:
- **Open-PR race guard:** when `Task.Kind == task.KindNew`, `!NoPR`, and
  `Task.ID != ""`, `Orchestrator.Cancel` first checks publisher state via
  `PublishedPR` (refusing on `verified` if GitHub is unconfigured). If an open
  pull request `#N` already exists from that publish run, `Cancel` persists
  `rec.PR` and `rec.PRURL`, leaves the trigger label intact, and refuses with
  `"already opened pull request #N; use drop to disconnect it"`.
- **Unlabeling and draining:** for ticket-backed records (`!IsSchedule` and not
  `github-pr`), `Orchestrator.Cancel` resolves the matching [ticket source](/modules/tickets.md)
  and checks `hasActiveSibling` before persisting `CancelPending = true` and
  `UnlabelPending` (`"repo"` when an active sibling shares the source and key,
  or `"trigger"` when no active sibling remains). If an active sibling exists,
  it calls `UnlabelRepo(ctx, key, repo)` to remove only `repo:<repo>` and rereads
  the ticket to check remaining routing (setting `SuppressRepickup` when unread,
  absent with nothing removed, or still routing to that repository—such as via
  Jira components or unrouted fallback—so active siblings keep `AGY` and other
  `repo:<other>` labels stay routable while the cancelled repository stays
  closed, and clearing `SuppressRepickup` on a repeated cancel if the ticket still
  reads back without routing to that repository; the owner message states that
  suppression clears either when `repo:<repo>` is re-added or when a healthy
  scan no longer finds the ticket); otherwise it calls `Unlabel(ctx, key)` to
  remove the live trigger label (`tickets.TriggerLabel` on the source when
  available, rather than startup `Orchestrator.Label`). If label removal fails,
  `CancelPending` and `UnlabelPending` roll back only when
  `tickets.UnlabelRejectedBeforeChange(err)` establishes the write was rejected
  before any remote change; on unknown-outcome errors (such as `5xx`, `408`,
  transport failures, or partial multi-label deletes), `CancelPending` and
  `UnlabelPending` stay persisted on ticket-backed records so `step` blocks
  publication and `Reset` refuses until `Cancel` retries and confirms label
  removal complete. It then cancels any queued or running worker task
  (`os.ErrNotExist` ignored) and active model work.
- **Local state cleanup (`ClearState`) and closing:** when no queued/claimed
  task or unacknowledged `done/` report remains (`!cancelPending`), `Cancel`
  invokes `Orchestrator.ClearState(rec)` (`flow.Dirs.ClearReset`) before
  clearing `rec.Task` to delete worker outputs (`out/`), archived attempts,
  plan logs, and cached context while keeping `records/<ID>.json` (history and
  `Total` usage) intact (returning the error and keeping `CancelPending`/
  `UnlabelPending` blocking publication if cleanup fails). If a cancelled task
  is still draining (`CancelPending == true`), `Cancel` closes the record to
  `closed` (`"cancelled by the owner"`) with `CancelPending: true`, blocking
  `intake`/`spawnRepoRecord` via `hasPendingCancelledTask` until `collect`
  acknowledges the finished report and `cancelSettledTask` runs `ClearState`
  before clearing `CancelPending`. Re-adding `AGY` (or `repo:<repo>`) after
  settlement reopens the record cleanly. `agy-orchestrator cancel ID` wires
  configured ticket sources (including Jira), GitHub `PublishedPR`, and
  `ClearState` when running offline while the orchestrator is stopped.

**Dropping a pull request (`drop ID`).** From an open-PR row's **Drop** button
(`ActionDrop`, `Row.Can("drop")`) or `agy-orchestrator drop ID`, the owner
disconnects any non-final, non-`dropped` record with an open pull request
(`PR > 0`, including `published`, `waiting`, `fixing`, and resolve `verified`,
also checking `PublishedPR` on `KindNew` when `PR == 0`). Pre-PR records
(`PR == 0`) are refused with a pointer to `cancel`, and `Final()` / `dropped`
records are refused. Any queued or claimed fix round is cancelled in the queue
(`Pending` + `Cancel`, skipping `Finished` reads on `done/`, with
`os.ErrNotExist` ignored), pending notes and handoffs are cleared along with
`CancelPending` and `UnlabelPending`, the record moves to `dropped`, and a
best-effort disconnect comment is posted on GitHub. Passes only watch whether
the pull request merged or closed, intake never takes its ticket again, and the
PR, `agy/<KEY>` branch, JSON record, runs, files, and `AGY` label stay in place
so `adopt` can reconnect it.

## Scheduled prompts

`schedules` in `orchestrator.json` (configured from the page's **Scheduled
prompts** panel or with `agy-orchestrator schedule`) runs recurring or
one-shot prompts without a Jira or GitHub ticket:
- **Wake-aware anti-stacking:** schedules are read on every pass. A schedule
  never spawns a new record while any earlier record for that schedule (`source:
  "schedule:<id>"`) is still active (not `merged`, `closed`, `declined` or
  `dropped`), and its deterministic current-window slot key
  (`SCHED-<id>-<YYYYMMDD>` for `daily` and `weekly` once local time has reached
  `at`, `SCHED-<id>-<YYYYMMDD>-<HH>` for `1h`, `3h`, `6h`, and `12h` in local
  time with `HH` floored to a multiple of the interval—`00..23`, `00`/`03`..`21`,
  `00`/`06`/`12`/`18`, and `00`/`12`—or `SCHED-<id>-1` for `once`) runs at most
  once per window even if the Mac wakes after days of sleep. A `once` schedule
  automatically sets `off: true` once queued; **Run now** on the page or
  `schedule run ID` queues the next `SCHED-<id>-<seq>` if none is active.
- **Direct to queue:** because the owner wrote the prompt in
  `orchestrator.json`, a scheduled record skips triage, planning and
  `/approve`, moving straight from `found` to `queued`. If the worker reports
  `needs_human` (such as an empty diff when a migration is complete), the
  record moves to `waiting` and notifies the owner without retrying 3 times.
- **Pull request (`pr: true`) vs. branch-only (`pr: false`):** with `pr: true`,
  the run follows the standard pull request flow on `agy/SCHED-<id>-<slot>`.
  With `pr: false` (`NoPR: true`), the persistent target branch on GitHub is
  `agy/sched-<id>`: when `agy/sched-<id>` already exists on the remote, the
  task's `base_ref` is `agy/sched-<id>` so each run builds on the previous
  run's verified commit; otherwise `base_ref` is the repo's `base_branch` to
  seed `agy/sched-<id>`. `flow.Publish` pushes the verified commit to
  `agy/sched-<id>` without opening a pull request, and the record finishes as
  `merged`.

## The worker side

The [worker](/modules/worker.md) runs up to `max_concurrent` / `--concurrency`
tasks (`1..8`, `3` by default) in parallel across isolated worker slots, each
exactly as [run](/workflows/run.md) does, behind per-task and per-slot locks,
and reports each outcome. Before any slot claims, it puts back any task a
previous worker claimed but never finished. An interrupted task goes back the
same way. `agy-worker serve` runs it behind the same credential guard as `run`.

**In the orchestrator,** with `serve --shared-user`:
- **The warning:** the orchestrator holds the login, so it has no guard to
  pass. The flag is its opt-in, and it warns at every start, naming the
  credential the checks can read.
- **Where tasks run:** the worker's state root is `--outputs`, where the
  passes read results. Its checkouts go under `--work` (`~/.agy-sdlc/work/slot-1`
  .. `slot-<N>` by default), the one tree agy may write. So a work root that is,
  holds or sits inside the orchestrator's state or the queue is refused, as is
  one that holds the orchestrator's config, the App config or the login, with
  paths compared by what they name ([Security](/standards/security.md)).
  Worker concurrency comes from `"max_concurrent"` in `orchestrator.json` (`3`
  by default, `1..8`), overridden by `--concurrency` when given (and persisted
  in the `launchd` plist by `start`). `max_concurrent` / `--concurrency` is
  accepted on all `serve` and `start` runs (with or without `--shared-user`): it
  bounds the orchestrator's asynchronous `ModelPool` (`Route`, `Triage`,
  `GrillPlan`/`Plan`) in all modes, and in `--shared-user` mode independently
  bounds `worker.Worker`'s coding task slots so long coding tasks never starve
  routing, triage, and planning. `--sandbox` and `--keep-checkout` match the
  worker's flags, and `--work`, `--sandbox`, and `--keep-checkout` are refused
  without `--shared-user`.
- **One worker at a time:** it takes the `worker` lock that
  `agy-worker serve` takes, so with the default directories the two refuse
  each other. `--worker-socket` is refused beside it.
- **Passes and tasks:** each pass wakes the worker, so a task it queued
  starts at once, and each report starts a pass sooner, to collect it. The
  worker's lines go to the same log as the passes', marked `worker:`, each
  on one line with every control character dropped, line breaks too, since
  a task's reason can quote the agent.
- **Stopping:** a worker whose queue keeps failing stops `serve`, which
  exits 1. Stopping `serve` stops the task it is running, whether by
  Ctrl-C, SIGTERM, the page's **Stop** or closing its terminal, unless
  nohup keeps it running then. The task's programs are killed, and it goes
  back to the queue to start over. A crash ends `serve` without that, and
  leaves the task's programs running.
- **A task can't run forever:** one claimed 3 times without a report is
  reported failed by the queue, which counts as one of its attempts. Stops
  count too, since a check runs as the owner and could stop `serve` itself,
  every time.

## What it holds

| Thing | Where |
|---|---|
| The task table | `~/.agy-sdlc/orchestrator/table/`, one [record](/modules/store.md) per ticket, with every state change and its reason |
| The owner's GitHub login | `~/.agy-sdlc/secrets/github-user.json`, from `login` ([githubauth](/modules/githubauth.md)) |
| Its publish records and planned rounds | `~/.agy-sdlc/orchestrator/published/` and `tasks/`, the orchestrator's own state (`--state`) |
| The worker's results | `~/.agy-sdlc/state/`, read and never trusted (`--outputs`); with `--shared-user`, its own worker's state root |
| Checkouts, with `--shared-user` | `~/.agy-sdlc/work/` (`--work`) |
| The queue | `~/.agy-sdlc/queue/`, holding `pending/`, `claimed/` and `done/` |
| Its config | `~/.agy-sdlc/orchestrator.json` ([Machine setup](/tooling/machine-setup.md)) |
| Locks | `orchestrator`, so only one runs; with `--shared-user`, the worker's as well, under `--outputs` |
| The page's link | `~/.agy-sdlc/orchestrator/page.url`, mode 600, while the page is up, with a key made afresh each run |
| The pause | `~/.agy-sdlc/queue/paused`, while there is one |
| Under launchd | `~/Library/LaunchAgents/agy-sdlc.orchestrator.plist`, and its log, `~/.agy-sdlc/logs/orchestrator.log` |

## Pruning

Once a day, a pass clears the files of records that finished, merged,
closed or declined, `prune_days` ago, 14 when the config doesn't say, and 0
for never ([flow](/modules/flow.md)). That is each of their tasks' state, outputs, and archived passes, plan logs
(`plans/<id>*`), cached hydrated context (`context/<lower(id)>/`), the
publisher's records and planned rounds, and the pull request's resolver record. The record stays, marked pruned, so a finished
ticket never starts again, and its history, its runs' figures and its
usage total stay with it ([usage](/modules/usage.md)). A record with a
note or handoff still to send waits until it is sent, since sending it may
need what pruning clears, and each is marked as the table holds it, not as
the pass does. *Why:* a run's
outputs, its git directory among them, are kept for publishing and the
page, and a finished record's would otherwise stay for good. The worker
clears the checkouts crashed runs left as it starts
([worker](/modules/worker.md)).

## Choosing the model

The orchestrator picks the model agy runs each task on, as it queues the
task, and the task carries it to the worker. The most specific choice wins:
1. **The owner's pick for the ticket,** on its page or with `model pick ID
   MODEL`. Every run of the ticket from the next one uses it, fix rounds
   too, until they pick another, or `auto` lets the rules choose again.
2. **The first rule its triage fits,** from `agent_model.rules` in the
   orchestrator config: a kind, a risk or both, which a rule may narrow to
   one repo, such as `feature high = gemini-4-argon` or `docs
   repo:agy-sdlc = gemini-3.8-flash-low`. Without triage, no rule fits.
3. **The repo config's `model`** ([repoconfig](/modules/repoconfig.md)).
4. **`agent_model.default`.**
5. **The built-in `gemini-helium-high`.**

For headless `agy` multi-repo routing (`ChooseRoute`), routing runs before any
single repository is chosen, so it never consults `repos[0].Model`:
1. **The owner's pick for the ticket** (`rec.Model`).
2. **`agent_model.route`** in the orchestrator config.
3. **`agent_model.default`**.
4. **The built-in `gemini-helium-high`** (`task.DefaultRouteModel`).

For headless `agy` triage (`ChooseTriage`), the most specific choice wins in
this order:
1. **The owner's pick for the ticket** (`rec.Model`).
2. **`agent_model.triage`** in the orchestrator config.
3. **`agent_model.plan`** in the orchestrator config.
4. **The repo config's `model`**.
5. **`agent_model.default`**.
6. **The built-in `gemini-4-neon-high`** (`task.DefaultTriageModel`).

For headless `agy` planning (`ChoosePlan`), before or apart from implementation
rules, the most specific choice wins in this order:
1. **The owner's pick for the ticket** (`rec.Model`).
2. **`agent_model.plan`** in the orchestrator config.
3. **The repo config's `model`**.
4. **`agent_model.default`**.
5. **The built-in `gemini-4-neon-high`** (`task.DefaultPlanModel`).

For headless context hydration (`ChooseHydrator`), `agent_model.hydrator` is
used when set, falling back to built-in `gemini-helium-high`.

`model set` (`--default`, `--route`, `--triage`, `--plan`, `--hydrator`,
`--verify`, `--rule`, `--no-rules`) and the page's Agent models form change the
default (implement), route, triage, plan, hydrator, and verify models and the
rules, and `model list`, like the page's models list, shows what agy can
run, by asking it ([agy](/modules/agy.md)). The config is read as each step or
task runs, so a change holds from the next one, with no restart, and a
config that can't be read holds the task back for a pass, as a repo
config does. Each run on a record's page says why it got its model.
*Why:* the owner runs a fast model and a strong one, and may want dedicated
models for routing, triage, and planning while keeping implementation on the
default or rule-matched model.

A ticket can talk triage into any kind and risk ([planner](/modules/planner.md)),
and so into a rule's model. So a rule chooses cost and quality, never
safety: the checks, the review and the ticket's spend cap hold whichever
model runs.

## Triage, plans and approval

```mermaid
sequenceDiagram
    participant T as Ticket Source (GitHub / Jira)
    participant O as Orchestrator (Tick)
    participant M as ModelPool + planner.Agy + Hydrator
    participant H as Owner

    T->>O: Ticket assigned to owner + AGY
    O->>M: Route (zero-checkout bare-mirror REPO-SUMMARIES + REPO-FILES, NoTools)
    M->>M: Unified HydrateAll (L1 Native + L2 MCP) in read-only checkout
    M->>O: Triage (workable, kind, risk) -> Triaged
    M->>O: TargetPlanStage / GrillPlan (plan + open questions + PlanTargets)
    O->>T: Same-tick ask() posts QuestionsPlanNote (records source-clock AskedAt)
    alt Owner answers open questions or posts /replan
        H->>T: Reply / /replan comment (after AskedAt)
        T->>O: Stage & append Record.DiscussionRounds (max 25 rounds / max 5 replans)
        O->>M: Fresh GrillPlan with unified CONTEXT (Kind: discussion) & PRIOR-PLAN
        M->>O: Updated plan / remaining questions
        O->>T: Re-post approval request
    else Owner edits ticket title or body
        H->>T: Edit ticket
        T->>O: Clear Questions/Plan/AskedAt, return to found (max 5 replans)
    else Owner approves
        H->>T: Exact /approve (or CLI/page approve)
        O->>O: Queue Task (Plan + PlanTargets + APPROVED-DEFAULTS + Context)
    end
```

With `serve --shared-user` (or `models` in the config), [planner](/modules/planner.md)
judges each ticket: whether it is workable, its kind and risk, and a reason.
Planning then writes a short plan for the change.
- **With `serve --shared-user`:** `serve` unconditionally wires `planner.Agy`
  (with `StageModelWhy` dispatching `ChooseRoute` / `ChooseTriage` /
  `ChoosePlan`, `RouteMeta` backed by cached bare mirrors, and shared-checkout
  `Hydrator.HydrateAll`) as both `Triager` and `Planner`, superseding any
  `models` block in `orchestrator.json`. For multi-repo `RouteStage`, when
  every candidate repo has a cached bare mirror, `planner.Agy` routes with zero
  checkouts and `agy.NoToolsSettings()` from `REPO-SUMMARIES` and `REPO-FILES`
  (falling back to read-only checkouts if any candidate lacks a mirror). For
  triage and planning, `planner.Agy` updates the cached repo copy from the
  remote (serializing on `copy-<name>`), checks out the target repo's
  `base_branch` into a private, read-only temporary checkout under
  `<outputs>/plans/<tmp>/work` (outside `--work`), and runs headless `agy` with
  `ReadOnlySettings()` (or `ReadOnlySettingsWithDirs` when staged hydrated
  attachments exist) on the stage's model, so routing, hydration, triage and
  planning inspect the actual codebase and instruction files concurrently
  without waiting on or touching active worker slots. `Triage` and `Plan`
  always run as separate modular stages (`found` runs `TriageStage` -> `triaged`
  or `declined`, and `triaged` runs `TargetPlanStage` / `GrillPlan` ->
  `planned`, reusing the cached hydration bundle via `MCPFingerprint` so
  unchanged tickets fast-skip MCP hydration and allowing optional pre-plan
  stages between triage and planning). Q&A replies and
  `/replan` comments also run `TargetPlanStage` / `GrillPlan` directly in
  `triaged`. Incremental delta replans run in a fresh checkout and fresh `agy`
  session seeded with randomly fenced `PRIOR-PLAN` (plus compact line-level
  `TICKET-DIFF`, or bounded `PRIOR-TICKET` when smaller, on ticket edits) so
  replans stay grounded in current `HEAD` without re-surveying unchanged packages.
- **Without `--shared-user`, with `models` in the config:** `planner.Agents` runs triage on the fast ADK
  model (ticket-only) and planning on the strong one, two-stage, with fallback
  post-route `Orchestrator.Hydrate`.
- **Without `--shared-user` or `models`:** every ticket is taken as workable
  and goes to the agent as written.
- **A declined ticket** gets a note saying why.
- **The plan** goes to the agent with the task, fenced as a suggestion
  ([run](/workflows/run.md)).

**Approval and open questions.** Work that surfaced open questions during the
`grill-me` planning check (`rec.Questions`) always waits in `approval`, even
when the ticket's `kind:risk` is in `approval.skip`,
after posting the numbered open questions (each with a recommended default
assumption) alongside the draft plan on the ticket (`publish.QuestionsPlanNote`).
Work with no open questions that requires approval also waits in `approval`,
after a request on the ticket that explicitly notes `Open questions: none (0
open questions).` and quotes the plan.
- **What is approved is what runs.** The request quotes the whole plan (and any
  open questions), and the agent gets exactly that plan. A plan or question list
  that can't be shown whole, because it is too long or looks like it holds a
  credential, is dropped, the request says so, and the agent works from the
  ticket alone. Every pass reads the ticket again, and an edit plans again and
  asks again, so the ticket that runs is the one the owner last saw.
- **What counts:** a new comment from the owner that says `/approve` and
  nothing else, made after a non-zero `AskedAt` recorded by the ticket system's
  own clock, starts execution immediately (carrying any approved open questions
  and recommended defaults onto `Task.Questions` for the worker brief). When
  the ticket source omits a comment timestamp, `AskedAt` stays zero and
  `AskedLocalAt` marks the request posted so local CLI/page approval works via
  `HasAsked()` / `ApprovalStamp()` while ticket-comment responses are refused
  to prevent local clock skew from authorizing stale comments. When the record
  has open questions (`rec.Questions`) and a non-zero `AskedAt`,
  any other non-empty comment from the owner after `AskedAt` (excluding the
  agent's own notes and malformed `/approve` or `/replan` comments) is recorded
  in `rec.DiscussionRounds` (scrubbed separately for questions and reply, capped
  at `1 MiB` raw, staged losslessly as an immutable fenced file via
  `Orchestrator.StageDiscussion` without touching `bundle.json`, carrying a
  `4 KiB` inline preview in `Reply`, captured comment IDs in `CommentIDs`, and
  a monotonic `DiscussionRev` guard), clears
  `Questions`, `AskedAt`, and `AskedLocalAt`, increments `Replans` (up to
  `maxReplans`, 5), and sends the record
  back to `triaged` so `GrillPlan` runs a fresh `agy` session with the answers.
  Whether or not open questions exist, an owner comment starting with `/replan`
  (with optional feedback) appends a `DiscussionRound` and sends
  the record back to `triaged` the same way; `--reset` / **Start over** clears
  `Questions`, `Plan`, and calls `ClearDiscussion()` (advancing `DiscussionRev`). A
  quote of `/approve`, an example in code, a comment someone else edited, and on
  GitHub any edited comment or one an app posted for the owner, don't count
  ([tickets](/modules/tickets.md)). An approval never carries over to a later
  request.
- **At the command line:** `agy-orchestrator approve --id KW-12` approves
  the plan in the posted request (gated by `HasAsked()`, with the page's stale
  plan token checked against `ApprovalStamp()`): at once with the orchestrator
  stopped, or, while it runs, as a request it takes up between passes, like the
  page's buttons. The next pass makes the same checks first, and clears
  `ApprovedLocally` only after `start` succeeds so transient start errors retry
  without losing the owner's local approval.
- **What needs it:** every ticket waits for the owner's approval before
  execution (`serve --shared-user` and `models` alike), even when `grill-me`
  found 0 open questions. `approval.skip` lists `kind:risk` pairs, such as
  `docs:low`, that go ahead unasked, and is empty unless set. *Why:* human
  approval ensures the owner and the agent align on the plan prior to execution,
  and the kind and risk come from a model that reads the ticket, so any `skip`
  entry trusts whoever can write the tickets.
