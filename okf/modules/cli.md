---
type: Package
title: CLI
description: The agy-worker and adk-worker binaries and shared workercli helpers, covering their commands, flags, credential guard, runtime wiring, and exit codes.
tags: [cli, configuration, credentials]
resource: cmd/agy-worker
sensitivity: internal
bundle: agy-sdlc
status: draft
generated: { by: human:jkjamies, at: 2026-11-09T20:30:00Z }
verified:
  - { by: human:jkjamies, at: 2026-11-10T22:00:00Z }
  - { by: agent:antigravity, at: 2026-11-16T20:50:00Z }
---

# CLI

`cmd/agy-worker` and `cmd/adk-worker` share pure-stdlib execution helpers in
`internal/worker/workercli` (`Run`, `Serve`, `KeyGuard`, `LoadTask`, `Report`,
`ExitCode`, `Version`, and `OwnerLoginSecretPaths` / `ReadableOwnerLogin`) so
neither binary duplicates worker CLI wiring.

`cmd/agy-worker` stays 100% stdlib-only and provides four commands plus `version`:
- [run](/workflows/run.md);
- [publish](/workflows/publish.md);
- [resolve](/workflows/resolve.md);
- `serve`, which runs tasks from the orchestrator's queue
  ([orchestrate](/workflows/orchestrate.md)).

`cmd/adk-worker` is a slim peer worker binary providing **`run`, `serve`, and
`version` only** (omitting `publish` and `resolve` and linking zero GitHub,
publisher, `app`, or `agy` code) ([Architecture tests](/tooling/architecture-tests.md)).
It wires `adk.NewFactory(...)` ([adk](/modules/adk.md)) into `worker.Worker.NewAgent`,
configures Gemini Developer API or Vertex AI via `--provider` (`ADK_PROVIDER`),
`--api-key-file` (`ADK_API_KEY_FILE`), `--project` (`GOOGLE_CLOUD_PROJECT`),
`--location` (`GOOGLE_CLOUD_LOCATION`), `--credentials-file`
(`ADK_CREDENTIALS_FILE`), `--default-model` (`ADK_DEFAULT_MODEL`), and
`--max-steps` (`ADK_MAX_STEPS`), and feeds its `--owner-login` path, configured
secret files (`models.Config.SecretFiles()`), and `~/.config/gcloud` (for
Vertex ADC) into `worker.Worker.Secrets`.

In `cmd/agy-worker`, `publish` and `resolve` are thin wrappers over
[flow](/modules/flow.md), and `run` and `serve` over [worker](/modules/worker.md)
(wiring `agy.NewFactory("agy", sandbox)` into `worker.Worker.NewAgent`). The orchestrator,
`cmd/orchestrator`, calls the same functions: with
`serve --shared-user`, it runs the worker's loop in its own process, its
`repo` subcommands (`set`, `infer`, `issues`, `coderabbit`, `coderabbit-deep`,
`coderabbit-verify`, `sync`) manage per-repo overrides in `orchestrator.json` with full Setup page
parity ([Running it](/tooling/operations.md)), its record lifecycle commands
split global/per-record `pause [ID]`, pre-PR `cancel ID` (unlabeling, clearing
local outputs via `ClearReset`, and closing), and post-PR `drop ID`
(disconnecting open pull requests for `adopt`) cleanly ([orchestrate](/workflows/orchestrate.md)), and its
`show` command reads [flow](/modules/flow.md) outputs (`Dirs.Left` and
`Dirs.Passes`) to display pass-scoped ascending `1..N` per-round checks,
failed check log tails, and CodeRabbit review findings for both the latest run
and archived past passes matching [page](/modules/page.md).

## Shared flags

| Flag | Default | Meaning |
|---|---|---|
| `--work` | `~/.agy-sdlc/work` | checkouts; agy may write here and nowhere else |
| `--state` | `~/.agy-sdlc/state` | git directories, outputs, task files and locks; never inside `--work` |
| `--app` | `~/.agy-sdlc/github-app.json` | the App config |
| `--sandbox` | `true` | run agy with `--sandbox` (`run` and `serve`) |
| `--shared-user` | `false` | let `run` or `serve` start although its user can read the owner's GitHub login, on a single-user machine; `orchestrator serve` takes it too, to run the tasks itself |
| `--keep-checkout` | `false` | for `run` and `serve`: leave each task's checkout in place after its run, for debugging |
| `--concurrency` | `3` | for `serve`: how many tasks to run in parallel across isolated worker slots (`1..8`); `orchestrator serve` and `start` take it with `--shared-user` to override `max_concurrent` |
| `--queue` | `~/.agy-sdlc/queue` | the queue `serve` takes tasks from, when the worker and the orchestrator run as one user |
| `--connect` | none | for `serve`: the orchestrator's worker socket, when it runs as another user; instead of `--queue` ([queue](/modules/queue.md)). It needs `--owner-login` |
| `--owner-login` | none | the owner's GitHub login file, when this user isn't the orchestrator's: the guard refuses to start if this user can read it |
| `--outputs` | `--state` | for `publish` and `resolve`: the worker's state root, to read results from when it is not the publisher's own |
| `--sync` | `false` | for `resolve`: skips the conflict settle window on `CONFLICTING` pull requests unless the base commit is missing or matches the head, is already in `synced_base` or already an ancestor of the head, or bundled unanswered threads, failing checks, or top-level owner comments hit `max_rounds`; on non-conflicting and draft pull requests without unanswered threads, failing checks, or top-level owner comments, plans a base-sync and harmonization round only when behind `base_ref` with a known, unsynced base commit and a `mergeable` state other than `UNKNOWN`; when unanswered threads, failing checks, or top-level owner comments exist, plans a fix round (up to `max_rounds`), adding a base sync only when the pull request is behind `base_ref` with a known, unsynced base commit and a `mergeable` state other than `UNKNOWN` ([resolve](/workflows/resolve.md)) |

## The credential guard

The App config, at `--app`, is described in [app](/modules/app.md).

Before anything else, `run` and `serve` check whether their user can open a
GitHub credential of the owner's:
- the login named by `--owner-login`;
- the login the App config names, where `~` means the home of whoever owns
  the config, or else the default, `~/.agy-sdlc/secrets/github-user.json`.

If it can, they refuse to start unless `--shared-user` is set, and with the
flag they warn each time one starts. With `--connect`, the worker runs as a
user that can't read the owner's App config, so `--owner-login` is
required. *Why:* they execute code the agent wrote, so a credential they can
read is one that code can read ([Security](/standards/security.md)).
`orchestrator serve --shared-user` has no guard to pass, since it acts
with the login: the flag is its opt-in, and it warns the same way, naming
what `ReadableSecret` finds ([app](/modules/app.md)). Each queued task carries
its own resolved `repo_config` ([task](/modules/task.md)), so the worker reads
no repo config files from disk.

## Which build

All three binaries (`orchestrator`, `agy-worker`, and `adk-worker`) take `version`, or `--version`: the version a release stamps
in with `-ldflags "-X main.version=<tag>"`, `dev` for a build from source,
then the commit, its time and the Go version where the build recorded
them, with a commit built from a changed tree marked modified
([buildinfo](/modules/buildinfo.md), [Releases](/tooling/releases.md)).

## Schemas and exit codes

For `agy-worker`, `agy.NewFactory` writes the [agentrt](/modules/agentrt.md)
report schema for the task's kind to `<state>/schemas/slot-<slot>-<schema>.json`
for `agy --json-schema` ([agy](/modules/agy.md)); `adk-worker` validates
`submit_report` tool calls against the same schemas in process ([adk](/modules/adk.md)).
Every command exits `0` when done, `2` when a person is needed, `3` when unreviewed
and `1` when it failed.
