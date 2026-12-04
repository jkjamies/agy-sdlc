---
type: Package
title: validator
description: Post-turn verification in explicit order covering protected and review-held os.Root snapshots, conflict-marker and repository checks, symlink and credential guards, and CodeRabbit CLI review triage with circuit breaking.
tags: [validator, verification, checks, coderabbit, security]
resource: internal/validator/validator
sensitivity: internal
bundle: agy-sdlc
status: draft
generated: { by: agent:antigravity, at: 2026-11-21T03:20:00Z }
---

# validator

`internal/validator/validator` lives in the peer `internal/validator/` layer,
isolated from worker authoring (`internal/worker/`), agent implementations
(`internal/agent/`), and control-plane (`internal/orchestrator/`) packages
([Architecture tests](/tooling/architecture-tests.md)). It links only the
standard library, `internal/validator/`, and non-GitHub `internal/platform/`
(consuming [agentrt](/modules/agentrt.md) report types `agentrt.Report` and
`agentrt.ThreadReport`). [run package](/modules/run.md) wires worker turns and
validator verification through typed values.

## Verification order

1. **Baseline snapshots (`Baseline`).** Captures case-insensitive `os.Root`
   fingerprints (`Snapshot`, `SnapshotFiltered`) for hard-protected paths
   (`Config.AllProtected`) and review-held paths (`Config.AllHeld`), tracks
   committed repository-internal symlink aliases (`SymlinkMappings`), detects
   case-insensitive checkouts (`CheckoutCaseInsensitive`, `SameTrackedHeldFile`),
   checks symlink confinement (`Symlinks`), and runs baseline-aware credential
   scans (`secretscan.Baseline`).
2. **Pre-check tree integrity (`Validator.VerifyRound`).** Checks the agent's
   `Report.Outcome`, verifies `HEAD` has not moved, detects hard-protected path
   modifications (stopping `KindNeedsHuman`), verifies whether the tree changed
   (handling same-tree finding triage and `KindResolve` thread-only answers),
   checks unresolved 3-way conflict markers, leftover conflict-introduced
   separator lines (from `MergePrep.ConflictSeparators` and resumed
   `SeedSeparators`), and markerless conflicts (`UnresolvedConflicts`, with
   `UnresolvedMarkerlessForCheckpoint` and `UnresolvedSeparatorsForCheckpoint`
   persisting still-unresolved baselines across all distinct marker widths onto
   non-publishable checkpoints without truncating separator contexts), and
   refreshes post-merge `Setup` commands when
   required (`RunInitialMergeSetup`).
3. **Repository checks and post-check guards.** Runs `Config.Checks` in order
   with per-check timeouts, re-verifies `HEAD`, hard-protected paths,
   review-held paths (refusing `.gitignore`-hidden edits and `NoPR` review-held
   edits while recording tracked held edits in `ProtectedFiles`), disallowed
   symlinks, and added credentials (`secretscan.Baseline`). Failures return
   `KindRetry` with fenced feedback up to `Budget.CheckFixes()`.
4. **CodeRabbit CLI review and triage.** Skips review when `CodeRabbitOff` is
   set or `.coderabbit.yaml`/`.yml` was modified, returning `task.Unreviewed`. A
   clean conflict-free base merge where both the pre-check and post-check trees
   equal `CleanTreeSHA` and no bypassed blocking findings remain also skips
   review and returns `task.ReadyForPR` with `CleanMerge` set; otherwise runs
   [coderabbit](/modules/coderabbit.md) (`Deep: !Config.CodeRabbitDeepOff, Fresh: true` on Checkout
   Review #1 and `Deep: false, Fresh: false` on in-checkout follow-ups, retrying
   rate limits via `Sleep`), scrubs retained `logs/review-<N>.ndjson` output
   without altering in-memory parsing or rate-limit handling, skips speculative
   `Question:` verification probes (`IsQuestion()`, keeping them in the NDJSON
   log so [publish package](/modules/publish.md) surfaces them under
   `Verification questions` while `critical` and unknown-severity findings still
   block), filters untouched-file drift via per-file content digests
   (`ReviewedFiles`, `RestoreCheckpoint`, `SeedMergeReviewedFiles`), tracks
   adversarial per-finding verdicts (`fixed`, `invalid`, `needs_person`),
   enforces the `>3` repeated-finding circuit breaker (`BypassedFindings`,
   persisted with a hashed `FingerprintID` so clipped or redacted titles keep
   bypass identity across resume, with `RestoreCheckpoint` skipping seeded
   entries lacking a valid `FingerprintID`), accumulates `ReviewStats`, clears any stale
   `Progress.Addressing` when `StageReview` starts, formats retryable
   feedback using embedded templates under `internal/validator/validator/prompts/`
   (`Feedback`, with `review_feedback.md` requiring adversarial verification of
   each finding's `Comment` against checkout code, repository-agnostic
   instructions/contracts, and ticket/plan scope before modifying code, framing
   `Suggested fix` as an optional untrusted hint, and guiding reverting
   incidental formatting hunks or banking out-of-scope findings as `invalid`;
   `FormatNumberedFindings` renders `Title` plus trimmed `Comment` first and
   distinct `CodegenInstructions` underneath under a `Suggested fix` untrusted-hint
   label, dropping secondary hints on findings with a `Comment` first and then
   any remaining hints if output exceeds `maxReport` `24 KiB` before `Feedback.Review`
   calls `Clip`). `VerifyRound` returns a typed `Outcome`: `KindPass`,
   `KindRetry`, `KindNeedsHuman`, or `KindFailed`, with `Outcome.FixItems`
   (`[]task.ProgressItem` built from active blocking and `minor` findings via
   `ScrubFindingText`—scanning both raw text and an unclipped copy normalized to
   strip invalid UTF-8, control, and format runes—before single-line `160`-rune
   clipping and capped at `50`) populated on CodeRabbit review-fix retries.
