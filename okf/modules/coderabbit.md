---
type: Package
title: coderabbit
description: Running the CodeRabbit CLI in agent mode and reading its NDJSON stream, covering when a review counts as complete and which findings block.
tags: [coderabbit, review, ndjson]
resource: internal/platform/coderabbit
sensitivity: internal
bundle: agy-sdlc
status: draft
generated: { by: human:jkjamies, at: 2026-10-15T01:46:00Z }
verified: { by: human:jkjamies, at: 2026-11-11T17:58:00Z }
---

# coderabbit

`internal/platform/coderabbit` runs a review of the working tree against the
base commit, including untracked files. `Runner.ReviewWith` accepts `ReviewOpts`
(`BaseSHA`, `Deep`, `Fresh`, `Env`, `Stream`, `OnEvent`): Checkout Review #1
(`Runner.Review` and callers with `Deep: true, Fresh: true`, or `Deep: false,
Fresh: true` when a repo sets `coderabbit_deep_off`) passes `--deep` (unless
opted out) and `--fresh` without stale local checkpoint reuse, while in-checkout
follow-up passes (`Deep: false, Fresh: false`) omit both flags to run an
incremental review reusing CodeRabbit's local checkpoint:

```sh
coderabbit review [--deep] [--fresh] --agent --base-commit <sha> --include-untracked
```

(`--deep` precedes `--fresh` when set, or `--agent` directly otherwise, so
`--deep [focus]` never consumes a positional argument.)

`Runner` defaults `NODE_USE_SYSTEM_CA=1` before the scrubbed environment and
caller overrides so the CLI's Bun/Node runtime trusts the system's root
certificate store (such as macOS's `System.keychain` behind an enterprise TLS
proxy) without requiring an exported PEM bundle, while still letting an
explicit `NODE_USE_SYSTEM_CA` setting override it. The worker passes it the
checkout's trusted git directory through the environment, and
`CODERABBIT_CLI_DISABLE_AUTO_UPDATE=true` so the CLI can't update mid-run. The
timeout is 40 minutes.

The environment is otherwise scrubbed to a short allowlist. The CLI runs in
the checkout, in its own group, which is killed once it exits, leftovers and
all. A non-zero exit is the review's own exit code, for `Incomplete` to
judge. Stderr is kept when no `complete` event came, since it is then the
only word on why. Only a CLI that won't start is an error. These promises
have tests of their own: the test binary stands in for the CLI, records the
arguments, environment and directory it was started with, and answers as
each test tells it.

`SignedIn` asks the CLI whether it is signed in, with `coderabbit auth
status --agent`, in the same scrubbed environment, for `doctor`. It reads
the status's `authenticated` field and nothing else: the rest names the
account. A status that says, signed out with a non-zero exit among them,
is the answer; one that doesn't, or a CLI that can't start, is an error.

## Local CLI Verify

`Runner.VerifyWith` runs CodeRabbit CLI Verify (`0.9.7+`) against the working
tree in the same scrubbed environment, detached checkout `GIT_DIR`,
`NODE_USE_SYSTEM_CA=1`, `CODERABBIT_CLI_DISABLE_AUTO_UPDATE=true`, and
process-group teardown:

```sh
coderabbit verify --agent --base-commit <sha> --include-untracked
```

`VerifyOpts` streams raw NDJSON lines live to `Stream` (with per-line flushing,
written to `out/logs/verify-<N>.ndjson` by the worker) while bounding raw stdout
capture (`64 MiB`), per-line buffering (`16 MiB`), and stderr capture (`1 MiB`)
and invoking `OnEvent` for parsed `VerifyEvent`s while handling `heartbeat`
events cleanly. `ParseVerify` decodes `type: "verify"` (`phase`, `invocationId`,
`locator.runId`, and `result` `schemaVersion: 3` with `status`, `summary`,
`scenarios[]`, and `caveats[]`), `error`, and outer `type: "complete"`
(`command: "verify"`, `status`, `message`) defensively, ignoring unknown fields,
treating `status: "skipped"` (`exit 0`, no selected changes) as a clean skip,
and conservatively classifying unrecognized or unclassified scenario statuses
(such as `inconclusive` or `error`) as blocked (`ScenariosBlocked` plus a
`VerifyBlocker`) so a partially inconclusive run cannot silently pass.
`VerifyResult` exposes `Skipped()`, `Passed()`, `Blocked()`, `HasBugs()`,
`RateLimited()`, fail-closed `Incomplete()`, and `ErrorKind()` (`rate_limit`,
`out_of_credits`, `unconfigured`, `timeout`, `incomplete`). `ValidateVerifyURL` strictly
accepts only plain `https://app.coderabbit.ai/...` URLs (rejecting non-HTTPS,
userinfo, control/whitespace characters, or foreign hosts), with
`VerifyActivityURL` (`https://app.coderabbit.ai/verify/activity`) as the safe
fallback when only `locator.runId` is emitted. `Runner.VerifySupported` checks
`coderabbit verify --help` offline (spending zero credits) for `doctor`.

## The stream

Agent mode prints one JSON event per line, which `Runner.ReviewWith` reads live
as lines arrive, copying each line to `ReviewOpts.Stream` (when set, flushing
per line) and emitting parsed `Event` values (`finding`, `complete`, `error`) to
`ReviewOpts.OnEvent` rather than buffering until exit. `review_context` and
`heartbeat` are ignored. A `finding` carries `severity`, `fileName`, `startLine`,
`endLine`, `title`, `comment` and `codegenInstructions`. `complete` carries
`status`, `outcome`, `findings` and, in some versions, `unreviewedFileCount`.
`error` carries `errorType` and `metadata`. A rate limit, for example, comes
as `errorType: rate_limit` with a `waitTime`. Unknown event types are
ignored, so newer CLI versions don't break the parser.

`RateLimited()` says whether the CLI refused the review because the account
had used its reviews for now, and how long it said to wait. Only the CLI's
own error event counts: `errorType` `rate_limit`, marked `recoverable`,
with a `waitTime` such as `8 seconds` or `14 minutes and 29 seconds`, in
its `metadata` or at the top level. Text on stderr doesn't. A refused
review is still incomplete; the [run](/workflows/run.md) decides whether
to wait and try again.

## When a review counts

`Incomplete()` fails closed, so a review counts only when none of these hold:

- the stream couldn't be read, or any line or finding didn't parse;
- an `error` event arrived;
- there was no `complete` event, or the exit code wasn't `0`;
- the status isn't `review_completed`, or the outcome is `failed`;
- any file went unreviewed;
- the number of findings that arrived differs from the count `complete`
  reports.

*Why:* anything the parser had to drop could have been a blocking finding.
An incomplete review isn't fed back to the agent as something to fix: it says
nothing about the change.

## Which findings block, piggyback or match across rounds

`Finding.NormalizedSeverity()`, `Finding.IsCritical()`,
`Finding.IsUnknownSeverity()`, `Finding.IsBlocking(blocks)`,
`Finding.IsMinor()`, and `Finding.IsQuestion()` classify each finding
case-insensitively after trimming. `IsQuestion()` returns `true` when the first
non-empty trimmed line of `Title` or `Comment` starts with `question:` unless
the finding is `critical` or unknown severity (so hard safety blocks are never
downgraded by phrasing). `NormalizedPath(raw)` normalizes repository-relative
slash paths and rejects
empty, `.`, rooted or `..`-escaping paths. `Result.Blocking(blocks)` returns
findings whose severity `blocks` matches, plus any severity CodeRabbit doesn't
document (`critical`, `major`, `minor`, `trivial`, `info` and `none`), so a
renamed level can't slip through; `Result.Minor()` returns findings whose
normalized severity is `minor`. `Finding.Fingerprint()` combines the normalized
slash path, 25-line band (`(startLine-1)/25 + 1`, or `0`), and normalized title
(falling back to the comment or codegen instructions) as
`<file>#<band>#<summary>` so [run](/modules/run.md) can track open, declined
(`invalid`), `needs_person` and recurring findings across review iterations.
