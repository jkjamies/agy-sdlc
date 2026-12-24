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

`internal/worker/run` coordinates the loop that [run](/workflows/run.md)
describes end to end, split across four focused files (`run.go`, `package.go`,
`progress.go`, and `uiverify.go`). It is the sole package in `internal/worker/` permitted by
[Architecture tests](/tooling/architecture-tests.md) to import the peer
[validator](/modules/validator.md) and [verifier](/modules/verifier.md) layers, wiring checkout/checkpoint setup
([workspace](/modules/workspace.md)), prompt assembly and headless `agy` turns
([turn](/modules/turn.md)), post-turn verification (`validator`), and blind UI verification (`verifier`) into live
`progress.json` snapshots and verified `change.patch` + `result.json` outputs.
Directory layout and containment checks live in [layout](/modules/layout.md).

## API and dependency wiring

- **`Execute(ctx, task, config, layout, deps) (task.Result, error)`** runs one
  task and writes `result.json`, `change.patch` (when safe), and logs. The
  error is non-nil only when `result.json` itself cannot be written; every
  other problem becomes a `task.Outcome`.
- **`Deps` and `DefaultDeps`:** inject the external effects—`Agent` (`agy` turn
  runner and `/model` resolver), `Reviewer` (CodeRabbit CLI runner) or
  `ReviewAgent` (type-aliased to `validator.ReviewAgent`; when
  `cfg.EffectiveReviewProvider() == "agy"` and `Reviewer == nil`, `newRunner`
  constructs `validator.AgyReviewer` with remaining task token and wall-clock
  duration budgets (`remainingReviewTokens`, `remainingReviewDuration`) and
  `recordReviewUsage` charging `Result.ReviewUsage`, `Result.TotalTokens`
  (including total-only token counts), `budgetTokens()`, and live `Progress.Usage`), `UIVerifier`
  (optional override; defaults to `runnerUIVerifier` adapting
  [verifier](/modules/verifier.md) when `UIVerify.Enabled()` and
  `Task.VerificationPlan != nil`, resolving provider-scoped tools via
  `GlobalConfig.EffectiveToolsFor`, forwarding `AllowedOrigins`/`Viewport` to
  `driver.SessionConfig` and `driver.TargetConfig`, holding one `driver.Session`
  open across Verify #1 → Fix Round → Verify #2, and closing it via `defer`
  with a 30-second timeout on task exit),
  `VerifierConfig` (`*uiverify.GlobalConfig`, falling back to
  `Task.VerifierConfig` for two-user workers), `Clone`,
  `PrepareMerge`, `PrepareSeedMerge`, `Exec` (wired to `workspace.ExecCommand`
  in `DefaultDeps`, running setup/checks in a process group killed on exit),
  `Sandbox` (wrapping setup, checks, and UI verification/repro target commands in macOS Seatbelt when `sandbox_checks`
  is set, failing before anything runs if Seatbelt is unavailable), `Now`,
  `Sleep`, `UnsandboxedAgent`, and task-scoped read-only staging directories:
  - `DiffDir` (`MakeDiffDir`, ensured and cleaned on exit via
    `Workspace.EnsureDiffDir`, wired via `Workspace.StageReviewDiff` onto
    `Validator.StageReviewDiff` and `Workspace.StageReviewDeltaDiff` onto
    `Validator.StageReviewDeltaDiff` for base-sync/seed merge diffs, `0400`
    `review-` diffs, and separate `0400` `delta-` post-fix audit diffs);
  - `LogDir` (`MakeLogDir`, staging truncated setup/check logs, checkpoint
    `seed-check.log`, and oversized `KindResolve` check outputs and owner
    comments as `0600` fenced files);
  - `ContextDir` (`MakeContextDir`, forwarding worker-staged `0400`
    `/tmp/agy-ctx-*` attachments into `turn.Prompts`);
  - `VerifyStageDir` (`MakeVerifyDir`, staging `0400` UI verification failure
    screenshots via `workspace.StageVerifyScreenshots` for coding fix turns);
  - `ReadOnlyDirs` (passed into `turn.Prompts` so `read_scope_readonly.md`
    allows inspecting staged dirs while keeping writes denied).

## Coordinator lifecycle

1. **Workspace and checkpoint setup (`r.ws`, [workspace](/modules/workspace.md)):**
   - Loads any prior checkpoint via `workspace.LoadCheckpoint` (recovering
     interrupted `out.prev` swaps, opening files via `os.OpenRoot` +
     `O_NONBLOCK` regular-file verification, checking `Result.MatchesScope`, and
     returning `needs_human` with `Result.KeptCheckpoint = true` if loading
     fails with an existing `out/`).
   - Calls `workspace.PrepareResumeDirs` (staging into `out.stage/` while
     preserving `out/` and `attempts/`) or `workspace.PrepareCleanDirs`
     (clearing checkout and non-`attempts` state), checks committed
     `EscapingSymlinksFold`, resolves `PlanTargets` drift via
     `Workspace.ResolvePlanTargets` on `KindNew`, runs `Setup` (deferred until
     after `PrepareMerge` on base syncs so early aborts run `0` setups; on
     `task.Resume` non-merge-sync runs, anchors `Validator.MergeSetupTree`
     after `Setup` succeeds, and runs `Workspace.ApplySeed` falling back from
     3-way `PrepareSeedMerge` to 2-way `InspectPatch` + `Apply`), and snapshots
     hard-protected and review-held baselines via `validator.NewBaseline`
     (`r.base`).
   - Resolves the model via `agy.Resolve` in the task's state directory (never
     the checkout) and initializes `r.val` (`validator.New`, restoring any
     prior checkpoint `BypassedFindings` via `RestoreCheckpoint`).
2. **Outer round loop (`run.go`, `maxTurns = Budget.MaxRounds() + 1`):**
   - Delegates Round 1 prompt construction (`Brief`, `ResumeBrief`,
     `ResolveBrief`), turn execution (`Runner.Turn` / `Runner.FollowUp`),
     bounded 3× transient continuation retries, 1× soft-denial recovery, and
     per-conversation `UsageTracker` token-delta accounting to
     [turn](/modules/turn.md).
   - Hands each completed turn to `r.val.VerifyRound`
     ([validator](/modules/validator.md)), which runs pre-check guards, repo
     checks (with post-merge `Setup` refresh gated by `needsMergeSetupRefresh`
     on manifests, lockfiles, and relative setup scripts), post-check protected/held,
     symlink, and added-credential repair loops, and the risk-tiered `0`-or-`1`
     local CodeRabbit CLI review pass.
   - Checks `shouldResetContext` when `VerifyRound` requests a retry: if the
     completed round's `ContextTokens >= budget.ResetContext()` (default
     `200,000`) and `Report.Outcome` is `"done"` or `"blocked"`, `fixResetPrompt`
     clears the conversation ID, clears `Prompts.PlanTargets` and resolved
     conflict hints, marks
     `ContextReset: true`, and seeds a fresh conversation via
     `turn.Prompts.FixResetBrief`.
   - Tracks `r.threads`, `r.failedChecks`, and `r.prComments` across rounds on
     `KindResolve`, with the latest valid verdict per `T`/`C`/`P` ID winning
     (unanswered items default to `needs_person`).
3. **Live progress (`progress.go`):**
   - Maintains atomic `0600` `progress.json` under `r.p.Out` (`out.stage/`
     during `Resume`), flushing at every turn, check, and review transition and
     removing it once `result.json` is written.
   - Builds `r.activeAddressing` (`buildResolveAddressing` on `KindResolve`
     startup; `Outcome.FixItems` on review-fix retries) using
     `validator.ScrubFindingText` and `task.ClipProgress*` (single-line
     `Summary` up to 160 runes + multiline `Detail` up to 4,096 runes per item
     and `64 KiB` aggregate).
4. **Packaging and atomic commit (`package.go`):**
   - `failCheckpoint` (on `KindNew` failures with intact `HEAD` and untouched
     protected paths) and `failWithVerifiedPatch` (on denied-tool `sameTree`
     review rounds) preserve safe `change.patch` checkpoints with
     `PatchVerified` set accurately, withholding patches that touch protected
     paths, symlinks, submodules, or credentials.
   - `finishWithPatch` persists `MarkerlessConflicts` and hashed
     `ConflictSeparators` on non-publishable checkpoints, writes `change.patch`
     and `result.json` atomically (`MaxCheckpointResult = 1 MiB`), and on
     resumed runs without a replacement patch runs `Workspace.EnsureSeedVerdict`
     —keeping `out/` intact (`Result.KeptCheckpoint = true`) and writing
     `last-result.json` when the prior seed patch stays valid, or swapping
     `out.stage/` into `out/` via `workspace.CommitCheckpointDir` otherwise—and
     archives `result.json` and regular `logs/*` via `workspace.ArchivePass`
     (capped at `10` passes).
