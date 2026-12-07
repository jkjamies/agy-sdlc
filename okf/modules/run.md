---
type: Package
title: run package
description: The coordinator behind agy-worker run, wiring workspace setup, agent turns, peer validator verification, live progress, and verified patch packaging behind Execute.
tags: [worker, loop, prompts, layout]
resource: internal/worker/run
sensitivity: internal
bundle: agy-sdlc
status: draft
generated: { by: human:jkjamies, at: 2026-10-16T04:36:00Z }
verified:
  - { by: human:jkjamies, at: 2026-11-10T22:00:00Z }
  - { by: agent:antigravity, at: 2026-11-16T15:52:00Z }
  - { by: agent:antigravity, at: 2026-11-17T15:54:00Z }
---

# run package

`internal/worker/run` coordinates the loop that [run](/workflows/run.md) describes
end to end, wiring checkout and checkpoint setup ([workspace](/modules/workspace.md)),
agent prompts and headless `agy` turns ([turn](/modules/turn.md)), and peer
post-turn verification ([validator](/modules/validator.md)) into live progress
snapshots (`progress.json`) and verified `change.patch` + `result.json` packaging.
This concept covers the `Execute` API and the combined round behaviors; the work
and state root directory layout (`Layout`, `New`, `Within`, `Overlap`, `Paths`)
lives in [layout](/modules/layout.md).

## API

- `Execute(ctx, task, config, layout, deps) (task.Result, error)` runs one
  task and writes `result.json`, the patch and the logs. The error is non-nil
  only when `result.json` couldn't be written; every other problem is an
  outcome.
- `Deps` are the effects: the agent, which runs a turn and says which model
  it runs on, the reviewer, clone, `PrepareMerge`, `PrepareSeedMerge`, `DiffDir`
  (`MakeDiffDir`, creating a task-scoped `/tmp/agy-diff-*` read-only directory on
  base syncs and resumed base-branch advances and removing it when the run ends),
  `LogDir` (`MakeLogDir`, creating a
  task-scoped `/tmp/agy-logs-*` read-only directory where failed local setup/check
  logs, resumed checkpoint check logs, and full `KindResolve` check outputs and
  oversized owner pull-request comments are
  staged as `0600` fenced files when truncated inline), `ContextDir` (`MakeContextDir`,
  forwarding any worker-staged `/tmp/agy-ctx-*` read-only attachment directory
  into `turn.Prompts`), exec, the clock,
  `ReadOnlyDirs` (any worker-staged read-only directories outside the checkout
  that `read_scope_readonly.md` explicitly permits inspecting with read and search
  tools while keeping writes denied), and the sleep that waits out a review the
  CLI refused for its rate limit.
  `DefaultDeps` wires the real ones, and tests replace them all. `Sandbox`,
  when the worker has one, wraps each setup command and check for a repo
  that sets `sandbox_checks` ([seatbelt](/modules/seatbelt.md)). The run
  wraps every one before anything runs, and fails if any can't be, or if
  there is no `Sandbox`.
- The real exec runs a setup command or a check in the checkout, with exactly
  the environment it is given, and logs its output and errors. It runs in
  its own group, which is stopped at the command's timeout and killed once
  the command exits, so nothing it started outlives it. Tests of its own
  hold it to that.

## Prompts

- **`brief`** (new tasks) and **`resolveBrief`** (fix rounds and base syncs,
  formatting `prompts/comments_section.md` for top-level owner comments and
  `prompts/sync_brief.md` and `prompts/sync_rules_only.md` when
  `pr.base_sha` is set):
  - They state the rules of the run (`prompts/rules.md`, formatting the embedded
    `prompts/read_scope.md`, `prompts/read_scope_readonly.md`,
    `prompts/protected_scope_hard.md`, `prompts/protected_scope_held.md`,
    `prompts/protected_scope_none.md`,
    `prompts/command_scope.md` and `prompts/command_scope_none.md` templates):
    edit files only inside the checkout and read files only inside the checkout
    plus any worker-staged `Deps.ReadOnlyDirs` (such as a base sync's
    `/tmp/agy-diff-*` chunk directory or staged check log `/tmp/agy-logs-*`
    directory, which `read_scope_readonly.md` explicitly permits reading and
    searching while keeping writes denied; `<appDataDir>`, `~/.gemini`,
    `~/.agy-sdlc`, arbitrary `/tmp` paths and all other host paths stay
    denied),
    never use git to change anything, keep edits tightly scoped to the ticket
    and approved plan in `brief`—or to pull request feedback, failing checks,
    and base-sync harmonization in `resolveBrief` (allowing edits outside the
    original ticket or plan when needed for feedback or semantic harmonization,
    and leaving a clean three-way-merged tree untouched when none is needed)—while
    matching existing formatting in touched files and avoiding drive-by
    reformatting, import reordering, cleanup, or refactoring of untouched
    surrounding code, keep away from the hard-protected paths
    (while allowing review-held paths such as instruction files, `.agents/`,
    `**/CODEOWNERS` and `.coderabbit.yaml`/`.yml` when the ticket or owner
    comment calls for it, noting that modifying them opens or keeps a held
    `needs-human` draft pull request for the owner), never
    write literal credentials, API keys, tokens or private-key blocks into files
    (constructing synthetic credential-shaped test inputs dynamically at runtime),
    never invoke MCP tools (`call_mcp_tool`, `list_resources`, `read_resource`), run
    only the exact single-command lines listed in the prompt plus (when sandboxed)
    standalone repo-relative `ls [-1|-a|-l|-F|-R]`,
    `find <dir> [-maxdepth N] [-mindepth N] [-type f|d] [-name <exact>]`,
    `grep -rn|-rl|-n [-E|-F] [-i] [-w] [-c] [--] 'pattern' <path>...` (single-quoted
    or safe double-quoted patterns without `$`, `` ` ``, `\`, or `!`, using `--`
    before quoted patterns starting with `-`), `mkdir [-p]`,
    `mv [-f]`, and `rm -f|-rf|-fr` without globs, quotes outside `grep` patterns, chaining or
    substitutions (leaving full repo gates like `make ci` to the worker when not
    listed), and answer with the JSON the schema asks for. When `pr.base_sha`
    is set, `sync_brief.md` lists any conflicted non-protected files and every
    numbered diff chunk of Change B (`MergeBase..HeadSHA`) and Change A
    (`MergeBase..BaseSHA`, plus `index.txt` when present), instructing
    the agent to read the actual code diffs rather than commit titles or file
    names, resolve conflict markers, and either apply semantic harmonization
    edits or leave the clean 3-way merged tree untouched (`0` extra edits).
  - They point at whichever instruction files exist in the checkout while noting
    that checkout boundaries and the exact command list override broader shell
    examples in repo docs.
  - *Why the file boundaries, commands and MCP tools are restricted:* headless
    agy soft-denies any unpermitted tool call and can end its turn with no
    structured output when a read, command or MCP call is refused.
  - **`ThreadReminder` and `SyncReminder`** (embedded from
    `prompts/thread_reminder.md` and `prompts/sync_reminder.md`) follow Round 2+
    feedback prompts on resolve and pure base-sync tasks so the final JSON report
    still lists every thread, failing check, and pull request comment.
- **`continuationPrompt` and `denialRecoveryPrompt`** (embedded from
  `prompts/continuation.md` and `prompts/denial_recovery.md`): `continuationPrompt`
  resumes an `agy` conversation up to `3` times per round (`maxContinuations`,
  with `5s`, `15s`, `45s` backoff via `r.sleep`, bounded by remaining
  `max_duration` and context cancellation) when a turn hits a transient failure
  (`ExitCode != 0`, `Envelope.Status == "ERROR"`, or a first `Stalled > 0`,
  stopping early after two consecutive stalls without progress) without timing
  out or hitting a permission denial;
  `denialRecoveryPrompt` resumes the same `conversation_id` at most once per
  outer round when `agy` exits `0` without structured output because a tool call
  was auto-denied (`len(ag.Denied) > 0`), naming the denied rule(s) and any
  optional `secretscan`-scrubbed offending command/tool call details strictly
  inside the randomized `DENIALS` fence without raw stderr text, forbidding retrying them, and asking the agent to finish inside
  the checkout and return the required JSON report. Both require an established
  `conversation_id` and intact `HEAD`, protected paths and token/time budgets.
- **A task's plan, target hints, and discussion,** when it has them, follow the ticket in
  fences of their own (`PLAN`, `PLAN-TARGETS`, and `DISCUSSION`, with `DISCUSSION` bounded to
  12 KiB). The plan is labelled as a suggestion that the ticket and the
  repository's instructions outrank, and discussion rounds stay untrusted
  ticket text. On `KindNew` tasks with `Task.PlanTargets`, `execute` resolves
  live per-target blob drift against `BaseSHA` via `Workspace.ResolvePlanTargets`
  before Round 1 and hands the resolved hints into `Prompts.PlanTargets` for
  Round 1 `Brief` (and `ResumeBrief`) while `fixResetPrompt` clears
  `Prompts.PlanTargets = nil` so Round 2+ `FixResetBrief` omits `PLAN-TARGETS`
  in favor of `CHANGED-FILES`.
- **`resumeBrief`** (embedded from `prompts/resume_brief.md` and, when
  `BaseRef` advanced past the saved patch's `base_sha`, `prompts/resume_sync.md`)
  builds Round 1's prompt when `task.Resume` is true: it keeps the full `brief`
  (including the approved `PLAN` and `DISCUSSION`), appends a randomly fenced untrusted
  `LAST-REPORT` block generated by `checkpointReport` (stating whether the
  restored `change.patch` already passed repository checks via `PatchVerified`
  or holds unverified partial edits, and quoting the previous run's first
  failing check tail up to 12 KiB, blocking CodeRabbit findings, preserved
  `logs/seed.json` note, or stop reason), cites the staged read-only `<logDir>/seed-check.log` path
  whenever the checkpoint's check log exceeded the inline tail cap, appends the
  3-way merge conflict list (`CONFLICTS`) and read-only diff chunk manifest
  (`DIFF-MANIFEST` for Change B's saved patch and Change A's upstream `BaseRef`
  changes) whenever `PrepareSeedMerge` ran (or `CONFLICTS` alone when direct
  `Apply` restores files that already hold conflict markers), and instructs the agent to inspect
  the current working tree with file and search tools (without running git
  commands), resolve any 3-way conflict markers, harmonize with upstream
  changes, and finish fixing what remains rather than starting over. On `KindResolve`, `resolveBrief` also stages any check
  with `Text` (`CheckRun.text`), `Summary` exceeding `4 KiB`, or aggregate
  check output exceeding `maxThreads` (`64 KiB`, shrinking inline summaries so
  every check ID and staged path remains visible) into `<logDir>/check-<id>.log`,
  and stages any top-level owner pull-request comment exceeding `maxAsk` (`6 KiB`)
  or shortened by aggregate `maxThreads` budgeting into `<logDir>/comment-<id>.log`,
  formatted through `prompts/comment_item_header.md` and `prompts/comment_staged_log.md`,
  redacted via [secretscan](/modules/secretscan.md) (`Found`) by rule name only
  and wrapped in a fresh random fence.
- **`fenced`** wraps untrusted text in `<<<LABEL-<random>` and
  `LABEL-<random>>>>`. The random part is 26 characters, 130 bits, from
  `crypto/rand`'s `Text` for each fence, and any copy of the marker is
  stripped from the text, so text can't close its own fence and append
  instructions.
- **`checkFeedback`, `unresolvedConflictFeedback`, `symlinkFeedback`, `secretFeedback` and `reviewFeedback`**
  (`prompts/feedback.md`, `prompts/conflict_report.md`,
  `prompts/markerless_conflict_report.md`, `prompts/symlink_report.md`,
  `prompts/symlink_feedback.md`, `prompts/secret_report.md`,
  `prompts/secret_feedback.md` and `prompts/review_feedback.md`) quote a failed
  local check or post-merge setup command's last 8 KiB of output (and whenever
  the full log exceeds `8 KiB`, read via `os.OpenRoot` + `O_NONBLOCK` regular-file
  verification, stream-scan the unclipped log in overlapping `1 MiB` chunks for
  credentials before bounding raw output—up to `maxStagedLog` `8 MiB`,
  retaining `4 MiB` head + middle omission notice + `4 MiB` tail—in `<logDir>`,
  credential-withheld behind a rule-only placeholder and randomly fenced, and
  cite its read-only file path after the fenced report), paths still carrying 3-way conflict markers or
  unresolved markerless conflicts, offending symlink paths, `path (rule)` credential
  findings (never matched text, instructing removal or runtime-constructed
  synthetic test fixtures), or the actionable non-dismissed blocking and `minor`
  CodeRabbit CLI findings (`F1`…, at most 24 KB, formatted by
  `FormatNumberedFindings` with `Title`, `Comment` first as primary critique,
  and distinct `CodegenInstructions` underneath under a `Suggested fix`
  optional untrusted-hint label, dropping secondary hints then remaining hints
  if total exceeds `24 KiB` before clipping), as a fenced untrusted report.
  `reviewFeedback` instructs the agent to verify each finding's `Comment`
  adversarially against the current code, repository-agnostic instructions and
  contracts, and alignment with the approved ticket and plan scope before
  modifying code, treat `Suggested fix` as an optional untrusted hint (ignoring
  it if invalid or out of scope and keeping fixes minimal), revert incidental
  formatting hunks or bank out-of-scope/formatting-surfaced findings as
  `invalid`, never apply a suggestion that introduces a bug or violates a
  contract, fix valid in-scope bugs, race conditions and security findings, and
  return a per-finding verdict (`fixed`, `invalid` for mistaken findings,
  code/repository-contract contradictions, out-of-scope pre-existing
  code/behavior outside the approved ticket and plan, or speculative/far-fetched
  edge cases violating no security boundary, data-integrity invariant or
  repository contract—making zero file edits and citing the scope/plausibility
  rationale in `note`, or `needs_person` for owner decisions including approved
  ticket or plan conflicts) in `Report.Findings`.
- **`ThreadReminder`** follows every fix-round prompt of a resolve task that
  carries review threads, failing checks, or top-level owner comments, so the
  final answer covers every `T1`…, `C1`…, and `P1`… item, while pure base-sync
  prompts (`pr.base_sha` with no threads, checks, or comments) append
  `SyncReminder` instead.
- **`FixResetBrief`** (embedded from `prompts/fix_reset.md` in [turn](/modules/turn.md), setting
  `Prompts.ManifestOnlyContext = true` so hydrated context stays a compact
  1-line manifest plus staged `/tmp/agy-ctx-*/*.md` paths rather than
  re-inlining multi-KB dumps)
  seeds a fresh `agy` conversation between fix rounds whenever
  `Validator.VerifyRound` returns `KindRetry` after a completed edit turn
  (`Report.Outcome == "done"` or `"blocked"`) and `round.ContextTokens >=
  budget.ResetContext()` (default `80,000`; `0` disables automatic resets).
  `runner` clears `conversation = ""`, marks the next `task.Round` with
  `ContextReset: true` (logging a `context-reset` header into
  `logs/agent-<N>.steps.log`), and passes the base `Brief` (starting from base
  `Brief` rather than `ResumeBrief`'s stale `LAST-REPORT` on `Task.Resume`) or
  `ResolveBrief` (omitting `MergePrep`/`SeedConflicts` conflict-resolution
  instructions once merge conflicts are cleared), a randomly fenced rolling
  history of the last 3 rounds' `Verdict` + clipped `Report.Summary`, up to 200
  `validator.ScrubPaths`-sanitized changed file paths, prior `KindResolve`
  thread verdicts/notes (`r.threads`), and the failing check/review `Feedback`
  through idempotent `Runner.FollowUp`, while `UsageTracker` tracks cumulative
  usage independently per `conversation_id` so `Result.TotalTokens` sums across
  all conversations in the run.

## Inside the loop

- **The model and per-turn token deltas.** Before the first round the run asks
  the agent which model its rounds run on, through [agy](/modules/agy.md)'s
  `Resolve`, and the result names it. It asks in the task's own state
  directory, not the checkout, so nothing the repository holds is read for it.
  An answer that doesn't come stops nothing: the result names no model, and
  `model.log` says why. On resumed `--conversation` turns for any seen
  `conversation_id` (across fix rounds, in-round continuations, and soft-denial
  recovery, regardless of `num_turns`—including calls that still report
  `num_turns <= 1` after an aborted or stalled first turn), `agy` reports
  cumulative conversation usage totals rather than single-turn increments, so
  `runner` tracks the last cumulative `agy.Usage` per `conversation_id`
  (`UsageTracker`) and charges only non-negative deltas (`max(cur - prev, 0)`)
  to the turn, `Round.Tokens` / `Round.Usage` (input plus output for the
  budget), and `Result.TotalTokens`—falling back to standalone usage only when a
  `conversation_id` has not been seen before or any counter resets below its
  previous cumulative value (or advancing the baseline via `UsageTracker.AddDelta`
  when a stalled/timed-out turn returns accumulated `step_update` fallback usage
  with `Run.UsageIsTurnDelta`). Live `step_update` callbacks
  take turn-accumulated `TurnProgress.Usage` directly when `TurnDelta` is `true`
  (and compute cumulative deltas against `baseUsage` on terminal `result`
  events) into `intraUsage`/`intraTokens` while recording the latest single
  step's usage separately in `Progress.LastStepUsage` (reset on
  `beginRoundProgress`), and completed turns fold into run-wide
  `runUsage` and per-round `roundTokens`/`roundUsage` (reset at each round start
  in `beginRoundProgress`), keeping cumulative `Usage`/`TotalTokens`,
  active-round `RoundTokens`/`RoundUsage`, and per-step `LastStepUsage` distinct
  and monotonic in `progress.json` across `agent`, `checks`, and `review`.
- **Checkpoint continuation (`task.Resume`).** Before touching `p.State`
  (recovering any interrupted `out.prev` swap first), `loadCheckpoint` opens
  `p.Out` via `os.OpenRoot` and reads regular `result.json` (up to 1 MiB,
  verifying `prev.MatchesScope(t)` on task ID, repository and ticket scope),
  regular non-empty `change.patch` as named by `prev.Patch` (up to 16 MiB), and
  the last round's failing check tail (12 KiB inline plus up to `maxStagedLog`
  `8 MiB` via `readBoundedRootRegular` for staging and `logs/seed-check.log`
  preservation), blocking CodeRabbit findings, `prev.ReviewedFiles` per-file
  content digests, unresolved finding fingerprints (`prev.OpenFindings`, falling
  back via `checkpointOpenFindings` to blocking and minor findings from the last
  completed review log), prior bypassed findings (`prev.BypassedFindings`,
  restored by `restoreReviewCheckpoint` into `r.bypassedFindings`,
  `r.seenFindings`, and `r.res.BypassedFindings` with `Occurrences` and
  owner-decision dispositions intact),
  `prev.MarkerlessConflicts` (validated relative paths with `prep_entry` or
  `head_oid` snapshots, failing closed when exceeding 512 entries),
  `prev.ConflictSeparators` (validated relative paths with per-width
  `marker_size`, `max_parent_lines`, and SHA-256-hashed `hunks`/`parents`
  neighbor digests, failing closed when exceeding 512 paths, 16 widths per path,
  duplicate widths, 512 contexts, or valid digest format),
  preserved `logs/seed.json` note (with `source` restricted to the worker's own
  labels, paired with optional `logs/seed-check.log`), or `prev.Reason`—opening every checkpoint file via
  `O_RDONLY|O_NONBLOCK` (`openVerifiedRegular`) and verifying both
  `got.Mode().IsRegular()` and `os.SameFile(info, got)` on the opened descriptor
  before reading so a replaced FIFO cannot block the worker slot. If loading fails while
  `p.Out` already exists on disk, `Execute` returns `needs_human` with
  `Result.KeptCheckpoint` set without deleting `p.Out`. Otherwise
  `workspace.PrepareResumeDirs` keeps both `p.Out` and `<state>/<task>/attempts/`
  intact on disk while staging the resumed run's logs, patch and result in
  `out.stage`, and `finish` validates checkpoint metadata, falls back from
  indented to compact JSON if needed, checks the encoded `result.json` size
  against `workspace.MaxCheckpointResult` (`1 MiB`) before writing (aborting the
  stage with `Result.KeptCheckpoint = true` and preserving `p.Out` intact on any
  size/validation error rather than truncating conflict evidence or overwriting
  the previous checkpoint), and atomically swaps `out.stage` into `p.Out` via
  `out.prev` (`workspace.CommitCheckpointDir`) only once the replacement
  checkpoint is written (leaving `p.Out` untouched on any crash or write error).
  Non-resumed runs call `workspace.PrepareCleanDirs`, which clears the checkout
  and prior task state while preserving `<state>/<task>/attempts/` before
  creating `p.Out/logs`. After cloning
  `BaseRef`, running `Setup`, and snapshotting protected paths, `applySeed`
  writes the saved patch to a `0600` temporary file in `p.State`: when
  `r.seed.baseSHA` is non-empty and differs from the current `BaseRef` tip
  `r.res.BaseSHA`, it fetches `r.seed.baseSHA` (`gitx.Repo.EnsureCommit`),
  stages and commits the saved patch onto `r.seed.baseSHA` in a temporary index
  (`gitx.Repo.CommitPatch`, pre-validating paths, modes and added credentials
  regardless of `.gitignore`), runs `PrepareSeedMerge` onto `r.res.BaseSHA`
  ([gitx](/modules/gitx.md), stopping `needs_human` before `agy` if any
  protected path has a 3-way conflict, materializing clean merges and conflict
  markers into `WorkTree` while keeping `HEAD` at `r.res.BaseSHA`, and staging
  pre-chunked Change B and Change A diffs in `diffDir`), scans merged/staged
  paths with `ConflictMarkersWithSeparators` against `r.res.BaseSHA` and
  `r.seed.baseSHA` using adapted `prev.ConflictSeparators` baselines
  (adding any saved markers or leftover separators to `prep.Conflicts`,
  carrying unresolved separator baselines into `prep.ConflictSeparators` or
  `r.ws.SeedSeparators` when `PrepareSeedMerge` also conflicted on the same
  path, clearing `CleanTreeSHA`, and binding `mergeHeadSHA` to `r.seed.baseSHA`
  so markers or leftover separators carried inside `change.patch` cannot hide
  behind `seedCommitSHA` when an unrelated or clean upstream commit merges),
  carries over any still-unresolved
  `prev.MarkerlessConflicts` entries whose base blob did not advance in
  `BaseRef` (`carrySeedMarkerless`, merging them into `prep.MarkerlessConflicts`
  and `prep.Conflicts` and clearing `CleanTreeSHA`), and enables post-merge
  `Setup` refresh and `UnresolvedConflicts` verification across rounds—falling
  back to 2-way `InspectPatch` and `Apply` against `r.res.BaseSHA` when
  `r.seed.baseSHA` matches `r.res.BaseSHA` or cannot be fetched (finishing
  cleanly with `needs_human` if that fallback conflicts, and scanning applied
  paths with `ConflictMarkersWithSeparators` using `prev.ConflictSeparators`
  into `r.seedConflicts` and `r.ws.SeedSeparators`, plus still-unresolved
  `prev.MarkerlessConflicts` entries via `UnresolvedConflicts` into
  `r.seedMarkerless`, with per-round `unresolvedConflicts` re-checking changed
  paths alongside tracked `r.seedMarkerless` and `r.ws.SeedSeparators` paths and retaining any detected
  marker or leftover-separator paths in `markers` so saved conflict markers,
  leftover conflict separators, newly introduced
  markers, and markerless conflicts alike still surface in `resumeBrief`'s
  `CONFLICTS` section and gate agent handoff, checks, `lastVerifiedPatch`, and
  publishing). After removing the
  temporary file, `applySeed` immediately checks protected-path fingerprints and
  patterns, symlinks (including ignored paths and parent segments), added
  credentials (`secretscan.Added` or `secretscan.AddedAll` against both bases on
  a 3-way seed merge, lazily including authoritative base blobs of all paths
  touched by the diff so moved or split files carry over pre-existing fixture
  tokens) and `HEAD` before Round 1 starts as a fresh `agy`
  conversation with `resumeBrief`.
  If a resumed attempt ends non-publishably without packaging a new patch
  (`r.res.Patch == ""`), `finish` validates `r.seed.patch` (`ensureSeedVerdict`,
  isolating the `r.seed.baseSHA` fetch budget from local git inspection and
  falling back to a fail-closed git-diff parser and `secretscan.Added` on early
  clone or setup failures): when `r.seed.patch` passes static checks except for
  binary hunks or unchanged context lines whose base commit could not be
  verified, `finish` skips committing `out.stage`, keeps the existing checkpoint
  in `p.Out` (`Result.KeptCheckpoint = true`), writes the failed attempt's
  result to `<state>/<task>/last-result.json`, and archives the attempt's
  staged logs and result via `workspace.ArchivePass` before removing
  `out.stage`; `finishWithPatch` also records
  still-unresolved markerless conflicts onto `Result.MarkerlessConflicts` and
  hashed conflict-separator baselines onto `Result.ConflictSeparators` when
  saving a non-publishable checkpoint (other than `lastVerifiedPatch` snapshot
  fallbacks), and otherwise `finish` commits `out.stage`
  over `p.Out`, preserving `r.seed.baseSHA` on `Result.BaseSHA` (and clearing
  `PatchVerified` if `BaseRef` had advanced), `r.seed.markerlessConflicts`
  on `Result.MarkerlessConflicts`, and `r.ws.Seed.ConflictSeparators` on
  `Result.ConflictSeparators` while restoring `change.patch`,
  `logs/seed.json` and `logs/seed-check.log` only when the seed is safe and
  withholding any unsafe or credential-bearing seed patch while reporting only
  matching rule names.
- **Fingerprints, review-held paths, and base-sync verification.** A sha256
  (with executable-mode tag) of every file under each hard-protected path and
  review-held path—including `**/name` wildcard patterns across in-checkout
  directory symlinks—taken straight off disk
  (`snapshotContext` / `snapshotFilteredContext`, observing context cancellation
  and failing closed if a shared `maxSnapshotVisits` traversal budget is
  exceeded across repeated acyclic symlink aliases)
  after setup and compared after every step to catch additions, edits, mode
  changes, and deletions. Hard-protected edits stop immediately as
  `needs_human`; review-held edits whose disk fingerprint changed must also
  appear in `gitx.Changed` (refusing `.gitignore`-hidden edits as `needs_human`),
  and git-tracked review-held edits are recorded in `Result.ProtectedFiles`
  (stopping `needs_human` on `t.NoPR` branch-only tasks, and otherwise publishing
  as a held `needs-human` draft pull request). On a base sync
  (`pr.base_sha != ""`), `PrepareMerge` (with `Repo.HeldFn`) first refuses any
  3-way conflict on a hard-protected path (including moved-aside `~` file/directory collisions) with
  `needs_human` before `agy` starts, seeds `reviewedFiles` right after
  `PrepareMerge` (`seedMergeReviewedFiles`, reading exact Git paths via
  `snapshotReviewedTargets` and keying non-colliding entries by `NormalizedPath`)
  when `pr.prior_reviewed` is set with current working-tree content
  digests (`<perm>:<sha256>`, `"missing"`, or `"mode:..."`) for diff paths
  against `base_sha` excluding both unresolved `MergePrep.Conflicts` and any
  paths modified relative to `head_sha` during the base merge
  (`repo.Changed(ctx, head_sha)`) so prior-reviewed PR content untouched by the
  sync is treated as already reviewed while newly merged code and unreviewed PRs
  stay unseeded, runs
  post-merge `cfg.Setup` whenever the merge was conflict-free or once conflicts
  are resolved (`refreshMergeSetup`, clearing `mergeSetupTree` before executing
  `Setup` so a failed setup followed by a revert re-runs cleanly), and `inspect`
  calls `VerifyProtectedMerge` and `VerifyHeldMerge` after every step so upstream `base_sha` changes
  to hard-protected and review-held paths pass through verbatim while any hard-protected agent edit or rollback is
  refused and any review-held agent edit or conflict resolution is captured in
  `Result.ProtectedFiles`, checks `UnresolvedConflicts` on merge-touched files (feeding
  remaining conflict markers and untouched markerless/binary conflicts back up
  to `budget.CheckFixes()`), always runs `cfg.Checks` even when `agy` made `0`
  extra edits, checks symlinks and `secretscan.AddedAll` against both `head_sha`
  and `base_sha`, records `Result.MergeParent = pr.base_sha` (allowing a `0`-byte
  patch when the working tree equals `head_sha`), sets `Result.CleanMerge = true`
  without running the CodeRabbit CLI only when both the pre-check tree hash
  (`TreeSHA`) and post-check tree hash (`PatchWithTree`) equal
  `MergePrep.CleanTreeSHA`, and passes `--base-commit <pr.base_sha>` via
  `Reviewer.ReviewWith` when conflicts were resolved or harmonization edits were
  made.
- **Patches.** `gitx.Patch` stages the tree into the worker's own index and
  diffs it in binary against the base. For a ready result, the patch packaged
  before the review is the one written, after an identical patch is packaged
  again once the review is done.
- **Step logs, live progress, and ceilings.** Each round checks the remaining
  `max_duration` immediately before each `agy` turn (both the initial turn and
  each continuation attempt after `canContinue`), caps `RunTurn` to that
  remaining budget, streams live step breadcrumbs to `logs/agent-<N>.steps.log`
  (recorded as `Round.AgentLog`, with each in-round continuation logged to
  `logs/prompt-<N>-cont-<K>.txt`, `logs/agent-<N>-cont-<K>.json`,
  `logs/agent-<N>-cont-<K>.stderr.log`, and `logs/agent-<N>-cont-<K>.steps.log`
  and appended to `logs/agent-<N>.steps.log`), streams `coderabbit review
  --agent` stdout live line-by-line to `logs/review-<N>.ndjson` with incremental
  findings surfaced immediately, and maintains an atomic `0600` `progress.json`
  snapshot under `r.p.Out` (`out.stage/progress.json` during `task.Resume`,
  `out/progress.json` otherwise, removed once `result.json` is written) tracking
  lifecycle stages (`cloning`, `setup`, `agent`, `checks`, `review`), round
  numbers and completed `Rounds` summaries, active step/check/review state,
  bounded `Addressing` items (`r.activeAddressing`—seeded on `task.KindResolve`
  startup from `t.PR` threads, comments, and failing checks via
  `validator.ScrubFindingText` before clipping, carried across `beginRoundProgress`
  through `agent` and `checks`, updated from `Outcome.FixItems` on review-fix
  retries, and cleared on `StageReview` or non-review-fix retries),
  rate-limit waits, live intra-turn token usage, and budget ceilings, and finishes
  cleanly as `needs_human` (packaging any safe working-tree patch via
  `finishWithPatch`) if `max_duration` is spent before a turn starts or expires
  mid-turn.
  When a round ends in `task.Failed` after agent execution with `HEAD` intact and
  zero protected-path edits, `failCheckpoint` (for `task.KindNew` failures,
  preferring non-empty working-tree edits or else `lastVerifiedPatch`) and
  `failWithVerifiedPatch` (for the denied-tool `sameTree` review-round case,
  keeping `verifiedPatch`) return a `withPatch` `task.Failed` ending so
  `finishWithPatch` preserves a safe `change.patch` checkpoint (recording
  `Result.PatchVerified` and refusing credentials, symlinks, submodules, or
  protected-path edits).
- **Writes.** `result.json` and `change.patch` are written through a
  temporary file and a rename. Logs are mode 600. On startup,
  `workspace.PrepareCleanDirs` (non-resumed runs) and
  `workspace.PrepareResumeDirs` (resumed runs) preserve
  `<state>/<task>/attempts/`, and after `result.json` is written (and
  `out.stage` committed when resuming, or `last-result.json` written on
  `keepCheckpoint`), `workspace.ArchivePass` snapshots `result.json` and
  regular `logs/*` into `<state>/<task>/attempts/<seq>/` (capped at `10`
  archived passes).
- **Decoupled check-fix turns, minor piggybacking, adversarial verdicts and the
  `>3` circuit breaker.** Consecutive check, symlink (`symlinks`) and local
  added-credential (`r.secrets`) repairs are bounded by `budget.CheckFixes()`
  (default 5)—halting with `stopWithPatch(task.NeedsHuman, ...)` on persistent
  symlinks and `stop(task.NeedsHuman, ...)` (without writing `change.patch`) on
  persistent credential findings once `r.checkFixes >= budget.CheckFixes()`—and
  reset to `0` whenever all local gates pass and a CodeRabbit CLI review starts a
  new review-fix cycle, while CodeRabbit
  CLI reviews iterate up to `budget.Reviews()` (default 5) via
  `Reviewer.ReviewWith`, passing `Deep: !cfg.CodeRabbitDeepOff && reviewsUsed == 0`
  and `Fresh: reviewsUsed == 0` so Checkout Review #1 runs `--deep --fresh
  --agent` by default (or `--fresh --agent` when `coderabbit_deep_off` is set)
  and in-checkout follow-up passes omit both flags (`--agent`) to reuse
  CodeRabbit's local checkpoint. On Rounds 2+ (including
  `task.Resume` after a completed prior review and base-sync runs seeded by
  `seedMergeReviewedFiles`), `classifyReview` ignores speculative `Question:`
  probes (`f.IsQuestion()`, which stay in the review log for `publish.Body`) and
  keeps `critical`,
  unknown-severity, repo-wide (no valid cleaned path), previously open
  (`openFindings`), and changed-file findings while filtering brand-new
  non-`critical` findings on unchanged files (`<perm>:<sha256>`, `"missing"`, or
  `"mode:..."`) into `task.Review.Filtered`. Before invoking `r.review`,
  `preReviewDigests` snapshots every current diff and previously reviewed file
  digest; after a completed review, both blocking and clean paths verify via
  `settled` and `maps.Equal` that the working tree did not change during the
  review before calling `recordReviewedFiles` to persist `Result.ReviewedFiles`
  alongside `Result.OpenFindings` for checkpoint continuation. A local
  review-fix round starts when at least one non-dismissed
  blocking finding remains, or when zero blocking findings remain and
  non-dismissed in-scope `minor` findings are at least `budget.Minors()`
  (default 3, with `0` disabling minor-only rounds); whenever a round starts, all
  non-dismissed in-scope blocking and `minor` findings piggyback into
  `reviewFeedback`, and any file edit runs through `Checks` and another CLI
  review before finishing. Findings marked `invalid` (settling immediately
  without checks or another review when no files changed and the clean condition
  holds) or `needs_person` are removed from `openFindings` and recorded by
  fingerprint for the rest of the run, and any
  finding whose fingerprint recurs more than 3 times across review iterations is
  automatically bypassed (`repeated`), refreshing stored occurrences and any
  severity or blocking increase on later passes while preserving any previously
  `true` `Blocking` status; if a review-fix turn makes no
  tree edits beyond the prior round's already-verified patch (`sameTree`) and
  remaining non-dismissed findings satisfy the clean condition (`0` blocking and
  `< minor_threshold` minors), `round()` checks `pendingSettled` **before**
  `len(run.Denied) > 0` so a harmless mid-turn soft denial on a clean `SUCCESS`
  turn finishes immediately with that verified patch without re-running `Checks`
  or burning another review (while an unsettled `sameTree` turn with denied
  tools fails cleanly while preserving `verifiedPatch` rather than discarding
  it). Bypassed findings are recorded in `Result.BypassedFindings` (finishing as `needs_human` with
  patch when `t.NoPR` is set and a blocking finding was bypassed).
- **Thread, check, and top-level comment outcomes.** For a resolve task, each
  review thread's, failing check's, and top-level owner pull-request comment's
  latest answer from the agent, keyed by its `T`, `C`, or `P` ID (`Result.Threads`,
  `Result.FailedChecks`, `Result.PRComments`). Any item never answered counts as
  not fixed (`needs_person`), with a note saying so, and IDs the agent invents
  are ignored.
