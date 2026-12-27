---
type: Package
title: workspace
description: Checkout setup, checkpoint loading and seed application, 3-way merge preparation, repo setup execution, and bounded read-only diff and log staging for worker runs.
tags: [worker, workspace, checkout, checkpoint, staging]
resource: internal/worker/workspace
sensitivity: internal
bundle: agy-sdlc
status: draft
generated: { by: agent:antigravity, at: 2026-11-21T03:20:00Z }
---

# workspace

`internal/worker/workspace` prepares and manages the per-task checkout and
staged read-only directories for [run package](/modules/run.md). It isolates
checkout lifecycle, checkpoint recovery, setup command execution, and log
staging from agent turn execution ([turn](/modules/turn.md)) and post-turn
verification ([validator](/modules/validator.md)).

## Responsibilities

- **Directory and atomic staging lifecycle.** `MakeDiffDir` and `MakeLogDir`
  create task-scoped `0700` read-only staging directories under `/tmp` (falling
  back to the OS temp directory) with resolved symlinks. `RecoverInterruptedOut`,
  `PrepareResumeDirs`, `PrepareCleanDirs`, and `CommitCheckpointDir` preserve
  archived passes under `<state>/<task>/attempts/` (`AttemptsDir`) across both
  resumed and clean runs while keeping `<state>/<task>/out` intact during
  resumed runs (staging in `out.stage` and swapping via `out.prev` on commit);
  `RecoverInterruptedOut` returns an error and leaves `out.prev` intact when
  restoring an interrupted swap fails. `ArchivePass` snapshots each finished
  pass's `result.json` and regular `logs/*` files (skipping symlinks) atomically
  into `<state>/<task>/attempts/<seq>/` and prunes older numbered directories
  beyond `MaxArchivedPasses` (`10`).
  `WriteAtomic` and `WriteTempPatch` write `0600` files atomically via temp file
  and rename.
- **Clone, 3-way merge, and review-diff staging.** `Workspace.Clone`,
  `Workspace.PrepareMerge`, and `DefaultPrepareMerge` / `DefaultPrepareSeedMerge`
  run shallow clones and base-sync 3-way merges via [gitx](/modules/gitx.md)
  under `CloneTimeout`, staging pre-chunked Change B and Change A diffs into
  `DiffDir`. `Workspace.StageReviewDiff` delegates to `Repo.WriteReviewDiff`
  when `DiffDir` is set to stage scrubbed `0400` rename/copy-aware (`-M -C`)
  `review-*` diff chunks from `baseSHA` to `treeSHA` into `DiffDir` for
  CodeRabbit review triage.
- **Zero-token planner target drift resolution.** `Workspace.ResolvePlanTargets`
  checks valid `Task.PlanTargets` against `Workspace.BaseSHA` via a single
  batched `Repo.TargetBlobs` (`--literal-pathspecs ls-tree -z --full-tree`)
  lookup with zero commit-ancestry or `copies/` dependency, classifying each
  planned target into `DriftUnchanged`, `DriftModified` (blob SHA changed or
  replaced by non-blob), `DriftDeleted` (deleted/renamed upstream),
  `DriftCreatedUpstream` (planned new file now exists upstream), or
  `DriftPlannedNew` (planned new file still absent) onto `Workspace.PlanTargets`
  ([task](/modules/task.md)).
- **Checkpoint loading and seed application.** `LoadCheckpoint` opens `p.Out`
  through `os.OpenRoot` with `O_NONBLOCK` regular-file verification to read
  `result.json`, `change.patch`, prior `BypassedFindings`,
  `MarkerlessConflicts`, `ConflictSeparators` (per-path per-width slices
  validated by `SanitizeConflictSeparators` against `MaxCheckpointEntries`,
  `MaxConflictSeparatorWidths` (`16`), unique normalized marker widths, and
  `MaxConflictSeparatorContexts` (`512`) SHA-256-hashed neighbor contexts, with
  `ToTaskConflictSeparators` converting all widths and contexts intact without
  silent truncation), and
  `logs/seed.json` / `logs/seed-check.log` notes (with `formatCheckpointFindings`
  locally mirroring `Comment`-first + deduplicated labeled `Suggested fix`
  formatting and two-stage `turn.MaxReport` `24 KiB` hint dropping without
  importing `validator`).
  `Workspace.ApplySeed` and `Workspace.ApplySeedMerge` apply saved patches onto
  current `BaseRef` (or 3-way merge them when `BaseRef` advanced, adapting and
  carrying `ConflictSeparators` via `ConflictMarkersWithSeparators` and
  `AdaptForBase`), running
  `ParsePatch` (enforcing declared hunk line counts), static and staged seed
  safety inspection (`EnsureSeedVerdict`, `InspectSeedWithStagedAt`,
  `InspectSeedStatic`), `SecretsAgainstSeed`, and `VerifyAppliedSeedTree`,
  reusing a saved patch as verified only when the repacked tree matches the
  saved seed patch verbatim.
- **Setup execution and read-only log staging.** `ExecCommand` and
  `Workspace.Exec` run repo setup and check commands in a process group
  ([proc](/modules/proc.md)) with scrubbed environments and optional Seatbelt
  wrapping ([seatbelt](/modules/seatbelt.md)), and `Workspace.ValidateSandbox`
  pre-validates `Setup`, `Checks`, and enabled `UIVerify` target commands
  (`Build`, `Install`, `Start`, `ReadyCheck`, `Teardown`) fail-closed before
  anything executes. `ReadVerifyDiagnostics` reads `logs/browser-diagnostics.json`
  (including `console_errors`, `page_errors`, `failed_requests`, `blocked_requests`,
  `auth_errors`, and `not_found_navigations`) and `logs/start-*.log` through `os.OpenRoot`, opening `verify/logs` via
  `Lstat` + `O_RDONLY|O_DIRECTORY|O_NONBLOCK` + `SameFile` verification so a
  FIFO placed there by an untrusted target process cannot block reads. `StageLocalLog`,
  `StageSeedCheckLog`, `PrepareResolveChecks`, and `StageLogFile` stream-scan
  unclipped logs with [secretscan](/modules/secretscan.md) up to
  `MaxLogScanBytes` (`64 MiB`, withholding logs that exceed the scan budget),
  redact matching lines via `secretscan.RedactLines` (with whole-block
  fallback for surviving multi-line matches), return a smart head+error+tail
  inline excerpt (`smartLogExcerpt`), deduplicate identical matrix CI failure
  staged logs via `turn.GroupDuplicateChecks` (preserving all entries on
  `Task.PR.Checks`), bound oversized output to `8 MiB`, and write fenced `0600`
  files into `LogDir`. `MakeContextDir` creates a
  task-scoped `/tmp/agy-ctx-*` directory (`0700`) for staging read-only
  hydrated ticket attachments ([hydrator](/modules/hydrator.md)).
