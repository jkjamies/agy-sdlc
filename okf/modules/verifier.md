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

`internal/verifier/driver` is flow-agnostic so post-edit verification today and
future flows such as pre-pickup bug reproduction share one hardened harness:

- **Locked device session (`OpenSession`, `Session.Close`):** acquires a
  per-device lock via [lock](/modules/lock.md) (`AcquireDevice`), resolves a
  running iOS Simulator (`xcrun simctl list devices -j`) or Android emulator
  (`adb devices`), auto-boots a named idle simulator/AVD when needed, keeps the
  device alive across multiple verification attempts within one task, and shuts
  down the simulator/emulator on `Close` **only when the harness booted it**.
- **Argv-only target lifecycle (`PrepareTarget`, `TeardownTarget`):** runs
  per-repo `build`, `install`, `start`, `ready_check`, and `teardown` commands
  through `proc.Group` and `proc.CleanEnv` (never a shell), expanding
  `$AGY_DEVICE_ID`, `$AGY_APP_ID`, `$AGY_PLATFORM`, `$AGY_VERIFY_DIR`, and
  `$AGY_CHECKOUT` element-wise and writing [secretscan](/modules/secretscan.md)-scrubbed
  logs under `<verifyDir>/logs/`.
- **Harness-owned media capture & artifact collection (`StartRecording`,
  `StopRecording`, `CaptureScreenshot`, `CollectArtifacts`):** records full MP4
  video via `xcrun simctl io <udid> recordVideo` or `adb shell screenrecord`
  (flushed with `SIGINT`), captures `before.png` and `after.png`, and walks
  `<verifyDir>` inside a confined `os.OpenRoot` rejecting symlinks, checking
  PNG/JPEG/MP4 magic bytes and [uiverify](/modules/uiverify.md) size/count caps,
  and scanning `.yaml` flows via `uiverify.ValidateMaestroYAML`.
- **Blind MCP turn & flow replay (`RunMCPTurn`, `ReplayFlow`):** runs a fresh
  headless [agy](/modules/agy.md) turn using `agy.VerifySettingsWithDirs` (exact
  `mcp(<server>/<tool>)` allowlist; `read_file(*)` denied on post-edit
  verification, or scoped `read_file(<dir>)` only for validated `0400` staged
  ticket-attachment directories on pre-planning reproduction while keeping
  state/work/secret reads, writes, commands, and URL built-ins denied) with
  working directory set to `<verifyDir>` or `<reproDir>` (never the checkout),
  and replays validated `.yaml` flows via `maestro --device <id> test`.

## Post-edit blind UI verifier & pre-planning bug reproducer (`internal/verifier/verifier`)

`internal/verifier/verifier` bolts both UI flows onto `driver`:

- **Pre-planning bug reproduction (`Verifier.Reproduce`, `phase: "repro"`):**
  runs against clean unpatched `base_branch` with fenced sanitized ticket
  metadata, triage `ReproHypothesis`, hydrated context, and optional scoped
  `0400` staged ticket attachments. When the model reports `reproduced`, Go
  validates `repro_flow` with `uiverify.ValidateMaestroYAML`, writes
  `<reproDir>/repro.yaml`, and runs a deterministic plain-Go
  `Session.ReplayFlow` (`maestro test`) that **must exit non-zero (Red)** to
  confirm reproduction (retrying at most once if the flow passes or fails YAML
  safety, and downgrading to `not_reproduced` if still Green/invalid). Writes
  [secretscan](/modules/secretscan.md)-scrubbed `repro.json` atomically (`0600`).
- **Post-edit blind UI verification (`Verifier.Verify`, `phase: "verify"`):**
  builds a blind prompt fencing only sanitized ticket metadata, the frozen
  upfront `uiverify.Plan`, optional PR fix-round `ReviewDeltas`, and—when a
  confirmed `ReproFlow` exists—the deterministic `REPRO-REPLAY` result of
  replaying `repro.yaml` on the patched build in the same simulator session
  (never git diffs, `agent_summary`, or repo code paths). Distinguishes real
  regressions (`failed`) from intentional selector/UI drift
  (`passed_with_deviation` with explanation), drops hallucinated evidence paths
  with warnings, scrubs prose with [secretscan](/modules/secretscan.md), and
  writes `verification.json` atomically (`0600`).
