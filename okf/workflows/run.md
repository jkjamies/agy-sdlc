---
type: Workflow
title: run
description: The worker loop, from slot checkout, checkpoint resume, and 3-way base merges to verified patch, covering two-tier path guards, risk-tiered 0/1-pass CLI review, budgets, and disk layout.
tags: [worker, loop, agy, coderabbit, verification]
resource: internal/worker/run
sensitivity: internal
bundle: agy-sdlc
status: draft
generated: { by: human:jkjamies, at: 2026-11-09T20:30:00Z }
verified: { by: human:jkjamies, at: 2026-11-10T22:00:00Z }
---

# run

```sh
agy-worker run --task FILE [--work ~/.agy-sdlc/work]
               [--state ~/.agy-sdlc/state] [--outputs DIR]
               [--sandbox=true] [--keep-checkout] [--app FILE]
               [--owner-login LOGIN] [--shared-user]
```

`run` makes one change and verifies it. `agy-worker serve` runs tasks from
the orchestrator's queue the same way, and so does
`agy-orchestrator serve --shared-user`, in its own process
([worker](/modules/worker.md)). The agent edits; everything else in this
concept is plain code in `internal/worker/run` (coordinating [workspace](/modules/workspace.md), [turn](/modules/turn.md), and the peer [validator](/modules/validator.md)), which decides every outcome.

## Before anything runs

1. **The credential guard.** If this user can read a GitHub credential of
   the owner's, `run` refuses to start, unless `--shared-user` accepts that
   on a single-user machine. That is the owner's login, the one the App
   config at `--app` names or the default at
   `~/.agy-sdlc/secrets/github-user.json` ([CLI](/modules/cli.md)).
2. **Locks.** First the task's lock (`task-<id>`), then a numbered agent slot
   (`agent-1` .. `agent-<N>`, via `lock.AcquireSlot`), both taken without
   waiting ([lock](/modules/lock.md), [worker](/modules/worker.md)).
3. **A clean slate (or saved checkpoint).** When `task.Resume` is set on a `new`
   task, `Execute` first recovers any interrupted `out.prev` swap and opens
   `<state>/<task>/out` via `os.OpenRoot` to load the previous run's regular
   `result.json` (up to 1 MiB, bound to the task's ID, repository and ticket
   scope via `Result.MatchesScope`), regular non-empty `change.patch` (up to
   16 MiB), whether that patch already passed repository checks
   (`PatchVerified`), and its last round's failing check tail (12 KiB inline plus bounded
   up-to-`8 MiB` check log staged as `<logDir>/seed-check.log` and preserved
   across repeated resumes as `logs/seed-check.log`), blocking
   CodeRabbit findings, `logs/seed.json` note, or stop reason before removing
   anything—opening each file with `O_RDONLY|O_NONBLOCK` and checking both
   regular-file mode and inode identity on the opened descriptor before reading.
   A load failure leaves an existing `<state>/<task>/out` untouched;
   otherwise `<work>/slot-<slot>/<task>` and non-`out`, non-`attempts` entries under
   `<state>/<task>` are cleared while `<state>/<task>/out` and archived passes
   under `<state>/<task>/attempts/` stay on disk until
   the resumed run's staged `<state>/<task>/out.stage` commits in `finish`. For
   non-resumed tasks, `workspace.PrepareCleanDirs` clears `<work>/slot-<slot>/<task>`
   and non-`attempts` entries under `<state>/<task>` and recreates `out/logs`,
   preserving `<state>/<task>/attempts/` across clean retries and follow-up passes.
   Each pass records `task.Task.PassMode()` (`implementing`, `continue`, or `fix round K`)
   on `task.Progress.Mode` and `task.Result.Mode`, and flushes `progress.json`
   atomically with `Issued`, resolved `Model`, cumulative `ReviewStats`, and
   cumulative `AgentSeconds`, `CheckSeconds`, and `ReviewSeconds` at the end of
   every agent turn (`onTurnRecorded`, right as the round enters `checks`), check
   phase, and CodeRabbit review pass. When the worker shares the outputs tree
   with the orchestrator (such as `serve --shared-user` or a shared local
   `--outputs` directory), the orchestrator and UI read `progress.json` to
   checkpoint completed-round usage immediately and recover spent tokens after
   mid-run crashes; `--worker-socket` workers keep their own private state root
   and deliver outputs and `Done.Telemetry` only with their final report
   ([queue](/modules/queue.md)), so a hard crash before reporting can retain
   only telemetry from earlier completed reports.
   Whenever a pass produces a new
   `result.json`, it archives `result.json` and regular `logs/` files into
   `<state>/<task>/attempts/<seq>/` (capped at `10` most recent passes, both
   locally via `workspace.ArchivePass` and on remote worker finishes that upload
   `result.json` via `queue.Server`) while keeping `out/` as the latest
   checkpoint for `LoadCheckpoint` compatibility; `Worker.work` attaches bounded
   `Done.Telemetry` to every completed attempt with spent telemetry (including
   when `KeepOutputs` is false, so a `Remote.Finish` file-read fallback still
   delivers telemetry), and a remote `KeepOutputs` finish carries no files while
   leaving prior `out/` and `attempts/` untouched so rolled-back `Continue` runs
   still report their own usage and reviews.

## The loop

```mermaid
flowchart TD
    CO["1. Checkout via verified bare Copy<br/>+ committed escaping-symlink guard<br/>+ PlanTargets drift & 0400 context staging"]
    SU["2. Setup (optional Seatbelt)<br/>+ os.Root path snapshots<br/>+ optional Resume seed / 3-way merge prep"]
    AG["3. Headless agy Turn (maxTurns = (CheckFixes+1)*2 + 1)<br/>streaming NDJSON · 3× continuation · 1× soft-denial recovery · context reset"]
    PG["4. Pre-check Guards<br/>envelope · HEAD · hard-protected paths · blocked · conflict markers"]
    CK["5. Repo Checks (optional Seatbelt)<br/>+ post-merge Setup refresh if tree changed<br/>+ post-check HEAD / conflicts / protected / symlinks / secretscan"]
    VR["6. VerifyRound Decision Precedence<br/>Clean 3-way merge → CodeRabbitOff → NoPR+Held → AlwaysHeld → Resolve → LowRisk → 1-pass CLI review"]
    RF["Optional 1 Post-Review Fix Turn<br/>(staged 0400 review-NNN.diff, blocking-only or minor cluster)<br/>unanswered findings auto-escalate; revert stops needs_human"]
    OUT["7. Write out/ (atomic out.stage → out/ swap on Resume) + attempts/ archive"]

    CO --> SU --> AG --> PG --> CK --> VR
    PG & CK -->|"repairable failure & checkFixes < max_check_fixes"| AG
    VR -->|"1st actionable findings"| RF --> AG
    VR -->|"ready_for_pr / unreviewed / needs_human"| OUT
```

1. **Checkout.** A shallow clone of one branch: the task's `base_ref`, or for
   a resolve task its pull request's branch. The git directory lives at
   `<state>/<task>/git`, outside anything the agent can write
   ([gitx](/modules/gitx.md)). The clone is made through a copy of the
   repository kept between runs, in `<state>/copies/`, so only what changed
   since the last run is fetched. Nothing in the copy is trusted: the run's
   clone must hold the commit the remote names. A resolve task fails if the
   branch's head is no longer the commit its threads were read at. When a
   resolve task also syncs the base branch (`pr.base_sha != ""`), `PrepareMerge`
   fetches `base_ref` (`pr.base_sha`) with enough history to find `MergeBase`,
   performs a non-committing 3-way merge in `<state>/<task>/git`, stops with
   `needs_human` before invoking `agy` if any protected path has a 3-way
   conflict between `head_sha` and `base_sha`, records the expected 3-way merged
   blobs of all protected paths (and the clean 3-way tree hash when there are
   zero conflicts), materializes the 3-way merged working tree into
   `<work>/slot-<slot>/<task>` while resetting `<state>/<task>/git`'s `HEAD` and
   index back to `head_sha`, and writes pre-chunked (`<= 40 KiB`) unified code
   diffs of Change B (`MergeBase..HeadSHA`) and Change A (`MergeBase..BaseSHA`)
   into a task-scoped read-only `/tmp/agy-diff-*` directory removed when
   the run ends ([gitx](/modules/gitx.md), [worker](/modules/worker.md)). The
   clone gets 10 minutes: a connection that dies mid-clone, as one can
   while the Mac sleeps, would otherwise hold the worker, and every task
   queued behind it, for good.
   - **Always the newest base.** A new task's `base_ref` is a branch name,
     never a commit, so each run starts from the branch's tip as it stands
     when the run begins, however long the task waited, and a retry starts
     from the newest tip again.
   - **Committed escaping-symlink guard & `PlanTargets` drift:** immediately
     after checkout (and after `PrepareMerge` / `PrepareSeedMerge`), the worker
     runs `EscapingSymlinksFold` and stops `needs_human` before `Setup` or `agy`
     if any committed symlink resolves outside the checkout; `TreeSymlinksFold`
     records symlink aliases (probing `CheckoutCaseInsensitive`) so symlinked
     edits to protected or review-held paths cannot evade guards. On `KindNew`,
     when `PlanBaseSHA` and `PlanTargets` are set, the worker classifies each
     target (`unchanged`, `modified`, `deleted`, `created_upstream`,
     `planned_new`) and fences drift hints in `PLAN-TARGETS`. Hydrated
     attachments (via local fetcher or `--worker-socket`) are verified against
     their SHA-256 digest and `MaxAllowedFileBytes` and staged `0400` in
     `/tmp/agy-ctx-*`.
   - **The agent never checks out or branches.** It has no git permission,
     and the brief tells it not to commit, push, branch or run any git
     command that changes anything. The publisher makes the
     `agy/` branch from exactly the commit the run started on, so what is
     pushed is what was verified ([publish](/workflows/publish.md)).
2. **Setup.** The repo config's setup commands, such as `npm ci`, each in a
   scrubbed environment. Then every protected path is fingerprinted on disk.
   With `sandbox_checks` in the repo config, setup, every check, and all UI
   verification/repro target commands (`build`, `install`, `start`,
   `ready_check`, `teardown`) run in macOS's Seatbelt sandbox, where they can't
   read the owner's secrets themselves ([seatbelt](/modules/seatbelt.md)); where
   there is no Seatbelt or a command cannot be wrapped, the run fails closed
   before anything runs. For a resumed task (`task.Resume`), the worker
   then writes the saved patch to a `0600` temporary file in `<state>/<task>`:
   when `base_ref` has advanced past the saved patch's `base_sha`, the worker
   fetches the prior `base_sha` (`gitx.Repo.EnsureCommit`), stages and commits
   the saved patch onto `base_sha` in a temporary index (`gitx.Repo.CommitPatch`,
   pre-validating paths, modes and added credentials independent of
   `.gitignore`), and runs `gitx.Repo.PrepareSeedMerge` onto the current
   `base_ref` tip—stopping `needs_human` before `agy` if any protected path has
   a 3-way conflict, materializing clean 3-way merges and conflict markers into
   `<work>/slot-<slot>/<task>` while keeping `HEAD` at the current `base_ref`
   tip, staging pre-chunked Change B and Change A diffs into `/tmp/agy-diff-*`,
   scanning merged/staged paths with `ConflictMarkersWithSeparators` against
   `base_ref` and the saved `base_sha` using adapted persisted
   `conflict_separators` baselines (adding saved markers and leftover separators
   to `prep.Conflicts`, clearing `CleanTreeSHA`, and binding `mergeHeadSHA` to
   `base_sha` so markers or leftover separators carried inside `change.patch`
   still surface in `CONFLICTS` and gate `UnresolvedConflicts` even when an
   unrelated or clean upstream edit merges),
   and running post-merge `Setup` once conflicts are clear—falling back to 2-way
   `InspectPatch` + `Apply` against the current `base_ref` tip when `base_sha`
   is unchanged or cannot be fetched (finishing cleanly as `needs_human` if that
   2-way apply conflicts, and scanning applied paths with
   `ConflictMarkersWithSeparators` using persisted `conflict_separators` so any
   conflict markers or leftover conflict separators preserved inside
   `change.patch` still gate `CONFLICTS` handoff,
   pre-check repair turns, and publishing) ([gitx](/modules/gitx.md)). After removing the
   temporary file, the worker immediately checks protected-path fingerprints and
   patterns, symlinks (including ignored paths), added credentials and `HEAD`
   before invoking `agy`. If a resumed attempt ends non-publishably without
   producing a new patch, the worker validates the saved seed patch (isolating
   history recovery from local patch inspection, including on early clone or
   setup failures): when the saved patch passes static checks except for binary
   hunks or unchanged context lines whose base commit could not be verified,
   `<state>/<task>/out` is kept intact and the failed attempt's result is
   recorded at `<state>/<task>/last-result.json`; otherwise the staged output
   commits over `<state>/<task>/out`, preserving the saved patch's `base_sha`
   (and clearing `patch_verified` if `base_ref` had advanced) while restoring
   `change.patch`, `out/logs/seed.json` and `out/logs/seed-check.log` when safe
   and withholding any unsafe or credential-bearing seed patch while reporting
   only matching rule names.
3. **The brief.** Static prompt instructions (`rules.md`, `read_scope.md`,
   `read_scope_readonly.md`, `command_scope.md`, `command_scope_none.md`,
   `command_scope_unsandboxed.md`, `command_scope_unsandboxed_none.md`,
   `brief_footer.md`, `approved_defaults.md`, `plan_targets.md`,
   `plan_targets_unsandboxed.md`, `plan_targets_header_same.md`,
   `plan_targets_header_drifted.md`, `plan_targets_header_unchanged.md`,
   `plan_targets_header_drifted_no_sha.md`, `thread_rules.md`, `sync_brief.md`,
   `sync_rules_only.md`, `sync_no_conflicts.md`, `sync_conflicts.md`,
   `sync_manifest.md`, `sync_manifest_index.md`, `sync_reminder.md`,
   `feedback.md`, `conflict_report.md`, `markerless_conflict_report.md`,
   `symlink_report.md`, `symlink_feedback.md`, `secret_report.md`,
   `secret_feedback.md`, `review_feedback.md`, `review_diff_manifest.md`,
   `continuation.md`, `denial_recovery.md`, `fix_reset.md`, `resume_brief.md`,
   `resume_sync.md`, `resume_staged_log.md`, `check_staged_log.md`,
   `comments_section.md`, `comment_item_header.md`, `comment_staged_log.md`,
   `protected_scope_hard.md`, `protected_scope_held.md`,
   `protected_scope_none.md`, `thread_reminder.md`)
   are embedded from `internal/worker/turn/prompts/` (brief, resume, resolve,
   continuation, and denial-recovery templates) and `internal/validator/validator/prompts/`
   (check, conflict, symlink, secret, and CodeRabbit review feedback templates)
   with `//go:embed`. A new task gets the ticket, fenced, approved open
   questions/defaults (`APPROVED-DEFAULTS`, capped at `8 KiB`) when present,
   bounded hydrated context (`ManifestOnly: true` unified `CONTEXT` carrying
   `Kind: "discussion"` Q&A rounds inline first with up to `4 KiB` plus staged
   `read_file` pointers alongside manifest-only staged items), `PLAN-TARGETS`
   drift hints, and the orchestrator's plan when it has one (`PLAN`, fenced and
   labelled as a suggestion the ticket and the repo's instructions outrank). When
   `task.Resume` is true, Round 1 starts a fresh `agy` conversation with a
   clean context window and appends a randomly fenced untrusted `LAST-REPORT`
   block telling the agent whether the restored `change.patch` already passed
   repository checks (`patch_verified`) or holds unverified edits alongside the
   previous run's failing check output, blocking review findings or stop
   reason, instructing the agent to inspect the working tree
   with file and search tools (without running git commands) and finish fixing
   what remains rather than redoing completed work, citing a staged read-only
   `<logDir>/seed-check.log` path whenever the checkpoint check log exceeded
   12 KiB, and—when `base_ref` advanced past the saved patch's `base_sha`—appending
   `resume_sync.md` with any conflicted file list (`CONFLICTS`) and the
   read-only `/tmp` diff chunk manifest (`DIFF-MANIFEST` for Change B's saved
   patch and Change A's upstream `base_ref` changes). A resolve task gets the pull request's text, the threads, the
   head's checks that failed, and any top-level owner conversation comments, each fenced, with short IDs (`T1`, `T2`…, `C1`, `C2`… for the checks, and `P1`, `P2`… for the top-level owner comments) it must answer by (staging `CheckRun.text` and
   overflowed summaries into `<logDir>/check-<id>.log`, fenced as untrusted data
   with credentials withheld by rule name); when `pr.base_sha` is set, it also gets any conflicted file
   list and the read-only `/tmp` diff chunk manifest (`change-b-*.diff` and
   `change-a-*.diff`, plus `index.txt` on multi-chunk diffs),
   instructing `agy` to inspect the actual code diffs rather than commit titles
   or file names, resolve any conflict markers, and either apply semantic
   harmonization edits or leave the clean 3-way merged tree untouched (`0` extra
   edits). Both point the agent at the repo's instruction
   files, keep edits tightly scoped—to the ticket and approved plan in new/resumed
   runs, or to pull request feedback, failing checks, and base-sync harmonization
   (outside the original ticket/plan when needed, while leaving a clean
   three-way-merged tree untouched when no harmonization is needed) in resolve
   runs—while matching existing formatting in touched files without drive-by
   reformatting, import reordering, or refactoring of untouched code, keep
   `read_file` and search calls inside the checkout (plus any
   worker-staged read-only directory explicitly listed in the prompt), list the
   hard-protected paths (noting that review-held paths such as instruction
   files, `.agents/`, `**/CODEOWNERS` and `.coderabbit.yaml`/`.yml` may be
   edited when requested and hold the pull request as a `needs-human` draft for
   the owner) and the exact single-command lines it may run plus (when
   sandboxed) standalone repo-relative `ls [-1|-a|-l|-F|-R]` (plus
   `ls [-1|-a|-l|-F|-R]` on listed worker-staged read-only directories whose
   paths use only ASCII `[A-Za-z0-9_./:@+-]` without `.git` or `.git.*`
   segments, and clean relative subpaths beneath them),
   `find <dir> [-maxdepth N] [-mindepth N] [-type f|d] [-name <exact>]`,
   `grep -rn|-rl|-n [-E|-F] [-i] [-w] [-c] [-A N] [-B N] [-C N] [--] 'pattern' <path>...` (with single
   quotes or safe double quotes without `$`, `` ` ``, `\`, or `!`, using `--`
   before quoted patterns starting with `-`), `mkdir [-p]`,
   `mv [-f]`, and `rm -f|-rf|-fr` without globs, quotes outside `grep` patterns, shell
   chaining, variables or wrappers, forbid
   any MCP tools (`call_mcp_tool`, `list_resources`, `read_resource`), and ask
   for a JSON report against a schema ([agy](/modules/agy.md)).
   - **No sign-off in anyone's name.** The brief forbids the agent to add or
     change a verification, approval or sign-off, such as a `verified:`
     entry or a `Signed-off-by:` line, and says to leave one the repository
     calls for to a person. *Why:* the work is in the owner's name, so the
     agent's sign-off reads as the owner's own check.
   - **No literal credentials in files.** `rules.md` forbids writing literal
     credentials, API keys, tokens or private-key blocks into any file, and
     instructs the agent to construct synthetic credential-shaped test fixtures
     dynamically at runtime rather than embedding literal token prefixes or key
     headers.
4. **Rounds,** in the same `agy` conversation (unless a completed round's active
   single-step context window `context_tokens` reaches `reset_context_tokens`,
   `200,000` by default, in which case the next fix round starts a fresh
   conversation seeded by `FixResetBrief` / `fix_reset.md` with the base brief,
   rolling 3-round `ROUND-HISTORY`, up to 200 scrubbed `CHANGED-FILES`, prior
   `KindResolve` `PRIOR-THREADS` verdicts/notes, and the failing check or
   review feedback while logging a `context-reset` header in
   `logs/agent-<N>.steps.log` and setting `context_reset: true` on the round),
   decoupling consecutive local
   check, symlink and credential repair turns (`max_check_fixes`, `5` by default,
   `0` to `10`, reset to `0` whenever all repository checks, symlink and
   credential gates pass and a single-pass CodeRabbit CLI review triggers a
   post-review fix cycle) from the risk-tiered `0`-or-`1` local CodeRabbit CLI
   review pass. Each round streams compact, scrubbed step breadcrumbs live to
   `out/logs/agent-<N>.steps.log` (`agent_log` on the round) as `agy` emits
   `--output-format stream-json` events, bounded by the sliding inactivity
   timeout `agent_timeout` and the remaining wall-clock budget `max_duration`.
   - **Mid-turn wall-clock ceiling:** if `max_duration` is already spent before
     an `agy` turn starts (initial or continuation) or expires during an active
     `agy` turn (`TimedOut`), the worker stops there and finishes as
     `needs_human`, packaging any safe working-tree patch just as a between-round
     `max_duration` stop does.
   - **Bounded mid-turn continuation loop with backoff:** if `agy` exits
     mid-turn with a recoverable transient failure (`ExitCode != 0`,
     `Envelope.Status == "ERROR"`, or a first inactivity `Stalled > 0`) while
     `TimedOut == 0`, zero tools were soft-denied (`len(run.Denied) == 0`),
     and `conversation_id` is set, the worker charges any reported tokens,
     checks that `HEAD` and protected paths are intact and that both
     `max_tokens` and `max_duration` still have room, sleeps with backoff
     (`5s`, `15s`, `45s` bounded by remaining `max_duration` and context
     cancellation), and runs up to 3 `--conversation` continuation turns in the
     round—stopping early if two consecutive turns stall without progress, and
     logging each attempt to `out/logs/prompt-<N>-cont-<K>.txt`,
     `out/logs/agent-<N>-cont-<K>.json`,
     `out/logs/agent-<N>-cont-<K>.stderr.log`, and
     `out/logs/agent-<N>-cont-<K>.steps.log` (while appending to
     `out/logs/agent-<N>.steps.log`)—asking the agent to inspect its working
     tree, finish any remaining work and emit the JSON report.
   - **One bounded soft-denial recovery:** if `agy` exits `0` with
     `Envelope.Status == "SUCCESS"` and `Envelope.Usage != nil` but without
     structured output because headless mode auto-denied an out-of-scope tool
     (`read_file`, `command`, `mcp`, `write_file`), and reported a
     `conversation_id` without stalling or hitting `max_duration`, the worker
     charges any reported tokens, verifies `HEAD`, protected paths and remaining
     `max_tokens` / `max_duration`, and runs at most one `--conversation`
     recovery turn (`denial_recovery.md`, re-including the full original round
     prompt in case headless `agy` rolled back uncommitted edits, and writing
     `prompt-<N>-denial.txt`, `agent-<N>-denial.json`,
     `agent-<N>-denial.stderr.log`, and `agent-<N>-denial.steps.log` while
     appending to `agent-<N>.steps.log`) naming the denied permission(s) and any
     optional `secretscan`-scrubbed offending command/tool call details strictly
     inside the randomized `DENIALS` fence alongside allowed boundaries so the
     round does not discard existing edits.
   - **Hard outer turn cap:** `Execute` enforces `maxTurns = Budget.MaxRounds() + 1 = (CheckFixes + 1) * 2 + 1` (`13` at default `max_check_fixes = 5`), and `shouldResetContext` triggers a fresh `FixResetBrief` conversation only when `round.ContextTokens >= threshold` and the agent's report outcome is `"done"` or `"blocked"`.

   After the turn (and any continuation or denial recovery), each round checks:

| Check | If it fails |
|---|---|
| not stalled (past bounded continuation retries), exit code `0`, status `SUCCESS`, a conversation ID, structured output with a valid outcome, token usage | `failed`, naming an inactivity stall or any tool `agy` denied; on a `new` task with intact `HEAD` and untouched protected paths after agent execution, writes a safe checkpoint (`change.patch`, preferring non-empty working-tree edits or else the last check-verified patch, recording `patch_verified` and refusing any credential-bearing, symlink or protected-path diff) |
| HEAD hasn't moved | `needs_human`: the agent committed or switched branch |
| no hard-protected path changed, by git or by fingerprint, and no review-held path edit was hidden from git on disk—covering exact paths, directories, `**/` wildcards, and committed repository-internal symlink aliases (`TreeSymlinks` / `AliasesForPath`)—or, on a base sync, every hard-protected path matches its expected 3-way merge blob so upstream `base_ref` updates pass through verbatim while hard-protected agent edits are refused and review-held agent edits or conflict resolutions are recorded in `protected_files` | `needs_human` (and on a `no_pr` branch-only task, any review-held file edit also finishes `needs_human` once packaged) |
| the agent didn't report the ticket blocked | `needs_human`, with its open questions |
| no unresolved conflict markers or markerless conflicts remain (on a base sync, 3-way seed merge, or direct seed fallback with saved markers or restored markerless conflicts) | up to `max_check_fixes` consecutive repair turns feed the remaining conflict-marker or markerless/binary conflict paths back into the conversation; past `max_check_fixes`, `needs_human` |
| something changed | `sameTree` CLI review-fix rounds whose remaining non-dismissed findings satisfy the clean condition (`0` blocking and `< minor_threshold` `minor`s, or `0` blocking when `minor_threshold == 0`) are checked **before** `len(run.Denied) > 0` so a harmless mid-turn soft denial on a settled `SUCCESS` turn still finishes `ready_for_pr` on the prior round's verified patch without re-running checks or spending another review; unsettled `sameTree` rounds with soft denials fail (`failed`) while preserving `verifiedPatch` rather than discarding it; non-review `new` rounds with denied tools fail (`failed`, saving any safe checkpoint); else for a `new` task on a non-review round, `needs_human`; a non-sync resolve fix round that changed nothing has answered its threads, and is `ready_for_pr` without a patch; a base sync (`pr.base_sha != ""`) always runs every repo check even when `agy` made `0` extra edits beyond the 3-way merge |
| each repo check passes, in order | up to `max_check_fixes` consecutive repair turns feed the end of the failing check's log (`feedback.md`, plus a read-only staged path under `/tmp/agy-logs-*` when over `8 KiB`, bounded to `8 MiB`, credential-withheld and randomly fenced) back into the conversation; past `max_check_fixes`, `needs_human` |
| still no protected path changed, HEAD unmoved, and no unresolved conflict markers, now that the checks ran agent code (plus post-merge `Setup` refresh before checks whenever `MergeSetupTree` is empty or the cumulative `DiffTreePaths` diff touches a manifest, lockfile, or configured setup script; on base syncs initial `Setup` runs after `PrepareMerge` and `Baseline.Capture` so early aborts run `0` setups, `cfg.Setup` must not mutate protected/held paths, and a failure leaves `MergeSetupTree` empty so Round 1 can harmonize semantic mismatches before retrying) | `needs_human` (or conflict repair turns within `max_check_fixes`) |
| no symlink in the change (excluding symlinks already unchanged in `base_sha` on a base sync) | up to `max_check_fixes` consecutive repair turns feed the offending symlink paths (`feedback.md`, `symlink_report.md`, `symlink_feedback.md`) back into the conversation; past `max_check_fixes`, `needs_human`, with `change.patch` written for inspection |
| the change adds no credential (diffed against the committed base blobs of the file and any moved/modified paths in the diff, and against both `head_sha` and `base_sha` on a base sync) | up to `max_check_fixes` consecutive repair turns feed only `path (rule)` findings (`feedback.md`, `secret_report.md`, `secret_feedback.md`, never matched text) back into the conversation so synthetic fixtures or accidental tokens are removed before review; past `max_check_fixes`, `needs_human`, and no patch is written |
| the repo config has the review on, as it does unless `coderabbit_off` is set, and the task requires a local CLI review (`new` tasks with `no_pr: true` or `risk` other than `low`, where `low`-risk `new` PR tasks finish `ready_for_pr` with `review_skipped_reason: "low_risk"`, `resolve` PR fix rounds finish `ready_for_pr` with `review_skipped_reason: "resolve"`, and an untouched clean 3-way base merge matching `CleanTreeSHA` finishes `ready_for_pr` with `clean_merge: true` without spending a CLI review) | `unreviewed` when `coderabbit_off` is set (or `.coderabbit.yaml`/`.yml` was modified), with the patch the checks passed: no review runs, and nothing goes to CodeRabbit |
| CodeRabbit's single-pass CLI review ran and completed in full (`--deep --fresh --agent` by default, or `--fresh --agent` when `coderabbit_deep_off` is set) | `unreviewed`, with the patch the checks passed. A review that failed to start, as with no CLI or one signed out, that crashed or timed out, or that didn't finish is not the agent's fault, so it isn't fed back. Rate-limit refusals and recoverable transient `connection` errors are waited out and retried first, as below |
| fewer than `1` non-dismissed blocking defect (`IsQuestion()` `Question:` probes stay advisory in the log, except `critical`/unknown severity) and, when `minor_threshold > 0`, `< minor_threshold` non-dismissed in-scope `minor`s; `0` blocking defects with `< minor_threshold` `minor`s—or any `minor`s when `minor_threshold == 0`—finish without starting another round | when `>= 1` non-dismissed blocking defect remains, **only** those blocking findings (no piggybacked `minor`s) go back to the agent; when `0` blocking defects remain and `minor_threshold > 0` with `>= minor_threshold` non-dismissed `minor`s, those `minor`s go back instead—alongside a staged read-only (`0400`), `secretscan`-scrubbed, `-M -C` `DIFF-MANIFEST` from `base_sha` to the staged `treeSHA` inside the task's `/tmp/agy-diff-*` directory (`F1`, `F2`… in `review_feedback.md`) for **at most 1 post-review fix turn** (with up to `max_check_fixes` check-repair retries); once post-fix checks and guards pass (`reviews_used >= 1`), the run finishes `ready_for_pr` directly without spending a second local CLI confirmation review (letting CodeRabbit's PR review confirm the fixes) |

   **Risk-tiered single-pass local CLI review, staged `base_sha` diff triage, and blocking-only fix turns.**
   `VerifyRound` evaluates review eligibility in strict precedence order:
   1. **Clean 3-way merge shortcut (PR base syncs only, `pr.base_sha != ""`):**
      an untouched clean 3-way merge (`CleanTreeSHA != ""`, zero conflicts, zero
      bypassed blocking findings, and `treeSHA == preCheckTreeSHA && treeSHA ==
      CleanTreeSHA`) finishes `ready_for_pr` (`clean_merge: true`) before any
      review or hold check. (`no_pr` tasks are `KindNew` with `pr == nil` and
      never enter this shortcut.)
   2. **`coderabbit_off`:** returns `unreviewed` (for both `KindNew` and
      `KindResolve`; `finishWithPatch` still downgrades any publishable `no_pr`
      task that modified review-held paths to `needs_human`).
   3. **`no_pr` with modified review-held paths:** finishes `needs_human`
      (branch-only schedules cannot hold a draft PR for manual review).
   4. **`AlwaysHeld` (`.coderabbit.yaml`/`.yml` edited):** finishes `unreviewed` on PR tasks (or `needs_human` on `no_pr`), because the CLI reads its config from the working tree.
   5. **`KindResolve` PR fix rounds:** skip local CLI review cleanly as `ready_for_pr` (`review_skipped_reason: "resolve"`), letting CodeRabbit's PR review cover the fix commit.
   6. **`KindNew` PR tasks (`!no_pr`) triaged `risk: "low"`:** skip local CLI review cleanly as `ready_for_pr` (`review_skipped_reason: "low_risk"`).
   7. **All other tasks (`medium`, `high`, untriaged `""`, and `no_pr`):** run at most **1** fresh local CLI pass:
      `coderabbit review --deep --fresh --agent --base-commit <baseSHA> --include-untracked`
      by default (omitting `--deep` while keeping `--fresh` when the repo config
      sets `coderabbit_deep_off`; live NDJSON output is streamed through
      `reviewStreamWriter`, which scrubs credentials and multi-line PEM blocks
      before writing `review-<N>.ndjson`) ([coderabbit](/modules/coderabbit.md)).
   A post-review fix turn starts when at least `1` non-dismissed
   finding matches `blocking_severities` (`critical` and `major` by default) or
   when `0` blocking findings remain, `minor_threshold > 0` (`3` by default), and
   non-dismissed `minor` findings are `>= minor_threshold` (at the
   default threshold of `3`, `1–2` stragglers with `0` blocking finish cleanly).
   When blocking findings are present, **only** `activeBlocking` findings are
   sent to the fix turn (unrelated `minor` findings are never piggybacked onto a
   blocking round); `activeMinors` are sent only on minor-only cluster passes
   (`0` blocking findings and `>= minor_threshold`). Before formatting
   `review_feedback.md`, the worker stages a scrubbed, read-only (`0400`),
   rename/copy-aware (`-M -C`) diff from `base_sha` (or `reviewBaseSHA()` on a
   base sync) to the staged `treeSHA` into the task's pre-registered
   `/tmp/agy-diff-*` directory (`review-NNN.diff` plus optional
   `review-index.txt`, cleaned on exit) and appends a single randomly fenced
   `DIFF-MANIFEST` (embedded once in `FixResetBrief` without duplication on
   context-reset review turns) so the agent can verify diff origin without git
   access. Findings go into `review_feedback.md` as untrusted review data
   (`F1`, `F2`…, rendered `Comment`-first with distinct `CodegenInstructions`
   underneath under a `Suggested fix` optional untrusted-hint label and
   two-stage `24 KiB` hint dropping before clipping), and the agent verifies
   each finding's `Comment` against the checkout code, staged `DIFF-MANIFEST`,
   repository instructions and contracts, and approved ticket/plan scope before
   modifying code (treating `Suggested fix` as an optional untrusted hint,
   reverting incidental formatting or banking out-of-scope items as `invalid`,
   and treating added validation/bounds/behavior changes on `refactor` /
   zero-behavior-change tickets as out of scope) before returning a per-finding
   verdict (`fixed`, `invalid` or `needs_person`) with a cited `note` in
   `Report.Findings`:
   - `fixed` strictly covers a valid defect introduced by this task's diff
     relative to `base_sha` or directly violating an explicit requirement of
     the approved ticket/plan; it records the finding's `FingerprintID` in
     `Result.FixedFindings` (and counts toward `ReviewStats.Accepted` once
     post-fix checks and guards pass);
   - `invalid` covers mistaken findings, code or repository
     instruction/contract contradictions, pre-existing behavior already present
     on `base_sha` (including code moved or split unchanged during a refactor—even
     genuine hardening improvements or edge cases), and speculative or
     far-fetched edge cases that violate no security boundary, data-integrity
     invariant or repository contract—with zero file edits and a cited diff-origin,
     scope, or plausibility rationale in `note` (settling immediately without
     re-running checks when the tree is unchanged) and records the finding's
     `FingerprintID` in `Result.DeclinedFindings`;
   - `needs_person` (with zero file edits and rationale, including approved
     ticket or plan conflicts, owner policy decisions, or serious pre-existing
     security defects on `base_sha` worth a separate follow-up ticket) bypasses
     that finding in `Result.BypassedFindings`:
     when any bypassed finding is blocking (`critical`/`major`), a `no_pr` task finishes as
     `needs_human` with the patch, and a pull request task finishes `ready_for_pr`
     with `Result.BypassedFindings` so [publish](/workflows/publish.md) includes
     a defused summary in the pull request body, holds the pull request as a
     draft, and hands it off to the owner ([Code review](/tooling/code-review.md)).
   Once the post-review fix turn's repository checks, protected-path, symlink,
   and credential guards pass (with up to `max_check_fixes` check-repair retries),
   any pending non-question finding omitted, given an unknown verdict, or given
   an empty-note `invalid` verdict on a changed tree (`!sameTree`) fails closed
   and auto-escalates to `BypassNeedsPerson` (`escalateUnansweredFindings`). If
   the post-review turn edited and then reverted the tree back to the exact
   pre-review `reviewedPatch` without settling all findings, `fixedFindings` is
   cleared and the run stops as `needs_human`. Otherwise, once checks and guards
   pass (`reviews_used >= 1`), the worker finishes `ready_for_pr` directly
   (`verdict: "fixed after review"`) without spending a second local CLI review.

   **A refused review is waited out.** When the account has used its
   reviews for now, the CLI refuses one, marks the refusal recoverable and
   says how long to wait. The worker waits that long plus 10 seconds, since
   its waits are rounded, and tries again, up to 3 times, as long as the
   wait keeps the run within `max_duration`. *Why:* failing the run would
   make the retry repeat all the agent's work when a short wait suffices.
   Every attempt goes in the review's log.
   A refusal that outlasts the waits leaves the change `unreviewed`.

   **Recoverable transient connection errors are retried with bounded backoff.**
   When the CLI drops mid-stream with a recoverable `connection` error
   (`TransientError()` — no `complete` event, no stream scan error, and no
   non-recoverable or other structured error events), the worker retries up to
   3 times with `15s`, `45s`, `90s` backoff (tracked independently of
   rate-limit waits) as long as the wait keeps the run within `max_duration`,
   reporting live wait status in `progress.json` and preserving every attempt
   in `review-<N>.ndjson`. Permanent errors, exhausted retries, and
   budget-clipped waits stay fail-closed (`unreviewed`, without counting
   exhausted transient failures in `reviews_used`), and context cancellation
   during backoff aborts the run promptly.

   Before the review the worker snapshots per-file content digests (`preDigests`)
   and packages the patch. After the review it checks those digests again,
   packages the patch, and checks protected paths once more. If anything
   changed during the review, the outcome is `needs_human`: a process a check
   left running altered the tree, and the review no longer covers it. Otherwise
   the outcome is `ready_for_pr`, with the exact patch the review saw (or, on
   actionable findings, the single post-review fix turn starts). A review that
   failed is checked the same way: a tree that moved while it tried means
   the checks don't cover what would go up either.

   **An unreviewed change still goes up.** Its checks passed, and only the
   review is missing, so it becomes a pull request for the owner: a draft
   that stays one until they make it ready ([publish](/workflows/publish.md)).
   *Why:* a review that failed used to fail the run, and a retry repeated
   all the agent's work, up to three times, before the ticket stopped with
   a note; a Mac without the CLI, or a company that doesn't use CodeRabbit,
   could open no pull request at all. A stop that protects something still
   stops: an uncleaned credential or symlink past `max_check_fixes`, a protected
   path or a moved HEAD, or checks that still fail past `max_check_fixes`.

5. **Out of budget.** The outcome is `needs_human`, with the patch for a
   person to inspect (unless a credential finding remains), when:
   - consecutive check-repair turns reach `max_check_fixes` and a check, symlink
     or credential gate still fails (withholding `change.patch` when a credential
     remains);
   - the agent has used `max_tokens` (effective budget tokens: input + output +
     10% of cache reads) before a turn, continuation, denial recovery, or fix
     round starts, or crosses `max_tokens` mid-turn (live cancellation via
     `TurnOpts.MaxTokens`, preserving any safe `change.patch`);
   - the run has taken `max_duration` before an `agy` turn starts, during an
     `agy` turn, or before a fix round would start. Once an `agy` turn finishes
     within `max_duration`, that round's checks and review still run to
     completion.

Fix-round prompts quote the failure in a fresh fence, at most 24 KB of it.
For a resolve task they also ask for every thread's and check's verdict
again, and the latest answer for each wins.

**A resolve task's threads.** The brief quotes each thread's asks with each
asker's role (the owner, the review bot, a teammate, or another reviewer)
and how a thread someone else started was backed. The agent gives every
thread a verdict and a note:
- `fixed`: its change does what the thread asks; the note says what it
  changed;
- `invalid`: the thread is mistaken, and the agent is sure; the note says
  why, for the reviewer;
- `needs_person`: the thread asks for a choice that is the owner's, the
  agent isn't sure whether it is right, or it can't be done; the note is
  the question. A matter of taste is the owner's to decide: the agent does
  it when the owner asked, and asks when someone else did.

**A resolve task's failing checks and top-level owner comments.** The brief quotes each check's name and
what it said of itself, in a fence of its own, as the CI's text, and each
pending unedited top-level owner conversation comment (`P1`…) in its own fence. The agent
gives each check and top-level comment a verdict and a note in the same list: `fixed`, when its change
makes it pass or addresses the comment; `invalid`, when a check failure isn't this change's doing, such
as a flaky test, an outage or a failure the base branch has too, or when a comment asks for no change; or
`needs_person`, when it can't tell or needs the owner's decision. The result keeps
them as `failed_checks` and `pr_comments` ([task](/modules/task.md)).

The verdicts are claims, so a thread, check, or top-level comment needs a person when the
agent:
- didn't answer it;
- gave a verdict it doesn't have;
- turned it down without saying why;
- says it fixed it in a run that changed nothing.

[publish](/workflows/publish.md) answers each thread, check, and top-level owner comment by its
verdict.

## Outcomes

| Outcome | Exit | Meaning |
|---|---|---|
| `ready_for_pr` | `0` | every check and guard passed—covering clean 1-pass CLI review, post-review fix (`fixed after review`), risk-tiered `low_risk` or `resolve` CLI skip, verified clean 3-way merge, or `clean with bypassed findings` (which publishes as a held draft) |
| `unreviewed` | `3` | every check passed, but no CodeRabbit review covers the change (`coderabbit_off`, `.coderabbit.yaml`/`.yml` edited, or CLI review failed/incomplete). Goes up as a held draft PR for the owner (or commits directly on `no_pr`) |
| `needs_human` | `2` | the agent couldn't get there within budget, touched a hard-protected path (or review-held path on `no_pr`), hit an escaping symlink or uncleaned credential, reverted post-review changes, or reported the task blocked |
| `failed` | `1` | a tool or the worker failed, independent of the change |
| `cancelled` | — | emitted by `worker.Serve` when the owner pauses or cancels a queued/running task |

## Budget

- `max_check_fixes`: 5 by default, 0 to 10 (`nil` uses 5; an explicit 0 means no
  check-fix turns). Bounds consecutive agent repair turns across repository
  checks, symlinks and added-credential findings before review, and resets to `0`
  whenever a CodeRabbit CLI review starts a new review-fix cycle.
- `max_tokens`: 7,500,000 by default, 10,000 to 75,000,000, over the whole
  run, from agy's usage block: input plus output plus 10% of cache reads, charged as
  non-negative per-turn deltas (`max(cur - prev, 0)`) on resumed `--conversation`
  turns for any seen `conversation_id` (regardless of `num_turns`, including
  soft-denial recovery and mid-turn stalls) where `agy` reports cumulative
  conversation totals
  ([run package](/modules/run.md)). A run that
  reports no usage isn't trusted.
- `reset_context_tokens`: 200,000 by default (`nil` uses 200,000; an explicit `0`
  disables automatic between-round resets; otherwise 25,000 to 1,000,000).
  Measured strictly from the latest non-`"result"` `step_update` active context
  window (`input_tokens + cache_read_tokens`), never from cumulative
  `Envelope.Usage`; when a completed edit round crosses this threshold and
  verification requests a retry, the next fix round starts a fresh `agy`
  conversation with a compact handoff brief while `Result.TotalTokens` sums
  independently across all conversations used by the run.
- `minor_threshold`: 3 by default, 0 to 10 (`nil` uses 3; an explicit 0 disables
  `minor`-only local CLI rounds; blocking review rounds never piggyback
  unrelated `minor` findings; with `0` blocking findings, `1–2` non-dismissed
  `minor`s finish cleanly at the default threshold of `3`, whereas thresholds
  of `1` or `2` start a local fix round once reached).
- `agent_timeout`: 20 minutes by default, at most 2 hours, applied as a sliding
  inactivity timeout on `agy`'s streamed output (`--output-format stream-json
  --print-timeout 0s`) rather than a static wall-clock cutoff, so an active turn
  that keeps emitting step updates can run past `agent_timeout` up to
  `max_duration`.
- `max_duration`: 3 hours by default, 10 minutes to 12 hours, for the whole
  run from checkout on, bounding both active `agy` turns (as `MaxDuration`,
  clamped to the remaining run time) and new fix rounds.
- The budget bounds one run. A `new` task run that fails with intact `HEAD` and
  untouched protected paths after agent execution preserves a safe
  `change.patch` checkpoint (with `patch_verified` recording whether checks
  already passed) for automatic or manual `Resume`, tried again with a fresh run
  budget; unsafe partial diffs are withheld. The repo's spend cap bounds a
  ticket's runs together ([orchestrate](/workflows/orchestrate.md)).
- Every step has a limit of its own: the clone and each setup command 10
  minutes, each check its own timeout, 10 minutes by default, the agent
  `agent_timeout` of inactivity bounded by the remaining `max_duration`, and the
  review 40 minutes.
- The model is the task's, which the orchestrator chooses as it queues the
  task ([orchestrate](/workflows/orchestrate.md)), else the repo config's,
  else `gemini-helium-high`.

## On disk

```text
~/.agy-sdlc/work/slot-<slot>/<task>/       the slot-isolated checkout; agy may write its own slot only; removed when the run ends
~/.agy-sdlc/state/<task>/git/              its git directory; removed when the run ends
~/.agy-sdlc/state/<task>/out/progress.json live progress snapshot while a standard run executes (or out.stage/progress.json during Resume); removed once result.json is written
~/.agy-sdlc/state/<task>/out/result.json   the result
~/.agy-sdlc/state/<task>/out/change.patch  the patch, when there is one (withheld on credential findings)
~/.agy-sdlc/state/<task>/out/logs/         prompts, agy output and live step logs (agent-<N>.steps.log, agent-<N>-cont-<K>.steps.log, agent-<N>-denial.steps.log), setup, checks, streamed review-<N>.ndjson reviews
~/.agy-sdlc/state/<task>/out.stage/        atomic staging dir during Resume (swapped via out.prev/ on finish)
~/.agy-sdlc/state/<task>/last-result.json  failed resumed attempt result when an existing verified out/ checkpoint is preserved
~/.agy-sdlc/state/<task>/attempts/<0001>/  archived prior pass results and logs (capped at 10)
~/.agy-sdlc/state/copies/                  hardened bare repo mirrors cached between runs
~/.agy-sdlc/state/plans/                   read-only planning checkouts, logs, and plan progress snapshots
~/.agy-sdlc/state/schemas/                 slot-private report schemas (slot-<slot>-*.json) passed to agy
~/.agy-sdlc/state/locks/                   lock files (task-<id>, agent-1..agent-<N>, copy-<name>, worker)
/tmp/agy-{ctx,diff,logs}-*/                task-scoped 0700 dirs with 0400 SHA-256 context attachments, review/merge diffs, and scrubbed check logs (removed on exit)
```

Task directories are lowercased. The work root and the state root must be
separate trees: `run` refuses any layout that puts one inside the other,
because `agy` may write anywhere in the work root ([run package](/modules/run.md)).

Once the result is written, the checkout and its git directory are removed,
since publishing reads only the outputs. `--keep-checkout` on `run` or `serve` leaves
them, for debugging, until the task's next run starts clean.
