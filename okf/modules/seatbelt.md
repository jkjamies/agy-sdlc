---
type: Package
title: seatbelt
description: Running a repo's setup and checks inside macOS's Seatbelt sandbox, so they can't read the owner's secrets themselves, when its repo config asks, and what that doesn't stop.
tags: [sandbox, macos, checks, credentials]
resource: internal/worker/seatbelt
sensitivity: internal
bundle: agy-sdlc
status: draft
generated: { by: human:jkjamies, at: 2026-10-15T23:06:00Z }
verified: { by: human:jkjamies, at: 2026-11-10T22:00:00Z }
---

# seatbelt

`internal/worker/seatbelt` runs a repo's setup commands and checks inside macOS's
own sandbox, Seatbelt, through `/usr/bin/sandbox-exec`, for a repo whose
config sets `sandbox_checks` ([repoconfig](/modules/repoconfig.md)).

*Why:* setup and the checks run code the agent wrote, as the worker's user
([run](/workflows/run.md)). On a single-user Mac that user is the owner,
so outside a sandbox they could read the owner's credentials. A second
macOS user keeps them apart better, but an enterprise Mac may not allow one
([Security](/standards/security.md)).

## What a sandboxed command can't do

`Denied(home, secrets...)` lists the paths it can't use at all, nor
anything below them: no reading, writing, linking or cloning, nor any other
file operation.
- `~/.ssh`;
- gh's config, `~/.config/gh`;
- `~/.gemini`, where agy keeps its settings and permissions;
- the keychains' files, `~/Library/Keychains`;
- the framework's secrets folder, `~/.agy-sdlc/secrets`;
- each of `secrets`, wherever it is: the owner's login, wherever the
  worker's guard looks for it (`app.SecretPaths`), and when the orchestrator
  runs the tasks, its Jira token and webhook secrets, as its config names
  them when each task starts. The page can save a Jira token, and the
  sources are read each pass, so a token named since `serve` started is
  denied too;
- when the worker runs inside slot `<slot>`, `<state>/plans` and every sibling
  slot checkout `<work>/slot-<j>` (`j != slot`, `1..slots`), while keeping the
  task's own `<state>/<task>/git` readable so `git` and Go VCS stamping inside
  checks continue to work ([worker](/modules/worker.md)).

Nor can it ask the login keychain's server, `com.apple.SecurityServer`, for
anything, since that server reads the keychains' files for whoever asks.
Everything else is as it was: the network, the rest of the home folder, the
checkout and temporary folders.

## What it doesn't stop

It keeps a check from reading those paths itself; it doesn't wall the check
in. Under `(allow default)`, everything not denied stays open: the network,
other programs, launchd, Apple events, and every file the user can write but
the denied ones. So a check bent on it can still:
- leave a program for something outside the sandbox to run later, such as
  a login item, a shell profile or a git hook in another repository;
- ask a running app, through an Apple event or launchd, to run one now.

That program runs unsandboxed, and can read the owner's secrets and send
them anywhere. And:
- **Only the paths named are denied.** Other credentials in the home
  folder, such as a cloud CLI's or a package registry's tokens, stay
  readable.
- **A hard link made earlier,** from outside a denied folder to a file in
  it, is another name for that file, and the profile doesn't know it.
- **Other keychain services,** such as the data protection keychain's,
  aren't denied.

A second macOS user is the wall ([Security](/standards/security.md)). The
sandbox is a bar for a single-user Mac that can't have one: it stops code
that reads the owner's keys where they lie, such as a build's dependency
gone bad, or the agent's own code.

## How

- **`Profile(denied)`** writes the profile: `(allow default)`, one
  `(deny file* ...)` with a `subpath` for each path, and the `mach-lookup`
  deny.
  - **Each path under every name it has:** as given; as it resolves on
    disk, since Seatbelt matches what a path resolves to, and a temporary
    folder's `/var` is `/private/var`; and as the data volume spells it,
    `/System/Volumes/Data/Users/...`, which APFS's firmlinks put behind
    `/Users` with no link for a resolver to follow.
  - **Nothing it can't write faithfully:** a path with a control character
    is an error, not a rule left out.
- **`Command(profile, argv)`** is `sandbox-exec -p <profile> argv...`.
  `sandbox-exec` takes no `--`, so a command that starts with `-` is
  refused rather than read as its option.
- **The worker** builds the sandbox for a run whose repo asks for it
  ([worker](/modules/worker.md)), and [run](/modules/run.md) wraps every
  setup command, check, and UI verification/reproduction target command
  (`build`, `install`, `start`, `ready_check`, `teardown`) with it. Where there
  is no `sandbox-exec`, as on Linux, that run fails before anything runs,
  rather than run them bare. A command it can't wrap fails it the same way
  (failing closed on both `ValidateSandbox` and `TargetConfig.Sandbox`), so
  neither reaches the agent as a check it failed or runs unsandboxed.
- **What it covers:** the setup commands, repo checks, and UI verification/repro
  target commands (`build`, `install`, `start`, `ready_check`, `teardown`) the
  worker runs. The clone and the CodeRabbit review are the worker's own,
  outside it. A check the agent runs itself, under `agent_may_run`, is in
  `agy --sandbox` instead ([repoconfig](/modules/repoconfig.md)).

*Why the profile denies on top of `(allow default)`:* a rule that names a
path overrides the default, which is how Apple's own profiles are built, a
default with rules over it, and Homebrew, which builds under `sandbox-exec`,
relies on it too. Allowing only what each build needs would wall a check in
better, but no one list fits every repo's toolchain.

## Tested where it can be

- **Everywhere:** the tests hold the profile to its denies, with nothing
  allowed but by default, each path under each of its names, quoting and
  the command's shape.
- **Only on a Mac:** a test runs `sandbox-exec` against a made-up home.
  - Each denied path can't be read, and `~/.ssh` can't be written.
  - A key can't be linked or cloned out of `~/.ssh`, nor read by its data
    volume name.
  - The rest of the home folder and a checkout stay usable.
- **Not tested:** that a real build, such as `npm ci`, works under it, and
  what the keychain's server being out of reach breaks. Builds that sign
  code, or use Apple's TLS stack, may need it. That is why `sandbox_checks`
  is off until a repo's config turns it on
  ([Machine setup](/tooling/machine-setup.md)).
