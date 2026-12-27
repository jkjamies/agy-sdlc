---
type: Package
title: validator
description: Post-turn verification in explicit order covering protected and review-held os.Root snapshots, conflict-marker and repository checks, symlink and credential guards, and risk-tiered single-pass CodeRabbit CLI review triage.
tags: [validator, verification, checks, coderabbit, security]
resource: internal/validator/validator
sensitivity: internal
bundle: agy-sdlc
status: draft
generated: { by: agent:antigravity, at: 2026-11-21T03:20:00Z }
---

# validator

`internal/validator/validator` lives in the peer `internal/validator/` layer,
isolated from worker authoring (`internal/worker/`) and control-plane
(`internal/orchestrator/`) packages ([Architecture tests](/tooling/architecture-tests.md)).
It links only the standard library, `internal/validator/`, and
`internal/platform/`. [run package](/modules/run.md) wires worker turns and
validator verification through typed values.

## Verification order

1. **Baseline snapshots (`Baseline`).** Captures case-insensitive `os.Root`
   fingerprints (`Snapshot`, `SnapshotFiltered`) for hard-protected paths
   (`Config.AllProtected`) and review-held paths (`Config.AllHeld`), tracks
   committed repository-internal symlink aliases (`SymlinkMappings`), detects
   case-insensitive checkouts (`CheckoutCaseInsensitive`, `SameTrackedHeldFile`),
   checks symlink confinement (`Symlinks`), and runs baseline-aware credential
   scans (`secretscan.Baseline`). For explicitly configured custom `**/`
   wildcard patterns, `walkWildcardsInRoot` prunes common large dependency and
   build directories (`node_modules`, `.venv`, `venv`, `target`, `dist`,
   `build`, `.next`, `.nuxt`, `.gradle`, `Pods`, `DerivedData`) unless
   explicitly targeted by a configured wildcard pattern, without skipping
   `.gitignore`-hidden files.
2. **Pre-check tree integrity (`Validator.VerifyRound`).** Checks the agent's
   `Report.Outcome`, verifies `HEAD` has not moved, detects hard-protected path
   modifications (stopping `KindNeedsHuman`), verifies whether the tree changed
   (handling same-tree finding triage—still running `runUIVerifyGate` when
   `finishVerified` passes—and `KindResolve` thread-only answers),
   checks unresolved 3-way conflict markers, leftover conflict-introduced
   separator lines (from `MergePrep.ConflictSeparators` and resumed
   `SeedSeparators`), and markerless conflicts (`UnresolvedConflicts`, with
   `UnresolvedMarkerlessForCheckpoint` and `UnresolvedSeparatorsForCheckpoint`
   persisting still-unresolved baselines across all distinct marker widths onto
   non-publishable checkpoints without truncating separator contexts), and
   refreshes post-merge `Setup` commands via `needsMergeSetupRefresh` (diffing
   `MergeSetupTree` against the current tree with `gitx.Repo.DiffTreePaths` for
   tech-stack-agnostic manifests, lockfiles, and relative setup script paths;
   failing open when `MergeSetupTree` is empty and never advancing it on skip)
   in `RunInitialMergeSetup` and `refreshMergeSetup` (on base syncs,
   `RunInitialMergeSetup` runs after `Baseline.Capture` so `cfg.Setup` must not
   mutate protected/held paths, and leaves `MergeSetupTree` empty on failure so
   Round 1 can harmonize semantic dependency mismatches before retrying).
3. **Repository checks and post-check guards.** Runs `Config.Checks` in order
   with per-check timeouts, re-verifies `HEAD`, hard-protected paths,
   review-held paths (refusing `.gitignore`-hidden edits and `NoPR` review-held
   edits while recording tracked held edits in `ProtectedFiles`), disallowed
   symlinks, and added credentials (`secretscan.Baseline`). Failures return
   `KindRetry` with fenced feedback up to `Budget.CheckFixes()`.
4. **Risk-tiered automated code review and triage (`EffectiveReviewProvider`).**
   Preserves hold precedence first: returns `task.Unreviewed` when the effective
   review provider is `"off"` (explicit `review_provider: "off"` or legacy
   `coderabbit_off`), or when `review_provider` is `"coderabbit"` and
   `.coderabbit.yaml`/`.yml` was modified (`AlwaysHeld`), and `KindNeedsHuman`
   on `NoPR` review-held edits. A clean conflict-free base merge where both the
   pre-check and post-check trees equal `CleanTreeSHA` and no bypassed blocking
   findings remain returns `task.ReadyForPR` with `CleanMerge` set. `KindResolve`
   PR fix rounds skip local review with `ReviewSkippedReason: "resolve"`, and
   low-risk `KindNew` PR tasks (`!NoPR && Risk == "low"`) skip local review
   with `ReviewSkippedReason: "low_risk"`, both finishing `task.ReadyForPR`.
   Medium/high-risk and untriaged `KindNew` tasks (and `NoPR` tasks) dispatch by
   provider:
   - **`"agy"` (`AgyReviewer`, `PassReviewer`, `agy_review.go`, `agy_review_prompt.go`):**
     pre-stages `StageReviewDiff` before Pass 1 (failing closed to `task.Unreviewed`
     on staging errors), pins `cfg.InstructionFiles` strictly from `base_sha` via
     `gitx.Repo.TargetBlobs` + `Blob` (regular file blobs `100644`/`100755` only,
     skipping committed git symlinks, redacted via `secretscan.RedactLines` before
     truncation), runs a separate fresh read-only `agy` session (`conversationID: ""`,
     `agy.ReadOnlySlotSettings`, `agy.ReviewSchema`, bounded by remaining task
     token budget / `DefaultReviewMaxTokens = 1_000_000` and remaining wall-clock
     `MaxDuration`), fails closed on malformed JSON/invalid enum/non-zero exit
     (scrubbing/clipping invalid enum values and skipping `reviewsUsed++` on
     `errReviewNotStarted`), filters `pre_existing` and `low`-confidence findings,
     maps `spec_gaps` and `test_gaps` into `coderabbit.Finding` + NDJSON events,
     and feeds blocking findings into the coding loop via `Feedback.ReviewWithDiff`.
     After the coding agent fixes Pass 1 findings (or modifies the tree after a
     clean Pass 1 such as a UI-verify fix round, or dismisses Pass 1 findings as
     `invalid` on `sameTree` or a reverted patch) and passes checks, runs 1
     bounded **post-fix delta audit** (`runPostFixAudit`) staging both
     `StageReviewDiff(baseSHA..treeSHA)` and `StageReviewDeltaDiff(reviewedTreeSHA..treeSHA)`
     (`delta-` prefix, both failing closed on staging errors) along with prior
     findings and fenced declined rationales (never silently suppressing Pass 2
     blocking findings via agent `invalid` verdicts, and clearing re-confirmed
     blocking findings from `declinedFindings`): zero blocking findings finishes
     `task.ReadyForPR`; remaining blocking findings hold `KindNeedsHuman` with
     patch; audit errors/incomplete hold `task.Unreviewed`.
   - **`"coderabbit"`:** runs at most 1 fresh [coderabbit](/modules/coderabbit.md) CLI pass (`Deep: !Config.CodeRabbitDeepOff`, retrying
   rate limits and recoverable transient `connection` errors (`TransientError`,
   up to 3 retries with `15s`, `45s`, `90s` backoff tracked independently of
   rate-limit waits, bounded by remaining `max_duration`, updating
   `Progress.RateLimitWait`, preserving every attempt in `res.Raw` and
   `review-<N>.ndjson`, excluding exhausted transient failures from
   `reviewsUsed`, and returning `Canceled: true` if context cancels during
   backoff) via `Sleep` and verifying `preDigests` vs `postDigests` so
   intra-review tree mutation stops as `KindNeedsHuman`), scrub retained
   `logs/review-<N>.ndjson` output without altering in-memory parsing or
   rate-limit handling, skip speculative `Question:` verification probes
   (`IsQuestion()`, keeping them in the NDJSON log so
   [publish package](/modules/publish.md) surfaces them under
   `Verification questions` while `critical` and unknown-severity findings still
   block), and track adversarial per-finding verdicts (`fixed`, `invalid`,
   `needs_person`) across at most 1 post-review fix turn: `RestoreCheckpoint`
   restores valid `BypassedFindings` (`FingerprintID`), `FixedFindings` and
   `DeclinedFindings` record addressed vs declined `FingerprintID`s, `ReviewStats`
   computes `Accepted` directly from `fixed` verdicts once post-fix checks pass,
   and once post-fix checks and guards pass (`reviewsUsed >= 1`) `runReviewGate`
   settles directly via `finishVerified` (`verdict: "fixed after review"`)
   without a second local CLI pass—preserving `v.unreviewedReason` so an
   unreviewed CodeRabbit error/incomplete result is never promoted to
   `task.ReadyForPR` on a subsequent UI fix round. When blocking findings are present,
   `runReviewGate` passes **only** `activeBlocking` to `Feedback`,
   `recordActionableFindings`, `pendingFindings`, and `buildFixItems` without
   piggybacking unrelated `minor` findings, and sends `activeMinors` only when
   `len(activeBlocking) == 0 && minorThreshold > 0 && len(activeMinors) >= minorThreshold`.
   Before formatting retry feedback, `VerifyRound` captures `treeSHA` via
   `Repo.PatchWithTree` and `runReviewGate` invokes `Validator.StageReviewDiff`
   against `v.reviewBaseSHA()` and `treeSHA` (failing soft on non-cancellation
   errors) so `Feedback.ReviewWithDiff` appends a single randomly fenced
   `DIFF-MANIFEST` (rendered via `gitx.WriteChunkManifest` and embedded
   `prompts/review_diff_manifest.md`). `Validator` clears any stale
   `Progress.Addressing` when `StageReview` starts, formats retryable
   feedback using embedded templates under `internal/validator/validator/prompts/`
   (`Feedback`, with `review_feedback.md` requiring adversarial verification of
   each finding's `Comment` against checkout code, the staged `DIFF-MANIFEST`,
   repository-agnostic instructions/contracts, and ticket/plan scope before
   modifying code, framing `Suggested fix` as an optional untrusted hint,
   enforcing a bright-line diff-origin rule—defining `fixed` strictly as a
   defect introduced by this diff relative to `base_sha` or violating an
   explicit ticket/plan requirement, routing pre-existing behavior on `base_sha`
   including unchanged refactored code and `refactor` behavior changes to
   `invalid` or `needs_person` with zero file edits, and guiding reverting
   incidental formatting hunks;
   `FormatNumberedFindings` renders `Title` plus trimmed `Comment` first and
   distinct `CodegenInstructions` underneath under a `Suggested fix` untrusted-hint
   label, dropping secondary hints on findings with a `Comment` first and then
   any remaining hints if output exceeds `maxReport` `24 KiB` before `Feedback.Review`
   calls `Clip`). `VerifyRound` returns a typed `Outcome`: `KindPass`,
   `KindRetry`, `KindNeedsHuman`, or `KindFailed`, with `Outcome.FixItems`
   (`[]task.ProgressItem` built from the active blocking findings—or minor
   findings on minor-only passes—via
   `ScrubFindingText`—scanning raw text as well as unclipped single-line and
   multiline copies normalized to strip invalid UTF-8, control, and format
   runes—before single-line `160`-rune `Summary` clipping, capped at `50` items,
   and populating optional bounded multiline `Detail` from `Comment` plus
   distinct `CodegenInstructions`—or clipped `Title`—only when it adds more than
   `Summary`, enforcing `task.MaxProgressDetailRunes` per item and
   `task.MaxProgressDetailTotalRunes` across all items) populated on CodeRabbit
   review-fix retries.
5. **Blind UI verification gate (`uiverify.go`).** When step 4 returns a
   publishable `KindPass` (`ReadyForPR` or `Unreviewed`)—other than the clean
   3-way merge fast path (`CleanMerge: true`), which returns before review and
   skips UI verification—`UIVerifier` is wired, `Config.UIVerify.Enabled()`, and
   `Task.VerificationPlan != nil` (skipping `KindResolve` fix rounds when `ui_verify.ui_paths` is set and the round's diff touches only non-UI files), runs the post-edit blind UI verification flow
   ([verifier](/modules/verifier.md)) on the reviewed, settled code (avoiding
   duplicate simulator builds when CodeRabbit flags code issues first), updating
   `StageVerify` progress, passing `KindResolve` review deltas from `PR.Threads`
   and `PR.Comments` plus bounded, scrubbed `ReachabilityNotes` captured from
   the coding agent's `Report`, and re-checking `HEAD`, protected paths,
   symlinks, and patch equality after the run. Before blaming the coding agent
   on a `failed` verdict, a deterministic zero-LLM check
   (`classifyEnvReachabilityFailure`) inspects `ReadVerifyDiagnostics` output
   (`logs/browser-diagnostics.json` `auth_errors` 401/403, `not_found_navigations`
   document 404, `blocked_requests` without `page_error`, or unreachable/refused
   network errors, plus fatal `logs/start-*.log` server crashes) and reclassifies
   environment/reachability failures directly from `failed` to `unverifiable`
   with zero coding retries. Under `mode: "gate"` (default), remaining `failed`
   verdicts reset `checkFixes` and trigger at most `max_verify_fixes` (`1`
   default) coding fix rounds with fenced `UI-VERIFY-FAILURES` feedback
   (including bounded, secret-scrubbed diagnostics, explicit anti-distortion
   guidance instructing the coder to return `outcome: "blocked"` with
   `open_questions` rather than weakening code if the plan or environment is
   wrong), `FixItems`, and `0400` staged failure screenshots
   (`StageVerifyFeedback`) before halting as `KindNeedsHuman`;
   `passed_with_deviation` proceeds unless `strict_deviations` is set; and
   `unverifiable` (or harness errors) passes PR tasks through with
   `Result.UIVerification.Status == "unverifiable"` (scrubbing `Summary`) so
   [flow](/modules/flow.md) publishes a held `needs-human` Draft PR for manual
   UI confirmation while `NoPR` branch-only tasks still halt as `KindNeedsHuman`.
   Under `mode: "advisory"`, results and telemetry (`VerifySeconds()`,
   `VerifyUsage()`, `LastUIVerification()`) are recorded without blocking or
   holding drafts.
