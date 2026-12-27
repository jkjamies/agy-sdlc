---
type: Package
title: flow
description: Shared GitHub publishing, round planning, PR adoption/observation, and output/pass reading and pruning used by both the CLI and the orchestrator.
tags: [publisher, resolver, shared]
resource: internal/publisher/flow
sensitivity: internal
bundle: agy-sdlc
status: draft
generated: { by: human:jkjamies, at: 2026-11-05T23:00:00Z }
verified:
  - { by: human:jkjamies, at: 2026-11-11T18:55:00Z }
  - { by: agent:antigravity, at: 2026-11-16T20:50:00Z }
---

# flow

`internal/publisher/flow` holds the GitHub-side work, importing only
`internal/platform/` and `internal/publisher/` (never `internal/orchestrator/`
or `internal/orchestrator/store`), organized across cohesive files
(`publish.go`, `publish_change.go`, `publish_record.go`, `publish_threads.go`,
`round.go`, `round_comments.go`, `round_handoff.go`, `pr_record.go`, `left.go`,
`progress.go`, `prune.go`) so that the `agy-worker` commands and the
[orchestrator](/workflows/orchestrate.md) run the same code.

| Function | Does | Described in |
|---|---|---|
| `Publish(ctx, appConfig, task, repoConfig, dirs)` | puts a result on GitHub, step by step (normalizing `repoConfig` with `WithDefaults` so review-held defaults apply even on zero-value configs), recording each step in the publisher's own state. A record is for one run, named by when its task was issued, and another run's starts over, done or not. A finished record returns `ErrAlreadyPublished` along with itself, which the orchestrator takes as success after a crash. For a normal new pull request (`KindNew` without unreviewed/bypassed/review-held/UI-unverifiable holds), `Publish` opens the pull request (as a draft where supported, or ready on no-draft repos) and adds `agent-authored` without requesting human reviewers yet; Step 2 in `PlanRoundWith` requests reviewers once CodeRabbit review and checks settle on Ready. For a resolve task (`task.KindResolve`), it checks via `prState` right after obtaining the GitHub client that the target pull request is still `PROpen` on GitHub—returning `ErrPRNotOpen` before `NeedsHuman` `publish.Escalate`, holding (`setUnreviewed`), pushing, watermark updates, or thread/comment replies if it already merged or closed; posts at most one consolidated top-level pull request comment per round—either `publish.RoundHandoff` (via `publish.Escalate` / `publish.EscalateDraft`, carrying `HandoffMarker`, `CheckMarker`, and non-omitted `CommentMarker` lines before `AgentMarker`, listing fixed/declined check and comment outcomes once and `needs_person` items once under `Needs a person:`) when any item needs a person or the round is held, or `publish.RoundReply` when checks and/or owner comments are answered without handoff—and reconciles `answered_checks` and `owner_comment_id` (or `answered_comment_ids` when `pr.skipped_comment_id` left an earlier oversized comment unanswered) in `prs/<repo>-<N>.json` (`Published.ChecksAnswered`, `Published.CommentsAnswered`) for positive non-truncated IDs (or, on a whole-round `NeedsHuman` result carrying owner comments, escalates via `publish.Escalate` and advances `owner_comment_id` / `answered_comment_ids` with `Published.CommentsAnswered` for positive non-truncated IDs without posting a separate reply); and records deduplicated per-thread/round CodeRabbit dispositions (`Published.ReviewStats` and `Published.ReviewDispositions` keyed as `<nodeID>:<round>` in `prs/<repo>-<N>.json`) for answered `by_coderabbit` threads (`fixed` → `Accepted`, `invalid` → `Rejected`, `needs_person` or `NeedsHuman` handoffs → `Escalated`). On a base-sync resolve task (`pr.base_sha != ""`), it verifies `result.merge_parent == pr.base_sha` and `publish.OnBranch` on `base_ref`, pushes a 2-parent merge commit (`SyncMessage` with `Agy-Sync:` when `pr.IsPureSync()`—no review threads, failing checks, or top-level owner comments—triggered the round, or `FixMessage` with `Agy-Round:`), and updates the pull request's sync watermarks (`synced_head` set to the pushed merge commit, `synced_base`, `synced_draft`, `draft_synced`, `clean_merge_head` only for non-draft verified clean pure syncs whose prior head already had settled Ready CodeRabbit review coverage in `reviewed_head`, `counted_heads`, or `clean_merge_head`, `approved_sync_at`, and `sync_comment_id`) in `prs/<repo>-<N>.json`. An unreviewed result is published too, held and handed to the owner, and `Published.Unreviewed` says why (scrubbed via `publish.Scrub` before shortening). A result that modified review-held paths (the union after applying `cfg.Held` to both `Result.ProtectedFiles` and `Pushed.Held` from `publish.Push`, recorded as `Published.HeldFiles` and `Published.Protected` via `publish.ProtectedSummary`), bypassed blocking local CodeRabbit CLI findings (`Result.HasBypassedBlocking`, `Published.Bypassed` via `publish.BypassedSummary`), or ended with `StatusUnverifiable` local UI verification under `mode: "gate"` (`Published.UIUnverified`) is also held as a draft (`Held: true`, converting an already-ready pull request back to a draft via `publish.EnsureDraft` before `Push` and `publish.EscalateDraft` on handoff when a resolve round pushes review-held changes) and handed to the owner with `needs-human`, while `StatusFailed` under `mode: "gate"` is refused outright and all three holds are refused on a branch-only scheduled task (`NoPR: true`, verifying git-staged held files via `Change.BeforePush` before `git push` and scrubbing filenames via `publish.Scrub`). For a branch-only scheduled task with none of those holds, it verifies the parent is on `BaseRef`, pushes the commit to `ScheduleBranch` (`agy/sched-<id>`), and finishes without opening a pull request | [publish](/workflows/publish.md) |
| `PlanRound(ctx, appConfig, repoConfig, dirs, number)` / `PlanRoundWith(..., RoundOptions)` | decides on a pull request's review, top-level owner comments (`owner_comment_id`, `answered_comment_ids`, and `publish.CommentMarker`, scrubbing comment bodies via `publish.Scrub` before clipping into cap-handoff reasons), and base-sync state (checking `publish.Behind` against live `baseRef.target.oid`—including on `CONFLICTING` pull requests so a head that already contains `base_sha` clears stale conflict timestamps and waits as already synced while GitHub recomputes `mergeable`—alongside conflict settle timestamps and lifecycle gates, forcing an explicit sync with `RoundOptions{Sync: true}`, threading normalized triage risk via `RoundOptions.Risk` into `resolve.Policy.Risk`, gating `Policy.AskReview` on `cfg.EffectiveReviewProvider() == "coderabbit" && !cfg.CodeRabbitPROff` (and suppressing `Policy.AskVerify` when `review_provider` is explicitly `"agy"` or `"off"`), and passing `cfg.CodeRabbitMinSeverity` into `Policy.MinBotSeverity`), collects deduplicated CodeRabbit GitHub review heads and bot thread severities via `resolve.CollectReviewTelemetry` into `Plan.ReviewTelemetry` (updating `counted_heads` / `counted_threads` in `prs/<repo>-<N>.json`), marks CodeRabbit-authored threads with `ByCodeRabbit`, and writes a fix or base-sync task file (calling `resolve.HydrateCheckLogs` in `planResolveTask` only when planning a fix round with checks rather than on idle PR polls, and including `pr.comments` `P1`… for pending top-level owner comments)—fitting `pr.comments` (`fitPRComments`, dropping standalone-oversized comments first when other comments exist and recording `pr.skipped_comment_id` so later comments reach the worker without advancing `owner_comment_id` past the skipped comment, and otherwise dropping highest-`CommentID` comments first) and keeping each failing check's `Summary` (up to `4000` runes) ahead of `Text` (`CheckRun.text` or hydrated GitHub Actions job log tail, capped at `64 KiB` per check and fitted shortest-first while preserving trailing failure lines via `fitJSONStringTail` against `queue.EncodeItem` (indented `queue.Item` JSON) within `queue.MaxItem` (`256 KiB`))—while tracking failures per `head_sha` on thread/check/comment fix rounds and per `(head_sha, base_sha)` on pure base syncs; hands the pull request off; transitions a settled draft to ready for review without requesting configured reviewers (Step 1: `Decision.MarkReady` → checkpoint `ready_at` then `publish.MarkReady`, setting `Plan.MarkedReady`); on Ready, asks CodeRabbit to review (`Decision.Ask`) and/or verify (`Decision.AskVerify`, when `ReviewBot != ""`, `cfg.CodeRabbitVerify` is enabled, `review_provider` is not `"agy"` or `"off"`, and `Risk` is `"medium"` or `"high"`)—posting each due comment separately after `publish.CheckOutgoing` and persisting `asked_at` and `verify_asked_at` independently in `prs/<repo>-<N>.json` so a mid-pass failure retries only the missing comment; or completes Step 2 reviewer handoff (`Decision.HandOffReview` → `publish.RequestReview` then `publish.Comment` with `publish.ReadyNote`, persisting `ready_handed_off: true` and setting `Plan.Promoted`). It records when it first saw each head and any planned sync metadata in `prs/<repo>-<N>.json`. It returns a `Plan` with the decision, the task, `HandedOff`, `MarkedReady`, `Promoted` or `Asked`, `ReviewTelemetry`, `HumanReview` (from `resolve.EvaluateHumanReview`), and the reason | [resolve](/workflows/resolve.md) |
| `ObservePR(ctx, appConfig, repoConfig, dirs, number)` / `ObservePRWith(..., PRReviewSeen)` | fetches a pull request snapshot and extracts any not-yet-counted CodeRabbit PR review heads and bot thread severities into `PRReviewObservation` (updating `counted_heads` / `counted_threads` in `prs/<repo>-<N>.json` and honoring extra `PRReviewSeen` sets from `store.Record`), used on initial PR adoption and best-effort before a pull request closes or merges | [orchestrate](/workflows/orchestrate.md) |
| `State(ctx, appConfig, repoConfig, number)` | whether a pull request is open, merged or closed | |
| `HandOff(ctx, appConfig, repoConfig, dirs, number, why)` | labels a pull request for the owner, assigns it to them, takes the draft the agent opened out of draft, unless it is held, and says why | |
| `Adopt(ctx, appConfig, repoConfig, dirs, number, agentOpened)` | checks an open pull request on GitHub against the adoption gates, records `Adopted`, `Origin`, `FullName`, and its head `Branch` (seeding `owner_comment_id` past existing pull request comments and setting `ready_handed_off: true` when `!agentOpened && !rec.Adopted && !pr.IsDraft` so external already-Ready pull requests skip re-pinging reviewers while adopted Draft pull requests run the full Draft → Step 1 → Ready → Step 2 flow and reconnected agent PRs keep their recorded state) in its identity-scoped checkpoint `prs/<repo>-<hash>-<N>.json` (preserving matching legacy `prs/<repo>-<N>.json` without sharing across origins), puts `agent-authored` on it, and posts the takeover comment | [orchestrate](/workflows/orchestrate.md) |
| `PublishedPR(ctx, appConfig, task, repoConfig, dirs)` | checks the locked `published/<id>.json` checkpoint for `task.Issued` (and queries `publish.FindPR` on GitHub when a push commit was recorded with `PR == 0`) so pre-PR callers can detect an already-opened pull request | [orchestrate](/workflows/orchestrate.md) |
| `Disconnect(ctx, appConfig, repoConfig, number)` | posts the disconnect comment on a pull request when the owner drops it | [orchestrate](/workflows/orchestrate.md) |

`Dirs` names two places:
- **`Outputs`**, the worker's state root, holding its results, patches and
  logs. Nothing in it is trusted, and `flow` only reads it except when
  `Dirs.ClearReset` and `Dirs.Prune` delete checkpoints, pass archives, and
  plan logs during owner reset and pruning. `Dirs.Result(id)`
  reads one task's result, refusing one that names another task, so the
  orchestrator can count what its run used. `Dirs.HasPatch(task)` opens the
  task's outputs through `os.OpenRoot` with `O_NONBLOCK` and checks that a
  regular `result.json` (up to 1 MiB, matching `task` via
  `Result.MatchesScope` on ID, repository and ticket scope) points to a
  regular, non-empty `change.patch` (up to 16 MiB) before automatic
  `task.Failed` retry, `Orchestrator.Continue`, or `resumePlanned` accepts a
  checkpoint continuation
  ([orchestrate](/workflows/orchestrate.md)). `Dirs.Left(id)` reads what a
  task's last run left, for the [page](/modules/page.md) and `show`
  (including `Mode`, `StartedAt`, and `FinishedAt`, the summed non-negative `Usage` from `Result.Usage()`, the full
  `Rounds` (`1..N`) chronological `RoundSummary` trajectory with clamped
  non-negative `Usage`, per-round checks, each round's first failing check log
  tail (`RoundSummary.Failed`/`Tail`/`TailAt`, bounded to `16 KiB` from a line
  start and scrubbed via `leftText`), and each reviewed round's parsed
  CodeRabbit NDJSON findings (`LeftReview.Findings` with `LeftFinding.Question`
  from `Finding.IsQuestion()`, bounded to `8 MiB` read and `100` findings per
  round and scrubbed via `leftText`),
  plus the last `16 KiB` tail, from a line start, of the last round's
  `agent_log` step trail on a non-publishable run that ended without a
  failing check). `Dirs.Passes(id)` reads archived worker passes (`[]PassLeft`)
  from `<state>/<id>/attempts/<seq>/` in ascending sequence order through
  `os.OpenRoot`, skipping symlinks and non-directories and applying the same
  per-round parsing, regular-file `O_NONBLOCK` checks, size caps, and `leftText` /
  [secretscan](/modules/secretscan.md) credential redaction as `Dirs.Left`.
  `Dirs.LatestAttemptResult(id, issued)` reads the newest confined regular
  `attempts/<seq>/result.json` with a non-zero `FinishedAt` matching `issued`
  so rolled-back `KeepOutputs` continuations can still report their spent
  telemetry without overwriting `out/change.patch`. Unlike `Dirs.Left`,
  `Dirs.Passes`, and `Dirs.Progress`, it (like `Dirs.Result`) returns a raw
  decoded `task.Result` without scrubbing model or text fields—callers must not
  render it directly as if it were a `Dirs.Left` value, and the accounting
  caller bounds and scrubs the fields it retains.
  `Dirs.Progress(taskID)` checks `out.stage/progress.json`
  first (for an active `Resume` continuation) before `out/progress.json` (for a
  standard or `<id>-r<seq>` pull-request round), carrying `Issued`, `Mode`,
  scrubbed `Model`, clamped `ReviewStats`, clamped non-negative
  run-wide `Usage`, active-round `RoundTokens`/`RoundUsage`, optional clamped
  single-step `LastStepUsage`, scrubbed and bounded `Addressing`
  (`scrubProgressAddressing` applying `secretscan.Found` before and after
  `task.ClipProgressLine` normalization on single-line fields and before and
  after unclipped `task.ClipProgressDetail` / `task.ClipProgressLine`
  normalization on multiline `Detail`, bounded by `task.MaxProgressAddressing`,
  `task.MaxProgressDetailRunes` per item, and
  `task.MaxProgressDetailTotalRunes` across all items), cumulative
  `AgentSeconds`/`CheckSeconds`/`ReviewSeconds`, and per-round
  `RoundSummary.Usage`, and `Dirs.PlanProgress(recordID)`
  reads `<state>/plans/<record-id>.progress.json` together with its step log tail;
  `ActiveTaskID(rec, snap)` (taking a decoupled `ActiveRecord` snapshot) and
  `TaskQueueStatus(taskID, snap)` resolve the in-flight task ID and distinguish
  waiting vs claimed queue items for `"queued"` and `"fixing"` states. Everything read from `Outputs` (results,
  archived pass logs, patches and progress snapshots) is opened strictly as regular files
  inside the target directory via `os.OpenRoot` with `O_NONBLOCK`, never a
  link or FIFO, and the files named only by validated relative names; the
  display and progress readers (`Dirs.Left`, `Dirs.Passes`, `Dirs.Progress`,
  and `Dirs.PlanProgress`) cut text to a size (logs from a line start, patches
  at a line's end), scrub via `leftText` and [secretscan](/modules/secretscan.md),
  and withhold whole any part that looks like it holds a credential (also
  synthesizing a concise, scrubbed `Left.HandoffSummary` via
  `buildHandoffSummary`), whereas
  `Dirs.Result` and `Dirs.LatestAttemptResult` return raw decoded `task.Result`
  values for accounting callers to bound and scrub. On `KindNew` pull requests,
  `Dirs.PRAuthor` (wired to zero-tool headless `DefaultPRAuthor` in
  `cmd/agy-orchestrator`) optionally drafts a title, summary, or filled repo
  PR template discovered read-only from `BaseSHA` via `Change.OnBaseClone`
  (`discoverPRTemplatesAtBase`), failing open to deterministic
  `publish.Title` / `publish.Body` on any error or `CheckOutgoing` refusal. `Dirs.ClearReset(target)` clears a
  `PruneTarget`'s plan logs, `attempts/` pass archives, cached hydrated context
  (Layer 1 native items/attachments and Layer 2 MCP items/overflow files)
  under `<own>/context/<lower(record-id)>/` (`pruneContext`), and saved checkpoints under `Outputs.State`
  via `os.OpenRoot` when the owner explicitly resets the record, removing plan
  logs and non-active task directories first and returning before deleting the
  active task's saved checkpoint if cleanup fails. `Dirs.Prune(target)` clears what a
  finished `PruneTarget`'s tasks left (including `attempts/` and cached `context/`), for the orchestrator's pruning
  ([orchestrate](/workflows/orchestrate.md)): each task's state and outputs, the
  publisher's records and planned rounds, the pull request's resolver record,
  and `<state>/plans/<record-id>.progress.json` plus
  `<state>/plans/<record-id>-{hydrate,route,triage,plan}.steps.log` plan files. It finds the tasks
  by `PruneTarget.TaskID`, `PruneTarget.RunIDs`, and the names its pull request's rounds leave,
  touches only names a task ID or record ID can have (`task.ValidID`), under roots that must be
  absolute, and removes a link rather than follow it.
- **`Own`**, the publisher's state: its records, planned rounds
  (`<repo>-<hash>-pr<N>-r<seq>` scoped by canonical web `origin` and
  `owner/repo` `full_name` via [task](/modules/task.md) so distinct PR
  identities never share task files, failure attempts, worker outputs, or
  publish markers while retries within the same PR identity reuse them), locks
  and scratch clones, and for each pull request (`prs/<repo>-<hash>-<N>.json`,
  scoped by canonical web `origin` and `owner/repo` `full_name` while
  preserving matching legacy `prs/<repo>-<N>.json` for `https://github.com`;
  once a legacy checkpoint records `origin` or `full_name` it is not shared
  across origins or rebound repositories, though an unmigrated
  `https://github.com` legacy checkpoint with empty `origin` and `full_name`
  matches any `https://github.com` repository sharing the same alias and pull
  request number, so `PlanRound` or `Adopt` after a rebind can reuse it and
  record the new identity on it; queried via `Dirs.PRAccountFor` /
  `Dirs.PRAccount` and pruned by `PruneTarget.PRURL`)
  when it first saw the
  head (`at`), when Step 1 marked it ready (`ready_at`), whether Step 2
  reviewer handoff completed (`ready_handed_off`), when it asked CodeRabbit to
  review (`asked_at`, reset when `head_sha` advances) and verify
  (`verify_asked_at`, persisted across head changes), the monotonic round
  sequence (`round_seq`, plus `round_seq_head` while a round on that head is
  planned and not yet completed), conflict settle
  timestamps (`conflict_first_seen`, `conflict_base_seen`, `conflict_base_sha`),
  base-sync and owner-comment watermarks (`synced_head`, `synced_base`,
  `synced_draft`, `draft_synced`, `reviewed_head`, `clean_merge_head`, `approved_sync_at`, `sync_comment_id`,
  `owner_comment_id`, `answered_comment_ids`, `owner_review_at`, plus pending sync state including `planned_draft_sync` and `planned_sync_draft` while a sync round is in flight), any handoff it
  hasn't finished, whether it holds a change that requires owner promotion
  (unreviewed, bypassed blocking CLI findings, or modified review-held files),
  and whether the owner adopted it (`Adopted`) and on which head
  branch (`Branch`). The held flag is set when an unreviewed, bypassed-blocking,
  or review-held-path change goes up, and never cleared:
  it keeps a draft one, for the owner to make ready. `Adopted`, `Branch`,
  `ready_at`, `ready_handed_off`, and `verify_asked_at`
  stay across head changes.

`PlanRound`'s errors from acting on GitHub wrap `ErrActing`, so the
orchestrator counts those toward a handoff and simply retries a failed
read. Every call acts as the owner, with their login, renewed when it is
due ([app](/modules/app.md)).

On a single-user pilot they can share a root. In production `Own` belongs to
a user the worker can't write as. Every file the package writes is created
fresh under a random name and renamed into place, so a link planted where a
fixed temporary name would go can't redirect it.

Each takes the locks its command used to take: the task's lock for
`Publish`, and the pull request's then the task's for `PlanRound`. Callers
don't need to know them.
