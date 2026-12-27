---
type: Package
title: verifier
description: Peer UI verification layer comprising the reusable flow-agnostic MCP driver and simulator/recording harness (internal/verifier/driver) and the blind post-edit UI verifier (internal/verifier/verifier).
tags: [verifier, uiverify, maestro, mcp]
resource: internal/verifier
sensitivity: internal
bundle: agy-sdlc
status: draft
generated: { by: agent:antigravity, at: 2026-12-12T22:00:00Z }
---

# verifier

`internal/verifier` is a first-class peer module (mirroring
[hydrator](/modules/hydrator.md)) that links only the standard library,
`internal/verifier/`, and non-GitHub `internal/platform/` packages, holding no
GitHub credentials or direct links to the orchestrator, planner, hydrator,
publisher, or validator ([Architecture tests](/tooling/architecture-tests.md)).

## Reusable UI MCP driver (`internal/verifier/driver`)

`internal/verifier/driver` is flow-agnostic and interface-driven so post-edit
verification and pre-planning bug reproduction share one hardened harness across
current mobile platforms and future web (Playwright), BFF/API, or cloud stacks:

- **Orthogonal `Platform` and `Provider` interfaces (`interfaces.go`, `maestro.go`, `platform_web.go`, `provider_playwright.go`, `server.go`):**
  - `Platform` encapsulates target-surface lifecycle (`Name`, `NeedsDeviceLock`,
    `Acquire`, `Shutdown`) and optional harness-owned media capture
    (`CaptureScreenshot`, `StartRecording` returning a `Recording` handle with
    `Stop`). Optional `BackgroundStartPlatform` (`StartsInBackground`) signals
    that `TargetConfig.Start` launches long-running background server processes
    (such as `next start` or `npm run dev`). Built-in implementations
    (`LookupPlatform`) cover `ios` (`xcrun simctl`), `android` (`adb` /
    `emulator` / segmented `screenrecord` with `ffmpeg` concat), and `web`
    (`webPlatform`: `NeedsDeviceLock() == false`, `StartsInBackground() == true`,
    ephemeral loopback port allocation for `$AGY_TARGET_PORT` / `:0`, cloud
    metadata host rejection via `uiverify.OriginFromURL`, and `ErrUnsupported`
    for OS-level screenshot/video capture so headless web sessions run in
    parallel without spurious warnings).
  - `Provider` encapsulates the MCP verification driver (`Name`,
    `SupportsPlatform`, `Warmup`, `IsActionTool`, `FlowExtensions`,
    `DefaultReproFlowFile`, `ValidateFlow`, `ReplayFlow`, `PromptHints`). Built-in
    implementations (`LookupProvider`) cover `maestro` (iOS/Android warmup,
    tool detection, YAML validation/replay, and prompt hints) and `playwright`
    (`playwrightProvider`: web-only, `browser_*` action detection, `.pw.json` /
    `repro.pw.json` flows with optional `setup_steps` relativized alongside
    `steps`, session-scoped `ValidatePlaywrightFlowWithOrigins`
    origin confinement, embedded `playwright_replay.mjs` Node runner with
    `context.route("**/*", ...)` SSRF origin blocking, exit-code `2`
    `ErrReplayInfra` classification, and exit-code `3` `ErrReplaySetupFailed`
    classification when `setup_steps` fail before bug assertions, `secretscan` +
    URL query/userinfo-scrubbed `logs/browser-diagnostics.json` capturing
    `console_errors`, `page_errors`, `failed_requests`, `blocked_requests`,
    `auth_errors` (401/403), and `not_found_navigations` (document 404), and
    `@playwright/mcp` prompt hints noting that `browser_take_screenshot`
    returns images inline without duplicate `read_file` calls).
    `SessionConfig` also accepts optional `ProviderImpl` and `PlatformImpl`
    overrides for custom or future stacks without changing `Session` or
    `Verifier`.
- **Locked device session (`OpenSession`, `Session.Close`):** acquires a
  per-device lock via [lock](/modules/lock.md) (`AcquireDevice`) when required
  by `Platform.NeedsDeviceLock()`, resolves a running iOS Simulator
  (`xcrun simctl list devices -j`), Android emulator (`adb devices` plus
  `adb -s <serial> emu avd name` AVD reuse), or web target URL, auto-boots a
  named idle simulator/AVD when needed (waiting for Android
  `sys.boot_completed=1`), keeps the target alive across multiple verification
  attempts within one task, stops any background target server process groups on
  re-prepare and `Close`, and shuts down the runtime via `Platform.Shutdown` on
  `Close` **only when the harness booted it**.
- **Argv-only target lifecycle (`PrepareTarget`, `TeardownTarget`, `server.go`):**
  runs per-repo `build`, `install`, `start`, `ready_check`, and `teardown`
  commands through `proc.Group` and `proc.CleanEnv` (never a shell), optionally
  wrapping each expanded command with `TargetConfig.Sandbox` (failing closed on
  sandbox errors when repo `sandbox_checks` is enabled), expanding
  `$AGY_DEVICE_ID`, `$AGY_APP_ID`, `$AGY_TARGET_URL`, `$AGY_TARGET_PORT`,
  `$AGY_VIEWPORT`, `$AGY_PLATFORM`, `$AGY_VERIFY_DIR`, and `$AGY_CHECKOUT`
  element-wise and writing multi-line-safe `secretscan.RedactLines`-scrubbed
  logs (`driver.scrubLogText`, matching `verifier.scrubBlock` for prompts and
  replay output) under `<verifyDir>/logs/`. On `BackgroundStartPlatform` targets (`web`),
  `PrepareTarget` stops prior background servers before rebuilding, launches
  `start` commands in the background under a session-owned context with bounded
  `stdout`/`stderr` capture flushed into `logs/start-N.log` (on exit, stop, and
  `FlushBackgroundLogs` before artifact collection), and waits for `ready_check`
  or a built-in no-redirect HTTP readiness probe (aborting immediately if a
  server process exits early, including a bounded scrubbed output tail, and
  cleaning up on failure or timeout).
- **Harness-owned media capture & artifact collection (`WarmupDriver`,
  `StartRecording`, `StopRecording`, `CaptureScreenshot`, `CollectArtifacts`,
  `CollectArtifactsWithProvider`):** pre-warms the provider driver once per
  session (ignoring `ErrUnsupported`) and starts video recording lazily on the
  first provider action tool (`Provider.IsActionTool`, or before `ReplayFlow`),
  eliminating headless `agy`/JVM startup dead air; records MP4 video via
  `xcrun simctl io <udid> recordVideo` or `adb shell screenrecord` (finalized
  on-device via `adb shell pkill -2 screenrecord` before `adb pull`; segments
  past Android's 180-second limit are chained with `ffmpeg` concat when
  available, falling back to the first segment with a warning if concat fails),
  captures `before.png` and `after.png`, and walks `<verifyDir>` inside a
  confined `os.OpenRoot` rejecting symlinks, checking PNG/JPEG/MP4/WebM magic
  bytes (`ftyp` for `.mp4`, EBML `0x1A45DFA3` for `.webm`, preferring canonical
  `recording.mp4` / `recording.webm`) and [uiverify](/modules/uiverify.md)
  size/count caps, attributing non-harness screenshots to `Provider.Name()`,
  and matching/validating provider flow files including multi-dot suffixes like
  `.pw.json` (`Provider.FlowExtensions()` / `Provider.ValidateFlow`).
- **Blind MCP turn & flow replay (`RunMCPTurn`, `ReplayFlow`):** runs a fresh
  headless [agy](/modules/agy.md) turn using `agy.VerifySettingsWithOptions` (exact
  `mcp(<server>/<tool>)` allowlist plus exact `execute_url(<host[:port]>)`
  allows derived from `uiverify.EffectiveAllowedOrigins` on web sessions;
  threads optional `TurnRequest.ConversationID` into `runner.RunTurnOpts`; when
  `AllowReadWorkDir` is enabled, runs in an ephemeral `0700` working directory
  guaranteed outside state/work roots and granted read-only so the verifier can
  visually inspect screenshots it captures alongside any validated `0400` staged
  ticket-attachment directories while keeping state/work/checkout/secret reads,
  writes, commands, and unlisted URL hosts denied, then atomically syncs
  validated screenshots, provider-checked flows, and—when `TurnRequest.SyncVideo`
  is enabled for MCP-recorded Playwright sessions without clobbering any
  harness-owned `recording.mp4`—stream-copied, magic-byte-checked `.webm`/`.mp4`
  video normalized to `recording.webm`/`recording.mp4` back into
  `<verifyDir>`/`<reproDir>` via confined `os.OpenRoot` without overwriting
  harness-owned files including `repro.yaml` and `repro.pw.json`), and replays
  validated flows via `Provider.ReplayFlow`.

## Post-edit blind UI verifier & pre-planning bug reproducer (`internal/verifier/verifier`)

`internal/verifier/verifier` bolts both flows onto a consumer-owned `Session`
interface (satisfied by `*driver.Session`), resolving provider-scoped default
tools via `GlobalConfig.EffectiveToolsFor`, preferring resolved ephemeral web
URLs from `Session.Device().ID`, interpolating provider-specific evidence, flow,
and target instructions from `Session.PromptHints()`, and skipping
`driver.ErrUnsupported` capabilities cleanly without warnings:

- **Pre-planning bug reproduction (`Verifier.Reproduce`, `phase: "repro"`):**
  runs against clean unpatched `base_branch` with fenced sanitized ticket
  metadata, triage `ReproHypothesis`, hydrated context, and optional scoped
  `0400` staged ticket attachments. When the model reports `reproduced` and
  `Session.DefaultReproFlowFile()` is non-empty (`repro.yaml` for Maestro,
  `repro.pw.json` for Playwright), Go validates `flow_yaml` via
  `Session.ValidateFlow`, requires at least one explicit assertion on built-in
  providers (`uiverify.FlowHasAssertion`) so broken navigation cannot masquerade
  as Red, validates and replays any optional `setup_flow_yaml` (requiring exit
  `0` on `base_branch` before cleaning up the temporary setup file), writes the
  provider's repro flow file into `<reproDir>`, and runs a deterministic
  plain-Go `Session.ReplayFlow` that **must fail (Red)** without hitting
  `driver.ErrReplaySetupFailed` to set `ReplayConfirmedRed: true` (retrying at
  most once while preserving `ConversationID` and sending a concise flow-repair
  prompt when Attempt 1 returned one, downgrading to `not_reproduced` if still
  Green/invalid/setup-failed, downgrading to `unverifiable` on
  `driver.ErrReplayInfra` or context cancellation, and keeping
  `ReplayConfirmedRed: false` with a warning when `driver.ErrUnsupported` is
  returned). Providers with an empty
  `DefaultReproFlowFile()` record `reproduced` without deterministic flow
  replay (`ReplayConfirmedRed: false`). Target metadata (`AppID`, `URL`,
  `Device.ID`) is [secretscan](/modules/secretscan.md)-scrubbed before prompt
  interpolation, `FlushBackgroundLogs()` runs before `CollectArtifacts`, and
  `repro.json` is written atomically (`0600`). Both `Verifier.Reproduce` and
  `Verifier.Verify` pass `MaxDuration: req.Timeout` with `Timeout: 0` so
  `driver` enforces its `5m` sliding inactivity timeout inside the overall turn
  ceiling.
- **Post-edit blind UI verification (`Verifier.Verify`, `phase: "verify"`):**
  builds a blind prompt fencing only sanitized ticket metadata, the frozen
  upfront `uiverify.Plan`, optional PR fix-round `ReviewDeltas`, optional
  bounded/scrubbed `REACHABILITY-HINTS` (`Request.ReachabilityNotes`, up to 12
  untrusted navigation/auth hints collected from the coding agent's report that
  may help locate routes or controls without ever weakening or overriding frozen
  `VerificationPlan` expected outcomes), and—when a
  confirmed `ReproFlow` exists—the deterministic `REPRO-REPLAY` result of
  replaying the provider's repro flow on the patched target in the same session
  (never git diffs, `agent_summary`, or repo code paths). When the plan has a
  single `bug_repro` scenario, `len(ReviewDeltas) == 0`, the repro flow
  satisfies `FlowHasAssertion` (for built-in providers), and deterministic
  replay passes (Red → Green), `canFastPathReplay` skips the LLM MCP turn and
  records `StatusPassed` directly with zero `agy.Usage`; for multi-scenario
  plans or review deltas, the prompt instructs the verifier to focus MCP
  exploration on the remaining items. Distinguishes real regressions (`failed`)
  from intentional selector/UI drift (`passed_with_deviation` with explanation),
  drops hallucinated evidence paths with warnings, flushes background logs
  before `CollectArtifacts`, scrubs target metadata and prose with
  [secretscan](/modules/secretscan.md), and writes `verification.json`
  atomically (`0600`).
