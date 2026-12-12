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

Its files are organized by view and concern without changing package boundaries
or HTTP output: `page.go` handles routing, security guards, and core views,
`archive.go` handles the finished-record archive view and filtering/pagination
helpers, `row.go` builds `Row` view models and live progress overlays,
`format.go` holds template and formatting helpers, `setup.go`,
`setup_actions.go`, and `setup_state.go` separate setup routing, single-action
POST handlers, and state/form projections,
`left.go`/`left_format.go`/`left_live.go`/`left_history.go`/`left_diff.go`
render run outputs, live progress, round histories, and patch diffs,
`addressing.go` builds `#live-addressing` row views with deterministic hashed
disclosure keys, and
`workflow.go`/`workflow_stages.go`/`workflow_hydrator.go`/`workflow_worker.go`/`workflow_cycles.go`
build the workflow diagram, `api.go`/`api_board.go`/`api_record.go`/`api_setup.go`/`api_setup_types.go`/`api_events.go`
expose the loopback JSON and Server-Sent Events (SSE) API under `/<key>/api/*`,
and `spa.go` embeds the TypeScript SPA built from `web/` into `dist/` (`//go:embed all:dist`, mounted at `/<key>/v2/`). HTML templates live in `templates/*.html` (`layout.html`,
`board.html`, `record.html`, `left.html`, `workflow.html`, `usage.html`,
`setup.html`, `hydrator_mcp.html`, `setup_subpages.html`) and are parsed from
`//go:embed templates/*.html` via `template.ParseFS`; stylesheets live in
`styles/*.css` (`base.css`, `board.css`, `record.css`, `left.css`,
`workflow.css`, `setup.css`, `hydrator_mcp.css`) and are concatenated in that
fixed order at startup via `loadPageCSS` into a single inlined `pageCSS` string
alongside `page.ts`/`page.js`.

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
  omits redundant muted `running` text on Work rows; `fixing` displays `fixing`;
  unpaused `found` and `triaged` while `(ModelActive || LiveActive) && Spinning
  && !ModelWaiting` (requiring `PlanProgress` or `ModelInFlight`) display
  `triaging` and `planning` with class `running`—reporting `planning` on `found`
  when `Row.LivePlan` is in `plan`/`planning` for a combined single-pass
  `TriageAndPlan` turn; `planned`, `verified`,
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
  `Row.DisplayStateClass()` (`ready to merge` / `ready-to-merge` using `--done`,
  `changes requested` / `changes-requested` using `--fail`,
  `N unbacked thread(s)` / `unbacked-threads` and `new comment` / `new-comment`
  using `--need`, `waiting for review` / `waiting-review` using `--brand-ink`,
  `draft` / `draft` using `--muted`, falling back to `published` when `PRReview`
  is absent, and keeping `waiting` rows under **Needs you** unchanged) and
  sorting rows by actionability (`ready_to_merge`, `changes_requested`,
  `unbacked_threads`, `new_comment`, `waiting_for_review`, `draft`, `dropped`)
  then `Updated` descending in `Page.status`, with a neutral **Drop** button
  (`unlink` icon) on each open pull request's row (`published`, `waiting`,
  `fixing`, or `verified` with `PR > 0`), and an **Adopt** button on any
  `dropped` pull request to reconnect it. Active pre-PR rows (`found`,
  `triaged`, `queued`) offer **Pause** (`.warn`, `pause` icon) and **Cancel**
  (`.danger`, `x` icon), `fixing` rows offer **Pause** (`.warn`) and **Drop**
  (neutral, `unlink` icon), and `waiting`/`declined` pre-PR rows style **Start
  over** with `.warn` and the `retry` icon beside red **Cancel** so no row shows
  adjacent red `.danger` buttons.
- **Workflow diagram:** `/<key>/record/<id>/left` resets its current-attempt history and run slices across both owner `reset`/`retry` events and `closed -> found` re-pickup transitions (`isResetEvent`), highlights both `Triage` and `Plan` (and the `planner` module) as `active` when `row.State == store.Found` with live `LivePlan` in `plan`/`planning` during a combined pass, and detects `Approval -> Found` edit restarts in `stoppedAtPreStage` so stopping in `found` after an edit attributes the stop to `triage` rather than an earlier `plan` run.
- **Adopt a pull request:** a form for handing an open pull request on
  GitHub to the orchestrator by its URL or `OWNER/REPO#N`, or reconnecting
  a dropped one.
- **The queue:** the tasks running, waiting and finished, by name alone, so
  nothing a worker wrote is read ([queue](/modules/queue.md)).
- **Done:** collapsed by default inside a native `<details class="done-group"
  data-disclosure="done-group">` disclosure labeled `Done · last 7 days`,
  filtered to `merged`, `closed` and `declined` records with
  `!Updated.Before(now.AddDate(0, 0, -7))`, displaying the 7-day count
  (`DoneRecentTotal`, plus a `latest 20` badge when `DoneRecentTotal > len(Done)`),
  and showing the latest 20 recent finished records in a condensed
  `<ul class="rows compact">` layout (tight rows omitting verbose reasons on
  `merged` and `closed` items while keeping the key/title link, repo, state
  pill, relative time, PR link and `Retry` on `declined`). Whenever
  `DoneTotal > 0` (even when 0 finished in the last 7 days), a `View archive
  ({{.DoneTotal}})` link opens `/<key>/archive`.
- **Archive** (`/<key>/archive`): server-rendered, searchable, filterable,
  paginated history of all `merged`, `closed` and `declined` records (`50` per
  page, `Previous` / `Next` and `"Page X of Y · N matching records"`), with
  time-window pills (`7d`, `30d`, `all` showing counts—defaulting when omitted
  to `30d`, or `all` when `30d` has `0` while `DoneTotal > 0`), `state` filter
  (`all`, `merged`, `closed`, `declined`), and case-insensitive substring `q`
  search across `ID`, `Ticket.Key`, `Ticket.Title`, `Ticket.Repo`, `Reason`
  and `#<PR>`. Each row links to `/<key>/record/<ID>` and shows repo, state
  badge, `when .Updated` (`ago`), PR/Ticket links and `Retry` on retryable
  `declined` records.
- **Usage:** what the work used, ticket/record outcomes, and pull request
  outcomes, matching `agy-orchestrator usage`: the last 7 and 30 days and all
  time, each broken down by overall (`Every run`), `By model`, `By repo`, and
  `By stage` (with all-time `By model` and `By stage` rendered when non-empty
  from each record's lifetime maps)—showing
  input, output (with thinking share), and cache reads alongside the prompt
  cache-hit rate (`CacheRead * 100 / (Input + CacheRead)` formatted as
  ` (%.1f%%)` whenever `CacheRead > 0` and `Input + CacheRead > 0`), dedicated
  accessible **CodeRabbit reviews** tables (`table.cr-reviews` with `<caption>`,
  `<th scope="col">`, and `<th scope="row">`) alongside the existing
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
- **A record's own page:** its ticket and pull request, its status line (with
  its state glyph, pill, optional live progress or `retrying in <d>` pill, and whether an active step
  is `in progress` or its worker task is running or waiting), a **Live progress**
  or **Next retry** fact row when active, its open questions and plan
  (`id="plan"`, or on `Open questions` when there is no plan yet, with
  `scroll-margin-top` clearing the sticky bar), followed by any resolved ticket
  discussion rounds inside a collapsed `<details class="discussion-group"
  data-disclosure="ticket-discussion">` disclosure labeled `Prior Q&A history
  (N)`, what its runs used, and its
  whole history as a timeline in a two-column `.split` grid (`minmax(0, 1.3fr)`
  beside `History`, with `.split > div` held to `minmax(0, 1fr)` and `min-width:
  0` so wide tables and `<pre>` blocks never overflow underneath a tall
  `History` panel), the newest first. Its Runs table (`table.runs` inside
  horizontally scrollable `.tablebox`, with `white-space: nowrap` on headers and
  numeric/timestamp cells and readable `min-width` on `Model` and `Outcome`
  cells) gives each counted run (and on `/record/<id>` overlays active live
  `Row.LiveRun` progress onto its own cloned `Runs` slice via `UpsertRun`
  between orchestrator passes—kept separate from the retained `Runs` history
  used by `/left` so projecting a new live attempt never evicts pass history at
  `store.MaxRuns` and bounding combined live `Input + Output` to the run's
  `2 * Budget.Tokens()` cap while keeping `CacheRead` at `100×`—overlaying active
  `agent` runs including Round 1 once structured usage, rounds, or step activity is
  present as well as `checks` and `review` using the same cumulative structured
  `Usage` shown in `/left`'s `Current progress` gauge and `Multi-pass
  overview` active pass row while leaving durable orchestrator spend checkpointing
  scoped to completed rounds, highlighting active
  rows with `tr.round-active` and `<span class="state running">running
  (<stage>)</span>` before settling to the final `Outcome` and `FinishedAt` on
  completion): its `Stage` (`route`, `hydrate`, `triage`, `plan`, `run`,
  or `fix`), when it finished or last checkpointed, the model it ran on, by agy's
  label with its ID beside it and why it got that model, its rounds, its input
  and output, with how much of the output was thinking, its cache reads (with
  the prompt cache-hit rate `(%.1f%%)` when `CacheRead > 0` and
  `Input + CacheRead > 0`), its
  reviews (`ReviewStats.CLIReviews`) and its outcome; its `<dt>Runs</dt>` summary separates worker and
  stage runs and updates `DisplayTokens` live as post-agent rounds complete,
  while `LastWorkerRun()`, `HasWorkerRun()`, `Can("continue")`, and `/left`'s
  multi-pass pass merger (`mergeWorkerPassesWithLive`, mirrored in
  `agy-orchestrator show`) skip or deduplicate `InProgress` rows against active
  live progress by non-zero attempt issuance and finished archived
  passes. Whenever `Row.DisplayReviewStats().HasActivity()` holds, a dedicated **CodeRabbit reviews** table (`table.cr-reviews`, echoed by `agy-orchestrator show`) reports CLI runs, PR runs, Total runs, normalized severities (`Critical`, `Major`, `Minor`, `Nitpick`), and dispositions (`Accepted`, `Rejected`, `Escalated`) alongside the headline `Reviews` totals (`ReviewStats.CLIReviews`). A record that isn't merged
  or closed, declined ones and those with no pull request among them, also
  takes a model for its runs: **Use it from the next run** picks one, as
  `model pick` does, and **Let the rules choose** undoes the pick
  ([orchestrate](/workflows/orchestrate.md)). When `Row.LiveRun` carries active
  `Addressing` items, `#live-addressing` (**Addressing in this round**) also
  renders below the record details panel on `/record/<ID>`.
- **Workflow diagram, live progress & what a record's last run left**
  (`/record/<ID>/left`), always linked from every record page (labelled **Live
  progress**, **Live progress & last run**, **What its last run left**, or
  **Workflow & progress** depending on active/completed worker runs while still
  scoping `LastWorkerRun()` to `TaskID != ""` so pre-worker `route`/`hydrate`/
  `triage`/`plan` stage turns never trigger `Page.Left("")`), and read from the worker's
  outputs each time it is asked for ([flow](/modules/flow.md)). At the top of
  the page (inside `<main data-live="1">` when live so 5-second refreshes update
  it without reloading), a server-rendered workflow diagram (`BuildWorkflow` in
  `internal/orchestrator/page/workflow.go`) derived from `Row` (including
  layer-safe `HydrationInfo` populated via `Page.Hydration` without linking
  `internal/hydrator/hydrator`) and optional `RunLeft` draws
  all 10 declarative main-row orchestrator stages (`Intake`, `Route`, `Triage`,
  `Plan`, `Approval`, `Agent`, `Checks`, `Review`, `Open PR`, `Merged`) with
  standalone `Intake` and four data-driven dashed subsystem outlines
  (`Modules []WorkflowModule`: `planner` over `Route`, `Triage`, `Plan`;
  standalone `Human` checkpoint `Approval`; `worker` over `Agent`; `validator`
  over `Checks`, `Review`; `publisher` over `Open PR`; and standalone `Human`
  checkpoint `Merged`), lighting active (`wf-mod-active`) and failed
  (`wf-mod-fail`) module frames distinctly without overlapping adjacent outlines.
  Directly beneath `planner` (columns 2–4) inside the 140px bottom track
  (`.wf-track-bottom`), an off-flow dotted utility pod (`Hydrator WorkflowHydrator`,
  `.wf-hydrator` labeled `hydrator` / `on found · edit · replan`, glowing
  `wf-hyd-active` during live `"hydrate"`/`"hydrating"`—when `Row.DisplayState()`
  and `cmd/agy-orchestrator`'s `list` command report `"hydrating"` and `Triage`/`Plan`
  wait at `"waiting hydrate"`—and amber `wf-hyd-warn` on non-blocking soft
  failures/timeouts) joins two horizontal cards (`Native` `Go (0 tok)` → `MCP`
  `LLM`) connected to `planner` via planar vertical dashed SVG call/return
  arrows (`WorkflowConnector`, colored `unused`, `active`, `done`, or `warn`):
  `Native` summarizes deterministic cached context (`N items · M files`,
  excluding internal `overflow:` files from the file count, or
  `skipped` on schedules, adopted PRs, or nil `Hydrate`), while `MCP` spins
  `active` during live Layer 2b hydration, settles `done` on completion (showing
  item counts when MCP hydrated non-link context, or
  `N/M links` / `unchanged`), renders amber non-blocking `StageNeed` with a
  `"warning"` pill label on soft warnings/timeouts/token caps, stays `todo` (`pending`) on
  `Found`/`Triaged` whenever MCP tools are enabled (settling to `not run` post-`Found`
  when no MCP run occurred), and switches to dashed `KindGo` (`Go (0 tok)`) when skipped
  (`0 tools`, `disabled`, schedule, or adopted PR). The executor
  legend (`.wf-legend`) tallies all 12 workflow cards (10 main stages plus
  `Native` and `MCP`).
  Stage run status (`done`, `active` with `aria-current="step"`, `need`/`stopped`,
  `skipped`, `todo`) stays on the inner `.wf-ico` and `.wf-state` status pill,
  orthogonally separated from dynamic executor-kind border color-coding
  (`StageKind`: `KindLLM` `"LLM"`, `KindGo` `"Go (0 tok)"`, `KindCLI`
  `"AI CLI"`, and `KindHuman` `"Human"` with accessible dark/light
  `--kind-*` tokens, tallies in `.wf-legend`, and module + executor context in
  `AriaLabel` and `title`) so `0`-token deterministic short-circuits
  (single-repo routing, `approval.skip`, `no planner`, `unreviewed` /
  `coderabbit_off`, `low risk` `new` PRs, `PR fix round` `resolve` tasks, clean 3-way merges and no-diff resolve rounds skipping CLI
  review, `adopted PR`, `no worker run`, and `NoPR` schedule pushes) render in
  slate `Go (0 tok)` borders while active stages preserve their executor border
  under a status ring. It scopes run evidence and pre-worker stop detection
  (`recent`, current-attempt `Runs`, and `RunLeft`) to the current attempt across
  owner reset/retry using the latest pre-worker stage in `recent`/`Runs`, requires
  publishable worker outcomes (`ready_for_pr` or `unreviewed` without a failed
  check or failed/lost fix round) before marking `Published`/`Verified` worker
  stages `done`—deriving the stopped `Agent`, `Checks`, or `Review` stage from
  a failed fix run while preserving `skipped` (`adopted PR` / `no worker run`)
  across `Agent`, `Checks`, and `Review` when no worker run exists—advances
  `Queued`/`Fixing` records whose finished report sits in `snap.Done`
  (`Row.Done` / `Row.DoneTaskID`, read immediately via `Page.Left(DoneTaskID)`
  before the next pass collects `done/` when `StartedAt`/`FinishedAt` match the
  current `Task.Issued` attempt rather than an earlier `KeepOutputs` checkpoint) straight to `Open PR` (`publisher`
  `active` `"publishing"` while unpaused, or `Merged` `"pushing"` on `NoPR`,
  settling `PR fix rN` to `used`) when publishable and keeps the reached worker
  stage at `"finishing"` (or `"finished"` when paused) otherwise rather than
  regressing to `Agent` `"queued"`, surfaces `retrying in <d>` (`Row.RetryIn`) on `Queued`/`Fixing`
  worker stages, links navigable stages (`Plan` to `/record/<ID>#plan`, worker stages
  to `#live-progress`/`#live-checks`/`#live-rounds`/`#live-review` or finished
  `#agent-steps`/`#checks`/`#review`/`#rounds`/`#how-ended`, and `Open PR` to
  the validated `https` pull request URL), and draws four planar nested feedback
  arcs with live/historical loop badges (`replan ×N` top arc from `Approval`
  back to `Plan`, plus nested bottom arcs `check-fix k/MaxCheckFixes`,
  `review-fix k/1` (keeping `Review` `done` both live during the post-review
  fix turn as `"findings"` and once finished as `"fixed"` / `"clean"` /
  `"bypassed findings"`, and rendering `review-fix` in `unused`, `active`, or
  settled `used` states without review-cap `warn`), and `PR fix rN` returning
  to `Agent` in `unused`,
  `active`, `warn`, or settled `used` states, preserving zero counts from
  available `RunLeft.Rounds` trajectories before falling back to `store.Run`;
  each outer loop resets its inner loop counters—pending `Queued`/`Fixing`
  passes before `LiveRun` or `Done` reset both `review-fix` and `check-fix` to
  `0`, and each `review-fix` cycle resets `check-fix` to `0` in
  `countRoundCheckFixes` so the badge matches `Validator.CheckFixes()` and the
  live **Check fixes** gauge and never exceeds `MaxCheckFixes`, with
  `inferRunCheckFixes` returning `0` once `inferRunReviewFixes` is non-zero
  (`run.ReviewFixed`) on pruned runs and
  clamping single-cycle fallbacks to `MaxCheckFixes`). While a worker run (`out.stage/progress.json` on
  `Resume`, else `out/progress.json`) is in flight, it pins a prominent
  active-pass status banner (`#active-pass`: `Pass M · Round N`—or
  `Pass M · <stage>` before Round 1—mode `implementing` / `continue` /
  `fix round K`, live step, elapsed vs. budget, and live intra-round tokens)
  directly below the workflow diagram and renders
  **Current progress** (stage, round, step breadcrumb, optional single-step
  `Last step` usage kept separate from round and run accumulation, check/review status),
  live **Budget gauges** (`Time`, `Check fixes`, and `Tokens (in + out)`
  with `<progress class="meter">` bars and an `In … · Out … · Cache … (%)`
  breakdown subline when non-zero usage is present), a **Rounds (1..N)**
  trajectory table (`Input`, `Output`, and `Cache reads` columns matching Record
  Runs and Usage, isolating active-round rows to `RoundUsage` in Round 2+)
  combining completed rounds and the active round, **Current round checks**,
  **Streamed CodeRabbit findings** seen so far (`#live-review`), **Addressing in
  this round** (`#live-addressing`, rendered right above `Active log` on `/left`
  as well as below the record details panel on `/record/<ID>` whenever
  `Live.Addressing` is non-empty, using a stacked `<ul class="addr-list">` /
  `<li class="addr-item">` layout: a `.addr-head` flex-wrap metadata row with
  `.state fail`/`.warn` kind pill driven by exact literal kinds, optional muted
  `.addr-sev` severity, and optional monospace `.addr-where` styled with
  `min-width: 0; max-width: 100%; overflow-wrap: anywhere` so short handles stay
  on one line while long Go paths wrap cleanly without horizontal overflow in
  `.split` or `/left`, followed by a full-width `.addr-body` escaped via
  `{{short}}`/`{{plain}}`—rendering plain text for short single-line items and
  an expandable `<details class="addr-detail" data-disclosure="addr-<hex>">`
  with scrollable `<pre>` body persisted across live refreshes whenever `Detail`
  is present—without disturbing `#live-review`), and the scrubbed tail of the
  active step/check/review log. While only a planning pass
  (`<state>/plans/<record-id>.progress.json`) is in flight, `#active-pass`
  instead shows `Active <stage> pass`, the planning stage as its mode, the live
  step, and elapsed time (with no pass number, round, budget, or tokens) above
  **Planning progress** and its step log.
  Below the active run and latest-run details, `/record/<ID>/left` renders a
  current-attempt **Multi-pass overview** (total passes across route, hydrate,
  triage, plan, worker runs, continues, and PR fix rounds, cumulative rounds/time/tokens,
  and each pass's mode and outcome, scoped after the latest owner reset) and
  collapsible `<details class="pass-group" data-disclosure="pass-...">` sections
  (populated via `Page.TaskPasses` / `flow.Dirs.Passes`, preserving open/closed
  state across 5-second live refreshes) for each completed pass (`Pass 1`,
  `Pass 2`, …) with its `Rounds (1..N)` table, pass-scoped `Checks (1..N)`
  (with failed check log tails), agent step log tail, and pass-scoped `Review
  findings (1..N)`.
  For the last finished run, alongside any in-flight run when continuing or
  retrying (falling back to the matching archived pass via
  `matchingArchivedLeft` when a clean retry cleared `out/result.json`, and
  labeling the section as `Previous finished run` / `What its last run left`
  `previous finished pass` and `Last finished run's rounds (1..N)` whenever a
  live pass is active), it
  renders how the run ended, why, a **Tokens** breakdown (`In … · Out … · Cache … (%)`), the agent's
  summary, the finished **Rounds (1..N)** trajectory table, pass-scoped
  **Checks (1..N)** (`#checks`) and **Review findings (1..N)** (`#review`) in
  strict ascending `1..N` order—each collapsing earlier checked/reviewed rounds
  into `<details class="pass-group" data-disclosure="...">` disclosures keyed
  uniquely per pass, section, and round (persisted by `page.js`) with the latest
  checked/reviewed round rendered directly visible below without a dropdown
  (omitting dropdowns on single-round passes, showing a concise clean line when
  the latest review has 0 findings so earlier rounds stay accessible, rendering
  `Question:` verification probes as `question` warn pills alongside severity
  pills, and never accumulating rounds across separate worker passes)—the end
  of the last round's agent step log on a non-publishable run where no check
  failed, and the patch (`#patch`), collapsed by default inside `<details
  class="pass-group" data-disclosure="patch-<lower(recordID)>">` (persisted by
  `page.js`) with a `<summary class="pass-head">` displaying `The patch`,
  diff-derived file and `+add / -del` line counts (omitted when zero, such as on
  withheld patches), and a `truncated` warn pill when `PatchCut` holds, keeping
  the `PatchCut`/`PatchAt` note and colored `<pre class="diff">` (added, removed,
  and header lines in their own colors) inside `.pass-body`. Each part is cut to a size: each round's failed check log and the
  agent step log to their last `16 KiB` from a line start, each reviewed round's
  CodeRabbit log read to `8 MiB` and `100` findings per round, the patch to its
  first `256 KiB` at a line's end, and a reason, summary or finding to `2,000`
  characters. A part that looks like it holds a credential is withheld whole, a
  log's end too: a private key spans lines, and its lines alone don't look like
  one. What the result names but the
  outputs don't hold, such as a log a worker of its own user didn't hand
  over, is listed. While the record's task is running again, the view says a
  part may be the new run's. For a record pruned some days after it
  finished, the view says its files were cleared
  ([orchestrate](/workflows/orchestrate.md)). `agy-orchestrator show ID`
  prints the same active-pass header, live section, multi-pass summary,
  ascending per-round `Checks (1..N)` and `Review findings (1..N)` history for
  both the latest run and archived past passes, and scrubbed tails.

The `status`, `record`, and `left` templates wrap `<meta http-equiv="refresh"
content="30;...">` in `<noscript>` and mark `<main id="content">` with
`data-idle-refresh="1"`, while the page script (`page.ts`—whose type-stripped
output `stripTS(page.ts)` is enforced by `page_security_test.go` to match the
embedded `//go:embed page.js` verbatim with zero retained TypeScript generics)
performs in-place background DOM swaps every 5 seconds when `data-live="1"` is set
(on `status`, `record`, and `/left` pages while work is running, spinning—including
finished `Queued`/`Fixing` reports waiting in `snap.Done` (`Row.Done`) while
unpaused—live-planning, task-queued, locally approved awaiting pickup
(`Row.ApprovedPending`), an active pass running on a non-final non-`Dropped`
record (`Row.PassLive`), awaiting a scheduled retry—`Queued` or `Published`
with nonzero `RetryAfter`, including after `RetryCooldown` returns an empty
`RetryIn` until a pass clears `RetryAfter` or the state changes—or
`ModelWaiting`) and every 10 seconds when idle (`data-idle-refresh="1"` without
`data-live="1"`), refreshing immediately when a hidden tab becomes visible
(`visibilitychange`) and re-arming at the updated interval on DOM swaps whenever the
tab is visible and no text-entry/form control (`input`, `textarea`, `select`,
`[contenteditable]`), open `<dialog>`, `form[data-busy]`, or non-empty text
selection is active (focused links, buttons, disclosures, and `a.wf-stage` cards
inside `#content` never pause refresh, and `refreshLive` captures and restores
focus across DOM swaps by summary disclosure key/index, `a.wf-stage` column
class, element `id`, `a[href]` match index, or `form[action]` +
`input[name="id"]` + button index with `preventScroll: true` so clicking links
or buttons never stalls updates). Keyed `<details data-disclosure="...">` elements (such as
`data-disclosure="pass-errors"`, `data-disclosure="done-group"`, and
`data-disclosure="ticket-discussion"`) persist
their open keys per view in `sessionStorage` (`agy-page-scroll`) on captured
`toggle` events and restore across initial loads and `refreshLive` swaps by
`data-disclosure` key (falling back to positional index only for unkeyed
`<details>`), so appearing or disappearing error banners never collapse `Done`.
An action leads back to the page
with what came of it, so reloading shows the page rather than doing the action
again, and the page's own script preserves the exact
scroll position (anchored to the submitted panel so top banners don't shift it)
and open disclosures across form submissions and subpage
round-trips (and carries live Jira form edits into preview project-removal forms
so **Test** stays the Jira form's default submit action), switches repository
views, filters within the active view on input and posts star, repository
toolchain inference, repository, schedule and panel switch toggles in the
background on the Setup page (serializing per-form requests, keeping keyboard
focus when starring reorders rows, preserving unsaved Jira and Teams credential
or project edits when toggling their panel switches, announcing asynchronous
save failures with a `role="alert"` banner and a visible inline error beside the
rolled-back control)
without reloading or jumping scroll position,
applies and persists
the dark or light theme, and keeps the banner sticky under the top bar.

## How it looks

- **One column under a bar.** The bar holds the heartbeat, how the passes
  stand, the views (`Work`, `Archive`, `Usage` and `Setup`), **Pause orchestrator**
  or **Resume orchestrator** on `Work`,
  and a sun/moon theme toggle button. Below it come a count of what needs the
  owner, works, is open and waits, then the sections by urgency, with Needs you
  in a panel of its own.
- **A record is a row:** its ticket key and title linked together
  (`a.record-link`) to its record page, its repository (`OWNER/REPO` when known,
  else alias) and bound GitHub `@owner` badge (populated via the layer-safe
  `Page.Identity` callback without importing `internal/platform/app`) alongside
  why it is where it is (with the same identity badges in the Record header and
  facts), its live display state (`Row.DisplayState`) as a word in a pill (`Row.DisplayStateClass`), with a color and an icon beside it, when it
  changed, and its links and actions (including **View plan** to `#plan` on
  list rows awaiting approval with a plan or open questions).
- **Dark and light modes in a neutral high-contrast palette** (`<meta name="color-scheme"
  content="dark light">`). The `:root` default (and `html[data-theme="dark"]`)
  uses dark slate surfaces (`--bg: #0e1116`, `--surface: #161b22`, `--raised:
  #21262d`, `--line: #30363d`) with high-contrast light ink (`--fg: #f0f4f8`,
  `--muted: #9aa4b2`, `--faint: #808b99`) and sky-blue brand accents
  (`--brand: #38bdf8`, `--brand-ink: #38bdf8`, `--on-brand: #08121e`,
  `--accent: #0ea5e9`). `html[data-theme="light"]`, and `@media
  (prefers-color-scheme: light)` when `html:not([data-theme="dark"])`, apply a
  neutral cool-light palette (`--bg: #f6f8fa`, `--surface: #ffffff`,
  `--raised: #eef2f6`, `--line: #d0d7de`) with deep slate ink (`--fg:
  #111827`, `--muted: #4b5563`, `--faint: #5c6675`), royal-blue brand accents
  (`--brand: #1d4ed8`, `--brand-ink: #1d4ed8`, `--on-brand: #ffffff`,
  `--accent: #2563eb`), a subtle slate shadow on sticky banners, and
  contrast-tuned status tokens (`--need`, `--work`, `--done`, `--fail`) so
  pills, glyphs, diffs, doctor marks and buttons stay legible on light
  surfaces. Both palettes use `--accent` on the top bar border, `--brand` with
  `--on-brand` on primary button fills, active switch tracks and the geometric
  brand emblem (`.logo-bg` / `.logo-mark`), and `--brand-ink` on links, active
  view pills, focus rings and `published` badges within WCAG contrast. Clicking
  the top-bar `<button type="button">` (`aria-label="Light mode"`,
  `aria-pressed`) flips `document.documentElement.dataset.theme` and saves
  `"dark"` or `"light"` under `"agy-page-theme"` in `localStorage`, falling
  back on load to `window.matchMedia("(prefers-color-scheme: light)")`. The
  system's own fonts, and icons and a neutral geometric `agy-sdlc` logo drawn
  as inline SVG from a sprite in the page, mean nothing is loaded from
  anywhere.
- **Motion stays minimal and respects reduced motion:** a pulse on the
  heartbeat while unpaused, a spinner (`.glyph.spinning`) on both the Work row
  and the Record header while a claimed worker task (`queued`, `fixing`) runs
  (including one finishing across a pause) or an unpaused orchestrator step
  (`planned`, `verified`, or `found`/`triaged` unless `ModelWaiting` reports the
  model pool is full with no active `Row.LiveActive` or `ModelInFlight` call
  for that record) is in progress—keeping `found`/`triaged`
  rows genuinely queued behind a full model pool static (`Row.ModelWaiting` /
  `"waiting for model"`) while continuing `data-live="1"` polling and spinning
  inter-pass/handoff windows when pool capacity is free, keeping orchestrator
  steps static when paused or when the queue can't be read, and keeping
  queued-in-line tasks, finished records, and records waiting on a person
  (`approval` and `waiting` keep their static `hand` icon) static—alongside the
  workflow diagram's active stage spinner and active feedback-arc dash
  flow—and a 200ms slide when starring reorders repositories, all stopping where
  the system asks for reduced motion.
- **By keyboard and screen reader:**
  - a skip link past the bar, and a `main` landmark;
  - the current view marked `aria-current`, the theme toggle marked with
    `aria-label` and `aria-pressed`, and switches marked with `role="switch"`
    and `aria-checked`;
  - every field with its label and its help text tied to it
    (`aria-describedby`);
  - focus that shows;
  - every state said in words as well as color, so the icons are
    decoration, hidden from screen readers;
  - a link that opens elsewhere says so.
- **A field says when what is typed can't be right,** such as a Jira site
  that isn't https, with CSS alone (`:user-invalid`), before anything is
  sent. The page checks it again when it is.

*Why only hashed style and script, and no inline attributes:* the policy lets
in the page's own concatenated stylesheet (`styles/*.css`, inlined as one
`<style>` block with zero extra HTTP requests) and script (`page.js`, for scroll and disclosure
persistence, adaptive live/idle DOM refresh, live repository filtering and
starring, Jira preview removal sync, and theme switching) by their SHA-256
hashes, allows `connect-src 'self'` and
`form-action 'self'` for its own actions, and
nothing else, so any other script, event handler or `style` attribute is
refused. Tests render every
template and check each for any unapproved script, an event handler, a style
attribute, and a link anywhere but on the page, the page's own paths or https,
and every field for its label.

## What the owner can do on it

| Action | What it does | When it applies |
|---|---|---|
| Approve the plan | what `approve` and a `/approve` comment do, offered once the request is on the ticket, and not once approved here. It approves the plan the page showed alone: a ticket planned again since has a request the owner hasn't seen, and is refused | between passes |
| Continue | what `retry --id ID --continue` does, offered alongside **Retry** (`POST /<key>/record/<id>/continue`, or `POST /<key>/continue`) on both the main table and the record page only when `Row.Can("continue")` holds: a `waiting` record with no pull request, at least one counted run, unpruned outputs, and `Row.Continuable` (`Page.CanContinue`, wired to `Orchestrator.CanContinue` in `serve` to check `sameTaskScope` and `flow.Dirs.HasPatch`, hiding **Continue** when no resumable `change.patch` exists—such as after an unrecovered credential stop—or when the saved patch is from a stale scope), resuming from its last run's saved patch and approved plan on a fresh run budget ([orchestrate](/workflows/orchestrate.md)) | between passes |
| Retry | what `retry` does, offered for a record waiting for a person or declined, before a pull request: for an in-scope `waiting` record that already reached execution, starts a clean checkout preserving the approved `Plan` and `Discussion` (invalidating back to `found` if the ticket changed); otherwise restarts from `found` | between passes |
| Start over | what `retry --id ID --reset` does (`POST /<key>/reset`), offered as a destructive local reset (`.warn` + `retry` icon) on a `waiting` or `declined` record with no pull request: deletes the saved checkpoint (`change.patch`), attempt archives, and plan logs via `Orchestrator.ClearState` (`flow.Dirs.ClearReset`)—which cannot be undone or continued from—and clears `Kind`, `Risk`, `Plan`, `Questions`, `Discussion`, approval state and `Task` back to `found` without removing `AGY` | between passes |
| Pause | what `pause ID` does (`POST /<key>/pause-record`, `ActionPauseRecord`), offered (`.warn` + `pause` icon) for a record in `found` / `triaged` or whose task is queued or running (`queued` / `fixing`): a `found`/`triaged` record cancels any in-flight model call, one waiting in the queue leaves the queue, and a running worker task stops within seconds. Either way the record moves to `waiting` (`"paused by the owner"` for model steps, or `"The owner paused fix round N."` for a PR fix round), keeping its `AGY` label, plan, and checkpoint intact and not counted as a failure: a paused record without a pull request can resume via **Continue**, **Retry**, or **Start over**, whereas a paused fix round with a pull request hands the pull request to the owner so the round isn't planned straight back and resumes when the owner reviews it again | between passes |
| Cancel | what `cancel ID` does (`POST /<key>/cancel`, `ActionCancel`, `Row.Can("cancel")`), offered as an abort action (`.danger` + `x` icon) on every non-final, non-`dropped` pre-PR (`PR == 0`) record: first checks publisher state via `PublishedPR` when `Task.Kind == task.KindNew && !NoPR && Task.ID != ""`, persisting `PR`/`PRURL` and refusing with a pointer to `drop` pull request `#N` if an already-opened pull request is found (and refusing any record with `PR > 0`); otherwise removes the trigger label (`AGY`) or `repo:<repo>` when an active sibling remains (persisting `CancelPending` and `UnlabelPending` on unknown-outcome remote errors and setting `SuppressRepickup` when routing still matches the cancelled repository; leaving scheduled records unlabeled), cancels any queued/running task or active model call, invokes `Orchestrator.ClearState` (`flow.Dirs.ClearReset`) immediately when `!cancelPending` (or in `cancelSettledTask` once draining work settles before `intake` may reopen the ticket) to remove worker outputs, archived attempts, plan logs, and cached context while keeping the JSON record and telemetry, clears pending notes and retry/plan state, and closes the record to `closed` (`"cancelled by the owner"`) | between passes |
| Adopt a pull request / Adopt | what `adopt` does, from the Work view's form (`OWNER/REPO#N` or pull request URL) or the **Adopt** button on a `dropped` record, taking over an open pull request or reconnecting a dropped one ([orchestrate](/workflows/orchestrate.md)) | between passes |
| Drop | what `drop ID` does (`POST /<key>/drop`, `ActionDrop`, `Row.Can("drop")`), offered as a non-destructive neutral button (`unlink` icon) on non-final, non-`dropped` records with an open pull request (`PR > 0`, including `published`, `waiting`, `fixing`, and resolve `verified`; refusing `PR == 0` with a pointer to `cancel`, after checking `PublishedPR` on `KindNew`): cancels any queued/claimed fix round (`Pending`/`Cancel`, ignoring `done/` readability), clears `CancelPending`/`UnlabelPending`, moves to `dropped`, and posts a best-effort disconnect comment on GitHub while keeping the pull request, `agy/<KEY>` branch, JSON record, and `AGY` label intact so **Adopt** can reconnect it | between passes |
| Pause orchestrator | holds every pass and task start (`POST /<key>/pause`, `ActionPause`, `.warn` + `pause` icon) until **Resume orchestrator**, across restarts; a pass or a task already running finishes | at once |
| Resume orchestrator | lifts the global pause (`POST /<key>/resume`, `ActionResume`, `.ok` + `play` icon), and starts a pass within a minute | at once |

*Why approve, continue, retry and reset wait for the pass running:* all change a record,
which a pass may be changing too. `serve` runs them between passes, never
during one, and the page waits five seconds for that. Past five seconds it
says the action applies when the pass ends, and its record shows it then.
The CLI's `retry` (`--continue` sent as `ActionContinue` `"continue"`, `--reset` sent as `ActionReset` `"reset"`), `approve` (`ActionApprove`), `model pick` (`ActionModel`), `pause ID` (`ActionPauseRecord` `"pause-record"`), `cancel` (`ActionCancel`), `adopt` (`ActionAdopt`), `drop` (`ActionDrop`) and `schedule run` (`ActionScheduleRun`, alongside board-level `ActionRetry`, `ActionPause`, and `ActionResume`; `Kinds` lists the 11 board actions excluding `ActionScheduleRun`, while bare global `ActionPause` remains excluded from `requestKinds`) take the same way while the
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

The setup page, `/<key>/setup`, does what the setup commands do, through
the same code, so a machine sets up from either one, `init` and `start`
aside: the configs, the login and the token files in `~/.agy-sdlc`, and
agy's rules ([Running it](/tooling/operations.md)). It keeps nothing of its
own but a GitHub login under way.

| Part | What it shows | What it does |
|---|---|---|
| GitHub accounts | every configured account under `~/.agy-sdlc/accounts/*.json`: its ID, `@owner` handle, `App` vs `PAT` pill, bound repo count, live login health pill (`signed in`, `login needed`, `expired`, `not the owner`, or `wrong token type`), token renewal/expiry timestamps, and per-account **Edit** / **Remove** disclosures plus **Add account** | **Sign in** launches a per-account device flow at `/<key>/setup/login?account=<id>` (`app` mode, tracked independently per account and cancelled on `Close`) or verifies and saves a fine-grained PAT (`setup/account-token`, `token` mode) under the renewal lock without echoing tokens back; **Refresh repos** (`setup/account-refresh`) runs single-account `RefreshRepos` + `syncReposFor(ctx, id)` (matching `repo sync --account ID --refresh`); panel-level **Sync all repos** (`setup/accounts-sync`) refreshes and syncs every configured account for cross-account discovery and collision detection; **Edit** (`setup/account-edit`) updates auth mode, client ID, owner, commit author, optional `api`/`web`, and optional `review_bots`/`max_rounds`/`cap_label` overrides; **Log out** (`setup/account-logout`) forgets the saved login and token repo cache; **Remove** (`setup/account-remove`) defaults to safe non-force removal keeping saved secrets, with opt-in checkboxes for `--force` (unbind repos / ignore active records) and `--delete-secrets`; **Add account** (`setup/account-add`) creates a new App or PAT account (with optional immediate PAT verification and rollback on failure) |
| Global PR defaults | shared defaults from `~/.agy-sdlc/github-app.json` (`max_rounds`, `cap_label`, `review_bots`) inherited by every account unless overridden per account | **Save defaults** (`setup/defaults`) updates or clears shared PR defaults in `github-app.json`, matching `app set` |
| Repos | each repository from `orchestrator.json` and configured GitHub accounts, segmented by three view pills with live counts scoped to the active account filter and a `<n> shown` header badge: **Set up** (default, hiding unstarred synced repositories whose GitHub issues are off and that have no checks, setting, ambiguity or problem), **Starred** (`?repos=starred`, hiding all non-starred repositories) and **All** (`?repos=all`). A categorized **Account / Owner dropdown** (`<select id="repo-account-filter" name="account">`: `All accounts`, each configured account `<id> · @<owner> (<mode>) · N`, and `Needs account · N` (`_needs-account`, kept distinct from valid account IDs such as `all` or `needs-account`, covering all unbound or ambiguous repos where `Ambiguous` is set or `Account` is empty)) sits beside the search input (`?q=`, at most 100 characters) and filters live without reloading while persisting `?repos=...&account=...&q=` across URL updates and hidden `account_filter` fields on every repo POST form (with a `GET` form fallback when JavaScript is off). Each row uses a compact header with a leading **Star** button (`setup/star`, saved as `starred` in its entry; starring a complete repository with no `setup` or `checks` first infers them on GitHub, and an inference failure is ignored, so the star still saves) that posts `X-Requested-With: fetch` (`204 No Content`) in the background, updates pill counts, and moves newly starred repositories to the top of the list (and unstarred ones back to their config slot) without reloading or jumping scroll position, rolling back on failure; `OWNER/REPO` title metadata; an account/handle pill (or `Multiple accounts · pick one` / `Needs account` warning badge with a one-click inline **Bind account** selector posting to `setup/repo-account`); metadata tags (base branch, check count, active iteration limits, `checks sandboxed`, model, reviewers), two live-updating at-a-glance status pills—a **ticket sources** pill (`RepoState.SourcesLabel(Jira.Active())`: `Sources: GitHub + Jira`, `Sources: GitHub`, `Sources: Jira`, or `No ticket intake`) and a **CodeRabbit** pill (`RepoState.CodeRabbitLabel()`: `CodeRabbit: Deep + Verify`, `CodeRabbit: Deep`, `CodeRabbit: Standard + Verify`, `CodeRabbit: Standard`, `CodeRabbit: Verify only (drafts)`, or `CodeRabbit: Off (drafts)`)—checks summary, ignored PR checks, any error notice, and a right-aligned **Settings** disclosure trigger (`<details class="more repo-settings" data-disclosure="repo-settings-<name>">`). Expanding **Settings** opens a full-width 3-tab drawer (`role="tablist"` / `role="tab"` / `role="tabpanel"` with click and Left/Right/Home/End keyboard navigation, per-repo active-tab persistence across reloads and live updates, hidden-tab `invalid` auto-switching, and a clean stacked no-JS fallback): **General & Sources** (**GitHub account** selector, base branch, model override, and the **Ticket intake for this repo** card with live GitHub + global Jira description and the **GitHub issues** switch), **CodeRabbit** (a 3-card switch strip for **CLI & PR Review**, **Deep Review (`--deep`)**, and **CodeRabbit Verify** above the 2-column CLI review numeric caps—minor finding threshold and ticket review spend cap), and **Limits & Spend** (a 2×2 grid for check-fix turns, run duration cap, run token cap, and ticket token spend cap), with **Save settings** and **Infer toolchain** anchored in a bottom footer across all tabs. All 4 instant-save switches (`setup/tickets`, `setup/coderabbit`, `setup/coderabbit-deep`, `setup/coderabbit-verify`) post `X-Requested-With: fetch` (`204 No Content`, or `409 Conflict` on refusal) in the background, keeping a toggled row in view until the active view or filter changes and updating header pills, intake copy, and disabled/dimmed states live (toggling global Jira in the Jira panel updates every repo card's `Sources:` pill and intake copy live as well); row actions keep the active `repos` view, `account` filter, and `q` query | **Bind account** (`setup/repo-account`) or the Settings drawer **GitHub account** selector binds or reassigns a repository to one account deterministically, clearing `ambiguous` and refreshing cross-origin clone metadata just as `repo set NAME --account ID` does. **GitHub issues** (`setup/tickets`, as `repo issues` does) toggles GitHub issues for that repository while leaving global Jira routing intact; stopping keeps the repo, off, so issues already taken go on to the end. **CLI & PR Review** (`setup/coderabbit`, as `repo coderabbit` does) turns CodeRabbit CLI review on or off: off, changes go up unreviewed as drafts for the owner while preserving any saved `coderabbit_deep_off` preference, immediately disabling and dimming the **Deep Review (`--deep`)** card and visually dimming the 2 CLI numeric inputs (without HTML `disabled`, so saved overrides submit intact) while updating the header pill live. **Deep Review (`--deep`)** (`setup/coderabbit-deep`, as `repo coderabbit-deep` does) toggles `coderabbit_deep_off` (default on; disabled while Review is off, refusing `409 Conflict` server-side, counting opt-out as set up, and updating helper text and the header pill live). **CodeRabbit Verify** (`setup/coderabbit-verify`, as `repo coderabbit-verify` does) stays independently toggleable and PR-comment-only: on, ready pull requests for `medium`/`high`-risk tickets post `@coderabbitai verify` at most once per PR prior to Step 2 reviewer handoff without blocking handoff while CodeRabbit-side Verify setup remains manual per project (and enabling it counts the repo as set up). **Save settings** (`/<key>/setup/repo`) submits all 9 settings fields across all 3 tabs in one request via standard HTML `form="repo-settings-<name>"` association with zero nested `<form>` tags, and **Infer toolchain** (`/<key>/setup/infer`) re-inspects the repository's root files on GitHub and replaces its `setup` and `checks` in `orchestrator.json` (updating the row, **agy's rules** and the banner in place without reloading while preserving open state, active tab, and all 9 unsaved field edits), as `repo infer` does ([repoconfig](/modules/repoconfig.md)) |
| Scheduled prompts | each schedule in `orchestrator.json`: its repo, cadence (`once`, `daily at HH:MM` or `weekly on Mon at HH:MM`), whether it opens a pull request (`PR`) or pushes to its branch (`Branch only (agy/sched-<id>)`), its title, and an accessible **On / Off** switch (`role="switch"`), **Run now**, **Edit** and **Remove**, plus **Add a scheduled prompt** | the switch toggles `off` (`schedule on\|off`, posting `X-Requested-With: fetch` in the background without reloading), **Run now** queues an immediate run if none is currently active (`schedule run`), **Remove** deletes the schedule (`schedule remove`), and **Add a scheduled prompt** (or **Edit**) opens `/<key>/setup/schedule` to add or update a schedule (`schedule set`): cadence (`once`, `daily`, `weekly`), day (`Mon`–`Sun`), time (`HH:MM`), repo, title, prompt, and an accessible **Open pull request** switch ([orchestrate](/workflows/orchestrate.md)) |
| Jira | the site, email, cloud ID, and project switches, and whether a token is kept: a kept token shows as saved, with **Replace the token** opening a box for a new one, and with none kept the box is there to fill. Auto-discovered projects from the owner's Jira activity (`ListProjects`, synced on `serve` startup and whenever credentials are tested or saved, and cached in memory and in `jira-projects.json` under the state directory so `State()` makes no network calls) and manually added projects (`manual` in `jira-projects.json`) are shown as accessible on/off switches (`KEY — Name`, such as `PROJ — Example Project`), with a **Remove** button on manually added projects alone and an **Add project key** input below the switches ([tickets](/modules/tickets.md)) | **Test** asks Jira who the token is, lists active projects (`ListProjects`), and verifies any manually entered project keys (`Project`), through Atlassian's gateway for a token with scopes, which needs the cloud ID ([tickets](/modules/tickets.md)), and shows setup again with the discovered and newly tested project switches and what was typed, but the token, and a cloud ID only if it is one, so a token pasted into that box by mistake doesn't come back in the page; **Test and save** saves only what Jira takes (allowing credentials to be saved before any projects are selected), and only once the config is one `serve` takes: it writes the token to its file, mode 600, switches the config under one lock that everything in `serve` reading the two holds too, and caches the discovered and manual project lists (`jira-projects.json`). Newly auto-discovered projects from past activity default to off unless selected, whereas newly added manual projects default to on, keep a **Remove** button (`remove_project`) that deletes them from `manual` and `jira.projects`, and automatically graduate to auto-discovered (losing their **Remove** button) once activity is found for them. The site is kept as https and its host. A token left blank keeps the one saved, for the site, email and cloud ID it was saved for alone: the saved token goes nowhere else. With a cloud ID, the site is asked first, with no credential, which cloud ID is its own, and another site's is refused before the token goes anywhere; a site that can't say is trusted as the passes trust it, and the answer says so. A refusal says what to check: the cloud ID and the token's scopes, or, without a cloud ID, that a token with scopes needs one. Once Jira is set up, **Stop taking Jira tickets** turns it off, as `jira off` does, and **Take Jira tickets** on: off, it takes no new tickets, those it took go on to the end, and every setting and the token stay as saved |
| Agent models | how a ticket's model is chosen: the default (implement) model, the plan model (`agent_model.plan`, falling back to the repo's model, the default, or built-in `gemini-4-neon-high`), the hydrator model (`agent_model.hydrator`, falling back to built-in `gemini-4-hydrogen-high`), with the built-in defaults when none is set, and the rules, one a line | **Save** sets the default, the plan model, the hydrator model and the rules, as `model set` does: each rule is a kind, a risk or both, which may name a repo, then `=` and the model, the first that fits winning, and a refused save shows setup again with what was typed, and why. **The models agy lists** asks agy what it can run, as `model list` does, on a page of its own |
| Context hydrator | attachment file size, total size, file count, and live MCP turn token ceiling (`max_file_mb`, `max_total_mb`, `max_files`, `max_tokens`) for automatic Jira/GitHub context hydration, plus an optional `MCP: N tool(s) enabled` pill when MCP tools are enabled | **Save** saves `hydrator.limits` in `orchestrator.json` (preserving `hydrator.mcp`), taking effect on the next pass, as `hydrator set` does; **Hydrator MCP settings** opens `/<key>/setup/hydrator/mcp`, reading only cached `hydrator-mcp.json` in `State()` (no network/subprocesses), where **Sync MCP tools** (`POST /<key>/setup/hydrator/mcp/sync`) refreshes standalone/plugin server discovery, collapsed per-server `<details>` panels show read-looking tools and collapsed nested `write / unverified` disclosures with switches defaulting OFF, and **Save** (`POST /<key>/setup/hydrator/mcp`) updates `hydrator.mcp` (`HydratorMCPForm`) as `hydrator mcp set` does ([hydrator](/modules/hydrator.md)) |
| Notifications | whether macOS notifications are on | an accessible on/off switch (`POST /<key>/setup/notify-on`) and a test notification, so macOS asks its permission before a notice that matters; one that doesn't go says what to allow: terminal-notifier, or Script Editor where it isn't installed, under System Settings, Notifications |
| Teams | Microsoft Teams channel webhook status (`not set up`, `off`, or `posts to its channel`) and whether a webhook URL is saved | an accessible **Post to Teams** switch (`POST /<key>/setup/teams-on`) and **Test** / **Test and save** form (`POST /<key>/setup/teams`) that validates and tests the incoming webhook URL before saving to `~/.agy-sdlc/secrets/teams-webhook` (`0600`) without ever echoing the saved URL back ([notify](/modules/notify.md)) |
| agy's rules | the rules agy needs that its settings lack: `mcp(*)` in `permissions.deny`, and in `permissions.allow` to write in the work root and to run the checks a repo config lets it run | **Add them**, as `agy-rules --write` does: they join `permissions.allow` and `permissions.deny`, and everything else in the file stays, with the file as it was kept beside it |
| The config files | a link to edit each: the orchestrator config, global PR defaults (`github-app.json`), and every configured GitHub account (`kind=account&name=<id>`) | an editor of the file's JSON, which saves an edit once what reads the file would load it, as `edit` does, with the browser's CRLF line ends saved as LF, as the CLI writes them, and shows a refused one again as typed, with why. Jira's site, email, cloud ID and token file change only through the Jira form, which tests the token with them. A file holding what looks like a credential isn't shown, and an edit holding one isn't saved: a secret goes in a file of its own, which the config names |
| Checks | | every check `doctor` makes, with how to fix what fails |
| Restart or stop | | **Restart**, under launchd alone, once the configs are ones `serve` would start with, stops the orchestrator for launchd to start again, so a setting changed by hand takes effect. **Stop**, always, ends it, as `stop` does, so the terminal is needed only to start it: under launchd it removes the job's file first, so it doesn't start at the next login, then ends `serve` with exit code 0, which launchd doesn't start again ([launchd](/modules/launchd.md)); elsewhere it ends `serve` as Ctrl-C does. A file that won't go keeps the orchestrator running, to say so. Either way the page goes with it, and its answer leads nowhere |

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
  from another site. Board action forms take `4 KiB` at most (`maxForm`),
  standard setup forms take `16 KiB` (`maxSetupForm`), and JSON/schedule/MCP
  setup forms (`setup/edit`, `setup/schedule`, `setup/hydrator/mcp`) take
  `256 KiB` (`maxEditForm`), and a record's ID must be
  one a record can have.
- **Every answer** forbids frames, plugins and other origins
  (`Content-Security-Policy: default-src 'none'`, with the page's own
  stylesheet and script let in by their SHA-256 hashes), sends a referrer to
  its own origin alone
  (`Referrer-Policy: same-origin`), so the key never leaves in a `Referer`,
  and is never cached. No referrer at all would refuse every action: under
  `no-referrer` a browser sends a form's POST with `Origin: null`, even to
  the page itself. The header alone sets it, and no page's HTML has a
  `<meta name="referrer">`, which a browser takes in the header's place.
- **The link never goes on a command line,** where every user's `ps` would
  show it: `agy-orchestrator page` and `start` hand it to `osascript` on its
  standard input ([launchd](/modules/launchd.md)).

## JSON and SSE API (`/<key>/api/*`)

Alongside the server-rendered HTML views, `Page` serves a loopback JSON and SSE
API under `/<key>/api/*` behind the same `Host == Addr`, constant-time
`/<key>/` prefix, `Cache-Control: no-store`, `X-Content-Type-Options: nosniff`,
`X-Frame-Options: DENY`, and `Referrer-Policy: same-origin` guards:

- **Read endpoints (`GET` / `HEAD`):** `/<key>/api/board` (Work board snapshot
  matching `Page.status`, including `PRReview` display states, actionability
  ordering, and `@owner`/`OWNER/REPO` identity metadata),
  `/<key>/api/records/{id}` (unified record payload merging `/record/{id}` and
  `/record/{id}/left` with live run overlay, reversed history, stacked
  `addressing`, declarative semantic `workflow` graph with rolled-up module
  states `fail > need > active > done > todo`, `live`, `livePlan`, `left` with
  classified `patchLines`, `multiPass`, `pastPasses`, `checkHistory`,
  `reviewHistory`, and `patchStats`), `/<key>/api/archive` (windowed, filtered,
  paginated finished records at `50`/page), `/<key>/api/usage` (`usage.Summary`
  DTOs), `/<key>/api/setup` (sanitized `SetupState` without tokens or webhook
  URLs), `/<key>/api/setup/login?account={id}`, `/<key>/api/setup/models`, and
  `/<key>/api/setup/file?kind=&name=`.
- **Write endpoints (`POST`):** `/<key>/api/actions/{kind}` for all 11 board
  actions (`Kinds`), and `/<key>/api/setup/{action}` covering every multi-account,
  repository, Jira, Teams, model, hydrator/MCP, schedule, config-file,
  `agy-rules`, notification, `doctor`, and `restart`/`stop` action. Every
  `POST /<key>/api/*` requires exact `Origin == "http://"+Addr`,
  `Sec-Fetch-Site: same-origin` when sent by the browser, and
  `Content-Type: application/json`, enforces `http.MaxBytesReader` caps
  (`4 KiB` board actions, `16 KiB` setup forms, `256 KiB` `edit`/`schedule`/
  `hydrator/mcp` payloads), rejects malformed or trailing JSON, scrubs untrusted
  strings via `plain()` and external URLs via `httpsURL()`, and never echoes
  submitted secrets (tokens, webhook URLs, or non-UUID `cloudId` inputs).
- **SSE stream (`GET` / `HEAD` `/<key>/api/events`, optional `?record=<id>`):**
  clears the per-request write deadline via `http.NewResponseController` (applying
  a finite per-frame write deadline while flushing so stalled readers cannot pin
  subscriber slots), bounds concurrent subscribers (`32`) in a mutex-protected
  broker closed by `Page.Close()` on shutdown; `HEAD` returns after writing
  headers without emitting frames, while `GET` emits an immediate `heartbeat`
  frame, coalesced revision notifications after API mutations (`board`, `setup`,
  `record:<id>`), and periodic revision ticks (`1.5s` while live work is active,
  `10s` when idle).

- **Embedded TypeScript SPA (`/<key>/v2/`, `web/` -> `dist/`):** `spa.go`
  embeds `dist/` (`//go:embed all:dist`, built via `make ui` and verified with
  `make ui-test`, committed so Go-only builds need no Node toolchain) behind
  `Host == Addr`, constant-time `/<key>/`, and a strict Content Security Policy
  (`default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self';
  img-src 'self' data:; font-src 'self'; form-action 'self'; frame-ancestors
  'none'; base-uri 'none'` — zero `unsafe-inline`, zero `unsafe-eval`, zero
  external hosts, zero `dangerouslySetInnerHTML`). Asset requests under
  `/<key>/v2/assets/*` reject traversal and missing files with `404`; navigation
  routes rewrite `./assets/` to `/<key>/v2/assets/` so deep routes work under
  `base-uri 'none'`. The SPA renders the responsive `240px` sidebar shell (with
  heartbeat card, pause/resume toggle, live `Needs you` badge, Adopt PR modal,
  `Auto / Light / Dark` theme switcher, SSE connection indicator, and
  bottom-right toast stack), Work board, Archive, Usage, and the unified Record
  workspace (merging `/record/:id` and `/record/:id/left` into 5 instant
  client-side tabs—**Workflow & Live**, **Overview & Plan**, **Checks & Review**,
  **Patch Diff**, and **Passes**—with a dynamic N-stage SVG workflow diagram
  computing orthogonal status vs. executor micro-tags, rolled-up dotted
  Go-package outlines, docked `hydrator` call/return arrows, and arrival-fanned
  feedback arcs; smart auto-follow live log tails; stacked `#live-addressing`
  items; inline model override via `/<key>/api/setup/models`; and
  `color-mix()` unified diffs) backed by `/<key>/api/*` and `/<key>/api/events`.

## What a ticket says stays text

Titles, reasons, plans, what a run left and errors can say anything a
ticket, a model or the agent wrote. `html/template` escapes all of it; format characters that
could reorder it on screen, such as a right-to-left override, are dropped
with control characters; and only an `https` URL with no credentials in it
becomes a link, opened with no referrer. Tests plant each.
