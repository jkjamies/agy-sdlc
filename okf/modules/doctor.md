---
type: Package
title: doctor
description: The runtime-agnostic readiness checks that a machine can run the framework, each saying how to fix what isn't, covering programs, folders, injected runtime checkers, and what the orchestrator's doctor command adds.
tags: [setup, checks, diagnostics]
resource: internal/orchestrator/doctor
sensitivity: internal
bundle: agy-sdlc
status: draft
generated: { by: human:jkjamies, at: 2026-11-09T20:30:00Z }
verified: [{ by: human:jkjamies, at: 2026-11-10T22:00:00Z }, { by: agent:cursor, at: 2026-11-12T16:10:00Z }, { by: agent:antigravity, at: 2026-11-14T01:26:00Z }]
---

# doctor

`internal/orchestrator/doctor` checks that a machine is ready to run the
framework and is 100% runtime-agnostic (linking only the standard library and
non-GitHub `internal/platform/` packages, with zero `internal/agent/*` or
ADK/genai imports). Each check reads files and asks where programs are, changes
nothing, and comes back as a `Result` (aliased to `agentrt.CheckResult`): a
name, `ok`, `warn`, or `fail` (`Status` aliased to `agentrt.CheckStatus`), what
it found, and for anything but `ok`, how to fix it. `orchestrator doctor` runs
the generic checks alongside injected runtime `Checker` implementations for
whichever runtimes (`agy`, `adk`, or both in hybrid mode) are active in
`orchestrator.json` ([orchestrate](/workflows/orchestrate.md)), and exits 1
when any fails.

## The package's checks

- **`Checker`, `CheckerFunc`, `Run(ctx, checkers...)`:** consumer-owned DI
  interface and runner that execute injected runtime-specific readiness checks
  without coupling `doctor` to [agy](/modules/agy.md) or [adk](/modules/adk.md).
- **`Failed(results)`:** reports whether any check failed.
- **`Program(name, fix, optional)`:** the program is on the path. A
  missing one fails, or only warns when it is optional, such as
  terminal-notifier.
- **`Private(path)`:** a framework folder is a real directory of this
  user's that only they can use. A link, which sends what goes there
  elsewhere, or another user's folder fails; one that other users can reach
  warns, with `chmod 700`; one not yet made passes, since it is made
  private.
- **`Inside(path, dir)`:** whether a path, as spelled, is a folder or
  inside it, as a Mac's disks compare names.

## Runtime checkers

Runtime-specific checks live in their own `internal/agent/` packages and return
`[]agentrt.CheckResult`:
- **`agy.DoctorChecks(settings, work, root, commands)`** ([agy](/modules/agy.md)):
  checks that `agy` is on `PATH` and runs `agy.Permissions(settings, work, root, commands)`
  against `~/.gemini/antigravity-cli/settings.json` (`write_file(<work root>/)`
  alone, exact `agy.CommandRule(argv)` for each `agent_may_run` check, no git /
  shell / catch-all command rules, `agy.MCPDenyRule` (`mcp(*)`) in
  `permissions.deny` and no `mcp(...)` in `permissions.allow`, no
  `trustedWorkspaces` overlapping `root` or `work`, regular-file read only).
- **`adk.DoctorChecks(cfg, orchPath)`** ([adk](/modules/adk.md)): validates
  `runtime.adk` (`models.Config.Validate`: provider `gemini` or `vertex`,
  private `0400`/`0600` secret files, optional model IDs, `max_steps >= 0`) and
  runs `models.Config.CheckAuth()` to confirm Gemini API key file/env or Vertex
  `project`/`location` plus service-account JSON / ADC availability without
  printing secrets.

## What the orchestrator's doctor adds

`orchestrator doctor [--work DIR] [--agy-settings FILE]` checks, in order:
1. `git`, the CodeRabbit CLI, and on macOS `terminal-notifier` and the
   background job `start` installs: none, one that runs this binary, one that
   runs another (which warns), or one whose binary is gone (which fails, since
   it then fails at every login). The CodeRabbit CLI is checked only where a
   repo config has its review on, as each does unless `coderabbit_off` is set,
   and one that can't be read counts as on; then it must be on the path and
   signed in, by `coderabbit auth status --agent`, whose `authenticated` field
   alone is read, never the account it names. *Why:* a review that can't run
   leaves each change a draft for the owner, so a CLI that is missing or signed
   out fails here, where it shows, rather than quietly at every run;
2. the work root, resolved as `serve` resolves it, links and all, and
   apart from all the orchestrator trusts, as `serve --shared-user` wants
   it: no overlap with the state, the worker's results or the queue; not
   holding the App and orchestrator configs, the login or agy's settings;
   and not the home folder or above it. Where the folders exist they are
   compared by what they name, and where they are yet to be made, as
   spelled;
3. the framework's folders: the configs', the login's, the state, the
   results, the queue and the work root. None may be the home folder,
   which holds more than the framework's files;
4. the App config, and the owner's login: there, the owner's, taken by
   GitHub as the owner's, and renewed first if it is due. A login ending
   within 14 days, judged after the renewal, is a warning, not a failure.
   With the login good, in `app` mode, the App's permissions on each
   installation it reaches: one that can't read checks and commit statuses
   warns, naming its account, since a draft there goes ready without waiting
   for its checks ([resolve](/workflows/resolve.md)), and one that has checks
   and commit statuses but lacks `actions` read warns that fix rounds only see
   check summaries instead of failed GitHub Actions job logs. So does an App
   with no installation the login reaches. In `token` mode, `App permissions`
   warns that permissions are not checked (noting that fine-grained tokens
   have no `Checks` permission, so GitHub Check Runs can go unread and drafts
   can go ready before CI finishes) and reminds the owner to verify Contents,
   Issues and Pull requests read-write, Actions and Commit statuses read-only,
   and Workflows no access on GitHub;
5. the orchestrator config, and that a ticket source takes tickets: with
   none, `serve` runs and takes none, so it fails, with `repo issues NAME on`
   and `jira set` to fix it; with every one off, it warns, since that may
   be meant, with `repo issues NAME on` and `jira on`. When the config
   doesn't load, `agy.DoctorChecks` still runs as fallback;
6. each repo config its sources name, read without inferring or saving checks:
   that it loads; that its clone URL names a repo on github.com, where tickets
   are found and published; that its remote has its base branch, read as a
   clone reads it (`gitx.Reach`, checked on every repo in `app` mode and on
   starred, configured or active ticket/schedule repos in `token` mode, warning
   when active Jira projects could route to unstarred synced shells whose
   remotes were skipped), with a fix that suits what failed;
   and that the programs its setup and checks start are on the path, where the
   worker finds them too;
7. active runtime checks via `doctor.Run`: `agy.DoctorChecks` whenever any
   active stage (`plan`, `code`, or active `hydrate`) resolves to `"agy"`, and
   `adk.DoctorChecks` whenever any active stage resolves to `"adk"`. An
   ADK-only deployment passes `orchestrator doctor` on both macOS and Linux
   with no `agy` binary installed;
8. where configured: Jira's token file, and that Jira takes the token
   (`Myself`); Teams's webhook file; and each webhook secret, with a fix that
   makes one private.

Each check that asks the network waits 30 seconds at most. Names and
details are printed without control or format characters, since some
quote what a remote or a config said, and a URL's user and password never
appear. It changes nothing but the login, which it renews when that is due, as
every command that uses it does.

`orchestrator init` is the doctor's other half. It checks every answer
before it writes anything: its flags, that an App config is there or can
be written, the work root, as above, and the folders, refusing a link,
another user's folder, or the home folder. Then it makes the folders, and
makes private those that aren't, saying which. It writes the first App
config from its flags, and an orchestrator config with no ticket sources,
keeping any already there and saying which flags that left unused, and
lists the rules agy needs, as `agy-rules` does: `write_file(<work root>/)`, the work root resolved, an
`agy.CommandRule` for each check, and `mcp(*)` in `permissions.deny`, naming any repo whose config doesn't load.
