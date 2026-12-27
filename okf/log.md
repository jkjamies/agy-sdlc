# Bundle Update Log

## 2026-12-27

* **Update**: replaced lossy `REPO-FILES` truncation on large repositories with lossless staging into the existing unified read-only context workspace (`/tmp/agy-ctx-*`): added `internal/planner/planner/repo_files.go` (`filterTrackedFiles`, `stageTrackedFiles`, `formatTrackedFilesWithStage`, `formatTrackedFilesOverview`) and embedded `prompts/repo_files_staged_section.md` so repositories fitting within `1,500` entries and `32 KiB` stay inline with zero disk I/O while larger repositories on tool-enabled turns (`Triage`, `Plan`, `GrillPlan`, `TargetPlanStage`, and checkout-fallback `RouteStage`) spill the complete, untruncated, `secretscan`/`URLUserinfo`-filtered, randomly fenced tracked file list (`0400` `O_EXCL` `repo-tracked-files.txt` pinned via `os.OpenRoot`, refusing relative, non-private, or symlink target directories including trailing-slash paths) into `in.ContextDir` or a private `0700` `/tmp/agy-ctx-*` directory exposed via `agy.ReadOnlySettingsWithDirs` (keeping zero-checkout `agy.NoToolsSettings()` `RouteStage` inline without broken `read_file` pointers) alongside a complete inline directory overview and `read_file` pointer; mirrored the same lossless unified-workspace staging in `internal/hydrator/hydrator` (unexported `MCPPassInput.repoFilesPath`, `stageMCPRepoFiles`, `formatMCPRepoFilesWithStage`, `AgyMCPRunner.prepareTurn` pre-validating scope before disk writes and preserving caller-owned `ContextDir` files on cleanup). Touched: [planner](/modules/planner.md), [hydrator](/modules/hydrator.md), [Security](/standards/security.md).
* **Update**: hardened UI bug reproduction and blind UI verification for enterprise-scale apps: raised `uiverify.MaxAllowedOrigins` from `8` to `64` (keeping the default allowed set strictly `TargetConfig.URL`'s own origin); split setup from bug assertions in repro flows (`PlaywrightFlow.SetupSteps` with exit code `3` / `driver.ErrReplaySetupFailed` and `normalizeReproFlow` relativization, optional Maestro `setup_flow_yaml` replayed requiring exit `0` on `base_branch` before full `flow_yaml` fails Red, and explicit assertion enforcement via `uiverify.HasPlaywrightAssertion` / `HasMaestroAssertion` / `FlowHasAssertion` in both `Verifier.Reproduce` and `canFastPathReplay`); extended `playwright_replay.mjs`, `provider_playwright.go`, and `workspace.ReadVerifyDiagnostics` with scrubbed `auth_errors` (401/403) and `not_found_navigations` (document 404); added a deterministic zero-LLM `classifyEnvReachabilityFailure` trap in `validator/uiverify.go` that reclassifies `StatusFailed` to `StatusUnverifiable` on auth/404/blocked-origin/unreachable/server-crash diagnostics without wasting coding retries; added optional `reachability_notes` to `agy.Report`/`ReportSchema`/`ResolveSchema` forwarded through `Validator` → `worker/run` → `Verifier.Verify` as fenced untrusted `REACHABILITY-HINTS` (capped at 12, scrubbed, never altering frozen `VerificationPlan` assertions) alongside explicit `outcome: "blocked"` anti-distortion guidance in `buildUIVerifyFeedback`; and wired `StatusUnverifiable` in `gate` mode to publish PR tasks as held `needs-human` Draft PRs (`Published.UIUnverified` in `flow` and `handoffWhy`/`handoffDetail` in `orchestrator`) while keeping `StatusFailed` strictly blocked and `NoPR` branch-only tasks halted as `NeedsHuman`. Touched: [uiverify](/modules/uiverify.md), [repoconfig](/modules/repoconfig.md), [verifier](/modules/verifier.md), [validator](/modules/validator.md), [agy](/modules/agy.md), [workspace](/modules/workspace.md), [flow](/modules/flow.md), [publish](/workflows/publish.md).

## 2026-12-24

* **Update**: redesigned the Setup UI for unified code review providers (`coderabbit` | `agy` | `off`) and exposed `agent_model.review` with full CLI↔Setup parity (Tier 2.3, PR 2 of 2): extended `internal/orchestrator/page` (`Setup.{ReviewProvider,CodeRabbitPR,CodeRabbitMinSeverity}`, `RepoState.{ReviewProvider,CodeRabbitPROff,CodeRabbitMinSeverity,EffectiveReviewProvider,ReviewLabel,ReviewClass}`, `AgentModelState.{Review,BuiltinReview}`, `AgentModelForm.Review`, `POST /api/setup/{review-provider,coderabbit-pr,coderabbit-min-severity}`, and adversarial `agy` hold matching in `workflow_worker.go`); added `cmd/agy-orchestrator/repo_review.go` (`setReviewProvider`, `useCodeRabbitPR`, `setCodeRabbitMinSeverity`) wired through `setup.go`/`setup_repos.go`/`setup_state.go` with CLI↔Setup parity tests in `parity_test.go`; updated `web/src/views/setup/ReposSection.tsx` (replacing inline binary CodeRabbit switches with clickable `Review: CodeRabbit` / `Review: AGY` / `Review: Off` chips and replacing the **CodeRabbit** drawer tab with a **Code Review** tab featuring a segmented `CodeRabbit` / `Adversarial AGY` / `Off` selector and conditional provider options) and `web/src/views/setup/ModelsSection.tsx` (adding the **Review** model input with built-in default `gemini-4-neon-high`); rebuilt `internal/orchestrator/page/dist/` and verified with Vitest, Go API/parity tests, and headless Chrome E2E tests. Touched: [page](/modules/page.md), [CLI](/modules/cli.md).

## 2026-12-23

* **Update**: added a unified per-repo automated code review provider (`review_provider`: `"coderabbit"` | `"agy"` | `"off"`) with a separate read-only adversarial `agy` reviewer session, bounded 1-pass post-fix delta audit, and dedicated `agent_model.review` setting (Tier 2.3, PR 1 of 2): added `ReviewProvider`, `ValidReviewProvider`, `EffectiveReviewProvider`, and `DefaultReviewModel` (`gemini-4-neon-high`) across `repoconfig`, `app.RepoOverride`, `task` (`Task.ReviewModel`, `Result.ReviewUsage` included in `Result.Usage()`), and `orchestrator` (`AgentModel.Review`, `ChooseReview`, populating `Task.ReviewModel` only for `agy`-reviewed repos, raising `maxCLIReviewsPerRun` to `2` and accumulating `ReviewUsage` in `runOf`); added `agy.ReadOnlySlotSettings` (`toolPermission: "request-review"`, scoped `read_file` allowlist, explicit deny on `write_file(*)`, `bash(*)`, `command(*)`, `mcp(*)`, URL tools, `.git`, secrets, sibling slots, and `stateRoot`) and `agy.ReviewSchema`; added `gitx.Repo.WriteNamedReviewDiff` (validated prefix) and `workspace.StageReviewDeltaDiff` (`delta-` prefix avoiding `review-` deletion collisions); implemented `validator.AgyReviewer` / `PassReviewer` (`agy_review.go`, `agy_review_prompt.go`) with `BaseSHA`-pinned `InstructionFiles` (`gitx.Repo.Blob` + scan-before-truncate `secretscan.RedactLines`), strict fail-closed JSON/enum parsing, `pre_existing`/`low`-confidence filtering, `spec_gaps`/`test_gaps` mapping, Pass 1 diff pre-staging, and bounded 1-pass `runPostFixAudit` (staging full + delta diffs and fenced declined rationales, never suppressing Pass 2 blocking findings via agent `invalid` verdicts, holding `KindNeedsHuman` if blocking issues remain); wired `worker/worker/review_agent.go` (`reviewAgentWithDirs`) and `worker/run` (`ReviewAgent` alias, `AgyReviewer`, `StageReviewDeltaDiff`, `recordReviewUsage`, `remainingReviewTokens`); gated `flow.buildResolvePolicy` (`AskReview`/`AskVerify` off under `review_provider: "agy"` or `"off"`), `cmd/agy-orchestrator` `doctor` (CodeRabbit CLI not required when no repo uses `coderabbit`), `model set --review`, and `repo set --review-provider`. Touched: [repoconfig](/modules/repoconfig.md), [agy](/modules/agy.md), [validator](/modules/validator.md), [task](/modules/task.md), [flow](/modules/flow.md), [run package](/modules/run.md), [worker](/modules/worker.md), [doctor](/modules/doctor.md).
* **Update**: hardened recent orchestrator, queue, worker, and verifier changes across 10 follow-up fixes: wired `pr_template` and `pr_author` into `app.RepoOverride` (`HasBaseSettings`, `ApplyTo`, strict `orchestrator.json` decoding); counted `repro/*` report artifacts against `maxVerifyFiles` instead of `maxFiles` in `queue.Server.check`; fixed offline `agy-orchestrator retry` to use the configured `--queue` directory (`e.queueDir`); preserved hidden `allow_run_script` and `ui_paths` fields when saving repo UI verification settings from Setup (`setup.RepoVerify`); ran `fitTaskContext` before `rec.Task.Validate()` in `Orchestrator.start` and `startRepro` so merged discussion/triage previews cannot fail the 64 KiB cap prior to fitting; hardened `workspace.readStartLogsSummary` to open `verify/logs` via `Lstat` + `O_DIRECTORY|O_NONBLOCK` + `SameFile` verification so a FIFO cannot block reads; bounded `gitx.Copies.RepoMetadata` lock waits and git reads with a finite 15s default timeout (`defaultMetadataTimeout`); rejected credential-shaped artifact paths in `page` disk-fallback verification/repro views and media endpoints (`validSafeArtifactPath`); wired `sandbox_checks` (`Deps.Sandbox`) through `workspace.ValidateSandbox` and `driver.TargetConfig.Sandbox` for UI verify/repro target commands (`Build`, `Install`, `Start`, `ReadyCheck`, `Teardown`, failing closed); and migrated `driver.scrubLogText`, `verifier.scrubBlock`, and `turn.scrubBlock` to linear-time, multi-line-safe `secretscan.RedactLines`. Touched: [app](/modules/app.md), [repoconfig](/modules/repoconfig.md), [queue](/modules/queue.md), [gitx](/modules/gitx.md), [page](/modules/page.md), [seatbelt](/modules/seatbelt.md), [verifier](/modules/verifier.md), [workspace](/modules/workspace.md), [turn](/modules/turn.md), [run package](/modules/run.md), [run](/workflows/run.md), [orchestrate](/workflows/orchestrate.md).

## 2026-12-21

* **Update**: bridged `Triage` → `Plan` (and `KindRepro`) codebase discovery through the unified context workspace while keeping `Triage` and `Plan` separate modular stages (Tier 2.2, PR 2 of 2): added `TriageInlineBytes` (`4 KiB`), `IsTriageItem`, inline `Triage codebase notes:` rendering under `FormatPromptOpts` (even under `ManifestOnly: true`, with staged `read_file` pointers when truncated), and priority eviction (`comment` → other native → `triage` → `mcp` → `discussion`) in `ctxbundle`; added `store.TriageContext` (`store/triage_context.go`, with `Clone`, `EqualTriageContext`, `FormatTriageContext`, `Record.ClearTriage`); extended `planner.Triage`, `triageJSONSchema` / `triageReproJSONSchema`, `agy_triage.md`, and `agy_plan.md` with optional scrubbed `notes` (up to `8 KiB`) and `relevant_files` strictly verified against `repo.TargetBlobs(ctx, baseSHA, ...)` regular files (up to `25`, cleared when `!workable`); added `hydrator.Store.{StageTriageNotes,ReadTriageNotes}` (scrubbed, `64 KiB` raw cap, randomized `TRIAGE-NOTES` fence, never touching `bundle.json`) and `Hydrator.addTriageItem` (materializing `Kind: "triage"` without URL extraction into `UnresolvedLinks`, excluded from `mcpHydrationFingerprint` and the MCP native summary so `PlanStage` fast-skips MCP hydration); wired `Orchestrator.StageTriage`, `buildTriageContext`, `ensureTriageContext` / `ensureRecordContext`, `startRepro`, `cloneRecord`, `changed()`, all triage-invalidation clear paths, `loadTriageFromTable` in `cmd/agy-orchestrator`, and `Kind: "triage"` exclusion from dashboard `HydrationInfo.NativeItems`. Touched: [ctxbundle](/modules/ctxbundle.md), [hydrator](/modules/hydrator.md), [planner](/modules/planner.md), [store](/modules/store.md), [page](/modules/page.md), [orchestrate](/workflows/orchestrate.md).
* **Update**: added independent configurable routing/triage models, zero-checkout bare-mirror `RouteStage`, canonical `agy.NoToolsSettings()`, and `MCPFingerprint` persistence on `"capped"` passes (Tier 2.2, PR 1 of 2): added `DefaultRouteModel` (`gemini-helium-high`) and `DefaultTriageModel` (`gemini-4-neon-high`) in `repoconfig` and `task`; added `AgentModel.{Route,Triage}` with `Validate`, `ChooseRoute(rec)` (never consulting `repos[0].Model`), and `ChooseTriage(rec, repo)` (`rec.Model` → `Triage` → `Plan` → `repo.Model` → `Default` → `DefaultTriageModel`); added `agy.NoToolsSettings()` and switched `flow.DefaultPRAuthor` to reuse it; added read-only `gitx.Copies.RepoMetadata` (listing regular `100644`/`100755` blobs only and bounded UTF-8 root identity snippets without fetching or creating working trees); extracted `planner/agy_route.go` with `Agy.StageModelWhy`, `Agy.RouteMeta` / `RouteMetadataFromCopies`, and the zero-checkout `RouteStage` fast path (fencing `secretscan`-redacted `REPO-SUMMARIES` and tool-free `REPO-FILES` under `agy.NoToolsSettings()`, falling back to `cloneRepo` if any candidate mirror is missing); wired `--route`/`--triage` CLI flags, `triageAgy` `StageModelWhy` + `RouteMeta`, page API fields (`route`/`triage`/`builtinRoute`/`builtinTriage`), and `ModelsSection.tsx` (rebuilt `internal/orchestrator/page/dist/`); and hashed `limits.MaxTokens` into `mcpHydrationFingerprint` while persisting `MCPFingerprint` on `"capped"` passes so repeat retries at the same cap fast-skip while raising `max_tokens` still retries. Touched: [repoconfig](/modules/repoconfig.md), [task](/modules/task.md), [agy](/modules/agy.md), [gitx](/modules/gitx.md), [planner](/modules/planner.md), [hydrator](/modules/hydrator.md), [page](/modules/page.md), [orchestrate](/workflows/orchestrate.md), [Running it](/tooling/operations.md), [Machine setup](/tooling/machine-setup.md), [Security](/standards/security.md).

## 2026-12-20

* **Update**: upgraded deterministic log excerpts, line-level secret redaction, matrix CI dedupe, `Left` handoff summaries, and optional repo-agnostic PR authoring (Tier 2.7): added span-merged multi-line-safe `secretscan.RedactLines` (expanding terminated/unterminated PEM blocks and bare base64 private key bodies to line boundaries with whole-block fallback re-scan), wired into `workspace/logs.go` and `resolve.HydrateCheckLogs` (keeping whole-log withholding on oversized streamed logs); replaced trailing-only inline log clipping in `StageLocalLog` with head+error+tail `smartLogExcerpt`; added `turn.GroupDuplicateChecks` / deduplicated `CheckList` and shared staged log pointers in `PrepareResolveChecks` (preserving all entries on `Task.PR.Checks`); synthesized scrubbed `flow.Left.HandoffSummary`; added `gitx.Repo.TreeFiles`, `gitx.Repo.DiffStat`, and `task.Task.TriageKind` (populated from `rec.Kind`); added `repoconfig.Config.{PRTemplate,PRAuthor}` / `EffectivePRAuthorModel`; added GitHub native single and multi-template discovery (`publish.MatchTemplatePaths`, `SelectPRTemplate`) read strictly from `BaseSHA` via `publish.Change.OnBaseClone` (`flow.discoverPRTemplatesAtBase`); and added zero-tool headless `flow.DefaultPRAuthor` (wired in `cmd/agy-orchestrator/main.go`) plus `publish.SanitizeAuthoredPR` (forced unchecked checkboxes, stripped sign-offs/comments/closing refs), `TitleWithOverride`, and `BodyWithAuthor` failing open to deterministic `Title`/`Body`. Touched: [secretscan](/modules/secretscan.md), [workspace](/modules/workspace.md), [resolve package](/modules/resolve.md), [turn](/modules/turn.md), [flow](/modules/flow.md), [publish package](/modules/publish.md), [publish](/workflows/publish.md), [Security](/standards/security.md), [gitx](/modules/gitx.md), [task](/modules/task.md), [repoconfig](/modules/repoconfig.md).
* **Update**: trimmed UI verification tokens, media overhead, and retry costs (Tier 2.6): allowed `verification_plan: null` with a required, secret-scrubbed, bounded `verification_skip_reason` in `planner` (`PlanResult.VerificationSkipReason`, `verification_plan_section.md`) when a ticket has no user-visible UI impact; added optional per-repo `ui_verify.ui_paths` globs on `repoconfig.UIVerifyConfig` (`MatchesAnyUIPath`, validated and cloned) to skip UI verification on `KindResolve` fix rounds touching only non-UI files; updated `playwrightProvider.PromptHints` so `browser_take_screenshot` inline images are not re-read via `read_file`; switched unset global `record_video` default to off (`EffectiveRecordVideo()`) and failures-only retries (`EffectiveRecordVideoForAttempt(attempt)` recording when `attempt > 1`, explicit overrides preserved); added `canFastPathReplay` in `Verifier.Verify` to skip redundant LLM MCP turns when a single `bug_repro` scenario passes deterministic Red→Green replay with no review deltas (plus a focus note for multi-scenario plans); captured bounded background target server `stdout`/`stderr` via `syncCappedBuffer` / `osRunningProc.Output()` flushed into `logs/start-N.log` (and appended to early-exit errors) plus confined `workspace.ReadVerifyDiagnostics` wired into `validator.buildUIVerifyFeedback`; and threaded `TurnRequest.ConversationID` into `runner.RunTurnOpts` so `Verifier.Reproduce` preserves its session and sends a concise `buildReproRepairPrompt` on Attempt 2. Touched: [uiverify](/modules/uiverify.md), [verifier](/modules/verifier.md), [repoconfig](/modules/repoconfig.md), [planner](/modules/planner.md), [validator](/modules/validator.md).
* **Update**: eliminated redundant base-sync and `Resume` seed-merge `cfg.Setup` runs while retaining the LLM harmonization turn on every base sync (Tier 2.5 Option C): added `gitx.Repo.DiffTreePaths` (SHA-validated, `--no-renames`, `-z`, sorted unique paths); added tech-stack-agnostic `validator/setup_gate.go` (`needsMergeSetupRefresh`, `anySetupRelevantPath`, `extractSetupScriptPaths`) covering universal lockfiles, manifests across common ecosystems, and relative script paths referenced by `cfg.Setup`, failing open when `MergeSetupTree` is empty and never mutating `MergeSetupTree` on skip; gated both `Validator.RunInitialMergeSetup` (emitting `task.StageSetup`) and `refreshMergeSetup` via `needsMergeSetupRefresh`; deferred `RunSetup` on `r.ws.IsMergeSync()` until after `PrepareMerge` in `worker/run/run.go` (so early aborts run `0` setups) while anchoring `r.val.MergeSetupTree` after `RunSetup` on `Resume` non-merge-sync runs; and added `Prompts.HasSetup` deferred-setup guidance in `FormatSyncSection` when conflicts and `cfg.Setup` are both present. Touched: [validator](/modules/validator.md), [run](/workflows/run.md), [turn](/modules/turn.md), [gitx](/modules/gitx.md), [run package](/modules/run.md).
* **Update**: unified `Discussion` Q&A into the lossless `ctxbundle` / `hydrator` disk context workspace: added stable comment `ID` on `tickets.Remark` (GitHub `int64`, Jira string) and `hydrator.Remark`; added `store.DiscussionRound` and monotonic `store.Record.DiscussionRev` (in cohesive sibling `internal/orchestrator/store/discussion.go`) with `ClearDiscussion()` called across all clear paths and ABA-safe `modelResultMatches`; added `hydrator.Store.StageDiscussionRound` / `ReadDiscussionRound` (immutable fenced files under `<own>/context/<id>/attachments/` up to `1 MiB` raw, never touching `bundle.json`), wired via `Orchestrator.StageDiscussion` and `approval.go`'s `appendDiscussionRound` (separate per-field scrubbing, multi-comment `CommentIDs`, `4 KiB` inline preview); materialized `Kind: "discussion"` items in `hydrator.Hydrate` before remark hydration, checking captured comment IDs before `addTextLinks` to block post-hoc edit URL smuggling and checking `ctx.Err()` before `Store.Save`; protected `Kind: "discussion"` items in `ctxbundle.InlineBounded` (inline preview retained, evicted last), `ctxbundle.FormatPromptOpts` (rendered inline first under `Owner Q&A and replan decisions:` with staged `read_file` pointers even under `ManifestOnly: true`), `hydrator.buildDiscussionContextSummary` (isolated from `maxMCPNativeItems`), and `orchestrator/context_fit.go` (`ensureDiscussionContext` merging by round ID, `fitTaskContextPreserveDiscussion`, `KindResolve` running `FitResolveTask` before dropping discussion); removed parallel `Task.Discussion`, `planner.Input.Discussion`, `ctxbundle.NewDiscussionMatcher`, `PromptOptions.ExcludeDiscussion`, `planner.clipDiscussion`, `turn.ClipDiscussion`, `hydrator.formatMCPDiscussion`, and separate `<<<DISCUSSION-...>>>` prompt fences; excluded `Kind: "discussion"` from dashboard `HydrationInfo.NativeItems` while resolving full staged text via `page.Page.DiscussionText` (with post-prune fallback). Touched: [orchestrate](/workflows/orchestrate.md), [ctxbundle](/modules/ctxbundle.md), [hydrator](/modules/hydrator.md), [planner](/modules/planner.md), [turn](/modules/turn.md), [task](/modules/task.md), [store](/modules/store.md), [run](/workflows/run.md), [Glossary](/orientation/glossary.md), [page](/modules/page.md).
* **Update**: added PR review hygiene, decoupled PR review toggle, and per-repo CodeRabbit severity floor (Tier 2.4): added `CodeRabbitPROff` (`coderabbit_pr_off`, CLI `--coderabbit-pr`) and `CodeRabbitMinSeverity` (`coderabbit_min_severity`, CLI `--coderabbit-min-severity all|minor|major|critical`, `ValidMinSeverity`) to `repoconfig.Config` and `app.RepoOverride`; wired `AskReview` on `!cfg.CodeRabbitOff && !cfg.CodeRabbitPROff` and `Policy.MinBotSeverity` in `flow.buildResolvePolicy`; extracted `botSeverityRank` from `resolve.ParseBotSeverity` (stripping trailing parenthetical badge qualifiers such as `Nitpick (assertive)` and skipping leading standalone HTML comments), added `minSeverityRank`, `isBotQuestion` (excluding critical findings and only checking leading lines after optional HTML comments and up to two badge lines), `isBotReviewer`, `ownerEndorsed`, and `skipBotThread` so below-floor and non-critical `Question:` bot threads are skipped unless owner-endorsed (while preserving untagged bot threads and all human threads); and added `isCasualOwnerRemark` in `ownerConversationComment` so short single-line acknowledgments (`LGTM`, `thanks! 🚀`, `👍`, etc.) neither start fix rounds nor lift `needs-human`. Touched: [repoconfig](/modules/repoconfig.md), [resolve](/modules/resolve.md), [flow](/modules/flow.md), [resolve workflow](/workflows/resolve.md).
* **Update**: raised the default between-round context-reset threshold and trimmed prompt context bloat (Tier 2.1): raised `repoconfig.DefaultResetContextTokens` from `80,000` to `200,000` so warm KV caches survive Round 1; added `ctxbundle.NewDiscussionMatcher` and `PromptOptions.ExcludeDiscussion` to omit native comment items already recorded in `Discussion` and skipped already-hydrated links (`Hydrated: true`) in `External links referenced:`; passed `Discussion` through `hydrator.Input` so `addRemarkItems` skips adding duplicate owner comment items while still extracting URLs; switched planner `fencedMessage` and worker Round 1 `Prompts.Brief` to `ManifestOnly: true` with `ExcludeDiscussion` (removing redundant `Prompts.ManifestOnlyContext` and skipping empty `CONTEXT` fences); and consolidated per-block untrusted-data boilerplate into a single top-level notice in planner `fencedMessage` and worker `Brief`/`ResolveBrief`/standalone `FixResetBrief` (retaining standalone `untrusted` text in `DenialRecovery`). Touched: [repoconfig](/modules/repoconfig.md), [task](/modules/task.md), [run package](/modules/run.md), [run](/workflows/run.md), [ctxbundle](/modules/ctxbundle.md), [hydrator](/modules/hydrator.md), [planner](/modules/planner.md), [turn](/modules/turn.md).
* **Update**: bounded cached context reloads, preserved newest discussion/MCP items, and eliminated polling API storms (Tier 1, PR 3 of 3): applied `InlineBounded(ctxbundle.DefaultMaxInlineBytes)` in `loadCachedContext` so stale oversized cache files never fail `Task.Validate`; switched `DISCUSSION` clipping in `planner` (`clipDiscussion`) and `worker/turn` (`ClipDiscussion`) to tail-keep the newest entries chronologically with `[earlier discussion omitted]`; changed `ctxbundle.InlineBounded` to evict oldest native comments first, other native items oldest-first second, and MCP items oldest-first last; removed unconditional job log fetching from `resolve.FetchChecks`, exported `resolve.HydrateCheckLogs`, and invoked it lazily in `flow`'s `planResolveTask` only when planning a fix round with checks; added `Jira.SetOwnerID` / `OnOwnerID` with a mutex-protected `sourceLoader` cache keyed by `(baseURL, api, email, sha256(token))`; prepended validated `project in (...) AND ` keys to Jira `Find` JQL (keeping labels matched case-insensitively in code); and sent `labels=<trigger>` on GitHub `Find` issues requests. Touched: [ctxbundle](/modules/ctxbundle.md), [planner](/modules/planner.md), [turn](/modules/turn.md), [resolve](/modules/resolve.md), [flow](/modules/flow.md), [tickets](/modules/tickets.md).
* **Update**: enforced mid-turn, cache-weighted, and pre-worker token budgets (Tier 1, PR 2 of 3): added `task.CacheReadTokenWeightDivisor = 10` and `Usage.BudgetTokens()` across `task`, `agy`, and `store.Run.Tokens()`; added live mid-turn `TurnOpts.MaxTokens` cancellation in `agy.Runner` / `streamState` (`Run.TokenBudgetExceeded`, `Run.TokenLimit`, `stepUsage` fallback with `UsageIsTurnDelta = true`, no startup retry); excluded `ThinkingTokens` and `CacheReadTokens` from `turn.CounterReset` so transient dips do not trigger full cumulative re-charging; added `Runner.TokenCeiling()` and threaded `MaxTokens` through `turn.Runner` (stopping before continuations and denial recovery) and `worker/run` (`r.budgetTokens()`, saving `change.patch` on mid-turn stops); added per-stage ceilings in `planner.Agy` (`DefaultRouteMaxTokens = 250,000`, `DefaultTriageMaxTokens = 500,000`, `DefaultPlanMaxTokens = 1,500,000`, clamped to smaller `cfg.Budget.MaxTokens`); and updated `orchestrator` so `recordStageRun` clamps to repo `cfg.Budget` and charges post-activity `rec.Tokens`, `holdOverSpent` / `holdRepoOverSpent` halt sync/async triage, planning, and `startRepro` before spending, `applyOwnerActivity` includes pre-worker stage runs, and `recordDiscardedModelRuns` persists telemetry when stale async model results are discarded. Touched: [agy](/modules/agy.md), [task](/modules/task.md), [store](/modules/store.md), [turn](/modules/turn.md), [planner](/modules/planner.md), [run](/workflows/run.md), [orchestrate](/workflows/orchestrate.md).

## 2026-12-19

* **Update**: hardened protected-path snapshots, repro attachment fingerprinting, UI verify gates, and verifier inactivity timeouts (Tier 1, PR 1 of 3): replaced `**/CODEOWNERS` in `repoconfig.DefaultHeldPaths` with exact GitHub paths (`CODEOWNERS`, `docs/CODEOWNERS`, `.github/CODEOWNERS`) and pruned common large dependency/build directories (`node_modules`, `.venv`, `venv`, `target`, `dist`, `build`, `.next`, `.nuxt`, `.gradle`, `Pods`, `DerivedData`) during custom `**/` wildcard walks in `validator.walkWildcardsInRoot` unless explicitly targeted, without skipping `.gitignore`-hidden files; excluded `overflow:` attachments from `reproInputFingerprint` and added `store.ReproState.CheckedAt` watermark gating in `reproAttachmentsUpdated` (cleared on retries/skips); ran `runUIVerifyGate` after `sameTree` `finishVerified` passes in `Validator.VerifyRound` (keeping `task.Unreviewed` running UI verification) and copied saved `ReproFlow` onto `KindResolve` tasks in `applyPlanRound` when `VerificationPlan` is present; and passed `Timeout: 0` with `MaxDuration: req.Timeout` from `Verifier.Verify` and `Verifier.Reproduce` so `driver` applies its `5m` sliding inactivity guard inside the overall turn ceiling. Touched: [Security](/standards/security.md), [repoconfig](/modules/repoconfig.md), [validator](/modules/validator.md), [verifier](/modules/verifier.md), [store](/modules/store.md).

## 2026-12-18

* **Update**: replaced built-in `gemini-4-hydrogen-high` model defaults with `gemini-helium-high` (`repoconfig.DefaultModel`, `DefaultHydratorModel`, and `DefaultVerifyModel` while keeping `DefaultPlanModel` on `gemini-4-neon-high`) so all built-in defaults use Neon and Helium exclusively. Touched: [repoconfig](/modules/repoconfig.md), [task](/modules/task.md), [worker](/modules/worker.md), [hydrator](/modules/hydrator.md), [run](/workflows/run.md), [orchestrate](/workflows/orchestrate.md), [Security](/standards/security.md).
* **Update**: added native `.webm` video recording parity for Playwright web verification and bug reproduction without `ffmpeg` (`#189`, Slice 4): added `browser_start_video` and `browser_stop_video` to `uiverify.DefaultPlaywrightTools` alongside `FilterVideoTools` and `HasPlaywrightVideoTools` (`internal/platform/uiverify/provider.go`) so `record_video: false` strips video tools at the `agy` permission layer; added `PromptHints.VideoRecordingNote` (`playwrightProvider` instructs `browser_start_video` to `recording.webm` and `browser_stop_video` before `browser_close` when `RecordVideo` and video tools are enabled) and `TurnRequest.SyncVideo` (`internal/verifier/driver/{interfaces,driver,provider_playwright,media,turn}.go`), extending `hasVideoMagic`/`validateVideoFile`/`CollectArtifactsWithProvider` with WebM EBML (`0x1A45DFA3`) validation and streaming confined atomic `.webm`/`.mp4` sync from ephemeral turn dirs (normalizing to `recording.webm`/`recording.mp4` without ever clobbering a harness-owned `recording.mp4`); wired `FilterVideoTools`, `VideoRecordingNote`, and `SyncVideo` in `Verifier.Verify` and `Verifier.Reproduce`; added `.webm` (`video/webm`, EBML magic check, HTTP Range, `CSP: default-src 'none'`) to `apiConfinedMedia` (`internal/orchestrator/page/api_verify.go`); updated Playwright MCP setup guidance (`--caps=devtools`) in `cmd/agy-orchestrator/doctor_verifier.go` and tool descriptions in `web/src/views/setup/VerifierSection.tsx` (rebuilt `internal/orchestrator/page/dist/`). Touched: [uiverify](/modules/uiverify.md), [verifier](/modules/verifier.md), [page](/modules/page.md), [doctor](/modules/doctor.md).
* **Update**: added provider-dispatched Playwright `doctor` checks, multi-provider `verifier` / `repo verify` CLI flags, confined `.pw.json` / `logs/browser-diagnostics.json` media serving, and multi-provider Maestro + Playwright Setup UI (`#189`, Slice 3 of Playwright web verification): split `cmd/agy-orchestrator/doctor_verifier.go` into `maestroDoctorChecks` and `playwrightDoctorChecks` (`node` 18+, `npx`, non-blocking `playwright`/`playwright-core` replay probe, and masked `agy mcp list` server checks per `GlobalConfig.EffectiveMCPServerFor`); added `--provider maestro|playwright` on `verifier status|set` and `--allowed-origin`/`--viewport` on `repo verify` in `cmd/agy-orchestrator/verifiercmd.go` with CLI↔Setup parity in `cmd/agy-orchestrator/setup_verify.go` (`setup_verify_test.go`); extended `internal/orchestrator/page/api_verify.go` with `VerifierProviderState`/`VerifierProviderForm`, `AllowedOrigins`/`Viewport`, and confined `apiConfinedMedia` serving for `.pw.json` (`ValidatePlaywrightFlow` + `secretscan`) and exact `logs/browser-diagnostics.json` (`json.Valid` + `secretscan`, keeping generic `.json` blocked); upgraded `web/src/views/setup/VerifierSection.tsx` (multi-provider Maestro + Playwright MCP capability cards) and `RepoUIVerifyTab.tsx` (web `allowedOrigins`, `viewport`, `$AGY_TARGET_PORT` hints, and provider-aware platform defaults), rebuilt `internal/orchestrator/page/dist/`, and verified with Vitest, Go parity/security tests, and headless Chrome E2E tests. Touched: [doctor](/modules/doctor.md), [CLI](/modules/cli.md), [page](/modules/page.md).
* **Update**: implemented built-in `webPlatform`, background target server lifecycle with HTTP readiness probing, and `playwrightProvider` with embedded declarative `.pw.json` replay (`#189`, Slice 2 of Playwright web verification): added `BackgroundStartPlatform` and registered `web` / `playwright` in `internal/verifier/driver/interfaces.go`; added `internal/verifier/driver/platform_web.go` (`NeedsDeviceLock() == false`, `StartsInBackground() == true`, ephemeral loopback port allocation for `$AGY_TARGET_PORT` and `:0`, `uiverify.OriginFromURL` cloud-metadata rejection, and `ErrUnsupported` for OS-level screenshot/video capture); added `internal/verifier/driver/server.go` managing background `TargetConfig.Start` process groups across re-prepare and `Session.Close` with no-redirect loopback HTTP readiness probing (`waitHTTPReady`, early-exit detection, and scrubbed `start-*.log`/`ready-http.log`) plus `$AGY_TARGET_PORT`/`$AGY_VIEWPORT` argv/env expansion; added `internal/verifier/driver/provider_playwright.go` and embedded `playwright_replay.mjs` (pure-data `.pw.json` execution via semantic locators, `context.route("**/*", ...)` SSRF origin confinement, exit-code `2` `ErrReplayInfra` classification, `secretscan` + URL query/userinfo-scrubbed `logs/browser-diagnostics.json`, session-scoped `ValidateFlow` origin enforcement, and `@playwright/mcp` `PromptHints`); added `agy.VerifyOptions` / `agy.VerifySettingsWithOptions` scoping exact `execute_url(<host[:port]>)` allow rules from `uiverify.EffectiveAllowedOrigins` for web Playwright turns while keeping `execute_url(*)` denied for non-web turns and `toolPermission: "request-review"` auto-denying unlisted hosts; updated `media.go`/`turn.go` multi-dot flow suffix matching (`.pw.json`) and reserved harness artifacts; and wired `EffectiveToolsFor` + `AllowedOrigins`/`Viewport` + resolved web URL prompts across `internal/verifier/verifier` and `internal/worker/run`. Touched: [verifier](/modules/verifier.md), [run package](/modules/run.md), [agy](/modules/agy.md).
* **Update**: added multi-provider `uiverify` configuration, declarative Playwright web flow & SSRF origin contracts, `repoconfig.UIVerifyConfig` web fields (`allowed_origins`, `viewport`, `$AGY_TARGET_PORT`), and bumped `google.golang.org/adk/v2` (`v2.8.0 -> v2.9.2`) and `google.golang.org/genai` (`v1.79.1 -> v1.82.0`, superseding `#213` and implementing `model.LLM.Capabilities()` on `models.Ollama`): added `internal/platform/uiverify/provider.go` (`ProviderConfig`, `ProviderSpec`, `LookupProviderSpec`, `DefaultPlaywrightMCPServer`, `DefaultPlaywrightTools`, `GlobalConfig.Providers`, `ProviderConfigFor` with legacy top-level Maestro fallback isolated from Playwright, `EffectiveMCPServerFor`, `EffectiveToolsFor`, `GlobalConfig.Clone`) and `internal/platform/uiverify/playwright.go` (`PlaywrightFlow`/`PlaywrightStep`/`PlaywrightLocator`, strict `ParsePlaywrightFlow`, `ValidatePlaywrightFlowWithOrigins`, `ValidViewport`, and `NormalizeOrigin`/`OriginFromURL`/`EffectiveAllowedOrigins`/`URLAllowed` blocking cloud metadata and link-local hosts); extended `internal/platform/repoconfig/uiverify.go` with `AllowedOrigins`, `Viewport`, `$AGY_TARGET_PORT` URL validation, and Maestro-on-web rejection. Touched: [uiverify](/modules/uiverify.md), [repoconfig](/modules/repoconfig.md).
* **Update**: extracted orthogonal `Platform`, `Provider`, `Recording`, `PromptHints`, `ErrUnsupported`, and `ErrReplayInfra` interfaces in `internal/verifier/driver` (`interfaces.go`, `maestro.go`, `driver.go`, `device.go`, `media.go`, `target.go`, `turn.go`) and a consumer-owned `Session` interface in `internal/verifier/verifier` (`verifier.go`, `repro.go`, `prompts/{system,repro_system}.md`) so future web (Playwright), BFF/API, and cloud verification stacks plug in without modifying `Session` or `Verifier` orchestration: moved iOS (`iosPlatform`, `iosRecording`), Android (`androidPlatform`, `androidRecording`), and Maestro (`maestroProvider`) behind `LookupPlatform`/`LookupProvider` with `SessionConfig.{ProviderImpl,PlatformImpl,URL}` overrides; threaded `TargetConfig.URL` and single-pass `$AGY_TARGET_URL` expansion from `internal/worker/run/{uiverify,repro}.go` through `PrepareTarget` and `secretscan`-scrubbed prompt target formatting; parameterized `CollectArtifactsWithProvider`, `syncEphemeralArtifacts`, `lazyRecorder`, `looksLikeFlowPath`, and `Verifier.{Verify,Reproduce}` by provider flow extensions, default repro flow filename, validation/replay hooks, screenshot attribution, and `PromptHints`; distinguished `ErrReplayInfra` (downgraded to `unverifiable`) and `ErrUnsupported` (clean no-op for headless media and explicit not-replay-confirmed warning for repro) from deterministic Red replay failures; and added custom web/BFF/cloud interface unit tests in `internal/verifier/driver/interfaces_test.go` and `internal/verifier/verifier/abstraction_test.go`. Touched: [verifier](/modules/verifier.md).

## 2026-12-17

* **Update**: hardened live Maestro UI verification and bug reproduction based on end-to-end Android and iOS runs: added `task.KindRepro` to `prepareMirror` and `prepareSocketMirror` in `cmd/agy-orchestrator/mirror.go`; passed non-secret local SDK toolchain paths (`ANDROID_HOME`, `ANDROID_SDK_ROOT`, `JAVA_HOME`, `DEVELOPER_DIR`) through `proc.CleanEnv` and `launchd` `jobEnv()`; added Android AVD reuse and post-launch AVD matching (`adb -s <serial> emu avd name`) with deadline-bounded `sys.boot_completed=1` wait in `internal/verifier/driver/device.go`; fixed Android MP4 `moov` finalization (`adb shell pkill -2 screenrecord` before `adb pull`), serialized >180s Android segment rollover against `StopRecording`, and surfaced partial-video fallback warnings when `ffmpeg` concat fails in `internal/verifier/driver/media.go`; added once-per-session `Session.WarmupDriver`, lazy `StartRecording` on first UI interaction step via `agy.Runner.RunTurnOpts` `OnProgress` (or before `ReplayFlow`), and isolated ephemeral turn work directories (`AllowReadWorkDir`, guaranteed outside symlink-resolved state/work roots) with confined atomic `os.OpenRoot` syncing, `ValidateMaestroYAML` checks, and harness-owned filename protection so blind verifiers and reproducers can visually inspect their own `- takeScreenshot` PNGs via scoped `read_file` without accessing state/work/checkout/secrets; updated `system.md`/`repro_system.md`, eliminated prose `executed_flow` warning noise while still warning on unverified path-like flow values, wired live `verify-<N>.steps.log` / `repro.steps.log` into `validator` and `run` progress, switched `StageTodo` verifier sub-cards to `KindLLM` in `workflow_verifier.go`, and replaced the raw tools textarea in `VerifierSection.tsx` with Hydrator-style Maestro capability switches validating non-empty selection (rebuilt `internal/orchestrator/page/dist/`). Touched: [verifier](/modules/verifier.md), [proc](/modules/proc.md).
* **Update**: added `1h`, `3h`, `6h`, and `12h` scheduled prompt cadences alongside `once`, `daily`, and `weekly`: added `Cadence1h`, `Cadence3h`, `Cadence6h`, `Cadence12h`, and `scheduleIntervals` in `internal/orchestrator/orchestrator/schedule.go`, updating `Schedule.Validate` (rejecting `at` and `day` for interval cadences), `Schedule.When` (`"every hour"`, `"every 3 hours"`, `"every 6 hours"`, `"every 12 hours"`), and `Schedule.slotID` (local wall-clock bucket slots `SCHED-<id>-<YYYYMMDD>-<HH>` aligned to multiples of the interval while preserving wake-aware anti-stacking without auto-disabling); updated `cmd/agy-orchestrator/schedule.go` (`scheduleUsage`, `--cadence`, and `setup.ScheduleSet` stripping unused `day`/`at`), `internal/orchestrator/page/setup_state.go`, and `web/src/views/setup/SchedulesSection.tsx` (adding `Every 1 hour`/`3 hours`/`6 hours`/`12 hours` options, disabling `Day`/`At (HH:MM)` inputs when unused, stripping unused fields on save, and fixing empty-`at` fallback pills), and rebuilt `internal/orchestrator/page/dist/`; added unit and Vitest coverage in `internal/orchestrator/orchestrator/schedule_test.go`, `cmd/agy-orchestrator/schedule_test.go`, and `web/src/test/SetupWorkspace.test.tsx`; and updated `README.md`, `draft` OKF docs without modifying `verified`, and `stable` `what-this-is.md` (`verified.at` updated). Touched: [orchestrate](/workflows/orchestrate.md), [Glossary](/orientation/glossary.md), [How work flows](/orientation/how-work-flows.md), [What this is](/orientation/what-this-is.md), [Machine setup](/tooling/machine-setup.md), [Running it](/tooling/operations.md).

## 2026-12-13

* **Update**: added the Dashboard **Bug Reproduction (base branch)** UI, confined `/repro-media/` streaming endpoint, `reproduce_bugs` Setup toggle, **Retry repro** / **Plan without repro** controls, and docked off-flow **`verifier`** utility pod on `WorkflowDiagram` (`#208`, Slice 4 of `#188` under `#184`): added `Page.ReproDir`, `RunLeft.{Repro,ReproSeconds}`, `internal/orchestrator/page/api_repro.go` (`apiReproView`, `buildAPIRepro` merging `store.ReproState` + `RunLeft.Repro` + `os.OpenRoot`-confined `repro.json` fallback with `secretscan` scrubbing and `uiverify.ValidArtifactRelPath` validation, `GET`/`HEAD /<key>/api/records/{id}/repro-media/{relPath}` sharing `apiConfinedMedia`, and `apiWorkflowVerifier`), `internal/orchestrator/page/workflow_verifier.go` (docked `verifier` pod with `Repro` and `Verify` sub-cards and planar connectors, plus skipping `store.StageRepro` in `lastWorkerRun`), `ReproReplayStatus`/`ReproReplaySummary` on `apiVerificationResult`, `ReproduceBugs` on `RepoUIVerifyState`/`RepoUIVerifyForm`/`setup_verify.go` (with CLI↔Setup parity), `reproducing` live badge and `retry-repro` / `skip-repro` actions in `row.go`/`api_board.go`/`RecordRow.tsx`/`RecordWorkspace.tsx`, **Bug Reproduction (base branch)** card + Red→Green replay callout in `RecordVerificationTab.tsx`, **Reproduce bugs before planning** switch in `RepoUIVerifyTab.tsx`, and obstacle-aware docked `verifier` pod (`Repro` + `Verify`) in `workflowLayout.ts`/`WorkflowDiagram.tsx`; rebuilt `internal/orchestrator/page/dist/` and verified with Vitest, Go unit/parity tests, and headless Chrome E2E tests. Touched: [page](/modules/page.md).
* **Update**: wired the `Triaged → Reproducing → Plan` orchestration loop, `BUG-REPRO` planner context, `not_reproduced` hold/comment/update-triggered auto-retry gate, and `ReproReplay` PR summary (`#207`, Slice 3 of `#188` under `#184`): added `store.Reproducing`, `store.StageRepro`, `store.ReproState` (`store/repro.go`), and `ReproSeconds` across `store` and `usage`; extended `planner.Agy` (`Triage.{NeedsUIRepro,ReproHypothesis}`, `triageReproJSONSchema`, `BUG-REPRO` fenced plan prompt section with hex-SHA/credential filtering, and `0400` repro screenshot staging via symlink-free `os.OpenRoot` confinement); added `orchestrator/repro.go` dispatching `task.KindRepro` from `stepTriaged`, handling `Reproducing` cancellation recovery (`CancelPending` draining on ticket removal, edit, and `SkipRepro`), issuance-matched result collection (`applyRepro`) and telemetry (`StageRepro`/`ReproSeconds`), posting a single defused text-only `publish.ReproNotReproducedNote` on `not_reproduced` (explaining that screenshots/video remain local on the owner's dashboard because binary media cannot be reliably scanned for secrets) with update-triggered auto-retry (owner comment, ticket edit, or attachment update, capped at 2), holding `unverifiable` locally without commenting, allowing immediate `RetryRepro`/`SkipRepro` recovery after cancelled reproduction, propagating `ReproFlow`/`ReproSummary`/`ReproScreenshots` onto coding tasks across direct and approval starts, and exposing `RetryRepro` / `SkipRepro` via `ActionRetryRepro` / `ActionSkipRepro` and `agy-orchestrator retry --id ID [--repro | --skip-repro]`; and added `ReproReplayStatus`/`ReproReplaySummary` to `publish.Body` and `flow.Left.{Repro,ReproSeconds}` / symlink-checked `Dirs.ReproDir`. Touched: [store](/modules/store.md), [planner](/modules/planner.md), [orchestrate](/workflows/orchestrate.md).
* **Update**: added pre-planning Maestro bug reproduction (`Verifier.Reproduce`, `KindRepro`) and post-review Red→Green replay (`#206`, Slice 2 of `#188` under `#184`): added `ReproHypothesis`, `ReproResult`, `ReproStatus*`, `ReplayStatus*`, and `Result.ReproReplayStatus`/`ReproReplaySummary` in `internal/platform/uiverify/repro.go`; added opt-in `UIVerifyConfig.ReproduceBugs` (`false` default) and `ReproEnabled()` in `internal/platform/repoconfig/uiverify.go` plus `--reproduce-bugs` on `repo verify`; added `agy.VerifySettingsWithDirs` (denying `read_file(*)` when empty, or granting scoped `read_file(<dir>)` for `0400` staged ticket attachments while denying state/work/secret reads) and wired `TurnRequest.{ReadOnlyDirs,StateRoot,WorkRoot}` in `internal/verifier/driver`; added `Verifier.Reproduce` (`phase: "repro"`, deterministic plain-Go `ReplayFlow` Red confirmation with max 1 retry before downgrading to `not_reproduced`, atomic `0600` `repro.json`) and pre-turn `ReproFlow` Red→Green replay + fenced `REPRO-REPLAY` in `Verifier.Verify` (`internal/verifier/verifier`); threaded `ReproFlow` through `validator.UIVerifyRequest`, added `task.KindRepro`, `StageRepro`, `ReproHypothesis`/`ReproFlow`/`ReproSummary`/`ReproScreenshots`, and `Result.{Repro,ReproSeconds,ReproUsage}`, extended `queue` remote shipping/archiving for `repro/*`, added `workspace.StageReproScreenshots` (`0400`) and `ArchiveReproDir`, fenced `BUG-REPRO` in `turn.Prompts.Brief`, and wired `KindRepro` execution with clean-tree guards and staged coding repro screenshots in `internal/worker/{run,worker}`. Touched: [uiverify](/modules/uiverify.md), [verifier](/modules/verifier.md), [agy](/modules/agy.md), [task](/modules/task.md).
* **Update**: retired the combined `TriageAndPlan` shortcut so `Triage` and `Plan` are always separate modular stages (`#205`, Slice 1 of `#188` under `#184`): removed `CombinedTriagePlan`, `HydrateScopeTriagePlan`, `parseCombinedTriagePlan*`, `Agy.CanCombine`, `Agy.TriageAndPlan`, `Agy.TriageAndPlanStage`, `triagePlanJSONSchema`, `triagePlanVerifyJSONSchema`, `triagePlanSchemaForConfig`, `agyTriagePlanPrompt`, and the three `prompts/agy_triage_plan*.md` templates in `internal/planner/planner`; removed `MCPScopeTriagePlan` in `internal/hydrator/hydrator`; removed `CombinedTriager`, `StageCombinedTriager`, `canCombine`, `callCombined*`, `recordCombinedRun`, `applyCombinedOutcome`, and `combined` `ModelPool` branches in `internal/orchestrator/orchestrator`; removed combined `Found` planning highlights in `internal/orchestrator/page` (`Row.DisplayState`, `fillTriageStage`, `fillPlanStage`) and `cmd/agy-orchestrator/records.go` (`planDisplayStage`); and updated tests and `draft` OKF docs without modifying `verified`. Touched: [planner](/modules/planner.md), [page](/modules/page.md), [orchestrate](/workflows/orchestrate.md), [How work flows](/orientation/how-work-flows.md), [Running it](/tooling/operations.md).
## 2026-12-12

* **Update**: added the Dashboard **Verification** tab, confined verification-media streaming endpoint, and Setup **UI Verifier** & per-repo **UI Verify** controls (`#189`, Phase 4 of `#184`): added `internal/orchestrator/page/api_verify.go` exposing `Verification` (`apiVerificationView`, credential-scrubbed upfront `Plan` and `Result` from `RunLeft` or `os.OpenRoot`-confined `verification.json` fallback) on `GET /<key>/api/records/{id}`, `verifySeconds` on runs/totals/usage, confined `GET`/`HEAD` `/<key>/api/records/{id}/verify-media/{relPath}` (enforcing `uiverify.ValidArtifactRelPath`, `os.OpenRoot`, regular-file `Lstat`+`os.SameFile`, `.png`/`.jpg`/`.mp4`/`.yaml` magic-byte and size-cap checks, `Content-Security-Policy: default-src 'none'`, `X-Content-Type-Options: nosniff`, `Cache-Control: private, no-store`, and HTTP `Range` streaming via `http.ServeContent`), and `POST /<key>/api/setup/verifier` + `POST /<key>/api/setup/repo/verify` + `agent_model.verify` wired in `cmd/agy-orchestrator/setup_verify.go` with CLI↔Setup parity; added `media-src 'self'` to `spaCSP` (`internal/orchestrator/page/spa.go`); added `RecordVerificationTab.tsx` (automated non-sign-off banner, criteria verdicts, deviations callout, inline `<video controls>`, screenshot gallery with Radix Dialog lightbox, flow links, and `#verification` deep link), `VerifierSection.tsx`, `RepoUIVerifyTab.tsx` (4th tab in the repo Settings drawer), and `agent_model.verify` in `ModelsSection.tsx`; rebuilt `internal/orchestrator/page/dist/` and verified with Vitest, Go unit/security/parity tests, and headless Chrome E2E tests. Touched: [page](/modules/page.md).
* **Update**: integrated blind UI verification into the worker validation loop, telemetry, remote queue artifact transfer, and pull-request summary (`#187`, Phase 3 of `#184`): added consumer-owned `validator.UIVerifier` and `runUIVerifyGate` (`internal/validator/validator/uiverify.go`) running after repository checks and CodeRabbit CLI review settle (or after review skip on low-risk/`KindResolve`/`coderabbit_off`, preserving `unreviewedReason` across UI fix rounds) with post-verify `HEAD`/protected/symlink guards, `KindResolve` review deltas, default `mode: "gate"` with `max_verify_fixes: 1` (Verify #1 → 1 fix round with fenced `UI-VERIFY-FAILURES` feedback and `0400` staged failure screenshots → Verify #2 → hold draft `needs-human`), `passed_with_deviation`/`strict_deviations`, `unverifiable` immediate hold, and `mode: "advisory"`; wired `runnerUIVerifier` in `internal/worker/run/uiverify.go` keeping a single `driver.Session` open across attempts and closing via `defer`, added `workspace.MakeVerifyDir`/`StageVerifyScreenshots`/`ArchiveVerifyDir` and `Worker.Verifier`; extended `task` (`VerifyModel`, `StageVerify`, `Result.UIVerification`/`VerifySeconds`/`VerifyUsage`/`HasUIVerificationHold`), `store` (`StageVerify`, `VerifySeconds`), `usage` (`VerifySeconds`), and `orchestrator` (`ChooseVerify` model dispatch and `runOf` telemetry); extended `queue` (`maxReportFiles = 14`, `verify/*` capped at `4 MiB` each, stored in `out/verify/` and archived in `attempts/<seq>/verify/`); and added the defused, credential-scrubbed `#### Automated agent UI verification` section (explicitly non-sign-off, with criteria table, deviations callout, and local-only media note) to `publish.Body`. Touched: [validator](/modules/validator.md), [run package](/modules/run.md), [worker](/modules/worker.md), [publish package](/modules/publish.md), [queue](/modules/queue.md), [task](/modules/task.md).
* **Update**: added the peer `internal/verifier/` UI verification layer, blind `agy.VerifySettings`, per-device locking, and Maestro `doctor` readiness checks (`#186`, Phase 2 of `#184`): added `agy.VerifySettings` in `internal/platform/agy/settings.go` (strict exact `mcp(<server>/<tool>)` allowlist with `request-review` and all local file/command/URL tools denied, separate from `HydratorSettings` and `SlotSettings`); added deterministic `lock.DeviceLockName` and `lock.AcquireDevice`; created reusable flow-agnostic `internal/verifier/driver` (`OpenSession`, `Session.Close` shutting down simulators/emulators only when `BootedByHarness`, argv-only `PrepareTarget`/`TeardownTarget` with scrubbed logs, harness-owned MP4 `StartRecording`/`StopRecording` and PNG `CaptureScreenshot`, confined `os.OpenRoot` `CollectArtifacts` with magic-byte/cap/YAML validation, blind `RunMCPTurn`, and safe `ReplayFlow`) and blind post-edit `internal/verifier/verifier` (`Verifier.Verify` fencing only ticket metadata, upfront `uiverify.Plan`, and optional fix-round `ReviewDeltas`, downgrading missing/unexplained deviations, dropping unverified evidence paths, scrubbing with `secretscan`, and writing atomic `0600` `verification.json`); enforced `internal/verifier/` peer layer boundaries in `internal/check/archcheck`; and added Maestro/Java 17+/simulator/`adb`/masked `agy mcp list` checks in `cmd/agy-orchestrator/doctor_verifier.go`. Touched: [verifier](/modules/verifier.md), [agy](/modules/agy.md), [lock](/modules/lock.md), [doctor](/modules/doctor.md), [modules index](/modules/index.md), [Architecture tests](/tooling/architecture-tests.md).
* **Update**: added the upfront behavioral UI verification plan contract, global `verifier` MCP driver config, per-repo `ui_verify` settings, planner/approval/task propagation, and CLI commands (`#185`, Phase 1 of `#184`): added pure-stdlib `internal/platform/uiverify` (`Plan`, `Scenario`, `GlobalConfig`, `Limits`, `Result`, `CriterionVerdict`, `ArtifactManifest`, `ValidArtifactRelPath`, `ValidateMaestroYAML` with fail-closed structural YAML scanning, sequential `V1..V<n>` IDs, `MaxFormattedPlanBytes = 8000` aligned with `publish.MaxPlan`, and secret-free validation errors) enforced shell-free in `internal/check/archcheck`; added `repoconfig.UIVerifyConfig` (default `max_verify_fixes: 1`, `15m` timeout, strict argv command lists, `allow_run_script: false`, secret-free validation errors) and `app.RepoOverride.UIVerify`; extended `planner.Agy` (`TargetPlanStage`, `TriageAndPlanStage`) to emit and validate `verification_plan` when `ui_verify` is enabled and fence `PRIOR-VERIFICATION` on replans; persisted `VerificationPlan` and `PriorVerificationPlan` on `store.Record`, rendered defused **Proposed verification plan** blocks via `publish.QuestionsPlanNoteWithVerification`, propagated `Task.VerificationPlan` across new runs, resumes, and PR fix rounds, fenced `VERIFICATION-GOALS` in `turn.Prompts.Brief` via embedded `prompts/verification_goals.md`, added `AgentModel.Verify`/`ChooseVerify` and `model set --verify`, and added `agy-orchestrator verifier status|set` and `repo verify` CLI commands. Touched: [uiverify](/modules/uiverify.md), [repoconfig](/modules/repoconfig.md), [task](/modules/task.md), [planner](/modules/planner.md), [turn](/modules/turn.md), [modules index](/modules/index.md), [Running it](/tooling/operations.md).

## 2026-12-11

* **Correction**: removed remaining Go and SPA code bound exclusively to the retired legacy HTML UI and reconciled stale OKF documentation across the bundle: removed unused `SetupState` form-refusal draft fields (`AccountDraft`, `EditAccountID`, `EditAccountDraft`, `ScheduleDraft` in `internal/orchestrator/page/setup_state.go` and `cmd/agy-orchestrator/setup_state.go`) and unused template helper methods (`HasAccount`, `EditDraftFor`, `HiddenRepos`, `SetUpReposFor`, `StarredReposFor`, `AccountRepos`, `TotalReposFor`, `AccountForm.NonEmpty`); removed legacy 10-column hardcoded SVG path fields (`Path`, `ArrowPath`, `TopCycles`, `BottomCycles`) from `WorkflowCycle`, `WorkflowConnector`, and `WorkflowView` (`workflow.go`, `workflow_cycles.go`, `workflow_hydrator.go`); removed unused `legacyPrefix` from `web/src/router.ts` and rebuilt `internal/orchestrator/page/dist/`; and cleaned up remaining legacy HTML/CSS/`page.ts`/`page.js`/SHA-256 CSP descriptions in `draft` OKF docs without modifying `verified`. Touched: [page](/modules/page.md), [How work flows](/orientation/how-work-flows.md), [CI](/tooling/ci-gates.md).
* **Update**: completed the tabbed Multi-Account Setup workspace, promoted the embedded TypeScript SPA from `/<key>/v2/` to `/<key>/`, retired legacy Go HTML templates/CSS/`page.ts`/`page.js`, and ported security, view-model, and headless Chrome E2E tests: added `web/src/views/SetupWorkspace.tsx` and 8 focused Setup sections (`ReposSection` with `Set up`/`Starred`/`All` views, categorized Account/Owner dropdown including `_needs-account`, ambiguous quick-bind, and 3-tab slide-over Settings drawer; `GitHubAuthSection` with multi-account management, Device Flow polling modal, PAT updates, safe remove modal, and Global PR defaults; `JiraSection`; `ModelsSection`; `HydratorSection` with MCP tool allowlist; `SchedulesSection`; `NotificationsSection`; `SystemSection` with `agy` rules, inline Doctor runner, raw JSON config editor, and Restart/Stop controls) with Vitest coverage; cut `internal/orchestrator/page/spa.go` and `page.go` over to serve the SPA at `/<key>/` and `/<key>/assets/*` (redirecting legacy `/<key>/v2*` to `/<key>/*`, returning `404` on unknown routes, and enforcing zero `unsafe-inline`/zero `dangerouslySetInnerHTML`/zero inline `style={{}}` CSP); deleted `templates/*.html`, `styles/*.css`, `page.ts`/`page.js`, `setup_actions.go`, and obsolete HTML tests; synced Archive URL query parameters, post-login SSE notifications, Stop control, and Setup retry; ported coverage to `browser_test.go`, `page_security_test.go`, `spa_test.go`, `view_models_test.go`, and `cmd/agy-orchestrator/page_test.go`; and updated `ROADMAP.md` and `draft` OKF docs without modifying `verified`. Touched: [page](/modules/page.md), [Security](/standards/security.md).
* **Update**: implemented the Unified Record Workspace and Dynamic Data-Driven Workflow Diagram in the embedded TypeScript SPA: added `web/src/components/workflowLayout.ts` and `WorkflowDiagram.tsx` computing dynamic arbitrary-`N` column centers, rolled-up dotted Go-package outlines (`fail > need > active > done > todo`), docked off-flow `hydrator` (`Native` / `MCP`) call/return connectors, non-overlapping top/bottom SVG feedback arcs routed clear of the Hydrator pod with arrival-offset fanning on shared targets, direct API cycle badge rendering, orthogonal status colors vs. executor micro-tags (`✦ LLM`, `▸ CLI`, `● Human`, `⚙ Go`), and clickable stage-to-tab jumps; added stacked `AddressingList.tsx` with `overflow-wrap: anywhere` and disclosure persistence across SSE updates, smart auto-follow `LogTail.tsx` (no scroll-snap when scrolled up), and `RecordWorkspace.tsx` with 5 instant Radix tabs (`Workflow & Live`, `Overview & Plan`, `Checks & Review`, `Patch Diff`, `Passes`), sticky header with inline model override (`GET /api/setup/models` + `POST /api/actions/model`) and contextual actions, deep-link support (`/record/:id#plan`, `/record/:id/left`), and single-flight SSE refreshes; added Vitest suites for 10- and 12-stage workflow layouts, stacked addressing, smart log auto-follow, and all 5 workspace tabs; rebuilt `internal/orchestrator/page/dist/` and updated `draft` `okf/modules/page.md` without modifying `verified`. Touched: [page](/modules/page.md).
* **Update**: scaffolded the embedded TypeScript SPA (`web/` with React 19, TypeScript strict, Vite 6, Tailwind CSS v4, Radix UI primitives, Lucide icons, and Vitest) built into `internal/orchestrator/page/dist/` (`//go:embed all:dist`, `make ui` and `make ui-test`) and mounted at `/<key>/v2/` via `internal/orchestrator/page/spa.go`: built the responsive `240px` App Shell with the neutral dark/light palette and geometric emblem (heartbeat card, pause/resume toggle, Adopt PR dialog, `Auto`/`Light`/`Dark` theme switcher, SSE status indicator, bottom-right toast stack, global banners), Work board (4-card KPI strip, Needs you, Working, actionability-sorted Open PRs, `@owner`/`OWNER/REPO` identity badges, 2-column Worker queue + Done 7d footer), Archive (window pills, state filter, debounced search, pagination, inline Retry), and Usage (timeframe switcher, 4 KPI cards, tabbed breakdowns with SVG bar meters and sortable tables); enforced strict CSP (`default-src 'none'; script-src 'self'; style-src 'self'`, zero `unsafe-inline`/`unsafe-eval`, zero `dangerouslySetInnerHTML`) in `spa_test.go`; kept legacy `/<key>/` HTML routes unchanged and updated `draft` `okf/modules/page.md` without modifying `verified`. Touched: [page](/modules/page.md).
* **Update**: added the loopback JSON and Server-Sent Events (SSE) API layer under `/<key>/api/*` in `internal/orchestrator/page` (`api.go`, `api_board.go`, `api_record.go`, `api_setup.go`, `api_setup_types.go`, `api_events.go`, `api_test.go`) and wired `Page.Close()` and `Page.NotifyBoard` into `cmd/agy-orchestrator/page.go` shutdown and action completion: added read endpoints (`GET /api/board`, `/api/records/{id}`, `/api/archive`, `/api/usage`, `/api/setup`, `/api/setup/login`, `/api/setup/models`, `/api/setup/file`), write endpoints (`POST /api/actions/{kind}` for all 11 board actions and `POST /api/setup/{action}` for all multi-account, repo, Jira, Teams, model, hydrator/MCP, schedule, config-edit, agy-rules, notification, doctor, and lifecycle actions), and `GET /api/events` bounded coalescing SSE broker with live/idle revision ticks and immediate mutation broadcasts behind `Host`, constant-time `/<key>/`, exact `Origin`, `Sec-Fetch-Site`, `Content-Type: application/json`, `http.MaxBytesReader`, `plain()`/`httpsURL()`, and zero-secret-echo guards (stripping URL userinfo/credential patterns from Jira state and withholding Jira site when `url.Parse` fails); kept all legacy HTML routes unchanged and updated `draft` `okf/modules/page.md` without modifying `verified`. Touched: [page](/modules/page.md).
* **Update**: aligned the `internal/platform/agy` and `internal/platform/queue` sibling file splits without behavior change: replaced `internal/platform/agy/stream_steps.go` with `breadcrumbs.go` (step breadcrumb formatting, target relativization, progress emission, and scrubbing alongside `stream.go`), replaced `internal/platform/queue/remote_client.go` with `server.go` (extracting the Unix-socket HTTP `Server` and handlers from `remote.go`), and updated `draft` OKF docs without modifying `verified`. Touched: [agy](/modules/agy.md), [queue](/modules/queue.md).
* **Update**: replaced the narrow 3-column `#live-addressing` table with a stacked vertical list layout: updated `{{define "addressing"}}` in `internal/orchestrator/page/templates/layout.html` to render `<ul class="addr-list">` / `<li class="addr-item">` with a wrapping `.addr-head` metadata row (`.state` kind pill, optional `.addr-sev`, and optional `.addr-where`) above a full-width `.addr-body` (preserving `details.addr-detail` and `data-disclosure` persistence); replaced the `#live-addressing` table CSS rules in `internal/orchestrator/page/styles/record.css` with theme-tokenized dark/light `.addr-list`, `.addr-item`, `.addr-head`, `.addr-sev`, `.addr-where`, and `.addr-body` rules (`overflow-wrap: anywhere`, `min-width: 0`) eliminating horizontal overflow in both `.split` on `record.html` and `/left`; updated unit, markup, and headless-Chrome browser tests (`markup_test.go`, `page_progress_test.go`, `browser_board_test.go`, `browser_test.go`) and added a `.split` narrow-column browser layout test covering long Go paths, summaries/details, and both palettes; and updated `draft` `okf/modules/page.md` without modifying `verified`. Touched: [page](/modules/page.md).
* **Update**: added multi-account GitHub management, categorized Account/Owner repo filtering, quick-bind collision resolution, and Work/Record identity badges to the local Setup and Work UI (Step 3 of 3): replaced single-account `GitHubState`/`AppForm` in `internal/orchestrator/page` (`setup_state.go`, `setup.go`, `setup_actions.go`, `format.go`) with `GitHubAccountState` (`ModeLabel`, `StatusLabel`, `StatusClass`, `HasRepoCache`, `ReviewBotsMode`), `GitHubDefaultsState`, `AccountForm` (sanitized with zero credential echo and explicit `inherit`/`none`/`custom` `ReviewBotsMode`), `DefaultsForm`, per-account `LoginState`, `AccountFilterNeeds` (`_needs-account`, distinct from valid account IDs), and multi-account `Setup` callbacks while preserving strict `archcheck` isolation; added layer-safe `Page.Identity` / `IdentityMap` (`ResolveRecord` preferring persisted `Task.RepoConfig` or `PRURL` identity) in `page.go`, `row.go`, and `archive.go` wired from `cmd/agy-orchestrator/page.go` to surface subtle `OWNER/REPO` and `@owner` badges across `board.html` and `record.html`; updated `templates/{setup,setup_subpages}.html`, `styles/{setup,board}.css`, and synced `page.ts`/`page.js` (scoping infer row-replacement field capture to `[form^="repo-settings-"]`) for the **GitHub accounts** panel (App device login at `/setup/login?account=<id>`, PAT verification/save under renewal lock, per-account **Refresh repos**, panel-level **Sync all repos**, **Edit**, **Log out**, safe-default **Remove** with opt-in `--force`/`--delete-secrets`, **Add account** with transactional rollback, and `kind=account&name=<id>` edit links), **Global PR defaults** form, categorized `<select id="repo-account-filter" name="account">` dropdown persisted via `?repos=&account=&q=` and hidden `account_filter` fields, inline one-click **Bind account** controls, and Settings drawer **GitHub account** selector; extracted `cmd/agy-orchestrator/setup_accounts.go` and `env.logoutAccount` (`auth.go`), added `ClearCapLabel`/`ClearReviewBots` to `defaultsSettings` (`appcmd.go`), and updated `setup.go`, `setup_state.go`, and `setup_repos.go`; extended unit, markup, CLI↔Setup parity (`cmd/agy-orchestrator/parity_test.go`), and headless Chrome browser tests (`internal/orchestrator/page/browser_setup_test.go`); and updated `ROADMAP.md` and `draft` OKF docs without modifying `verified`. Touched: [page](/modules/page.md), [Running it](/tooling/operations.md), [orchestrate](/workflows/orchestrate.md).
* **Update**: allowed numeric `grep` context-line flags (`-A`, `-B`, `-C`) in `TreeCommandRules()` and regex-escaped `ls` on validated worker-staged `readOnlyDirs` in sandboxed `SlotSettingsForMode`: extended `TreeCommandRules()`'s `grep` rule in `internal/platform/agy/settings.go` with linear-time `grepFlags` (`( -([rnliEFwc]+([ABC] ?[0-9]+)?|[ABC] ?[0-9]+))+`) to permit numeric `-A`/`-B`/`-C` context flags (separated or attached digits, standalone or trailing a valid short-flag cluster) while preserving required flags, `grepPattern`, and repo-relative path confinement; extracted `validateReadOnlyDirs` from `readOnlyDirRules` (leaving `ReadOnlySettingsWithDirs` and `HydratorSettingsWithScope` free of command rules) and emitted deduplicated `regexp.QuoteMeta`-escaped `command(regex:^ls( -[1alFR]+)*( <quoted>(/(<relPathExpr>)?)?)+$)` allow rules via `readOnlyDirLSRule`/`safeReadOnlyLSDir` in `SlotSettingsForMode` when `sandbox` is `true` for each validated, `resolveAlso`-normalized shell-safe `readOnlyDir` (`[A-Za-z0-9_./:@+-]`, no `.git` or `.git.*` segment) while keeping `sandbox=false` free of all command rules; updated sandboxed prompt templates (`internal/worker/turn/prompts/command_scope.md`, `command_scope_none.md`) and `TestWorkerPromptsIncludeReadDisciplineAcrossModes` (`internal/worker/turn/turn_test.go`); expanded positive and adversarial unit tests in `internal/platform/agy/settings_test.go`; and updated `draft` OKF docs without modifying `verified`. Touched: [agy](/modules/agy.md), [turn](/modules/turn.md), [Security](/standards/security.md), [run](/workflows/run.md).
* **Update**: surfaced structured human PR review progress on the Work board, macOS notifications, and Teams thread replies: extended `internal/publisher/resolve` (`Commit.CommittedAt`, `Reaction.CreatedAt`, and GraphQL `fetch.go` queries for `committedDate` and comment/thread-root `reactions`), applied `humanReviewer` eligibility to `approvalTime` (`decide.go`) so configured review bots on `User` accounts cannot satisfy approval evidence, and added `EvaluateHumanReview` (`human_review.go`, with `endorsementDetail` in `threads.go`) to compute structured `HumanReview` status (`draft`, `changes_requested`, `ready_to_merge`, `unbacked_threads`, `new_comment`, `waiting_for_review`), `UnbackedThreads`/`UnbackedThreadIDs`, `Approved`/`ReadyToMerge`/`ApprovedAt`, `ChangesRequestedAt`, `LatestFeedbackAt`/`LatestCommentID`, and `OwnerActivityAt` (filtering strictly to non-owner human `User` accounts excluding bots/`Policy.Reviewers`, collecting follow-up human thread replies after agent replies or endorsements without marking those threads unbacked, clearing feedback on owner replies/reactions/non-`Agy-Sync:` pushes, and degrading cleanly when `PR.Checks` is empty); exposed `Plan.HumanReview` in `internal/publisher/flow/round.go`; added `store.PRReview` (`Record.PRReview`, `ClonePRReview`, `EqualPRReview`, `MergePRReviewThreadIDs`) and `orchestrator.changed` / `cloneRecord` tracking; added `internal/orchestrator/orchestrator/review_progress.go` wired from `stepPublishedOrWaiting`, `applyPublishOutcome`, `buildAdoptedRecord`, and `dropPR` to seed new PRs immediately, seed pre-existing/adopted PRs silently (clearing on `Drop`), reset `NotifiedReady` whenever `ReadyToMerge` becomes false, and emit at most one coalesced alert per pass via `rec.Remark` (driving Teams thread replies) and `notifyReview` (group `<id>.review`); surfaced human-review pills via `Row.DisplayState`/`DisplayStateClass` with dark/light tokens in `internal/orchestrator/page/styles/base.css` and actionability sorting in `Page.status`; added unit coverage across `resolve`, `flow`, `store`, `orchestrator`, and `page`; and updated `draft` OKF docs without modifying `verified`. Touched: [resolve package](/modules/resolve.md), [flow](/modules/flow.md), [store](/modules/store.md), [notify](/modules/notify.md), [page](/modules/page.md), [orchestrate](/workflows/orchestrate.md).
* **Update**: implemented orchestrator-side HTTPS bare mirror fetching, offline token-free worker clones, and origin-scoped PR/task identity (Step 2 of 3): added stdlib-only `HTTPSAuth`, `NewHTTPSAuth`, `IsHTTPSURL`, `HTTPSOrigin`, `CopyName`, `ValidMirrorKey`, `ReachHTTPS`, `Copies.FetchHTTPS`, `Copies.EnsureCommitsHTTPS`, `Copies.CloneOffline`, `CloneOfflineFromDir`, `Copies.CreateBundle`, and `UnpackBundle` in `internal/platform/gitx/https.go` (injecting host-scoped `GIT_CONFIG_COUNT=1` `http.<origin>/.extraheader`, enforcing `GIT_ALLOW_PROTOCOL=https`, `-c http.followRedirects=false`, low-speed timeouts, finite fetch deadlines, error scrubbing, `refs/agy/commits/<sha>` pinning, and minimal reachable shallow boundary SHAs for bundles), plus bare-safe merge-base helpers (`--update-shallow`) and offline `file://` merge/seed methods (`EnsureCommitOffline`, `PrepareMergeOffline`, `PrepareSeedMergeOffline`) in `internal/platform/gitx/merge.go` and `Copies.*Offline`; scoped `http.<origin>/.extraheader` to the remote's origin with `http.followRedirects=false` in `internal/publisher/publish/{git,publish}.go` and populated `Change.Remote` from `ac.Web` in `internal/publisher/flow/publish_change.go`; switched `app.Session` (`InstalledRepos`, `RepoInfo`) to emit credential-free HTTPS `clone_url`s (bumping `RepoCache` to `version: 2` while keeping existing `orchestrator.json` `git@...` entries untouched), added `app.HTTPSCloneURL` and normalized `app.GitHubRepoFor` rejecting conflicting `full_name` vs `clone_url` identities across `app`, `flow`, `orchestrator`, `cmd/agy-orchestrator`, and `cmd/agy-worker`; added validated `BaseSHA`, `SeedBaseSHA`, and `MirrorKey` to `task.Task` and origin/repo-scoped resolve round task IDs (`<repo>-<hash>-pr<N>-r<seq>`) in `internal/platform/task/pr_scope.go` alongside scoped publisher PR checkpoints (`prs/<repo>-<hash>-<N>.json`) in `internal/publisher/flow` and origin-aware PR adoption/matching in `internal/orchestrator/orchestrator/cancel.go`; added `POST /v1/mirror/<claim>` with separated prep (`3m`) and write (`2m`) deadlines, `X-Agy-Shallow` (`ShallowHeader`), and `Remote.FetchMirror` in `internal/platform/queue` (splitting the remote queue client into `remote_client.go` to stay under the 1,000-line ceiling); wired `Agy.CloneConfig`, `HydrateRequest.FullName`, `PrepareMirror`/`BranchExistsFor`, HTTPS `doctor` reachability, offline `copies/` and two-user `MirrorQueue` worker execution (`internal/worker/worker/mirror.go`, pinned `BaseSHA` checks, `FetchSeedFn`), comprehensive unit tests across all touched packages, `ROADMAP.md`, and `draft` OKF docs without modifying `verified`. Touched: [app](/modules/app.md), [flow](/modules/flow.md), [gitx](/modules/gitx.md), [publish package](/modules/publish.md), [queue](/modules/queue.md), [task](/modules/task.md), [worker](/modules/worker.md), [Security](/standards/security.md), [Machine setup](/tooling/machine-setup.md), [Running it](/tooling/operations.md), [orchestrate](/workflows/orchestrate.md), [resolve](/workflows/resolve.md).

## 2026-12-10

* **Update**: detected and discarded stale replayed `structured_output` when headless `agy` aborts a resumed turn on tool denial: added `Envelope.DeniedActions` (`denied_actions`) and `Envelope.HasStructuredOutput()` in `internal/platform/agy/agy.go`; added defensive `parseDeniedActions` (string/object decoding, `secretscan`-scrubbed via `cleanLabel`, deduplicated, bounded to `maxStreamDenials`, with fallback `DeniedDetails`), `isNoOutputLine`, `hasNoOutputStderr`, `hasNonNullRaw`, `isFinishStep`, and `finishTracker` in `internal/platform/agy/denials.go`; tracked `sawFinish` from final finish-step state (so an `ACTIVE` finish step followed by `error`/`canceled`/`cancelled`/`denied` clears `sawFinish` rather than latching permanently, with `Parse` trusting `streamState`'s live state over truncated retained stdout), `noOutputStderr`, and `actionDenied` across `1 MiB` retention caps in `streamState` and `parseStreamLines`, split step breadcrumb/event helpers into `internal/platform/agy/stream_steps.go` to stay under the 1,000-line ceiling, merged `denied_actions` into `Run.Denied`, and cleared stale `Envelope.StructuredOutput` and `Run.Report` in `Parse` whenever a denial or `"no output produced"` signal coincides with empty trimmed `Envelope.Response` and `!sawFinish`; switched `Run.Problem`, `turn.Runner.canRecoverDenial`, `planner.extractStructured`, and `hydrator.mcpRunProblem` to `Envelope.HasStructuredOutput()` so aborted resumed turns trigger denial recovery (or fail untrusted without escalating pending findings or trusting stale thread verdicts); updated test fixtures and added unit coverage across `internal/platform/agy`, `internal/worker/turn`, and `internal/worker/run`; and updated `draft` OKF docs without modifying `verified`. Touched: [agy](/modules/agy.md), [turn](/modules/turn.md).
* **Update**: implemented multi-account GitHub auth and deterministic repo/record/PR binding (Step 1 of 3): split `~/.agy-sdlc/github-app.json` into global `Defaults` (`review_bots`, `max_rounds`, `cap_label`) and added per-account configs under `~/.agy-sdlc/accounts/<id>.json` (`Account`, `Registry`, `LoadRegistry`, `ValidAccountID`, `SuggestAccountID`, `ResolveAccount`, `ResolveForRepo`, `LoginAppFor`, `LoginFileFor` in `internal/platform/app/registry.go`, rejecting symlinks, filename/ID mismatches, duplicates, and `secretscan` hits while failing closed without cross-token fallback); mapped `github-user-<id>.json` to `token-repos-<id>.json` in `repocache.go`, keyed `githubauth.Source` renewal locks per login file in `internal/platform/githubauth/store.go`, enumerated every account login and repo cache in `app.SecretPaths`/`ReadableSecret`, and added `Account`, `FullName`, and `Ambiguous` to `app.RepoOverride` and `Account`/`FullName` to `repoconfig.Config`; pinned `Account` on `store.Record` and `flow` `prRecord` (`prs/<repo>-<N>.json`), threaded pinned accounts through `orchestrator.GitHub`/`githubFlows` and `tickets.GitHubRefResolver.APIFor`, added `agy-orchestrator account list|add|set|remove`, `edit account ID`, narrowed `app set` to global defaults, added `--account` to `init`, `login`, `whoami`, `logout`, `repo set`, `repo sync`, and `agy-worker publish|resolve`, updated `repo sync` (all-account discovery preserving existing bindings and flagging newly colliding repos unbound/`off: true`/`ambiguous: true`), `sources.go` (per-account owner handle + graceful per-account degradation), `hydratorcmd.go` (deterministic per-repo routing without fallback), `doctor.go` (independent per-account checks and unbound/ambiguous repo warnings), and single-account `setup.go` compatibility; added comprehensive unit tests across `repoconfig`, `githubauth`, `app`, `tickets`, `flow`, `orchestrator`, `cmd/agy-orchestrator`, and `cmd/agy-worker`; and updated `ROADMAP.md` and `draft` OKF docs without modifying `verified`. Touched: [app](/modules/app.md), [githubauth](/modules/githubauth.md), [CLI](/modules/cli.md), [Security](/standards/security.md), [Running it](/tooling/operations.md).

## 2026-12-09

* **Update**: added a 1,000-line hard ceiling for non-test Go source files in `internal/check/lintcheck` and decomposed the two exceeding files without behavior changes: added `TestNoSourceFileExceedsMaxLines`, `exceedsMaxSourceLines`, `countLines`, `TestExceedsMaxSourceLines`, and `TestCountLines` in `internal/check/lintcheck/lint_test.go` (exempting `*_test.go` and `ast.IsGenerated` files); split `internal/validator/validator/baseline.go` into `baseline.go` (`Baseline` methods and path/secret/symlink checks), `snapshot.go` (confined `os.Root` disk fingerprinting), and `conflicts.go` (markerless-conflict and conflict-separator converters); split `scripts/okf/main.go` into `main.go` (CLI and bundle runner), `concept.go` (index/reserved/frontmatter/source checks), `links.go` (markdown links, code stripping, and hop BFS), `gitdiff.go` (`--diff-base` and git helpers), `parse.go` (YAML/actor/timestamp and filesystem helpers), and `report.go` (summary rendering); and updated `AGENTS.md` and `draft` OKF docs without modifying `verified`. Touched: [Lint rules](/tooling/lint-rules.md), [Go conventions](/standards/go-conventions.md).
* **Correction**: full OKF bundle sweep against the live codebase (`main` at `3b93ac1`), reconciling stale claims, adding architectural/state-machine/trust-boundary/decision-tree Mermaid diagrams for downstream Knowledge Catalog / NotebookLM ingestion, and aligning `README.md`, `ROADMAP.md`, and skill path references.
  - Corrected Draft-vs-Ready CodeRabbit PR flow (`#139`), risk-tiered 0/1-pass local CLI review (`#138`), two-tier hard-protected vs. review-held paths, parallel worker slot checkouts, `serve --shared-user` `planner.Agy` precedence, `agy-worker run` exit code `3`, and live page refresh intervals (`5s`/`10s`/`30s`) across [root index](/index.md), [What this is](/orientation/what-this-is.md), [How work flows](/orientation/how-work-flows.md), [Target architecture](/orientation/target-architecture.md), [Glossary](/orientation/glossary.md), [orchestrate](/workflows/orchestrate.md), [run](/workflows/run.md), [publish](/workflows/publish.md), [resolve](/workflows/resolve.md), [Machine setup](/tooling/machine-setup.md), and [Running it](/tooling/operations.md).
  - Updated platform and core module concepts—replacing pre-extraction unexported symbols in [run package](/modules/run.md), fixing `SanitizeHAR`/`FormatPrompt`/`Client.Download`/`Copies.Blob`/`repoconfig` fields/`queue` endpoints/`agy` flags & `TreeCommandRules`/`task` `StageHydrating`, expanding [CLI](/modules/cli.md), [hydrator](/modules/hydrator.md), [notify](/modules/notify.md), [page](/modules/page.md), [doctor](/modules/doctor.md), [resolve package](/modules/resolve.md), [flow](/modules/flow.md), [worker](/modules/worker.md), and [usage](/modules/usage.md), and syncing [modules index](/modules/index.md) and [workflows index](/workflows/index.md).
  - Updated [Security](/standards/security.md), [Go conventions](/standards/go-conventions.md), [OKF format](/standards/okf-format.md), [Architecture tests](/tooling/architecture-tests.md), [CI](/tooling/ci-gates.md), [Code review](/tooling/code-review.md), [Lint rules](/tooling/lint-rules.md), [OKF conformance](/tooling/okf-conformance.md), [Releases](/tooling/releases.md), and [Agent skills](/tooling/skills.md) (bumping `verified.at` on modified `stable` concepts).
  - Added Mermaid diagrams for end-to-end trust zones, the 13-state orchestrator record machine, two-step Draft→Ready→Reviewer Handoff promotion, `VerifyRound` precedence, `Orchestrator.Tick`, grill-me approval sequence, `publish` re-verification, `resolve.Decide` priority tree, and the 8-layer `archcheck` dependency DAG + cloud cutover map.
* **Update**: retried recoverable transient CodeRabbit CLI connection errors with bounded backoff (`#161`): added `(Result).TransientError()` in `internal/platform/coderabbit/coderabbit.go` to identify incomplete streams (`Complete == nil && ScanErr == nil`) whose non-`"stderr: "` `Errors` entries are all JSON events with `errorType: "connection"` and `recoverable: true` while keeping `Incomplete()` fail-closed; updated `internal/validator/validator/{validator,review}.go` (`transientReviewBackoff` `15s`/`45s`/`90s`, `Validator.review`, `Validator.runReviewGate`) to retry recoverable transient connection errors up to 3 times independently of `maxReviewWaits` while clamping waits against remaining `max_duration`, reporting `connection error; retrying in <wait> (<k>/3)` in `Progress.RateLimitWait`, preserving all attempts in `res.Raw` and `review-<N>.ndjson`, excluding exhausted transient failures from `reviewsUsed`, and returning `Canceled: true` when context cancels during backoff; added unit and end-to-end tests in `coderabbit_test.go`, `validator_test.go`, and `review_test.go`; and updated `draft` OKF docs without modifying `verified`. Touched: [coderabbit](/modules/coderabbit.md), [validator](/modules/validator.md), [run](/workflows/run.md).
* **Update**: decomposed `internal/orchestrator/page` intra-package without changing exported symbols, HTTP routes, security guards, CSP hashes, or rendered output (`#132`): extracted security-header/record-route/form-guard helpers in `page.go` and moved archive filtering, pagination, and URL projection into `archive.go`; extracted shared setup form parsing, conflict rendering, repo-toggle handling, and single-action POST handlers from `setup.go` into `setup_actions.go`; split `left_format.go` into focused pure view-model files `left_live.go` (live banners, gauges, CLI summaries, active task resolution), `left_history.go` (check/review round histories and severity badges), and `left_diff.go` (diff classification and patch summary); split `workflow.go` into `workflow_stages.go` (stage kind, finalization, and pre-worker/PR stage evaluators) and `workflow_hydrator.go` (off-flow hydrator pod and connectors); added direct unit tests for the extracted pure helpers in `page_test.go`, `setup_test.go`, and `left_test.go`; and updated the file-layout note in `draft` OKF docs without modifying `verified`. Touched: [page](/modules/page.md).
* **Update**: hardened single-pass local CLI review triage, Ready-phase reviewer handoff, marker verification, and stale OKF docs across follow-ups to `#136`, `#137`, `#138`, and `#139`: updated `internal/validator/validator` (`VerifyRound`, `runReviewGate`, `escalateUnansweredFindings`) to fail closed by escalating omitted, unknown-verdict, or empty-note `invalid` pending findings on `!sameTree` post-review fix turns to `BypassNeedsPerson` and to stop `needs_human` if a post-review check-fix round reverts the tree back to the pre-review `reviewedPatch`; updated `internal/worker/workspace/checkpoint_report.go` (`roundReviewReport`) to filter `IsQuestion()`, `BypassedFindings`, and `DeclinedFindings` and enforce blocking-only review checkpoint formatting; normalized worker-reported `Result.ReviewSkippedReason` against trusted `task.Task` in `internal/publisher/flow/publish.go` (`normalizeReviewSkippedReason`) and persisted `t.Risk` into `prRecord.Risk` (`setPRRisk`, `cmp.Or(opts.Risk, rec.Risk)`) so standalone `agy-worker resolve` retains risk-gated Ready Verify; tracked `prRecord.SeenDraft` (`observeDraftTransition`) so manual Draft -> Ready transitions after an older draft establish a fresh `ReadyAt` baseline without altering non-draft PRs; updated `internal/publisher/resolve` (`decideDraft`, `decideReady`, `postedAt`, `hasHeaderMarkerPrefix`, `checks.go`) and `internal/publisher/publish/text.go` (`neutralizeHTMLComment`) to require unedited header-line markers before `AgentMarker` in `postedAt`, neutralize `<!--` in untrusted handoff/check/open-item fields, propagate `Decision.Unlabel` across Ready/Draft resume paths (`flow/round.go`, `flow/round_handoff.go`, `Plan.Unlabeled`), and remove unused `resolve.HeadByAgent`; updated `internal/orchestrator/orchestrator/published.go` to transition `store.Waiting` records back to `store.Published` on `Promoted`/`MarkedReady`/`Asked`/`Unlabeled` and reset spend/fix failures on `Unlabel`; fixed `stoppedAtWorkerReview` stop-reason matching and pruned `doneReviewCaption` (`ReviewFixed && Accepted > 0`) in `internal/orchestrator/page/workflow_worker.go`, short-circuited `codeRabbitChecks` on resolver error in `cmd/agy-orchestrator/doctor.go`, added unit tests across all touched packages, and updated `draft` OKF docs without modifying `verified`. Touched: [resolve](/workflows/resolve.md), [publish](/workflows/publish.md), [page](/modules/page.md), [run package](/modules/run.md), [validator](/modules/validator.md), [Running it](/tooling/operations.md), [Code review](/tooling/code-review.md).

## 2026-12-08

* **Update**: added bounded multiline `Detail` support and expandable `<details>` rows for `#live-addressing` items, fixed mid-word wrapping of short `Where` handles, and documented Go file-size and structure standards (`#148`): extracted live progress types and clippers from `internal/platform/task/task.go` into `internal/platform/task/progress.go`, adding `ProgressItem.Detail` (`detail,omitempty`), `MaxProgressDetailRunes` (`4096`), `MaxProgressDetailTotalRunes` (`64 * 1024`), `ClipProgressDetail`, and continuation ellipsis in `ClipProgressFirstLine`; updated `internal/validator/validator/review.go` (`ScrubFindingText`, `buildFixItems`, `progressItemFromFinding`) and `internal/worker/run/progress.go` (`buildResolveAddressing`) to scan unclipped multiline normalized text and populate bounded `Detail` for multiline/clipped PR comments, multi-ask PR review threads (`author: body`), failing CI check summaries/text, and CodeRabbit findings (`Comment` plus distinct `CodegenInstructions` or clipped `Title`) only when exceeding `Summary`; updated `internal/publisher/flow/progress.go` (`scrubProgressAddressing`, `leftAddressingDetail`) to scrub raw and normalized multiline `Detail` with `secretscan.Found` and enforce per-item and aggregate rune caps; added `internal/orchestrator/page/addressing.go` (`buildAddressingRows`, deterministic hex `addr-` disclosure keys free of untrusted text), wired it through `page.go` and `left_format.go` into `templates/{layout,record,left}.html` to render `<details class="addr-detail" data-disclosure="...">` with scrollable `<pre>{{plain .Detail}}</pre>` only when `Detail` is non-empty while keeping `cmd/agy-orchestrator/show.go` compact, and updated `styles/record.css` for `.addr-detail` and `#live-addressing td.mono` (`min-width: 9rem; overflow-wrap: break-word`); added unit, security, markup, and headless-Chrome browser tests across `task`, `validator`, `run`, `flow`, and `page`; and added the **Structure, file size, and data models** standard to [Go conventions](/standards/go-conventions.md) with a concise pointer in `AGENTS.md`, updating `draft` OKF docs without modifying `verified`. Touched: [Go conventions](/standards/go-conventions.md), [task](/modules/task.md), [validator](/modules/validator.md), [run package](/modules/run.md), [flow](/modules/flow.md), [page](/modules/page.md).
* **Update**: disabled automatic CodeRabbit PR reviews on drafts, capped `/review-branch` to a single local `--deep --fresh` CLI pass, and aligned planner triage workability prompts with the two-tier review-held path policy (`#137`): set `reviews.auto_review.drafts: false` in `.coderabbit.yaml` so CodeRabbit reviews pull requests once marked Ready for Review; updated `/review-branch`, root `AGENTS.md`, [Code review](/tooling/code-review.md), and [Agent skills](/tooling/skills.md) to run one local `--deep --fresh` CLI review pass followed by adversarial triage, targeted fixes, and full gate + `secretscan` re-verification without looping additional local CLI passes or a `>3`-iteration circuit breaker; updated `internal/planner/planner/prompts/{triage.md,agy_triage_plan.md}`, `agy_test.go`, and [planner](/modules/planner.md) so hard-protected CI workflows, local IDE/CLI agent settings (`.github/`, `.claude/`, `.gemini/`, `.cursor/`, `.vscode/`), and security/access controls stay `workable: false` while review-held repository config/instruction/ownership files (repo instruction files such as `AGENTS.md`/`CLAUDE.md`/`GEMINI.md`, `.agents/`, `CODEOWNERS` outside `.github/`, and `.coderabbit.yaml`/`.yml`) are `workable: true` at `high` risk. Touched: [Code review](/tooling/code-review.md), [Agent skills](/tooling/skills.md), [planner](/modules/planner.md).
* **Update**: moved CodeRabbit PR review (`@coderabbitai review`) and risk-gated Verify (`@coderabbitai verify`) from Draft to Ready for Review with a two-step reviewer handoff (`#139`): updated `internal/publisher/resolve/resolve.go` to spend zero CodeRabbit PR comments while Draft (including held drafts, CI-failing drafts, and Gate A draft base syncs), added `Policy.{Risk,ReadyMarkerPrefix,ReadyAt,ReadyHandedOff}`, split promotion into Step 1 `Decision.MarkReady` (settled Draft checks + clean/done Gate A sync, not `Held`/`WasReady`) and Step 2 `Decision.HandOffReview` (Ready PR with `!readyHandedOff`, settled checks from `max(HeadSeen, ReadyAt)`, and CodeRabbit coverage, `Grace` timeout from `max(HeadSeen, ReadyAt, askedAt)`, `CleanMerge`, or `!AskReview`/`coderabbit_off`), gated Ready `@coderabbitai verify` to `medium`/`high` triage risk prior to Step 2 handoff (skipping `low` risk and untriaged adopted PRs, allowing one-time Verify on the first Ready head even after Draft CI-fix/Gate A commits), and kept per-head Ready `@coderabbitai review` active on post-handoff unreviewed fix heads unless `coderabbit_off`; removed obsolete Draft-review `Decision.PriorReviewed`, `task.PullRequest.PriorReviewed`, `prRecord.{PlannedPriorReviewed,PublishedHead}`, `resolveTaskWithPrior`, and `priorMergeReviewCoverage` while retaining `CleanMergeHead` solely for non-draft verified clean pure syncs whose prior head is in `ReviewedHead`, `CountedHeads`, or `CleanMergeHead` (tracking actual Draft vs Ready phase via `PlannedSyncDraft`/`SyncedDraft` separately from Gate A `PlannedDraftSync`, and recording settled Ready review coverage in `ReviewedHead` independently of telemetry deduplication); updated `internal/publisher/flow/{round,publish}.go` with `RoundOptions.Risk`, `Plan.MarkedReady`, `prRecord.{ReadyAt,ReadyHandedOff,ReviewedHead,PlannedSyncDraft,SyncedDraft}` (checkpointing `ReadyAt` before `publish.MarkReady`), `handOffReview`, deferred no-draft `RequestReview` into Step 2, and `flow.Adopt` setting `ReadyHandedOff` for external already-Ready PRs; wired `taskRisk(rec.Risk)` through `GitHub.PlanRound` (`internal/orchestrator/orchestrator/{orchestrator,published}.go`, `cmd/agy-orchestrator/main.go`) recording Step 1 `MarkedReady` quietly in history and firing `notePRReady` + owner notification on Step 2 `Promoted`; added `publish.ReadyMarkerPrefix` and updated PR body/CLI/Setup UI copy (`internal/publisher/publish/text.go`, `internal/platform/repoconfig/repoconfig.go`, `cmd/agy-orchestrator/{repo,setup_repos}.go`, `internal/orchestrator/page/{templates/setup.html,page.ts,page.js,setup_state.go}`); updated and expanded unit tests across `resolve`, `flow`, `publish`, `orchestrator`, and `page`; and updated `ROADMAP.md` and `draft` OKF docs without modifying `verified`. Touched: [resolve](/workflows/resolve.md), [publish](/workflows/publish.md), [resolve package](/modules/resolve.md), [flow](/modules/flow.md), [repoconfig](/modules/repoconfig.md), [publish package](/modules/publish.md), [task](/modules/task.md), [Security](/standards/security.md), [Running it](/tooling/operations.md).
* **Update**: staged read-only (`0400`) rename/copy-aware `base_sha` diffs for local CodeRabbit review triage, enforced a bright-line diff-origin scope rule in `review_feedback.md`, and stopped piggybacking `minor` findings onto blocking review-fix rounds (`#144`): added `ReviewDiff`, `Repo.WriteReviewDiff` (unlinking prior `review-*` files before running `git diff` with `diffArgs`, `-M`, `-C`, `baseSHA`, `treeSHA`, `--`, writing `secretscan`-scrubbed `0400` `review-NNN.diff` chunks and multi-chunk `review-index.txt`), pure rename/copy (`rename to`/`copy to`) parsing in `buildFileDiff`, escaped `rename from`/`copy from` origin indexing in `writeChunkIndex`, and shared `gitx.WriteChunkManifest` in `internal/platform/gitx/merge_diffs.go` (delegating `turn.WriteChunkManifest` to it); unconditionally created and cleaned up the task-scoped `/tmp/agy-diff-*` directory up-front in `Worker.executeTask` (`internal/worker/worker/worker.go`, registering it in `SlotSettingsForMode` `readOnlyDirs`) and `runner.execute` (`internal/worker/run/run.go`), adding `Workspace.StageReviewDiff` (`internal/worker/workspace/workspace.go`) wired onto `Validator.StageReviewDiff`; updated `Validator.VerifyRound` and `runReviewGate` (`internal/validator/validator/{validator,review,feedback}.go`) to capture `treeSHA` via `Repo.PatchWithTree`, stage the review diff against `v.reviewBaseSHA()` (failing soft on non-cancellation errors), emit a single randomly fenced `DIFF-MANIFEST` via `Feedback.ReviewWithDiff` and embedded `prompts/review_diff_manifest.md` (preserved without duplication in `FixResetBrief` alongside a pointer in `internal/worker/turn/prompts/fix_reset.md`), and pass only `activeBlocking` on blocking review-fix rounds (reserving `activeMinors` for minor-only cluster passes when `len(activeBlocking) == 0 && minorThreshold > 0 && len(activeMinors) >= minorThreshold`); tightened `internal/validator/validator/prompts/review_feedback.md` with bright-line diff-origin `fixed`/`invalid`/`needs_person` and `refactor` scope rules; updated and added unit tests across `gitx`, `workspace`, `worker`, `turn`, `validator`, and `run`; and updated `draft` OKF docs without modifying `verified`. Touched: [run](/workflows/run.md), [Security](/standards/security.md), [gitx](/modules/gitx.md), [workspace](/modules/workspace.md), [turn](/modules/turn.md), [validator](/modules/validator.md), [run package](/modules/run.md), [worker](/modules/worker.md), [Code review](/tooling/code-review.md), [repoconfig](/modules/repoconfig.md), [coderabbit](/modules/coderabbit.md), [task](/modules/task.md).
* **Update**: replaced multi-round local CodeRabbit CLI review loops with risk-tiered 0-or-1-pass local CLI reviews on `KindNew` tasks and skipped local CLI reviews on `KindResolve` PR fix rounds (`#138`): threaded normalized triage `Risk` (`""`, `"low"`, `"medium"`, `"high"`, validated in `Task.Validate`, mapping untriaged/`"unknown"` to `""`) from `store.Record.Risk` in `internal/orchestrator/orchestrator/published.go` onto queued `task.Task` payloads; added `ReviewSkippedLowRisk` (`"low_risk"`), `ReviewSkippedResolve` (`"resolve"`), `Result.ReviewSkippedReason`, `Result.FixedFindings`, and `Result.DeclinedFindings` in `internal/platform/task` and `Finding.FingerprintID` in `internal/platform/coderabbit`; updated `internal/validator/validator` (`VerifyRound`, `runReviewGate`, `finishVerified`, `buildReviewStats`) to preserve `CodeRabbitOff` -> `unreviewed`, `NoPR` review-held -> `needs_human`, and `AlwaysHeld` `.coderabbit.yaml`/`.yml` -> `unreviewed`/`needs_human` precedence, skip local CLI review cleanly as `ready_for_pr` on `KindResolve` (`review_skipped_reason: "resolve"`) and low-risk `KindNew` PR tasks (`review_skipped_reason: "low_risk"`), run at most 1 fresh local CLI pass (`Deep: !CodeRabbitDeepOff`, always passing `--fresh`, retaining `RateLimited` waits and `preDigests`/`postDigests` tree-tampering guards) on medium/high-risk, untriaged, and `NoPR` tasks, allow 1 post-review fix turn (with full `CheckFixes()` retries) that finishes `ready_for_pr` directly (`verdict: "fixed after review"`) once checks/guards pass while retaining `BypassNeedsPerson` holds and computing `ReviewStats.Accepted` directly from `fixed` verdicts once post-fix checks pass; removed dead multi-round CLI review machinery (`Budget.MaxReviews` / `DefaultMaxReviews` / `MinBudgetReviews` / `MaxBudgetReviews` / `Budget.Reviews()`, `task.DefaultMaxReviews`, `Progress.MaxReviews`, `BypassedFinding.Occurrences`, `ReviewOpts.Fresh`, `--max-reviews`, Setup UI `MaxReviews` input and `reviews: X / Y` progress displays, review-budget exhaustion pauses, incremental follow-up CLI mode, cross-round `reviewed_files`/`open_findings`/`SeedMergeReviewedFiles`/`isUntouchedDrift`/`Review.Filtered` drift filtering, and the `>3`-occurrence `BypassRepeated` circuit breaker), renamed `workspace.MaxReviewedFiles` to `MaxCheckpointEntries`, updated `Budget.MaxRounds()` to `(CheckFixes() + 1) * 2`, clamped orchestrator/page CLI review telemetry to `1`, and preserved `spend.max_reviews` / `--spend-reviews`, `PullRequest.PriorReviewed` clean-merge tracking, and `Continue` for check/token/duration/failure stops; updated `publish.Body`, `flow.Publish`, `flow.Left`, `page` workflow diagrams (`workflow_worker.go`, `workflow_cycles.go`: `StageSkipped` for `low risk` / `PR fix round`, `StageDone` `"findings"` / `"fixed"` / `"clean"` / `"bypassed findings"` with `review-fix` cap `1` `CycleActive`/`CycleUsed` and no review-cap `CycleWarn`), `cmd/agy-orchestrator/{repo,setup,setup_repos,show}.go`, `examples/tasks/agy-sdlc-protected-path.json`, unit/browser tests, `ROADMAP.md`, and `draft` OKF docs without modifying `verified`. Touched: [run](/workflows/run.md), [publish](/workflows/publish.md), [orchestrate](/workflows/orchestrate.md), [task](/modules/task.md), [repoconfig](/modules/repoconfig.md), [run package](/modules/run.md), [validator](/modules/validator.md), [coderabbit](/modules/coderabbit.md), [page](/modules/page.md), [workspace](/modules/workspace.md), [publish package](/modules/publish.md), [Code review](/tooling/code-review.md), [Running it](/tooling/operations.md), [Machine setup](/tooling/machine-setup.md), [Glossary](/orientation/glossary.md).
* **Update**: hardened `internal/platform/agy` hydrator state-root denial and bounded stdout/stderr stream buffering (`#143`): replaced bidirectional `overlapsAny(st, checkouts)` in `buildHydratorDeny` (`internal/platform/agy/settings.go`) with a directional descendant check (`!slices.ContainsFunc(checkouts, func(co string) bool { return hasPathPrefix(co, st) })`) so `stateRoot` is denied wholesale whenever no checkout sits inside it (including when `Checkout` contains `StateRoot`); added `maxStreamLineBytes` (`16 MiB`), `maxRetainedStderr` (`1 MiB`), `maxStreamDenials` (`64`), and shared bounded `lineBuffer` framing in `internal/platform/agy/stream.go` to discard oversized stdout/stderr lines until `\n` without retaining bytes in RAM or flushing partial discarded lines at EOF (while still reporting completed `\n`-terminated stdout lines so `writeStdout` resets sliding inactivity on completed discarded lines and never on unterminated fragments), cap retained terminal `result` payloads to `16 MiB` (accounting for inter-result separators without dropping an exact-limit unterminated EOF result), cap retained `Run.Stderr` to `1 MiB`, and extract deduplicated, `240`-rune, `secretscan`-scrubbed permission denials incrementally across chunk-split stderr lines via shared `parseDenialLine` (`internal/platform/agy/denials.go`) while preserving `streamState`'s processed `Run.Denied` in `Parse` even when empty (`Run.stderrProcessed`); added unit tests in `settings_test.go`, `stream_test.go`, and `denials_test.go`; and updated `draft` OKF docs without modifying `verified`. Touched: [agy](/modules/agy.md).
* **Update**: removed local CodeRabbit CLI Verify execution, fix loop, budget, telemetry, and UI while keeping per-repo `coderabbit_verify` strictly PR-comment-only (`#136`): deleted `internal/platform/coderabbit/{verify.go,verify_test.go}`, `internal/validator/validator/{verify.go,verify_test.go,prompts/verify_feedback.md}`, and local-verify `verify_test.go` suites across `platform`, `worker`, `publisher`, `orchestrator`, and `cmd/agy-orchestrator`; removed `Budget.MaxVerifies` / `DefaultMaxVerifies` / `MinBudgetVerifies` / `MaxBudgetVerifies` / `Budget.Verifies()`, `StageVerify`, `VerifyStatus*`, `VerifySummary`, `Result.Verify*`, `Progress.Verify*`, and `DoneTelemetry.{Verifies,VerifySeconds}` from `internal/platform/{repoconfig,app,task,queue}`; removed `Verifier`, `OnVerifyEvent`, local verify state/counters, `runVerifyGate`/`handlePendingVerifyBugs` hooks, `verifyFixActive`, `Feedback.Verify`, checkpoint verify persistence/sanitization, and `telemetryFromResult` verify metrics from `internal/validator/validator` and `internal/worker/{workspace,run,worker}`; removed `writeVerifySection`, `VerifySummaryText`, `Published.VerifyBugs`, `Left.Verify*`/`verify-*.ndjson` reads, and `Progress.Verify*` from `internal/publisher/{publish,flow}` while preserving `VerifyMarker`, `VerifyMarkerPrefix`, `AskCodeRabbitVerify`, `resolve.Policy.AskVerify`, and `prRecord.VerifyAskedAt`; removed `VerifyRuns`/`VerifySeconds`, `StageVerify`, `MaxVerifies`/`max_verifies`, `doctor`'s `VerifySupported` probe, `--max-verifies`, `writeVerifyDetails`, and `verifies`/`verifying` columns across `internal/orchestrator/{store,usage,orchestrator,page}` (`templates/{left,record,setup,usage}.html`, `page.{ts,js}`) and `cmd/agy-orchestrator/{doctor,repo,setup_repos,show,usage}.go` while keeping `repo coderabbit-verify`, `repo set --coderabbit-verify`, and Setup's **CodeRabbit Verify** switch with PR-comment-only copy; and updated `ROADMAP.md` and `draft` OKF docs without modifying `verified`. Touched: [run](/workflows/run.md), [resolve](/workflows/resolve.md), [coderabbit](/modules/coderabbit.md), [repoconfig](/modules/repoconfig.md), [task](/modules/task.md), [publish package](/modules/publish.md), [resolve package](/modules/resolve.md), [page](/modules/page.md), [Security](/standards/security.md), [Running it](/tooling/operations.md).
* **Update**: filtered false-positive `#N` issue links from ordinal prose and Markdown code spans, and excluded code-span and placeholder URLs from hydration (`#125`): added lightweight linear `StripMarkdownCode` (fenced `` ``` ``/`~~~` blocks including quoted fences, and paragraph-bounded inline backtick spans) and `IsPlaceholderURL` (ellipsis segments `/...`/`/…`, trailing ellipsis, and `<...>`/`{...}` template placeholders) in `internal/platform/ctxbundle/ctxbundle.go`, updating `ExtractURLs` to strip Markdown code and reject placeholder URLs (including adjacent `<placeholder>` template segments while preserving HTML markup and concrete compare/filename URLs); updated `GitHub.extractSameOrgRefs` in `internal/orchestrator/tickets/github.go` to strip Markdown code first and ignore bare `#N` matches preceded on the same line by standalone case-insensitive ordinal nouns (`verify`, `review`, `round`, `pass`, `step`, etc.) while keeping `(#N)`, `double-check #N`, explicit `issue`/`PR`/`ticket`/`fixes`/`see #N`, `owner/repo#N`, and full GitHub URLs; filtered `ctxbundle.IsPlaceholderURL` candidates in `hydrateGitHubRefs` and `mergeLinks` (`internal/hydrator/hydrator/hydrator.go`); added table-driven unit tests across `ctxbundle_test.go`, `hydrate_test.go`, and `hydrator_test.go`; and updated `draft` OKF docs without modifying `verified`. Touched: [ctxbundle](/modules/ctxbundle.md), [tickets](/modules/tickets.md), [hydrator](/modules/hydrator.md).

## 2026-12-07

* **Update**: addressed PR #126 owner feedback on local CodeRabbit CLI Verify (`#120`): scaled Verify fix rounds with `budget.max_verifies` (`0..3`) by gating on `verifiesUsed < maxVerifies` (removing the hardcoded `verifyFixCount < 1` cap and unused field in `internal/validator/validator`), expanding `run.Execute` `maxTurns` by `(Verifies() - 1) * (CheckFixes() + 1)` when `Verifies() > 1` (`internal/worker/run`), and generalizing `prompts/verify_feedback.md`; combined all active hold reasons (`Unreviewed`, `Bypassed`, `VerifyBugs`, `Protected`) via `handoffWhy` and `handoffDetail` in `internal/orchestrator/orchestrator/published.go`; bounded `VerifyWith` `stderr` capture to `1 MiB` (`limitedBuffer`) and classified unrecognized scenario statuses conservatively as `ScenariosBlocked` + `VerifyBlocker` in `ParseVerify` (`internal/platform/coderabbit/verify.go`); removed raw `VerifySummary.Bugs` from failure diagnostics in `internal/worker/workspace/verify_test.go`; added unit tests across all touched packages; and updated `ROADMAP.md` and `draft` OKF docs without modifying `verified`. Touched: [run](/workflows/run.md), [repoconfig](/modules/repoconfig.md), [coderabbit](/modules/coderabbit.md).
* **Update**: upgraded `coderabbit_verify` to bounded local CodeRabbit CLI Verify before PR (at most 1 fix round / 2 local runs on `KindNew`) plus once-per-PR `@coderabbitai verify` (`#120`): added `VerifyOpts`, `VerifyEvent`, `VerifyBug`, `VerifyBlocker`, `VerifyResult`, `Runner.VerifyWith`, offline `Runner.VerifySupported` (`coderabbit verify --help`), `ParseVerify`, and strict `https://app.coderabbit.ai/...` `ValidateVerifyURL` / `VerifyActivityURL` in `internal/platform/coderabbit`; added `Budget.MaxVerifies` (`*int`, `0..3`, default `2`, `Budget.Verifies()`) in `internal/platform/{repoconfig,app,task}`, `StageVerify`, `VerifySummary`, `Result.{VerifiesUsed,VerifySeconds,VerifySummary,VerifyPatchDigest}`, `Progress` verify telemetry fields, `DoneTelemetry.{Verifies,VerifySeconds}`, and `Checkpoint` verify persistence (skipping redundant Verify runs on identical already-passed patches across `Continue` and clamping `VerifiesUsed` on unresolved bugs) in `internal/platform/{task,queue}` and `internal/worker/workspace`; added `Verifier`, `prompts/verify_feedback.md`, and bounded 1-fix-round local CLI Verify gating in `internal/validator/validator` and `internal/worker/{run,worker}` (running only on `KindNew` after checks/guards/CLI review, soft-degrading blockers/quota/unconfigured/rate-limit/timeout/incomplete runs and post-verify-fix exhausted review budgets, settling zero-edit `invalid`-only triage without Verify #2, re-checking working-tree patch integrity post-Verify, and returning `needs_human` with patch on `no_pr` unresolved bugs); rendered defused, credential-scrubbed `### CodeRabbit Verify` sections in `publish.Body` and held PRs with unresolved Verify bugs as `needs-human` drafts (`Published.VerifyBugs`) across `internal/publisher/{publish,flow}` and `internal/orchestrator/orchestrator`; tightened PR `@coderabbitai verify` to once per pull request (persisting `VerifyAskedAt` across head changes in `flow.headSeen`, matching prior owner + `AgentMarker` `VerifyMarkerPrefix` across heads, and skipping `HeadByAgent` follow-up commits in `internal/publisher/resolve`); wired `coderabbit verify` doctor checks (including when `coderabbit_off: true`), `--max-verifies`, Setup page **CodeRabbit Verify** / **Local verifies per run** (`page.ts`/`page.js` `repoSettingFields`), and `VerifyRuns`/`VerifySeconds`/`StageVerify` across `store`, `telemetry`, `usage`, `flow/{left,progress}`, `show`, and `page`; and updated `ROADMAP.md` and `draft` OKF docs without modifying `verified`. Touched: [coderabbit](/modules/coderabbit.md), [repoconfig](/modules/repoconfig.md), [task](/modules/task.md), [publish package](/modules/publish.md), [resolve package](/modules/resolve.md), [page](/modules/page.md), [run](/workflows/run.md), [resolve](/workflows/resolve.md), [Security](/standards/security.md), [Running it](/tooling/operations.md).
* **Update**: unified Layer 1 native and Layer 2 opt-in MCP context hydration into a single post-route black-box hydrator (`#123`): added `AllInput` and `Hydrator.HydrateAll` in `internal/hydrator/hydrator` folding `Discussion` into native `ExtraTexts` before `HydrateMCPWithOptions` and staging a temporary SHA-256-verified `0400` `/tmp/agy-ctx-*` `ContextDir` inside `HydrateMCPWithOptions` only when Layer 2 MCP runs with non-overflow attachments (cleaned up on return and failing closed on mismatch); replaced `Agy.HydrateMCP` / `HandlesMCPHydration` with unified `Agy.Hydrate` (`HydrateRequest{Scope, Input, Checkout, BaseSHA, CloneURL, RepoFiles}`) and `HandlesHydration` in `internal/planner/planner`, running hydration once before a single post-hydration `stageInputContext` pass in `Agy.exec` with `checkReadOnly` verification while keeping `Agy.RouteStage`, `Agents.RouteStage`, and `fencedMessage(..., "route", ...)` completely hydration-free; replaced `CheckoutMCPHydrator` and split `Orchestrator.Hydrate` + `HydrateMCP` in `internal/orchestrator/orchestrator` with `CheckoutHydrator` and a single post-route `Orchestrator.Hydrate(ctx, rec, scope)` callback, removing pre-route hydration from `stepFoundSync`, `stepFoundAsync`, and `approval.go`, dropping `needsTriagedMCPHydration` / `freshHydrate`, and running post-route fallback hydration (including `Triager == nil`) inside `ModelPool` when async; unified `cmd/agy-orchestrator` wiring (`newUnifiedHydrator`, `checkoutBlobLookup` with `os.OpenRoot` regular-file `O_NONBLOCK` reads ahead of `gitx.Copies.Blob` and GitHub API, race-free `sourcesWithHTTP` config/token snapshots under `edits.Lock()`, and `hydrationEnabled` in `page.go`); updated unit tests across all four packages; and updated `ROADMAP.md` and `draft` OKF docs without modifying `verified`. Touched: [hydrator](/modules/hydrator.md), [planner](/modules/planner.md), [orchestrate](/workflows/orchestrate.md), [Security](/standards/security.md).
* **Update**: reset inner workflow diagram loop counters whenever an outer loop starts (`internal/orchestrator/page/workflow_cycles.go`): updated `countRoundCheckFixes` to reset to `0` on each non-clean, complete `rs.Review` round that loops back into a `review-fix` cycle (matching `Validator.CheckFixes()` and the live **Check fixes** gauge so `check-fix k/MaxCheckFixes` never exceeds its per-cycle cap); updated `inferRunCheckFixes` on pruned/left-less `store.Run` fallbacks to return `0` when `CLIReviews >= 2` (since per-cycle counts aren't recoverable across a review-fix reset) and clamp single-cycle estimates to `MaxCheckFixes`; added `isPendingWorkerPass` so queued `PR fix` (`Fixing`) and `Continue` (`Queued`) passes without `LiveRun` or `Done` reset both `review-fix` and `check-fix` to `0` instead of showing the prior pass's counters; updated unit tests in `workflow_cycles_test.go`; and updated `draft` OKF docs without modifying `verified`. Touched: [page](/modules/page.md).
* **Update**: addressed PR #121 review findings in `internal/hydrator/hydrator` and `internal/platform/githubapp`: withheld persisting `Bundle.MCPFingerprint` when a Layer 2b MCP pass stops at `max_tokens` (`Outcome == "capped"`), added `MCPPassInput.Discussion` and a bounded, redacted `DISCUSSION` untrusted-data fence in `buildMCPHydratePrompt` and `prompts/mcp_hydrate.md`, extended `mcpHydrationFingerprint` to hash routed `targetRepos` and effective `candidateRepos`, prompt-visible formatted `Discussion` (`formatMCPDiscussion`), non-MCP native `Items` (including unfenced bodies of truncated spilled items), and non-overflow `Attachments` metadata/hashes while excluding MCP items and `overflow:` attachments, removed raw HAR, full prompt, and secret-bearing error echoes from redaction test failure messages in `hydrator_test.go`, `mcp_hydrate_test.go`, and `githubapp_test.go`, expanded unit tests in `mcp_hydrate_test.go`, and updated `draft` OKF docs without modifying `verified`. Touched: [hydrator](/modules/hydrator.md), [Security](/standards/security.md).
* **Update**: moved Layer 2b read-only MCP hydration post-route into the shared read-only planning checkout, removed the `links`/`ticket` mode split, added SHA-256 fingerprint gating and live `500k` token caps, added manifest-only follow-up context rendering, and expanded deterministic native GitHub/Jira enrichment (`#119`): added `LimitsConfig.MaxTokens` (`DefaultMaxTokens = 500_000`, `MaxConfigTokens = 10_000_000`), `Bundle.MCPFingerprint`, `Bundle.HasNonOverflowAttachments`, `Item.Truncated`, `PromptOptions{ManifestOnly}`, and `FormatPromptOpts` (omitting `overflow:` from `Attachments:`) while removing `MCPServerConfig.Mode`/`MCPMode*`/`ValidMCPMode`/`ServerMode`/`HasTicketMode`/`BuildMCPConfigWithModes` in `internal/platform/ctxbundle`; added `agy.HydratorReadScope` and `agy.HydratorSettingsWithScope` (allowing `read_file` on the active planning checkout and `/tmp/agy-ctx-*` while denying `write_file(*)`, `command(*)`, URL tools, secret globs `.env*`/`*.pem`/`*.key`, `<work>`, `<own>`, and non-checkout `<state>` siblings and `plan-*/git`) in `internal/platform/agy`; added `gitx.Copies.Blob` read-only fast local lookup in `internal/platform/gitx`, `githubapp.Client.Download` cross-origin `Authorization`/`Cookie`-stripping HTTPS redirect download in `internal/platform/githubapp`, and `tickets.GitHubRefResolver` (O(1) PR + bounded `/pulls/{N}/files`, commit, and `blob/<sha>` permalink resolution), GitHub `FileURLs`/`DownloadFile` non-image attachments, and Jira ADF `MediaRefs` + linked-issue recent comments in `internal/orchestrator/tickets`; updated `internal/hydrator/hydrator` (`HydrateMCPWithOptions` with modular `MCPScope`, cross-source `GitHubRefs`, staging every non-empty item to `.md` outside `Limits.MaxFiles`, `ComputeMCPFingerprint` gating, compact `Prior MCP items` index in `NATIVE-CONTEXT`, live mid-turn `max_tokens` cancellation in `AgyMCPRunner` with soft `Outcome: "capped"`, `annotations.readOnlyHint`/`destructiveHint` and expanded read-only prefixes in `ClassifyReadOnlyHint`, and tightened `prompts/mcp_hydrate.md` for distilled technical facts and `1 search + 1-2 targeted detail fetches` intra-server chaining); wired post-route shared-checkout `Agy.HydrateMCP` (`HydrateRequest`, `HandlesMCPHydration`, `checkReadOnly`, context re-staging, `StageRun.HydrateRun`/`HydrateOutcome`, manifest-only `Route`, and staged-attachment `read_file` guidance) in `internal/planner/planner` and `CheckoutMCPHydrator` in `internal/orchestrator/orchestrator`; enabled manifest-only context rendering on worker `ResolveBrief` and `FixResetBrief` (`Prompts.ManifestOnlyContext`) in `internal/worker/{turn,run}`; updated `cmd/agy-orchestrator` (`hydrator set --max-tokens`, dropped `--mode` from `hydrator mcp set`, cross-source `GitHubRefs` + `localBlobLookup`, `overflow:` exclusion from `StagedFiles`, and `planner.Agy.HydrateMCP` wiring) and Setup/Workflow UI in `internal/orchestrator/page` (`max_tokens` field, removed MCP scope selectors/badges and `MCPTicketMode`); expanded offline unit, parity, markup, and headless-Chrome browser tests; and updated `ROADMAP.md` and `draft` OKF docs. Touched: [Security](/standards/security.md), [hydrator](/modules/hydrator.md), [ctxbundle](/modules/ctxbundle.md), [planner](/modules/planner.md), [agy](/modules/agy.md), [orchestrate](/workflows/orchestrate.md), [Running it](/tooling/operations.md), [page](/modules/page.md), [tickets](/modules/tickets.md), [turn](/modules/turn.md), [run package](/modules/run.md), [gitx](/modules/gitx.md), [githubapp](/modules/githubapp.md).

## 2026-12-04

* **Update**: split per-record pause, pre-PR ticket cancel (with local state cleanup), and post-PR disconnect cleanly across orchestrator, Web UI, and CLI (`#116`): renamed `Orchestrator.Cancel(id)` to `Orchestrator.Pause(id)` (`internal/orchestrator/orchestrator/cancel.go`, updating `collect.go` fix-round handoff copy to `"The owner paused fix round %d."`); implemented pre-PR `Orchestrator.Cancel(ctx, id)` (`PR == 0`, checking `PublishedPR` on `KindNew` and persisting `rec.PR`/`rec.PRURL` while refusing with a pointer to `drop` if an open PR exists, unlabeling `AGY`/`repo:<repo>`, cancelling queued/running work, invoking `Orchestrator.ClearState` immediately when `!cancelPending` or in `published.go`'s `cancelSettledTask` once draining tasks settle while `orchestrator.go`'s `hasPendingCancelledTask` blocks reopen until `CancelPending` clears, and closing with `"cancelled by the owner"`); restricted `Orchestrator.Drop(ctx, id)` to `PR > 0` (also checking `PublishedPR` on `KindNew` and refusing `PR == 0` with a pointer to `cancel`); added `page.ActionPauseRecord` (`"pause-record"`), `i-unlink` SVG sprite (`format.go`, `templates/layout.html`), and 5-tier Web UI button hierarchy (`templates/board.html`, `row.go`, `workflow_worker.go`) with **Pause orchestrator** / **Resume orchestrator** header/banner labels, `.warn` + `pause` **Pause**, `.warn` + `retry` **Start over**, neutral + `unlink` **Drop** (post-PR), and `.danger` + `x` **Cancel** (pre-PR); updated `cmd/agy-orchestrator/{main,start,cancel,page,requests}.go` for `pause [ID]`, offline `ClearState`-wired `cancel ID`, post-PR `drop ID`, and `ActionPauseRecord` request routing; expanded unit and headless Chrome browser tests; and updated `ROADMAP.md` and `draft` OKF docs without modifying `verified`. Touched: [page](/modules/page.md), [CLI](/modules/cli.md), [orchestrate](/workflows/orchestrate.md), [Running it](/tooling/operations.md).

## 2026-12-03

* **Update**: redesigned Setup page repository cards with compact status pills and a full-width 3-tab `Settings` drawer (`#114`): added `JiraState.Active` and `RepoState` pill/copy helpers (`SourcesLabel`, `SourcesClass`, `IntakeSummary`, `CodeRabbitLabel`, `CodeRabbitClass`) in `internal/orchestrator/page/setup_state.go`; updated `internal/orchestrator/page/templates/setup.html` and `styles/setup.css` (leaving Scheduled prompts' `.repo-side` intact) to remove `.repo-side` from `li.repo-item`, add `data-jira-active` on `#repos`, display live `Sources:` (GitHub + Jira aware) and `CodeRabbit:` pills in `.tags`, anchor a right-aligned `<details class="more repo-settings" data-disclosure="repo-settings-<name>">` disclosure (`Settings`), and organize all per-repo controls into accessible WAI-ARIA tabs (`General & Sources`, `CodeRabbit` unifying all 6 CodeRabbit controls with a 3-card switch strip and visually dimmed `.repo-cr-limits` without HTML `disabled`, and a 2×2 `Limits & Spend` grid) above an anchored `Save settings` + `Infer toolchain` footer with zero nested `<form>` tags (`form="repo-settings-<name>"`) and a stacked `html:not(.js)` no-JS fallback; updated `internal/orchestrator/page/{page.ts,page.js}` with click and ArrowLeft/ArrowRight/Home/End tab navigation, `ViewScrollState.tabs` persistence, hidden-tab `invalid` auto-switching, 9-field + active-tab preservation across `repo-infer-form`, and live status pill/hint/dim syncing across all 4 repo switches and global Jira panel toggles; updated unit, markup (including zero-nested-`<form>` verification), security/sync, and headless Chrome browser tests in `internal/orchestrator/page/`; and updated `draft` OKF docs without modifying `verified`. Touched: [page](/modules/page.md).
* **Update**: added per-repo CodeRabbit CLI `--deep` toggle (default on, gated on CodeRabbit review being enabled) (`#103`): added `CodeRabbitDeepOff` (`json:"coderabbit_deep_off,omitempty"`, default `false` so `--deep` stays on for existing configs) to `repoconfig.Config` (`internal/platform/repoconfig/repoconfig.go`) and `app.RepoOverride` (`internal/platform/app/app.go`, wired through `ApplyTo`, `IsSetUp`, and `HasSettings` while staying out of `HasBaseSettings` alongside `CodeRabbitOff` and `CodeRabbitVerify`); updated `Validator.review` (`internal/validator/validator/review.go`) to pass `Deep: !v.Config.CodeRabbitDeepOff && v.reviewsUsed == 0` while keeping `Fresh: v.reviewsUsed == 0` fixed on Round 1 and omitting both on Rounds 2+; added `agy-orchestrator repo coderabbit-deep NAME on|off`, `--coderabbit-deep=BOOL` (default `true`) on `repo set`, and `useCodeRabbitDeep` (`cmd/agy-orchestrator/{repo,main,setup,setup_repos}.go`), rejecting direct deep-review changes while `coderabbit_off` is true, preserving any saved `coderabbit_deep_off` preference when review toggles off/on, and validating `--coderabbit` and `--coderabbit-deep` together against the resulting state in `repo set`; implemented Setup page Option C parity (`internal/orchestrator/page/{setup_state.go,setup.go,templates/setup.html,styles/setup.css,page.ts,page.js}`): keeping `.repo-side` and existing `Its settings` fields unchanged, rendering a conditional warning-styled `CLI standard review (--deep off)` tag in `.tags` only when `!CodeRabbitOff && CodeRabbitDeepOff`, adding a dedicated instant-save **CodeRabbit CLI deep review (`--deep`)** row (`POST /<key>/setup/coderabbit-deep`, `204`/`409` on fetch) below `Save`/`Infer toolchain` inside `details.more` with dynamic helper text and `disabled`/dimmed styling when `CodeRabbitOff` is true, and syncing row dimming, disabled state, helper text, `.tags` pill visibility, `syncReposPanel`, and `repo-infer-form` preservation live in `page.ts`/`page.js`; added unit, CLI/page parity, HTTP, and headless-Chrome browser tests across all touched packages; and updated `draft` OKF docs without modifying `verified`. Touched: [repoconfig](/modules/repoconfig.md), [validator](/modules/validator.md), [coderabbit](/modules/coderabbit.md), [run package](/modules/run.md), [run](/workflows/run.md), [CLI](/modules/cli.md), [page](/modules/page.md), [Code review](/tooling/code-review.md), [Running it](/tooling/operations.md).
* **Update**: tightened coding, planning, and adversarial review scope discipline and updated CodeRabbit finding formatting to prefer `Comment` over `CodegenInstructions` (`#102`): added a parameterized scope-discipline bullet to `internal/worker/turn/prompts/rules.md` and `internal/worker/turn/prompt.go` (`ticketEditScope` in `Brief` vs `resolveEditScope` in `ResolveBrief`, allowing PR feedback and semantic base-sync harmonization outside the original ticket/plan while leaving clean three-way-merged trees untouched) forbidding drive-by reformatting, import reordering, cleanup, or refactoring of untouched surrounding code; added explicit tight ticket-scoping guidance to `internal/planner/planner/prompts/{agy_triage_plan,grill_plan,plan}.md` (without `find`/`grep` shell-command substrings); sharpened `internal/validator/validator/prompts/review_feedback.md` to require adversarial verification of `Comment` against checkout code, repository-agnostic instructions/contracts, and ticket/plan scope before modifying code, treat `Suggested fix` strictly as an optional untrusted hint, and revert incidental formatting or bank out-of-scope findings as `"invalid"` (removing hardcoded `` `okf/` `` wording); updated `FormatNumberedFindings` (`internal/validator/validator/feedback.go`) and locally mirrored `formatCheckpointFindings` (`internal/worker/workspace/checkpoint.go`) to render `Title` + trimmed `Comment` first and distinct `CodegenInstructions` underneath under a `Suggested fix` untrusted-hint label with two-stage `24 KiB` (`maxReport` / `turn.MaxReport`) hint dropping (secondary hints on findings with a `Comment` first, then remaining hints) before `Clip`; expanded unit tests across `turn_test.go`, `planner_test.go`, `agy_test.go`, `validator_test.go`, and `workspace_test.go`; and updated `draft` OKF docs without modifying `verified`. Touched: [planner](/modules/planner.md), [validator](/modules/validator.md), [turn](/modules/turn.md), [run package](/modules/run.md), [workspace](/modules/workspace.md), [run](/workflows/run.md), [Code review](/tooling/code-review.md).
* **Update**: wrapped fenced code block prose at `88` visible columns, formatted multi-line finding/question lists, separated the PR description footer, and emitted ADF `codeBlock` nodes for Jira fenced blocks (`#104`): added `wrapCodeBlock`, `wrapLine`, `listMarker`, `wrapWords`, `visibleWidth` (excluding `\u200b`), and `fencedBlock` (keeping `ProtectedSummary` exact paths unwrapped in `Body`) in `internal/publisher/publish/text.go`, leaving excessively indented lines (`>= width/2`) or lines exceeding `2x` continuation-indent expansion unwrapped and running `defuse` after wrapping before computing `longestRun` on the final wrapped body; updated `nonBlockingList`, `questionList`, and `BypassedSummary` to use `[severity] path:line — title` headers with `2`-space wrapped continuations and `2`-space indented wrapped `Comment`/`Note` blocks underneath in `questionList` and `BypassedSummary`; separated `Body`'s run-telemetry line from its workflow status paragraph; updated `adfDoc` in `internal/orchestrator/tickets/jira.go` to emit ADF `"codeBlock"` nodes (defaulting `"language"` to `"text"` and omitting `"content"` when empty) for closed fences while keeping unclosed fences as plain unmarked paragraphs; expanded unit tests across `text_test.go`, `tickets_test.go`, `flow_test.go`, and `unreviewed_test.go`; and updated `draft` OKF docs without modifying `verified`. Touched: [publish package](/modules/publish.md), [tickets](/modules/tickets.md).

## 2026-12-02

* **Update**: added opt-in per-repo `coderabbit_verify` toggle for PR-side `@coderabbitai verify` on draft heads (`#95`): added `CodeRabbitVerify` (`json:"coderabbit_verify,omitempty"`, default `false`) to `repoconfig.Config` and `app.RepoOverride` (wired through `ApplyTo`, `IsSetUp`, and `HasSettings` while staying out of `HasBaseSettings` alongside `CodeRabbitOff`); added `publish.VerifyMarker` (`<!-- agy-sdlc:verify-asked <head> -->`) and fixed-text `publish.AskCodeRabbitVerify` in `internal/publisher/publish/text.go`; added `AskVerify`/`VerifyMarker`/`VerifyAskedAt` on `resolve.Policy` and `AskVerify` on `resolve.Decision` in `internal/publisher/resolve/resolve.go`, unifying draft-head asking across normal and held drafts (skipping `CleanMerge`, allowing review and verify to fire together or independently without blocking Draft → Ready promotion, and keeping post-ready fix rounds and non-held handoffs quiet); wired `policy.AskVerify = policy.ReviewBot != "" && cfg.CodeRabbitVerify`, `prRecord.VerifyAskedAt` (reset and clock-guarded in `headSeen`), and independent `CheckOutgoing`-validated comment posting and timestamp persistence (`setVerifyAsked`) in `internal/publisher/flow/round.go`; added `agy-orchestrator repo coderabbit-verify NAME on|off` and `repo set NAME --coderabbit-verify=BOOL` in `cmd/agy-orchestrator/{repo,main,setup,setup_repos}.go` with full Setup page parity (`POST /<key>/setup/coderabbit-verify`, `CodeRabbit review` / `CodeRabbit verify` switches, `data-coderabbit-verify`, and smooth `applyCoderabbitVerifyDom` / `repo-infer-form` handling in `internal/orchestrator/page/{setup,setup_state,templates/setup.html,page.ts,page.js}`); added unit, CLI/UI parity, and browser tests across all touched packages; and updated `draft` OKF docs without modifying `verified`. Touched: [Security](/standards/security.md), [repoconfig](/modules/repoconfig.md), [publish package](/modules/publish.md), [resolve package](/modules/resolve.md), [flow](/modules/flow.md), [CLI](/modules/cli.md), [page](/modules/page.md), [resolve](/workflows/resolve.md), [Running it](/tooling/operations.md).
* **Update**: added All-time `By model` and `By stage` breakdowns across `store`, `usage`, `/usage`, and `agy-orchestrator usage`, and scoped all CodeRabbit reviews tables to overall and per-repo rows (`#88`): added `TotalByModel` (`total_by_model,omitempty`) and `TotalByStage` (`total_by_stage,omitempty`) maps on `store.Record` (keeping `store.Total` flat and comparable) with bounded key lengths (`100` runes for model ID, `40` for stage), bounded per-record map cardinality (`64` models / `16` stages, folding unseen overflow keys into `""` / `StageRun`), and `maps.Clone` isolation across `AddRun`, `UpsertRun` (in-place monotonic deltas plus bucket migration and empty-bucket deletion when model ID or stage resolves), matched `AddPRReviewStats`, and `orchestrator`'s `cloneRecord`; added `AllTimeByModel` and `AllTimeByStage` aggregation to `usage.Of` from `Record.TotalByModel` and `Record.TotalByStage` (normalizing `""` to `"not named"` / `StageRun` and skipping zero-activity entries without falling back to `Record.Runs`); rendered All-time `By model` and `By stage` tables in `internal/orchestrator/page/templates/usage.html` and `cmd/agy-orchestrator/usage.go` while removing per-model rows (`Model · ...` / `model: ...`) from the 7- and 30-day CodeRabbit reviews tables; added unit, security/escaping, markup, and CLI parity tests across `store`, `orchestrator`, `usage`, `page`, and `cmd/agy-orchestrator`; and updated `draft` OKF docs without modifying `verified`. Touched: [store](/modules/store.md), [usage](/modules/usage.md), [page](/modules/page.md), [Running it](/tooling/operations.md).

## 2026-12-01

* **Update**: made `The patch` section (`#patch`) on `/record/<ID>/left` collapsible by default (`#85`): added named diff/disclosure constants (`diffGitPrefix`, `diffHunkPrefix`, `diffAddPrefix`, `diffDelPrefix`, `diffKindFile`, `diffKindHunk`, `diffKindAdd`, `diffKindDel`, `disclosureKindPatch`, `patchDisclosurePrefix`), `patchSummary`, `patchDisclosureKey`, shared `classifyDiffLine`, and `summarizePatch` in `internal/orchestrator/page/left_format.go`, and updated `fillLeftData` (`internal/orchestrator/page/left.go`) to populate `PatchDisclosureKey` (`patch-<lower(recordID)>`) and `PatchStats` whenever `RunLeft.Patch` is non-empty; wrapped `#patch` in `internal/orchestrator/page/templates/left.html` inside a collapsed `<details class="pass-group" data-disclosure="...">` persisted by `page.js` with `<summary class="pass-head">` showing `The patch`, file and `+add / -del` counts (omitted when all counts are zero, as on withheld patches), and a `truncated` warn pill when `PatchCut` holds while keeping the `PatchCut`/`PatchAt` note and `<pre class="diff">` inside `.pass-body`; updated `internal/orchestrator/page/styles/left.css` (`#patch` `scroll-margin-top` and `.patch-add`/`.patch-del` colors); added unit, markup, and headless-Chrome browser tests across `left_test.go`, `markup_test.go`, and `browser_workflow_test.go`; and updated `draft` OKF docs without modifying `verified`. Touched: [page](/modules/page.md).
* **Update**: surfaced pass-scoped ascending `1..N` per-round checks, failing check log tails, and CodeRabbit review findings history on `/record/<ID>/left`, archived `Past passes`, and `agy-orchestrator show` (`#84`): extended `flow.RoundSummary` (`Failed`, `Tail`, `TailAt`), `flow.LeftReview` (`Findings`), and `flow.LeftFinding` (`Question` from `coderabbit.Finding.IsQuestion()`) in `internal/publisher/flow/{progress,left}.go`, refactoring `readLeftFromRoot` to parse every round in ascending order through `os.OpenRoot` regular-file `O_NONBLOCK` reads with `16 KiB` tail caps, `8 MiB` / `100`-finding review caps, and `leftText` credential scrubbing while removing duplicate top-level check/finding fields from `flow.Left` and `page.RunLeft` and keeping `Steps`/`StepsAt` scoped to the final round; added ascending `buildCheckHistory`/`buildReviewHistory` view models, severity/`question` badge helpers, and shared `templates/left.html` partials + `styles/left.css` styles in `internal/orchestrator/page` rendering earlier rounds as collapsed `<details class="pass-group" data-disclosure="...">` disclosures keyed per pass/section/round and the latest round always visible below without a dropdown (omitting dropdowns on single-round passes and keeping earlier reviews accessible when the latest review has 0 findings) for both top-level `#checks`/`#review` and each independent `Past passes` entry, and updated `workflow.go`/`workflow_worker.go` to derive anchors and last-round status from `RunLeft.Rounds`; mirrored ascending per-round checks, failed tails, and review findings in `cmd/agy-orchestrator/show.go` (`writeLeftDetails`, `describeMultiPass`, `pageLeft`, `pageRounds`, `pageFindings`); added offline unit, redaction/symlink, pass-scoping, markup, and headless-Chrome browser tests across `flow`, `page`, and `cmd/agy-orchestrator`; and updated `draft` OKF docs without modifying `verified`. Touched: [flow](/modules/flow.md), [page](/modules/page.md), [CLI](/modules/cli.md).
* **Update**: evolved Layer 2b read-only MCP context hydration beyond pasted URLs with per-server hydration scopes (`links` vs `ticket`), bounded Layer 1 `NATIVE-CONTEXT`, trusted repository metadata, fenced cached tool descriptions, and `ref`-keyed MCP items (`#75`): added named mode constants (`MCPModeLinks`, `MCPModeTicket`), `ValidMCPMode`, `MCPServerConfig.Mode`/`EffectiveMode`, `MCPConfig.ServerMode`/`HasTicketMode`, `BuildMCPConfigWithModes`, and `Item.Ref` (rendered and scrubbed in `FormatPrompt`) in `internal/platform/ctxbundle`; extended `hydrator.Ticket`, `hydrator.Hydrator.MCPCatalog`, `MCPToolInfo`, `MCPPassInput`, `MCPItemResult`, `mcpHydrateSchema`, `prompts/mcp_hydrate.md`, `AgyMCPRunner.HydrateLinks`, `HydrateMCP`, `applyMCPItems`, and `preserveMCPItems` in `internal/hydrator/hydrator` so `ticket`-mode servers run with empty `UnresolvedLinks` while preserving zero-cost fast-skipping for `0` tools or `links`-only configs, restricting `agy.HydratorSettings` to active `ticket`-mode tools when links are empty, passing bounded `secretscan`-scrubbed `NATIVE-CONTEXT` (comments, linked items, and bounded text-attachment clues), target/candidate repo names, and scrubbed cached catalog descriptions inside a separate randomized `TOOL-DESCRIPTIONS` untrusted-data fence into prompts, enforcing strict tool attribution and verbatim `UNRESOLVED-LINKS` URL verification while allowing `ref`/title-keyed `kind: "mcp"` items from `ticket`-mode tools, refreshing existing MCP items and clearing stale overflow attachments when updated content arrives for the same identity while deduplicating unchanged results, and preserving both URL-keyed and non-URL MCP items and overflow files across incremental re-hydration; resolved routing candidates ahead of sync MCP hydration and forwarded target/candidate repo names across `Orchestrator.HydrateMCP` and `ModelPool` in `internal/orchestrator/orchestrator`; wired `hydrator.LoadMCPCatalog` into `liveMCPHydrator`, added `--mode SERVER=links|ticket` and scope reporting to `hydrator mcp set|status` / `hydrator status`, and added accessible per-server scope selectors (`HydratorMCPForm`, `templates/hydrator_mcp.html`, `styles/hydrator_mcp.css`) plus `HydrationInfo.MCPTicketMode` workflow derivation (`deriveHydratorMCP`) across `internal/orchestrator/page` and `cmd/agy-orchestrator`; added offline unit, CLI/UI parity, markup, and browser tests; and updated `draft` OKF docs without modifying `verified`. Touched: [ctxbundle](/modules/ctxbundle.md), [hydrator](/modules/hydrator.md), [page](/modules/page.md), [Security](/standards/security.md), [Running it](/tooling/operations.md).
* **Update**: replaced repeated magic strings, on-disk directory/file names, file permissions, duplicated validation bounds, and unexplained inline truncation/buffer/timeout literals with named constants across `internal/` and `cmd/` without changing JSON wire formats, CLI output, or UI behavior (`#78`): exported ticket sources (`SourceGitHub`, `SourceJira`, `SourceGitHubPR`, `SourceSchedule`, `SourceManual`) and `DefaultAgentTimeout` in `internal/platform/task`, run stages (`StageHydrate`, `StageRoute`, `StageTriage`, `StagePlan`, `StageRun`, `StageFix`) in `internal/orchestrator/store`, MCP catalog statuses/sources (`MCPStatus*`, `MCPSource*`) and limit bounds (`MaxConfigFileMB`, `MaxConfigTotalMB`, `MaxConfigFiles`) in `internal/platform/ctxbundle`, page action kinds (`ActionRetry`..`ActionResume`, `ActionScheduleRun`, keeping `Kinds` as the 10 board actions) in `internal/orchestrator/page`, shared private permission modes and layout names (`DirMode`, `FileMode`, `PrivatePermMask`, `HomeDirName`, `LocksDir`, `TableDir`, `LogsDir`, `PlansDir`, `ResultFile`, `TempFilePattern`) in `internal/platform/layout`, budget/spend validation bounds and `DefaultAgentTimeout` in `internal/platform/repoconfig`, and `MinMaxRounds`/`MaxMaxRounds` in `internal/platform/app`; adopted them across all production packages and CLI commands alongside unit-named package-local constants for inline truncation caps, buffer limits, and timeouts; and updated `draft` OKF docs without modifying `verified`. Touched: [layout](/modules/layout.md), [task](/modules/task.md), [store](/modules/store.md), [ctxbundle](/modules/ctxbundle.md), [page](/modules/page.md), [repoconfig](/modules/repoconfig.md), [app](/modules/app.md).
* **Update**: removed legacy unstructured token and review accounting fallbacks across store, usage, orchestrator, page, and CLI (`#77`): removed redundant scalar `store.Run.Tokens`, `store.Run.Reviews`, `store.Total.Reviews`, and `usage.Line.Reviews` fields in favor of structured `task.Usage` (with `store.Run.Tokens()` returning clamped `Input + Output`) and `task.ReviewStats.CLIReviews` while retaining resettable active spend caps on `store.Record.Tokens`/`store.Record.Reviews` (relying on `json.Unmarshal` to ignore removed keys in archived `table/*.json`); tightened `store.Record.UpsertRun` to ignore runs missing `TaskID` or `Issued` (pre-worker stage runs use `AddRun`) and dropped zero-`Issued` time-heuristic matchers in `page.inProgressMatchesLive` and `show.mergeShowWorkerPasses`; removed `liveLegacyTokens`, `legacyTokens`, `legacyCLI`, `formatUsageAndLegacy`, `formatUsageAndLegacyCLI`, `leftUsageAndLegacy`, `passUsageAndLegacy`, and `+ N legacy` / `<N> total` fallback branches across `internal/orchestrator/{orchestrator,page,usage,store}` and `cmd/agy-orchestrator/{show,usage}.go` (including `templates/record.html` and `templates/usage.html`); updated unit tests across all touched packages; and updated `draft` OKF docs without modifying `verified`. Touched: [store](/modules/store.md), [usage](/modules/usage.md), [page](/modules/page.md).
* **Update**: removed five superseded legacy compatibility shims across config decoding, state tracking, checkpoint restoration, and comment matching (`#76`): removed `ctxbundle.Config.UnmarshalJSON` in `internal/platform/ctxbundle/ctxbundle.go` so strict decoders reject removed `hydrator.native` keys; removed `repoconfig.Budget.MaxFixRounds` (`max_fix_rounds`), `DefaultFixRounds`, `FixRounds()`, and the legacy `max_fix_rounds` fallbacks across `internal/platform/{repoconfig,app,task}` and `cmd/agy-orchestrator/{repo,setup_repos}.go` (including Setup UI `legacyZero` coercion), migrating test fixtures and `examples/tasks/` to `max_check_fixes` / `max_reviews`; simplified `store.Record.HasTeamsThread()` in `internal/orchestrator/store/store.go` to rely strictly on `TeamsThreadPosted && !TeamsThreadFailed` without the `TeamsSent > 0` fallback; updated `Validator.RestoreCheckpoint` in `internal/validator/validator/review.go` to skip seeded `BypassedFinding` entries lacking a valid `FingerprintID` instead of recomputing `legacyFP`; removed pre-`#72` `\u200b` zero-width-space stripping from `isAgentTicketLead` (`internal/orchestrator/orchestrator/approval.go`) and `isAgentTicketComment` (`internal/hydrator/hydrator/hydrator.go`); updated unit tests across all touched packages; and updated `draft` OKF docs without modifying `verified`. Touched: [ctxbundle](/modules/ctxbundle.md), [repoconfig](/modules/repoconfig.md), [task](/modules/task.md), [page](/modules/page.md), [store](/modules/store.md), [validator](/modules/validator.md), [orchestrate](/workflows/orchestrate.md), [run](/workflows/run.md).
* **Update**: split monolithic templates, stylesheets, Go source files, and oversized tests in `internal/orchestrator/page` by view and concern with zero behavior, DOM/HTML, CSS cascade, public API, or CSP changes (`#71`): replaced `page.html` with `//go:embed templates/*.html` (`layout.html`, `board.html`, `record.html`, `left.html`, `workflow.html`, `usage.html`, `setup.html`, `hydrator_mcp.html`, `setup_subpages.html`) parsed via `template.ParseFS` (`parseTemplates`); replaced `page.css` with `//go:embed styles/*.css` concatenated deterministically (`base.css`, `board.css`, `record.css`, `left.css`, `workflow.css`, `setup.css`, `hydrator_mcp.css`) via `loadPageCSS` into `pageCSS` so the single inlined `<style>` block and SHA-256 `styleHash` CSP header remain intact (leaving `page.ts`/`page.js` and `scriptHash` unchanged); split `page.go` into `page.go`, `row.go`, and `format.go`, and `setup.go` into `setup.go` and `setup_state.go`; updated `markup_test.go` to scan `templatesFS` and verify `stylesFS` completeness, `loadPageCSS`, and `parseTemplates`; split `workflow_test.go` (`workflow_test.go`, `workflow_cycles_test.go`, `workflow_hydrator_test.go`), `browser_test.go` (`browser_test.go`, `browser_setup_test.go`, `browser_board_test.go`, `browser_workflow_test.go`), `left_test.go` (`left_test.go`, `left_passes_test.go`), and `setup_test.go` (`setup_test.go`, `setup_panels_test.go`); and updated `draft` OKF docs without modifying `verified`. Touched: [page](/modules/page.md).
* **Update**: switched pull request titles and commit messages to clean Conventional Commit subjects, `Refs:` trailers, and reference-scoped closing-keyword defusal (`#72`): tightened `closingKeyword` in `internal/publisher/publish/text.go` so `defuse` inserts a zero-width space only when `close[sd]?`/`fix(e[sd])?`/`resolve[sd]?` is followed by optional colon/whitespace and a GitHub issue reference (`#N`, `owner/repo#N`, `GH-N`, or `github.com/<owner>/<repo>/issues/N`), leaving bare prose (`closed without merging.`) and `fix:`/`fix(scope):` prefixes intact; updated `publish.Title` to drop the leading `<KEY>: ` prefix and append `" (<KEY>)"` only for Jira tickets (`Source == "jira"`) whose valid `keyPattern` key is absent from the first `200` bytes (truncating the title body first when needed); updated `CommitMessage`, `FixMessage` (`chore: address review on #<N>, fix round <R>`), and `SyncMessage` (`chore: sync #<N> with <base>`) to emit a `Refs: <key>` trailer ahead of `Agy-Task:` when `t.Ticket.Key` matches `keyPattern`; passed `rec.Ticket.Source` into `publish.Title` in `Orchestrator.link` (`internal/orchestrator/orchestrator/notes.go`); updated unit tests across `publish`, `flow`, and `orchestrator`; and updated `draft` OKF docs without modifying `verified`. Touched: [publish package](/modules/publish.md), [publish](/workflows/publish.md), [Security](/standards/security.md).

* **Update**: initialized non-disabled MCP servers discovered from enabled `agy plugin list` plugins to `"enabled"` in `MCPDiscoverer.Discover` (`internal/hydrator/hydrator/mcp.go`, `#69`) so cached tool schemas under `~/.gemini/antigravity{-cli,}/mcp/<plugin>_<server>/` load even when `agy mcp list` omits plugin-bundled servers, while preserving `"unknown"` default status for unconfirmed standalone entries, local `disabled: true`/`enabled: false` omissions, explicit `agy mcp list` `"disabled"`/`"disconnected"` overrides, and disabled-plugin skipping; added unit tests in `mcp_test.go` and updated `draft` OKF docs without modifying `verified`. Touched: [hydrator](/modules/hydrator.md).
* **Update**: fanned out local `Makefile` gates and GitHub Actions workflows (`.github/workflows/pr.yml`, `.github/workflows/main.yml`) to speed up CI without weakening branch protection or check coverage: excluded static AST packages (`./internal/check/...`, already covered by `make cover` and `make arch`) from `make race`, switched `cover` and `cover-update` from a shared `cover.out` path to unique `mktemp` coverage profiles cleaned on exit, split `vet` (`vet-darwin`, `vet-linux`) and `build` (`build-darwin-arm64`, `build-darwin-amd64`, `build-linux-amd64`) into parallel targets and updated `make ci` to run fast static, cross-build, and OKF checks in parallel via `-j$(CI_JOBS)` (default `4`) followed by uncontended `cover` and `race`, and split hosted PR/main CI into parallel `go / static`, `go / cover`, and `go / race` jobs feeding a thin `go (make ci)` aggregator job alongside `okf (validate bundle)` (dropping redundant `docs-check` from the Go CI jobs); and updated `AGENTS.md` and `draft` OKF concepts without modifying `verified`. Touched: [CI](/tooling/ci-gates.md), [Go conventions](/standards/go-conventions.md).
* **Update**: surfaced Layer 1 Native (`Go`) and Layer 2b MCP (`LLM`) hydration in an off-flow dotted `hydrator` utility pod beneath `planner` on `/record/<ID>/left` (`#67`): removed the `.wf-mod-hydrator` wrapper from standalone `Intake` (leaving four main-row `WorkflowModule` outlines), docked `WorkflowHydrator` (`on found · edit · replan`, `Native` → `MCP`) with vertical dashed `planner` ↕ `hydrator` SVG `WorkflowConnector` arrows inside the `140px` `.wf-track-bottom` track without overlapping feedback arcs, mapped skipped MCP (`0 tools`, `no links`, disabled, schedules, adopted PRs) to dashed `KindGo` matching `Route`, rendered non-blocking MCP timeouts/soft errors as amber `StageNeed` with a `"warning"` pill, tallied all 12 cards in the executor legend, wired layer-safe `HydrationInfo` (`Page.Hydration` reading `hydrator.Store.Load`, `Hydrate`/`HydrateMCP`, and enabled MCP tool count in `cmd/agy-orchestrator/page.go`), added live `<state>/plans/<id>.progress.json` (`task.StageHydrating`) + `<id>-hydrate.steps.log` emission in `AgyMCPRunner.HydrateLinks` (cleaned in `flow.Dirs.prunePlans` and surfaced as `"hydrating"` in `Row.DisplayState` / `listDisplayState`), updated unit/markup/headless-Chrome browser tests, and updated `draft` OKF docs without modifying `verified`. Touched: [page](/modules/page.md), [hydrator](/modules/hydrator.md), [flow](/modules/flow.md).
* **Update**: added Layer 2b orchestrator-side opt-in read-only MCP context hydration (`#60`): implemented `MCPRunner`, `AgyMCPRunner`, `HydrateMCP`, embedded `prompts/mcp_hydrate.md`, and `preserveMCPItems` in `internal/hydrator/hydrator` (zero-cost fast skip when no MCP tools are enabled or no `Hydrated == false` links exist, `agy.HydratorSettings`, `--sandbox` propagation, strict `--json-schema`, `task.DefaultHydratorModel`, `2m`/`5m` bounds, randomized `TICKET` and `UNRESOLVED-LINKS` fences, explicit `search_web` prohibition, off-scope URL/tool rejection, `secretscan` + `ctxbundle.URLUserinfo` scrubbing, fenced `.md` overflow spilling, soft-failure warnings, and incremental re-hydration preservation); integrated Layer 2b into `internal/orchestrator/orchestrator` (`HydrateMCP` executed asynchronously inside `ModelPool` `runFound`/`runPlan` on `found` and `Approval -> Triaged` Q&A/`/replan` passes with `canSubmit` slot gating, or synchronously when `Pool == nil`, recording `Stage: "hydrate"` `store.Run` telemetry and recycling cached `bundle.json` across `Continue`/`Retry`/worker/PR `resolve` rounds), `internal/orchestrator/page` (`stagePassLabel`), and `cmd/agy-orchestrator` (`liveMCPHydrator` with `AgentModel.ChooseHydrator` and `serve --sandbox` wiring); added offline mocked/pure-Go binary tests across `hydrator`, `orchestrator`, `cmd/agy-orchestrator`, `page`, and `flow` (`Prune`/`ClearReset`); and updated `ROADMAP.md` and `draft` OKF concepts without modifying `verified`. Touched: [hydrator](/modules/hydrator.md), [orchestrate](/workflows/orchestrate.md), [Security](/standards/security.md), [store](/modules/store.md).
* **Update**: added a bounded, credential-filtered, control-escaped, randomly fenced tracked file-tree index (`REPO-FILES`) to headless `agy` planning (`#61`) while keeping `command(*)` denied: added `Repo.TrackedFiles` (`git ls-files -z` in `internal/platform/gitx`), embedded `prompts/repo_files_section.md`, bounded `formatTrackedFiles` (`maxRepoFileTreeEntries = 1500`, `maxRepoFileTreeBytes = 32 KiB`, directory-summary fallback on truncation, and `secretscan` omission) + fair round-robin `collectRouteRepoFiles` in `internal/planner/planner`, updated `agy_triage.md` / `agy_plan.md` / `agy_triage_plan.md` to reference `REPO-FILES` instead of non-existent built-in search/directory tools, and updated `ROADMAP.md` (moving `#62` to Built at `a9d82ac` and `#61` into In review) and `draft` OKF concepts without modifying `verified`. Touched: [gitx](/modules/gitx.md), [planner](/modules/planner.md), [Security](/standards/security.md).

## 2026-11-30

* **Update**: reduced multi-round CodeRabbit CLI review churn and lowered autonomous round defaults from `10` to `5`: added `ReviewOpts.Deep` (`internal/platform/coderabbit`) so `Runner.Review` / Checkout Review #1 runs `--deep --fresh --agent` while in-checkout follow-up passes in `internal/validator/validator` (`review`) omit both flags (`--agent`) to run incrementally from the local checkpoint; added `Finding.IsQuestion()` matching findings whose first non-empty trimmed `Title` or `Comment` line opens with `Question:` (excluding `critical` and unknown severities so safety blocks stay enforceable), skipped `Question:` probes in `classifyReview` / `pendingSettled`, and rendered them cleanly as defused, credential-scrubbed `Verification questions` in `publish.Body` (`internal/publisher/publish`); lowered `repoconfig.DefaultMaxReviews` (`Budget.MaxRounds()` default ceiling `30`) and `app.DefaultMaxRounds` from `10` to `5` along with CLI help/Setup placeholders (`cmd/agy-orchestrator/{repo,appcmd}.go`, `internal/orchestrator/page/page.html`) and updated tests; tightened `.coderabbit.yaml` (layer rules for `internal/hydrator/**`, non-blocking deferred roadmap guidance, pure-Go test binary and secret-redaction log conventions) and `AGENTS.md` / `ROADMAP.md` (moving Layer 2a to Built with merge commit `5ace813`); and updated affected `draft` OKF concepts without modifying `verified`. Touched: [coderabbit](/modules/coderabbit.md), [validator](/modules/validator.md), [run package](/modules/run.md), [repoconfig](/modules/repoconfig.md), [app](/modules/app.md), [task](/modules/task.md), [publish package](/modules/publish.md), [run](/workflows/run.md), [resolve](/workflows/resolve.md), [How work flows](/orientation/how-work-flows.md), [Glossary](/orientation/glossary.md), [Code review](/tooling/code-review.md), [Running it](/tooling/operations.md), [Machine setup](/tooling/machine-setup.md).
* **Correction**: clarified in [agy](/modules/agy.md) that inline `--settings <json>` overrides global `~/.gemini/antigravity-cli/settings.json`'s `permissions.deny` for that invocation alone (rather than inheriting global `mcp(*)` denial into `HydratorSettings`), matching the owner's live-verified `agy` permission evaluation. Touched: [agy](/modules/agy.md).
* **Update**: added Layer 2a opt-in standalone and plugin-bundled MCP tool discovery, strict `agy.HydratorSettings`, `ctxbundle.MCPConfig` allowlists, CLI/Setup UI parity (`/<Key>/setup/hydrator/mcp`), and updated built-in default models: extended `ctxbundle.Config` (`MCPConfig`, `MCPServerConfig`, `ValidMCPServer`/`ValidMCPTool`/`ParseMCPTool`, `BuildMCPConfig`, `MCPCatalog`/`MCPServer`/`MCPTool`) in `internal/platform/ctxbundle`; added `agy.HydratorSettings(allowedMCPTools)` in `internal/platform/agy` emitting exact `mcp(<server>/<tool>)` allows and denying `write_file(*)`, `command(*)`, `read_file(*)`, `read_url(*)`, `execute_url(*)`, and `download_url(*)` without `mcp(*)` in `deny`; added `MCPDiscoverer` (`Discover`/`Sync` using `mcp_config.json`, `agy mcp list`, `agy plugin list`, `<plugin>_<server>` namespacing, bounded schema intersection under `~/.gemini/antigravity{-cli,}/mcp/`, `enabledTools`/`disabledTools`, collision/status gating, `StaleCacheDirs`, conservative `ClassifyReadOnlyHint`, `lock.AcquireWait` serialization, and `0600` `hydrator-mcp.json` persistence) in `internal/hydrator/hydrator`; updated built-in defaults (`DefaultModel` and `DefaultHydratorModel` to `gemini-4-hydrogen-high`, `DefaultPlanModel` to `gemini-4-neon-high`, `AgentModel.Hydrator`, `ChoosePlan`, `ChooseHydrator`, `planner.Agy.chooseModel`, and `model set --hydrator`); wired `hydrator mcp sync|status|set` and the compact Setup **Context hydrator** card + `/<Key>/setup/hydrator/mcp` view (`internal/orchestrator/page/{setup.go,page.html,page.css}` + `cmd/agy-orchestrator/{hydratorcmd.go,main.go,setup.go,setup_repos.go,model.go}`) with unit, markup, browser, and CLI-vs-page parity tests; and updated `draft` OKF concepts and `ROADMAP.md` without modifying `verified`. Touched: [ctxbundle](/modules/ctxbundle.md), [hydrator](/modules/hydrator.md), [agy](/modules/agy.md), [page](/modules/page.md), [task](/modules/task.md), [worker](/modules/worker.md), [planner](/modules/planner.md), [run](/workflows/run.md), [orchestrate](/workflows/orchestrate.md), [Security](/standards/security.md), [Running it](/tooling/operations.md).
* **Update**: promoted `internal/orchestrator/hydrator` to peer top-level module `internal/hydrator/hydrator` and tightened `internal/check/archcheck` layer isolation: moved `StripURLQuery` into `internal/platform/ctxbundle` (with `tickets.StripURLQuery` delegating to it), replaced `hydrator`'s direct `store`, `tickets`, and `publish` imports with module-owned `Ticket`/`Input`/`JiraSource`/`GitHubSource`/`AgentMarker` boundaries adapted in `cmd/agy-orchestrator/hydratorcmd.go`, enforced hub-and-spoke layer boundaries in `internal/check/archcheck/{layers_test.go,imports_test.go}` so `internal/hydrator/` links only stdlib and non-GitHub `internal/platform/` while only the orchestrator links modules (`hydrator`, `planner`, `publisher`), updated `coverage.json` floors and unit tests, and updated `draft` OKF docs without modifying `verified`. Touched: [hydrator](/modules/hydrator.md), [ctxbundle](/modules/ctxbundle.md), [Architecture tests](/tooling/architecture-tests.md), [Go conventions](/standards/go-conventions.md).
* **Update**: fixed GitHub issue comment and private asset image hydration in `internal/platform/githubapp`, `internal/orchestrator/tickets`, and `internal/orchestrator/hydrator`: added `Client.DoAccept` in `githubapp`, omitted zero `since` in `GitHub.Comments` to prevent GitHub API `422` errors, requested `application/vnd.github.full+json` (`body_html`) in `GitHub.HydrateData` to resolve private `github.com/user-attachments/assets/<uuid>` images into signed `private-user-images.githubusercontent.com` URLs (`KnownImageURLs` suppresses raw asset links from `UnresolvedLinks`), stripped `?jwt=` query strings via `tickets.StripURLQuery` before persisting `bundle.json` or logging download errors while caching deduplicated images across rotating JWTs, and updated tests and `draft` OKF concepts without modifying `verified`. Touched: [githubapp](/modules/githubapp.md), [tickets](/modules/tickets.md), [hydrator](/modules/hydrator.md).
* **Update**: simplified native context hydration to always run unconditionally per ticket source (`jira` / `github`) without boolean toggles: removed `ctxbundle.NativeConfig` and all `NativeEnabled`/`Jira*Enabled`/`GitHub*Enabled` toggle helpers in `internal/platform/ctxbundle`, removed the toggle branches from `Hydrator.Hydrate`/`hydrateJira`/`hydrateGitHub` in `internal/orchestrator/hydrator`, removed the 7 switches from Setup UI **Context hydrator** (`internal/orchestrator/page/{page.html,setup.go}`), removed `--native`/`--jira-*`/`--github-*` flags from `hydrator status|set` (`cmd/agy-orchestrator/{hydratorcmd.go,setup.go,main.go}`), and updated tests and `draft` OKF docs without modifying `verified`. Touched: [ctxbundle](/modules/ctxbundle.md), [hydrator](/modules/hydrator.md), [page](/modules/page.md), [Running it](/tooling/operations.md).
* **Update**: added Layer 1 deterministic native ticket context hydration across orchestrator, planner, worker, CLI, and Setup UI: added the stdlib-only `internal/platform/ctxbundle` contract (`Config`, `NativeConfig`, `LimitsConfig`, `Bundle`, `Item`, `Attachment`, `Link`, `SanitizeHAR`, `ClassifyAttachment`, `SafeAttachmentName`, `ExtractURLs`, `InlineBounded`, `FormatPrompt`, banned from `proc`/`exec` in `internal/check/archcheck`), optional bounded `Task.Context` in `internal/platform/task`, `agy.ReadOnlySettingsWithDirs` sharing `readOnlyDirRules`, and `POST /v1/attachment/<claim>/<name>` (`queue.Server.ContextRoot` / `Remote.FetchAttachment`) in `internal/platform/queue`; extended `internal/orchestrator/tickets` with ADF AST traversal and `HydrateData`/`DownloadAttachment` for Jira plus `HydrateData`/`DownloadImage` for GitHub (stripping `Authorization` on cross-host HTTPS redirects and enforcing media magic bytes); created `internal/orchestrator/hydrator` (`Store` under `<own>/context/<lower(record-id)>/`, streaming `secretscan` up to `64 MiB`, `.har` scrubbing, `8 MiB` head/tail clipped fenced staging, overflow `.md` item spilling, and `/tmp/agy-ctx-*` SHA-256 read-only staging); added `pruneContext` in `internal/publisher/flow` for `Prune`/`ClearReset`; wired pre-worker hydration and cache recycling across `Continue`, `Retry`, and PR `resolve` in `internal/orchestrator/orchestrator` and `internal/planner/planner`; added `MakeContextDir` and SHA-256/`0400` read-only staging + per-field scrubbed `CONTEXT` prompt sections in `internal/worker/{workspace,run,turn,worker}`; and added `hydrator status|set`, Setup UI **Context hydrator** controls (`internal/orchestrator/page/{setup.go,page.html}` + `cmd/agy-orchestrator/{main.go,hydratorcmd.go,serve.go,setup.go}` with CLI/page parity tests), new `ctxbundle`/`hydrator` concepts, and `draft` OKF updates without modifying `verified`. Touched: [ctxbundle](/modules/ctxbundle.md), [hydrator](/modules/hydrator.md), [Security](/standards/security.md), [Architecture tests](/tooling/architecture-tests.md), [Running it](/tooling/operations.md), [agy](/modules/agy.md), [queue](/modules/queue.md), [task](/modules/task.md), [tickets](/modules/tickets.md), [flow](/modules/flow.md), [page](/modules/page.md), [planner](/modules/planner.md), [workspace](/modules/workspace.md), [run package](/modules/run.md), [turn](/modules/turn.md), [worker](/modules/worker.md), [orchestrate](/workflows/orchestrate.md).
* **Update**: replaced the orchestrator page's color palette and brand SVG mark in `internal/orchestrator/page/{page.css,page.html}` with a neutral, WCAG-accessible dark/light slate-and-blue palette (`--bg: #0e1116` / `#f6f8fa`, `--brand: #38bdf8` / `#1d4ed8`, `--on-brand: #08121e` / `#ffffff`, `--accent: #0ea5e9` / `#2563eb`) and a geometric `.logo-mark` SVG emblem, standardized documentation and example Jira project keys across CLI help, UI hints, tests, and bundle concepts to generic placeholders (`PROJ` / `Example Project`), and normalized concept provenance metadata to `human:jkjamies` across the bundle. Touched: [page](/modules/page.md), [tickets](/modules/tickets.md), [Machine setup](/tooling/machine-setup.md), [Running it](/tooling/operations.md), [OKF format](/standards/okf-format.md).

## 2026-11-29

* **Update**: refined `gitx.ConflictSeparator.AdaptForBase` and conflict-hunk deduplication in `internal/platform/gitx/merge_conflicts.go`: keyed `AdaptForBase`'s baseline comparison on normalized heading line (`Before`) so neighboring body-text edits after unchanged headings or bare separators update `Parents` without inflating `MaxParentLines` while still increasing `MaxParentLines` for genuinely added or 1-for-1 replaced headings; replaced `slices.Contains` in `analyzeConflictSeparators` and `combineSameWidthSeparator` with `map[SeparatorContext]bool` indexed deduplication matching `NewHashedConflictSeparator`; and added unit tests and `draft` OKF updates without modifying `verified`. Touched: [gitx](/modules/gitx.md).
* **Update**: addressed CodeRabbit review findings for checkpoint separator persistence: changed `task.Result.ConflictSeparators`, `workspace.Checkpoint.ConflictSeparators`, `SeedSeparators`, `gitx.Repo.ConflictMarkersWithSeparators`, and `gitx.CombineConflictSeparators` to store per-path slices (`[]ConflictSeparator`) sorted by normalized `MarkerSize` so dual-conflict baselines with distinct `conflict-marker-size` widths are preserved instead of discarding one width (`MaxConflictSeparatorWidths = 16`, duplicate-width rejection in `SanitizeConflictSeparators`); removed silent `Hunks`/`Parents` truncation from `ToTaskConflictSeparators` and `validator`'s `toTaskConflictSeparators` and added `encodeResultJSON` in `run`'s `finish` to validate checkpoint metadata, fall back to compact JSON when indented output exceeds `workspace.MaxCheckpointResult` (`1 MiB`), and fail explicitly while setting `KeptCheckpoint = true` and preserving the prior checkpoint in `FinalOut` if the encoded result still exceeds the loader's byte or count limits; updated `gitx.ConflictSeparator.AdaptForBase` to compare per-context multiset deltas between old and new base blobs so 1-for-1 upstream heading replacements increase `MaxParentLines` without rejecting clean resolutions that retain both old and replacement headings; and added unit and end-to-end regression tests plus `draft` OKF updates without modifying `verified`. Touched: [gitx](/modules/gitx.md), [task](/modules/task.md), [workspace](/modules/workspace.md), [validator](/modules/validator.md), [run package](/modules/run.md).
* **Update**: addressed review threads for checkpoint separator persistence: persisted hashed `ConflictSeparators` baselines across non-publishable checkpoints (`task.Result.ConflictSeparators`, `task.ConflictSeparator`, `task.SeparatorContext`; `gitx.ConflictSeparator.{MarkerSize,Parents,Hashed}`, `HashedSnapshot`, `NewHashedConflictSeparator`, `AdaptForBase`, `CombineConflictSeparators`, and `Repo.ConflictMarkersWithSeparators`; `workspace.SanitizeConflictSeparators`/`ToTaskConflictSeparators` with `MaxReviewedFiles`/`MaxConflictSeparatorContexts = 512` bounds, direct-apply `ApplySeed`, and 3-way `ApplySeedMerge` adaptation/carryover; `validator.Validator.SeedSeparators` and `UnresolvedSeparatorsForCheckpoint`; and `run` wiring across `finishWithPatch` and seed-restore `finish`) so resumed runs enforce the same leftover conflict-separator check without storing raw source lines or causing Markdown heading false positives; moved `Brief`'s static `APPROVED-DEFAULTS` instructions into embedded `internal/worker/turn/prompts/approved_defaults.md`; and added unit and end-to-end checkpoint resume tests plus `draft` OKF updates without modifying `verified`. Touched: [gitx](/modules/gitx.md), [task](/modules/task.md), [workspace](/modules/workspace.md), [validator](/modules/validator.md), [run package](/modules/run.md), [run](/workflows/run.md), [turn](/modules/turn.md).
* **Update**: fixed nine verified orchestrator and merge-conflict bugs surfaced during the split-file audit: added bounded `Task.Questions` (`MaxQuestions = 10`, `MaxQuestionsBytes = 8,000`) in `internal/platform/task`, copied cleaned approved questions in `Orchestrator.start` (preserving them across `KeepPlan` `Retry` and `Continue` while rejecting `> MaxQuestions` in `ask()`), and rendered a randomly fenced, `secretscan`-scrubbed, `8 KiB`-clipped `APPROVED-DEFAULTS` block in `turn.Prompts.Brief`; enforced the single-clock approval invariant by adding `AskedLocalAt`, `HasAsked()`, and `ApprovalStamp()` on `store.Record` (wired through `approval`, `page.Row.Can`, `page.html`, `cmd/agy-orchestrator/page.go`, `changed`, and all reset paths) so `ask()` never falls back to the local clock for `AskedAt` and `ticketResponse` refuses ticket comments when `AskedAt` is zero; updated `Orchestrator.collect` to retain and return partial `Queue.Results()` and `Table.List()` errors while applying valid loaded results and skipping `Queue.Ack` on unmatched reports when `Table.List()` was incomplete; unified single-repo `Ticket.Repo` and multi-repo `Ticket.Repos` via `effectiveRepos` in `reread`, `applyMultiRepo`, `reopenPrimary`, and `intakeExistingRepos` so `claimedByChild` is enforced uniformly; tracked Teams root-thread creation via `TeamsThreadPosted`, `TeamsThreadFailed`, and `HasTeamsThread()` (preserving legacy `TeamsSent > 0` records) so `postTeams` never sends `PostReply` before `PostThread` succeeds; recorded per-path conflict-separator evidence (`MergePrep.ConflictSeparators`, combining outside-conflict and both parents' conflicted-hunk capacity with conflict-hunk neighbor contexts, comparing separator lines directly without allocating strings sized by `conflict-marker-size`) during `gitx.PrepareMerge` and flagged leftover conflict-introduced separators on known text conflicts in `UnresolvedConflicts` without false positives on valid Markdown resolutions retaining headings from both parents; capped question text before the owner's reply in `appendDiscussion`; cleared `rec.ApprovedLocally` in `approval()` only after `start` succeeds; and limited `post()` drain-deadline error suppression to `context.DeadlineExceeded` / `context.Canceled` under a live parent context, with unit tests across all touched packages and `draft` OKF updates without modifying `verified`. Touched: [orchestrate](/workflows/orchestrate.md), [Security](/standards/security.md), [store](/modules/store.md), [task](/modules/task.md), [turn](/modules/turn.md), [gitx](/modules/gitx.md).
* **Update**: surfaced active CodeRabbit fix findings and pull-request resolve items (threads, top-level owner comments, and failing checks) across `progress.json`, `agy-orchestrator show`, and the live web UI without disturbing `#live-review` stage heuristics: added bounded `ProgressItem` and `Progress.Addressing` (`MaxProgressAddressing = 50`, `MaxProgressItemRunes = 160`, `ClipProgressLine`, `ClipProgressFirstLine`) in `internal/platform/task`; populated `Outcome.FixItems` from active blocking and `minor` findings in `internal/validator/validator` while clearing `Progress.Addressing` when `StageReview` begins and extending `ScrubFindingText` to scan both raw text and an unclipped copy normalized to strip invalid UTF-8, control, and format runes; carried `r.activeAddressing` in `internal/worker/run` across fix-round `agent` and `checks` stages, seeded it on `task.KindResolve` from `t.PR` (`Threads`, `Comments`, failing `Checks`) using `validator.ScrubFindingText` before single-line clipping, and cleared it on non-review-fix retries; projected `Addressing` through `flow.Dirs.Progress` (`scrubProgressAddressing` with `secretscan.Found` before and after `task.ClipProgressLine` normalization prior to truncation), `cmd/agy-orchestrator/show.go` (`pageProgress` and `Addressing in this round:` with `printable` control-char stripping), and `internal/orchestrator/page` (`RunProgress.Addressing`, `#live-addressing` in `page.html`/`page.css` on both `/record/<id>` and `/record/<id>/left` above `Active log`), with unit, security, markup, and headless-Chrome browser tests plus `draft` OKF updates without modifying `verified`. Touched: [task](/modules/task.md), [validator](/modules/validator.md), [run package](/modules/run.md), [flow](/modules/flow.md), [page](/modules/page.md).

## 2026-11-26

* **Update**: split the 11 largest multi-thousand-line Go source and test files across five packages into cohesive intra-package concern files without changing package boundaries, public APIs, struct layouts, JSON wire formats, or behavior: split `internal/platform/gitx/{merge.go,merge_test.go}` into `merge{,_verify,_conflicts,_diffs}.go` and matching `*_test.go`; split `internal/orchestrator/page/{workflow.go,left.go,page_test.go}` into `workflow{,_worker,_cycles}.go` (keeping `BuildWorkflow` in `workflow.go`), `left{,_format}.go`, and `helpers_test.go` + `page{,_security,_progress,_live,_board}_test.go`; split `cmd/agy-orchestrator/{main.go,setup.go,setup_test.go}` into `main.go`, `serve.go`, `records.go`, `auth.go`, `setup{,_jira,_repos}.go`, and `setup{,_jira,_repos}_test.go`; split `internal/worker/run/run_test.go` into `helpers_test.go`, `run_test.go`, `turn_test.go`, `progress_test.go`, `continue{,_merge}_test.go`, `review{,_digests}_test.go`, and `guards_test.go`; and split `internal/orchestrator/orchestrator/{orchestrator.go,orchestrator_test.go}` into `orchestrator.go`, `collect.go`, `telemetry.go`, `planning.go`, `approval.go`, `published.go`, `actions.go`, `notes.go`, `helpers_test.go`, `orchestrator_test.go`, `approval_test.go`, `collect{,_checkpoint}_test.go`, `published{,_close}_test.go`, `telemetry_test.go`, `notes{,_milestones}_test.go`, `actions{,_continue}_test.go`, and `planning{,_combined}_test.go`. Touched: [gitx](/modules/gitx.md), [page](/modules/page.md), [cli](/modules/cli.md), [run package](/modules/run.md), [orchestrate](/workflows/orchestrate.md).
* **Correction**: clarified in [Security](/standards/security.md) and [agy](/modules/agy.md) that all `TreeCommandRules()` `grep` pattern forms (unquoted, single-quoted, and double-quoted) are limited to printable ASCII, forbidding non-ASCII characters in addition to control characters and newlines. Touched: [Security](/standards/security.md), [agy](/modules/agy.md).
* **Update**: widened sandboxed `grep` patterns in `agy.TreeCommandRules()` and surfaced scrubbed offending command/tool details on soft-denial recovery: extended `TreeCommandRules()`'s `grep` rule in `internal/platform/agy/agy.go` (still omitted by `SlotSettingsForMode(false, ...)`) to allow `-E`, `--`, printable-ASCII single-quoted `'...'` patterns (excluding `'`), and safe double-quoted `"..."` patterns (excluding `"`, `$`, `` ` ``, `\`, and `!`) while blocking leading `-` inside quoted patterns unless `--` precedes the pattern and preserving all path-confinement and shell-safety invariants; added bounded, `secretscan`-scrubbed `Run.DeniedDetails` extraction (up to 4 deduplicated single-line 240-rune entries, scanned before truncation, surviving `maxRetainedStdout` in `streamState` with `Parse` fallback) while keeping `Run.Denied` and `round.DeniedTools` as clean permission names; updated `prompts/command_scope.md` and `prompts/command_scope_none.md` to document safe quoted `grep`, `-E`, and `--` syntax (leaving unsandboxed templates unchanged); passed `res.DeniedDetails` from `Runner.RunRound` into `Prompts.DenialRecovery` (`prompts/denial_recovery.md`) strictly inside the randomized `DENIALS` fence with defensive `scrubText` and single-line sanitization (omitted when empty); and added security/unit tests in `agy_test.go` and `turn_test.go` plus `draft` OKF updates without modifying `verified`. Touched: [Security](/standards/security.md), [agy](/modules/agy.md), [turn](/modules/turn.md), [run package](/modules/run.md), [run](/workflows/run.md).
* **Update**: addressed review findings for symbol-anchored planner target hints: preserved replan target hints via transient `store.Record.PriorTargets` (`prior_targets,omitempty`) and `planner.Input.PriorTargets` rendered inside a separately fenced, credential-filtered `PRIOR-TARGETS` section (`prompts/prior_targets_section.md`, referenced in `prompts/agy_plan.md` and `prompts/agy_triage_plan.md`) while keeping `PriorTargets` ineligible for worker dispatch and cleared alongside `PriorPlan`/`PriorTicket`; changed `resolvePlanTargets` in `internal/planner/planner/agy.go` to drop optional target hints instead of discarding the plan when `repo.TargetBlobs` fails; tightened `task.CleanTargetPath` to reject normalized paths with leading or trailing ASCII spaces after dot-segment removal; verified `start()` `PlanTargets` non-aliasing in-memory before JSON reload in `orchestrator_test.go`; bounded test Git fixture subprocesses with timeout contexts and `proc.Group`/`proc.KillGroup` in `agy_test.go` and `workspace_test.go`; and limited the `PlanBaseSHA`/target provenance claim in [planner](/modules/planner.md) to `TargetPlanStage` and workable `TriageAndPlanStage` results. Touched: [planner](/modules/planner.md), [store](/modules/store.md), [orchestrate](/workflows/orchestrate.md).

## 2026-11-25

* **Update**: passed symbol-anchored planner target hints and `PlanBaseSHA` per-file blob-SHA drift warnings to the worker: added bounded `PlanTarget`, `PlanTargetDrift`, `ResolvedPlanTarget`, `CleanTargetPath`/`ValidTargetPath`, `ClonePlanTargets`/`EqualPlanTargets`, and optional `PlanBaseSHA`/`PlanTargets` fields and validation on `task.Task` (`MaxPlanTargets = 25`); added batched literal-pathspec `gitx.Repo.TargetBlobs` resolving 40-hex regular-file blob SHAs while distinguishing directories, symlinks, and submodules (`TargetNonBlob`) from absent paths (`TargetAbsent`) with `-t` to emit tree entries alongside descendant pathspecs; extended `planner.Agy` (`planJSONSchema`, `triagePlanJSONSchema`, `prompts/agy_plan.md`, `prompts/agy_triage_plan.md`, `PlanResult`, `TargetPlanStage`, and `CombinedTriagePlan`) to record `PlanBaseSHA` and resolve/filter/bound targets via `TargetBlobs` and `secretscan.Found` before removing the read-only checkout; carried `PlanBaseSHA` and `PlanTargets` through `store.Record`, `orchestrator` (`StageTargetGriller`, `ModelPool`, `cloneRecord`, `changed`, `applyCombinedOutcome`, `applyPlanOutcome`, `start`), and cleared them across all invalidation paths (`resetRecordForFound`, `Reset`, `closePrePRDrop`, non-keep-plan `Retry`, `requeueEditedTriaged`, `resumePlanned`/`approval` edits and replans, repo changes, `ask()` unshowable plan drops, and unworkable declines); added `<1 ms` zero-ancestry `Workspace.ResolvePlanTargets` in `internal/worker/workspace`; and rendered a randomly fenced, credential-scrubbed, control-escaped `PLAN-TARGETS` hint block with sandbox-safe wording (`prompts/plan_targets.md`, `prompts/plan_targets_unsandboxed.md`, and `prompts/plan_targets_header_{same,drifted,unchanged,drifted_no_sha}.md`) in Round 1 `Brief` only while omitting it from `FixResetBrief` (`run.fixResetPrompt`) and `ResolveBrief`, with unit tests across all eight packages and `draft` OKF updates without modifying `verified`. Touched: [gitx](/modules/gitx.md), [task](/modules/task.md), [store](/modules/store.md), [planner](/modules/planner.md), [workspace](/modules/workspace.md), [turn](/modules/turn.md), [run package](/modules/run.md), [orchestrate](/workflows/orchestrate.md).
* **Update**: added search-first, parallel-batched, and targeted-range read-discipline guidance to planner and worker prompts: updated `internal/planner/planner/prompts/{agy_triage.md,agy_plan.md,agy_triage_plan.md}` (applying to repos both with and without `instruction_files`) to direct built-in read-only search/directory tools first—never shell commands under `agy.ReadOnlySettings()`—parallel batching of independent searches and `read_file` slices, targeted `read_file` line ranges without duplicate unchanged reads, and an explicit correctness-first safety valve; added matching guidance to `internal/worker/turn/prompts/rules.md` (covered across `Brief`, `ResumeBrief`, `ResolveBrief`, and `FixResetBrief`) preferring built-in search/directory tools first and permitting standalone repo-relative shell `grep -n`/`find` only when allowed by the command-scope rule so `UnsandboxedAgent` stays safe; added prompt-assembly unit tests in `internal/planner/planner/agy_test.go` and `internal/worker/turn/turn_test.go`; and synced `draft` module concepts without modifying `verified`. Touched: [planner](/modules/planner.md), [turn](/modules/turn.md).
* **Update**: promoted `planner` and `publisher` into top-level `internal/` peer modules and moved GitHub adapters to `internal/platform/`: moved `internal/orchestrator/{githubapp,githubauth,app}` to `internal/platform/{githubapp,githubauth,app}` and moved `API`, `Account`, and `BotFor` into `internal/platform/githubapp` (aliased/forwarded in `internal/publisher/publish`) to remove upward `app -> publish` coupling; promoted `internal/orchestrator/triager/{models,triage}` to `internal/planner/{models,planner}` (package `planner`) owning `Kinds`, `Risks`, `StageRun`, `Triage`, `CombinedTriagePlan`, `Input`, and `TicketSnapshot`, with `CanCombine(other any) bool` and zero `internal/orchestrator/` or `store` imports; promoted `internal/orchestrator/publisher/{publish,resolve,flow}` to `internal/publisher/{publish,resolve,flow}` and decoupled `flow` from `store.Record` via `PruneTarget` and `ActiveRecord`; enforced all seven `internal/` layers and least-privilege GitHub adapter bans (`internal/platform/{githubapp,githubauth,app}` banned from `worker/`, `validator/`, `planner/`, `orchestrator/page`, and non-GitHub `platform/` packages) in `internal/check/archcheck`; renamed the `/record/<id>/left` workflow diagram module label from `"triager / planner"` to `"planner"`; and updated `coverage.json`, `AGENTS.md`, `.coderabbit.yaml`, and this bundle (replacing `triage.md` with [planner](/modules/planner.md) as `status: draft` without modifying `verified`). Touched: [planner](/modules/planner.md), [models](/modules/models.md), [app](/modules/app.md), [githubapp](/modules/githubapp.md), [githubauth](/modules/githubauth.md), [publish package](/modules/publish.md), [resolve package](/modules/resolve.md), [flow](/modules/flow.md), [page](/modules/page.md), [agy](/modules/agy.md), [task](/modules/task.md), [tickets](/modules/tickets.md), [publish](/workflows/publish.md), [resolve](/workflows/resolve.md), [orchestrate](/workflows/orchestrate.md), [Architecture tests](/tooling/architecture-tests.md), [Running it](/tooling/operations.md), [Target architecture](/orientation/target-architecture.md), [Go conventions](/standards/go-conventions.md), [OKF format](/standards/okf-format.md), [Security](/standards/security.md).
* **Update**: fixed live streaming token accumulation and cross-view UI consistency: accumulated per-step `step_update.usage` across each turn in `internal/platform/agy` (`stepUsageAccumulator`, deduplicating repeated `step_index` events by replacing prior values while preserving single-step `TurnProgress.LastStepUsage` and single-step `Run.ContextTokens`), added `TurnProgress.TurnDelta` and `Run.UsageIsTurnDelta` so failed/stalled turns without terminal `result` fall back to the accumulated turn sum rather than only the last step; updated `turn.StepDelta` to return clamped `TurnProgress.Usage` directly when `TurnDelta` is true without subtracting cumulative `baseUsage` and added `UsageTracker.AddDelta` (called by `Runner.recordTurn` when `Run.UsageIsTurnDelta` is true) so resumed conversations reconcile cleanly without under- or double-counting; exposed optional `LastStepUsage` across `task.Progress`, `run` (`beginRoundProgress` / `recordAgentStepProgress`), `flow.Progress`, `page.RunProgress`, `agy-orchestrator show`, and `#live-progress` (`Last step` fact, keeping `Current progress` cumulative run tokens, `#active-pass` / `Rounds (1..N)` per-round tokens, and per-step tokens distinct); updated `overlayLiveRun` in `internal/orchestrator/page` to project active `stage == "agent"` runs (including Round 1 once usage/tokens or step activity is present, and Round 2+ live streaming totals) onto `/record/<id>`'s `Runs` table and `DisplayTokens` in lockstep with `/record/<id>/left` while keeping durable orchestrator spend checkpointing scoped to completed rounds; and resolved `What its last run left` from archived passes (`matchingArchivedLeft`) when an active non-resume retry cleared `out/result.json`, labeling prior finished run sections distinctly from the active pass. Touched: [agy](/modules/agy.md), [turn](/modules/turn.md), [task](/modules/task.md), [run package](/modules/run.md), [flow](/modules/flow.md), [page](/modules/page.md).
* **Update**: moved the headless `triage.Agy` planning/combined inspection instructions (`agy_plan_inspect.md`, `agy_plan_inspect_instructions.md`, `agy_triage_plan_inspect.md`, `agy_triage_plan_inspect_instructions.md`, `agy_prior_inspect.md`, `agy_prior_inspect_instructions.md`) and `fencedMessage` prior-context wrappers (`prior_plan_section.md`, `ticket_diff_section.md`, `prior_ticket_section.md`) from inline Go strings into embedded markdown templates under `internal/orchestrator/triager/triage/prompts/`. Touched: [triage](/modules/planner.md).
* **Update**: merged headless `triage.Agy` triage and grill-me planning into a single repository pass and added incremental delta replanning: added optional `orchestrator.CombinedTriager` and `orchestrator.StageCombinedTriager` (`CanCombine(Planner) bool`, `TriageAndPlan`, `TriageAndPlanStage`, `CombinedTriagePlan`) implemented by `*triage.Agy` via pointer identity (`planner.(*Agy) == a`, safe on non-comparable fakes and keeping ADK `triage.Agents` two-stage), running one fresh checkout and one `agy` turn (`stage = "plan"`, `<record-id>-plan.steps.log`, `PlanProgress.Stage == "planning"`, `triagePlanJSONSchema`, `prompts/agy_triage_plan.md`) that enforces empty `Plan`/`Questions` when `!Workable`, records one `store.Run` (`"plan"` when workable with a plan, `"triage"` when declined/empty/failed), and transitions `Found -> Planned` (skipping `Triaged`) or `Found -> Declined` across both sync and async `ModelPool` paths (`modelResult` `combined`/`plan`/`quest` fields preserving `sameTicketSnapshot` invalidation and `triagedRepo` checks); added bounded transient `PriorPlan` (`MaxPriorPlan = 8,000` bytes via `ClipBytes`) and `PriorTicket` (`MaxPriorTicket = 24 KiB` via `TicketSnapshot`) on `store.Record` captured atomically in `applyPlanOutcome` (staying paired across back-to-back or cancelled mid-flight edits, cleared on repository change, unshowable plan drop, worker dispatch `start()`, pre-PR drop, and `Reset()`), passed inside fresh random fences (`PRIOR-PLAN`, plus compact line-level `TICKET-DIFF` or smaller `PRIOR-TICKET` when ticket text changed, omitted on Q&A-only replans) with updated planning prompts (`agy_triage_plan.md`, `agy_plan.md`, `grill_plan.md`, `plan.md`); and updated `page` (`fillTriageStage`, `fillPlanStage`, `stoppedAtPreStage`, `Row.DisplayState`) and `cmd/agy-orchestrator` (`listDisplayState`) so `Found` records with live `plan`/`planning` progress highlight Triage+Plan active and display `"planning"`. Touched: [triage](/modules/planner.md), [store](/modules/store.md), [page](/modules/page.md), [orchestrate](/workflows/orchestrate.md), [Running it](/tooling/operations.md).

## 2026-11-24

* **Update**: added between-round `agy` conversation resets above a configurable active context window threshold (`reset_context_tokens`, default `80,000`, `0` disables, `25,000..1,000,000`, preserved in `app.RepoOverride.ApplyTo`): tracked single-step active context size (`max(InputTokens, 0) + max(CacheReadTokens, 0)` on non-`"result"`, non-`text_delta` `step_update` events) live in `agy.streamState` onto `agy.Run.ContextTokens` (surviving the `1 MiB` stdout cap and never falling back to cumulative `Envelope.Usage`), recorded `ContextTokens` (gauge overwrite across in-round continuations and denial recovery) and `ContextReset` on `task.Round` plus `LastContextTokens` on `turn.Outcome`, refreshed `round.FilesChanged` after checks/merge-setup in `validator.Validator`, and wired `run` to clear `conversation = ""` on `KindRetry` once `round.ContextTokens >= budget.ResetContext() > 0`, logging a `context-reset` header to `agent-<N>.steps.log` and building a compact, randomly fenced, credential-scrubbed `Prompts.FixResetBrief` (`prompts/fix_reset.md`) with base `Brief`/`ResolveBrief` (omitting stale `ResumeBrief` `LAST-REPORT` and cleared merge-conflict instructions), rolling 3-round `ROUND-HISTORY`, up to 200 `CHANGED-FILES` paths, prior `KindResolve` `PRIOR-THREADS` verdicts/notes, and failing check/review feedback with single-application `FollowUp` trailers. Touched: [agy](/modules/agy.md), [app](/modules/app.md), [repoconfig](/modules/repoconfig.md), [task](/modules/task.md), [turn](/modules/turn.md), [run package](/modules/run.md), [run](/workflows/run.md).
* **Update**: updated `overlayLiveRun` in `internal/orchestrator/page/page.go` so unattributed live `TotalTokens` (`max(mergedTokens-mergedStructured, 0)`) are also included in `Row.liveLegacyTokens` when a record already has structured `Total.Usage` or structured `Runs` totals, without double-counting checkpointed structured usage. Touched: [page](/modules/page.md).
* **Update**: addressed review feedback and fixed cumulative token double-counting in `UsageTracker.Delta`: removed the `|| numTurns <= 1` bypass in `internal/worker/turn/usage.go` so resumed `--conversation` calls on any seen `conversation_id` (including soft-denial recovery and mid-turn stalls reporting `num_turns <= 1`) charge only `cur - prev` while genuine counter drops still charge `cur`; updated `finalizeLostProgress` in `internal/orchestrator/orchestrator` to check `Results` and `LatestAttemptResult` before `Progress` / in-progress fallbacks and decoupled post-agent round duration fallbacks from `u == (task.Usage{})`; moved `overlayLiveRun` out of `Page.buildRow` into `Page.record` so live projections never evict `/left`'s retained run history at `store.MaxRuns`, preserved legacy `Record.Tokens` when the first structured live checkpoint overlays `DisplayTokens`, bounded combined live `Input + Output` to `2 * Budget.Tokens()` in `clampPageUsage` while keeping `CacheRead` at `100×`, and deduplicated `InProgress` checkpoints against `activeLive` by attempt issuance (`inProgressMatchesLive`) rather than task ID alone in `mergeWorkerPassesWithLive`; required a non-zero `FinishedAt` during `flow.Dirs.LatestAttemptResult`'s newest-first archive search and documented that `Dirs.LatestAttemptResult` (like `Dirs.Result`) returns an unsanitized `task.Result` rather than a scrubbed `Dirs.Left` value; attached bounded `Done.Telemetry` on every completed `Worker.work` attempt (not only `KeepOutputs`) so `Remote.Finish` output-read fallbacks retain telemetry; and added in-root symlink rejection tests in `flow`. Touched: [turn](/modules/turn.md), [run package](/modules/run.md), [run](/workflows/run.md), [flow](/modules/flow.md), [queue](/modules/queue.md), [page](/modules/page.md), [orchestrate](/workflows/orchestrate.md).

## 2026-11-23

* **Update**: checkpointed and upserted per-round worker model usage into `store.Record.Runs` and preserved failed/resumed pass telemetry: enriched `task.Progress` and `flow.Progress` with `Issued`, resolved `Model`, cumulative `ReviewStats`, and cumulative `AgentSeconds`/`CheckSeconds`/`ReviewSeconds` (flushed atomically in `run` and `validator` after every `onTurnRecorded`, check phase, and CodeRabbit review pass), added bounded `queue.DoneTelemetry` (`Done.Telemetry`, validated in `Dir.Results` and `Server.check`, populated by `worker.work` on `KeepOutputs` and run errors), and added confined `flow.Dirs.LatestAttemptResult`; added `Issued` and `InProgress` (`in_progress`) to `store.Run` and implemented idempotent, monotonic `store.Record.UpsertRun` (cloning `Runs`, adding only non-negative deltas to `Total`, never regressing finalized runs, and skipping `InProgress` in `LastWorkerRun()`); wired `Orchestrator.Progress` and `Orchestrator.LatestAttemptResult` so active `queued`/`fixing` tasks checkpoint post-agent rounds into `Runs`/`Total`/`Tokens`/`Reviews` without advancing `CountedAt`, while `count()` and lost-claim recovery finalize from `result.json`, `LatestAttemptResult` on `KeepOutputs`, `Done.Telemetry`, or last `progress.json` through budget/skew/length/`publish.Scrub` bounds; included `InProgress` checkpoints in `usage.Of` `7d`/`30d` windows via `runAt` without double-counting once finalized; overlaid post-agent `Row.LiveRun` onto `/record/<id>`'s `Runs` table (`tr.round-active`, `running (<stage>)`) and `DisplayTokens` between orchestrator passes; and deduplicated `InProgress` runs against live progress and archived passes in `/left` (`mergeWorkerPassesWithLive`) and `agy-orchestrator show` (`mergeShowWorkerPasses`). Touched: [store](/modules/store.md), [task](/modules/task.md), [usage](/modules/usage.md), [page](/modules/page.md), [flow](/modules/flow.md), [queue](/modules/queue.md), [orchestrate](/workflows/orchestrate.md), [run](/workflows/run.md).
* **Update**: addressed review findings: confined `workspace.copyLogsToArchive` inside `os.OpenRoot(srcOut)` (`outRoot.Lstat("logs")`, `outRoot.OpenRoot("logs")`, `fs.ReadDir`) so symlinked `out/logs` cannot escape into host paths; moved `queue.archiveRemotePass` after `Queue.Finish` succeeds and selected the last `result.json` entry to match `keep`; updated `flow.Dirs.ClearReset` to clear plan logs and non-active task directories first and stop before deleting the active checkpoint on error, and tightened `flow.Dirs.prunePlans` to remove only `<record-id>.progress.json` and `<record-id>-{route,triage,plan}.steps.log` so sibling-prefix plan logs are preserved; matched `agy-orchestrator show` output to the selected execution, printed archived pass history during retry cooldown when `out` is unreadable, retained unattributed round `Tokens` alongside structured round usage across `show` and `page`, and aligned archived pass rows in `page` with recovered `store.Run` tokens; documented planning-only `#active-pass` banners, failed reset state, and no-result pre-check infrastructure failures; clarified `flow` `Outputs` deletion exceptions for `Dirs.ClearReset` and `Dirs.Prune` and synced `queue`, `store`, `task`, and `run package` contracts (`Server.keep` + `attempts/<seq>` pass archiving, `UnverifiedCheckpoint` pausing in `waiting` and `Run.Mode`, `Task.PassMode` / `mode` / `IsPreCheckInfraFailure`, and `workspace.PrepareCleanDirs` / `workspace.ArchivePass`). Touched: [orchestrate](/workflows/orchestrate.md), [flow](/modules/flow.md), [page](/modules/page.md), [queue](/modules/queue.md), [store](/modules/store.md), [task](/modules/task.md), [run package](/modules/run.md).
* **Update**: preserved saved checkpoints across automatic retries and surfaced multi-pass history alongside live workflow/text status: added `task.Task.PassMode`, `task.Result.Mode`, `task.Progress.Mode`, `store.Run.Mode`, and `task.IsPreCheckInfraFailure` so transient pre-check runner/setup/stall failures preserve `Task.Resume` and `UnverifiedCheckpoint` while genuine `unverifiedSecondFail` or `applySeedFailed` transitions pause the record in `store.Waiting` with a ticket note keeping `out/change.patch` intact until explicit owner Retry or Reset (`Orchestrator.ClearState` wired to `flow.Dirs.ClearReset`); archived completed worker passes (`result.json` + regular `logs/*`, capped at `10` per task) into `<state>/<task>/attempts/<seq>/` via `workspace.ArchivePass`, `workspace.PrepareCleanDirs`, `workspace.PrepareResumeDirs`, and `queue.Server.keep` while keeping `out/` as the latest checkpoint; added confined, credential-redacted `flow.Dirs.Passes` (`flow.PassLeft`) and `page.Page.TaskPasses`; pinned an active-pass status banner (`#active-pass`: `Pass M · Round N`, mode, live step, elapsed/budget, live intra-round tokens) below the live workflow diagram on `/record/<ID>/left` above a current-attempt **Multi-pass overview** and collapsible `<details class="pass-group" data-disclosure="pass-...">` past-pass `Rounds (1..N)` histories and log tails, mirrored in `agy-orchestrator show`. Touched: [orchestrate](/workflows/orchestrate.md), [run](/workflows/run.md), [workspace](/modules/workspace.md), [flow](/modules/flow.md), [page](/modules/page.md).

## 2026-11-21

* **Update**: upgraded `google.golang.org/adk/v2` (`v2.0.0` -> `v2.8.0`), `google.golang.org/genai` (`v1.57.0` -> `v1.79.1`, keeping `models.New` on `v1beta` by default for the Gemini Developer API path when `GOOGLE_GENAI_API_VERSION` is unset while preserving Vertex AI's `v1beta1` default), indirect `golang.org/x/net` (`v0.55.0` -> `v0.63.0`) and `golang.org/x/crypto` (`v0.51.0` -> `v0.59.0`), and the pinned Go toolchain in both `go.mod` (`1.27` -> `go 1.27.4`) and `scripts/okf/go.mod` (`1.26.0` -> `go 1.27.4`), resolving `govulncheck` transitive and stdlib advisories while keeping `go.mod`'s direct `require` list limited to `adk/v2` and `genai`, and updated the `actions/checkout` `v7.0.1` and `actions/setup-go` `v7.1.0` pin citations in `ci-gates.md`. Touched: [models](/modules/models.md), [CI](/tooling/ci-gates.md), [Machine setup](/tooling/machine-setup.md), [Running it](/tooling/operations.md).
* **Update**: added `.github/dependabot.yml` configuring weekly grouped Dependabot version updates (`Monday 08:00 America/Denver`) for the root Go module (`/`), the standalone OKF validator Go module (`/scripts/okf`), and SHA-pinned GitHub Actions workflows (`/`), with Conventional Commit prefixes (`build(deps)` and `ci(deps)`). Touched: [CI](/tooling/ci-gates.md).
* **Update**: fixed obsolete approval Q&A retention and record layout, live/idle auto-refresh stalls on focused controls, and `DenialRecovery` prompt rollback: cleared superseded `rec.Questions` and `rec.Plan` on ticket edits in `Orchestrator.approval` without appending a synthetic `"The owner updated the ticket."` round into `rec.Discussion` (clearing `rec.Discussion` only when `t.Repo != rec.Ticket.Repo` so genuine prior owner-reply rounds stay intact); reordered `/record/<id>` in `page.html`/`page.css` so `Open questions` and `Plan` render above `Ticket discussion`, wrapping `Ticket discussion` in a collapsed `<details class="discussion-group" data-disclosure="ticket-discussion">` labeled `Prior Q&A history (N)`; lowered `idleRefreshMs` from `30000` to `10000` ms and removed the blanket `active.closest("a, button, [tabindex]")` freeze in `shouldPauseLiveRefresh` (`page.ts` / `page.js`), adding `readFocusedControl` / `restoreFocusedControl` to preserve focus (`preventScroll: true`) across DOM swaps by `id`, `a[href]` index, or `form[action]` + `input[name="id"]` + button index; and passed the aborted round's full prompt into `Prompts.DenialRecovery` from `Runner.RunRound` alongside randomly-fenced `DENIALS` while making `FollowUp` idempotent so rolled-back uncommitted turns retain full ticket, plan, and round feedback context without duplicating resolve/sync reminders. Touched: [orchestrate](/workflows/orchestrate.md), [page](/modules/page.md), [turn](/modules/turn.md).
* **Update**: added bounded GitHub Actions job log fetching (`githubapp.Client.JobLogTail` with owner/repo/jobID validation, cross-origin `Authorization`/`Cookie` stripping, HTTPS GitHub/Azure blob redirect host allowlist, 60-second default timeout preserved when copying zero-timeout custom `http.Client`s, 8 MiB kept-byte cap with 4 KiB scan lookahead, pre-slice `secretscan.Found` scrubbing, incomplete trailing-line withholding on truncation, and 64 KiB whole-line UTF-8 tailing), optional `resolve.JobLogs` hydration in `resolve.FetchChecks` (hydrating up to 10 failed same-repo Actions jobs within a shared 30-second `maxJobLogHydrate` budget—including query-bearing job URLs while keeping legacy `/actions/runs/<id>` URLs unsupported—with empty or generic exit-code `Text`, preserving already-read GraphQL checks on hydration budget exhaustion or per-request timeouts while still propagating parent `ctx.Err()` cancellation), trailing-line preservation in `flow`'s `fitCheckText` (`fitJSONStringTail`), and `actions` read permission warnings in `cmd/agy-orchestrator/doctor.go`; consolidated resolve-round top-level PR comments via `publish.RoundReply` and `publish.RoundHandoff` (carrying `HandoffMarker`, `CheckMarker`, and non-omitted `CommentMarker` lines before `AgentMarker`, reconciling both `CommentsAnswered` and `ChecksAnswered` via `resolve.ChecksAnswered` on retry before reposting, listing fixed/declined items once and `needs_person` items once under `Needs a person:`, keeping every `needs_person` check and top-level comment visible even when review threads exceed `30`, bounding the combined handoff body within `60,000` bytes under GitHub's `65,536`-character limit, and skipping duplicate PR `HandOff` in `orchestrator.stepFailedWith` when `flow.Publish` already escalated); and disabled background `gc.auto=0` / `maintenance.auto=0` in `internal/platform/gitx` test fixtures (`mustGit` and `newRepo`). Touched: [githubapp](/modules/githubapp.md), [doctor](/modules/doctor.md), [resolve package](/modules/resolve.md), [flow](/modules/flow.md), [publish package](/modules/publish.md), [resolve](/workflows/resolve.md), [publish](/workflows/publish.md), [Machine setup](/tooling/machine-setup.md).
* **Update**: kept `Queued` and `Fixing` records live across the `done/` queue handoff window (`Row.Done` / `Row.DoneTaskID` in `internal/orchestrator/page`, carrying `StartedAt` and `FinishedAt` on `flow.Left` / `page.RunLeft` so `doneLeftMatchesAttempt` distinguishes fresh post-`Task.Issued` outputs from retained `KeepOutputs` checkpoints), reading `Page.Left(DoneTaskID)` on `/left` and advancing publishable finished runs straight to `publisher` (`Open PR: active (publishing)`, or `Merged: active (pushing)` on `NoPR`, settling `PR fix rN`) instead of dropping `data-live="1"` and regressing to `Agent (queued)` while waiting for the next pass to collect `done/`; added `data-idle-refresh="1"` and `<noscript>` 30s refresh to `left` alongside `Row.ApprovedPending` and `Row.PassLive` 5s polling, `visibilitychange` wakeup refreshes, and focus preservation on `a.wf-stage` cards in `page.ts` / `page.js`. Touched: [page](/modules/page.md), [flow](/modules/flow.md).
* **Correction**: updated step 4 of [validator](/modules/validator.md) to state that the clean-merge review skip requires both the pre-check and post-check trees to equal `CleanTreeSHA` with no bypassed blocking findings; also confined single-line JSON PEM redaction in `reviewStreamWriter.writeLine` without carrying `inPEM` across subsequent JSON records and moved failed-check verified-patch invalidation before the post-check `HEAD` guard. Touched: [validator](/modules/validator.md).
* **Correction**: corrected step 4 of [validator](/modules/validator.md) to distinguish `task.Unreviewed` skips (`CodeRabbitOff` or `.coderabbit.yaml`/`.yml` edits) from clean conflict-free base merges of an unchanged pre-check tree (`task.ReadyForPR` with `CleanMerge` set). Touched: [validator](/modules/validator.md).
* **Update**: addressed review feedback across `internal/validator/validator`, `internal/worker/{turn,workspace,run}`, and `internal/platform/task`: scrubbed credential-matching filenames in `Baseline.Secrets` and checkpoint/seed secret reports, charged every directory entry in bounded `256`-entry batches against `maxSnapshotVisits` in `readDirInRoot`, persisted a hashed `FingerprintID` (`sha256:...`) on `task.BypassedFinding` with legacy fallback in `RestoreCheckpoint`, scrubbed retained `logs/review-<N>.ndjson` writes (both live stream and `res.Raw` fallback), rechecked `HEAD` after repository checks and invalidated pre-check verified patches when a failing check mutates the tree, scrubbed finding titles before clipping in `progress.json` and `recordBypass`, fenced `Run.Denied` entries in `DenialRecovery`, rechecked `Ceiling(r.now())` immediately before every agent dispatch, restricted `Outcome.Threads` updates to accepted `SUCCESS` turns (replacing with empty sets when omitted), handled total-only terminal `UsageTracker.Delta` updates while preserving breakdown baselines, required exact `Seed.Patch` equality in `ApplySeed` (failing explicitly on `Repo.Patch` errors), preserved trailing single-line diagnostics in `trailingLogTail`, bounded oversized log secret scanning to `MaxLogScanBytes` (`64 MiB`), validated unified-diff hunk line counts in `ParsePatch`, propagated `RecoverInterruptedOut` errors without deleting `out.prev`, isolated test Git fixtures from host config/hooks, and replaced `sh -c` in `workspace_test.go` with a test-binary subprocess. Touched: [validator](/modules/validator.md), [task](/modules/task.md), [workspace](/modules/workspace.md), [Security](/standards/security.md).
* **Update**: decomposed monolithic `internal/worker/run` into focused live packages (`internal/worker/workspace` for checkout/merge/seed setup and bounded log staging, `internal/worker/turn` for embedded `prompts/*.md` assembly, headless `agy` execution, continuation/denial recovery, and per-conversation token-delta tracking, peer `internal/validator/validator` for `Baseline` protected/review-held `os.Root` snapshots, pre/post-check tree/symlink/`secretscan.Baseline` verification, `cfg.Checks`, CodeRabbit CLI `--deep` review loop/triage/circuit breaker, and feedback `prompts/*.md`, and slimmed `internal/worker/run` coordinator + patch packaging), grouped orchestrator subtrees into `internal/orchestrator/triager/{triage,models}` and `internal/orchestrator/publisher/{publish,resolve,flow}`, added peer `internal/validator/` as the fifth `internal/` layer in `internal/check/archcheck` (`TestNothingImportsACommand`, `TestLayerBoundaries`, `TestNoPackageLinksWhatItMustNot`, `llmPackages`), updated `AGENTS.md`, `.coderabbit.yaml`, [Agent skills](/tooling/skills.md) path citations, `coverage.json`, and `okf/` concepts (creating [workspace](/modules/workspace.md), [turn](/modules/turn.md), and [validator](/modules/validator.md) as `status: draft` without modifying `verified`). Touched: [workspace](/modules/workspace.md), [turn](/modules/turn.md), [validator](/modules/validator.md), [run package](/modules/run.md), [run](/workflows/run.md), [triage](/modules/planner.md), [models](/modules/models.md), [publish package](/modules/publish.md), [resolve package](/modules/resolve.md), [flow](/modules/flow.md), [publish](/workflows/publish.md), [resolve](/workflows/resolve.md), [Architecture tests](/tooling/architecture-tests.md), [Go conventions](/standards/go-conventions.md), [OKF format](/standards/okf-format.md).

## 2026-11-20

* **Update**: reorganized all 33 flat `internal/*` packages into four trust-aligned layer roots (`internal/platform/` for shared zero-credential primitives, `internal/worker/` for untrusted-repo execution, `internal/orchestrator/` for control-plane/GitHub/Jira/ADK packages, and `internal/check/` for conformance suites), extracted `Layout`/`New`/`Overlap`/`Within`/`Paths` into `internal/platform/layout` (`layout.New` avoiding package-name repetition) so orchestrator callers (`flow`, `triage`, `cmd/agy-orchestrator`) need zero `internal/worker/` imports, added `TestLayerBoundaries` in `internal/check/archcheck` to enforce symmetric directory-prefix non-crossing across production and test dependency graphs for `darwin` and `linux` plus `internal/check/` isolation and four-root placement while preserving `cmd/agy-worker`, `internal/orchestrator/page`, LLM, and no-`proc`/`os/exec` rules (extending no-`proc`/`os/exec` to `platform/buildinfo` and `platform/layout`), and updated `Makefile`, `coverage.json`, `AGENTS.md`, and affected `okf/` concepts (creating `okf/modules/layout.md` and transitioning modified `stable` concepts to `status: draft` without modifying `verified`). Touched: [Architecture tests](/tooling/architecture-tests.md), [Lint rules](/tooling/lint-rules.md), [Code review](/tooling/code-review.md), [Go conventions](/standards/go-conventions.md), [OKF format](/standards/okf-format.md), [Security](/standards/security.md), [run](/workflows/run.md), [publish](/workflows/publish.md), [resolve](/workflows/resolve.md), [orchestrate](/workflows/orchestrate.md), [layout](/modules/layout.md), [run package](/modules/run.md), [agy](/modules/agy.md), [app](/modules/app.md), [buildinfo](/modules/buildinfo.md), [coderabbit](/modules/coderabbit.md), [doctor](/modules/doctor.md), [flow](/modules/flow.md), [ghname](/modules/ghname.md), [githubapp](/modules/githubapp.md), [githubauth](/modules/githubauth.md), [gitx](/modules/gitx.md), [intake](/modules/intake.md), [launchd](/modules/launchd.md), [lock](/modules/lock.md), [models](/modules/models.md), [notify](/modules/notify.md), [page](/modules/page.md), [proc](/modules/proc.md), [publish package](/modules/publish.md), [queue](/modules/queue.md), [repoconfig](/modules/repoconfig.md), [resolve package](/modules/resolve.md), [seatbelt](/modules/seatbelt.md), [secretscan](/modules/secretscan.md), [store](/modules/store.md), [task](/modules/task.md), [tickets](/modules/tickets.md), [triage](/modules/planner.md), [usage](/modules/usage.md), [worker](/modules/worker.md).

* **Update**: added confined read-only `ls [-1|-a|-l|-F|-R]`, `find <dir> [-maxdepth N] [-mindepth N] [-type f|d] [-name <exact>]`, and `grep -rn|-rl|-n [-F] [-i] [-w] [-c] <token> <path>...` rules to `agy.TreeCommandRules()` (gated on `sandbox == true`) and advertised them in `prompts/{command_scope,command_scope_none}.md` so headless models without dedicated directory-listing or grep tools can navigate and search checkouts without globs, symlink dereferencing, or stdin hangs; added `secretscan.Baseline` (`NewBaseline`, `Add`, `Added`) to pre-index baseline match digests once across separate blobs; and updated credential diff scans across `internal/run` (`secrets` / `secretsAtBases`, `secretsAgainstSeed`, `inspectSeedWithStagedAt`, `inspectSeedStaticWith`, `unsafeCheckpointPatch`) and `internal/publish` (`gitRunner.secrets`) to lazily index authoritative committed base blobs of all paths touched by the diff via `secretscan.Baseline`, preventing false positives when moving or splitting existing files containing synthetic test tokens while still rejecting any distinct new token hash. Touched: [Security](/standards/security.md), [agy](/modules/agy.md), [secretscan](/modules/secretscan.md), [run package](/modules/run.md), [publish package](/modules/publish.md), [Machine setup](/tooling/machine-setup.md), [run](/workflows/run.md), [publish](/workflows/publish.md).

## 2026-11-19

* **Update**: addressed follow-up review feedback: gated `TreeCommandRules()` on `sandbox == true` via `agy.SlotSettingsForMode` and `run.Deps.UnsandboxedAgent` (`prompts/command_scope_unsandboxed*.md`) so `--sandbox=false` never permits `mkdir`/`mv`/`rm` without `exebox` Seatbelt real-path confinement, removed `publish.MarkReadyIfHead` so a ready PR converted to draft before a failed review-held push remains safely in draft with an explicit error rather than calling `MarkReady` without an expected head SHA, bounded protected/review-held checkout snapshots (`snapshotContext` / `snapshotFilteredWithContext`) with context cancellation, a shared `maxSnapshotVisits` traversal budget, and multi-segment/ancestor directory-symlink `**/` wildcard resolution across `walkWildcardsInRoot` and `repoconfig.Config.Protected`, and tightened the `resolveCmd` line-scoped test assertion in `cmd/agy-worker/commands_test.go`. Touched: [agy](/modules/agy.md), [repoconfig](/modules/repoconfig.md), [worker](/modules/worker.md), [run package](/modules/run.md), [publish package](/modules/publish.md).
* **Update**: addressed review feedback: excluded `prep.ProtectedBlobs`-covered paths in `gitx.Repo.VerifyHeldMerge` to match `PrepareMerge`'s hard-protected precedence, required an exact `refs/heads/<branch>` match in `publish`'s `remoteTip`, required a live unedited owner review or conversation comment (`liveOwnerReview`) to lift `needs-human` while persisting `OwnerReviewAt` only when an action proceeds and updating duplicate comment slots across overlapping pagination in `fetchAllComments`, refused all review-held edits on `NoPR` tasks before running CodeRabbit CLI review, scrubbed held and protected path lists via `scrubRunPaths` in `run` reasons, extracted owner-comment header and staged-log prompt phrasing into `prompts/comment_item_header.md` and `prompts/comment_staged_log.md`, and clarified rollback head checks, `OmitMarker` `queue.MaxItem` truncation handling, `SyncReminder` vs `ThreadReminder`, command exclusions on comment unblocks, branch-only/hidden review-held refusals, and `Change.BeforePush` ordering across the bundle. Touched: [gitx](/modules/gitx.md), [resolve package](/modules/resolve.md), [run package](/modules/run.md), [publish package](/modules/publish.md), [Running it](/tooling/operations.md), [resolve](/workflows/resolve.md), [publish](/workflows/publish.md).
* **Update**: scoped `agy.SlotSettings` (`--settings`) to `write_file(<work>/slot-<slot>/<lower(taskID)>)` and omitted trailing slashes on `SlotSettings` path grants/denies so `agy`'s `exebox` Seatbelt sandbox mounts the active checkout read-write when `<work>` sits inside a dot-directory such as `~/.agy-sdlc/work`, and required `-f` on `rm` (`rm -f|-rf|-fr`) in `agy.TreeCommandRules()` and `prompts/{command_scope,command_scope_none}.md` so read-only files never stall headless `run_command` on an interactive stdin prompt. Touched: [Security](/standards/security.md), [agy](/modules/agy.md), [worker](/modules/worker.md), [run package](/modules/run.md), [Machine setup](/tooling/machine-setup.md), [run](/workflows/run.md).
* **Update**: added `agy.TreeCommandRules()` to worker `SlotSettings` (`--settings`) and updated `prompts/{command_scope,command_scope_none}.md` so worker turns can run standalone repo-relative `mkdir [-p]`, `mv [-f]`, and `rm [-r|-f|-rf|-fr]` without modifying `settings.json`; split path guards between hard-blocked `protected_paths` (`.github/`, `.claude/`, `.gemini/`, `.cursor/`, `.vscode/`) and review-held paths (`repoconfig.Config.AllHeld` / `Held`, excluding `Protected`-covered paths: `instruction_files`, `**/CODEOWNERS`, `.agents/`, `.coderabbit.yaml`, `.coderabbit.yml`, scoped in `prompts/protected_scope_held.md` to requested edits), verifying review-held and hard-protected paths case-insensitively across `**/` wildcards, committed repository-internal symlink aliases (`gitx.Repo.TreeSymlinks` / `ResolveRepoSymlinks` / `AliasesForPath`, `snapshotFiltered`, `publish.Push`), `.gitignore` hiding, and 2-parent base syncs (`gitx.Repo.PrepareMergeWithHeld` / `VerifyHeldMerge`, `publish.Push` `Change.Held` / `Change.BeforePush` / `Pushed.Held`), refusing with `publish.Scrub`-redacted paths on `no_pr` tasks, and publishing review-held changes straight to a held draft pull request (`needs-human`, `publish.ProtectedSummary`, `publish.MarkDraft` / `EnsureDraft` / `EscalateDraft`, `Published.HeldFiles` / `Protected`, preserving both `Unreviewed` and `Protected` in orchestrator handoffs); and enabled unedited top-level owner pull-request conversation comments (`P1`…, `task.PRComment` with `Truncated`, `PullRequest.SkippedCommentID`, `Result.PRComments`, `PR.CommentsTruncated`, `Comment.Edited`, `Policy.OwnerCommentID` / `AnsweredCommentIDs` / `OwnerReviewAt`, unedited-reply `publish.CommentMarker`, `publish.CommentsReply` / `OmitMarker`, `PullRequest.IsPureSync`, `prompts/{comments_section,thread_reminder}.md`, `fitPRComments`, and read-only `<logDir>/comment-<id>.log` staging) to lift `needs-human`, reset round and spend counters, and drive fix rounds. Touched: [Security](/standards/security.md), [agy](/modules/agy.md), [repoconfig](/modules/repoconfig.md), [task](/modules/task.md), [gitx](/modules/gitx.md), [resolve package](/modules/resolve.md), [run package](/modules/run.md), [publish package](/modules/publish.md), [flow](/modules/flow.md), [CLI](/modules/cli.md), [Machine setup](/tooling/machine-setup.md), [Running it](/tooling/operations.md), [run](/workflows/run.md), [resolve](/workflows/resolve.md), [publish](/workflows/publish.md), [orchestrate](/workflows/orchestrate.md).

## 2026-11-18

* **Update**: kept the pre-PR drop barrier (`CancelPending` / `UnlabelPending`) in `reconcileDropLabel` until `Drop` retries and confirms removal (rather than releasing on a `src.Get` read that still shows the label, which cannot rule out an in-flight write committing later), propagated `Queue.Pending`, `Queue.Cancel`, and `Queue.Finished` errors from `settlePendingCancel` while retaining `CancelPending`, treated `404` on GitHub issue-label reads in `GitHub.unlabel` as a pre-change cleanup error because GitHub returns `404` when access to a private issue is lost, and clarified in [orchestrate](/workflows/orchestrate.md) and [store](/modules/store.md) that `closed` pre-PR records whose `SuppressRepickup` cleared after a healthy scan omission can reopen without another label edit. Touched: [tickets](/modules/tickets.md), [store](/modules/store.md), [orchestrate](/workflows/orchestrate.md).
* **Update**: added `tickets.UnlabelRejectedBeforeChange` and `store.Record.UnlabelPending` so pre-PR `Drop` (`Unlabel` and `UnlabelRepo`) preserves `CancelPending` and `UnlabelPending` on unknown-outcome remote label errors and reconciles label state in `step` (`reconcileDropLabel`, clearing both flags only when `src.Get` proves the label intact and keeping `CancelPending` blocking `Publish` when absent/unreadable until `Drop` retries), refused `Reset` (`ensureTaskSettledForReset`) while `UnlabelPending` remains unsettled so resetting cannot clear the drop barrier, settled `CancelPending` in `step` (`settlePendingCancel`) once `Queue.Pending`/`Queue.Finished` and `UnlabelPending` clear so `Reset`+`Retry` records resume, skipped `Queue.Finished` reads when dropping open PRs (`dropPR`), aligned `Row.Can("drop")` with `Orchestrator.Drop` across all non-final, non-`dropped` states including `fixing` with `PR > 0`, and clarified [page](/modules/page.md) `Drop` semantics for pre-PR trigger-label removal, final-record rejection, and `PublishedPR` PR disconnects. Touched: [tickets](/modules/tickets.md), [store](/modules/store.md), [page](/modules/page.md), [orchestrate](/workflows/orchestrate.md).
* **Update**: updated [page](/modules/page.md) `Drop` semantics (`Row.Can("drop")`) to distinguish label handling across single-ticket/final drops (trigger label removed), multi-repo sibling drops (`repo:<repo>` removal vs already-absent reporting, or leaving shared trigger labels intact with `SuppressRepickup` when unlabelled or still routed via components), and scheduled records (no ticket source), documented `CancelPending` protection across pre-PR drops and resets, and documented that [tickets](/modules/tickets.md) ends `Jira.Find` with an incomplete-scan error when a pagination token repeats. Touched: [page](/modules/page.md), [tickets](/modules/tickets.md).
* **Correction**: fixed the endpoint in [tickets](/modules/tickets.md) describing `GitHub.Unlabel`/`UnlabelRepo` reading issue labels (`GET /repos/<owner>/<repo>/issues/<N>` rather than `/labels`). Touched: [tickets](/modules/tickets.md).
* **Update**: added `flow.PublishedPR` and wired `Orchestrator.Drop` to consult publisher state (and `publish.FindPR` on GitHub when a push commit exists without a recorded PR number) before taking the pre-PR drop path—refusing on `verified` without a GitHub client and taking `dropPR` if an open PR exists—prevented spurious `SuppressRepickup` when a repeated sibling `Drop` reads a ticket already missing `repo:<repo>`, updated the suppression message to state both `repo:<repo>` re-add and missing-from-healthy-scan clearing paths, and added `tickets.Labeler`/`tickets.TriggerLabel` so `Drop` reports the live source trigger label rather than startup `Orchestrator.Label`. Touched: [tickets](/modules/tickets.md), [flow](/modules/flow.md), [orchestrate](/workflows/orchestrate.md).
* **Update**: added optional `tickets.IntakeState` (`IntakeEnabled() bool`) and `tickets.IntakeEnabled(src)` implemented by `cmd/agy-orchestrator`'s `offSource` (`false`) and `*tickets.Jira` (`len(Projects) > 0`), and skipped disabled sources in `Orchestrator.intake` so turning a source off preserves `SuppressRepickup` until an enabled, healthy `Find` scan observes the ticket gone. Touched: [tickets](/modules/tickets.md), [orchestrate](/workflows/orchestrate.md).
* **Update**: allowed dropping non-final pre-PR records (`PR == 0`, including `waiting`, `approval`, and `queued`) from the web UI (`Row.Can("drop")`) and offline/online CLI (`agy-orchestrator drop ID` wiring `Sources`), adding `HTTPStatus()` on `githubapp.Error` and `jiraStatusError`, `HasRepoLabelFor`, `Source.Unlabel`, and `Source.UnlabelRepo` across `internal/tickets` (removing `AGY` case-insensitively on GitHub Issues and Jira Cloud, or `repo:<repo>` when an active sibling remains, with `404` idempotency and no-op handling), closing dropped pre-PR records to `closed` (`"dropped by the owner"`) after cancelling active queue/model work and clearing pending notes/plan/resume/retry state, gating immediate sibling re-intake via `store.Record.SuppressRepickup` while cleanly reopening unclaimed `PR == 0` `closed` records with empty `Notes` when `AGY` or `repo:<repo>` is re-added later (and resetting `WorkflowView` history/run slices on `closed -> found`). Set [tickets](/modules/tickets.md) back to `draft` pending human verification. Touched: [tickets](/modules/tickets.md), [store](/modules/store.md), [page](/modules/page.md), [orchestrate](/workflows/orchestrate.md), [Running it](/tooling/operations.md).
* **Update**: replaced the `/<Key>/record/<ID>/left` workflow diagram's single `agy-worker sandbox` box with five data-driven dashed subsystem outlines (`WorkflowModule`: `hydrator`, `triager / planner`, `worker`, `validator`, `publisher`) leaving `Approval` and `Merged` as standalone `Human` checkpoints with `wf-mod-active` / `wf-mod-fail` highlighting and non-overlapping column spacing, and added dynamic orthogonal executor-kind border color-coding (`StageKind`: `KindLLM` `"LLM"`, `KindGo` `"Go (0 tok)"`, `KindCLI` `"AI CLI"`, `KindHuman` `"Human"`), header `.wf-legend` counts, module + executor `AriaLabel` / `title` text, clean 3-way merge / no-diff review skip detection, and accessible dark/light `--kind-*` tokens in `internal/page` (`workflow.go`, `page.html`, `page.css`). Touched: [page](/modules/page.md).
* **Update**: scoped modified-concept `verified.at` freshness requirements in `.coderabbit.yaml` (`OKF Knowledge Bundle and Contract Sync` and `okf/**/*.md` path instructions) and [OKF format](/standards/okf-format.md) to concepts whose `status` is `stable` or omitted, matching `scripts/okf` rule `E6` so `draft` and `deprecated` concepts are exempt from updating `verified.at` when automated worker runs leave `verified` untouched. Touched: [OKF format](/standards/okf-format.md).

## 2026-11-17

* **Update**: added ticket and record outcome aggregation (`RecordCounts`,
  `RecordSummary`, `RecordWindow`) to `internal/usage` and rendered the **Tickets
  and records** tables directly above **Pull requests** on `/<Key>/usage` and in
  `agy-orchestrator usage`, reconciling PR-less `closed`/`declined` records 1:1
  with the Work board's `DoneTotal` / Archive count while keeping `Summary.PR` deduplicated PR
  counts unchanged ([usage](/modules/usage.md), [page](/modules/page.md),
  [operations](/tooling/operations.md)).
* **Update**: added `Page.ModelInFlight` (wired to `ModelPool.InFlight`) and `Row.ModelActive` so `Found` and `Triaged` records require active model work (`ModelInFlight`) or live `PlanProgress` (`LiveActive`) alongside `!ModelWaiting` before `Row.DisplayState()` displays `triaging` or `planning`, leaving idle/handoff `Spinning`-only rows labeled `found` or `triaged`. Touched: [page](/modules/page.md).
* **Update**: added persistent `data-disclosure` keys (`done-group`, `pass-errors`) persisted per view in `sessionStorage` and restored across reloads and `refreshLive` DOM swaps, moved 30-second meta refresh on `status` and `record` inside `<noscript>` in favor of adaptive 5-second live (`data-live="1"`) / 30-second idle (`data-idle-refresh="1"`) JS polling without pausing on `summary` focus (`internal/page/page.ts`, `internal/page/page.js`), added honest live display states (`Row.DisplayState`, `Row.DisplayStateClass`, `listDisplayState`) showing `running`/`fixing`/`triaging`/`planning` while active without altering persisted state or `History`, scoped the Work board `Done` drawer to the last 7 days with a `View archive` link, and added the searchable, filterable, paginated `/<Key>/archive` view (`50` per page). Touched: [page](/modules/page.md).
* **Update**: required publishable worker outcomes (`ready_for_pr`/`unreviewed` without failed checks or failed/lost fix rounds) before treating `Published` or `Verified` workflow stages as `settledOK` in `BuildWorkflow` (`internal/page/workflow.go`), deriving the stopped `Agent`, `Checks`, or `Review` stage during `Published` fix-round retry cooldowns while preserving the `adopted PR` / `no worker run` fallback when no worker run exists. Touched: [page](/modules/page.md).
* **Update**: added a zero-dependency server-rendered orchestrator workflow diagram (`WorkflowView`, `WorkflowStage`, `WorkflowCycle`, `BuildWorkflow` in `internal/page/workflow.go`, rendered via `{{define "workflow"}}` in `page.html` and styled with dark/light tokens and `prefers-reduced-motion` guards in `page.css`) exclusively at the top of `/<Key>/record/<ID>/left`, visualizing all 10 declarative stages (`Intake`, `Route`, `Triage`, `Plan`, `Approval`, `Agent`/`Checks`/`Review` inside `agy-worker sandbox`, `Open PR`, `Merged`), four planar non-crossing nested feedback cycle arcs with live/historical loop badges (`replan`, intra-run `check-fix` and `review-fix` scoped to current-attempt worker runs and preserving zero counts from available `RunLeft.Rounds`, and cross-run `PR fix`), current-attempt scoping across owner reset/retry and latest-stage pre-worker stop detection, `skipped` worker states for `Published`/`Merged` records without worker-run evidence, `retrying in <d>` worker captions during retry cooldowns, stage anchors (`#plan`, `#live-*`/`#checks`/`#review`/`#agent-steps`, validated `https` `PRURL`), and unconditional linking from `/<Key>/record/<ID>` to `/<Key>/record/<ID>/left` across all record states. Touched: [page](/modules/page.md).
* **Update**: kept `data-live="1"` automatic refresh active via `Row.live()` and `Row.retryPending()` across status (`hasLiveRow`), record, and `/left` pages whenever a `Queued` or `Published` record has a nonzero `RetryAfter` (including after `RetryCooldown` expires and `RetryIn` becomes empty), stopping once a pass clears `RetryAfter` or changes the record's state. Touched: [page](/modules/page.md).
* **Update**: treated standalone/delta-only `text_delta` stream events as turn-started activity (`sawStep = true`) before discarding them so `RunTurnOpts` never retries pre-turn failures after generated output, checked both `Queue.Pending` and `Queue.Finished` before cooldown redispatch (`step`) and cooling-down retry cancellation (`Cancel`) so waiting finished reports stay attached to `queued` records without pushing a duplicate attempt, and isolated `--queue` in `agy-orchestrator` list/show CLI tests. Touched: [agy](/modules/agy.md), [orchestrate](/workflows/orchestrate.md).
* **Update**: added bounded pre-turn headless `agy` startup retry/backoff (`5s`, `15s`, `45s` via `Runner.Sleep`, clamped to remaining `MaxDuration` and forwarded from `triage.Agy.Sleep`), scrubbed single-line `Envelope.ErrorDetail()` diagnostics in `Run.Problem()` and `triage.extractStructured` (`secretscan` redaction before 160-rune bounding), and orchestrator retry cooldowns (`store.Record.RetryAfter`, `Orchestrator.RetryBackoff` `[30s, 2m]` in `agy-orchestrator serve`, cooldown gating across `task.Failed`, lost queue claims, and `failFix` while preserving `Task.Resume`/`UnverifiedCheckpoint`, closing merged/closed PRs immediately, keeping `queued` `Cancel` active, and clearing `RetryAfter` on manual recovery) surfaced as `retrying in <d>` in `page` and `agy-orchestrator list`/`show`. Touched: [agy](/modules/agy.md), [triage](/modules/planner.md), [store](/modules/store.md), [page](/modules/page.md), [orchestrate](/workflows/orchestrate.md).
* **Update**: surfaced live and completed input, output (including thinking), cache-read token counts, and prompt cache-hit percentages (`CacheRead * 100 / (Input + CacheRead)`) across `task.Progress` (`Usage`, `RoundTokens`, `RoundUsage`) and `task.Result.Usage()`, live `runner` step/turn deltas (`intraUsage`, `runUsage`, `roundTokens`, `roundUsage` with `counterReset` and per-round isolation), `flow.Progress`/`flow.RoundSummary`/`flow.Left` (clamped non-negative), `/left` (`Tokens (in + out)` gauge breakdown, `Input`/`Output`/`Cache reads` columns in `Rounds (1..N)` with Round 2+ isolation and legacy `Tokens` fallback, and finished `Tokens` summary in `How it ended`), cache-hit `(%)` on Record `Runs` and `/usage`, and `agy-orchestrator show` (`describeProgress`, `describeLeft`, `writeRoundsTable`). Touched: [task](/modules/task.md), [run package](/modules/run.md), [flow](/modules/flow.md), [page](/modules/page.md).
* **Update**: added `(*orchestrator.ModelPool).Waiting(id)` to report genuine capacity waits (`!closed && limit > 0 && len(running) >= limit`, not in `inFlight`, and no undrained `results` entry), replaced `page.Page.ModelInFlight` with `ModelWaiting` wired in `(*env).startPage` so unpaused `found`/`triaged` rows spin through intake-to-submit and triage-to-plan handoff windows when pool slots are free while still showing `"waiting for model"` when the pool is full, included `ModelWaiting` in `hasLiveRow`, `(*Page).record`, and `(*Page).left` so 5-second `data-live="1"` polling stays active, and re-armed `startLiveRefresh()` in `page.ts`/`page.js` when `nextMain.dataset.live === "1"`. Touched: [page](/modules/page.md).
* **Update**: addressed CodeRabbit PR review findings on telemetry and disposition handling: aligned `agy-orchestrator show` (`recordReviewStats` and activity gating) with `page.Row.DisplayReviewStats` so lifetime legacy `Total.Reviews` and fallback CLI counts are preserved alongside structured PR stats, saved `NeedsHuman` resolve markers through `saveResolvePublished` so `CountedDispositions` keys persist on disk across retries, handled completed `PlanRound` actions (`Promoted`, `HandedOff`, `Asked`, planned tasks) in `orchestrator` before treating trailing telemetry-write errors as read failures so owner notifications and ready-state transitions are not lost, and documented the run-completion-time windowing contract on `store.Record.AddPRReviewStats`. Touched: [CLI](/modules/cli.md), [flow](/modules/flow.md), [orchestrate](/workflows/orchestrate.md), [store](/modules/store.md), [usage](/modules/usage.md).
* **Correction**: updated `PRReviews` cap in [store](/modules/store.md) from `64` to `200` (`MaxPRReviewEvents`).
* **Update**: tracked separate integer-only CodeRabbit CLI vs GitHub PR review telemetry (`task.ReviewStats`, `task.NormalizeSeverity`, `Thread.ByCodeRabbit`, `Result.ReviewStats`) across `run` (per-fingerprint round tracking of `Accepted`, `Rejected`, and `Escalated` CLI findings excluding Round 2+ untouched drift), `resolve` (linear-time `ParseBotSeverity` and `CollectReviewTelemetry`), `flow` (`PlanRoundWith`, `ObservePR`, `ObservePRWith`, and `Publish` thread dispositions keyed per `<nodeID>:<round>` in `prs/<repo>-<N>.json`), `store` (`Run.ReviewStats`, `Total.ReviewStats`, bounded `PRReviewEvent`s, and `PRReviewHeadSHAs`/`PRReviewThreadIDs`/`PRReviewDispositions` surviving 14-day pruning), `orchestrator` (bounded worker `ReviewStats`, deduplicated PR/publish folding, `Adopt`, and pre-close PR observation), `usage` (`Line.ReviewStats` across 7d/30d and AllTime), and accessible dark/light CSP-clean CodeRabbit Reviews tables in `page` (`/record/<ID>`, `/usage`) and `agy-orchestrator` (`show`, `usage`) while keeping existing headline `Reviews` totals intact. Touched: [task](/modules/task.md), [store](/modules/store.md), [usage](/modules/usage.md), [flow](/modules/flow.md), [page](/modules/page.md), [orchestrate](/workflows/orchestrate.md).
* **Update**: preserved already-produced stage telemetry across `route`, `triage`, and `plan` parser/validation/read-only failures in `triage.Agy`, `triage.Agents`, and `orchestrator` (recording `"failed"` `StageRun` entries on both synchronous and `ModelPool` paths before `stepFailed`), and kept explicit `merged` transition timestamps separate from `Updated` fallbacks across duplicate `Merged` records in `usage.collectPRs` ([triage](/modules/planner.md), [usage](/modules/usage.md)).
* **Update**: captured pre-worker stage telemetry (`route`, `triage`, `plan`, including `/replan` turns) across `triage.Agy` (`res.Envelope` usage, model ID, turns, elapsed duration), `triage.Agents` (completed ADK `UsageMetadata` events), and `models.Ollama` (non-negative token clamping); added `Run.Stage`, `Run.StageName()`, and `Record.LastWorkerRun()` in `store` so stage turns record bounded `store.Run` entries into `Runs` and `Total` (persisted via `changed` without advancing worker `Attempts` or active spend, and keeping `/left`, `show`, and `HasWorkerRun` scoped to `TaskID != ""` worker runs); added per-stage rollups (`ByStage`), `AllTimeByRepo`, and zero-API deduplicated pull request totals and `7d`/`30d` activity (`Summary.PR`, `Window.PR`, `Window.PRByRepo`) to `usage.Of`, `/usage`, and `agy-orchestrator usage`; collapsed Work tab `Done` into a `<details class="done-group">` disclosure with `DoneTotal` count, `latest 20` badge, and compact rows; and hid finished records by default in `agy-orchestrator list` (`--all` to show, matching `usageText` and `operations.md`). Touched: [store](/modules/store.md), [triage](/modules/planner.md), [usage](/modules/usage.md), [page](/modules/page.md), [orchestrate](/workflows/orchestrate.md), [operations](/tooling/operations.md).
* **Update**: failed closed on `prev.MarkerlessConflicts` overflow (>512 entries) in `loadCheckpoint` and retained conflict markers detected across changed and tracked `r.seedMarkerless` paths in `unresolvedConflicts` ([run package](/modules/run.md)).
* **Update**: persisted unresolved binary and markerless merge conflict snapshots across non-publishable checkpoints (`task.Result.MarkerlessConflicts` / `markerless_conflicts`) so resumed `Continue` runs (`task.Resume`) keep blocking until resolved—restoring still-unresolved entries on the direct `Apply` path (`applySeed` -> `r.seedMarkerless`, `unresolvedConflicts`, `prompts().seedConflicts`) as well as carrying unchanged-base markerless conflicts forward on subsequent 3-way seed merges (`carrySeedMarkerless`) and preserving `r.seed.markerlessConflicts` when `finish` restores `r.seed.patch` ([task](/modules/task.md), [run package](/modules/run.md), [run](/workflows/run.md)).

## 2026-11-16

* **Update**: shared the 3-way merge and conflict-resolution pipeline with resumed `Continue` runs (`task.Resume`) whenever `BaseRef` has advanced past the saved checkpoint's `base_sha`: added `gitx.Repo.CommitPatch`, `EnsureCommit`, and `PrepareSeedMerge` so `applySeed` fetches `r.seed.baseSHA`, synthesizes the saved patch commit on its recorded base, 3-way merges onto the current `BaseRef` tip while keeping `HEAD` at that tip, stages pre-chunked Change B / Change A diffs into `/tmp/agy-diff-*`, scans merged/staged paths with `ConflictMarkers` against `r.res.BaseSHA` and `r.seed.baseSHA` (merging saved markers into `prep.Conflicts` and binding `mergeHeadSHA` to `r.seed.baseSHA`), appends `prompts/resume_sync.md` (`CONFLICTS` and `DIFF-MANIFEST`) to `resumeBrief`, and enforces `UnresolvedConflicts` and post-merge `Setup` refresh across rounds, while scanning direct-`Apply` fallbacks with `ConflictMarkers` (`seedConflicts`) so saved conflict markers still gate agent handoff and publishing and preserving `r.seed.baseSHA` on `Result.BaseSHA` if a resumed run aborts before packaging a replacement patch ([gitx](/modules/gitx.md), [run package](/modules/run.md), [worker](/modules/worker.md), [run](/workflows/run.md)).
* **Update**: surfaced live worker round, check, CodeRabbit review, and planning progress in the CLI (`list`, `show`) and web UI (`Work`, `record`, `/left`): unwrapped nested `agy` `step_update` payloads with workspace-relative breadcrumbs, step dedup, and live intra-turn token callbacks; streamed `coderabbit review --agent` NDJSON lines and parsed `Event`s live to `logs/review-<N>.ndjson`; added atomic `progress.json` snapshots in `r.p.Out` (including `out.stage/` during `Resume` runs) and `<state>/plans/<id>.progress.json` snapshots in `triage.Agy`, plus `task.RoundSummary` trajectories; added safe regular-file `Dirs.Progress` (`out.stage` first) and `Dirs.PlanProgress` readers plus full `Left.Rounds` (`1..N`) exposure and plan cleanup in `Dirs.Prune`; rendered budget gauges, `Rounds (1..N)` tables, streamed CodeRabbit findings, active log tails, and 5-second background refresh (`data-live="1"`) across HTML/CSS/TS/JS and CLI output. Touched: [agy](/modules/agy.md), [coderabbit](/modules/coderabbit.md), [task](/modules/task.md), [run package](/modules/run.md), [run](/workflows/run.md), [triage](/modules/planner.md), [flow](/modules/flow.md), [page](/modules/page.md), [operations](/tooling/operations.md).
* **Update**: auto-cancelled `store.Fixing` resolve tasks (`Queue.Cancel`, retaining `CancelPending` and surfacing/retrying errors via `Queue.Pending` while pending or claimed even after moving to `merged` or `closed`) and cleared pending handoffs when `GitHub.State` reports `flow.PRMerged` or `flow.PRClosed` (falling through on transient `State` errors and counting/acking late `queue.Done` reports in `collect` without reopening terminal records), short-circuited `store.Verified` (`KindResolve`) before publishing (moving `flow.ErrPRNotOpen` races to `store.Published`), and guarded `flow.Publish` (`KindResolve`) against merged or closed pull requests with `flow.ErrPRNotOpen` in [orchestrate](/workflows/orchestrate.md), [publish](/workflows/publish.md), [flow](/modules/flow.md), and [store](/modules/store.md).
* **Correction**: read the live target branch tip (`baseRef.target.oid`) rather
  than cached `PullRequest.baseRefOid` in `resolve.Fetch`—since `baseRefOid`
  stays frozen on conflicting pull requests and lags `refs/heads/<base>`,
  causing conflict rounds to merge an outdated parent and wedge `synced_base`—and
  checked `publish.Behind` on `CONFLICTING` pull requests in `flow.PlanRoundWith`
  (treating `403` and `404` as unavailable and retrying transient compare
  errors) so a head that already contains `BaseSHA` clears stale conflict
  timestamps and waits as already synced while GitHub recomputes `mergeable`
  ([resolve package](/modules/resolve.md), [resolve](/workflows/resolve.md),
  [flow](/modules/flow.md), [CLI](/modules/cli.md)).
* **Update**: checked current ticket eligibility via `reread` in `collectModelsPass` before applying `found` or `triaged` model errors as well as successes, closing ineligible records directly without moving them to `waiting` or posting a failure note in [orchestrate](/workflows/orchestrate.md).
* **Update**: extended `collectModelsPass` source-ticket reread validation to successful `triaged` planning results so edited or unqualified tickets are left for `stepTriagedAsync` to requeue or close in [orchestrate](/workflows/orchestrate.md).
* **Correction**: listed every field checked by `ModelPool` stale-result validation (`Title`, `Body`, `Labels`, `Components`, `Repo`, `Repos`, `Kind`, `Risk`, `Discussion`, in-flight status, and `found` source reread) and documented the `triagedRepo` match check in [orchestrate](/workflows/orchestrate.md).
* **Update**: added bounded asynchronous `ModelPool` (`Orchestrator.Pool`, `max_concurrent`/`--concurrency` `1..8` default `3` independent of `--shared-user` worker slots, accepted on all `serve` and `start` runs) for `found` (`Route`+`Triage`) and `triaged` (`GrillPlan`/`Plan`) off the pass loop with `collectModels` snapshot verification, `Wake` triggers, `found`/`triaged` cancellation (`Orchestrator.Cancel` and page **Cancel**), `Row.ModelWaiting` (`"waiting for model"`) display/spinner gating, and clean `Close()` shutdown `Wait()`. Touched: [orchestrate](/workflows/orchestrate.md), [page](/modules/page.md), [operations](/tooling/operations.md), [machine-setup](/tooling/machine-setup.md).
* **Update**: stamped `Task.Issued = o.Now()` in orchestrator `dispatch` for
  each newly queued run and required unresumed `task.Failed` auto-resume to
  observe a fresh saved checkpoint result (`Patch != ""` with `FinishedAt` and
  non-zero `StartedAt` not before `Task.Issued`) before setting
  `Task.Resume: true` ([orchestrate](/workflows/orchestrate.md)).
* **Update**: preserved partial patches, verified review work and approved plans
  across transient `agy` failures and three-tier retries: replaced single
  zero-backoff continuation with a bounded `3`-turn in-round continuation loop
  with `5s`/`15s`/`45s` backoff (clamped to remaining `max_duration`) covering
  `ExitCode != 0`, `Status == "ERROR"` and a first inactivity stall (stopping
  after two consecutive stalls) while logging `prompt-<N>-cont-<K>.txt` and
  `agent-<N>-cont-<K>.*`; checked `pendingSettled` before `len(run.Denied) > 0`
  on `sameTree` review rounds so clean settled turns finish `ready_for_pr` and
  unsettled denied rounds preserve `verifiedPatch`; saved safe `change.patch`
  checkpoints with `PatchVerified` on post-agent `task.KindNew` `task.Failed`
  runs when `HEAD == BaseSHA` and protected paths are untouched (and refused
  unsafe credential/symlink/protected-path diffs); added automatic checkpoint
  resumption on `task.Failed` with a poisoned-patch escape hatch
  (`UnverifiedCheckpoint`, `applySeed` fallback) to avoid repeating unverified
  patch loops; and split manual recovery into three tiers across orchestrator,
  CLI and web page—`Continue` (`--continue`), plan-preserving clean-checkout
  `Retry` (`KeepPlan` + ticket-edit invalidation on in-scope `waiting` records),
  and destructive `Reset` / **Start over** (`--reset`) wiping back to `found`
  ([run](/workflows/run.md), [orchestrate](/workflows/orchestrate.md),
  [run package](/modules/run.md), [store](/modules/store.md),
  [task](/modules/task.md), [flow](/modules/flow.md),
  [page](/modules/page.md), [Running it](/tooling/operations.md)).

## 2026-11-15

* **Update**: converged multi-round CodeRabbit CLI reviews after Round 1:
  added `coderabbit.ReviewOpts` / `Runner.ReviewWith` (keeping `--deep --fresh
  --agent` on Checkout Review #1 while omitting `--fresh` before `--agent` on
  in-checkout follow-ups to reuse CodeRabbit's local checkpoint) plus
  `Finding.IsCritical`, `Finding.IsUnknownSeverity`, and `NormalizedPath`;
  snapshotted reviewed diff digests (`Result.ReviewedFiles`, hashed from exact
  Git paths via `snapshotReviewedTargets` with encoded `diskPath` identity
  retained in each digest value, keyed by `NormalizedPath`, and bounded to
  `512` entries—clearing and keeping the map empty for the rest of the run if
  exceeded so `result.json` stays under `1 MiB` and all findings remain active),
  unresolved fingerprints (`Result.OpenFindings`, discarding restored
  `ReviewedFiles` coverage if `OpenFindings` is absent and cannot be recovered
  from a complete, untruncated review log), and prior bypassed findings
  (`Result.BypassedFindings` via `restoreReviewCheckpoint`) across completed
  reviews, `task.Resume` checkpoints, and PR diff files untouched by the base
  merge (`repo.Changed(ctx, head_sha)` excluding `MergePrep.Conflicts`,
  `pr.threads` paths, and paths changed by the 3-way merge) on prior-reviewed
  base-sync PR rounds (`seedMergeReviewedFiles`, gated by
  `PullRequest.PriorReviewed` from `flow.PlanRoundWith` using `published_head`,
  `clean_merge_head`, or settled GitHub review coverage via
  `resolve.HeadReviewed` for `head_sha`, and only recording `published_head`
  for a clean merge when both prior head coverage existed and the publisher
  independently verified a clean merge while keeping failed `Publish` records
  with pending `Problems` retryable), so unreviewed adopted PRs, unreviewed clean
  merges, and unreviewed manual pushes stay unseeded and Rounds 2+
  deterministically filter brand-new
  non-`critical` drift on unchanged files into `task.Review.Filtered` while
  keeping `critical`, unknown-severity, repo-wide, changed-file and open
  findings active; raised `repoconfig.DefaultMinorThreshold` from `2` to `3`
  (letting `1–2` `minor` stragglers ship without an extra round while keeping
  `3+` `minor` rounds and blocking piggybacks active); and expanded
  `review_feedback.md`'s `"invalid"` rubric to permit declining out-of-scope
  pre-existing behavior and speculative non-security edge cases with cited
  rationale and zero edits ([coderabbit](/modules/coderabbit.md),
  [flow](/modules/flow.md), [repoconfig](/modules/repoconfig.md),
  [run package](/modules/run.md), [task](/modules/task.md),
  [run](/workflows/run.md), [Code review](/tooling/code-review.md),
  [Running it](/tooling/operations.md)).

* **Update**: staged bounded (`<= 8 MiB`, `4 MiB` head + middle omission notice +
  `4 MiB` tail), credential-withheld (`secretscan.Found` whole-text withholding
  behind rule-name placeholders after full-stream overlapping `1 MiB` chunk
  scans prior to middle truncation), FIFO-safe (`os.OpenRoot` + `O_NONBLOCK`
  regular-file verification in both local staging and checkpoint loading), and
  randomly fenced raw local setup/check logs, resumed checkpoint logs (with
  `logs/seed-check.log` preserved beside `logs/seed.json` across `Resume`), and
  full `KindResolve` CI check outputs (`CheckRun.text` fetched with existing
  read-only GraphQL permissions and fitted shortest-first against
  `queue.EncodeItem` within `queue.MaxItem` `256 KiB` ahead of `Summary`, staged
  into `<logDir>/check-<id>.log`
  when overflowing inline caps) inside a task-scoped read-only `/tmp/agy-logs-*`
  directory (`run.MakeLogDir`, macOS `/tmp` `<->` `/private/tmp` aliases in
  `agy.SlotSettings`, explicit read/search permission in
  `read_scope_readonly.md`, and embedded `resume_staged_log.md` /
  `check_staged_log.md` prompt instructions) ([agy](/modules/agy.md), [flow](/modules/flow.md),
  [queue](/modules/queue.md), [resolve package](/modules/resolve.md),
  [run package](/modules/run.md),
  [task](/modules/task.md), [worker](/modules/worker.md),
  [Security](/standards/security.md), [resolve](/workflows/resolve.md),
  [run](/workflows/run.md)).

* **Correction**: documented `publish.Behind`'s compare `status` `"behind"` and
  `"diverged"` fallbacks when `behind_by` is zero in
  [publish package](/modules/publish.md) and [resolve](/workflows/resolve.md).
* **Update**: recorded the pushed merge commit as `synced_head` in `flow` sync
  records, retained `headSHA`'s `ConflictMarkerSizes` in `gitx.MergePrep`
  so incoming or post-merge `.gitattributes` changes cannot hide unresolved
  custom-width conflict markers, rechecked `hasCompleteMergeBase` after the
  final fetch in `publish.Push` to reject shallow source histories, and moved
  markerless-conflict feedback instructions into
  `internal/run/prompts/markerless_conflict_report.md`
  ([flow](/modules/flow.md), [resolve](/workflows/resolve.md),
  [gitx](/modules/gitx.md), [publish package](/modules/publish.md),
  [run](/workflows/run.md), [run package](/modules/run.md)).
* **Update**: synced conflicting and behind-base pull requests through verified
  2-parent merge commits and semantic harmonization: settled `CONFLICTING` pull
  requests (`10m` cooldown / `30m` cap, bundling pending threads and failing
  checks) and gated non-conflicting behind-base syncs (`publish.Behind` via
  GitHub's compare API) to draft promotion (preserving `Unlabel` when an owner
  review lifts the cap label), active fix rounds, `APPROVED` pull
  requests, unedited `/sync` comments (`updatedAt == createdAt`) and
  `agy-worker resolve --sync`; separated pure
  upstream base syncs (`Agy-Sync:` via `publish.SyncMessage`) from `max_rounds`
  while persisting monotonic `round_seq` / `round_seq_head` numbering in
  `prs/<repo>-<N>.json` alongside parsed trailer sequence values and tracking
  `(head_sha, base_sha)` failure budgets on pure base syncs and
  `head_sha` failure budgets on thread/check fix rounds; added deterministic
  3-way merge prep, progressive merge-base deepening past shallow boundaries
  (rejecting incomplete shallow history when no remote URL can complete it),
  protected-path 3-way verification (including moved-aside `~` file/directory
  collisions) and pre-chunked `<= 40 KiB` unified diffs
  (`gitx.PrepareMerge`, withholding file diffs or chunks matching credential
  rules and escaping control characters in rendered paths) staged in a
  task-scoped
  symlink-resolved read-only `/tmp/agy-diff-*` directory (`agy.SlotSettings`
  with explicit `write_file` deny); ran full `agy` harmonization turns,
  `UnresolvedConflicts` checks across text markers and verified-descriptor
  markerless/binary conflicts, post-merge `Setup` refreshes (`refreshMergeSetup`),
  mandatory repository `Checks`, pre- and post-check `CleanTreeSHA` matching with
  single-snapshot `PatchWithTree` clean-merge verification
  and publisher-verified reviewed Gate A review fast-paths (`Pushed.CleanMerge`)
  vs `--base-commit <pr.base_sha>` CodeRabbit CLI reviews, 2-parent credential
  baseline scans (`secretscan.AddedAll`), and fast-forward 2-parent merge commits
  (`parents: [head_sha, base_sha]`) in `publish.Push`
  ([resolve](/workflows/resolve.md), [resolve package](/modules/resolve.md),
  [run](/workflows/run.md), [run package](/modules/run.md),
  [gitx](/modules/gitx.md), [agy](/modules/agy.md),
  [worker](/modules/worker.md), [task](/modules/task.md),
  [publish](/workflows/publish.md), [publish package](/modules/publish.md),
  [secretscan](/modules/secretscan.md), [flow](/modules/flow.md),
  [orchestrate](/workflows/orchestrate.md), [CLI](/modules/cli.md),
  [Running it](/tooling/operations.md), [Security](/standards/security.md)).

## 2026-11-14

* **Correction**: distinguished exhausted `max_check_fixes` outcomes in
  [Security](/standards/security.md): persistent symlink findings end the run as
  `needs_human` and write `change.patch` for inspection, whereas persistent
  credential findings end the run as `needs_human` without writing
  `change.patch`.
* **Update**: moved the static report headings and repair instructions in
  `symlinkFeedback` and `secretFeedback` into embedded Markdown templates
  (`symlink_report.md`, `symlink_feedback.md`, `secret_report.md`,
  `secret_feedback.md`) under `internal/run/prompts/`
  ([run](/workflows/run.md), [run package](/modules/run.md)).
* **Update**: iterated local `symlinks` and `secretscan` findings through
  `max_check_fixes` in `internal/run` (feeding fenced symlink paths or
  `path (rule)` findings back into the same `agy` conversation before CodeRabbit
  CLI runs or `change.patch` is written, halting without `change.patch` only if
  credential findings remain once `max_check_fixes` is exhausted, and adding a
  repo-agnostic rule in `prompts/rules.md` against literal credentials in files),
  and gated the status and record pages' **Continue** button (`Row.Continuable` /
  `Page.CanContinue` wired to `Orchestrator.CanContinue`) on an actual resumable
  `change.patch` matching the current repository and ticket scope
  ([run](/workflows/run.md), [run package](/modules/run.md),
  [orchestrate](/workflows/orchestrate.md), [page](/modules/page.md),
  [Security](/standards/security.md)).
* **Update**: preserved the effective `1`-review cap (`max_reviews: 1`) when
  migrating a legacy `budget.max_fix_rounds: 0` override through the Setup repo
  form, tracked `Decision.OwnerActivityAt` independently of `Record.CountedAt`
  (storing each counted run's clamped `Run.Tokens` so an owner reply arriving
  during a fix run removes pre-reply spend while retaining newer run usage),
  listed declined blocking CodeRabbit CLI findings in `publish.Body` instead of
  claiming zero blocking findings, and removed the blanket `make`/formatter ban
  from `prompts/command_scope.md` so allowed commands take precedence
  ([page](/modules/page.md), [store](/modules/store.md),
  [orchestrate](/workflows/orchestrate.md),
  [publish package](/modules/publish.md), [run package](/modules/run.md)).

* **Update**: failed `routeRepoConfigs` closed when `github-app.json` or
  `orchestrator.json` cannot be read or parsed, rechecked `cur.Owner` under the
  `github-login` lock in `saveToken` and `saveDeviceLogin`, announced
  asynchronous Setup save failures via `role="alert"` and a visible inline error
  beside the rolled-back control, and documented fine-grained personal access
  tokens' read-only access to public repositories in
  [githubauth](/modules/githubauth.md) ([orchestrate](/workflows/orchestrate.md),
  [githubauth](/modules/githubauth.md), [page](/modules/page.md)).

* **Update**: rechecked `github-app.json` under the `github-login` lock before
  saving completed device-flow and personal-access-token logins so concurrent
  `auth_mode` switches are not overwritten, matched explicit `repo:` Jira labels
  against all configured repositories (`KnownRepos`) in `token` mode while
  keeping active-set narrowing for components and `RepoGuide`, guarded
  `inferRepo` against clobbering concurrent `setup` or `checks` edits (and
  applied `WithDefaults` on empty-repository re-inference), clarified `Star`'s
  first-time GitHub inference in [page](/modules/page.md), and preserved unsaved
  Jira and Teams fields when toggling their panel switches on Setup
  ([githubauth](/modules/githubauth.md), [tickets](/modules/tickets.md),
  [orchestrate](/workflows/orchestrate.md), [repoconfig](/modules/repoconfig.md),
  [page](/modules/page.md)).

* **Correction**: restored eager concurrent `ResolveInstalled` toolchain
  inference during `syncRepos` in `app` mode while keeping bare-shell sync in
  `token` mode (inferring `setup` and `checks` when a bare shell is starred,
  enabled for GitHub issues, configured, or loaded for a task, schedule or
  command), scoped `doctor` reachability skipping, `RouteRepos` filtering and
  `tickets.Jira.Repos` narrowing strictly to `token` mode (removing the `> 8`
  repository threshold), removed the unavailable `Checks` permission from
  `doctor`'s fine-grained token guidance while noting unread Check Runs, cleared
  saved logins and `RepoCache` under the `github-login` lock with rollback on
  `auth_mode` switches, synced repositories after CLI `login` in `token` mode,
  set `custom_base` whenever repository settings are saved on Setup, preserved
  persisted `auth_mode` and reverted the switch on refused `FormMode` toggles,
  rejected secret-shaped `owner` values before reading tokens, documented
  `repo sync [--refresh]` in the runbook, and noted opt-in `token` mode in
  orientation ([repoconfig](/modules/repoconfig.md), [doctor](/modules/doctor.md),
  [orchestrate](/workflows/orchestrate.md), [app](/modules/app.md),
  [githubauth](/modules/githubauth.md), [page](/modules/page.md),
  [Machine setup](/tooling/machine-setup.md), [Running it](/tooling/operations.md),
  [Security](/standards/security.md), [What this is](/orientation/what-this-is.md),
  [How work flows](/orientation/how-work-flows.md)).

## 2026-11-13

* **Update**: aligned split-user `Remote.Finish` review-log selection with
  publishing by scanning rounds from newest to oldest for the first non-empty
  `Review.Log` (preserving the review log across unchanged-tree settlement
  rounds), moved `readScopeRule` and `commandScopeRule` prose into embedded
  Markdown templates under `internal/run/prompts/`, refreshed bypassed finding
  severity and blocking status when a recurring finding's severity rises while
  preserving any prior `Blocking` value, and routed approved ticket or plan
  conflicts in `prompts/review_feedback.md` to `needs_person` rather than
  `invalid` ([queue](/modules/queue.md), [publish](/workflows/publish.md),
  [run package](/modules/run.md), [run](/workflows/run.md)).
* **Update**: decoupled repository check-repair turns (`budget.max_check_fixes`,
  default `5`, `0..10`, reset to `0` on each new CodeRabbit CLI review-fix cycle
  while preserving legacy `max_fix_rounds` fallback) from CodeRabbit CLI
  review-and-fix cycles (`budget.max_reviews`, default `10`, `1..15`), invoked
  local CodeRabbit CLI reviews with `--deep --fresh --agent --base-commit
  <baseSHA> --include-untracked`, raised autonomous pull-request rounds
  (`app.Config.MaxRounds`, default `10`, `1..15`, configurable via `app set
  --max-rounds` and the Setup page) and scaled coupled ceilings (`budget.max_tokens`
  `10,000..75,000,000` default `7,500,000`, `budget.max_duration` default `3h`
  `10m..12h`, `spend.max_tokens` default `75,000,000` `10,000..300,000,000`, and
  `spend.max_reviews` default `60` `1..200`, exposed via `repo set` and the Setup
  page) while resetting active `Record.Tokens` and `Record.Reviews` on any new
  owner review or reply on an open pull request (`Decision.OwnerActivityAt`),
  added `budget.minor_threshold` (default `2`, `0..10`) with `minor`
  piggybacking, adversarial per-finding CLI triage (`fixed`, `invalid`,
  `needs_person` in `Report.Findings` via `prompts/review_feedback.md`),
  unchanged-tree settlement on declined findings, and a `>3`-occurrence
  per-finding circuit breaker (`Result.BypassedFindings`, holding pull requests
  as drafts with a defused summary on bypassed blocking findings or finishing
  `needs_human` when `no_pr`), and added checkout-only read/search and
  single-command prompt rules, surgical worker-staged `readOnlyDirs` in
  `SlotSettings` / `run.Options`, and one bounded `--conversation` soft-denial
  recovery turn (`prompts/denial_recovery.md`) when headless `agy` exits `0`
  without structured output after auto-denying a tool
  ([repoconfig](/modules/repoconfig.md), [task](/modules/task.md),
  [coderabbit](/modules/coderabbit.md), [agy](/modules/agy.md),
  [run package](/modules/run.md), [worker](/modules/worker.md),
  [app](/modules/app.md), [resolve package](/modules/resolve.md),
  [store](/modules/store.md), [publish package](/modules/publish.md),
  [flow](/modules/flow.md), [page](/modules/page.md),
  [run](/workflows/run.md), [publish](/workflows/publish.md),
  [resolve](/workflows/resolve.md), [orchestrate](/workflows/orchestrate.md),
  [Running it](/tooling/operations.md),
  [Machine setup](/tooling/machine-setup.md),
  [Code review](/tooling/code-review.md),
  [Security](/standards/security.md),
  [Glossary](/orientation/glossary.md),
  [How work flows](/orientation/how-work-flows.md)).

* **Correction**: omitting the `Workflows` permission prevents logins and tokens
  from modifying `.github/workflows` files on GitHub, not scripts those
  workflows invoke (such as `package.json` scripts unless covered by
  `protected_paths`) ([Machine setup](/tooling/machine-setup.md),
  [Security](/standards/security.md), [githubapp](/modules/githubapp.md)).

* **Update**: `githubapp.Client` refuses redirects to non-`https` non-loopback
  targets, `configSecrets` refreshes `app.SecretPaths` per task for Seatbelt,
  `logout` requires the `github-login` renewal lock before removing the login,
  `InspectRepo` treats `/contents` `404` as an empty repository only when GitHub
  reports the repository is empty (preserving stored toolchains on missing refs),
  `custom_base` marks explicitly saved base branches as set up, and Setup page
  toggle/inference reconciliation preserves in-flight optimistic toggle state
  ([githubapp](/modules/githubapp.md), [repoconfig](/modules/repoconfig.md),
  [page](/modules/page.md), [Security](/standards/security.md)).

* **Update**: `RouteRepos` restricts unlabelled ticket routing to active,
  starred, configured or scheduled repositories in `token` mode and when more
  than eight repositories are synced, `serve` reloads `github-app.json` per
  pass across `sources` and `githubFlows`, `SecretPaths` and `logout` cover
  `RepoCachePathFor`, `whoami` validates auth-mode compatibility, `snapshotLogin`
  and `RepoCache.Load` check regular-file permissions before reading, and
  validation errors in `app`, `app set` and `init` avoid echoing supplied
  inputs ([Security](/standards/security.md), [app](/modules/app.md),
  [orchestrate](/workflows/orchestrate.md),
  [repoconfig](/modules/repoconfig.md), [doctor](/modules/doctor.md),
  [page](/modules/page.md)).

* **Update**: `RepoCache` keys cached repository listings by owner, API and a
  SHA-256 token digest (with distinct cache files for custom login paths), token
  saves hold the `github-login` lock across cache clearing and rollback (and
  sync repositories when saved from the Setup page), `sources`, `doctor` and
  `agy-rules` resolve repository entries from a single pass snapshot without
  inferring or saving checks, and Setup page background toggles serialize
  per-form requests, track row ownership by repository name across inference,
  keep keyboard focus on star reorder and surface refusal banners on rollback
  ([app](/modules/app.md), [githubauth](/modules/githubauth.md),
  [doctor](/modules/doctor.md), [page](/modules/page.md),
  [repoconfig](/modules/repoconfig.md), [Machine setup](/tooling/machine-setup.md)).

* **Update**: `agy-orchestrator repo infer NAME` and an **Infer toolchain**
  button (`/<key>/setup/infer`) inside each repository's **Its settings** on the
  Setup page re-inspect the repository's root files on GitHub at its base branch
  and replace its `setup` and `checks` in `orchestrator.json` while keeping
  every other setting, updating the row, **agy's rules** and the banner in place
  without reloading ([page](/modules/page.md),
  [repoconfig](/modules/repoconfig.md), [Running it](/tooling/operations.md)).

* **Update**: the Setup page's **Repos** panel replaces the **Show all** toggle
  and submit-only search with segmented **Set up**, **Starred**
  (`?repos=starred`) and **All** (`?repos=all`) view pills, debounced (`150ms`)
  live client-side search scoped to the active view while typing (`#repo-q`),
  and background `fetch` starring and toggle switches (`setup/star`,
  `setup/tickets`, `setup/coderabbit` and `setup/schedule-on` returning `204 No
  Content` for `X-Requested-With: fetch`, plus in-place panel updates for
  panel-level `role="switch"` toggles and panel-anchored scroll restoration on
  form submits) so starring or checking any switch updates without reloading or
  jumping scroll position ([page](/modules/page.md)).
* **Correction**: each pass built a ticket source for every repository through
  the loader that infers checks, so the lazy inference ran for every synced
  repository on every pass, and a stop waited on it. Ticket sources and the
  repo list now read the entry alone (`locateRepo`), and only a task, a
  schedule or a command infers ([repoconfig](/modules/repoconfig.md)).
* **Update**: the Setup page's **Repos** panel hides the repositories that
  aren't set up, those a sync added and nobody has turned on, starred or set,
  and counts them behind a **Show all** link, since a token can reach
  thousands. A search box finds repos by name or clone URL among those shown,
  and a **Star** on each row, saved as `starred` in its entry, keeps a repo
  first and in sight ([Page](/modules/page.md),
  [repoconfig](/modules/repoconfig.md)).
* **Update**: preserved the existing checkpoint in `<state>/<task>/out`
  (`Result.KeptCheckpoint`, reporting `Done.KeepOutputs` from `worker`) and
  recorded the failed attempt's result at `<state>/<task>/last-result.json` when
  a resumed run fails before `BaseSHA` is set and its saved patch contains binary
  hunks that cannot be verified without the base commit, while keeping normal
  stage commits for seed patches established safe or proven unsafe
  ([task](/modules/task.md), [run package](/modules/run.md),
  [worker](/modules/worker.md), [run](/workflows/run.md)).
* **Update**: hardened checkpoint continuation (`task.Resume`) across git
  inspection, non-blocking descriptor opens, seed credential scanning, and
  remote worker output preservation: added `gitx.Repo.InspectPatch` to stage a
  resumed patch into a temporary `GIT_INDEX_FILE` rooted at `base` so
  `.gitignore`-matched symlinks, protected paths and added credentials are
  validated without touching `Setup` outputs in `WorkTree`; updated
  `internal/run` checkpoint loading (`openVerifiedRegular`) to open files with
  `O_RDONLY|O_NONBLOCK` and verify both `got.Mode().IsRegular()` and
  `os.SameFile(info, got)` before reading; validated `r.seed.patch`
  (`ensureSeedVerdict` with a fail-closed git-diff parser and
  `secretscan.Added` on early clone/setup failures) before restoring
  `change.patch` or `logs/seed.json` on non-publishable runs, withholding unsafe
  or credential-bearing patches while reporting only matching rule names; and
  added `Done.KeepOutputs` across `worker`, `queue` (`Dir`, `Server`, `Remote`)
  and `Orchestrator.count` so a resumed task that ends without a replacement
  checkpoint preserves `<outputs>/<task>/out/` on the orchestrator without
  double-counting its prior result
  ([gitx](/modules/gitx.md), [run package](/modules/run.md),
  [worker](/modules/worker.md), [queue](/modules/queue.md),
  [run](/workflows/run.md), [orchestrate](/workflows/orchestrate.md)).

## 2026-11-12

* **Update**: token mode takes a fine-grained token on **All repositories**,
  which GitHub doesn't cap at 50 as it does selected ones: discovery lists
  every page, with no cap, and caches the list beside the login,
  so later syncs ask GitHub nothing. A new token drops the cache, and
  `repo sync --refresh` lists again; a sync may run 15 minutes. This replaces
  the earlier stop at 1,000. A sync no longer infers each new repository's
  setup and checks, which took one or two GitHub calls apiece: it writes the
  listing's clone URL and base branch, and loading a repository with neither
  setup nor checks infers and saves them, the first time it is needed
  ([App](/modules/app.md), [Machine setup](/tooling/machine-setup.md)).
* **Update**: the Setup page's **Generate a token on GitHub** link fills in
  GitHub's fine-grained token form with the name, a 90-day expiry and the
  permissions token mode needs; the resource owner and repositories stay the
  owner's choice ([Machine setup](/tooling/machine-setup.md)).
* **Update**: GitHub personal access token (`auth_mode: "token"`) authentication
  alongside the GitHub App device flow (`auth_mode: "app"`), with a
  **Personal access token** switch on the Setup page's **GitHub** panel and CLI
  support across `init --token`, `app set --mode app|token` and `login --token`
  ([app](/modules/app.md), [githubauth](/modules/githubauth.md),
  [doctor](/modules/doctor.md), [page](/modules/page.md),
  [publish](/workflows/publish.md), [Security](/standards/security.md),
  [Machine setup](/tooling/machine-setup.md),
  [Running it](/tooling/operations.md)).
  - `githubauth.App.VerifyToken` requires a fine-grained personal access token
    (`github_pat_...`), validates it against `/user`, and stores a non-expiring
    `Tokens{Login, ID, Access}` in the mode `0600` login file under the renewal
    lock (`Source.Replace`).
  - In `token` mode, `client_id` is not required, `commit_author` defaults to
    `owner`, `Session.Bot` returns an empty `publish.Account{}` without calling
    `/user/installations`, `flow.authorship` authors commits as the owner
    without a bot `Co-authored-by` line, `doctor` warns that permissions are
    not checked in personal access token mode without querying
    `/user/installations`, and `Session.InstalledRepos` discovers
    repositories through `/user/repos` instead of the App's installations,
    so a token with **Only select repositories** scopes discovery as an App
    installation does; past 1,000 the error says to make one.
  - Switching the Setup page from `token` back to `app` mode asks for the
    App's client ID when none is saved, and in `token` mode a saved login
    that isn't a fine-grained personal access token shows as not logged in,
    with why, instead of as a saved token.
  - In `app` mode, `Session.Client` refuses a saved fine-grained personal
    access token, since only a login through the App is limited to the
    App's permissions, and the Setup page asks to log in again; a GitHub
    save that fails after the token was verified puts the previous login
    back, and says so if it can't.
* **Update**: raised the default task token budget (`DefaultMaxTokens` /
  `budget.max_tokens`) from `2,000,000` to `7,500,000` and the per-ticket spend
  cap (`DefaultSpendTokens` / `budget.max_tokens` validation ceiling) from
  `10,000,000` to `37,500,000`, changed `internal/run` conversation usage
  accounting (`convUsage`) to charge non-negative per-turn token deltas on
  resumed `--conversation` turns (`num_turns > 1`) instead of double-counting
  cumulative conversation totals across fix rounds and mid-turn continuations,
  and added checkpoint continuation (`Continue` on the page via
  `POST /<key>/record/<id>/continue` and `agy-orchestrator retry --id <ID>
  --continue` on the CLI) so a stopped `waiting` record with a regular,
  non-empty `change.patch` matching its repository and ticket scope
  (`Result.MatchesScope` / `flow.Dirs.HasPatch`, opened non-blocking via
  `O_NONBLOCK` and keeping `rec.Task` across transient `HasPatch` errors in
  `resumePlanned`) rereads and revalidates its
  ticket (including its full normalized repository list) before queuing, stages
  resumed outputs in `out.stage` so `<state>/<task>/out` stays durable until a
  replacement checkpoint commits, and resumes from its saved edits
  (`gitx.Repo.Apply` after setup and protected-path snapshotting, preserving
  `seed.json` with allowlisted `source` labels and `change.patch` whenever a
  resumed run ends non-publishably without a new patch) and its approved `Plan`
  and `Discussion` in a fresh Round 1 conversation (`prompts/resume_brief.md`)
  with a fenced `LAST-REPORT` summary
  ([repoconfig](/modules/repoconfig.md), [task](/modules/task.md),
  [gitx](/modules/gitx.md), [run package](/modules/run.md),
  [worker](/modules/worker.md), [flow](/modules/flow.md),
  [page](/modules/page.md), [run](/workflows/run.md),
  [orchestrate](/workflows/orchestrate.md),
  [Running it](/tooling/operations.md)).
* **Correction**: scoped the `SlotSettings` (`--settings`) isolation statement
  in [agy](/modules/agy.md) to `agy`'s own tool calls, clarifying that setup
  and check commands run by the worker are not covered by those settings.
* **Update**: acquired and held `task-<id>` without waiting (`lock.Acquire`)
  around each task directory removal during `Worker.Serve` startup checkout
  cleanup (`clearCheckoutsIn`), skipping any task whose lock is held by a
  concurrent `agy-worker run` ([worker](/modules/worker.md),
  [lock](/modules/lock.md)).
* **Update**: replaced the global machine-wide `agent` lock with bounded,
  isolated worker execution slots (`slot-1` .. `slot-8`, default `3`,
  configured via `"max_concurrent"` in `orchestrator.json` and `--concurrency`
  on `agy-orchestrator serve`/`start --shared-user` and `agy-worker serve`) and
  lockless read-only `triage.Agy` checkouts under `<state>/plans/<tmp>/work`:
  added `lock.AcquireWait` (serializing concurrent `gitx.Copies.Clone` bare-copy
  fetches) and `lock.AcquireSlot` (`agent-1` .. `agent-<N>`), session-scoped
  `agy` `--settings` isolation (`Runner.Settings`, `ReadOnlySettings()`, and
  `SlotSettings` denying `mcp(*)`, sibling-slot `read_file`/`write_file`,
  `read_file(<state>/plans/)`, and `write_file(<state>/)` while keeping a single
  top-level `write_file(<work>/)` rule in `settings.json`), slot-private schemas
  (`<state>/schemas/slot-<slot>-*.json`), Seatbelt `sandbox_checks` slot
  denials, startup cleanup of crashed `work/slot-*` checkouts, a concurrent
  `Worker.Serve` pool with deferred lost-claim `Requeue` while sibling claims
  are active, `queue.Dir.Lock` in `agy-worker serve` with `maxConns = 16` over
  the worker Unix socket, and `Orchestrator.step` deferral on `lock.ErrBusy`
  ([lock](/modules/lock.md), [gitx](/modules/gitx.md), [agy](/modules/agy.md),
  [triage](/modules/planner.md), [worker](/modules/worker.md),
  [queue](/modules/queue.md), [seatbelt](/modules/seatbelt.md),
  [CLI](/modules/cli.md), [orchestrate](/workflows/orchestrate.md),
  [run](/workflows/run.md), [Security](/standards/security.md),
  [Machine setup](/tooling/machine-setup.md),
  [Running it](/tooling/operations.md)).
* **Update**: constrained the Record page's two-column `.split > div` grid
  (`grid-template-columns: minmax(0, 1fr); min-width: 0`) and `Runs` table
  sizing (`table.runs` column minimums on `Model` and `Outcome` with
  `white-space: nowrap` on headers and numeric/timestamp cells inside
  horizontally scrollable `.tablebox`) so wide tables and `<pre>` blocks never
  overflow underneath `History`, animated `.glyph.spinning` (with `in progress`
  status text on both Work rows and the Record header) during unpaused
  orchestrator steps (`found`, `triaged`, `planned`, `verified`) as well as
  claimed worker tasks (which keep spinning while finishing across a pause)
  while keeping paused orchestrator steps, queued-in-line tasks, `approval`,
  `waiting`, and finished states static, and made row titles clickable alongside
  ticket keys (`a.record-link`) with a **View plan** link (`/record/<ID>#plan`)
  on `approval` rows jumping to `#plan` on the Record page
  ([page](/modules/page.md)).
* **Update**: replaced headless `agy`'s static `--print-timeout` wall-clock
  cutoff and buffered `json` output with streamed NDJSON (`--output-format
  stream-json --print-timeout 0s`), a sliding inactivity timeout
  (`Runner.Timeout` / `budget.agent_timeout`, `20m` default) paired with hard
  per-turn wall-clock ceilings (`Runner.MaxDuration` / `budget.max_duration`,
  `2h` default on worker runs and `3 * timeout` on `triage.Agy`), live scrubbed
  step breadcrumbs across worker runs (`logs/agent-<N>.steps.log`, `agent_log`
  on `task.Round`) and `triage.Agy` passes (`<state>/plans/<id>-<stage>.steps.log`,
  withholding any credential-bearing breadcrumb line as `[credential withheld]`
  via [secretscan](/modules/secretscan.md)),
  headless MCP denial hardening (`mcp(*)` in `permissions.deny` and prompt rules
  forbidding MCP tools), one bounded in-round `--conversation` continuation
  (embedded from `internal/run/prompts/continuation.md`) on transient mid-turn
  stream exits, pre-turn and mid-turn `max_duration` stops that package any safe
  patch as `needs_human`, and scrubbed agent step trails in `queue` reports,
  `flow.Dirs.Left`, `agy-orchestrator show`, and the orchestrator page
  ([agy](/modules/agy.md), [doctor](/modules/doctor.md),
  [triage](/modules/planner.md), [task](/modules/task.md),
  [repoconfig](/modules/repoconfig.md), [run package](/modules/run.md),
  [run](/workflows/run.md), [flow](/modules/flow.md), [page](/modules/page.md),
  [queue](/modules/queue.md), [Security](/standards/security.md),
  [Machine setup](/tooling/machine-setup.md),
  [Running it](/tooling/operations.md)).
* **Update**: queued closing pull request milestone comments (`notePRMerged` and
  `notePRClosed`) on both GitHub Issue and Jira tickets when an active
  (`published` or `waiting`) pull request transitions to `merged` or `closed`
  (`"The agent's pull request <URL> merged."` and `"The agent's pull request
  <URL> closed without merging."`, with URL-less fallbacks, reserving a terminal
  slot in `Notes` beyond `maxPendingNotes` so a full pending queue never drops
  the closing comment, leaving `dropped`, scheduled, and standalone `github-pr`
  records silent, and draining pending `Notes` across later passes when a ticket
  source fails transiently), and registered the new leads (stripping zero-width
  spaces from defused keywords) in `agentTicketLeads` / `isAgentTicketLead`
  ([orchestrate](/workflows/orchestrate.md)).
* **Update**: added a light mode palette and top-bar sun/moon
  theme toggle to the orchestrator page ([page](/modules/page.md)).
  - `page.html` and `page.css` declare `<meta name="color-scheme" content="dark
    light">`, keep the dark palette on `:root` and
    `html[data-theme="dark"]`, and apply light surfaces, high-contrast
    text, WCAG-compliant `--brand-ink` (including active manual Jira project
    switches and their `.chip-remove` halves) and status tokens, and a subtle
    sticky banner shadow on `html[data-theme="light"]` and under `@media
    (prefers-color-scheme: light)` when `html:not([data-theme="dark"])`.
  - `page.html`, `page.go`, `page.ts`, and `page.js` add `#i-sun` and `#i-moon`
    sprite symbols and an accessible `<button type="button" class="quiet
    theme-toggle">` (`aria-label="Light mode"`, `aria-pressed`) across all
    top-bar views, reading and persisting `"dark"` or `"light"` under
    `"agy-page-theme"` in `localStorage` with fallback to
    `window.matchMedia("(prefers-color-scheme: light)")`.
* **Correction**: under `Only this machine, and only its link`,
  [page](/modules/page.md) still said `Content-Security-Policy` forbade scripts
  and let in only the page's style by its hash; it lets in both the page's own
  stylesheet and its own script by their SHA-256 hashes, matching the rest of
  [page](/modules/page.md) and [Security](/standards/security.md).

## 2026-11-11

* **Update**: added sparse pull request milestone comments on tickets when a
  pull request opens (skipping duplicate open notes on GitHub Issues where
  `GitHub.Link` already posts one, and combining open + waiting into one note
  when an unreviewed pull request opens straight into `waiting`), goes ready for
  review, or pauses in `waiting` (`needs-human`), preserved undelivered ticket
  notes in a bounded FIFO queue (`Notes` with `NoteAttempts`) delivered
  independently of `HandOff` (`PostAttempts`) and recorded give-ups via `Remark`
  without clobbering `rec.Reason`, kept validated `github.com` pull request URLs
  (`IsPullURL`) intact in `publish.TicketNote` leads while scrubbing worker
  reasons via `publish.Scrub` before truncation, and marked validated pull
  request URLs outside fenced code blocks with ADF `"link"` marks in
  `Jira.Comment` so links are clickable in Jira Cloud
  ([orchestrate](/workflows/orchestrate.md), [tickets](/modules/tickets.md),
  [store](/modules/store.md), [publish package](/modules/publish.md),
  [flow](/modules/flow.md)).

* **Update**: defaulted `NODE_USE_SYSTEM_CA=1` in `coderabbit.Runner` so the
  CodeRabbit CLI's Bun/Node runtime trusts the system's root certificate store
  (such as macOS's `System.keychain` behind enterprise TLS inspection) without
  requiring an exported PEM bundle, passed TLS root certificate variables
  (`NODE_USE_SYSTEM_CA`, `NODE_EXTRA_CA_CERTS`, `SSL_CERT_FILE`,
  `SSL_CERT_DIR`, `REQUESTS_CA_BUNDLE`, `CURL_CA_BUNDLE`, resolving relative CA
  paths against the invoking working directory) through `proc.CleanEnv` and
  `start`'s `launchd` job environment while keeping `OPENSSL_CONF` dropped,
  hardened Setup's Jira project previews and saves with per-request preview IDs,
  separate preview removal forms synced by `page.js`, atomic manual-project
  removals, transactional token/cache/config rollback on save failures, and site
  checks under the config lock, and enforced `E8` skill-boundary and symlink
  checks across all bundle files, single-document `E1` YAML frontmatter parsing,
  NUL-delimited Git path parsing, scrubbed process-group Git execution, and `E7`
  reference-style link checks in `scripts/okf`
  ([coderabbit](/modules/coderabbit.md), [proc](/modules/proc.md),
  [launchd](/modules/launchd.md), [page](/modules/page.md),
  [Machine setup](/tooling/machine-setup.md),
  [Running it](/tooling/operations.md),
  [OKF conformance](/tooling/okf-conformance.md),
  [Agent skills](/tooling/skills.md)).

* **Update**: required owner approval for all planned work by default (removing
  `approval.required` so `serve --shared-user` and `models`
  both always require `/approve` unless matched by `approval.skip`), surfaced `Open
  questions: none (0 open questions).` at the top of `PlanNote` and the record
  page's Plan panel when `GrillPlan` finds zero open questions, and documented
  running `make ci` and `go test` with `BypassSandbox: true` alongside a
  non-blocking error check in `TestStoppingWebhooksGivesAnEventInFlightASecond`
  ([orchestrate](/workflows/orchestrate.md),
  [publish package](/modules/publish.md), [page](/modules/page.md),
  [Machine setup](/tooling/machine-setup.md),
  [Running it](/tooling/operations.md), [CI](/tooling/ci-gates.md)).

* **Update**: declared `"type": "string"` on all `"enum"` properties in
  `triageJSONSchema`, `ReportSchema` and `ResolveSchema` passed to `agy
  --json-schema` (required by Gemini's `functionDeclaration` schema validator)
  and added schema tests enforcing that every node declares `"type"`
  ([agy](/modules/agy.md), [triage](/modules/planner.md)).

## 2026-11-10

* **Creation**: added [Agent skills](/tooling/skills.md) documenting the
  repository's reusable slash-command skills (`/grill-me`, `/verify`,
  `/update-okf`, `/review-branch`, `/summarize`) and the machine-checked
  one-way link boundary (`E8.SkillDependency`), and updated `examples/tasks/`
  and concept examples to target `agy-sdlc` itself ([What this is](/orientation/what-this-is.md),
  [task](/modules/task.md), [Machine setup](/tooling/machine-setup.md),
  [Running it](/tooling/operations.md)).

* **Update**: added root `Makefile` (`make ci`, `make docs-check`,
  `make docs-check-diff`), GitHub Actions workflows (`.github/workflows/pr.yml`,
  `.github/workflows/main.yml`, `.github/workflows/release.yml`) with SHA-pinned
  actions, and the standalone `scripts/okf/` validator (`okf-validate` rules
  `E1`–`E8` with `--diff-base` freshness checks, replacing the in-module
  `internal/okfcheck` test package), and aligned the `okf/` bundle with the
  shared Knowledge Catalog v0.2 schema (`bundle: agy-sdlc` on root `index.md`,
  bundle-absolute `/...` links in all `index.md` files, canonical `type:
  Package`, repo-relative `resource` paths, UTC `generated.at`, `verified`
  metadata on `stable` concepts, and `sources` on standards concepts)
  ([OKF format](/standards/okf-format.md),
  [Go conventions](/standards/go-conventions.md),
  [OKF conformance](/tooling/okf-conformance.md), [CI](/tooling/ci-gates.md),
  [Architecture tests](/tooling/architecture-tests.md),
  [Releases](/tooling/releases.md)).

* **Update**: activity-based Jira project auto-discovery (`Jira.ListProjects`
  via `POST /rest/api/3/search/jql` on the owner's assigned, reported and
  created issues plus `GET /rest/api/3/project/recent`) and single-project
  verification (`Jira.Project` via `GET /rest/api/3/project/<key>`), syncing and
  caching discovered and manually added projects in `jira-projects.json` on
  `serve` startup and when Jira credentials are tested or saved, allowing Jira
  credentials to be saved before any projects are selected (`doctor` warns and
  polling is a no-op while `jira.projects` is empty), and replacing the manual
  project-key `<textarea>` on the Setup page with selectable project switches
  (`KEY — Name`), an **Add project key** input for manual projects with a
  **Remove** button on manual entries and automatic graduation to
  auto-discovered once activity is found, while keeping
  `jira set --project KEY` / `KEY=` / `-KEY` on the CLI
  ([tickets](/modules/tickets.md), [page](/modules/page.md),
  [Running it](/tooling/operations.md)).

* **Update**: multi-repo Jira project list (`jira.projects` as `["PROJ",
  "KW"]`), component- and label-first routing (`ChooseRepos`) followed by
  model/agent reasoning over available repositories (`Router.Route`,
  `prompts/route.md`), simultaneous multi-repo records (`<key>` and
  `<key>-<repo>`), tasks and pull requests when a ticket spans multiple
  repositories, automatic syncing of installed GitHub App repositories into
  `orchestrator.json`, and editing repository `base_branch` and `model` on the
  Setup page and full overrides via `repo set` on the CLI
  ([tickets](/modules/tickets.md),
  [triage](/modules/planner.md), [orchestrate](/workflows/orchestrate.md),
  [CLI](/modules/cli.md), [page](/modules/page.md),
  [repoconfig](/modules/repoconfig.md)).
  - **Break:** `jira.projects` in `orchestrator.json` is now a JSON array of
    Jira project keys rather than a map of project keys to repository names.

## 2026-11-09

* **Update**: repositories are discovered automatically from the GitHub App
  installation and their root toolchain files (`package.json` and lockfiles,
  `go.mod`, `gradlew`, `Package.swift`), with per-repo on/off switches (`off`
  for GitHub issues, `coderabbit_off` for CodeRabbit CLI reviews,
  `sandbox_checks` for Seatbelt) and optional overrides stored in
  `orchestrator.json` and the resolved `repoconfig.Config` embedded on each
  queued `task.Task` ([repoconfig](/modules/repoconfig.md),
  [task](/modules/task.md), [app](/modules/app.md),
  [worker](/modules/worker.md), [CLI](/modules/cli.md),
  [page](/modules/page.md), [doctor](/modules/doctor.md),
  [orchestrate](/workflows/orchestrate.md), [run](/workflows/run.md),
  [publish](/workflows/publish.md), [resolve](/workflows/resolve.md),
  [What this is](/orientation/what-this-is.md),
  [Go conventions](/standards/go-conventions.md),
  [Security](/standards/security.md),
  [Machine setup](/tooling/machine-setup.md),
  [Running it](/tooling/operations.md)).
  - **Break:** standalone `~/.agy-sdlc/repos/*.json` files, `config/repos/`,
    the `--config` flag on `agy-orchestrator` and `agy-worker`,
    `agy-orchestrator repo add`, `agy-orchestrator edit repo NAME`, and the
    Setup page's `/setup/repos` and `/setup/add` endpoints are removed.
  - Repositories installed on the GitHub App default to GitHub issues off,
    CodeRabbit CLI review on, and Seatbelt check sandboxing off until toggled
    with `repo issues`, `repo coderabbit`, `repo set`, or the Setup page.

## 2026-11-06

* **Update**: agent prompt instructions and templates in `internal/triage` and
  `internal/run` moved into embedded `.md` files (`//go:embed`) under
  `internal/triage/prompts/` and `internal/run/prompts/`
  ([triage](/modules/planner.md), [run](/workflows/run.md)).

* **Update**: interactive ticket discussion loop on open questions and `/replan`
  in `approval`, feeding the owner's replies into a fresh `triage.Agy.GrillPlan`
  pass via `rec.Discussion` until open questions are resolved or `/approve` is
  given ([orchestrate](/workflows/orchestrate.md), [triage](/modules/planner.md),
  [store](/modules/store.md), [page](/modules/page.md)).
  - While a record waits in `approval` with `rec.Questions`, any non-empty
    comment from the owner after `AskedAt` (other than an exact `/approve`, an
    agent note, or a malformed `/approve` / `/replan`) is appended with the
    questions asked to `rec.Discussion`, increments `Replans` (capped at
    `maxReplans`, 5), and moves the record back to `triaged` to re-run
    `GrillPlan` with a fenced `<<<DISCUSSION-...>>>` block.
  - An owner comment starting with `/replan` (with optional feedback) or an edit
    to the ticket while open questions are pending also appends to
    `rec.Discussion` and replans; `retry` clears `Questions` and `Discussion`,
    and the record's page renders a **Ticket discussion** panel.

* **Update**: `grill-me` gap detection before planning in `triage.Agy`
  (`GrillPlan`), surfacing open questions with recommended default assumptions
  alongside the draft plan, posting them to the Jira ticket or GitHub issue, and
  holding execution in `approval` until answered or `/approve`d
  ([triage](/modules/planner.md), [orchestrate](/workflows/orchestrate.md),
  [store](/modules/store.md), [publish package](/modules/publish.md),
  [page](/modules/page.md)).
  - `triage.Agy` implements `orchestrator.Griller` (`GrillPlan`), asking
    headless `agy` in the read-only checkout to check the ticket against the
    codebase and instruction files for genuine requirement gaps before writing
    the plan (`{"plan": "...", "questions": [...]}`). When everything can be
    inferred from the repository, `questions` is `[]`; otherwise each question
    includes a recommended default assumption (`(Recommended: ...)`), and the
    draft plan is written assuming those defaults.
  - When `rec.Questions` is non-empty, `planned` always transitions to
    `approval` (even when `NeedsApproval` is off), posts the numbered open
    questions and draft plan as defused code blocks on the ticket via
    `publish.QuestionsPlanNote`, notifies the owner, and shows an **Open
    questions** panel on the record's page.

* **Update**: headless `agy` triage and planning in a fresh, read-only checkout
  of the target repo (`triage.Agy`), and a separate `agent_model.plan` model
  setting alongside `agent_model.default` and `agent_model.rules`
  ([triage](/modules/planner.md), [orchestrate](/workflows/orchestrate.md),
  [page](/modules/page.md), [Running it](/tooling/operations.md)).
  - With `serve --shared-user` (and no `models` ADK override), `triage.Agy`
    runs both `Triage` and `Plan`: it acquires the `agent` lock, updates the
    cached bare repo copy from the remote via `gitx.Copies`, clones the target
    repo's `base_branch` into a temporary checkout under `--work` with its git
    directory separated under `--state/plans/`, includes the repo's present
    `instruction_files` and the fenced ticket in the prompt, and runs a fresh
    headless `agy` session (`conversationID = ""`) with `--json-schema` before
    verifying that `HEAD` and the working tree (`repo.Changed`) were untouched.
  - `AgentModel.ChoosePlan` picks the model for triage and planning (`rec.Model`
    -> `agent_model.plan` -> `repo.Model` -> `agent_model.default` ->
    `gemini-4-argon-high`), configurable with `agy-orchestrator model set
    --plan M`, shown by `model list`, and editable in the Setup page's **Agent
    models** panel.

## 2026-11-05

* **Update**: the page uses dark mode in a high-contrast palette with an inline
  SVG brand mark, spacing above the first scheduled prompt
  item, accessible contrast and screen-reader announcements across links,
  buttons, dropdown disclosures and switches, and a SHA-256-hashed script
  (`page.ts` / `page.js`) that preserves exact scroll position and open
  disclosures across form submissions ([page](/modules/page.md),
  [Security](/standards/security.md)).

* **Update**: scheduled prompts (`schedule + repo + title + prompt + pr yes/no`)
  in `orchestrator.json`, managed from the page's **Scheduled prompts** panel
  and with `agy-orchestrator schedule list|set|on|off|run|remove`
  ([orchestrate](/workflows/orchestrate.md), [publish](/workflows/publish.md),
  [page](/modules/page.md), [flow](/modules/flow.md),
  [store](/modules/store.md), [task](/modules/task.md),
  [Running it](/tooling/operations.md),
  [Machine setup](/tooling/machine-setup.md)).
  - A schedule runs `once`, `daily` at `at` (`HH:MM`, `09:00` by default) or
    `weekly` on `day` (`mon`–`sun`) at `at`, in local time. Two wake-aware
    guards prevent runs from stacking across 2-minute passes or after the Mac
    wakes from sleep: at most one non-final record per schedule may exist at a
    time, and each window computes a deterministic slot ID (`SCHED-<id>-YYYYMMDD`
    for `daily` and `weekly`, `SCHED-<id>-1` for `once`) that never loops over
    missed past windows and skips if that record already exists in `Table`. A
    `once` schedule sets `off: true` once queued; **Run now** / `schedule run ID`
    queues the next `SCHED-<id>-<N>` when none is active.
  - Because the prompt is the owner's in `orchestrator.json`, scheduled records
    skip triage, planning and `/approve` and go straight to `queued`. If the
    worker reports `needs_human` with no changes in the working tree on a new
    scheduled run, the record moves to `waiting` and notifies the owner so a
    completed migration does not retry 3 times, and the schedule starts no new
    run until the owner retries the record.
  - With `pr: true`, the run opens a pull request on `agy/SCHED-<id>-<slot>` and
    goes through the normal review loop. With `pr: false` (`NoPR: true`), the
    run pushes the verified commit directly to `agy/sched-<id>` (seeding it from
    `base_branch` on Run #1 and using `agy/sched-<id>` as `base_ref` on Run #2+
    so each slice builds on the previous commit), skips opening a pull request,
    and moves the record to `merged`.

* **Update**: the owner can adopt an existing open pull request on GitHub or
  drop a record's pull request and reconnect it later, from the page and with
  `agy-orchestrator adopt OWNER/REPO#N|URL|ID` and `drop ID`
  ([orchestrate](/workflows/orchestrate.md), [resolve](/workflows/resolve.md),
  [store](/modules/store.md), [flow](/modules/flow.md),
  [resolve package](/modules/resolve.md), [publish package](/modules/publish.md),
  [page](/modules/page.md), [Running it](/tooling/operations.md)).
  - `adopt` matches `<owner>/<repo>` against configured repo configs, checks
    the pull request on GitHub (open, not from a fork, opened by the owner or
    reconnecting a dropped pull request the agent opened, not carrying the cap
    label, and on a safe branch that is not `main`, `master`, the pull
    request's base branch or the repo config's `base_branch`), records
    `Adopted` and `Branch` in `prs/<repo>-<N>.json`, ensures the
    `agent-authored` label is on the pull request, posts `TakeoverNote`, and
    creates or reconnects a `published` record.
  - `drop` cancels any queued or running task for the record, clears any
    pending note or handoff, moves the record to `dropped`, and posts
    `DisconnectNote` best-effort. Passes skip `dropped` records, intake never
    takes their tickets again, and pruning leaves their files in place so they
    can be re-adopted from the page's **Adopt** button, the form, or the CLI.

## 2026-11-04

* **Update**: added repo-root `.coderabbit.yaml` overrides (`inheritance: true`,
  `knowledge_base.code_guidelines` for `AGENTS.md` and `okf/`, the
  `OKF Knowledge Bundle and Contract Sync` pre-merge check, and path-specific
  review instructions) and documented the iterative CodeRabbit CLI review loop
  with the >3-iterations per-issue circuit breaker in `AGENTS.md` and
  [Code review](/tooling/code-review.md).

## 2026-10-17

* **Update**: Microsoft Teams channel notifications via a Workflows webhook
  URL, configured on the setup page or with `agy-orchestrator teams`
  ([notify](/modules/notify.md), [Running it](/tooling/operations.md)).
  Picking up a ticket posts one Adaptive Card thread with the ticket key, and
  each meaningful status change replies to that thread without blocking work
  when the webhook fails.

* **Update**: every concept's `generated.by` is `human:jkjamies`, the
  owner's ask, in place of `claude-code/claude-opus-5-5`, and
  [OKF format](/standards/okf-format.md) says so. Only its `generated.at`
  moved, since who is named changes no other concept's meaning.
* **Update**: the built-in model, which agy runs a task on when nothing
  else names one, is `gemini-4-argon-high` in place of
  `gemini-3.8-flash-high`, the owner's ask ([task](/modules/task.md),
  [orchestrate](/workflows/orchestrate.md)). A pick, a rule, the repo
  config's `model` and `agent_model.default` still come first, so the
  example repo config for KodalityWasm keeps `gemini-3.8-flash-high`.
* **Correction**: the bundle said a ticket qualifies when it is open, which
  on Jira hid that any status outside the Done category counts, To Do,
  Backlog and Ready for Dev alike, and that no column hands a ticket over:
  the label does. [tickets](/modules/tickets.md) and
  [orchestrate](/workflows/orchestrate.md) say so now, and
  [Running it](/tooling/operations.md) lists what a ticket needs, under
  Handing the agent a ticket.
* **Update**: a ticket whose `repo:` labels or components name more than
  one repo is told to split into a ticket per repo, such as a sub-task
  each, since a ticket is one repo's work ([tickets](/modules/tickets.md)).
* **Update**: the orchestrator says when nothing is taking its tasks, the
  owner's ask, since an orchestrator started without `--shared-user` on a
  single-user Mac took tickets that never ran, with nothing said
  ([page](/modules/page.md), [orchestrate](/workflows/orchestrate.md)).
  - `start` and `serve` with neither `--shared-user` nor `--worker-socket`
    warn that nothing there runs the tasks: they wait for `agy-worker serve`.
  - Once tasks have waited 5 minutes with none running and no pause, the
    page says nothing is taking them, with what to do by what was meant to
    take them, and the owner gets one notification for the stretch.
    `serve` looks every 30 seconds.
  - A claim runs only while its worker asks after it: the worker's
    cancel check, every 5 seconds, now marks its claim, and one not asked
    after for 2 minutes, as a crashed worker leaves, runs nothing
    ([queue](/modules/queue.md)).
* **Update**: the owner dropped two plans, so the design no longer holds
  them ([Target architecture](/orientation/target-architecture.md)):
  - the nightly maintenance job, and Cloud Scheduler with it: the machines
    are closed and asleep at night;
  - the worker as a user of its own as the way it runs: one machine holding
    every sign-in is portable enough, so the owner runs one user. A second
    user still works, set up by hand, as the stricter setup rather than the
    target ([What this is](/orientation/what-this-is.md),
    [Machine setup](/tooling/machine-setup.md)).

## 2026-10-16

* **Update**: the page stops the orchestrator, with **Stop** on its setup,
  so the terminal is needed only to start it ([page](/modules/page.md)).
  - Under launchd it removes the job's file first, as `stop` does, so it
    doesn't start at the next login, then ends `serve` with exit code 0,
    which launchd doesn't start again ([launchd](/modules/launchd.md)). A
    file that won't go keeps the orchestrator running, to say so.
  - Elsewhere it ends `serve` as Ctrl-C does.
* **Correction**: [Machine setup](/tooling/machine-setup.md) and
  [orchestrate](/workflows/orchestrate.md) still said `approve` and `retry`
  need the orchestrator stopped. They, `model pick` and `cancel` go to a
  running orchestrator as requests, since the entries on them below.
* **Update**: pruning, the owner's ask ([orchestrate](/workflows/orchestrate.md)).
  - Once a day, a pass clears the files of records that finished, merged,
    closed or declined, `prune_days` ago, 14 by default and 0 for never,
    and have no note or handoff left to send:
    each of their tasks' state and outputs, the publisher's records and
    planned rounds, and the pull request's resolver record
    ([flow](/modules/flow.md)). The record stays, marked pruned, with its
    history and its usage total ([store](/modules/store.md)).
  - The worker clears the checkouts crashed runs left as it starts, only
    a folder named as a task whose state it keeps ([worker](/modules/worker.md)).
  - A pruned record's **What its last run left** says its files were
    cleared ([page](/modules/page.md)).
* **Update**: a usage summary, on the page's **Usage** and with
  `agy-orchestrator usage`, the owner's ask ([usage](/modules/usage.md)).
  - Runs, rounds, tokens in, out, thinking and cache reads, CodeRabbit
    reviews, and how long the agent, the checks and the reviews ran: the
    last 7 and 30 days by model and by repo, from the runs each record
    keeps, and all time.
  - Each run now keeps its agent's, checks' and reviews' seconds, each cut
    to a day, and each record a `Total` of all its counted runs, which only
    grows and keeps what its last 20 runs no longer hold, counted from
    today ([store](/modules/store.md)).
* **Update**: the owner can cancel a record's task, on its page and with
  `agy-orchestrator cancel ID`, the rest of the roadmap's cancelling step
  ([orchestrate](/workflows/orchestrate.md)).
  - A task still waiting leaves the queue, reported `cancelled`; one a
    worker runs gets a mark the worker looks for every 5 seconds, through
    the socket for a worker of its own user, and its run stops, agent and
    checks with it, reported `cancelled` too ([queue](/modules/queue.md),
    [worker](/modules/worker.md)). A crashed worker's cancelled claim is
    reported so rather than started over.
  - The record then waits for the owner, not counted as a failure. A fix
    round's pull request is handed to them, so the round isn't planned
    straight back ([task](/modules/task.md)).
  - `cancel` goes to a running orchestrator as a request, as `retry` does
    ([page](/modules/page.md)).
* **Update**: `retry`, `approve` and `model pick` work while the
  orchestrator runs, where they refused, the first part of the roadmap's
  cancelling step ([page](/modules/page.md)).
  - Each writes a request into the orchestrator's own state, in a private
    `requests/` folder, which `serve` takes up between passes through the
    same actions as the page's buttons, and answers beside it. It waits up
    to 80 seconds for a pass running then to take the action up, where the
    page waits 5, and then answers that it applies once the pass ends. The
    command prints the answer, waiting up to 90 seconds for it.
  - With the orchestrator stopped, they apply at once, as before
    ([Running it](/tooling/operations.md)).
* **Update**: a pull request in conflict with its base goes to the owner,
  and one behind it, where the repository requires branches to be
  current, is brought up to date by GitHub
  ([resolve](/workflows/resolve.md)).
  - The resolver reads `mergeable` and `mergeStateStatus` with the pull
    request ([resolve package](/modules/resolve.md)).
  - A conflict is a handoff, threads or not: the agent never merges or
    rewrites a branch.
  - A ready pull request that is `BEHIND`, with nothing else to do, and
    whose base requires branches to be current, by its rulesets, as
    `publish.RequiresCurrent` reads them, gets
    `publish.UpdateBranch`, a merge of the base into it, never a rewrite,
    at the head read, once for each head by the publisher's record
    ([publish package](/modules/publish.md)). Classic branch protection
    takes the Administration read permission, which the App doesn't ask
    for, so where it alone requires current branches, the owner updates
    them, as before. GitHub refusing is acting
    that failed, tried again and handed off once it keeps failing, and a
    branch still behind at that head 30 minutes after GitHub took the
    update is handed off too.
* **Update**: a failing check of the head starts a fix round, as a review
  thread does, the rest of the roadmap's CI step
  ([resolve](/workflows/resolve.md)).
  - A check that failed, of those that count, goes in the round beside any
    threads, up to 10 a round, with its name and what it said of itself:
    its title and summary, and now its first annotations, the lines its
    errors point at ([resolve package](/modules/resolve.md)).
  - The agent gives each a verdict, as for a thread: fixed, not this
    change's doing, or the owner's. The brief fences the checks as the
    CI's text ([run](/workflows/run.md)), and the result keeps the
    answers as `failed_checks` ([task](/modules/task.md)).
  - One comment answers them, tagged for each check and head, and the
    publisher records them, so a check answered on a head isn't taken up
    again on it. One left to the owner goes in the handoff, linked to the
    pull request's checks, not the CI's link
    ([publish](/workflows/publish.md), [publish package](/modules/publish.md)).
* **Update**: a draft waits for its head's checks to finish before it goes
  ready, the first part of the roadmap's CI step
  ([resolve](/workflows/resolve.md)).
  - The resolver reads the head's check runs and commit statuses in a
    query of its own, `FetchChecks`, as running, failed or done
    ([resolve package](/modules/resolve.md)).
  - A draft that would go ready waits while one runs, for an hour from
    when the resolver first saw the head, then goes ready with a note
    naming those still running. A check the repo config's new
    `ignore_checks` names counts for nothing, nor does CodeRabbit's own
    status ([repoconfig](/modules/repoconfig.md)).
  - Reading them takes the App's Checks and Commit statuses permissions,
    read-only, which an App made before lacks: GitHub's refusal, now told
    apart by `githubapp.Forbidden`, leaves the draft decided as before, and
    `doctor` warns for each installation without them
    ([doctor](/modules/doctor.md), [githubapp](/modules/githubapp.md),
    [Machine setup](/tooling/machine-setup.md)).
  - `repo set` takes `--ignore-check NAME`, once per check, and
    `--no-ignore-checks`, and the setup page lists a repo's ignored checks.
* **Update**: what a record's last run left shows on the page, at the
  record's **What its last run left**, and with `agy-orchestrator show ID`,
  at the owner's word ([page](/modules/page.md)).
  - Both read the worker's outputs through `Dirs.Left`
    ([flow](/modules/flow.md)): how the run ended and why, the agent's
    summary, its last round's checks with the end of a failing one's log,
    the review's findings, and the patch, with where the whole patch is.
  - All of it is the worker's word: read only as regular files inside the
    task's own outputs, never through a link, cut to a size, escaped on
    the page and stripped of control and format characters at the
    terminal, with a part that looks like it holds a credential withheld
    whole: a log's end too, since a private key spans lines that alone
    don't look like one.
  - Both CLIs drop format characters, such as a right-to-left override,
    from what they print of a ticket's or the agent's words, as the page
    does, where they dropped only control characters
    ([doctor](/modules/doctor.md)).
  - A worker of its own user hands over the end of the last round's
    failing check's log as a fourth file, capped at 64 KiB
    ([queue](/modules/queue.md)).
* **Update**: each ticket's model is chosen, not fixed in one setting, at
  the owner's word ([orchestrate](/workflows/orchestrate.md)).
  - The most specific choice wins: the owner's pick for the ticket, then
    the first rule its triage fits, by kind, risk or both, which may name
    a repo, then the repo config's `model`, then `agent_model.default`,
    then the built-in `gemini-3.8-flash-high`.
  - The orchestrator chooses as it queues each task, reading the config
    then, so a change holds from the next task, with no restart. Fix
    rounds are chosen the same way, so a pick holds for them too. The
    task carries the model to the worker, and each run's record says why
    it got it ([store](/modules/store.md), [page](/modules/page.md)).
  - `model set`, `model list` and `model pick` on the CLI, and the page's
    Agent models form, models list and each record's pick, through the
    same functions. `agy models` is read through `Runner.Models`
    ([agy](/modules/agy.md)).
  - A model's name is checked wherever one is set: letters, digits, `.`,
    `_` and `-`, starting with a letter or a digit, so agy can't read one
    as a flag ([task](/modules/task.md)).
  - Triage's kinds and risks move to the store, which the rules match on
    without linking the model libraries ([triage](/modules/planner.md)).
* **Update**: three follow-ups to unreviewed changes, which the owner found
  ([publish](/workflows/publish.md), [orchestrate](/workflows/orchestrate.md)).
  - An unreviewed change's new pull request is linked on its ticket at
    once, as any new one is, where it waited a pass.
  - An unreviewed result that names no patch is refused, before anything
    is recorded, held or posted for it. The worker never writes one, but
    the result is only a claim, and such a fix would have answered threads
    as fixed with nothing pushed.
  - `repo set` and `repo add` take `--coderabbit=BOOL`, beside
    `repo coderabbit NAME on|off`, all writing the setting one way
    ([repoconfig](/modules/repoconfig.md)).
* **Update**: a fix round whose branch moved while it ran is planned again
  on the new head, where its push used to be retried as if GitHub were
  down, 10 times, before the pull request went to the owner with the round
  lost ([orchestrate](/workflows/orchestrate.md)).
  - `Push` says why a push failed, from where the branch is now: the
    branch moved or is gone, wrapping `ErrBranchMoved`; a new branch that
    exists already; or the push's own error, with the branch where the fix
    was made, as when the network or a rule refused it
    ([publish package](/modules/publish.md)).
  - A moved branch isn't counted as a failure, and the pull request is
    read again. A deleted branch has closed it, and the record closes with
    it. The ticket's spend cap still bounds the runs.

* **Update**: a change that passes its checks no longer needs a CodeRabbit
  review to go up, at the owner's word ([run](/workflows/run.md),
  [publish](/workflows/publish.md)).
  - A repo config's `coderabbit_off` turns the CLI review off, set by
    `agy-orchestrator repo coderabbit NAME on|off` and the setup page's
    switch, through one function ([repoconfig](/modules/repoconfig.md),
    [page](/modules/page.md)).
  - With the review on, one that fails to run or to finish, as with the CLI
    missing, signed out, crashed, timed out, rate-limited past its waits or
    skipping files, no longer fails the run. The change is `unreviewed`, a
    new outcome, with the patch the checks passed; `agy-worker run` exits
    `3` for it ([task](/modules/task.md)).
  - An unreviewed change goes up as a draft for the owner. Its body says no
    review covers it, and why; it is labeled `needs-human`, assigned to
    them, asks no one else, and the orchestrator notifies them. The
    publisher records that the pull request holds it, and from then on
    neither the resolver nor a handoff makes it ready
    ([resolve](/workflows/resolve.md)). Unless CodeRabbit is off, it is
    still asked about each head.
  - What protects something still stops: a credential, a protected path, a
    symlink, a moved HEAD, a tree that moved during the review, and a review
    that ran and still blocks once the rounds or reviews run out.
  - `doctor` checks the CLI only where a repo has the review on, and then
    that it is signed in, reading the auth status's `authenticated` field
    alone ([doctor](/modules/doctor.md), [coderabbit](/modules/coderabbit.md)).
  - *Why:* a review that failed used to fail the run, and each retry
    repeated all the agent's work, so a Mac without CodeRabbit, or a
    company that doesn't use it, could open no pull request at all.
* **Correction**: two lint rules were stricter than Google's guide, as the
  CodeRabbit CLI review found ([Lint rules](/tooling/lint-rules.md)).
  - Import grouping takes generated Protocol Buffer packages in a group of
    their own, after the others and before side effects', or among the
    others.
  - Import renaming takes a generated Protocol Buffer package's name without
    its underscores, ending in `pb`, such as `foosvcpb`, and a name ending
    in `pkg` that keeps clear of a local variable's, such as `urlpkg`.
  - Each rule is checked on snippets too, since the module holds neither.

## 2026-10-15

* **Update**: while this repo is private, its pull requests merge once CI
  is green and the CLI review of its head is clean, without waiting on
  CodeRabbit's GitHub review, which on the Free plan is a summary alone, at
  the owner's word ([Code review](/tooling/code-review.md)). Once it is
  public, they wait for that review again.
* **Update**: each run says which model it ran on, and what it used by
  kind ([agy](/modules/agy.md), [run](/modules/run.md),
  [task](/modules/task.md), [store](/modules/store.md),
  [page](/modules/page.md), [publish](/modules/publish.md)).
  - agy's JSON for a turn names no model. So before a run's first round the
    worker asks agy's `/model`, with the run's `--model`, which answers
    without a turn or quota, and the result names the model the name
    resolved to: `gemini-3.8-flash` to `gemini-3.8-flash-high`. A run agy
    can't answer for goes on, naming none.
  - Each round keeps its input, output, thinking and cache-read tokens, as
    agy reports them. The budget still counts input and output.
  - The orchestrator keeps each counted run on its record, the last 20, cut
    as the spend count is. The page's record shows them in a Runs table,
    and the pull request's body names the model.

  *Why:* the owner: the page showed what a run used but not "the model
  that gets used", and with Flash and a second model in use, it should say
  which ran.
* **Update**: `main`'s ruleset requires all four of CI's jobs, `lint`,
  `test`, `race` and `build`, where it required `test` alone; the owner
  set it ([CI](/tooling/ci-gates.md)).
* **Creation**: [Lint rules](/tooling/lint-rules.md), with Google's Go Style
  Guide as the module's style ([Go conventions](/standards/go-conventions.md),
  [Architecture tests](/tooling/architecture-tests.md)).
  - `internal/lintcheck` holds 33 of the guide's rules that a parser can, a
    file for each of the guide's sections, beside two of the module's own.
    A finding names its file, its line and the guide's section. `gofmt -s`
    and `go vet` hold the formatting and literals, and review the rest.
  - The module goes further in four places, where the guide's reason
    reaches further: no name hides a builtin, a receiver is one or two
    letters, there is no `math/rand`, and error values are named `ErrXxx`.
    It departs in one: flags keep their hyphens, beside git's and gh's.
  - The code was changed to pass. Errors wrap last, or a sentinel first,
    with the hint to fix them ahead of what failed. A condition keeps to
    one line, its parts as locals, and `serveLoop` takes an options struct.
    Imports are grouped, the standard library's first. Every exported
    constant has a doc comment, and a regexp is compiled as the program
    starts.
  - What tests replaced is now a field of the value that uses it: the
    prompts' fence, a copy's step, the notification's timeout, triage's IDs
    and the worker's wait between reports. `setup` keeps no context. The
    fence and triage's IDs come from `crypto/rand`'s `Text`, which can't
    fail, where a failure panicked before, and a fence is 130 bits, not 64
    ([run](/modules/run.md)).

  *Why:* the owner: "we want to always follow googles official golang
  guide", and "lint should reflect google guide same for archtests".
* **Update**: the gate holds more, in CI's four jobs, on every pull
  request and push to `main` ([CI](/tooling/ci-gates.md),
  [Architecture tests](/tooling/architecture-tests.md),
  [Go conventions](/standards/go-conventions.md)).
  - `test` runs the [page](/modules/page.md) in headless Chrome: each of its
    forms, submitted from the page itself, must be done and posted with the
    page's own `Origin`. A coverage gate, `tools/covercheck`, holds each
    package's coverage to its floor in `coverage.json`, one set per system,
    which only rises.
  - `lint` runs `gofmt -s`, `go vet` for Linux and for macOS, and the
    module tidy and verified. `internal/lintcheck` refuses a program
    started without a context or through a shell; it found three.
  - `race` runs the tests under the race detector, and `build` builds for
    each system a release ships for.
  - The architecture tests hold what the agent's run, the page and the data
    packages never link, that every package has tests, and each binary's
    commands against the runbook's tables. The login check moves to
    [ghname](/modules/ghname.md), so a run no longer links the GitHub client
    through the repo configs.
  - New tests raised the lowest packages: `cmd/agy-worker` from 40.6% to
    53.3%, `internal/worker` from 55.7% to 74.1% and `githubapp` from 68.1%
    to 80.4%, and the total from 82.3% to 83.3%, on a Mac.

  *Why:* the owner asked for tests throughout, architecture tests, lint,
  and gates that keep coverage above a floor, on pull requests and pushes
  to `main`. And twice today every test passed while every button on the
  page failed in a browser.
* **Update**: GitHub's issues and Jira's tickets are turned on and off
  apart ([page](/modules/page.md), [Running it](/tooling/operations.md),
  [orchestrate](/workflows/orchestrate.md), [doctor](/modules/doctor.md)).
  The Repos row's toggle names GitHub's issues alone, **Take its GitHub
  issues**, and Jira's panel has its own, **Stop taking Jira tickets**, as
  `jira on` and `off` do, keeping every setting and the token. A source
  turned off keeps its entry with `"off": true`: it takes no new tickets,
  and serves those it took, to the end. `doctor` warns when every source is
  off. **Break:** `repo issues NAME off` keeps the repo, off, where it took
  the repo out, which left its records failing on every pass with no
  source to find; a repo whose config is gone still goes. *Why:* the owner
  read the Repos row's **Take its issues** as covering Jira's tickets too,
  and asked for GitHub's under the repo and Jira's on and off in Jira's own
  panel.
* **Correction**: the entry below on the page's buttons said the page sent
  a referrer to its own origin, checked in Chrome. Its HTML still set
  `no-referrer` in a `<meta name="referrer">`, which a browser takes in the
  header's place, so every action was still refused with "an action must
  come from the page itself". The Chrome check had posted from a page of
  its own that copied the header, not from the page's HTML, and the tests
  read the header alone. The `<meta>` is gone, so the header is the one
  source ([page](/modules/page.md)). The tests read the policy a browser
  applies, the header's or a `<meta>`'s, and no page may set one of its
  own. Checked in headless Chrome 155 on the page itself: each of its
  forms, from the setup actions and pause to the editor, posted with the
  page's origin and was done; with the `<meta>` back, each posted
  `Origin: null` and was refused. *Why:* the owner, whose buttons still
  failed on the new build, asked whether `ServeHTTP` had changed without
  `page.html`.
* **Update**: setup is whole from the CLI alone, and from the page alone,
  through the same code, with no JSON to write by hand
  ([Running it](/tooling/operations.md), [page](/modules/page.md),
  [doctor](/modules/doctor.md), [Machine setup](/tooling/machine-setup.md)).
  - `init` writes an orchestrator config with no ticket sources yet, which
    `serve` now takes, so it runs, with its page, before a source is added;
    `doctor` fails until one is. A change to a config that isn't there yet
    makes it.
  - `repo add OWNER/REPO` writes a repo config from what GitHub says of the
    repository, asked as the owner: its SSH clone URL and default branch,
    and setup and checks for the toolchain its root shows, Node, Go, Gradle
    or Swift, or the `--check`s given. It points the agent at `AGENTS.md`,
    `CLAUDE.md` and `GEMINI.md`, and protects `.github/`, `CODEOWNERS` and
    the folders agents and editors read settings from. The page's **Add
    it** does the same, in place of the starter it showed to copy.
  - `repo set`, `repo issues`, `app set`, `jira set` and `jira test`,
    `edit` of any config through `$EDITOR`, `agy-rules --write`, which adds
    agy's rules to its settings, and `notify`; each has its match on the
    page, which gains the App's settings, an editor for every config and
    agy's rules. `jira set`'s `--project` lines take the place of the
    projects they name, keeping the rest, and `KEY=` takes one out.
  - Each write is checked as what reads the file loads it, keeps the
    file's keys in their order and its plain lists on one line, and
    refuses what looks like a credential. Jira's site, email, cloud ID and
    token file change only through Jira's own setup, which tests the token
    with them.

  **Break:** `init` takes no `--repo`, and its refusal names `repo add` and
  `repo issues`. *Why:* on a managed Mac, whose tickets are in
  Jira, setup needed hand-written JSON: `init --repo` wanted a repo config
  first, `start` an orchestrator config that `init` wrote only with one,
  the starter left out instruction files and protected paths, and nothing
  in the CLI wrote Jira or changed a config. The owner asked for the CLI or
  the page, either one whole, never part of each.
* **Update**: [Security](/standards/security.md): the page's link can now
  change every config, the commands the checks run among them, so it is
  worth as much as the owner's shell; its guards are as they were. A
  config holding what looks like a credential is refused, and agy's
  settings change only by the rules `doctor` checks for.
* **Correction**: [page](/modules/page.md) and
  [Security](/standards/security.md) said every answer sends no referrer.
  Under `Referrer-Policy: no-referrer` a browser sends a form's POST with
  `Origin: null`, even to the page itself, so the page took every button for
  another page's and refused it with "an action must come from the page
  itself": approve, retry, pause and resume, and on setup the login, Jira's
  Test and Save, the test notification, the issues, the checks and restart.
  The page now sends a referrer to its own origin alone, `same-origin`,
  which keeps the key from every other origin as before. Its tests post with
  the `Origin` a browser sends under the page's own policy. Checked in
  headless Chrome 155: `Origin: null` and a refusal before; the page's own
  origin and the action done after, with no `Referer` to another origin.
  *Why:* the test notification and Jira Test on a managed Mac both
  led to that refusal. The entry below took the first for a notification
  that didn't go.
* **Update**: a GitHub login can be a managed user's, which ends in an
  underscore and the enterprise's short code, as `octocat_acme` does.
  `init --owner`, the App config's `owner` and a repo config's `reviewers`
  all take one, through one check ([githubapp](/modules/githubapp.md),
  [app](/modules/app.md), [repoconfig](/modules/repoconfig.md),
  [Running it](/tooling/operations.md)), and `init`'s refusal says what a
  login is. **Break:** an App config whose `owner` isn't a login no longer
  loads; it loaded before, and then never matched the login. *Why:* `init`
  refused an enterprise managed user's `--owner` login. Its check left out every
  managed user's login, and its refusal didn't say what to give instead.
* **Update**: [page](/modules/page.md): a setup action that fails shows
  setup again with the reason in a banner, rather than a page of its own,
  and a test notification that doesn't go says what to allow in System
  Settings. *Why:* a test notification on a managed Mac led to a
  page of text and seemed to do nothing.
* **Update**: [page](/modules/page.md): a kept Jira token shows as saved,
  with **Replace the token** opening a box for a new one, rather than an
  empty box beside it. After a Test or a refusal, the page shows a cloud ID
  back only if it is one, so a token pasted into that box by mistake isn't
  shown in the page, and the box is labelled as only for a token with
  scopes. *Why:* the owner found the empty box odd, and the two boxes easy
  to mix up.
* **Update**: [Running it](/tooling/operations.md) says how to update an
  install, from a release or a checkout, fixing what `doctor` names before
  `start`, a Jira project's shape among them, and how to uninstall, step by
  step in order, saying which step loses state. *Why:* the owner runs a
  source build on a managed Mac, and asked for ways to update and undo it.
* **Update**: a Jira project in the orchestrator config is always an object,
  `"KW": {"repos": ["kodalitywasm"]}` for one repo
  ([tickets](/modules/tickets.md), [Machine setup](/tooling/machine-setup.md),
  [page](/modules/page.md)). **Break:** a repo's name alone,
  `"KW": "kodalitywasm"`, no longer loads. The error names the project and
  the object to write instead, and comes from loading the config, so
  `doctor`, `start`, `serve` and the page all say it. *Why:* the owner
  prefers clean code to backward compatibility while nothing but their own
  machines reads these files, as with each break below.
* **Update**: a resolve result's threads carry their `verdict` alone
  ([task](/modules/task.md)). **Break:** the `fixed` flag beside it is gone,
  and a thread whose verdict is empty or none of the three needs a person.
* **Update**: a publish record is a run's only when it names the run its
  task names ([publish](/workflows/publish.md), [flow](/modules/flow.md)).
  **Break:** a record from before records named their run starts over, as
  another run's does, where it was taken as the run's.
* **Update**: the App key from before logins is no longer looked for
  ([app](/modules/app.md), [CLI](/modules/cli.md), [run](/workflows/run.md),
  [seatbelt](/modules/seatbelt.md), [Security](/standards/security.md),
  [Machine setup](/tooling/machine-setup.md)). **Break:** the worker's guard
  and the checks' sandbox look for the login alone, so a user that can read
  such a key is no longer refused: revoke it on the App's page, and delete
  it. A `private_key` line left in an App config does nothing, and the
  config still loads. The roadmap drops the gap of pull requests the App's
  bot opened, which no code handles, and [resolve](/workflows/resolve.md)
  says only that a bot's pull request is left alone.
* **Correction**: [Security](/standards/security.md) said a worker of its own
  user refuses repo configs that user can write. It refuses those it could
  change, which takes in ones it owns and could make writable again, and
  ones a folder above lets it replace, as [CLI](/modules/cli.md) says.
* **Update**: [releases](/tooling/releases.md) and
  [Running it](/tooling/operations.md): every release carries an example
  repo config, `example-repo.json`, so an install needs no checkout for
  its first config, and moving from a source build copies each config the
  sources name, the shipped example too if it is in use. A separate
  worker's repo configs are read through the folder its guard judged,
  never through a link it could point elsewhere afterwards. Found by the
  CodeRabbit CLI review.
* **Update**: [Running it](/tooling/operations.md), [doctor](/modules/doctor.md)
  and [launchd](/modules/launchd.md): moving from a source build to an
  installed one. The runbook lists what a checkout's setup left and what to
  do with each, in order, and `doctor` checks which binary the background
  job runs, warning while it runs another and failing once that one is
  gone, since the job then fails at every login. *Why:* the owner asked
  that anything the installed tool replaces be undone.
* **Creation**: [Releases](/tooling/releases.md) and
  [buildinfo](/modules/buildinfo.md). A pushed version tag runs the gate,
  builds both binaries for Apple silicon and Intel Macs, and attaches them,
  with `SHA256SUMS` and `install.sh`, to a release of this repository.
  `install.sh` installs one with `gh`, as the person running it, checked
  against `SHA256SUMS`. Both binaries say which build they are with
  `version`. *Why:* the owner wants the framework installable without a
  checkout, and nothing public.
* **Update**: the repo configs default to `~/.agy-sdlc/repos` in every
  command, not `config/repos` under the current folder, so an installed
  binary works from any folder ([CLI](/modules/cli.md),
  [repoconfig](/modules/repoconfig.md), [Running it](/tooling/operations.md),
  [Machine setup](/tooling/machine-setup.md), [run](/workflows/run.md),
  [page](/modules/page.md), [What this is](/orientation/what-this-is.md),
  [Go conventions](/standards/go-conventions.md)). `init` makes the folder,
  `doctor` says when it is missing, and a worker of its own user refuses
  repo configs it could change, since the default is in its own home: they
  must belong to another user and be closed to it, all the way up
  ([CLI](/modules/cli.md)). Read-only alone was refused in review, since a
  user may make what it owns writable again. [CI](/tooling/ci-gates.md) points at the
  release workflow.
* **Update**: a Jira project of several repos, in [tickets](/modules/tickets.md),
  [orchestrate](/workflows/orchestrate.md), [page](/modules/page.md),
  [Machine setup](/tooling/machine-setup.md) and
  [Running it](/tooling/operations.md).
  - A project maps to one repo config, as before, or to several, with
    components mapped to its repos.
  - Each ticket names its repo with a `repo:<name>` label, else components
    that point to one, else the project's only repo; the agent never
    guesses.
  - A ticket that names no single repo goes to `waiting` with a note saying
    how, once, and the next pass that finds it named takes it up, with no
    retry.
  - A move to another repo while a plan waits for approval plans again.
  - The page's Jira form takes `KEY=repo,repo` and `KEY/Component=repo`.
  *Why:* a single Jira project can span multiple repositories, which one repo
  per project couldn't take.
* **Update**: [page](/modules/page.md): the page's new look, from the
  mockup the owner approved: one column under a bar with the passes'
  heartbeat, the views and Pause; a count of what needs the owner, works,
  is open and waits; sections by urgency, each record a row with its state
  as a word in a pill; a timeline for a record's history; panels for setup.
  Dark first, with a light theme where the system asks, the system's fonts,
  and inline SVG icons, so nothing is loaded. A skip link, labelled fields
  with their help tied to them, the current view marked, and motion that
  stops where reduced motion is asked. Still no script and no style
  attribute, which tests now check on every template, with every field's
  label. The setup page says when a repo's checks are sandboxed. *Why:* the
  page was plain, and it is what people see first.
* **Update**: [run](/workflows/run.md): the brief forbids the agent to add
  or change a verification, approval or sign-off in anyone's name. *Why:*
  live on KodalityWasm #58, in the shakedown on the owner's Mac, it added a
  `verified` entry in the owner's name to a doc's frontmatter, which the
  repo's checks and CodeRabbit let through.
* **Correction**: [doctor](/modules/doctor.md) listed a login ending within
  14 days among the checks that fail. The code warns, and `doctor` still
  exits 0. Found while checking the runbook against the code.
* **Update**: [seatbelt](/modules/seatbelt.md) and
  [worker](/modules/worker.md): a sandboxed task is kept from the secret
  files the orchestrator config names as the task starts, not only those
  named when `serve` started. A Jira token the page saved, or a config
  edited by hand, outside the secrets folder, was readable by sandboxed
  checks until a restart. A config that can't be read fails the task.
  Found by the CodeRabbit CLI review.
* **Update**: [page](/modules/page.md): an action waiting as `serve` stops
  either runs, with its answer, or is given up and never runs, settled
  once. The pass loop could take one after the page had said nothing was
  done, since its `select` picks among ready cases at random. Found by the
  CodeRabbit CLI review.
* **Update**: [launchd](/modules/launchd.md) and
  [Machine setup](/tooling/machine-setup.md): `start` withholds from the job
  a proxy whose address holds a user name or password however it is
  written. One with no scheme, such as `me:secret@proxy.corp:3128`, which
  curl and Go read as `http://`, reached the job's file, since `url.Parse`
  took its user name for the scheme. Found by the CodeRabbit CLI review.
* **Update**: the work root and the repo configs must be apart both ways.
  `serve --shared-user`, `init` and `doctor` refused a work root that held
  the repo configs, but not one inside them, from which agy could write
  beside the configs the orchestrator and the worker trust
  ([Security](/standards/security.md), [orchestrate](/workflows/orchestrate.md),
  [doctor](/modules/doctor.md), [Machine setup](/tooling/machine-setup.md)).
  Found by the CodeRabbit CLI review.
* **Creation**: [Running it](/tooling/operations.md), the day-to-day
  runbook: first-time setup in order, `serve` beside `start` under launchd,
  what waits on the owner and how to answer it, where every file lives and
  what is safe to delete, what to do when something is wrong, upgrades, and
  what to turn on later, with a command reference for both binaries. *Why:*
  how to run the framework was spread across Machine setup, the CLI,
  orchestrate, the page and launchd, and the owner asked for one guide.
* **Update**: from an independent review of scoped Jira tokens and the
  "picked up" comment ([tickets](/modules/tickets.md),
  [page](/modules/page.md), [Security](/standards/security.md),
  [Machine setup](/tooling/machine-setup.md),
  [orchestrate](/workflows/orchestrate.md)):
  - With a cloud ID, the page and the doctor ask the site which cloud ID is
    its own before the token goes to the gateway, and refuse another
    site's. One copied from a sandbox of the same organisation passed the
    test, and sent every request there while every link named the site.
  - Jira's requests follow a redirect only within the scheme and host they
    were sent to, since Go keeps the token on a redirect to the same host
    whatever the scheme.
  - A `cloud_id` that isn't one is refused without being quoted, as
    `base_url` is, since what was put there by mistake can be a token.
  - A refused token says what to check: the cloud ID and the token's
    scopes, or, without a cloud ID, that a token with scopes needs one.
  - [orchestrate](/workflows/orchestrate.md) says what becomes of the
    picked-up comment while a note still waits: the note is kept and the
    comment isn't posted, since a record holds one note, where the change
    had said the note goes first. It also says that a record that can't be
    saved posts its message again on each pass.
  - The tests now catch what they didn't: requests going to the site
    rather than the gateway, the gateway's path losing the cloud ID, the
    cloud ID's part in keeping a saved token, the form's check of it, and
    its way through the page.
* **Update**: [page](/modules/page.md) and [Security](/standards/security.md),
  from a review of the Jira step built on this one. A save on the page
  writes Jira's token and then switches the config, and whatever read the
  two in between could pair the old site with the new token: a test with
  the token left blank, the page's checks, or a pass. All three now read
  them under the lock a save holds, and a config that can't be read keeps
  its token with it. The token field's hint says which site and email a
  kept token is for.
* **Correction**: [page](/modules/page.md) said a save writes the config and
  then the token, but the token is written first, once the config is known
  good, and the config switched into place after it.
* **Update**: from an independent review of `init` and `doctor`
  ([doctor](/modules/doctor.md), [gitx](/modules/gitx.md),
  [Security](/standards/security.md), [repoconfig](/modules/repoconfig.md),
  [models](/modules/models.md), [Machine setup](/tooling/machine-setup.md)):
  - `gitx.Reach` names `GIT_DIR=/dev/null`. `ls-remote` read the config of
    a repository around its working directory, where `clone` looks for
    none, so a `core.sshCommand` planted there ran in the orchestrator, and
    an `insteadOf` sent the check elsewhere. It also wants the branch by
    its whole name, since `ls-remote` matches the ends of names.
  - `doctor` fails a command rule that lets agy run git, a shell or
    anything at all, judged by trying the rule on such commands rather
    than by its spelling. It warns on a rule of a kind it doesn't know, and
    judges trusted workspaces by what they hold. `init` writes each rule
    with every character taken literally, so a `||` in a check no longer
    lets everything through.
  - `init` and `doctor` refuse a work root from which agy could write what
    the orchestrator trusts, as `serve --shared-user` does, resolved as it
    resolves it. `init` refuses before it makes anything.
  - `init` makes private the folders that aren't, and refuses a link or
    another user's folder, which `doctor` fails, as the worker socket does.
  - The login is judged after `Who` renews it, and by the login GitHub
    names; the models as `serve` takes them; and each clone URL as a repo
    on github.com.
  - A repo config refuses a clone URL that holds a password or token, git's
    errors hide a URL's user and password, and Jira's and Ollama's
    addresses are refused with one, unquoted.
  - Smaller: settings or a token file that is a pipe fail rather than
    hang; agy's settings are checked even when the orchestrator config
    doesn't load; each fix suits its failure; and `init` says which flags
    it left unused, and which repos its rules leave out.
* **Correction**: [doctor](/modules/doctor.md) said `init` checks every
  answer before it writes anything, but it made the folders before it
  found the App config missing. It now checks first.
* **Correction**: [gitx](/modules/gitx.md) said `Reach` reads a remote as
  `Clone` does, with none of the user's git config, and that only `Clone`
  passes the SSH agent. `Reach` read the config of a repository around it,
  and passes the agent too. [Security](/standards/security.md) said every
  git call names its git directory, which `Reach` didn't.
* **Update**: [tickets](/modules/tickets.md), for a Jira API token with
  scopes, whose requests go through Atlassian's gateway with the site's
  cloud ID, and the scopes it needs; [Machine setup](/tooling/machine-setup.md)
  and [page](/modules/page.md), for `cloud_id`. *Why:* an enterprise may
  allow only tokens with scopes, which the site's own address refuses.
* **Update**: [orchestrate](/workflows/orchestrate.md), for the comment
  that tells a ticket the agent picked it up, and that its pull request
  follows. *Why:* the owner asked for it with the page; until now a ticket
  heard nothing between its approval and its pull request.
* **Update**: [page](/modules/page.md), with setup: the GitHub login through
  the device flow, Jira tested before it is saved, which repos' issues are
  tickets, the App's repositories with a first config for each one without,
  a test notification, every `doctor` check, and a restart under launchd so
  a setting changed by hand takes effect. Saving keeps every other setting,
  one save at a time, and refuses a config `serve` wouldn't take; the saved
  Jira token goes to its own site alone, and a login that isn't the
  owner's is refused. Also [launchd](/modules/launchd.md), for the restart,
  [githubauth](/modules/githubauth.md), for a login saved under the renewal
  lock, [orchestrate](/workflows/orchestrate.md), whose ticket sources are
  now read from the config on every pass, so what the page saves holds
  from the next one, [Machine setup](/tooling/machine-setup.md) and
  [Security](/standards/security.md). *Why:* the owner asked for setup on
  the page, not in files.
* **Creation**: [page](/modules/page.md), the orchestrator's page on this
  machine, and [launchd](/modules/launchd.md), which keeps the orchestrator
  running on a Mac.
  - `serve --page` offers the page: what waits on the owner, what is working
    and queued, the open pull requests, what is done, and each record's
    history. Approve and retry run between passes, never during one; pause
    and resume apply at once.
  - Only this machine, and only its link, open it: a loopback address, a
    random key in every path, made afresh each run so none outlives it, its
    own address as the Host, actions as POSTs from the page, no scripts, no
    referrer, and the link never on a command line, nor followed while
    `serve` isn't running.
  - `start` runs `serve` with the page under launchd and opens it; `stop`
    stops it; `page` opens it again.
  - *Why:* the owner asked for easy setup on a managed Mac, with status
    and actions on a local page rather than commands that need `serve`
    stopped.
* **Update**: [queue](/modules/queue.md), for `Pause`, `Resume` and
  `Snapshot`: a pause holds every claim, whichever worker asks, and the
  passes, `tick` included, across restarts.
* **Update**: [orchestrate](/workflows/orchestrate.md), with the page, the
  new commands and pausing; [Machine setup](/tooling/machine-setup.md), with
  starting under launchd; [Security](/standards/security.md), with how the
  page is guarded and what that doesn't stop; and [store](/modules/store.md),
  since an approval on this machine may come from the page.

## 2026-10-14

* **Creation**: [doctor](/modules/doctor.md), and the orchestrator's
  `init` and `doctor` commands, the engine of the setup page to come.
  - `init` makes the framework's folders, private, and the first App and
    orchestrator configs from its flags, keeping any already there, and
    lists the permissions agy needs. It checks every answer before it
    writes.
  - `doctor` checks the programs, the folders, the configs, the owner's
    login with GitHub, each repo's remote and tools, agy's permissions
    against the work root and the repos' `agent_may_run` checks, and Jira,
    the models and the webhooks where configured. Each result says how to
    fix it, and a failure exits 1.
  - New beneath it: `gitx.Reach`, Jira's `Myself` and `models.Missing`
    ([gitx](/modules/gitx.md), [tickets](/modules/tickets.md),
    [models](/modules/models.md)).
* **Update**: [orchestrate](/workflows/orchestrate.md) and
  [Machine setup](/tooling/machine-setup.md), for `init` and `doctor`.
* **Creation**: [seatbelt](/modules/seatbelt.md). A repo config's
  `sandbox_checks` runs its setup and checks in macOS's Seatbelt sandbox,
  where they can't themselves use the owner's login wherever it is, the
  framework's secrets folder, `~/.ssh`, gh's config, agy's settings in
  `~/.gemini` or the keychains' files, under any of their names, nor ask
  the login keychain's server. The profile denies on top of
  `(allow default)`, so it is a bar to reading the keys, not a wall: a
  check bent on it can leave a program for something outside the sandbox to
  run, and the concept says so. Off by default, and where there is no
  Seatbelt a run of such a repo fails rather than run them bare. *Why:* on
  a single-user Mac the checks run as the owner, and an enterprise Mac may
  not allow a second user.
* **Update**: [repoconfig](/modules/repoconfig.md), [run](/workflows/run.md),
  [run package](/modules/run.md), [worker](/modules/worker.md),
  [app](/modules/app.md), [Security](/standards/security.md) and
  [Machine setup](/tooling/machine-setup.md), for `sandbox_checks`.
* **Update**: a copy of each repo kept between runs, in
  [gitx](/modules/gitx.md), [run](/workflows/run.md),
  [worker](/modules/worker.md), [lock](/modules/lock.md),
  [How work flows](/orientation/how-work-flows.md),
  [Security](/standards/security.md) and
  [Machine setup](/tooling/machine-setup.md).
  - Each run clones through a bare, shallow copy of its repo in
    `<state>/copies/`, so it fetches only what changed since the last run.
  - Nothing in the copy is trusted, since a check could have written it:
    - the run's commit is the one the remote names, asked by `ls-remote`
      naming no repository;
    - its config is written afresh and its alternates and grafts removed;
    - the fetch overrides each setting known to run a program, should a
      process that outlived its check write one in the moment before git
      reads it, and allows the URL's own protocol alone;
    - the run's own clone goes through git's transport, which checks every
      object against its name;
    - the clone must hold the commit the remote named.

    A copy that fails any of it is made again from scratch, and only https,
    SSH and local paths are fetched through one.
  - *Why:* every run cloned afresh, which takes seconds for KodalityWasm
    but minutes for a large repo, on every run and every fix round.
* **Creation**: [worker](/modules/worker.md), the loop that runs tasks from
  the queue, moved out of `agy-worker` into a package of its own so the
  orchestrator can run it too. `agy-worker run` and `serve` are thin
  wrappers over it.
* **Update**: one program on a single-user Mac, in
  [orchestrate](/workflows/orchestrate.md),
  [How work flows](/orientation/how-work-flows.md),
  [Security](/standards/security.md),
  [What this is](/orientation/what-this-is.md),
  [Machine setup](/tooling/machine-setup.md), [CLI](/modules/cli.md),
  [lock](/modules/lock.md), [run](/workflows/run.md), [app](/modules/app.md),
  [run package](/modules/run.md), [queue](/modules/queue.md),
  the [glossary](/orientation/glossary.md),
  [Architecture tests](/tooling/architecture-tests.md) and
  [Target architecture](/orientation/target-architecture.md).
  - `agy-orchestrator serve --shared-user` runs the tasks in its own
    process, through the worker's loop. Without the flag it runs no agent
    code. The flag is its opt-in, with the worker's warning, since it can
    always read the login it acts with.
  - It refuses a work root that overlaps its state, the queue or the
    outputs, or holds the repo configs, its config, the App config or the
    login, all of which agy could then write. It takes the worker's lock,
    so `agy-worker serve` can't serve the same queue meanwhile.
    `--worker-socket` is refused beside it.
  - Each pass wakes the worker, and each report starts a pass sooner.
    Stopping `serve` stops the task it is running, which goes back to the
    queue to start over. A run stopped before it reported counts nothing
    toward its ticket's spend.
  - *Why:* on a single-user Mac the checks can read the login whichever
    process starts them, so a second process added a step to running it and
    nothing to its safety. The separate worker stays for a second user.
* **Update**: from an independent review of the change, for both commands
  that run tasks ([worker](/modules/worker.md), [queue](/modules/queue.md)):
  - a report on a claim put back meanwhile is refused by the local queue,
    as over the socket, rather than stopping the worker, and with it an
    orchestrator that runs it;
  - closing the terminal stops them cleanly, unless nohup ignores it.
    Before, the task's programs ran on, outside every lock;
  - their lines drop every control character, line breaks too, so the
    agent's words can't start a line of their own;
  - `agy-worker serve` refuses an `--idle` of 0, which would poll without
    rest.
* **Correction**: [Security](/standards/security.md) and [CLI](/modules/cli.md)
  said `--shared-user` warns on every run, but `agy-worker serve` warns
  once, when it starts.
* **Correction**: [run package](/modules/run.md) said `NewLayout` refuses
  any arrangement where one root is inside the other, but it compared
  spellings: `/` as the work root, and one directory reached by two paths,
  got through. It now compares what the paths name. The orchestrator's
  check that `--state` and `--outputs` are apart takes `/` as holding
  everything too.

* **Update**: [Code review](/tooling/code-review.md): a pull request opens as
  a draft, goes ready once CI and the CLI review are clean, and merges after
  CodeRabbit's summary or 30 minutes without one. An agent that can't run
  the CLI, as in a cloud session, says so, and the review runs on the
  owner's Mac. *Why:* this lived only in the roadmap, under In review, and
  agents in cloud sessions now take steps.
* **Update**: how fix rounds answer review threads, in
  [resolve](/workflows/resolve.md), [publish](/workflows/publish.md),
  [run](/workflows/run.md), [publish package](/modules/publish.md),
  [resolve package](/modules/resolve.md), [task](/modules/task.md),
  [agy](/modules/agy.md), [repoconfig](/modules/repoconfig.md),
  [Security](/standards/security.md), the [glossary](/orientation/glossary.md)
  and [How work flows](/orientation/how-work-flows.md).
  - Each thread gets a verdict, answered on the thread:
    - fixed: the fix and its commit, and resolved when a bot started it;
    - invalid: the reason, and the work carries on;
    - needs a person: the question, and only these hand off.
  - A round that changed nothing answers without a push.
  - Verdicts that can't be believed need a person.
  - A teammate's thread counts once the owner reacts 👍 or ❤️ or replies, or
    CodeRabbit replies.
  - The brief names each asker's role.
  - Every comment the agent posts on a pull request opens with a visible
    tag.
  - *Why:* live on KodalityWasm #56, a thread the agent declined got no
    answer, came back each round, and handed the pull request off twice.
* **Update**: [notify](/modules/notify.md): a subtitle that begins like a
  property list, with a bracket, brace, parenthesis, angle bracket or quote,
  stays text to terminal-notifier. Found by the CodeRabbit CLI review.
* **Update**: the brief lists each protected path once
  ([repoconfig](/modules/repoconfig.md)).

* **Update**: [run](/workflows/run.md), [run package](/modules/run.md),
  [coderabbit](/modules/coderabbit.md) and [CLI](/modules/cli.md), for two
  gaps the live test on KodalityWasm #55 found.
  - The worker waits out a review the CodeRabbit CLI refused for its rate
    limit, up to 3 times and within `max_duration`, and a refusal spends no
    review. An 8-second wait had cost a whole run.
  - Each run's checkout and git directory go once its result is written,
    about 230 MB each for KodalityWasm. `--keep-checkout` leaves them.
* **Update**: [notify](/modules/notify.md),
  [orchestrate](/workflows/orchestrate.md) and
  [Machine setup](/tooling/machine-setup.md). With terminal-notifier
  installed, a click on a notice opens the pull request, or the ticket, and
  a later notice about the same ticket replaces the earlier one. No text from
  a ticket reaches its options, and the message goes in through standard
  input. A notice it can't show goes through osascript. Live, a click opened
  KodalityWasm #56, and a message sent through standard input showed.

* **Correction**: [githubauth](/modules/githubauth.md) said
  `--github-login` sets the login file, but only `login`, `logout` and
  `whoami` read the flag, while the orchestrator acted with the App
  config's `login`. Set apart, they would log in to one file and act with
  another. Now every orchestrator command uses one: `--github-login` when
  given, or else the App config's `login` ([app](/modules/app.md)). A
  config that can't be read or parsed stops `logout`, rather than have it
  forget the default login in place of the one the config may name.

* **Update**: acting on GitHub as the owner, in
  [publish](/workflows/publish.md), [resolve](/workflows/resolve.md),
  [orchestrate](/workflows/orchestrate.md), [Security](/standards/security.md),
  [app](/modules/app.md), [githubapp](/modules/githubapp.md),
  [githubauth](/modules/githubauth.md),
  [publish package](/modules/publish.md),
  [resolve package](/modules/resolve.md), [flow](/modules/flow.md),
  [tickets](/modules/tickets.md), [repoconfig](/modules/repoconfig.md),
  [CLI](/modules/cli.md), [run](/workflows/run.md),
  [Machine setup](/tooling/machine-setup.md) and the orientation concepts.
  - Everything on GitHub goes through the owner's login. The App never acts
    as itself: it has no key and mints no tokens. A session is no longer
    cut to one repo, which a person's login can't be.
  - The agent's work is marked as its own: a banner and the
    `agent-authored` label on each pull request, the App's bot as the
    commits' author, or co-author with `commit_author: owner`, and a hidden
    marker in everything it posts on a pull request.
  - The resolver knows the agent's pull requests and comments by the
    owner's account and the marker together. A review made only of the
    agent's replies isn't the owner's.
  - The repo config's `reviewers`, people or teams of the repository's own
    organization, are asked when a draft goes ready, since GitHub won't ask
    a pull request's author. The label is a publishing step of its own.
  - The worker's guard looks for the owner's login, named by
    `--owner-login`, which replaces `--owner-key`.
  - *Why:* CodeRabbit didn't act on a review request from the App's bot,
    live on KodalityWasm #54. And acting as the App took its key on every
    machine, where it could act on every repository the App is installed
    on.
* **Creation**: [notify](/modules/notify.md). The orchestrator shows a
  macOS notification when a ticket needs the owner or a pull request goes
  ready. GitHub doesn't tell people about their own actions, and the
  agent's are in the owner's name. `"notify": false` turns it off.
* **Correction**: [Machine setup](/tooling/machine-setup.md) said no live
  promotion had run, but the live test on KodalityWasm #54 made the draft
  ready after its 30-minute wait.

* **Creation**: [githubauth](/modules/githubauth.md).
  - The owner logs in to GitHub through the App, with GitHub's device
    flow: `agy-orchestrator login`, `whoami` and `logout`.
  - The token acts as the owner, with the App's badge, and is limited to
    their access, the App's permissions and its repositories.
  - Logging in and renewing take only the App's public client ID, so no
    App secret ships with the tool.
  - Renewals take a lock, so two processes never spend one refresh token.
  - The login refuses a GitHub address that isn't https, except on the
    loopback.
  - It is the first step of acting on GitHub as the owner rather than as
    the App. Live on KodalityWasm #54, CodeRabbit didn't act on a review
    request from the App's bot, and one App's key on every user's machine
    can act on every repository it's installed on.
* **Update**: [Security](/standards/security.md), [app](/modules/app.md)
  and [orchestrate](/workflows/orchestrate.md), for the login.

* **Correction**: [agy](/modules/agy.md) showed `--model` and `--sandbox` on
  every run, but each is passed only when it is set.
* **Update**: [agy](/modules/agy.md) and [coderabbit](/modules/coderabbit.md)
  say what `Run` and `Review` promise, and those promises now have tests,
  with the test binary standing in for each CLI. Before, nothing tested
  either. The tests cover:
  - the exact arguments, and a prompt that reaches agy as one argument with
    no shell between;
  - a scrubbed environment, carrying the trusted git directory to the
    review;
  - the checkout as the directory;
  - the CLI's exit code as the run's or the review's own;
  - the review's timeout, and stderr kept when no review completed.
* **Update**: [gitx](/modules/gitx.md), [run](/modules/run.md) and
  [flow](/modules/flow.md) say what the clone, the check runner and reading a
  pull request's state promise, and those promises now have tests. Before,
  nothing tested them.
  - The clone takes one commit of one branch, keeps its git directory
    apart, and passes the SSH agent alone.
  - A check runs in the checkout with only its own environment, and what it
    leaves running is killed.
  - `State` reads with a token for Pull requests read alone.

* **Correction**: [What this is](/orientation/what-this-is.md) and
  [Target architecture](/orientation/target-architecture.md) still called
  webhooks, and a budget per task, design ahead of the code, though both have
  shipped. What this is also had the worker serving a queue, which the
  orchestrator keeps, and left drafts out of the publisher's and the
  resolver's jobs. Found by a review of the whole system.
* **Update**: [How work flows](/orientation/how-work-flows.md), rewritten for
  the system as it is: the orchestrator and the worker joined by the queue, a
  pull request's life from draft to handoff, the records each side keeps,
  and the tokens each step mints. It described only the hand-run commands
  joined by files, and its resolve row left out the Contents write that
  readying a draft needs.
* **Correction**: [task](/modules/task.md) said a person writes new tasks
  and the orchestrator will, though it has since the orchestrator was built.
* **Correction**: [orchestrate](/workflows/orchestrate.md) said every step
  that can fail has a limit, but nothing bounded the worker's clone. A
  connection that died mid-clone held the worker, and every task queued
  behind it, for good, and the run's time cap, checked between rounds, never
  came. The clone now gets 10 minutes, and [run](/workflows/run.md) lists
  each step's limit. Found by a review of the whole system.
* **Update**: [publish](/workflows/publish.md), [flow](/modules/flow.md) and
  [orchestrate](/workflows/orchestrate.md), from the same review.
  - A publish record is for one run of its task, named by the task's new
    `issued` time, which only the orchestrator and the resolver set
    ([task](/modules/task.md)). Another run starts the record over, done or
    not, before anything in it is checked. [resolve](/workflows/resolve.md)
    says a round planned again keeps its ID.
    - Before, a retried ticket whose earlier run had pushed but opened no
      pull request had its pull request opened from the earlier run's
      commit, under the new run's description.
    - And a fix round that handed off without pushing left a done record
      under its task ID. After the owner's review the round was planned
      again under that ID and taken as published, so its fix never went up,
      and it ran again on every pass until the ticket's spend cap.
    - A record from before records named their run is taken as this run's,
      as it was then.
  - A pull request that a failing publish opened stays on the ticket's
    record, so its handoff goes on it, and `retry` can't start the ticket
    over beside it. So a publish record that doesn't parse now comes back
    empty, with its error: JSON fills in what it can before it fails, and
    none of that was checked.
  - A result that says it finished more than an hour from now counts nothing
    toward the spend cap. Counted, it would leave every later one uncounted.

* **Update**: [proc](/modules/proc.md) says `Group` needs a command from
  `exec.CommandContext`, as every caller's is, and that its promises now
  have tests of their own, where before only its callers' tests touched it.

* **Update**: [orchestrate](/workflows/orchestrate.md) and
  [store](/modules/store.md). Reading a published pull request that fails on
  every pass for a day, with none that worked between, hands it to a person
  with the last error. Before, it was retried forever and told nobody, so a
  review too large to read, or a broken record of the publisher's, stalled
  its pull request unseen.

* **Update**: [task](/modules/task.md), [run](/workflows/run.md),
  [repoconfig](/modules/repoconfig.md) and
  [orchestrate](/workflows/orchestrate.md), for a wall-clock cap per run.
  A task's budget gains `max_duration`, 2 hours by default: once a run has
  taken it, no further fix round starts, and the task goes to a person with
  the work so far. A round already running finishes.

* **Update**: [orchestrate](/workflows/orchestrate.md),
  [repoconfig](/modules/repoconfig.md), [store](/modules/store.md),
  [flow](/modules/flow.md), [run](/workflows/run.md) and
  [task](/modules/task.md), for a spend cap per ticket. The orchestrator adds
  each run's tokens and CodeRabbit reviews, as its result reports them, to
  the ticket's record, and starts no new run past the repo config's `spend`,
  10,000,000 tokens and 15 reviews by default: a retry, a lost task queued
  again or a fix round. The ticket gets a note, or the pull request a
  handoff. The owner's review that lifts the cap label, or `retry`, starts
  the count again.
  - After an independent review: a report is applied to its record once,
    and a result counted once, even after a crash between saving and
    acknowledging it, or when a failed run left an earlier run's result
    behind. A claim is cut to twice the run's token budget and its review
    budget, so a forged one can't wrap the sums, and only the owner's
    review that lifts the label resets them. A spend cap below one run's
    budget is refused.
* **Correction**: [store](/modules/store.md) said a record held the tokens
  spent, but nothing ever filled its `tokens` field. It does now.
* **Update**: [Machine setup](/tooling/machine-setup.md) says where GitHub
  keeps an App's private key now, on its Credentials tab rather than General,
  along with its Client ID and how to install it.
* **Update**: [Conformance](/tooling/okf-conformance.md)'s check of the root
  AGENTS.md now resolves its every relative link, including the new
  `ROADMAP.md`, where the build's status lives outside the bundle, and
  refuses one that leaves the repo. Both link checks now also read links
  with titles and reference definitions, and ignore a link's query.
* **Update**: [task](/modules/task.md), [run](/workflows/run.md),
  [repoconfig](/modules/repoconfig.md) and
  [orchestrate](/workflows/orchestrate.md), for per-task budgets.
  - A task's budget now caps the tokens the agent uses, 2,000,000 by
    default, and its CodeRabbit CLI reviews, 3 by default, alongside its fix
    rounds. Spent tokens stop the next fix round, and a round that passes its
    checks with no review left goes to a person; both carry the patch.
  - Each repo config's `budget` sets them for every task the orchestrator
    makes, new or a fix round, and is checked like a task's.
  - After an independent review: the budget is per run, as the concepts now
    say, since a retry starts afresh. A run whose usage agy didn't report
    isn't trusted, so the token cap can't be skipped. A repo config refuses
    unknown keys, so a misspelled budget field fails rather than falling
    back to the default, and `agent_timeout` is capped at 2 hours.
* **Update**: [resolve](/workflows/resolve.md), [publish](/workflows/publish.md),
  [resolve package](/modules/resolve.md), [publish package](/modules/publish.md),
  [flow](/modules/flow.md), [app](/modules/app.md),
  [orchestrate](/workflows/orchestrate.md) and
  [Machine setup](/tooling/machine-setup.md), after an independent review of
  the draft flow and a read of CodeRabbit's real comments.
  - A draft goes ready only on positive evidence that CodeRabbit reviewed its
    head: a review of that commit, or the head as the newest commit of its
    summary's recent-review section, once that has stood for 2 minutes. Its
    rate-limit notice names the head it would have reviewed, so nothing else
    in the summary counts.
  - The 30-minute wait counts from when the resolver first saw the head, in
    its own state.
  - A pull request that has been ready before, and is a draft again, stays one.
  - Every handoff readies the draft the agent opened, and a promotion that
    keeps failing is handed off after 10 tries in a row.
  - The ready note is checked before anything is written, and posted once
    per head, before the draft goes ready, which comes last.
  - A repository that can't have drafts gets a pull request that opens ready
    and asks for review at once. A record from before drafts asks for the
    review it missed.
  - CodeRabbit is picked out of `review_bots` by name. Only its bot's own
    comments count, and its summary is its first.
  - CodeRabbit skips the App's pull requests as a bot's, so the App asks it,
    with `@coderabbitai review`, once for each head of a draft, and the wait
    counts from the request. [Security](/standards/security.md) names that
    fixed comment as the one command the App gives a bot.
  - After a second review: the tokens that promote and hand off carry
    Contents write, which GitHub requires to make a draft ready. Only
    failures to act count toward a handoff, so an outage of reads doesn't
    hand off every pull request. The App's own comments count only from its
    bot account. A handoff cut short is finished on the next pass.
  - After a third review: a handoff left unfinished is finished only while
    it applies, never twice; the token with Contents write is minted only
    to ready a draft, so a handoff never depends on it; and the request to
    CodeRabbit is recorded, so a head is asked about once.
* **Correction**: the first version of those concepts said a CodeRabbit
  summary edited after the head's commit date was a review of it. Whoever
  made the commit set that date, and CodeRabbit edits its summary when a
  review starts and when it is rate-limited, too. They also said a draft went
  ready at the cap, when no other handoff readied one, and that the App needed
  no extra permission to ready a draft, but GitHub requires Contents write.
  [Machine setup](/tooling/machine-setup.md) said CodeRabbit's dashboard could
  allow reviews of pull requests opened by bots; no setting in its schema
  does.

## 2026-10-13

* **Update**: [publish](/workflows/publish.md), [resolve](/workflows/resolve.md),
  [publish package](/modules/publish.md), [resolve package](/modules/resolve.md),
  [flow](/modules/flow.md), [orchestrate](/workflows/orchestrate.md) and
  [Machine setup](/tooling/machine-setup.md). The agent's pull requests open
  as drafts and go ready, with the owner asked to review, only once
  CodeRabbit's review of the head is clean, or once it is clear none is
  coming; CodeRabbit's threads on the draft run fix rounds first.
* **Update**: [queue](/modules/queue.md), [Machine setup](/tooling/machine-setup.md),
  [Security](/standards/security.md), [CLI](/modules/cli.md) and
  [Target architecture](/orientation/target-architecture.md), after an
  independent review of the worker socket.
  - The socket checks a report's claim before reading it, takes one report
    at a time, holds at most 4 connections, and logs what it refuses. It
    goes only in a directory it makes, under ones nobody else could change,
    for a group just for the two users.
  - An item claimed 3 times without a report is reported failed; a report
    with an unknown outcome is rejected; the orchestrator's passes and the
    socket share one lock on the queue.
  - The worker waits out an orchestrator restart, doesn't retry a refusal,
    and sends a report without its files, as a failure, when it can't read
    them.
  - The key guard checks the owner's key, named by `--owner-key`.
* **Correction**: [Security](/standards/security.md) said `agent-runner`
  can't reach the owner's files, and [Machine setup](/tooling/machine-setup.md)
  that `--app` made the key guard check the real key. macOS opens homes to
  every user's group until the owner runs `chmod 700 ~`, and `agent-runner`
  can't read the owner's App config, so the guard checked nothing. Also,
  [Target architecture](/orientation/target-architecture.md) said the
  intake dedupes by delivery ID; it dedupes by signed body.
* **Update**: [queue](/modules/queue.md), [Machine setup](/tooling/machine-setup.md),
  [Target architecture](/orientation/target-architecture.md),
  [Security](/standards/security.md), [CLI](/modules/cli.md),
  [orchestrate](/workflows/orchestrate.md) and
  [What this is](/orientation/what-this-is.md). The worker can run as its own
  user, reaching the queue only through a socket the orchestrator serves,
  with the files each report brings kept in the orchestrator's own outputs.
* **Creation**: [intake](/modules/intake.md). With `webhooks` in its config,
  `serve` takes signed GitHub and Jira events, which start a pass sooner.
* **Update**: [orchestrate](/workflows/orchestrate.md),
  [Target architecture](/orientation/target-architecture.md),
  [Security](/standards/security.md) and [Machine setup](/tooling/machine-setup.md),
  for webhooks.
* **Update**: [tickets](/modules/tickets.md). Jira times are read in more
  forms, and a comment whose time can't be read fails the read instead of
  being skipped. Found by the CodeRabbit CLI review.
* **Update**: [Go conventions](/standards/go-conventions.md). Tests run git
  in the scrubbed environment and reach only local remotes, after a test run
  under `git rebase --exec` inherited `GIT_DIR`, committed into the real
  repository and pushed it to GitHub. A test reproduces it.
* **Update**: [orchestrate](/workflows/orchestrate.md), [Security](/standards/security.md),
  [tickets](/modules/tickets.md), [models](/modules/models.md),
  [triage](/modules/planner.md), [store](/modules/store.md),
  [Architecture tests](/tooling/architecture-tests.md) and
  [Machine setup](/tooling/machine-setup.md), after an independent review of
  triage, planning and approval.
  - The owner approves exactly what runs. The request quotes the whole plan
    or drops it, an edit to the ticket plans again and asks again, and only
    a new, exact, unedited `/approve` from the owner after the request, by
    the ticket system's clock, counts. `approve` does the same at the
    command line.
  - Nothing skips approval unless the owner lists it, since a ticket can
    talk triage into any kind and risk. The default skip list is gone.
  - Ollama never truncates a prompt, its errors are read only in part, and
    its host must be this machine or use https.
  - The architecture tests ask `go list`, for macOS and Linux, and hold the
    worker to the standard library and this module.
  - Steps that call a model go last in a pass, and one failed model call
    leaves the rest for the next pass.
  - The orchestrator's config refuses unknown keys and skip entries that
    can't match.
* **Correction**: the same review found concepts that said more than the
  code did.
  - [orchestrate](/workflows/orchestrate.md) said every step had a limit, but
    waiting for approval had none. It said only an owner's comment with
    `/approve` as its first line counted, but "/approve" followed by anything
    counted, and so did a comment someone else edited.
  - [Architecture tests](/tooling/architecture-tests.md) said every Go file
    was read, but directories named `docs`, `okf` and `bin` were skipped, and
    nothing tested that the worker links only the standard library.
  - [models](/modules/models.md) said an answer stops at 1 MB, but error
    bodies had no limit.
  - [triage](/modules/planner.md) gave plans at most 300 words, which is only
    asked of the model.
  - [tickets](/modules/tickets.md) said the GitHub owner is the assignee, but
    it is the App config's `owner` login.
  - [What this is](/orientation/what-this-is.md) said triage and planning
    were only designed, [Go conventions](/standards/go-conventions.md) named
    one binary, and [run](/workflows/run.md) never mentioned the plan.
* **Creation**: [models](/modules/models.md), [triage](/modules/planner.md)
  and [Architecture tests](/tooling/architecture-tests.md).
  - Triage and planning run as ADK Go v2 agents, on Ollama locally through
    a standard-library adapter, or on Gemini through genai.
  - The owner's `/approve` comment releases work that needs approval.
  - The plan reaches the coding agent fenced.
  - ADK and genai are the module's first dependencies, held by tests to the
    two packages that use them, and out of the worker.
* **Update**: [orchestrate](/workflows/orchestrate.md),
  [Target architecture](/orientation/target-architecture.md),
  [Go conventions](/standards/go-conventions.md), [Security](/standards/security.md),
  [task](/modules/task.md), [run package](/modules/run.md),
  [tickets](/modules/tickets.md) and [Machine setup](/tooling/machine-setup.md),
  for the models, approval and the plan.
* **Correction**: [What this is](/orientation/what-this-is.md),
  [Machine setup](/tooling/machine-setup.md) and
  [orchestrate](/workflows/orchestrate.md) said the orchestrator and the
  worker run as two users sharing a queue. The code makes every directory 700
  and every file 600, so they run as one user today, with `--shared-user`. The
  two-user split, with group-shared queue and outputs, is in
  [Target architecture](/orientation/target-architecture.md). Found by the
  CodeRabbit CLI review.
* **Update**: [orchestrate](/workflows/orchestrate.md), [publish](/workflows/publish.md),
  [flow](/modules/flow.md), [queue](/modules/queue.md), [store](/modules/store.md),
  [tickets](/modules/tickets.md), [Security](/standards/security.md),
  [CLI](/modules/cli.md) and [Machine setup](/tooling/machine-setup.md), after
  an independent review of the orchestrator.
  - The publisher keeps its records in its own state, and checks them on
    every read.
  - A worker's report moves only the record waiting for it.
  - Every failing step has a limit before a person takes over, and fix-round
    failures are counted by the orchestrator.
  - Messages are saved and posted later, so none holds the work back.
  - The queue rejects files it can't use.
  - Jira checks the assignee when it reads a ticket again.
* **Correction**: [Security](/standards/security.md) said every text the
  publisher posts is scanned for credentials, but the GitHub link comment
  wasn't. The comment now carries only the pull request's URL. The
  orchestrator also said linking twice changes nothing; that holds for
  Jira's links, not for GitHub's comments.
* **Creation**: [orchestrate](/workflows/orchestrate.md),
  [tickets](/modules/tickets.md), [store](/modules/store.md),
  [queue](/modules/queue.md), [flow](/modules/flow.md) and
  [app](/modules/app.md).
  - The orchestrator: a durable state machine that polls GitHub Issues and
    Jira, hands tasks to the worker through a directory queue, publishes,
    links the ticket, and runs review rounds to the end.
  - The worker side: `agy-worker serve`.
  - Publishing and planning a round moved out of the CLI, so the CLI and the
    orchestrator share one implementation.
* **Update**: [What this is](/orientation/what-this-is.md),
  [Target architecture](/orientation/target-architecture.md),
  [Security](/standards/security.md), [Machine setup](/tooling/machine-setup.md),
  [CLI](/modules/cli.md), [lock](/modules/lock.md), the glossary and the
  workflows, for the orchestrator. The target architecture keeps only what is
  still ahead of the code: models at triage and plan, webhooks, cloud hosting
  and the worker's own user.
* **Update**: [publish package](/modules/publish.md). A handoff posts its
  comment only after the label and the assignment succeed, so a retry after a
  partial failure can't post it twice, and the resolver can't take a handoff
  that has a comment but no label as already done. Found by the CodeRabbit
  CLI review.
* **Update**: [publish](/workflows/publish.md) and the
  [publish package](/modules/publish.md). A record is done only when every
  step for its task is, so a crash after the push no longer strands the pull
  request or the threads. Requesting review became a step of its own that a
  retry repeats, and a retry adopts a pull request a crashed attempt opened.
  Found by the CodeRabbit CLI review of the Step 2 pull request.
* **Initialization**: the bundle, in Open Knowledge Format v0.2. It covers the
  worker, the publisher and the resolver, the security model they share, the
  Go conventions, CI and the machine setup, with the repo-root `AGENTS.md` as
  its entry point and conformance tests in `internal/okfcheck`. The concepts
  were written from the code by Claude Code and wait for a person's
  verification.
