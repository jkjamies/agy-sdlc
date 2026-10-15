---
type: Platform-Package
title: seatbelt
description: Running a repo's setup and checks inside macOS's Seatbelt sandbox, kept from the owner's secrets, when its repo config asks, and why the profile only denies.
tags: [sandbox, macos, checks, credentials]
resource: https://github.com/jkjamies/agy-sdlc/tree/main/internal/seatbelt
sensitivity: internal
bundle: agy-sdlc
status: stable
generated: { by: claude-code/claude-opus-5-5, at: 2026-10-15T05:43:00Z }
---

# seatbelt

`internal/seatbelt` runs a repo's setup commands and checks inside macOS's
own sandbox, Seatbelt, through `/usr/bin/sandbox-exec`, for a repo whose
config sets `sandbox_checks` ([repoconfig](/modules/repoconfig.md)).

*Why:* setup and the checks run code the agent wrote, as the worker's user
([run](/workflows/run.md)). On a single-user Mac that user is the owner,
so outside a sandbox they could read the owner's credentials, or change
what later runs rely on. A second macOS user keeps them apart too, but an
enterprise Mac may not allow one ([Security](/standards/security.md)).

## What a sandboxed command can't do

`Denied(home, secrets...)` lists what it may neither read nor write, nor
anything below it:
- `~/.ssh`;
- gh's config, `~/.config/gh`;
- `~/.gemini`, where agy keeps its settings and permissions;
- the keychains, `~/Library/Keychains`;
- the framework's secrets folder, `~/.agy-sdlc/secrets`;
- each of `secrets`, wherever it is: the owner's login and any App key the
  worker's guard looks for (`app.SecretPaths`), and when the orchestrator
  runs the tasks, its Jira token and webhook secrets.

It also can't reach the keychain's server, `com.apple.SecurityServer`.
Everything else is as it was: the network, the rest of the home folder, the
checkout and temporary folders.

## How

- **`Profile(denied)`** writes the profile: `(allow default)`, one
  `(deny file-read* file-write* ...)` with a `subpath` for each path, and
  the `mach-lookup` deny.
  - **Each path twice:** as given, and as it resolves on disk, since
    Seatbelt matches what a path resolves to: a temporary folder's `/var`
    is `/private/var`.
  - **Nothing it can't write faithfully:** a path with a control character
    is an error, not a rule left out.
- **`Command(profile, argv)`** is `sandbox-exec -p <profile> argv...`.
  `sandbox-exec` takes no `--`, so a command that starts with `-` is
  refused rather than read as its option.
- **The worker** builds the sandbox for a run whose repo asks for it
  ([worker](/modules/worker.md)), and [run](/modules/run.md) wraps every
  setup command and check with it. Where there is no `sandbox-exec`, as on
  Linux, that run fails before anything runs, rather than run them bare. A
  command it can't wrap fails it the same way, so neither reaches the agent
  as a check it failed.

*Why the profile only denies:* Apple doesn't document how Seatbelt weighs
rules that overlap. Homebrew, which builds under `sandbox-exec`, finds that
the last matching rule wins. A profile of `(allow default)` and denies alone
has no overlapping allow, so it means the same under any order.

## Tested where it can be

- **Everywhere:** the tests hold the profile to its denies, with nothing
  allowed but by default, and with resolved paths, quoting and the
  command's shape.
- **Only on a Mac:** a test runs `sandbox-exec` against a made-up home.
  Each denied path can't be read, `~/.ssh` can't be written, and the rest
  of the home folder and a checkout stay usable.
- **Not tested:** that a real build, such as `npm ci`, works under it, and
  what the keychain's server being out of reach breaks. Builds that sign
  code, or use Apple's TLS stack, may need it. That is why `sandbox_checks`
  is off until a repo's config turns it on
  ([Machine setup](/tooling/machine-setup.md)).
