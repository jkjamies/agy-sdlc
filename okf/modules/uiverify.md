---
type: Package
title: uiverify
description: Backend-neutral contracts for upfront behavioral UI verification plans, shared MCP driver configuration, structured verdicts, artifact manifests, and Maestro YAML safety checks.
tags: [uiverify, verification, maestro, contract]
resource: internal/platform/uiverify
sensitivity: internal
bundle: agy-sdlc
status: draft
generated: { by: agent:antigravity, at: 2026-12-12T21:27:00Z }
---

# uiverify

`internal/platform/uiverify` is a pure-stdlib data and validation contract
package in `internal/platform/` that links only the standard library and
non-GitHub `internal/platform/` ([secretscan](/modules/secretscan.md)) and
starts no external programs ([Architecture tests](/tooling/architecture-tests.md)).

## Upfront verification plan

`Plan` captures the behavioral, user-observable verification baseline drafted
by [planner](/modules/planner.md) when a repository enables `ui_verify`
([repoconfig](/modules/repoconfig.md)), shown to the owner in approval notes
([publish package](/modules/publish.md)), frozen on approval onto
[task](/modules/task.md) (`Task.VerificationPlan`) across new runs, resumes,
and PR fix rounds, and framed as fenced untrusted `VERIFICATION-GOALS` in
[turn](/modules/turn.md):

- `Summary` (`<= 1,000` bytes), optional `Notes` (`<= 8`), and `1..10`
  `Scenario` entries with sequential IDs (`V1`..`V10`), `Title`, `Kind`
  (`happy_path`, `bug_repro`, `edge_case`, `regression`), optional
  `Preconditions`, `Steps`, and `Expected` outcomes.
- `Normalize` trims whitespace and strips control characters; `Validate` checks
  bounds (`<= 16 KiB` serialized and `<= 8,000` bytes formatted via `FormatText`,
  matching `publish.MaxPlan`), sequential 1-based IDs (`V1`..`V<n>`), valid
  kinds, and [secretscan](/modules/secretscan.md) cleanliness without echoing
  rejected raw values in errors; `Clone` and `Equal` prevent aliasing across
  records and tasks; `FormatText` renders readable plain text for approval
  notes and fenced prompts.

## Global verifier driver config and verdicts

- **`GlobalConfig` (`verifier` in `orchestrator.json`) and per-provider registry (`provider.go`):** holds shared UI MCP
  driver defaults (`record_video` unset defaults to off via `EffectiveRecordVideo()` and failures-only retries via `EffectiveRecordVideoForAttempt(attempt)`—recording automatically when `attempt > 1` unless explicitly set `true`/`false`, `default_mode` default
  `"gate"`, and media/timeout `Limits`: `64 MiB` video, `10 MiB` per
  screenshot, `32` screenshots, `15m` default timeout) plus per-provider MCP
  settings under `providers.{maestro,playwright}` (`ProviderConfig` with
  `mcp_server` and `allowed_tools`, resolved via `ProviderConfigFor`,
  `EffectiveMCPServerFor`, `EffectiveToolsFor`, and `LookupProviderSpec`, while
  preserving fallback from legacy top-level `mcp_server`/`allowed_tools` for
  Maestro alone). Defaults: Maestro (`"maestro"`, `DefaultMaestroTools`) and
  Playwright (`"playwright"`, `DefaultPlaywrightTools` — read/interact/inspect
  and native `--caps=devtools` video-recording tools `browser_start_video` /
  `browser_stop_video`, excluding arbitrary JS evaluation and host file upload;
  `FilterVideoTools` strips the video tools whenever `record_video` is `false`,
  and `HasPlaywrightVideoTools` checks whether both are allowlisted).
- **`Result`, `CriterionVerdict`, and `ArtifactManifest`:** structured verdict
  contract (`passed`, `passed_with_deviation`, `failed`, `unverifiable`)
  requiring explicit `Deviation` explanations for `passed_with_deviation`,
  clean relative `ValidArtifactRelPath` references, and optional
  `ReproReplayStatus` (`passed`, `failed`, `skipped`) / `ReproReplaySummary`
  recording post-edit Red→Green replay of a pre-planning reproducer flow.
- **`ReproHypothesis` and `ReproResult` (`repro.go`):** bounded, credential-checked
  pre-planning reproduction hypothesis (`Summary`, `Steps`, `Expected`,
  `Observed`) and deterministic result (`reproduced`, `not_reproduced`,
  `unverifiable`), requiring a validated `ReproFlow` and
  `ReplayConfirmedRed: true` whenever `Status == "reproduced"`.
- **`ValidateMaestroYAML` and `HasMaestroAssertion` (`yaml.go`):** pure-stdlib fail-closed structural safety scanner
  covering ordinary block-style flows and single-line flow mappings/sequences
  while rejecting anchors, aliases, tags, complex keys, multi-line/unbalanced
  flow collections, and invalid quoted escapes; rejects `runScript` (quoted,
  escaped, or inside flow collections) unless `allow_run_script` is explicitly
  enabled and blocks absolute, tilde, backslash, colon, block-scalar, or `..`
  traversal paths on flow/screenshot commands. `HasMaestroAssertion` verifies
  that a Maestro flow contains at least one explicit assertion command
  (`assertVisible`, `assertNotVisible`, `assertTrue`, `assertWithAI`,
  `assertNoDefectsWithAI`), exposed generically via `FlowHasAssertion(provider, raw)`
  in `provider.go`.
- **Declarative Playwright flows, viewports, and SSRF origin guards (`playwright.go`):**
  `PlaywrightFlow` (supporting optional `SetupSteps` run prior to `Steps` so
  navigation/auth/fixture failures are separated from bug assertions)/`PlaywrightStep`/`PlaywrightLocator` (`ParsePlaywrightFlow`
  with strict `DisallowUnknownFields` and value-free decode diagnostics,
  `ValidatePlaywrightFlow`, `ValidatePlaywrightFlowWithOrigins`, `HasPlaywrightAssertion`
  requiring at least one `expect_*` assertion step in `Steps`), `ValidViewport`
  (`320..3840` × `320..2160`), and `NormalizeOrigin`/`ValidateOrigin`/
  `OriginFromURL`/`EffectiveAllowedOrigins`/`URLAllowed`/`IsLoopbackHost`
  (allowing up to `MaxAllowedOrigins = 64` explicitly configured extra origins
  beyond `TargetConfig.URL`'s own default origin)
  enforcing pure-data Playwright locator steps (`role`, `label`, `placeholder`,
  `text`, `test_id`, `css` without `javascript:`), clean relative `.png`
  screenshot paths, raw and decoded-field credential cleanliness, backslash URL
  rejection, and origin confinement rejecting non-canonical numeric IP forms
  plus cloud metadata and link-local hosts (`169.254.0.0/16`,
  `metadata.google.internal`, `fe80::/10`, `fd00:ec2::254`, `0.0.0.0`).
