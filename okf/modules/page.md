---
type: Package
title: page
description: The orchestrator's loopback Web UI, covering the Work board, Archive, Usage, live modular workflow diagram and run details, Setup parity, keyboard/screen-reader accessibility, and ephemeral-key security.
tags: [page, status, actions, local, security]
resource: internal/orchestrator/page
sensitivity: internal
bundle: agy-sdlc
status: draft
generated: { by: human:jkjamies, at: 2026-11-09T20:30:00Z }
verified:
  - { by: human:jkjamies, at: 2026-11-11T20:10:00Z }
  - { by: agent:antigravity, at: 2026-11-12T16:10:00Z }
  - { by: agent:cursor, at: 2026-11-13T14:48:00Z }
  - { by: agent:antigravity, at: 2026-11-14T02:30:00Z }
  - { by: agent:antigravity, at: 2026-11-16T15:52:00Z }
---

# page

`internal/orchestrator/page` is the page `agy-orchestrator serve --page` offers, and
`agy-orchestrator start` opens ([orchestrate](/workflows/orchestrate.md)). It
keeps no state of its own: it reads the [task table](/modules/store.md), the
[queue](/modules/queue.md) and, for what a run left, the worker's outputs,
and hands each action to `serve`.

Its files are organized by view and concern without changing package boundaries:
`page.go` handles routing, security guards, board collection, and record lookup,
`archive.go` handles finished-record filtering and pagination helpers, `row.go`
builds `Row` view models, identity resolution, and live progress overlays,
`format.go` holds formatting and sanitization helpers, `setup.go` and
`setup_state.go` hold setup request bounds, Jira preview projection, and
sanitized setup state types,
`left.go`/`left_format.go`/`left_live.go`/`left_history.go`/`left_diff.go`
build run outputs, live progress, round histories, and patch diffs,
`addressing.go` builds stacked addressing row views with deterministic hashed
disclosure keys,
`workflow.go`/`workflow_stages.go`/`workflow_hydrator.go`/`workflow_verifier.go`/`workflow_worker.go`/`workflow_cycles.go`
derive the semantic workflow graph, `api.go`/`api_board.go`/`api_record.go`/`api_verify.go`/`api_repro.go`/`api_setup.go`/`api_setup_types.go`/`api_events.go`
expose the loopback JSON, confined verification/reproduction-media, and Server-Sent Events (SSE) API under `/<key>/api/*`,
and `spa.go` embeds the TypeScript SPA built from `web/` into `dist/`
(`//go:embed all:dist`, served at `/<key>/` and `/<key>/assets/*`, redirecting
legacy `/<key>/v2*` paths to `/<key>/*`). Legacy server-rendered Go HTML
templates, CSS files, and `page.ts`/`page.js` have been retired.

## What it shows

- **Needs you:** records waiting for approval, records handed to a
  person, and records dropped from `waiting`, each with why. On an `approval`
  row that already has a plan or open questions (`Row.HasPlan()`), a **View
  plan** link (`/record/<ID>#plan`) sits beside **Approve the plan** and
  **Ticket** on the list row and jumps straight to `#plan` on the record page.
- **Working:** every record on its way. `Row.DisplayState()` and
  `Row.DisplayStateClass()` present honest live display badges without mutating
  persisted `store.Record.State` or `History` timeline entries (`queued` with
  a running or live unclaimed task displays `running` with class `running` and
  omits redundant muted `running` text on Work rows; `reproducing` displays
  `reproducing` with class `reproducing` while a pre-planning Maestro bug
  reproduction task runs or waits in the queue; `fixing` displays `fixing`;
  unpaused `found` and `triaged` while `(ModelActive || LiveActive) && Spinning
  && !ModelWaiting` (requiring `PlanProgress` or `ModelInFlight`) display
  `triaging` and `planning` with class `running`; `planned`, `verified`,
  free-capacity `found`/`triaged` handoffs without active model work, and
  paused or waiting rows display their underlying state with `in progress`,
  `waiting, N in line`, or `waiting for model`). Records waiting in automatic
  retry cooldown (`Row.RetryIn` via `RetryCooldown(now, RetryAfter)`) show
  `retrying in <d>` without reading stale `Progress` snapshots (`queued`
  cooldowns keep **Pause** and **Cancel** available). When live worker (`Dirs.Progress`) or planning
  (`Dirs.PlanProgress`) progress exists, the row replaces the static handoff
  reason with the compact live summary (round, phase, step/check/review detail,
  and elapsed/ceiling indicator) and exposes a **Live** link to `/record/<ID>/left`.
- **Open pull requests,** each linked, displaying live ball-in-court
  human-review status pills from `Record.PRReview` via `Row.DisplayState()` and
  `Row.DisplayStateClass()` (`ready to merge` / `ready-to-merge` using `--st-done`,
  `changes requested` / `changes-requested` using `--st-fail`,
  `N unbacked thread(s)` / `unbacked-threads` and `new comment` / `new-comment`
  using `--st-need`, `waiting for review` / `waiting-review` using `--brand-ink`,
  `draft` / `draft` using `--muted`, falling back to `published` when `PRReview`
  is absent, and keeping `waiting` rows under **Needs you** unchanged) and
  sorting rows by actionability (`ready_to_merge`, `changes_requested`,
  `unbacked_threads`, `new_comment`, `waiting_for_review`, `draft`, `dropped`)
  then `Updated` descending in `Page.collectBoard()`, with a neutral **Drop** button
  on each open pull request's row (`published`, `waiting`, `fixing`, or
  `verified` with `PR > 0`), and an **Adopt** button on any `dropped` pull
  request to reconnect it. Active pre-PR rows (`found`, `triaged`, `queued`)
  offer **Pause** and **Cancel**, `fixing` rows offer **Pause** and **Drop**,
  and `waiting`/`declined` pre-PR rows style **Start over** as a warning action
  beside red **Cancel** so no row shows adjacent destructive red buttons.
- **Workflow diagram:** `/<key>/record/<id>/left` resets its current-attempt history and run slices across both owner `reset`/`retry` events and `closed -> found` re-pickup transitions (`isResetEvent`), highlights `Triage` while `row.State == store.Found` and `Plan` while `row.State == store.Triaged` (both under the `planner` module), and detects `Approval -> Found` edit restarts in `stoppedAtPreStage` so stopping in `found` after an edit attributes the stop to `triage` rather than an earlier `plan` run.
- **Adopt a pull request:** a form for handing an open pull request on
  GitHub to the orchestrator by its URL or `OWNER/REPO#N`, or reconnecting
  a dropped one.
- **The queue:** the tasks running, waiting and finished, by name alone, so
  nothing a worker wrote is read ([queue](/modules/queue.md)).
- **Done:** collapsed by default inside a native `<details>` disclosure labeled
  `Done · last 7 days` in the Work board footer, filtered to `merged`, `closed`
  and `declined` records with `!Updated.Before(now.AddDate(0, 0, -7))`,
  displaying the 7-day count (`DoneRecentTotal`, plus a `latest 20` badge when
  `DoneRecentTotal > len(Done)`), and showing the latest 20 recent finished
  records in a compact list (key/title link, repo, state pill, relative time, PR
  link, and `Retry` on `declined`). Whenever `DoneTotal > 0` (even when 0
  finished in the last 7 days), a **View archive** link opens `/<key>/archive`.
- **Archive** (`/<key>/archive`): SPA view backed by `GET /<key>/api/archive`,
  providing a searchable, filterable, paginated history of all `merged`,
  `closed` and `declined` records (`50` per page, `Previous` / `Next` and
  `"Page X of Y · N matching records"`), with time-window pills (`7d`, `30d`,
  `all` showing counts—defaulting when omitted to `30d`, or `all` when `30d` has
  `0` while `DoneTotal > 0`), `state` filter (`all`, `merged`, `closed`,
  `declined`), and debounced case-insensitive substring `q` search across `ID`,
  `Ticket.Key`, `Ticket.Title`, `Ticket.Repo`, `Reason` and `#<PR>`. Each row
  links to `/<key>/record/<ID>` and shows repo, state badge, relative `Updated`
  time, PR/Ticket links and inline `Retry` on retryable `declined` records.
- **Usage:** what the work used, ticket/record outcomes, and pull request
  outcomes, matching `agy-orchestrator usage`: the last 7 and 30 days and all
  time, each broken down by overall (`Every run`), `By model`, `By repo`, and
  `By stage` (with all-time `By model` and `By stage` rendered when non-empty
  from each record's lifetime maps)—showing
  input, output (with thinking share), and cache reads alongside the prompt
  cache-hit rate (`CacheRead * 100 / (Input + CacheRead)` formatted as
  ` (%.1f%%)` whenever `CacheRead > 0` and `Input + CacheRead > 0`), dedicated
  accessible **CodeRabbit reviews** tables alongside the existing
  token/run tables reporting `CLI runs`, `PR runs`, `Total runs`, findings by
  severity (`Critical`, `Major`, `Minor`, `Nitpick`), and dispositions
  (`Accepted`, `Rejected`, `Escalated`) scoped to `Overall` and per-repo rows
  (`Repo · ...`) across Last 7 days, Last 30 days, and All time (with no
  per-model review rows), **Tickets and records** all-time
  outcomes (`Total`, `Done`, `Merged`, `Closed`, `Declined`, `Open PR`, `Active`
  overall and by repo, including PR-less `closed`/`declined` tickets so `Done`
  reconciles 1:1 with the Work board's `DoneTotal` and Archive) alongside `7`- and `30`-day finished
  activity (`Finished`, `Merged`, `Closed`, `Declined`), and directly below it
  deduplicated **Pull requests** all-time totals (`Total`, `Merged`, `Open`,
  `Closed` overall and by repo) alongside `7`- and `30`-day PR activity
  (`Opened`, `Merged`) ([usage](/modules/usage.md)).
- **How the passes stand:** when the last ran and for how long, whether one
  runs now, what the last couldn't do, and whether `serve` runs the tasks
  too.
- **Tasks nothing takes:** once tasks have waited 5 minutes with none
  running and no pause, a banner says nothing is taking them, and what to
  do, by what was meant to take them: to start the orchestrator again with
  `--shared-user`, with `start` on macOS and `serve` elsewhere, to start
  the worker of another user, or to read the log. A claim no worker has
  asked after for 2 minutes, as a crashed one leaves, runs nothing
  ([queue](/modules/queue.md)). `serve` looks every 30 seconds, and the
  page reads the queue as it is when shown, so a task taken since hides the
  banner.
- **A record's unified workspace (`/<key>/record/<ID>` and `/<key>/record/<ID>/left`):**
  merges the record overview, plan/discussion, runs/review telemetry, history
  timeline, dynamic workflow diagram, live progress, checks/review rounds, UI
  verification artifacts, patch diff, and multi-pass archive into a single
  Radix workspace (`Workflow & Live`, `Overview & Plan`, `Checks & Review`,
  optional `Verification`, `Patch Diff`, `Passes`) backed by
  `GET /<key>/api/records/<ID>`. Deep links to `/<key>/record/<ID>#plan` open
  `Overview & Plan`, `/<key>/record/<ID>#verification` opens `Verification`,
  and `/<key>/record/<ID>/left` opens `Workflow & Live`. When a record carries
  an upfront `VerificationPlan`, a pre-planning `Repro` result (merged from
  `store.ReproState`, `RunLeft.Repro`, or confined `os.OpenRoot` fallback to
  `repro/repro.json` on unpruned records), or a post-edit `UIVerification`
  result (read from `RunLeft` or confined `os.OpenRoot` fallback to
  `verify/verification.json` on unpruned records), the **Verification** tab
  (`RecordVerificationTab.tsx`) displays an explicit automated non-sign-off
  banner, an optional **Bug Reproduction (base branch)** card (status pill,
  base SHA, attempt count, `reproSeconds`, summary/observed text, ordered
  `stepsTried`, inline `<video controls preload="metadata">`, screenshot
  gallery opening a Radix Dialog lightbox, `repro.yaml` flow link, and inline
  **Retry repro** / **Plan without repro** buttons when held), and the post-edit
  **Latest UI verification** card (provider/platform/model/duration metadata,
  Red→Green `ReproReplayStatus`/`ReproReplaySummary` callout when a reproduced
  flow was replayed, deviations callout, harness warnings, per-criterion
  verdicts, inline `<video controls>`, screenshot gallery with lightbox,
  Maestro flow links, and upfront plan scenarios), all scrubbed via `plain()`
  and `secretscan`, with verification and reproduction artifact paths and
  confined media endpoints (`verify-media` and `repro-media`) gated by
  `validSafeArtifactPath` (`uiverify.ValidArtifactRelPath` plus
  `secretscan.Found`) on both `RunLeft` and disk-fallback results. The sticky workspace header displays its ticket and
  pull request links, identity badge (`OWNER/REPO` and `@owner`), live status
  pill (or `retrying in <d>`), contextual actions, and an inline model override
  control (**Use it from the next run** / **Let rules choose** via
  `POST /<key>/api/actions/model`, populated from `GET /<key>/api/setup/models`
  for non-final records). Under **Overview & Plan**, it shows open questions,
  the plan, resolved ticket discussion rounds in a collapsible `Prior Q&A
  history (N)` disclosure, the live-overlaid **Runs** table (overlaying active
  `Row.LiveRun` progress onto a cloned `Runs` slice via `UpsertRun` between
  orchestrator passes—kept separate from retained pass history so projecting a
  new live attempt never evicts history at `store.MaxRuns` and bounding combined
  live `Input + Output` to `2 * Budget.Tokens()` while keeping `CacheRead` at
  `100×`—reporting `Stage`, finish/checkpoint time, model label/ID and reason,
  rounds, input, output with thinking share, cache reads with hit rate,
  `ReviewStats.CLIReviews`, and outcome), a **CodeRabbit reviews** table
  whenever `Row.DisplayReviewStats().HasActivity()` holds (echoed by
  `agy-orchestrator show`), and the reversed **History** timeline.
- **Dynamic workflow diagram, live progress & what a record's last run left:**
  at the top of the **Workflow & Live** tab, `WorkflowDiagram.tsx` and
  `workflowLayout.ts` render a dynamic arbitrary-`N` SVG workflow diagram
  directly from the semantic `WorkflowView` JSON produced by `BuildWorkflow`
  (`internal/orchestrator/page/workflow.go`, including layer-safe `HydrationInfo`
  populated via `Page.Hydration` without linking `internal/hydrator/hydrator`
  and excluding `Kind: "discussion"` and `Kind: "triage"` items from `NativeItems` while
  `Page.DiscussionText` resolves full disk-staged Q&A text with
  `EffectiveDiscussion()` fallback post-prune, plus `WorkflowVerifier` derived
  in `workflow_verifier.go`)
  with no server-side hardcoded SVG paths. It draws all 10 declarative main-row
  orchestrator stages (`Intake`, `Route`, `Triage`, `Plan`, `Approval`, `Agent`,
  `Checks`, `Review`, `Open PR`, `Merged`), four rolled-up dotted Go-package
  outlines (`planner`, `worker`, `validator`, `publisher`; precedence `fail >
  need > active > done > todo`), the docked off-flow `hydrator` utility pod
  (`Native` `Go (0 tok)` → `MCP` `LLM`) under `planner` and the docked off-flow
  `verifier` utility pod (`Repro` + `Verify`, clicking straight to the
  `Verification` tab) under `validator` with planar vertical call/return
  connectors (`WorkflowConnector`), orthogonal status colors vs. executor
  micro-tags (`✦ LLM`, `▸ CLI`, `● Human`, `⚙ Go`) tallied in the legend across
  all 14 cards, clickable stage-to-tab jumps, and four planar non-overlapping
  top-track feedback arcs routed above the main stage sequence (`replan ×N`
  above `Approval → Plan`, and nested `check-fix k/MaxCheckFixes`,
  `review-fix k/1`, and `PR fix rN` fanning into `Agent`), leaving the space
  below clean for the docked `hydrator` and `verifier` utility pods (while
  keeping pod obstacle-avoidance in `workflowLayout.ts` for any custom bottom
  cycles). `BuildWorkflow` scopes run evidence and pre-worker stop
  detection (`recent`, current-attempt `Runs`, and `RunLeft`) to the current
  attempt across owner reset/retry and `closed -> found` re-pickup, requires
  publishable worker outcomes (`ready_for_pr` or `unreviewed` without a failed
  check or failed/lost fix round) before marking `Published`/`Verified` worker
  stages `done`, advances `Queued`/`Fixing` records with finished reports in
  `snap.Done` (`Row.Done` / `Row.DoneTaskID`) straight to `Open PR`
  (`"publishing"` while unpaused, or `Merged` `"pushing"` on `NoPR`) when
  publishable, surfaces `retrying in <d>` (`Row.RetryIn`), and resets inner
  loop counters on outer cycles (`countRoundCheckFixes` / `inferRunCheckFixes`).
  While a worker run (`out.stage/progress.json` on `Resume`, else
  `out/progress.json`) is in flight, **Workflow & Live** pins the active-pass
  status banner (`Pass M · Round N` or `Pass M · <stage>`, mode, live step,
  elapsed vs. budget, and live tokens), **Current progress**, live **Budget
  gauges** (`Time`, `Check fixes`, `Tokens (in + out)`), **Rounds (1..N)**,
  **Current round checks**, **Streamed CodeRabbit findings**, stacked
  **Addressing in this round** (`AddressingList.tsx`, using a flex-wrap
  metadata header with kind pill, severity, and `overflow-wrap: anywhere` path
  above a full-width scrubbed body and expandable detail disclosure persisted
  across SSE refreshes), and a smart auto-follow active log tail (`LogTail.tsx`,
  pausing auto-scroll whenever the user scrolls up). While only a planning pass
  (`<state>/plans/<record-id>.progress.json`) is in flight, the banner shows
  `Active <stage> pass` above **Planning progress** and its step log.
  Across **Checks & Review**, **Patch Diff**, and **Passes**, the workspace
  shows the current-attempt **Multi-pass overview**, collapsible per-pass
  histories (`Pass 1`, `Pass 2`, … via `Page.TaskPasses` / `flow.Dirs.Passes`),
  how the last finished run ended, its token breakdown, agent summary, ascending
  `1..N` per-round **Checks** and **Review findings** (collapsing earlier rounds
  while showing the latest round directly and rendering `Question:` probes as
  `question` pills), the end of the agent step log on non-publishable runs with
  no failed check, and the syntax-colored **Patch Diff** with diff-derived file
  and `+add / -del` counts and `truncated` badge when `PatchCut` holds. Each
  part is cut to a size: each round's failed check log and the agent step log to
  their last `16 KiB` from a line start, each reviewed round's CodeRabbit log
  read to `8 MiB` and `100` findings per round, the patch to its first `256 KiB`
  at a line's end, and a reason, summary or finding to `2,000` characters. A
  part that looks like it holds a credential is withheld whole, a log's end too:
  a private key spans lines, and its lines alone don't look like one. What the
  result names but the outputs don't hold is listed, and pruned records say
  their files were cleared ([orchestrate](/workflows/orchestrate.md)).
  `agy-orchestrator show ID` prints the same active-pass header, live section,
  multi-pass summary, ascending per-round `Checks (1..N)` and `Review findings
  (1..N)` history, and scrubbed tails.

Live updates flow over a single Server-Sent Events stream (`GET
/<key>/api/events`, optional `?record=<id>`) instead of full-page reloads or
HTML DOM swaps. The SSE broker emits an immediate `heartbeat`, coalesced
mutation frames (`board`, `setup`, `record:<id>`) after any API write, and
periodic revision ticks (`1.5s` while live work is active, `10s` when idle).
Each SPA view runs abortable single-flight `fetch` refreshes against
`/<key>/api/*` on revision bumps while preserving open drawers, unsaved Setup
form drafts (via dirty-ref guards), open addressing disclosures, and manual
scroll position in log tails. Actions post JSON (`POST /<key>/api/actions/*` or
`POST /<key>/api/setup/*`) and surface outcomes in an accessible toast stack
without reloading or losing scroll position.

## How it looks

- **Responsive sidebar app shell.** A `240px` left sidebar holds the neutral
  geometric emblem, live heartbeat and SSE status indicator, navigation links
  (`Work`, `Archive`, `Usage`, `Setup`), **Pause / Resume orchestrator** toggle,
  **Adopt PR** modal trigger, and `Auto` / `Light` / `Dark` theme switcher. On
  `Work`, a 4-card KPI strip sits above the urgency-ordered sections (`Needs
  you`, `Working`, `Open pull requests`) and a two-column footer (`Worker queue`
  beside `Done · last 7 days`).
- **A record is a row:** its ticket key and title linked to its record
  workspace, its repository (`OWNER/REPO` when known, else alias) and bound
  GitHub `@owner` badge (populated via the layer-safe `Page.Identity` callback
  without importing `internal/platform/app`) alongside why it is where it is
  (with the same identity badges in the Record workspace header), its live
  display state (`Row.DisplayState`) as a word in a pill
  (`Row.DisplayStateClass`), relative update time, and contextual links and
  actions (including **View plan** to `#plan` on list rows awaiting approval
  with a plan or open questions).
- **Dark and light modes in a high-contrast neutral palette** (`<meta
  name="color-scheme" content="dark light">`). Dark slate surfaces
  (`#0e1116`/`#13171e`/`#161b22`) pair with sky-blue brand accents (`#38bdf8`/
  `#0ea5e9`), and light surfaces (`#f6f8fa`/`#eef2f6`/`#ffffff`) pair with
  cobalt-blue brand accents (`#1d4ed8`/`#2563eb`), alongside WCAG AA
  contrast-tuned status tokens (`--st-need`, `--st-active`, `--st-done`,
  `--st-fail`) and executor tokens (`--ex-llm`, `--ex-cli`, `--ex-human`,
  `--ex-go`). The sidebar theme switcher persists `"light"` or `"dark"` (or
  clears for system `"auto"`) under `"agy-page-theme"` in `localStorage`. All
  assets (system fonts, Tailwind CSS v4 bundle, React/Radix/Lucide JS bundle)
  are compiled locally into `internal/orchestrator/page/dist/` and served from
  `/<key>/assets/*`, so zero external network requests are made.
- **Motion stays minimal and respects `prefers-reduced-motion`:** subtle pulse
  on the active heartbeat, spinners on active rows/stages, and animated dash
  flow on active feedback arcs—all disabled under
  `@media (prefers-reduced-motion: reduce)`.
- **By keyboard and screen reader:**
  - skip link past the sidebar and `<main id="main-content">` landmark;
  - `aria-current="page"` on active navigation links, Radix UI accessible
    switches (`role="switch"`), tabs (`role="tablist"`/`"tab"`/`"tabpanel"`),
    and focus-trapping dialogs/drawers;
  - visible focus rings, screen-reader labels on icon buttons, every state
    expressed in words as well as color, and `rel="noopener noreferrer"` on
    validated `https://` external links.

*Why strict asset-only CSP and zero inline code:* `spa.go` serves `dist/` under
`default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self';
img-src 'self' data:; media-src 'self'; font-src 'self'; form-action 'self';
frame-ancestors 'none'; base-uri 'none'` with zero `unsafe-inline` and zero
`unsafe-eval` (`media-src 'self'` permits local `<video controls>` playback from
the confined `/verify-media/` endpoint). Tests (`spa_test.go`,
`page_security_test.go`, `browser_test.go`) verify strict CSP headers, zero
`dangerouslySetInnerHTML`, zero inline `style={{}}` attributes in `web/src/`,
and real headless Chrome execution with zero CSP violations.

## What the owner can do on it

| Action | What it does | When it applies |
|---|---|---|
| Approve the plan | what `approve` and a `/approve` comment do (`POST /<key>/api/actions/approve`), offered once the request is on the ticket, and not once approved here. It approves the plan the page showed alone: a ticket planned again since has a request the owner hasn't seen, and is refused | between passes |
| Continue | what `retry --id ID --continue` does (`POST /<key>/api/actions/continue`), offered alongside **Retry** on both the Work board and the Record workspace only when `Row.Can("continue")` holds: a `waiting` record with no pull request, at least one counted run, unpruned outputs, and `Row.Continuable` (`Page.CanContinue`, wired to `Orchestrator.CanContinue` in `serve` to check `sameTaskScope` and `flow.Dirs.HasPatch`, hiding **Continue** when no resumable `change.patch` exists—such as after an unrecovered credential stop—or when the saved patch is from a stale scope), resuming from its last run's saved patch and approved plan on a fresh run budget ([orchestrate](/workflows/orchestrate.md)) | between passes |
| Retry | what `retry` does (`POST /<key>/api/actions/retry`), offered for a record waiting for a person or declined, before a pull request: for an in-scope `waiting` record that already reached execution, starts a clean checkout preserving the approved `Plan` and `Discussion` (invalidating back to `found` if the ticket changed); otherwise restarts from `found` | between passes |
| Retry repro | what `retry --id ID --repro` does (`POST /<key>/api/actions/retry-repro`, `ActionRetryRepro`), offered when `Row.Can("retry-repro")` holds (a `waiting` pre-PR record held on `not_reproduced` or `unverifiable`): resets reproduction hold state and re-queues `task.KindRepro` on the next pass | between passes |
| Plan without repro | what `retry --id ID --skip-repro` does (`POST /<key>/api/actions/skip-repro`, `ActionSkipRepro`), offered when `Row.Can("skip-repro")` holds (a pre-PR record with `Repro` state either `waiting` on a `not_reproduced` or `unverifiable` hold, or actively `reproducing`): cancels any queued/claimed `KindRepro` task, marks reproduction skipped, and advances the record straight to `triaged` for planning | between passes |
| Start over | what `retry --id ID --reset` does (`POST /<key>/api/actions/reset`), offered as a destructive local reset on a `waiting` or `declined` record with no pull request: deletes the saved checkpoint (`change.patch`), attempt archives, and plan logs via `Orchestrator.ClearState` (`flow.Dirs.ClearReset`)—which cannot be undone or continued from—and clears `Kind`, `Risk`, `Plan`, `Questions`, `Discussion`, approval state and `Task` back to `found` without removing `AGY` | between passes |
| Pause | what `pause ID` does (`POST /<key>/api/actions/pause-record`, `ActionPauseRecord`), offered for a record in `found` / `triaged` / `reproducing` or whose task is queued or running (`queued` / `fixing`): a `found`/`triaged` record cancels any in-flight model call, one waiting in the queue leaves the queue, and a running worker task stops within seconds. Either way the record moves to `waiting` (`"paused by the owner"` for model steps, or `"The owner paused fix round N."` for a PR fix round), keeping its `AGY` label, plan, and checkpoint intact and not counted as a failure: a paused record without a pull request can resume via **Continue**, **Retry**, or **Start over**, whereas a paused fix round with a pull request hands the pull request to the owner so the round isn't planned straight back and resumes when the owner reviews it again | between passes |
| Cancel | what `cancel ID` does (`POST /<key>/api/actions/cancel`, `ActionCancel`, `Row.Can("cancel")`), offered as an abort action on every non-final, non-`dropped` pre-PR (`PR == 0`) record: first checks publisher state via `PublishedPR` when `Task.Kind == task.KindNew && !NoPR && Task.ID != ""`, persisting `PR`/`PRURL` and refusing with a pointer to `drop` pull request `#N` if an already-opened pull request is found (and refusing any record with `PR > 0`); otherwise removes the trigger label (`AGY`) or `repo:<repo>` when an active sibling remains (persisting `CancelPending` and `UnlabelPending` on unknown-outcome remote errors and setting `SuppressRepickup` when routing still matches the cancelled repository; leaving scheduled records unlabeled), cancels any queued/running task or active model call, invokes `Orchestrator.ClearState` (`flow.Dirs.ClearReset`) immediately when `!cancelPending` (or in `cancelSettledTask` once draining work settles before `intake` may reopen the ticket) to remove worker outputs, archived attempts, plan logs, and cached context while keeping the JSON record and telemetry, clears pending notes and retry/plan state, and closes the record to `closed` (`"cancelled by the owner"`) | between passes |
| Adopt a pull request / Adopt | what `adopt` does (`POST /<key>/api/actions/adopt`), from the sidebar **Adopt PR** modal (`OWNER/REPO#N` or pull request URL) or the **Adopt** button on a `dropped` record, taking over an open pull request or reconnecting a dropped one ([orchestrate](/workflows/orchestrate.md)) | between passes |
| Drop | what `drop ID` does (`POST /<key>/api/actions/drop`, `ActionDrop`, `Row.Can("drop")`), offered as a non-destructive button on non-final, non-`dropped` records with an open pull request (`PR > 0`, including `published`, `waiting`, `fixing`, and resolve `verified`; refusing `PR == 0` with a pointer to `cancel`, after checking `PublishedPR` on `KindNew`): cancels any queued/claimed fix round (`Pending`/`Cancel`, ignoring `done/` readability), clears `CancelPending`/`UnlabelPending`, moves to `dropped`, and posts a best-effort disconnect comment on GitHub while keeping the pull request, `agy/<KEY>` branch, JSON record, and `AGY` label intact so **Adopt** can reconnect it | between passes |
| Pause orchestrator | holds every pass and task start (`POST /<key>/api/actions/pause`, `ActionPause`) until **Resume orchestrator**, across restarts; a pass or a task already running finishes | at once |
| Resume orchestrator | lifts the global pause (`POST /<key>/api/actions/resume`, `ActionResume`), and starts a pass within a minute | at once |

*Why approve, continue, retry and reset wait for the pass running:* all change a record,
which a pass may be changing too. `serve` runs them between passes, never
during one, and the page waits five seconds for that. Past five seconds it
says the action applies when the pass ends, and its record shows it then.
The CLI's `retry` (`--continue` sent as `ActionContinue` `"continue"`, `--reset` sent as `ActionReset` `"reset"`, `--repro` sent as `ActionRetryRepro` `"retry-repro"`, `--skip-repro` sent as `ActionSkipRepro` `"skip-repro"`), `approve` (`ActionApprove`), `model pick` (`ActionModel`), `pause ID` (`ActionPauseRecord` `"pause-record"`), `cancel` (`ActionCancel`), `adopt` (`ActionAdopt`), `drop` (`ActionDrop`) and `schedule run` (`ActionScheduleRun`, alongside board-level `ActionRetry`, `ActionPause`, and `ActionResume`; `Kinds` lists the 13 board actions excluding `ActionScheduleRun`, while bare global `ActionPause` remains excluded from `requestKinds`) take the same way while the
orchestrator runs: each writes a request into its own state, in
`requests/`, which only the owner can use, and `serve` takes it up through
these same actions, between passes, and answers beside it, for the CLI to
print. A request waits up to 80 seconds for a pass running then to end,
where the page's action waits 5, since the CLI shows nothing else, and the
CLI waits 90 for the answer. A request is a small regular file of one of those kinds, or it is
refused.
What the orchestrator refuses, such as a retry of a published record, the
page says, and changes nothing. A record's history says its approval was
the owner's, on this machine. While the work is paused, the page says a
retried or approved record starts once it resumes; and once `serve` is
stopping, nothing would apply an action, so the page takes none. An action
already waiting as `serve` stops either runs, and the page gives its
answer, or is given up, and then never runs: the two are settled once, so
the page never says nothing was done of one that ran.

## Setup

The tabbed Setup workspace (`/<key>/setup/<section>` — `repos`, `github`, `jira`,
`models`, `hydrator`, `verifier`, `schedules`, `notifications`, `system`) does
what the setup CLI commands do through the same code, backed by
`GET /<key>/api/setup` and `POST /<key>/api/setup/*` JSON endpoints, so a
machine sets up from either one, `init` and `start` aside: the configs, the
login and the token files in `~/.agy-sdlc`, and `agy`'s rules
([Running it](/tooling/operations.md)). It keeps nothing of its own but a GitHub
login under way.

| Section | What it shows | What it does |
|---|---|---|
| Repositories (`repos`) | each repository from `orchestrator.json` and configured GitHub accounts, filtered by `Set up` / `Starred` / `All`, a categorized Account / Owner dropdown (`All accounts`, each configured account, and `Needs account` (`_needs-account`)), and live substring search; each card displays `OWNER/REPO`, bound account pill (or inline 1-click **Bind** selector for ambiguous/unbound repos), inline **Star** and **Issues** switches, a clickable **Review** provider chip (`Review: CodeRabbit` / `Review: AGY` / `Review: Off`) opening the drawer to **Code Review**, and a **Settings** trigger opening a 4-tab slide-over drawer (`General & Sources`, `Code Review` with a segmented `CodeRabbit` / `Adversarial AGY` / `Off` selector and conditional provider options—showing `--deep`, PR `@coderabbitai review`, minimum PR thread severity, and PR `@coderabbitai verify` only under `CodeRabbit`, an active review-model summary under `Adversarial AGY`, and a draft-only notice under `Off`, `Limits & Spend`, and `UI Verify` including **Reproduce bugs before planning** / `reproduce_bugs`) | **Star** (`api/setup/star`, inferring checks on GitHub for unconfigured repos), **Bind** (`api/setup/repo/account`), **Issues** (`api/setup/tickets`), **Review provider** (`api/setup/review-provider`), **CodeRabbit** / **Deep** / **PR review** / **Min severity** / **Verify** (`api/setup/coderabbit`, `api/setup/coderabbit-deep`, `api/setup/coderabbit-pr`, `api/setup/coderabbit-min-severity`, `api/setup/coderabbit-verify`), **Save settings** (`api/setup/repo`), **Save / Disable UI Verify** (`api/setup/repo/verify`, including `reproduceBugs`), and **Infer toolchain** (`api/setup/infer`) matching `repo star`/`set`/`issues`/`coderabbit`/`verify`/`infer` ([repoconfig](/modules/repoconfig.md)) |
| GitHub & Auth (`github`) | every configured account under `~/.agy-sdlc/accounts/*.json` (`id`, `@owner`, `App` vs `PAT`, `authMode` `"app"` or `"token"`, bound repo count, live login health pill, token renewal/expiry timestamps) plus the **Global PR defaults** card (`github-app.json`) | **Sign in** launches an abortable single-flight Device Flow polling modal (`POST api/setup/account/login` + `GET api/setup/login?account=<id>`, `app` mode) or **Update PAT** modal (`api/setup/account/token`, `token` mode) without echoing tokens; **Refresh repos** (`api/setup/account/refresh`) and **Sync all repos** (`api/setup/accounts/sync-all`); **Add account** (`api/setup/account/add`), **Edit** (`api/setup/account/edit`), **Log out** (`api/setup/account/logout`), **Safe Remove** (`api/setup/account/remove` with opt-in `force` / `deleteSecrets`), and **Save defaults** (`api/setup/defaults`) |
| Jira (`jira`) | Jira enable switch, site URL, email, optional cloud ID, token-saved pill (never echoing tokens), discovered and manual project switches (with Remove on manual projects), and Add project key(s) input | **Enable Jira** (`api/setup/jira-on`) toggles intake without losing credentials; **Test** / **Test and save** (`api/setup/jira`) verifies credentials and projects against Jira (bound to a per-form `previewId`), writes the token (`0600`) and project cache atomically, and rolls back on save failure ([tickets](/modules/tickets.md)) |
| Agent Models (`models`) | default, route (`agent_model.route`), triage (`agent_model.triage`), plan, adversarial review (`agent_model.review`, default `gemini-4-neon-high`), hydrator, and UI verifier (`agent_model.verify`) models (with built-in defaults), routing rules editor, and **Browse agy models** searchable modal (`GET api/setup/models`) | **Save models** (`api/setup/agent-model`) updates model defaults and routing rules matching `model set` |
| Hydrator (`hydrator`) | attachment/file/token limit inputs (`max_file_mb`, `max_total_mb`, `max_files`, `max_tokens`) and expandable per-server MCP tool allowlists (separating read tools from write/unverified tools defaulting OFF) | **Save limits** (`api/setup/hydrator`), **Sync MCP tools** (`api/setup/hydrator/mcp/sync`), and **Save allowlist** (`api/setup/hydrator/mcp`) matching `hydrator set` and `hydrator mcp` ([hydrator](/modules/hydrator.md)) |
| UI Verifier (`verifier`) | global UI verifier and Maestro MCP driver settings (`mcpServer`, `defaultMode`, `recordVideo`, `allowedTools` with **Reset to defaults**, `maxVideoMb`, `maxScreenshotMb`, `maxScreenshots`, `defaultTimeout`) | **Save verifier settings** (`api/setup/verifier`) updates top-level `verifier` in `orchestrator.json` matching `verifier set` ([uiverify](/modules/uiverify.md), [verifier](/modules/verifier.md)) |
| Schedules (`schedules`) | configured scheduled prompts (`id`, `repo`, `cadence`, `when`, `PR` vs branch badge, prompt preview) with **On / Off** switch, **Run now**, **Edit** (read-only ID on existing schedules), **Remove**, and slide-over Add/Edit drawer | `api/setup/schedule`, `api/setup/schedule-on`, `api/setup/schedule-run`, and `api/setup/schedule-remove` matching `schedule set`/`on`/`off`/`run`/`remove` ([orchestrate](/workflows/orchestrate.md)) |
| Notifications (`notifications`) | macOS notifications toggle + Test button, and Microsoft Teams toggle + webhook input (`Saved` pill, never echoed) + Test / Test and save | `api/setup/notify-on`, `api/setup/notify`, `api/setup/teams-on`, and `api/setup/teams` (`0600` webhook file, [notify](/modules/notify.md)) |
| System (`system`) | `agy` permission rules status + **Add them**, inline **Doctor** runner, raw JSON config editor modal (`orchestrator.json`, `github-app.json`, `account/<id>.json`), and **Restart** / **Stop** lifecycle controls | `api/setup/agy`, `api/setup/doctor`, `GET api/setup/file` + `POST api/setup/edit` (schema-validated and secret-scanned with CRLF→LF normalization), `api/setup/restart` (exit 75 under launchd), and `api/setup/stop` ([launchd](/modules/launchd.md)) |

- **Saving changes the config the way the owner would,** key by key, one
  save at a time: every other setting is kept, a link to the config stays
  a link, and a result `serve` wouldn't take is refused with the file left
  as it was. A config with no ticket source is one it takes: `serve` runs,
  and the page with it, until one is added.
- **What the page saves takes effect on the next pass:** the login, which
  each pass reads, and Jira and the repos whose issues are tickets, since
  the sources are read from the config on each pass
  ([orchestrate](/workflows/orchestrate.md)). Other settings, changed by
  hand, wait for the orchestrator to start again. Under launchd the page
  restarts it: `serve` exits 75, which launchd starts again
  ([launchd](/modules/launchd.md)), and the page comes back at a new link.
  A task the orchestrator runs itself, with `--shared-user`, stops then,
  and starts over after, as it does at a stop. Elsewhere the page says to
  start it again.
- **A slow answer gets its time:** every check, the App's repositories,
  Jira setup and a login's start may ask the network for a while, so they
  get 2½ minutes, past the page's usual 30 seconds.
- **A Jira token is never shown back:** a kept one shows only as saved,
  the box for a new one is empty each time, a cloud ID's box is refilled
  only with a cloud ID, an answer that quotes Jira's refusal holds no
  token, unsaved **Test** previews bind to a per-request preview ID so
  concurrent tabs never overwrite one another's project lists, and a failed
  save rolls back the project cache and token file so the saved site and token
  always stay paired.
- **The code a login shows comes with the warning `login` gives:** enter
  only a code this page shows you, since whoever gets you to enter theirs
  gets your access.

## Only this machine, and only its link

- **On a loopback address alone,** such as `127.0.0.1:8249`. A name, even
  `localhost`, is refused, since it could resolve elsewhere.
- **Its key in every path:** `http://127.0.0.1:8249/<key>/`. The key is 32
  random bytes, made afresh each time `serve` starts and kept nowhere but
  in its link: `page.url` in the orchestrator's state, mode 600, written
  as the page starts and removed when it stops. A path without the key, or
  with another, is not found. The key is compared in constant time.
- **A key dies with its run.** While `serve` is down, any user of this Mac
  can take its port, and an open tab, refreshing, sends that program the
  link. So no key outlives the run that made it, and `agy-orchestrator
  page` uses the link only while `serve` holds the orchestrator's lock,
  and the port with it: otherwise it removes the link, unsent.
- **Port 80 is refused:** browsers leave it out of the address they send,
  which the page checks.
- **Its own address alone, as the Host:** a site whose name a rebinding DNS
  points at `127.0.0.1` reaches the port but gets nothing. The page sets no
  cookies, so there are none for another port of this machine to be sent.
- **Actions are POSTs from the page itself:** a GET is refused, and so is a
  POST whose `Origin` is another, or whose `Sec-Fetch-Site` says it came
  from another site. Board action payloads take `4 KiB` at most (`maxForm`),
  standard setup JSON payloads take `16 KiB` (`maxSetupForm`), and config/schedule/MCP
  JSON payloads (`api/setup/edit`, `api/setup/schedule`, `api/setup/hydrator/mcp`)
  take `256 KiB` (`maxEditForm`), and a record's ID must be
  one a record can have.
- **Every answer** forbids frames, plugins, inline scripts/styles and other
  origins (`Content-Security-Policy: default-src 'none'; script-src 'self';
  style-src 'self'; connect-src 'self'; img-src 'self' data:; media-src 'self';
  font-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri
  'none'`), sends a
  referrer to its own origin alone (`Referrer-Policy: same-origin`), so the key
  never leaves in a `Referer`, and is never cached (`Cache-Control: no-store`).
  No referrer at all would refuse every action: under `no-referrer` a browser
  sends POST requests with `Origin: null`, even to the page itself. The header
  alone sets it, and `dist/index.html` carries no `<meta name="referrer">`.
- **The link never goes on a command line,** where every user's `ps` would
  show it: `agy-orchestrator page` and `start` hand it to `osascript` on its
  standard input ([launchd](/modules/launchd.md)).

## JSON and SSE API (`/<key>/api/*`)

`Page` serves the loopback JSON, confined verification-media, and SSE API under
`/<key>/api/*` behind the same `Host == Addr`, constant-time `/<key>/` prefix,
`Cache-Control: no-store`, `X-Content-Type-Options: nosniff`,
`X-Frame-Options: DENY`, and `Referrer-Policy: same-origin` guards:

- **Read endpoints (`GET` / `HEAD`):** `/<key>/api/board` (Work board snapshot
  from `Page.collectBoard()` / `Page.apiBoard()`, including `PRReview` display
  states, actionability ordering, and `@owner`/`OWNER/REPO` identity metadata),
  `/<key>/api/records/{id}` (unified record payload merging `/record/{id}` and
  `/record/{id}/left` with live run overlay, reversed history, stacked
  `addressing`, declarative semantic `workflow` graph with rolled-up module
  states `fail > need > active > done > todo` and docked `hydrator` + `verifier`
  pods, `live`, `livePlan`, `left` with classified `patchLines`, `verification`
  with scrubbed upfront plan, Red→Green replay verdicts, and verified artifact
  URLs, `repro` with scrubbed base-branch reproduction metadata and artifact
  URLs, `multiPass`, `pastPasses`, `checkHistory`, `reviewHistory`, and
  `patchStats`), `/<key>/api/records/{id}/verify-media/{relPath}` and
  `/<key>/api/records/{id}/repro-media/{relPath}` (confined via `os.OpenRoot`
  on `Page.VerifyDir` / `Page.ReproDir` through shared `apiConfinedMedia`,
  validating `uiverify.ValidArtifactRelPath`, regular-file `Lstat` +
  `os.SameFile`, `.png`/`.jpg`/`.mp4`/`.webm`/`.yaml`/`.yml`/`.pw.json` and exact
  `logs/browser-diagnostics.json` paths (keeping generic `.json` files like
  `verification.json` blocked), magic bytes (PNG/JPEG/MP4 `ftyp`/WebM EBML
  `0x1A45DFA3`, full bounded UTF-8, `ValidatePlaywrightFlow` for `.pw.json`,
  `json.Valid` for diagnostics, and `secretscan` withholding on all text/JSON
  artifacts), and
  size caps, responding with `Content-Security-Policy: default-src 'none'`,
  `X-Content-Type-Options: nosniff`, `Cache-Control: private, no-store`, and
  native HTTP `Range` streaming via `http.ServeContent`), `/<key>/api/archive`
  (windowed, filtered, paginated finished records at `50`/page),
  `/<key>/api/usage` (`usage.Summary` DTOs including `verifySeconds` and
  `reproSeconds`), `/<key>/api/setup` (sanitized `SetupState` without tokens or
  webhook URLs, including multi-provider global `verifier.providers` for Maestro
  and Playwright and per-repo `uiVerify` with `allowedOrigins`, `viewport`, and
  `reproduceBugs`),
  `/<key>/api/setup/login?account={id}`, `/<key>/api/setup/models`, and
  `/<key>/api/setup/file?kind=&name=`.
- **Write endpoints (`POST`):** `/<key>/api/actions/{kind}` for all 13 board
  actions (`Kinds`, including `retry-repro` and `skip-repro`), and `/<key>/api/setup/{action}` covering every multi-account,
  repository (including `repo/verify`), Jira, Teams, model (including `verify`),
  hydrator/MCP, global UI `verifier`, schedule, config-file,
  `agy-rules`, notification, `doctor`, and `restart`/`stop` action. Every
  `POST /<key>/api/*` requires exact `Origin == "http://"+Addr`,
  `Sec-Fetch-Site: same-origin` when sent by the browser, and
  `Content-Type: application/json`, enforces `http.MaxBytesReader` caps
  (`4 KiB` board actions, `16 KiB` setup forms, `256 KiB` `edit`/`schedule`/
  `hydrator/mcp`/`verifier`/`repo/verify` payloads), rejects malformed or
  trailing JSON, scrubs untrusted strings via `plain()` and external URLs via
  `httpsURL()`, and never echoes submitted secrets (tokens, webhook URLs, or
  non-UUID `cloudId` inputs).
- **SSE stream (`GET` / `HEAD` `/<key>/api/events`, optional `?record=<id>`):**
  clears the per-request write deadline via `http.NewResponseController` (applying
  a finite per-frame write deadline while flushing so stalled readers cannot pin
  subscriber slots), bounds concurrent subscribers (`32`) in a mutex-protected
  broker closed by `Page.Close()` on shutdown; `HEAD` returns after writing
  headers without emitting frames, while `GET` emits an immediate `heartbeat`
  frame, coalesced revision notifications after API mutations (`board`, `setup`,
  `record:<id>`), and periodic revision ticks (`1.5s` while live work is active,
  `10s` when idle).

- **Embedded TypeScript SPA (`/<key>/`, `web/` -> `dist/`):** `spa.go`
  embeds `dist/` (`//go:embed all:dist`, built via `make ui` and verified with
  `make ui-test`, committed so Go-only builds need no Node toolchain) behind
  `Host == Addr`, constant-time `/<key>/`, and a strict Content Security Policy
  (`default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self';
  img-src 'self' data:; media-src 'self'; font-src 'self'; form-action 'self';
  frame-ancestors 'none'; base-uri 'none'` — zero `unsafe-inline`, zero
  `unsafe-eval`, zero external hosts, zero `dangerouslySetInnerHTML`, zero
  inline `style={{}}`).
  Asset requests under `/<key>/assets/*` reject traversal and missing files with
  `404`; valid navigation routes (`""`, `archive`, `usage`, `record/:id`,
  `record/:id/left`, `setup`, `setup/:section`) rewrite `./assets/` to
  `/<key>/assets/` so deep routes work under `base-uri 'none'`, legacy `/<key>/v2*`
  redirects to `/<key>/*`, and unknown paths return `404`. The SPA renders the
  responsive `240px` sidebar shell, Work board, Archive, Usage, unified
  Record workspace (with optional **Verification** tab at `#verification`,
  dynamic N-stage SVG workflow diagram, and stacked `#live-addressing` items),
  and the 9-section tabbed multi-account Setup workspace (Repositories with
  categorized Account/Owner filter, ambiguous quick-bind, and 4-tab slide-over
  Settings drawer including **UI Verify**; GitHub & Auth with Device Flow
  polling modal, PAT updates, and Global PR defaults; Jira; Agent Models
  including **UI Verifier**; Hydrator & MCP; UI Verifier & Maestro MCP;
  Scheduled Prompts; Notifications & Teams; and System & Doctor with raw JSON
  editor and lifecycle controls) backed by `/<key>/api/*` and
  `/<key>/api/events`.

## What a ticket says stays text

Titles, reasons, plans, what a run left and errors can say anything a
ticket, a model or the agent wrote. Every API string passes `plain()` to strip
control characters and Unicode format characters (such as right-to-left
overrides), external URLs pass `httpsURL()` (accepting only credential-free
`https` links opened with `rel="noopener noreferrer"`), and the React SPA
renders all untrusted fields as text nodes with zero `dangerouslySetInnerHTML`.
Security and headless Chrome E2E tests verify each guard.
